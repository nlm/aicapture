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
