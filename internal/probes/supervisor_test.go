package probes

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/ecapture"
)

type fakeProc struct {
	pid      int
	stdoutR  *io.PipeReader
	stdoutW  *io.PipeWriter
	stderrR  *io.PipeReader
	stderrW  *io.PipeWriter
	exited   chan struct{}
	waitErr  error
	finishOn sync.Once
}

func newFakeProc(pid int) *fakeProc {
	or, ow := io.Pipe()
	er, ew := io.Pipe()
	return &fakeProc{
		pid:     pid,
		stdoutR: or,
		stdoutW: ow,
		stderrR: er,
		stderrW: ew,
		exited:  make(chan struct{}),
	}
}

func (p *fakeProc) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeProc) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakeProc) PID() int              { return p.pid }
func (p *fakeProc) Wait() error           { <-p.exited; return p.waitErr }
func (p *fakeProc) Kill() error           { p.finish(nil); return nil }
func (p *fakeProc) finish(err error) {
	p.finishOn.Do(func() {
		p.waitErr = err
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		close(p.exited)
	})
}

type spawnFn func(ctx context.Context, bin string, args []string) (Process, error)

func (f spawnFn) Start(ctx context.Context, bin string, args []string) (Process, error) {
	return f(ctx, bin, args)
}

type opCollector struct {
	mu     sync.Mutex
	events []OpsEvent
}

func (o *opCollector) add(ev OpsEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, ev)
}

func (o *opCollector) snapshot() []OpsEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]OpsEvent, len(o.events))
	copy(out, o.events)
	return out
}

func hasOp(events []OpsEvent, probe, code string) bool {
	for _, ev := range events {
		if ev.Probe == probe && (ev.Code == code || strings.Contains(ev.Message, code)) {
			return true
		}
	}
	return false
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func runSupervisor(t *testing.T, sup *Supervisor, records chan ecapture.Record) func() error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- sup.Run(ctx, records) }()
	return func() error {
		cancel()
		select {
		case err := <-errCh:
			return err
		case <-time.After(3 * time.Second):
			t.Fatal("Run did not return after cancel")
			return nil
		}
	}
}

func TestRunRequiredStartFailure(t *testing.T) {
	spawner := spawnFn(func(ctx context.Context, bin string, args []string) (Process, error) {
		return nil, errors.New("boom")
	})
	sup := NewSupervisor(config.Defaults(), nil, Options{Spawner: spawner})
	if err := sup.Run(context.Background(), make(chan ecapture.Record, 4)); err == nil {
		t.Fatal("required probe start failure must return error")
	}
}

func TestRunSkipsMissingGotls(t *testing.T) {
	cfg := config.Defaults()
	gotls := []string{"/nonexistent/agent"}
	ops := &opCollector{}
	spawner := spawnFn(func(ctx context.Context, bin string, args []string) (Process, error) {
		return newFakeProc(100), nil
	})
	sup := NewSupervisor(cfg, gotls, Options{Spawner: spawner, Ops: ops.add})
	stop := runSupervisor(t, sup, make(chan ecapture.Record, 4))
	var gotlsName string
	waitFor(t, 2*time.Second, func() bool {
		for _, st := range sup.Statuses() {
			if st.Module == "gotls" {
				gotlsName = st.Name
			}
		}
		var tlsRunning, gotlsSkipped bool
		for _, st := range sup.Statuses() {
			if st.Name == "tls" && st.Running {
				tlsRunning = true
			}
			if st.Module == "gotls" && st.Skipped {
				gotlsSkipped = true
			}
		}
		return tlsRunning && gotlsSkipped
	}, "tls running and gotls skipped")
	if err := stop(); err != nil {
		t.Fatalf("Run returned %v", err)
	}
	if !hasOp(ops.snapshot(), gotlsName, "probe_skipped") {
		t.Fatalf("missing probe_skipped op: %+v", ops.snapshot())
	}
	statuses := sup.Statuses()
	var tlsRunning, gotlsSkipped bool
	for _, st := range statuses {
		if st.Name == "tls" && st.Running {
			tlsRunning = true
		}
		if st.Module == "gotls" && st.Skipped {
			gotlsSkipped = true
		}
	}
	if !tlsRunning || !gotlsSkipped {
		t.Fatalf("statuses after run: %+v", statuses)
	}
}

