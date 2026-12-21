package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"aicapture/internal/config"
	"aicapture/internal/profiles"
)

type CheckResult struct {
	Name     string
	OK       bool
	Required bool
	Detail   string
}

type DoctorEnv struct {
	UID          int
	CapEff       uint64
	Stat         func(string) (os.FileInfo, error)
	LookPath     func(string) (string, error)
	CheckEcap    func() CheckResult
	Interfaces   []string
	Getenv       func(string) string
	LangfuseHost string
}

func ParseCapEff(status string) uint64 {
	for _, line := range strings.Split(status, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "CapEff:") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
			if v, err := strconv.ParseUint(rest, 16, 64); err == nil {
				return v
			}
			return 0
		}
	}
	trimmed := strings.TrimSpace(status)
	if idx := strings.LastIndex(trimmed, ":"); idx >= 0 {
		trimmed = strings.TrimSpace(trimmed[idx+1:])
	}
	v, err := strconv.ParseUint(trimmed, 16, 64)
	if err != nil {
		return 0
	}
	return v
}

func MissingCapabilities(euid int, capEff uint64) []string {
	if euid == 0 {
		return nil
	}
	required := []struct {
		name string
		bit  uint
	}{
		{"CAP_BPF", 39},
		{"CAP_PERFMON", 38},
		{"CAP_SYS_PTRACE", 19},
		{"CAP_NET_ADMIN", 12},
	}
	var missing []string
	for _, c := range required {
		if capEff&(1<<c.bit) == 0 {
			missing = append(missing, c.name)
		}
	}
	return missing
}

func CheckEcapture(bin string, run func(name string, args ...string) ([]byte, error)) CheckResult {
	res := CheckResult{Name: "ecapture", Required: true}
	if run == nil {
		res.Detail = "no command runner configured"
		return res
	}
	out, err := run(bin, "tls", "--help")
	if err != nil {
		res.Detail = err.Error()
		return res
	}
	text := string(out)
	var missing []string
	for _, flag := range []string{"--text-raw", "--text-source"} {
		if !strings.Contains(text, flag) {
			missing = append(missing, flag)
		}
	}
	if len(missing) > 0 {
		res.Detail = "ecapture help output does not mention " + strings.Join(missing, ", ")
		return res
	}
	res.OK = true
	res.Detail = bin + " supports --text-source and --text-raw"
	return res
}

func RunChecks(cfg config.Config, set *profiles.Set, env DoctorEnv) []CheckResult {
	stat := env.Stat
	if stat == nil {
		stat = os.Stat
	}
	getenv := env.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	var results []CheckResult

	if err := cfg.Validate(); err != nil {
		results = append(results, CheckResult{Name: "config", Required: true, OK: false, Detail: err.Error()})
	} else {
		results = append(results, CheckResult{Name: "config", Required: true, OK: true, Detail: "config valid"})
	}

	if env.UID == 0 {
		results = append(results, CheckResult{Name: "capabilities", Required: true, OK: true, Detail: "running as root"})
	} else {
		missing := MissingCapabilities(env.UID, env.CapEff)
		if len(missing) == 0 {
			results = append(results, CheckResult{Name: "capabilities", Required: true, OK: true, Detail: "required capabilities present"})
		} else {
			results = append(results, CheckResult{Name: "capabilities", Required: true, OK: false, Detail: "missing " + strings.Join(missing, ", ")})
		}
	}

	if env.CheckEcap != nil {
		res := env.CheckEcap()
		if res.Name == "" {
			res.Name = "ecapture"
		}
		results = append(results, res)
	} else {
		results = append(results, CheckResult{Name: "ecapture", Required: true, OK: true, Detail: "check not configured"})
	}

	sink := cfg.Sink
	if sink == "" {
		sink = config.SinkJSON
	}
	switch sink {
	case config.SinkJSON:
		results = append(results, CheckResult{Name: "sink", Required: true, OK: true, Detail: "json output to stdout (no storage)"})
	case config.SinkLangfuse:
		settings, err := config.ResolveLangfuse(env.LangfuseHost, cfg, getenv)
		if err != nil {
			results = append(results, CheckResult{Name: "langfuse", Required: true, OK: false, Detail: err.Error()})
		} else {
			results = append(results, CheckResult{Name: "langfuse", Required: true, OK: true, Detail: settings.Host + " credentials configured"})
		}
	default:
		results = append(results, CheckResult{Name: "sink", Required: true, OK: false, Detail: fmt.Sprintf("invalid sink %q: must be json or langfuse", sink)})
	}

	if set != nil {
		for _, p := range set.GoTLSBinaries() {
			name := "gotls:" + p
			if _, err := stat(p); err != nil {
				results = append(results, CheckResult{Name: name, Required: false, OK: false, Detail: p + ": " + err.Error()})
			} else {
				results = append(results, CheckResult{Name: name, Required: false, OK: true, Detail: "exists"})
			}
		}
		if env.LookPath != nil {
			for _, name := range set.Names() {
				r, ok := set.Get(name)
				if !ok || len(r.Profile.Executables) == 0 {
					continue
				}
				var missing []string
				var found []string
				for _, exe := range r.Profile.Executables {
					if strings.ContainsAny(exe, "*?[") {
						continue
					}
					path, err := env.LookPath(exe)
					if err != nil {
						missing = append(missing, exe+": "+err.Error())
						continue
					}
					found = append(found, path)
				}
				if len(missing) == 0 && len(found) == 0 {
					continue
				}
				res := CheckResult{Name: "profile:" + name, Required: false}
				if len(missing) > 0 {
					res.Detail = "executable lookup failed: " + strings.Join(missing, "; ")
				} else {
					res.OK = true
					res.Detail = "executables found: " + strings.Join(found, ", ")
				}
				results = append(results, res)
			}
		}
	}

	if cfg.Interface != "" {
		found := false
		for _, iface := range env.Interfaces {
			if iface == cfg.Interface {
				found = true
				break
			}
		}
		if !found {
			results = append(results, CheckResult{Name: "interface", Required: true, OK: false, Detail: "interface " + cfg.Interface + " not found"})
		} else {
			results = append(results, CheckResult{Name: "interface", Required: true, OK: true, Detail: "interface " + cfg.Interface + " present"})
		}
	}
	return results
}

func FormatChecks(results []CheckResult, w io.Writer) {
	for _, r := range results {
		status := "OK"
		if !r.OK {
			status = "FAIL"
		}
		fmt.Fprintf(w, "%s %s: %s\n", status, r.Name, r.Detail)
	}
}
