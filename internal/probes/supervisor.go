package probes

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/ecapture"
)

type Process interface {
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	PID() int
	Wait() error
	Kill() error
}

type Spawner interface {
	Start(ctx context.Context, bin string, args []string) (Process, error)
}

type OpsEvent struct {
	Time    time.Time
	Level   string
	Probe   string
	Code    string
	Message string
	Count   int64
	PID     int64 // of the program that it is about, if it is about one
}

type Options struct {
	Spawner      Spawner
	Now          func() time.Time
	Backoff      time.Duration
	StartupGrace time.Duration
	StatInterval time.Duration
	Stat         func(string) (os.FileInfo, error)
	Ops          func(OpsEvent)
}

type Status struct {
	Name      string
	Module    string
	Running   bool
	Skipped   bool
	LastError string
	PID       int
}

type Supervisor struct {
	cfg      config.Config
	gotls    []string
	opts     Options
	mu       sync.Mutex
	opsMu    sync.Mutex
	statuses map[string]Status
}

type fileSig struct {
	modTime time.Time
	size    int64
	dev     uint64
	ino     uint64
}

func sigOf(fi os.FileInfo) fileSig {
	sig := fileSig{modTime: fi.ModTime(), size: fi.Size()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		sig.dev = uint64(st.Dev)
		sig.ino = uint64(st.Ino)
	}
	return sig
}

type execProcess struct {
	cmd    *exec.Cmd
	stdout io.ReadCloser
	stderr io.ReadCloser
}

func (p *execProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *execProcess) Stderr() io.ReadCloser { return p.stderr }
func (p *execProcess) PID() int {
	if p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}
func (p *execProcess) Wait() error {
	if p.cmd == nil {
		return nil
	}
	return p.cmd.Wait()
}
func (p *execProcess) Kill() error {
	if p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

type execSpawner struct{}

func (execSpawner) Start(ctx context.Context, bin string, args []string) (Process, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd, stdout: stdout, stderr: stderr}, nil
}