func TestRunForwardsRecords(t *testing.T) {
	var mt sync.Mutex
	var out *fakeProc
	spawner := spawnFn(func(ctx context.Context, bin string, args []string) (Process, error) {
		p := newFakeProc(200)
		mt.Lock()
		out = p
		mt.Unlock()
		go func() {
			line := "[log_type=event capture_format=text module=tls] [2026-12-19T10:00:00Z] http/1.1 request 10.0.0.2:55555 -> 1.2.3.4:443 pid=42 pname=\"crush\" connection=\"c1\" kind=stream_chunk offset=0 length=5 encoding=hex metadata={}\n68656c6c6f\n\n"
			_, _ = io.WriteString(p.stdoutW, line)
		}()
		return p, nil
	})
	sup := NewSupervisor(config.Defaults(), nil, Options{Spawner: spawner})
	records := make(chan ecapture.Record, 8)
	stop := runSupervisor(t, sup, records)
	select {
	case rec := <-records:
		if rec.ConnectionID != "c1" || string(rec.Data) != "hello" {
			t.Fatalf("record = %+v", rec)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for record")
	}
	if err := stop(); err != nil {
		t.Fatalf("Run returned %v", err)
	}
	_ = out
}

func TestRunRestartsAfterExit(t *testing.T) {
	var mu sync.Mutex
	spawnCount := 0
	ops := &opCollector{}
	spawner := spawnFn(func(ctx context.Context, bin string, args []string) (Process, error) {
		mu.Lock()
		spawnCount++
		n := spawnCount
		mu.Unlock()
		p := newFakeProc(300 + n)
		if n == 1 {
			go func() {
				time.Sleep(35 * time.Millisecond)
				p.finish(nil)
			}()
		}
		return p, nil
	})
	sup := NewSupervisor(config.Defaults(), nil, Options{
		Spawner:      spawner,
		Ops:          ops.add,
		StartupGrace: 20 * time.Millisecond,
		Backoff:      10 * time.Millisecond,
	})
	stop := runSupervisor(t, sup, make(chan ecapture.Record, 4))
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return spawnCount >= 2
	}, "second spawn after exit")
	if !hasOp(ops.snapshot(), "tls", "probe_exited") {
		t.Fatalf("missing probe_exited op: %+v", ops.snapshot())
	}
	if err := stop(); err != nil {
		t.Fatalf("Run returned %v", err)
	}
}

func TestRunRestartsGotlsOnBinaryChange(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "agent")
	if err := os.WriteFile(bin, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Probes.TLS = false
	gotls := []string{bin}
	var mu sync.Mutex
	spawnCount := 0
	ops := &opCollector{}
	spawner := spawnFn(func(ctx context.Context, b string, args []string) (Process, error) {
		mu.Lock()
		spawnCount++
		n := spawnCount
		mu.Unlock()
		return newFakeProc(400 + n), nil
	})
	sup := NewSupervisor(cfg, gotls, Options{
		Spawner:      spawner,
		Ops:          ops.add,
		StatInterval: 10 * time.Millisecond,
		StartupGrace: time.Second,
		Backoff:      time.Second,
	})
	stop := runSupervisor(t, sup, make(chan ecapture.Record, 4))
	probeName := "gotls:" + bin
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return spawnCount >= 1
	}, "first gotls spawn")
	waitFor(t, 2*time.Second, func() bool {
		return hasOp(ops.snapshot(), probeName, "probe_started")
	}, "probe_started op")
	tmp := bin + ".new"
	if err := os.WriteFile(tmp, []byte("v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, bin); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return spawnCount >= 2
	}, "second gotls spawn after binary change")
	if !hasOp(ops.snapshot(), probeName, "binary_changed") {
		t.Fatalf("missing binary_changed op: %+v", ops.snapshot())
	}
	if err := stop(); err != nil {
		t.Fatalf("Run returned %v", err)
	}
}

func TestRunGotlsPathFromSuppliedList(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "agent")
	if err := os.WriteFile(bin, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Probes.TLS = false
	ops := &opCollector{}
	spawner := spawnFn(func(ctx context.Context, b string, args []string) (Process, error) {
		return newFakeProc(410), nil
	})
	sup := NewSupervisor(cfg, []string{bin}, Options{Spawner: spawner, Ops: ops.add, StartupGrace: time.Second})
	stop := runSupervisor(t, sup, make(chan ecapture.Record, 4))
	name := "gotls:" + bin
	waitFor(t, 2*time.Second, func() bool {
		return hasOp(ops.snapshot(), name, "probe_started")
	}, "probe_started for supplied gotls path")
	var started bool
	for _, st := range sup.Statuses() {
		if st.Name == name {
			started = true
		}
	}
	if !started {
		t.Fatalf("started target list missing %q: %+v", name, sup.Statuses())
	}
	if err := stop(); err != nil {
		t.Fatalf("Run returned %v", err)
	}
}

