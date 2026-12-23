package probes

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nlm/aicapture/internal/config"
)

func absOf(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestTargetsDefault(t *testing.T) {
	got := Targets(config.Defaults(), nil)
	want := []Target{{Name: "tls", Module: "tls", Optional: false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %+v, want %+v", got, want)
	}
}

func TestTargetsGotlsDedupAndAbs(t *testing.T) {
	cfg := config.Defaults()
	abs := absOf(t, "./bin/crush")
	cfg.Probes = config.Probes{TLS: false, GnuTLS: true}
	got := Targets(cfg, []string{"./bin/crush", abs})
	want := []Target{
		{Name: "gotls:" + abs, Module: "gotls", ELFPath: abs, Optional: true},
		{Name: "gnutls", Module: "gnutls", Optional: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %+v, want %+v", got, want)
	}
}

func TestBuildArgsTLS(t *testing.T) {
	args := BuildArgs(Target{Name: "tls", Module: "tls"}, config.Defaults())
	want := []string{"tls", "--model", "text", "--text-source", "pcapng", "--text-raw", "tcp port 443"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
	cfg := config.Defaults()
	cfg.Interface = "eth0"
	cfg.Filter = "tcp port 443 or tcp port 8443"
	args = BuildArgs(Target{Name: "tls", Module: "tls"}, cfg)
	want = []string{"tls", "--model", "text", "--text-source", "pcapng", "--text-raw", "-i", "eth0", "tcp port 443 or tcp port 8443"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
	cfg.Filter = ""
	args = BuildArgs(Target{Name: "tls", Module: "tls"}, cfg)
	want = []string{"tls", "--model", "text", "--text-source", "pcapng", "--text-raw", "-i", "eth0"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args without filter = %v, want %v", args, want)
	}
	for _, arg := range args {
		if arg == "--pid" || arg == "--cgroup_path" {
			t.Fatalf("args must not include %s: %v", arg, args)
		}
	}
}

func TestTargetsSuppliedGotlsPath(t *testing.T) {
	cfg := config.Defaults()
	cfg.Probes.TLS = false
	got := Targets(cfg, []string{"/usr/bin/crush"})
	want := []Target{{Name: "gotls:/usr/bin/crush", Module: "gotls", ELFPath: "/usr/bin/crush", Optional: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %+v, want %+v", got, want)
	}
}

func TestBuildArgsGotls(t *testing.T) {
	target := Target{Name: "gotls:/usr/bin/crush", Module: "gotls", ELFPath: "/usr/bin/crush", Optional: true}
	args := BuildArgs(target, config.Defaults())
	wantPrefix := []string{"gotls", "--elfpath", "/usr/bin/crush", "--model", "text", "--text-source", "pcapng", "--text-raw"}
	if len(args) < len(wantPrefix) || !reflect.DeepEqual(args[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("args = %v, want prefix %v", args, wantPrefix)
	}
}
