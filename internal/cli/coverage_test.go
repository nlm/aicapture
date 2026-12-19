package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aicapture/internal/config"
	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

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
	if code := Run([]string{"report", "--since", "1h", "--db", missing}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "open read-only db") {
		t.Fatalf("missing db exit=%d stderr=%q", code, stderr.String())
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

func writeFakeEcapture(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeCLIConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDoctorCommandWithFakeEcapture(t *testing.T) {
	bin := writeFakeEcapture(t, "ecapture", "if [ \"$1\" = \"--help\" ]; then echo '--text-raw --text-source pcapng'; exit 0; fi\nexit 0\n")
	cfgPath := writeCLIConfig(t, "ecapture_bin = \""+bin+"\"\n")
	dbPath := filepath.Join(t.TempDir(), "doctor.db")
	var stdout, stderr bytes.Buffer
	code := Run([]string{"doctor", "--config", cfgPath, "--db", dbPath}, &stdout, &stderr)
	out := stdout.String()
	for _, want := range []string{"OK config:", "OK ecapture:", "OK db_dir:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %q:\n%s\nstderr=%s", want, out, stderr.String())
		}
	}
	if os.Geteuid() == 0 {
		if code != 0 {
			t.Fatalf("root doctor exit=%d\n%s\n%s", code, out, stderr.String())
		}
	} else if code != 1 {
		t.Fatalf("non-root doctor without caps exit=%d, want 1", code)
	}
}

func TestWatchCommandFailsWithDoctorHint(t *testing.T) {
	bin := writeFakeEcapture(t, "ecapture", "if [ \"$1\" = \"--help\" ]; then echo '--text-raw --text-source pcapng'; exit 0; fi\nexit 1\n")
	cfgPath := writeCLIConfig(t, "ecapture_bin = \""+bin+"\"\n")
	dbPath := filepath.Join(t.TempDir(), "watch.db")
	var stdout, stderr bytes.Buffer
	code := Run([]string{"watch", "--config", cfgPath, "--db", dbPath}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("watch exit=%d stderr=%q", code, stderr.String())
	}
	for _, want := range []string{"exited during startup", "aicapture doctor"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("watch stderr missing %q: %q", want, stderr.String())
		}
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
	if code := Run([]string{"tui", "--db", missing}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "open read-only db") {
		t.Fatalf("missing db exit=%d stderr=%q", code, stderr.String())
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

func TestParseCapEffExtraAndChecks(t *testing.T) {
	if ParseCapEff("CapEff:\tnot-hex\n") != 0 {
		t.Fatal("bad CapEff should be 0")
	}
	if ParseCapEff("0000000000000001") != 1 {
		t.Fatal("raw hex fallback failed")
	}
	if res := CheckEcapture("ecapture", nil); res.OK {
		t.Fatalf("nil runner should fail: %+v", res)
	}
	res := CheckEcapture("ecapture", func(string, ...string) ([]byte, error) {
		return []byte("--help"), nil
	})
	if res.OK || !strings.Contains(res.Detail, "--text-raw") || !strings.Contains(res.Detail, "--text-source") {
		t.Fatalf("missing flags result: %+v", res)
	}
	if err := checkDirRW(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("checkDirRW on missing dir should fail")
	}
}

func TestResolvePathsDefaultsForDoctorEnv(t *testing.T) {
	cfg := config.Defaults()
	cfg.DBPath = ""
	results := RunChecks(cfg, DoctorEnv{
		UID:    0,
		CapEff: ^uint64(0),
		Stat:   os.Stat,
		CheckEcap: func() CheckResult {
			return CheckResult{Name: "ecapture", OK: true, Required: true}
		},
	})
	for _, r := range results {
		if r.Name == "db_dir" && (!r.OK || r.Required) {
			t.Fatalf("unconfigured db path check = %+v", r)
		}
	}
}