func NewSupervisor(cfg config.Config, gotls []string, opts Options) *Supervisor {
	if opts.Spawner == nil {
		opts.Spawner = execSpawner{}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Backoff <= 0 {
		opts.Backoff = 2 * time.Second
	}
	if opts.StartupGrace <= 0 {
		opts.StartupGrace = 5 * time.Second
	}
	if opts.StatInterval <= 0 {
		opts.StatInterval = 10 * time.Second
	}
	if opts.Stat == nil {
		opts.Stat = os.Stat
	}
	if opts.Ops == nil {
		opts.Ops = func(OpsEvent) {}
	}
	return &Supervisor{
		cfg:      cfg,
		gotls:    gotls,
		opts:     opts,
		statuses: make(map[string]Status),
	}
}

func (s *Supervisor) emitOps(ev OpsEvent) {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	s.opts.Ops(ev)
}

func (s *Supervisor) setStatus(t Target, st Status) {
	s.mu.Lock()
	s.statuses[t.Name] = st
	s.mu.Unlock()
}

func (s *Supervisor) recordSkip(r *runner, msg string) {
	s.setStatus(r.target, Status{
		Name:      r.target.Name,
		Module:    r.target.Module,
		Running:   false,
		Skipped:   true,
		LastError: msg,
	})
	s.emitOps(OpsEvent{
		Time:    s.opts.Now(),
		Level:   "warn",
		Probe:   r.target.Name,
		Code:    "probe_skipped",
		Message: msg,
	})
}

func (s *Supervisor) Statuses() []Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Status, 0, len(s.statuses))
	for _, st := range s.statuses {
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

type runner struct {
	target           Target
	proc             Process
	startedAt        time.Time
	sig              fileSig
	hasSig           bool
	skipped          bool
	stopped          bool
	restartScheduled bool
}

type procExit struct {
	r    *runner
	proc Process
	err  error
	at   time.Time
}

func (s *Supervisor) launch(ctx context.Context, r *runner, exits chan<- procExit, wg *sync.WaitGroup, records chan<- ecapture.Record) error {
	args := BuildArgs(r.target, s.cfg)
	proc, err := s.opts.Spawner.Start(ctx, s.cfg.EcapBin, args)
	if err != nil {
		return err
	}
	r.proc = proc
	r.startedAt = s.opts.Now()
	if r.target.Module == "gotls" {
		if fi, err := s.opts.Stat(r.target.ELFPath); err == nil {
			r.sig = sigOf(fi)
			r.hasSig = true
		}
	}
	s.setStatus(r.target, Status{
		Name:    r.target.Name,
		Module:  r.target.Module,
		Running: true,
		PID:     proc.PID(),
	})
	s.emitOps(OpsEvent{
		Time:  s.opts.Now(),
		Level: "info",
		Probe: r.target.Name,
		Code:  "probe_started",
	})
	wg.Add(3)
	go func() {
		defer wg.Done()
		s.pumpStdout(ctx, r.target.Name, proc, records)
	}()
	go func() {
		defer wg.Done()
		s.pumpStderr(ctx, r.target.Name, proc)
	}()
	go func() {
		defer wg.Done()
		s.waitProc(ctx, r, proc, exits)
	}()
	return nil
}

func (s *Supervisor) pumpStdout(ctx context.Context, probeName string, proc Process, records chan<- ecapture.Record) {
	rc := proc.Stdout()
	if rc == nil {
		return
	}
	defer rc.Close()
	p := ecapture.NewParser(rc)
	for {
		rec, err := p.Next()
		if err != nil {
			return
		}
		rec.Probe = probeName
		if records == nil {
			continue
		}
		select {
		case records <- *rec:
		case <-ctx.Done():
			return
		}
	}
}

func (s *Supervisor) pumpStderr(ctx context.Context, probeName string, proc Process) {
	rc := proc.Stderr()
	if rc == nil {
		return
	}
	defer rc.Close()
	sc := bufio.NewScanner(rc)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		level := "info"
		low := strings.ToLower(line)
		if strings.Contains(low, "error") || strings.Contains(low, "fatal") {
			level = "warn"
		}
		if len(line) > 500 {
			line = line[:500]
		}
		s.emitOps(OpsEvent{
			Time:    s.opts.Now(),
			Level:   level,
			Probe:   probeName,
			Code:    "probe_log",
			Message: line,
		})
	}
}

func (s *Supervisor) waitProc(ctx context.Context, r *runner, proc Process, exits chan<- procExit) {
	err := proc.Wait()
	select {
	case exits <- procExit{r: r, proc: proc, err: err, at: s.opts.Now()}:
	case <-ctx.Done():
	}
}

func (s *Supervisor) shutdown(runners []*runner) {
	for _, r := range runners {
		if r.proc != nil {
			_ = r.proc.Kill()
		}
	}
}

