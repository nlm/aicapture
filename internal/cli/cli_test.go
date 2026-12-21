package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeEmptyConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunUnknownSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"bogus"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit=%d, want 2", code)
	}
	if !strings.Contains(strings.ToLower(stderr.String()), "usage") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunUsageVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(nil, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage:") {
		t.Fatalf("no-args exit=%d stderr=%q", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"version"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "aicapture dev") {
		t.Fatalf("version exit=%d stdout=%q", code, stdout.String())
	}
}

func TestUsageOmitsReport(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"report"}, &stdout, &stderr); code != 2 {
		t.Fatalf("report exit = %d, want 2", code)
	}
	if strings.Contains(stderr.String(), "report") {
		t.Fatalf("usage still mentions report: %q", stderr.String())
	}
}

func TestCaptureRejectsSQLiteSink(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"capture", "--sink", "sqlite", "--config", writeEmptyConfig(t)}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "invalid sink") {
		t.Fatalf("exit=%d stderr=%q", code, stderr.String())
	}
}

func TestTUICommandEarlyErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"tui", "--since", "bad"}, &stdout, &stderr); code != 2 {
		t.Fatalf("bad since exit=%d", code)
	}
	for _, args := range [][]string{
		{"tui", "--db", filepath.Join(t.TempDir(), "x.db")},
		{"tui", "--attach", "1234"},
	} {
		stdout.Reset()
		stderr.Reset()
		if code := Run(args, &stdout, &stderr); code != 2 {
			t.Fatalf("%v exit=%d, want 2 (stderr=%q)", args, code, stderr.String())
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"tui", "--profile", "bogus", "--config", writeEmptyConfig(t)}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "unknown profile") {
		t.Fatalf("tui --profile bogus exit=%d stderr=%q", code, stderr.String())
	}
}

func TestParseSince(t *testing.T) {
	cases := map[string]time.Duration{
		"24h": 24 * time.Hour,
		"7d":  7 * 24 * time.Hour,
		"90m": 90 * time.Minute,
	}
	for in, want := range cases {
		got, err := ParseSince(in)
		if err != nil || got != want {
			t.Fatalf("ParseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := ParseSince("x"); err == nil {
		t.Fatal("ParseSince(x) should fail")
	}
	if _, err := ParseSince(""); err == nil {
		t.Fatal("ParseSince(\"\") should fail")
	}
}

func TestResolveConfigFromFlag(t *testing.T) {
	path := writeCLIConfig(t, "filter = \"tcp port 8443\"\n")
	cfg, err := resolveConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Filter != "tcp port 8443" {
		t.Fatalf("filter = %q", cfg.Filter)
	}
	if cfg.Sink != "json" {
		t.Fatalf("default sink = %q, want json", cfg.Sink)
	}
}
