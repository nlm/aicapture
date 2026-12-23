package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/profiles"
)

type CheckResult struct {
	Name     string
	OK       bool
	Required bool
	Detail   string
}

type DoctorEnv struct {
	NeedsSysAdmin bool // to attach probes
	UID           int
	CapEff        uint64
	Stat          func(string) (os.FileInfo, error)
	LookPath      func(string) (string, error)
	CheckEcap     func() CheckResult
	Interfaces    []string
	Getenv        func(string) string
	LangfuseHost  string
	KernelRelease string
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

	if env.NeedsSysAdmin && env.UID != 0 {
		r := CheckResult{Name: "perf_event_paranoid", OK: env.CapEff&(1<<21) != 0, Detail: "above 2, and CAP_SYS_ADMIN is there"}
		if !r.OK {
			r.Detail = "kernel.perf_event_paranoid is above 2, so reading requests also needs CAP_SYS_ADMIN"
		}
		results = append(results, r)
	}

	const tracefsPath = "/sys/kernel/tracing/events/sched/sched_process_exec/id"
	if _, err := stat(tracefsPath); err != nil {
		results = append(results, CheckResult{Name: "tracefs", Detail: err.Error() + ": the traffic collector needs it (add CAP_DAC_READ_SEARCH if only root may read it)"})
	} else {
		results = append(results, CheckResult{Name: "tracefs", OK: true, Detail: "readable"})
	}

	const btfPath = "/sys/kernel/btf/vmlinux"
	if fi, err := stat(btfPath); err != nil {
		results = append(results, CheckResult{Name: "btf", Required: true, OK: false, Detail: "BTF unavailable at " + btfPath + ": " + err.Error()})
	} else if fi != nil && fi.IsDir() {
		results = append(results, CheckResult{Name: "btf", Required: true, OK: false, Detail: "BTF path " + btfPath + " is a directory"})
	} else {
		results = append(results, CheckResult{Name: "btf", Required: true, OK: true, Detail: "BTF available at " + btfPath})
	}

	results = append(results, checkKernelRelease(env.KernelRelease))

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
		seenGotls := make(map[string]bool)
		resolvedGotls := make(map[string]bool)
		for _, p := range set.GoTLSBinaries() {
			resolvedGotls[cleanedPath(p)] = true
			name := "gotls:" + p
			seenGotls[name] = true
			if _, err := stat(p); err != nil {
				results = append(results, CheckResult{Name: name, Required: false, OK: false, Detail: p + ": " + err.Error()})
			} else {
				results = append(results, CheckResult{Name: name, Required: false, OK: true, Detail: "exists"})
			}
		}
		// Resolution discards configured GoTLS entries that do not resolve to
		// existing files, so check configured enabled entries against the
		// resolved set as well to keep missing binaries visible.
		for _, entry := range configuredGoTLSEntries(cfg, set) {
			candidates, entryErr := doctorGoTLSCandidates(entry, stat, env.LookPath)
			covered := false
			for _, candidate := range candidates {
				if resolvedGotls[candidate] {
					covered = true
					break
				}
			}
			if covered {
				continue
			}
			name := "gotls:" + entry
			if seenGotls[name] || seenGotls["gotls:"+cleanedPath(entry)] {
				continue
			}
			seenGotls[name] = true
			detail := entry + ": not in resolved Go TLS binaries"
			if entryErr != nil {
				detail = entry + ": " + entryErr.Error()
			}
			results = append(results, CheckResult{Name: name, Required: false, OK: false, Detail: detail})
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

func checkKernelRelease(release string) CheckResult {
	res := CheckResult{Name: "kernel", Required: true}
	release = strings.TrimSpace(release)
	if release == "" {
		res.OK = true
		res.Detail = "kernel release unavailable; flow collector requires 5.8+"
		return res
	}
	major, minor, ok := parseKernelMajorMinor(release)
	if !ok {
		res.Detail = fmt.Sprintf("cannot parse kernel release %q; flow collector requires 5.8+", release)
		return res
	}
	if major < 5 || (major == 5 && minor < 8) {
		res.Detail = fmt.Sprintf("kernel %s is older than 5.8 required for the flow collector", release)
		return res
	}
	res.OK = true
	res.Detail = fmt.Sprintf("kernel %s (>= 5.8)", release)
	return res
}

func parseKernelMajorMinor(release string) (int, int, bool) {
	parts := strings.Split(release, ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, ok := parseLeadingInt(parts[0])
	if !ok {
		return 0, 0, false
	}
	minor, ok := parseLeadingInt(parts[1])
	if !ok {
		return 0, 0, false
	}
	return major, minor, true
}

func parseLeadingInt(s string) (int, bool) {
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	v, err := strconv.Atoi(s[:end])
	if err != nil {
		return 0, false
	}
	return v, true
}

func cleanedPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(path)
}

func configuredGoTLSEntries(cfg config.Config, set *profiles.Set) []string {
	var entries []string
	if set != nil {
		for _, name := range set.Names() {
			r, ok := set.Get(name)
			if !ok {
				continue
			}
			for _, entry := range r.Profile.GoTLS {
				if strings.TrimSpace(entry) != "" {
					entries = append(entries, entry)
				}
			}
		}
		return entries
	}
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := cfg.Profiles[name]
		if !p.IsEnabled() {
			continue
		}
		for _, entry := range p.GoTLS {
			if strings.TrimSpace(entry) != "" {
				entries = append(entries, entry)
			}
		}
	}
	return entries
}

// doctorGoTLSCandidates mirrors profile GoTLS entry resolution closely enough
// to tell whether a configured entry maps into the resolved binary set.
func doctorGoTLSCandidates(entry string, stat func(string) (os.FileInfo, error), lookPath func(string) (string, error)) ([]string, error) {
	if strings.ContainsAny(entry, "*?[") {
		matches, err := filepath.Glob(entry)
		if err != nil {
			return nil, err
		}
		var candidates []string
		for _, match := range matches {
			if fi, err := stat(match); err == nil && !fi.IsDir() {
				candidates = append(candidates, cleanedPath(match))
			}
		}
		if len(candidates) == 0 {
			return nil, fmt.Errorf("no matches")
		}
		return candidates, nil
	}
	candidates := []string{cleanedPath(entry)}
	fi, statErr := stat(entry)
	if statErr == nil {
		if !fi.IsDir() {
			return candidates, nil
		}
		statErr = fmt.Errorf("is a directory")
	}
	if lookPath != nil {
		if path, err := lookPath(entry); err == nil && path != "" {
			candidates = append(candidates, cleanedPath(path))
			return candidates, nil
		} else if err != nil {
			statErr = err
		}
	}
	if statErr == nil {
		statErr = os.ErrNotExist
	}
	return candidates, statErr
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
