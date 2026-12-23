package cli

import (
	"bytes"
	"github.com/nlm/aicapture/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/probes"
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
	if code := Run([]string{"version"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "aicapture "+version()) {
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

func TestTUIPreparationIgnoresInvalidSink(t *testing.T) {
	for _, sink := range []string{"sqlite", "bogus"} {
		path := writeCLIConfig(t, "sink = \""+sink+"\"\n")
		cfg, set, matcher, err := prepareTUI(path, nil)
		if err != nil {
			t.Fatalf("prepareTUI with sink %q: %v", sink, err)
		}
		if cfg.Sink != sink {
			t.Fatalf("sink = %q, want %q", cfg.Sink, sink)
		}
		if set == nil || matcher == nil {
			t.Fatalf("prepareTUI returned nil set/matcher for sink %q", sink)
		}
	}

	badProfile := writeCLIConfig(t, "sink = \"sqlite\"\n[profiles.bad]\nenabled = true\n")
	if _, _, _, err := prepareTUI(badProfile, nil); err == nil || !strings.Contains(err.Error(), "profile") {
		t.Fatalf("prepareTUI should still reject invalid core config, got %v", err)
	}
}

func TestCaptureSinkFlagOverridesInvalidConfigSink(t *testing.T) {
	bin := writeFakeEcapture(t, "ecapture", "case \"$*\" in *--help*) echo '--text-raw --text-source pcapng'; exit 0;; esac\nexit 1\n")
	cfgPath := writeCLIConfig(t, "sink = \"sqlite\"\necapture_bin = \""+bin+"\"\n")
	var stdout, stderr bytes.Buffer
	code := Run([]string{"capture", "--sink", "json", "--config", cfgPath}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("capture exit=%d stderr=%q", code, stderr.String())
	}
	if strings.Contains(stderr.String(), "invalid sink") {
		t.Fatalf("--sink json did not override invalid configured sink: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "exited during startup") {
		t.Fatalf("capture did not proceed to startup with --sink json: %q", stderr.String())
	}
}

func TestCaptureModeValidation(t *testing.T) {
	t.Setenv("LANGFUSE_HOST", "")
	t.Setenv("LANGFUSE_PUBLIC_KEY", "")
	t.Setenv("LANGFUSE_SECRET_KEY", "")

	var stdout, stderr bytes.Buffer
	code := Run([]string{"capture", "--mode", "bogus", "--config", writeEmptyConfig(t)}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "mode") {
		t.Fatalf("bogus capture mode exit=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = Run([]string{"capture", "--mode", "traffic", "--sink", "langfuse", "--config", writeEmptyConfig(t)}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "langfuse") || !strings.Contains(stderr.String(), "inference-only") {
		t.Fatalf("traffic langfuse sink exit=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	cfgLangfuse := writeCLIConfig(t, "sink = \"langfuse\"\n")
	code = Run([]string{"capture", "--mode", "traffic", "--config", cfgLangfuse}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "inference-only") {
		t.Fatalf("traffic config langfuse exit=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = Run([]string{"tui", "--mode", "bogus", "--config", writeEmptyConfig(t)}, &stdout, &stderr)
	if code != 1 && code != 2 {
		t.Fatalf("bogus tui mode exit=%d, want 1 or 2 (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "mode") {
		t.Fatalf("bogus tui mode stderr=%q", stderr.String())
	}
}

func TestPrepareTUIMatcherScopesCurrentProcess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := writeCLIConfig(t, "[profiles.selftest]\nenabled = true\nexecutables = [\""+exe+"\"]\n")
	_, _, matcher, err := prepareTUI(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, pid := range matcher.ScopePIDs() {
		if pid == int64(os.Getpid()) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("ScopePIDs = %v, missing current pid %d", matcher.ScopePIDs(), os.Getpid())
	}
}

func TestEngineStatusBoard(t *testing.T) {
	st := live.New(live.Options{})
	board := newStatusState(st)
	board.SetProbes([]probes.Status{
		{Name: "tls", Running: true},
		{Name: "gnutls", Skipped: true, LastError: "not built"},
	})
	board.SetFlow("ok", "flow collector started")
	statuses := st.EngineStatuses()
	byName := make(map[string]live.EngineStatus, len(statuses))
	for _, s := range statuses {
		byName[s.Name] = s
	}
	if byName["tls"].State != "running" || byName["gnutls"].State != "skipped" || byName["gnutls"].Detail != "not built" {
		t.Fatalf("probe statuses = %+v", statuses)
	}
	if byName["flow"].State != "ok" || byName["flow"].Detail != "flow collector started" {
		t.Fatalf("flow status = %+v", statuses)
	}
	board.SetFlow("error", "BTF missing")
	statuses = st.EngineStatuses()
	byName = make(map[string]live.EngineStatus, len(statuses))
	for _, s := range statuses {
		byName[s.Name] = s
	}
	if byName["flow"].State != "error" || byName["flow"].Detail != "BTF missing" {
		t.Fatalf("flow error status = %+v", statuses)
	}
	if byName["tls"].State != "running" {
		t.Fatalf("probe statuses lost after flow update: %+v", statuses)
	}
}

func TestTUICapturePayloadsFlagAndConfigReachModel(t *testing.T) {
	var stderr bytes.Buffer
	parsed, code := parseTUIArgs([]string{"--capture-payloads"}, &stderr)
	if code != 0 || !parsed.capturePayloads {
		t.Fatalf("parse --capture-payloads: code=%d parsed=%+v stderr=%q", code, parsed, stderr.String())
	}
	cfg, _, _, err := prepareTUI(writeEmptyConfig(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CapturePayloads {
		t.Fatal("capture_payloads should default to false")
	}
	applyTUIOverrides(&cfg, parsed)
	opts := tuiModelOptions(cfg, parsed.since, parsed.mode)
	if !opts.CapturePayloads || opts.Mode != tuiModeAll || opts.Since != 15*time.Minute {
		t.Fatalf("flag did not reach tui options: %+v", opts)
	}

	cfg, _, _, err = prepareTUI(writeCLIConfig(t, "capture_payloads = true\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	parsed, code = parseTUIArgs([]string{"--mode", "inference", "--since", "1h"}, &stderr)
	if code != 0 || parsed.capturePayloads {
		t.Fatalf("parse without flag: code=%d parsed=%+v stderr=%q", code, parsed, stderr.String())
	}
	applyTUIOverrides(&cfg, parsed)
	opts = tuiModelOptions(cfg, parsed.since, parsed.mode)
	if !opts.CapturePayloads || opts.Mode != "inference" || opts.Since != time.Hour {
		t.Fatalf("config capture_payloads did not reach tui options: %+v", opts)
	}

	cfg, _, _, err = prepareTUI(writeEmptyConfig(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	parsed, code = parseTUIArgs(nil, &stderr)
	if code != 0 || parsed.capturePayloads {
		t.Fatalf("parse defaults: code=%d parsed=%+v stderr=%q", code, parsed, stderr.String())
	}
	applyTUIOverrides(&cfg, parsed)
	if opts = tuiModelOptions(cfg, parsed.since, parsed.mode); opts.CapturePayloads {
		t.Fatal("capture_payloads should stay false without config or flag")
	}
}

func TestMaxRequestBodyFlag(t *testing.T) {
	limit := func(conf string, args ...string) config.Size {
		t.Helper()
		var stderr bytes.Buffer
		parsed, code := parseTUIArgs(args, &stderr)
		if code != 0 {
			t.Fatalf("%q: %s", args, stderr.String())
		}
		cfg, _, _, err := prepareTUI(writeCLIConfig(t, conf), nil)
		if err != nil {
			t.Fatal(err)
		}
		applyTUIOverrides(&cfg, parsed)
		return cfg.MaxRequestBody
	}
	if got := limit(""); got != 1<<20 {
		t.Errorf("default: %d", got)
	}
	if got := limit("max_request_body = \"2MiB\"\n"); got != 2<<20 {
		t.Errorf("config: %d", got)
	}
	if got := limit("max_request_body = \"2MiB\"\n", "--max-request-body", "8MiB"); got != 8<<20 {
		t.Errorf("flag: %d", got)
	}
	for _, command := range []string{"tui", "capture"} {
		var stdout, stderr bytes.Buffer
		if code := Run([]string{command, "--max-request-body", "1GiB"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "64MiB") {
			t.Errorf("%s: exit %d, %s", command, code, stderr.String())
		}
	}
}
