package profiles

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// ProcFS reads host-namespace process metadata from /proc.
type ProcFS struct{}

// Lookup returns process metadata for pid from /proc/<pid>.
func (ProcFS) Lookup(pid int64) (ProcInfo, bool) {
	if pid <= 0 {
		return ProcInfo{}, false
	}
	base := fmt.Sprintf("/proc/%d", pid)
	raw, err := os.ReadFile(base + "/stat")
	if err != nil {
		return ProcInfo{}, false
	}
	line := string(raw)
	left := strings.IndexByte(line, '(')
	right := strings.LastIndexByte(line, ')')
	if left < 0 || right < left {
		return ProcInfo{}, false
	}
	comm := line[left+1 : right]
	rest := strings.Fields(line[right+1:])
	if len(rest) < 2 {
		return ProcInfo{}, false
	}
	ppid, err := strconv.ParseInt(rest[1], 10, 64)
	if err != nil {
		ppid = 0
	}
	info := ProcInfo{PID: pid, PPID: ppid, Comm: comm}
	if exe, err := os.Readlink(base + "/exe"); err == nil {
		info.Exe = strings.TrimSuffix(exe, " (deleted)")
	}
	if cg, err := os.ReadFile(base + "/cgroup"); err == nil {
		info.Cgroup = parseCgroupPath(string(cg))
	}
	return info, true
}

// List enumerates current processes, skipping vanished or inaccessible PIDs.
func (p ProcFS) List() []ProcInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	out := make([]ProcInfo, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.ParseInt(entry.Name(), 10, 64)
		if err != nil || pid <= 0 {
			continue
		}
		info, ok := p.Lookup(pid)
		if !ok {
			continue
		}
		out = append(out, info)
	}
	return out
}

func parseCgroupPath(text string) string {
	var fallback string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if len(parts) < 3 {
			continue
		}
		path := strings.TrimSpace(parts[2])
		if path == "" {
			continue
		}
		if parts[0] == "0" && parts[1] == "" {
			return path
		}
		if fallback == "" {
			fallback = path
		}
	}
	return fallback
}
