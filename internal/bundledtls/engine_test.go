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

	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/probes"
)

type fakeAttacher struct {
	mu       sync.Mutex
	attached map[string]int
	fail     error
	total    int
}

func (f *fakeAttacher) attach(path string, _ []Target) (func(), error) {
	path = realPath(path)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	f.attached[path]++
	f.total++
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
	swapped, edited := write("swapped", "55555"), write("edited", "666666")
	synctest.Test(t, func(t *testing.T) {
		att := &fakeAttacher{attached: map[string]int{}}
		var mu sync.Mutex
		swapDone, editDone := false, false
		var ops []probes.OpsEvent
		programs := []Program{{"claude", good, good}, {"claude", good, good}, {"claude", old, old}, {"claude", swapped, swapped}, {"claude", edited, edited}, {"codex", odd, odd}, {"crush", plain, plain}, {"gone", "/missing", "/missing"}}
		e := NewEngine(func() []Program { mu.Lock(); defer mu.Unlock(); return programs }, func(ev probes.OpsEvent) { ops = append(ops, ev) })
		e.open = func() (attacher, error) { return att, nil }
		e.locate = func(path string) ([]Target, error) {
			path = realPath(path)
			if path == swapped && !swapDone {
				// An update, between looking and attaching.
				swapDone = true
				if err := errors.Join(os.Remove(swapped), os.WriteFile(swapped, []byte("a new version"), 0o755), os.Chtimes(swapped, time.Time{}, time.Unix(1, 0))); err != nil {
					t.Error(err)
				}
			}
			if path == edited && !editDone {
				editDone = true
				if err := os.WriteFile(edited, []byte("edited in place"), 0o755); err != nil {
					t.Error(err)
				}
			}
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
		if n := att.count(swapped); n != 1 {
			t.Fatalf("attached to the updated program %d times", n)
		}
		if n := att.count(swapped + " (deleted)"); n != 0 {
			t.Fatal("still attached to the replaced program")
		}
		if n := att.count(edited); n != 1 {
			t.Fatalf("attached to the edited program %d times, want only after it settled", n)
		}
		// good, both versions of swapped, and edited only once it was final
		if att.total != 4 {
			t.Fatalf("attached %d times in all", att.total)
		}
		st := e.Statuses()
		if len(st) != 2 || st[0].Name != "bundled:claude" || !st[0].Running || st[1].Name != "bundled:codex" || !st[1].Skipped || st[1].LastError == "" {
			t.Fatalf("statuses = %+v", st)
		}
		if len(ops) < 3 || ops[0].Code != "probe_started" || ops[1].Code != "version_skipped" {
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

func TestEngineRechecksWhatItCouldNotRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		var programs []Program
		for _, name := range []string{"good", "bad"} {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte(name), 0o755); err != nil {
				t.Fatal(err)
			}
			programs = append(programs, Program{Agent: name, Path: path, Open: path})
		}
		var mu sync.Mutex
		looked := map[string]int{}
		att := &fakeAttacher{attached: map[string]int{}}
		e := NewEngine(func() []Program { return programs }, func(probes.OpsEvent) {})
		e.open = func() (attacher, error) { return att, nil }
		e.locate = func(path string) ([]Target, error) {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			looked[string(b)]++
			if string(b) == "bad" && looked["bad"] == 1 {
				return nil, errors.New("no")
			}
			return []Target{{Library: BoringSSL}}, nil
		}
		recheck := make(chan struct{})
		e.Recheck = recheck
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- e.Run(ctx, make(chan ecapture.Record)) }()
		synctest.Wait()
		if st := e.Statuses(); !st[0].Skipped || !st[1].Running {
			t.Fatalf("statuses = %+v", st)
		}
		recheck <- struct{}{}
		synctest.Wait()
		if st := e.Statuses(); !st[0].Running || looked["good"] != 1 || looked["bad"] != 2 || att.total != 2 {
			t.Fatalf("statuses = %+v, looked %v", st, looked)
		}
		cancel()
		<-done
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

// realPath undoes the engine's use of open files.
func realPath(path string) string {
	if target, err := os.Readlink(path); err == nil {
		return target
	}
	return path
}
