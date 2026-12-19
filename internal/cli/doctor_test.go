package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"aicapture/internal/config"
)

func TestParseCapEff(t *testing.T) {
	capEff := ParseCapEff("CapEff:\t000001ffffffffff\n")
	for _, bit := range []uint{12, 19, 38, 39} {
		if capEff&(1<<bit) == 0 {
			t.Fatalf("bit %d not set in %#x", bit, capEff)
		}
	}
	if got := MissingCapabilities(0, 0); len(got) != 0 {
		t.Fatalf("root missing caps = %v", got)
	}
	got := MissingCapabilities(1000, 1<<12)
	want := []string{"CAP_BPF", "CAP_PERFMON", "CAP_SYS_PTRACE"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("missing = %v, want %v", got, want)
	}
}

func TestCheckEcapture(t *testing.T) {
	okRun := func(name string, args ...string) ([]byte, error) {
		if name != "ecapture" || len(args) != 2 || args[0] != "tls" || args[1] != "--help" {
			t.Fatalf("CheckEcapture ran %q %v, want ecapture tls --help", name, args)
		}
		return []byte("--text-raw --text-source pcapng"), nil
	}
	res := CheckEcapture("ecapture", okRun)
	if !res.OK {
		t.Fatalf("expected OK: %+v", res)
	}
	missingRun := func(name string, args ...string) ([]byte, error) {
		return []byte("--text-source pcapng"), nil
	}
	res = CheckEcapture("ecapture", missingRun)
	if res.OK || !strings.Contains(res.Detail, "--text-raw") {
		t.Fatalf("missing flag result: %+v", res)
	}
	badRun := func(name string, args ...string) ([]byte, error) {
		return nil, errors.New("not found")
	}
	res = CheckEcapture("ecapture", badRun)
	if res.OK {
		t.Fatalf("error run should fail: %+v", res)
	}
}

func TestRunChecksAndFormat(t *testing.T) {
	cfg := config.Defaults()
	missing := filepath.Join(t.TempDir(), "missing-agent")
	cfg.Probes.GoTLS = []string{missing}
	cfg.DBPath = filepath.Join(t.TempDir(), "aicapture.db")
	env := DoctorEnv{
		UID:    0,
		CapEff: ^uint64(0),
		Stat:   os.Stat,
		CheckEcap: func() CheckResult {
			return CheckResult{Name: "ecapture", OK: true, Required: true, Detail: "ok"}
		},
	}
	results := RunChecks(cfg, env)
	var gotls *CheckResult
	for i := range results {
		if strings.Contains(results[i].Name, "gotls") || strings.Contains(results[i].Detail, missing) {
			gotls = &results[i]
		}
	}
	if gotls == nil || gotls.OK || gotls.Required {
		t.Fatalf("gotls check should be optional failure: %+v (all %+v)", gotls, results)
	}
	var buf bytes.Buffer
	FormatChecks(results, &buf)
	if !strings.Contains(buf.String(), "FAIL") || !strings.Contains(buf.String(), missing) {
		t.Fatalf("FormatChecks output:\n%s", buf.String())
	}

	nonRoot := env
	nonRoot.UID = 1000
	nonRoot.CapEff = 0
	results = RunChecks(config.Defaults(), nonRoot)
	capFailed := false
	for _, r := range results {
		if r.Name == "capabilities" && !r.OK && r.Required && strings.Contains(r.Detail, "CAP_BPF") {
			capFailed = true
		}
	}
	if !capFailed {
		t.Fatalf("expected required capabilities failure: %+v", results)
	}

	ifaceCfg := config.Defaults()
	ifaceCfg.Interface = "eth9"
	ifaceEnv := env
	ifaceEnv.Interfaces = []string{"eth0"}
	results = RunChecks(ifaceCfg, ifaceEnv)
	foundIface := false
	for _, r := range results {
		if r.Name == "interface" && !r.OK && r.Required {
			foundIface = true
		}
	}
	if !foundIface {
		t.Fatalf("expected interface failure: %+v", results)
	}
}

func TestDoctorCommandWithFakeEcapture(t *testing.T) {
	bin := writeFakeEcapture(t, "ecapture", "case \"$*\" in *--help*) echo '--text-raw --text-source pcapng'; exit 0;; esac\nexit 0\n")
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