func waitGroupTimeout(wg *sync.WaitGroup, timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func (s *Supervisor) Run(ctx context.Context, records chan<- ecapture.Record) error {
	targets := Targets(s.cfg, s.gotls)
	runners := make([]*runner, 0, len(targets))
	exits := make(chan procExit, 64)
	restarts := make(chan *runner, 64)
	var wg sync.WaitGroup

	for _, t := range targets {
		r := &runner{target: t}
		runners = append(runners, r)
		s.setStatus(t, Status{Name: t.Name, Module: t.Module})
		if t.Module == "gotls" {
			fi, err := s.opts.Stat(t.ELFPath)
			if err != nil {
				if !t.Optional {
					return fmt.Errorf("stat probe binary %s: %w", t.ELFPath, err)
				}
				r.skipped = true
				s.recordSkip(r, err.Error())
				continue
			}
			r.sig = sigOf(fi)
			r.hasSig = true
		}
		if err := s.launch(ctx, r, exits, &wg, records); err != nil {
			if !t.Optional {
				return fmt.Errorf("start probe %s: %w", t.Name, err)
			}
			r.skipped = true
			s.recordSkip(r, err.Error())
		}
	}

	ticker := time.NewTicker(s.opts.StatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.shutdown(runners)
			waitGroupTimeout(&wg, time.Second)
			return nil
		case ev := <-exits:
			if ctx.Err() != nil {
				continue
			}
			r := ev.r
			if r.proc != ev.proc {
				continue
			}
			r.proc = nil
			errMsg := "exited"
			if ev.err != nil {
				errMsg = ev.err.Error()
			}
			uptime := ev.at.Sub(r.startedAt)
			if uptime < s.opts.StartupGrace {
				if r.target.Optional {
					r.stopped = true
					r.skipped = true
					s.recordSkip(r, errMsg)
					continue
				}
				s.shutdown(runners)
				waitGroupTimeout(&wg, time.Second)
				return fmt.Errorf("probe %s exited during startup: %v", r.target.Name, ev.err)
			}
			s.emitOps(OpsEvent{
				Time:    s.opts.Now(),
				Level:   "warn",
				Probe:   r.target.Name,
				Code:    "probe_exited",
				Message: errMsg,
			})
			s.setStatus(r.target, Status{
				Name:      r.target.Name,
				Module:    r.target.Module,
				Running:   false,
				LastError: errMsg,
			})
			if !r.restartScheduled {
				r.restartScheduled = true
				go func(rr *runner) {
					timer := time.NewTimer(s.opts.Backoff)
					defer timer.Stop()
					select {
					case <-ctx.Done():
						return
					case <-timer.C:
						select {
						case restarts <- rr:
						case <-ctx.Done():
						}
					}
				}(r)
			}
		case r := <-restarts:
			r.restartScheduled = false
			if r.proc != nil || r.stopped || ctx.Err() != nil {
				continue
			}
			if r.target.Module == "gotls" {
				fi, err := s.opts.Stat(r.target.ELFPath)
				if err != nil {
					if !r.skipped {
						r.skipped = true
						s.recordSkip(r, err.Error())
					}
					continue
				}
				r.sig = sigOf(fi)
				r.hasSig = true
			}
			if err := s.launch(ctx, r, exits, &wg, records); err != nil {
				if !r.target.Optional {
					s.shutdown(runners)
					waitGroupTimeout(&wg, time.Second)
					return fmt.Errorf("start probe %s: %w", r.target.Name, err)
				}
				r.skipped = true
				s.recordSkip(r, err.Error())
				continue
			}
			r.skipped = false
		case <-ticker.C:
			for _, r := range runners {
				if r.target.Module != "gotls" || r.stopped {
					continue
				}
				if r.proc == nil {
					if !r.skipped {
						continue
					}
					fi, err := s.opts.Stat(r.target.ELFPath)
					if err != nil {
						continue
					}
					if err := s.launch(ctx, r, exits, &wg, records); err != nil {
						continue
					}
					r.skipped = false
					r.sig = sigOf(fi)
					r.hasSig = true
					continue
				}
				fi, err := s.opts.Stat(r.target.ELFPath)
				if err != nil {
					continue
				}
				sig := sigOf(fi)
				if !r.hasSig || sig != r.sig {
					oldProc := r.proc
					r.proc = nil
					if oldProc != nil {
						_ = oldProc.Kill()
					}
					s.emitOps(OpsEvent{
						Time:    s.opts.Now(),
						Level:   "info",
						Probe:   r.target.Name,
						Code:    "binary_changed",
						Message: "probe_restart",
					})
					s.setStatus(r.target, Status{
						Name:   r.target.Name,
						Module: r.target.Module,
					})
					r.sig = sig
					r.hasSig = true
					if err := s.launch(ctx, r, exits, &wg, records); err != nil {
						if !r.target.Optional {
							s.shutdown(runners)
							waitGroupTimeout(&wg, time.Second)
							return fmt.Errorf("restart probe %s: %w", r.target.Name, err)
						}
						r.skipped = true
						s.recordSkip(r, err.Error())
						continue
					}
					r.skipped = false
				}
			}
		}
	}
}
