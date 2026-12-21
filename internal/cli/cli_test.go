package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

func TestRunReportJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(metrics.Record{
		ExchangeID: "e1", StartedAt: time.Now().Add(-time.Hour), Finished: true,
		Provider: "openai", Model: "gpt-4o-mini", Stream: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := Run([]string{"report", "--db", path, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("json: %v\n%s", err, stdout.String())
	}
	if _, ok := doc["groups"]; !ok {
		t.Fatalf("missing groups: %s", stdout.String())
	}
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

func TestRunUsageVersionAndReportTable(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(nil, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage:") {
		t.Fatalf("no-args exit=%d stderr=%q", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"version"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "aicapture dev") {
		t.Fatalf("version exit=%d stdout=%q", code, stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"report", "--since", "bad"}, &stdout, &stderr); code != 2 {
		t.Fatalf("bad since exit=%d", code)
	}
	stdout.Reset()
	stderr.Reset()
	missing := filepath.Join(t.TempDir(), "missing.db")
	if code := Run([]string{"report", "--since", "1h", "--db", missing}, &stdout, &stderr); code != 0 {
		t.Fatalf("missing db exit=%d stderr=%q", code, stderr.String())
	}
	if _, err := os.Stat(missing); err != nil {
		t.Fatalf("missing db was not initialized: %v", err)
	}

	path := filepath.Join(t.TempDir(), "table.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(metrics.Record{
		ExchangeID: "tbl1", StartedAt: time.Now().Add(-time.Minute), Finished: true,
		Provider: "openai", Model: "gpt-4o-mini", Stream: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"report", "--since", "1h", "--db", path}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "provider model stream") {
		t.Fatalf("table report exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
}

func TestTUILiveModeSelection(t *testing.T) {
	t.Setenv("AICAPTURE_DB", "")
	if !tuiLiveMode(false, "") {
		t.Fatal("default TUI should be live in-memory")
	}
	if tuiLiveMode(true, "") {
		t.Fatal("--attach must disable live mode")
	}
	if tuiLiveMode(false, "/tmp/x.db") {
		t.Fatal("--db must disable live mode")
	}
	t.Setenv("AICAPTURE_DB", "/tmp/env.db")
	if tuiLiveMode(false, "") {
		t.Fatal("AICAPTURE_DB must disable live mode")
	}
}

func TestTUICommandEarlyErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"tui", "--since", "bad"}, &stdout, &stderr); code != 2 {
		t.Fatalf("bad since exit=%d", code)
	}
	missing := filepath.Join(t.TempDir(), "missing.db")
	stdout.Reset()
	stderr.Reset()
	_ = Run([]string{"tui", "--db", missing}, &stdout, &stderr)
	if strings.Contains(stderr.String(), "open read-only db") {
		t.Fatalf("missing db should be initialized: %q", stderr.String())
	}
	if _, err := os.Stat(missing); err != nil {
		t.Fatalf("missing db was not initialized: %v", err)
	}
}

func TestResolveConfigDBPathPrecedence(t *testing.T) {
	cfgDB := filepath.Join(t.TempDir(), "from-config.db")
	cfgPath := writeCLIConfig(t, "db_path = \""+cfgDB+"\"\n")
	t.Setenv("AICAPTURE_DB", "")
	_, dbPath, err := resolveConfig(cfgPath, "")
	if err != nil {
		t.Fatal(err)
	}
	if dbPath != cfgDB {
		t.Fatalf("config db_path = %q, want %q", dbPath, cfgDB)
	}
	flagDB := filepath.Join(t.TempDir(), "from-flag.db")
	_, dbPath, err = resolveConfig(cfgPath, flagDB)
	if err != nil || dbPath != flagDB {
		t.Fatalf("flag db precedence = %q, %v", dbPath, err)
	}
}
