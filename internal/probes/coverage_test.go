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

	"aicapture/internal/config"
	"aicapture/internal/ecapture"
)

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
	sup := NewSupervisor(config.Defaults(), Options{Spawner: spawner, Ops: ops.add})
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
	sup := NewSupervisor(config.Defaults(), Options{Spawner: spawner, StartupGrace: time.Second})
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
	cfg.Probes.GoTLS = []string{bin}
	ops := &opCollector{}
	spawner := spawnFn(func(ctx context.Context, b string, args []string) (Process, error) {
		p := newFakeProc(503)
		go func() {
			time.Sleep(5 * time.Millisecond)
			p.finish(errors.New("bad binary"))
		}()
		return p, nil
	})
	sup := NewSupervisor(cfg, Options{Spawner: spawner, Ops: ops.add, StartupGrace: time.Second, StatInterval: 10 * time.Millisecond})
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
	cfg.Probes.GoTLS = []string{bin}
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
	sup := NewSupervisor(cfg, Options{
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
