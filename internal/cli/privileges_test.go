package cli

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nlm/aicapture/internal/config"
)

// TestMain keeps the tests from starting themselves again as nobody.
func TestMain(m *testing.M) {
	dropRoot = func([]string, bool) error { return nil }
	os.Exit(m.Run())
}

func TestRootIsGivenUpUnlessAskedNotTo(t *testing.T) {
	path := writeEmptyConfig(t)
	t.Setenv("AICAPTURE_CONFIG", path)
	var calls [][]string
	old := dropRoot
	defer func() { dropRoot = old }()
	attaches := false
	dropRoot = func(args []string, attach bool) error {
		calls, attaches = append(calls, args[1:]), attach
		return errors.New("no way")
	}
	var stderr bytes.Buffer
	// The new process isn't root, and would look for its settings elsewhere.
	warning := giveUpRoot(config.Config{}, "tui", "all", "", []string{"--since", "1h"}, &stderr)
	if want := "tui --config " + path + " --since 1h"; len(calls) != 1 || strings.Join(calls[0], " ") != want {
		t.Fatalf("started again with %q, want %q", calls, want)
	}
	if !strings.Contains(warning, "no way") || !strings.Contains(stderr.String(), warning) {
		t.Errorf("warning %q, printed %q", warning, stderr.String())
	}
	if warning := giveUpRoot(config.Config{KeepRoot: true}, "tui", "all", "", nil, &stderr); warning != "" || len(calls) != 1 {
		t.Errorf("not asked to: %q, %q", warning, calls)
	}
	for mode, want := range map[string]bool{captureModeAll: true, captureModeInference: true, captureModeTraffic: false} {
		if giveUpRoot(config.Config{}, "capture", mode, "", nil, &stderr); attaches != want {
			t.Errorf("mode %s: keeps the right to attach probes: %v", mode, attaches)
		}
	}
}

func TestKeepRootFlag(t *testing.T) {
	var stderr bytes.Buffer
	parsed, code := parseTUIArgs([]string{"--keep-root"}, &stderr)
	if code != 0 {
		t.Fatal(stderr.String())
	}
	cfg := config.Defaults()
	if cfg.KeepRoot {
		t.Error("root is kept by default")
	}
	applyTUIOverrides(&cfg, parsed)
	if !cfg.KeepRoot {
		t.Error("the flag has no effect")
	}
}

func TestDoctorChecksWhatProbesNeed(t *testing.T) {
	cfg := config.Defaults()
	for caps, ok := range map[uint64]bool{1<<39 | 1<<38 | 1<<19 | 1<<12: false, 1<<39 | 1<<38 | 1<<21 | 1<<19 | 1<<12: true} {
		found := false
		for _, r := range RunChecks(cfg, resolvedSet(t, cfg, noLookup), DoctorEnv{UID: 1000, CapEff: caps}) {
			if r.Name == "attach probes" {
				found = true
				if r.OK != ok || r.Required || !strings.Contains(r.Detail, "CAP_SYS_ADMIN") {
					t.Errorf("%x: %+v", caps, r)
				}
			}
		}
		if !found {
			t.Errorf("%x: not checked", caps)
		}
	}
}

func TestDoctorChecksTracefs(t *testing.T) {
	cfg := config.Defaults()
	env := DoctorEnv{UID: 1000, CapEff: 1<<39 | 1<<38 | 1<<19 | 1<<12, Getenv: func(string) string { return "" },
		Stat: func(path string) (os.FileInfo, error) {
			if strings.HasPrefix(path, "/sys/kernel/tracing") {
				return nil, os.ErrPermission
			}
			return os.Stat("/")
		}}
	for _, r := range RunChecks(cfg, resolvedSet(t, cfg, noLookup), env) {
		if r.Name == "tracefs" {
			if r.OK || r.Required || !strings.Contains(r.Detail, "CAP_DAC_READ_SEARCH") {
				t.Errorf("got %+v", r)
			}
			return
		}
	}
	t.Error("not checked")
}
