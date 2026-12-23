package bundledtls

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/probes"
)

const scanInterval = 2 * time.Second

// Program is an agent's executable. Open is a path to read it from, which
// still works when a running program's file was replaced by an update.
type Program struct {
	Agent string
	Path  string
	Open  string
}

// attacher puts probes into programs and reports what they see.
type attacher interface {
	attach(path string, targets []Target) (detach func(), err error)
	// run delivers events until ctx ends, and calls tick now and then.
	run(ctx context.Context, handle func(event), tick func(time.Time)) error
	close()
}

// Engine reads the TLS traffic of agents that bring their own TLS library.
type Engine struct {
	// OnAttach, if set, is called when a program's traffic becomes readable.
	OnAttach func(Program, []Target)
	// Recheck, if set, makes the engine look again at the programs that it
	// couldn't read.
	Recheck <-chan struct{}

	programs func() []Program
	ops      func(probes.OpsEvent)
	open     func() (attacher, error)
	locate   func(string) ([]Target, error)

	mu       sync.Mutex
	statuses map[string]probes.Status
}

// NewEngine returns an engine for the programs that the given function lists.
// It is called repeatedly to notice agents that start or get updated.
func NewEngine(programs func() []Program, ops func(probes.OpsEvent)) *Engine {
	return &Engine{programs: programs, ops: ops, open: openAttacher, locate: Locate, statuses: map[string]probes.Status{}}
}

// StatusName is the name under which an agent's state is reported.
func StatusName(agent string) string { return ProbeName + ":" + agent }

// Statuses lists the agents with a bundled TLS library.
func (e *Engine) Statuses() []probes.Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	names := make([]string, 0, len(e.statuses))
	for name := range e.statuses {
		names = append(names, name)
	}
	slices.Sort(names)
	out := make([]probes.Status, 0, len(names))
	for _, name := range names {
		out = append(out, e.statuses[name])
	}
	return out
}

func (e *Engine) report(p Program, err error) {
	st := probes.Status{Name: StatusName(p.Agent), Module: ProbeName, Running: true}
	ev := probes.OpsEvent{Time: time.Now(), Level: "info", Probe: st.Name, Code: "probe_started", Message: p.Path}
	if err != nil {
		st.Running, st.Skipped, st.LastError = false, true, "traffic only: "+err.Error()
		ev.Level, ev.Code, ev.Message = "warn", "probe_skipped", p.Path+": "+st.LastError
	}
	e.mu.Lock()
	if err != nil && e.statuses[st.Name].Running {
		ev.Code = "version_skipped" // another version of it is readable
	} else {
		e.statuses[st.Name] = st
	}
	e.mu.Unlock()
	e.ops(ev)
}

// Run captures until ctx ends. Without the needed privileges or kernel
// support it returns an error right away.
func (e *Engine) Run(ctx context.Context, records chan<- ecapture.Record) error {
	att, err := e.open()
	if err != nil {
		return err
	}
	defer att.close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() { e.watch(ctx, att) })
	asm := newAssembler(processName, func(r ecapture.Record) {
		select {
		case records <- r:
		case <-ctx.Done():
		}
	})
	asm.onJoin = func(c *connection) {
		e.ops(probes.OpsEvent{Time: time.Now(), Level: "info", Probe: ProbeName, Code: "connection_joined", PID: int64(c.key.pid), Message: fmt.Sprintf(
			"%q (pid %d) was already connected to %s: readable from its next HTTP/1 request, or once it reconnects if it uses HTTP/2 or WebSockets",
			c.pname, c.key.pid, c.key.tuple.remote)})
	}
	asm.onUnread = func(c *connection, answering bool) {
		ev := probes.OpsEvent{Time: time.Now(), Level: "info", Probe: ProbeName, Code: "answer_unread_end", PID: int64(c.key.pid)}
		if answering {
			ev.Code, ev.Count = "answer_unread", 1
			ev.Message = "an answer isn't recorded, because its request was sent before the connection could be read"
		}
		e.ops(ev)
	}
	return att.run(ctx, asm.handle, asm.tick)
}

// fileID tells an updated program apart from the one it replaced.
type fileID struct {
	dev, ino uint64
	size     int64
	modified time.Time
}

func identify(path string) (fileID, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return fileID{}, err
	}
	if !fi.Mode().IsRegular() {
		return fileID{}, errors.New("not a regular file")
	}
	id := fileID{size: fi.Size(), modified: fi.ModTime()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		id.dev, id.ino = uint64(st.Dev), st.Ino
	}
	return id, nil
}

// watch keeps the probes in line with the programs that exist.
func (e *Engine) watch(ctx context.Context, att attacher) {
	attached := map[fileID]func(){} // nil if it can't be read
	drop := func(id fileID) {
		if detach := attached[id]; detach != nil {
			detach()
		}
		delete(attached, id)
	}
	defer func() {
		for id := range attached {
			drop(id)
		}
	}()
	ticker := time.NewTicker(scanInterval)
	defer ticker.Stop()
	for {
		present := map[fileID]bool{}
		for _, p := range e.programs() {
			id, err := identify(p.Open)
			if err != nil || present[id] {
				continue
			}
			present[id] = true
			if _, known := attached[id]; known {
				continue
			}
			attached[id] = e.add(att, p, id)
			if ctx.Err() != nil {
				return
			}
		}
		for id := range attached {
			if !present[id] {
				drop(id)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-e.Recheck:
			maps.DeleteFunc(attached, func(_ fileID, detach func()) bool { return detach == nil })
		}
	}
}

// add works on an open file, so that it probes the same file that it looked
// at. It returns nil if there is nothing to detach. If that changes meanwhile, its new id gets it another try.
func (e *Engine) add(att attacher, p Program, id fileID) (detach func()) {
	f, err := os.OpenFile(p.Open, os.O_RDONLY|syscall.O_NONBLOCK, 0) // never wait, should it be a pipe by now
	if err != nil {
		return nil
	}
	defer f.Close()
	path := fmt.Sprintf("/proc/self/fd/%d", f.Fd())
	targets, err := e.locate(path)
	if now, statErr := identify(path); statErr != nil || now != id {
		return nil
	}
	if errors.Is(err, ErrNoLibrary) {
		return nil // other probes may be able to read it
	}
	if err == nil {
		detach, err = att.attach(path, targets)
	}
	e.report(p, err)
	if err != nil {
		return nil
	}
	if e.OnAttach != nil {
		e.OnAttach(p, targets)
	}
	return detach
}

func processName(pid uint32) string {
	name, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return ""
	}
	return string(name[:max(0, len(name)-1)])
}
