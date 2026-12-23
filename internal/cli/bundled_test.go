package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/nlm/aicapture/internal/bundledtls"
	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/profiles"
)

func TestDoctorTellsHowEachAgentIsRead(t *testing.T) {
	cfg := config.Defaults()
	cfg.Profiles = map[string]config.Profile{}
	for _, name := range []string{"go", "bun", "odd", "plain", "absent"} {
		cfg.Profiles[name] = config.Profile{Executables: []string{name}}
	}
	set, err := profiles.Resolve(cfg, nil, func(name string) (string, error) { return "", errors.New("none") })
	if err != nil {
		t.Fatal(err)
	}
	results := checkCoverage(set, coverageEnv{
		lookPath: func(name string) (string, error) {
			if name == "absent" {
				return "", errors.New("not found")
			}
			return "/bin/" + name, nil
		},
		isGo: func(path string) bool { return path == "/bin/go" },
		locate: func(path string) ([]bundledtls.Target, error) {
			switch path {
			case "/bin/bun":
				return []bundledtls.Target{{Library: bundledtls.BoringSSL}}, nil
			case "/bin/odd":
				return nil, bundledtls.ErrNotFound
			}
			return nil, bundledtls.ErrNoLibrary
		},
	})
	want := map[string]string{
		"go":    "decoded",
		"bun":   "decoded (bundled boringssl)",
		"odd":   "traffic only",
		"plain": "decoded if it uses the system's OpenSSL",
	}
	if len(results) != len(want) {
		t.Fatalf("results = %+v", results)
	}
	for _, r := range results {
		name := strings.TrimPrefix(r.Name, "coverage:")
		if !strings.HasPrefix(r.Detail, want[name]) || r.Required || r.OK == (name == "odd") {
			t.Errorf("%+v, want %q", r, want[name])
		}
	}
}