func TestExecSpawnerProcessLifecycle(t *testing.T) {
	sp := execSpawner{}
	p, err := sp.Start(context.Background(), "sh", []string{"-c", "printf 'out\\n'; printf 'err\\n' >&2; sleep 5"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := bufio.NewReader(p.Stdout()).ReadString('\n')
	if err != nil || out != "out\n" {
		t.Fatalf("stdout = %q, %v", out, err)
	}
	errLine, err := bufio.NewReader(p.Stderr()).ReadString('\n')
	if err != nil || errLine != "err\n" {
		t.Fatalf("stderr = %q, %v", errLine, err)
	}
	if p.PID() <= 0 {
		t.Fatalf("pid = %d", p.PID())
	}
	if err := p.Kill(); err != nil {
		t.Fatalf("kill: %v", err)
	}
	_ = p.Wait()
}

func TestExecProcessZeroValue(t *testing.T) {
	p := &execProcess{}
	if p.Stdout() != nil || p.Stderr() != nil || p.PID() != 0 {
		t.Fatal("zero execProcess accessors should be empty")
	}
	if err := p.Kill(); err != nil {
		t.Fatalf("zero Kill = %v", err)
	}
}

func TestRunPumpStderrWarnAndTruncation(t *testing.T) {
	long := "ERROR " + strings.Repeat("x", 600)
	spawner := spawnFn(func(ctx context.Context, bin string, args []string) (Process, error) {
		p := newFakeProc(501)
		go func() {
			_, _ = io.WriteString(p.stderrW, "\n"+long+"\n")
		}()
		return p, nil
	})
	ops := &opCollector{}
	sup := NewSupervisor(config.Defaults(), nil, Options{Spawner: spawner, Ops: ops.add})
	stop := runSupervisor(t, sup, make(chan ecapture.Record, 4))
	waitFor(t, 2*time.Second, func() bool {
		for _, ev := range ops.snapshot() {
			if ev.Probe == "tls" && ev.Code == "probe_log" {
				return true
			}
		}
		return false
	}, "probe_log op")
	if err := stop(); err != nil {
		t.Fatalf("Run returned %v", err)
	}
	var found bool
	for _, ev := range ops.snapshot() {
		if ev.Probe == "tls" && ev.Code == "probe_log" {
			found = true
			if ev.Level != "warn" || len(ev.Message) != 500 {
				t.Fatalf("probe_log event = %+v", ev)
			}
		}
	}
	if !found {
		t.Fatal("probe_log event not captured")
	}
}

func TestRunRequiredProbeExitsDuringStartup(t *testing.T) {
	spawner := spawnFn(func(ctx context.Context, bin string, args []string) (Process, error) {
		p := newFakeProc(502)
		go func() {
			time.Sleep(5 * time.Millisecond)
			p.finish(errors.New("crashed"))
		}()
		return p, nil
	})
	sup := NewSupervisor(config.Defaults(), nil, Options{Spawner: spawner, StartupGrace: time.Second})
	err := sup.Run(context.Background(), make(chan ecapture.Record, 4))
	if err == nil || !strings.Contains(err.Error(), "exited during startup") {
		t.Fatalf("Run error = %v", err)
	}
}

func TestRunOptionalProbeExitsDuringStartup(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "agent")
	if err := os.WriteFile(bin, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Probes.TLS = false
	gotls := []string{bin}
	ops := &opCollector{}
	spawner := spawnFn(func(ctx context.Context, b string, args []string) (Process, error) {
		p := newFakeProc(503)
		go func() {
			time.Sleep(5 * time.Millisecond)
			p.finish(errors.New("bad binary"))
		}()
		return p, nil
	})
	sup := NewSupervisor(cfg, gotls, Options{Spawner: spawner, Ops: ops.add, StartupGrace: time.Second, StatInterval: 10 * time.Millisecond})
	stop := runSupervisor(t, sup, make(chan ecapture.Record, 4))
	name := "gotls:" + bin
	waitFor(t, 2*time.Second, func() bool {
		return hasOp(ops.snapshot(), name, "probe_skipped")
	}, "optional startup skip")
	if err := stop(); err != nil {
		t.Fatalf("Run returned %v", err)
	}
	statuses := sup.Statuses()
	if len(statuses) != 1 || !statuses[0].Skipped || statuses[0].Running {
		t.Fatalf("statuses = %+v", statuses)
	}
}

func TestRunSkippedGotlsStartsWhenBinaryAppears(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "late-agent")
	cfg := config.Defaults()
	cfg.Probes.TLS = false
	gotls := []string{bin}
	var mu sync.Mutex
	spawnCount := 0
	ops := &opCollector{}
	spawner := spawnFn(func(ctx context.Context, b string, args []string) (Process, error) {
		mu.Lock()
		spawnCount++
		n := spawnCount
		mu.Unlock()
		return newFakeProc(600 + n), nil
	})
	sup := NewSupervisor(cfg, gotls, Options{
		Spawner:      spawner,
		Ops:          ops.add,
		StatInterval: 10 * time.Millisecond,
		StartupGrace: time.Second,
		Backoff:      time.Second,
	})
	stop := runSupervisor(t, sup, make(chan ecapture.Record, 4))
	name := "gotls:" + bin
	waitFor(t, 2*time.Second, func() bool {
		return hasOp(ops.snapshot(), name, "probe_skipped")
	}, "initial skip")
	if err := os.WriteFile(bin, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return spawnCount >= 1
	}, "gotls launch after binary appears")
	waitFor(t, 2*time.Second, func() bool {
		return hasOp(ops.snapshot(), name, "probe_started")
	}, "probe_started after appearance")
	if err := stop(); err != nil {
		t.Fatalf("Run returned %v", err)
	}
}
