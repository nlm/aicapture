// Package privdrop gives up root while keeping what a capture needs.
package privdrop

import (
	"os"
	"strconv"
	"strings"
)

// needed are the capabilities that stay, by number.
var needed = []uint{
	2,  // CAP_DAC_READ_SEARCH: programs and settings in private directories, and tracefs
	12, // CAP_NET_ADMIN: eCapture's packet capture, and --reset-connections
	19, // CAP_SYS_PTRACE: which program and which sockets belong to a process
	38, // CAP_PERFMON: attach probes
	39, // CAP_BPF: load probes, also for agents that start later
}

const sysAdmin = 21 // CAP_SYS_ADMIN

// NeedsSysAdmin tells whether attaching probes takes CAP_SYS_ADMIN. That is so
// if kernel.perf_event_paranoid is above 2, which only some distributions
// have, such as Ubuntu and Debian.
func NeedsSysAdmin() bool {
	text, err := os.ReadFile("/proc/sys/kernel/perf_event_paranoid")
	if err != nil {
		return false
	}
	level, err := strconv.Atoi(strings.TrimSpace(string(text)))
	return err == nil && level > 2
}
