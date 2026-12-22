package bundledtls

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"aicapture/internal/ecapture"
	"aicapture/internal/probes"
)

type fakeAttacher struct {
	mu       sync.Mutex
	attached map[string]int
	fail     error
}

func (f *fakeAttacher) attach(path string, _ []Target) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	f.attached[path]++
	return func() { f.mu.Lock(); f.attached[path]--; f.mu.Unlock() }, nil
}

func (f *fakeAttacher) run(ctx context.Context, _ func(event), _ func(time.Time)) error {
	<-ctx.Done()
	return nil
}
func (f *fakeAttacher) close() {}

func (f *fakeAttacher) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attached[path]
}

func TestEngineFollowsInstalledPrograms(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good, odd, plain, old := write("good", "1"), write("odd", "22"), write("plain", "333"), write("old", "4444")
	synctest.Test(t, func(t *testing.T) {
		att := &fakeAttacher{attached: map[string]int{}}
		var mu sync.Mutex
		var ops []probes.OpsEvent
		programs := []Program{{"claude", good, good}, {"claude", good, good}, {"claude", old, old}, {"codex", odd, odd}, {"crush", plain, plain}, {"gone", "/missing", "/missing"}}
		e := NewEngine(func() []Program { mu.Lock(); defer mu.Unlock(); return programs }, func(ev probes.OpsEvent) { ops = append(ops, ev) })
		e.open = func() (attacher, error) { return att, nil }
		e.locate = func(path string) ([]Target, error) {
			switch path {
			case odd, old:
				return nil, ErrNotFound
			case plain:
				return nil, ErrNoLibrary
			}
			return []Target{{Library: BoringSSL}}, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- e.Run(ctx, make(chan ecapture.Record)) }()
		time.Sleep(3 * scanInterval)
		synctest.Wait()
		if n := att.count(good); n != 1 {
			t.Fatalf("attached %d times", n)
		}
		st := e.Statuses()
		if len(st) != 2 || st[0].Name != "bundled:claude" || !st[0].Running || st[1].Name != "bundled:codex" || !st[1].Skipped || st[1].LastError == "" {
			t.Fatalf("statuses = %+v", st)
		}
		if len(ops) != 3 || ops[0].Code != "probe_started" || ops[2].Code != "probe_skipped" {
			t.Fatalf("ops = %+v", ops)
		}
		mu.Lock()
		programs = nil
		mu.Unlock()
		time.Sleep(2 * scanInterval)
		synctest.Wait()
		if n := att.count(good); n != 0 {
			t.Fatal("probes were left in a program that is gone")
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestEngineReportsThatItCannotStart(t *testing.T) {
	e := NewEngine(func() []Program { return nil }, func(probes.OpsEvent) {})
	want := errors.New("no privileges")
	e.open = func() (attacher, error) { return nil, want }
	if err := e.Run(t.Context(), nil); !errors.Is(err, want) {
		t.Fatalf("err = %v", err)
	}
}
