package probes

import (
	"path/filepath"
	"reflect"
	"testing"

	"aicapture/internal/config"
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
	got := Targets(config.Defaults())
	want := []Target{{Name: "tls", Module: "tls", Optional: false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %+v, want %+v", got, want)
	}
}

func TestTargetsGotlsDedupAndAbs(t *testing.T) {
	cfg := config.Defaults()
	abs := absOf(t, "./bin/crush")
	cfg.Probes = config.Probes{TLS: false, GoTLS: []string{"./bin/crush", abs}, GnuTLS: true}
	got := Targets(cfg)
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
	cfg.PID = 77
	cfg.CgroupPath = "/sys/fs/cgroup/agent"
	cfg.Filter = "tcp port 443 or tcp port 8443"
	args = BuildArgs(Target{Name: "tls", Module: "tls"}, cfg)
	want = []string{"tls", "--model", "text", "--text-source", "pcapng", "--text-raw", "-i", "eth0", "--pid", "77", "--cgroup_path", "/sys/fs/cgroup/agent", "tcp port 443 or tcp port 8443"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
	cfg.Filter = ""
	args = BuildArgs(Target{Name: "tls", Module: "tls"}, cfg)
	want = []string{"tls", "--model", "text", "--text-source", "pcapng", "--text-raw", "-i", "eth0", "--pid", "77", "--cgroup_path", "/sys/fs/cgroup/agent"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args without filter = %v, want %v", args, want)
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
