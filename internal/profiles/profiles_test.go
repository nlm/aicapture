package profiles

import (
	"os"
	"testing"

	"github.com/nlm/aicapture/internal/config"
)

type fakeLookup map[string]string

func (f fakeLookup) Lookup(name string) (string, error) {
	if path, ok := f[name]; ok {
		return path, nil
	}
	if info, err := os.Stat(name); err == nil && !info.IsDir() {
		return name, nil
	}
	return "", os.ErrNotExist
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func mustResolve(t *testing.T, cfg config.Config, selected []string) *Set {
	t.Helper()
	s, err := Resolve(cfg, selected, fakeLookup{}.Lookup)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestResolveSelectionAndGoTLS(t *testing.T) {
	cfg := config.Defaults()
	cfg.Profiles["myagent"] = config.Profile{Executables: []string{"myagent"}}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Profiles["gotest"] = config.Profile{Executables: []string{exe}} // test binary is a Go ELF
	lookup := fakeLookup{"crush": "/usr/bin/crush"}
	s, err := Resolve(cfg, []string{"crush", "gotest"}, lookup.Lookup)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("claude"); ok {
		t.Fatal("unselected profile must not be enabled")
	}
	gotls := s.GoTLSBinaries()
	if !contains(gotls, "/usr/bin/crush") || !contains(gotls, exe) {
		t.Fatalf("gotls = %v, want resolved crush and auto-detected Go test binary", gotls)
	}
	if _, err := Resolve(cfg, []string{"bogus"}, fakeLookup{}.Lookup); err == nil {
		t.Fatal("unknown selected profile must fail")
	}
}

func TestSelectedDisabledProfileRuns(t *testing.T) {
	cfg := config.Defaults()
	f := false
	cfg.Profiles["crush"] = config.Profile{Enabled: &f, Executables: []string{"crush"}, GoTLS: []string{"crush"}}
	if _, ok := mustResolve(t, cfg, nil).Get("crush"); ok {
		t.Fatal("disabled profile enabled by default")
	}
	if _, ok := mustResolve(t, cfg, []string{"crush"}).Get("crush"); !ok {
		t.Fatal("explicitly selected profile must run")
	}
}
