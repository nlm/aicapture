package cli

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/profiles"
)

func resolvedSet(t *testing.T, cfg config.Config, lookup func(string) (string, error)) *profiles.Set {
	t.Helper()
	if lookup == nil {
		lookup = profiles.DefaultLookup
	}
	set, err := profiles.Resolve(cfg, nil, lookup)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func noLookup(string) (string, error) { return "", os.ErrNotExist }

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
	cfg.Profiles["crush"] = config.Profile{Executables: []string{"crush"}, GoTLS: []string{missing}}
	set := resolvedSet(t, cfg, func(string) (string, error) { return missing, nil })
	env := DoctorEnv{
		UID:           0,
		CapEff:        ^uint64(0),
		Stat:          os.Stat,
		KernelRelease: "6.8.0-40-generic",
		CheckEcap: func() CheckResult {
			return CheckResult{Name: "ecapture", OK: true, Required: true, Detail: "ok"}
		},
	}
	results := RunChecks(cfg, set, env)
	var gotls *CheckResult
	for i := range results {
		if strings.Contains(results[i].Name, "gotls") || strings.Contains(results[i].Detail, missing) {
			gotls = &results[i]
		}
		if results[i].Name == "db_dir" {
			t.Fatalf("doctor must not emit db_dir check: %+v", results[i])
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
	nonRootCfg := config.Defaults()
	results = RunChecks(nonRootCfg, resolvedSet(t, nonRootCfg, noLookup), nonRoot)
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
	results = RunChecks(ifaceCfg, resolvedSet(t, ifaceCfg, noLookup), ifaceEnv)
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
	var stdout, stderr bytes.Buffer
	code := Run([]string{"doctor", "--config", cfgPath}, &stdout, &stderr)
	out := stdout.String()
	for _, want := range []string{"OK config:", "OK ecapture:", "OK sink:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %q:\n%s\nstderr=%s", want, out, stderr.String())
		}
	}
	if strings.Contains(out, "db_dir") {
		t.Fatalf("doctor output mentions db_dir:\n%s", out)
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

func TestDoctorSinkChecks(t *testing.T) {
	ecap := func() CheckResult {
		return CheckResult{Name: "ecapture", OK: true, Required: true}
	}
	envMap := func(vals map[string]string) func(string) string {
		return func(k string) string { return vals[k] }
	}
	find := func(results []CheckResult, name string) *CheckResult {
		for i := range results {
			if results[i].Name == name {
				return &results[i]
			}
		}
		return nil
	}
	baseCfg := func(sink string) config.Config {
		cfg := config.Defaults()
		cfg.Sink = sink
		return cfg
	}

	defaultCfg := config.Defaults()
	defaultResults := RunChecks(defaultCfg, resolvedSet(t, defaultCfg, noLookup), DoctorEnv{
		UID: 0, CapEff: ^uint64(0), Stat: os.Stat, CheckEcap: ecap, Getenv: envMap(nil), KernelRelease: "6.8.0-40-generic",
	})
	if find(defaultResults, "db_dir") != nil {
		t.Fatalf("default json sink must not run db_dir check: %+v", defaultResults)
	}
	if r := find(defaultResults, "sink"); r == nil || !r.OK || !r.Required {
		t.Fatalf("default json sink check = %+v", defaultResults)
	}

	jsonCfg := baseCfg(config.SinkJSON)
	jsonResults := RunChecks(jsonCfg, resolvedSet(t, jsonCfg, noLookup), DoctorEnv{
		UID: 0, CapEff: ^uint64(0), Stat: os.Stat, CheckEcap: ecap, Getenv: envMap(nil), KernelRelease: "6.8.0-40-generic",
	})
	if find(jsonResults, "db_dir") != nil {
		t.Fatalf("json sink must not run db_dir check: %+v", jsonResults)
	}
	if r := find(jsonResults, "sink"); r == nil || !r.OK || !r.Required {
		t.Fatalf("json sink check = %+v", jsonResults)
	}

	lfEnv := envMap(map[string]string{
		"LANGFUSE_HOST":       "https://langfuse.example",
		"LANGFUSE_PUBLIC_KEY": "pk-secret",
		"LANGFUSE_SECRET_KEY": "sk-secret",
	})
	lfCfg := baseCfg(config.SinkLangfuse)
	lfResults := RunChecks(lfCfg, resolvedSet(t, lfCfg, noLookup), DoctorEnv{
		UID: 0, CapEff: ^uint64(0), Stat: os.Stat, CheckEcap: ecap, Getenv: lfEnv, KernelRelease: "6.8.0-40-generic",
	})
	if find(lfResults, "db_dir") != nil {
		t.Fatalf("langfuse sink must not run db_dir check: %+v", lfResults)
	}
	lf := find(lfResults, "langfuse")
	if lf == nil || !lf.OK || !lf.Required {
		t.Fatalf("langfuse check = %+v", lfResults)
	}
	if !strings.Contains(lf.Detail, "https://langfuse.example") {
		t.Fatalf("langfuse detail missing host: %+v", lf)
	}
	for _, secret := range []string{"pk-secret", "sk-secret"} {
		if strings.Contains(lf.Detail, secret) {
			t.Fatalf("langfuse detail leaked key: %+v", lf)
		}
	}

	missingResults := RunChecks(lfCfg, resolvedSet(t, lfCfg, noLookup), DoctorEnv{
		UID: 0, CapEff: ^uint64(0), Stat: os.Stat, CheckEcap: ecap, KernelRelease: "6.8.0-40-generic",
		Getenv: envMap(map[string]string{"LANGFUSE_HOST": "https://langfuse.example"}),
	})
	missingLF := find(missingResults, "langfuse")
	if missingLF == nil || missingLF.OK || !missingLF.Required || !strings.Contains(missingLF.Detail, "LANGFUSE_PUBLIC_KEY") {
		t.Fatalf("missing langfuse creds check = %+v", missingResults)
	}

	sqliteCfg := baseCfg("sqlite")
	sqliteResults := RunChecks(sqliteCfg, resolvedSet(t, sqliteCfg, noLookup), DoctorEnv{
		UID: 0, CapEff: ^uint64(0), Stat: os.Stat, CheckEcap: ecap, Getenv: envMap(nil), KernelRelease: "6.8.0-40-generic",
	})
	if find(sqliteResults, "db_dir") != nil {
		t.Fatalf("sqlite sink must not run db_dir check: %+v", sqliteResults)
	}
	if cfgRes := find(sqliteResults, "config"); cfgRes == nil || cfgRes.OK || !cfgRes.Required {
		t.Fatalf("sqlite sink must fail config check: %+v", sqliteResults)
	}
	if sinkRes := find(sqliteResults, "sink"); sinkRes == nil || sinkRes.OK || !sinkRes.Required {
		t.Fatalf("sqlite sink must fail sink check: %+v", sqliteResults)
	}
}

func TestDoctorChecksProfileGoTLS(t *testing.T) {
	cfg := config.Defaults()
	missing := filepath.Join(t.TempDir(), "missing-gotls")
	cfg.Profiles["crush"] = config.Profile{Executables: []string{"crush"}, GoTLS: []string{missing}}
	set, err := profiles.Resolve(cfg, nil, func(string) (string, error) { return missing, nil })
	if err != nil {
		t.Fatal(err)
	}
	results := RunChecks(cfg, set, DoctorEnv{
		UID:           0,
		CapEff:        ^uint64(0),
		Stat:          os.Stat,
		KernelRelease: "6.8.0-40-generic",
		CheckEcap: func() CheckResult {
			return CheckResult{Name: "ecapture", OK: true, Required: true}
		},
	})
	for _, r := range results {
		if r.Name == "gotls:"+missing {
			if r.OK || r.Required || !strings.Contains(r.Detail, missing) {
				t.Fatalf("gotls check = %+v", r)
			}
			return
		}
	}
	t.Fatalf("gotls:%s check missing: %+v", missing, results)
}

func TestDoctorConfiguredMissingGoTLSFailsUnderRealLookup(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-crush-gotls")
	cfg := config.Defaults()
	cfg.Profiles["crush"] = config.Profile{Executables: []string{"crush"}, GoTLS: []string{missing}}
	set, err := profiles.Resolve(cfg, nil, profiles.DefaultLookup)
	if err != nil {
		t.Fatal(err)
	}
	if got := set.GoTLSBinaries(); len(got) != 0 {
		t.Fatalf("resolution should discard missing gotls entry, got %v", got)
	}
	results := RunChecks(cfg, set, DoctorEnv{
		UID:           0,
		CapEff:        ^uint64(0),
		Stat:          os.Stat,
		LookPath:      exec.LookPath,
		KernelRelease: "6.8.0-40-generic",
		CheckEcap: func() CheckResult {
			return CheckResult{Name: "ecapture", OK: true, Required: true}
		},
	})
	for _, r := range results {
		if r.Name == "gotls:"+missing {
			if r.OK || r.Required || !strings.Contains(r.Detail, missing) {
				t.Fatalf("gotls check = %+v", r)
			}
			return
		}
	}
	t.Fatalf("gotls:%s check missing: %+v", missing, results)
}

func TestDoctorProfileLookupChecks(t *testing.T) {
	cfg := config.Defaults()
	set := resolvedSet(t, cfg, noLookup)
	results := RunChecks(cfg, set, DoctorEnv{
		UID:           0,
		CapEff:        ^uint64(0),
		Stat:          os.Stat,
		KernelRelease: "6.8.0-40-generic",
		CheckEcap: func() CheckResult {
			return CheckResult{Name: "ecapture", OK: true, Required: true}
		},
		LookPath: func(name string) (string, error) {
			if name == "crush" {
				return "/usr/bin/crush", nil
			}
			return "", errors.New("not found")
		},
	})
	var crushRes, claudeRes *CheckResult
	for i := range results {
		switch results[i].Name {
		case "profile:crush":
			crushRes = &results[i]
		case "profile:claude":
			claudeRes = &results[i]
		}
	}
	if crushRes == nil || !crushRes.OK || crushRes.Required {
		t.Fatalf("profile:crush check = %+v (%+v)", crushRes, results)
	}
	if claudeRes == nil || claudeRes.OK || claudeRes.Required {
		t.Fatalf("profile:claude check = %+v (%+v)", claudeRes, results)
	}
}

func mustResolveProfiles(t *testing.T, cfg config.Config) *profiles.Set {
	t.Helper()
	return resolvedSet(t, cfg, noLookup)
}

func baseDoctorEnv() DoctorEnv {
	return DoctorEnv{
		UID:           0,
		CapEff:        ^uint64(0),
		Stat:          os.Stat,
		KernelRelease: "6.8.0-40-generic",
		CheckEcap: func() CheckResult {
			return CheckResult{Name: "ecapture", Required: true, OK: true, Detail: "ok"}
		},
	}
}

func mustHave(t *testing.T, results []CheckResult, name string, required, ok bool) {
	t.Helper()
	for _, r := range results {
		if r.Name != name {
			continue
		}
		if r.Required != required || r.OK != ok {
			t.Fatalf("check %q = %+v, want required=%v ok=%v (all %+v)", name, r, required, ok, results)
		}
		return
	}
	t.Fatalf("check %q missing: %+v", name, results)
}

type fakeFileInfo struct{ name string }

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 1 }
func (f fakeFileInfo) Mode() os.FileMode  { return 0 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return false }
func (f fakeFileInfo) Sys() any           { return nil }

func TestDoctorBTFAndKernelChecks(t *testing.T) {
	cfg := config.Defaults()
	set := mustResolveProfiles(t, cfg)
	env := baseDoctorEnv()
	env.Stat = func(p string) (os.FileInfo, error) {
		if p == "/sys/kernel/btf/vmlinux" {
			return fakeFileInfo{name: "vmlinux"}, nil
		}
		return nil, os.ErrNotExist
	}
	env.KernelRelease = "6.8.0-40-generic"
	res := RunChecks(cfg, set, env)
	mustHave(t, res, "btf", true, true)
	mustHave(t, res, "kernel", true, true)
	env.KernelRelease = "4.19.0"
	env.Stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	res = RunChecks(cfg, set, env)
	mustHave(t, res, "btf", true, false)
	mustHave(t, res, "kernel", true, false)
}
