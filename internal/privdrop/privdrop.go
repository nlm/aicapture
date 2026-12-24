// Package privdrop gives up root while keeping what a capture needs.
package privdrop

// needed are the capabilities that stay, by number.
var needed = []uint{
	2,  // CAP_DAC_READ_SEARCH: programs and settings in private directories, and tracefs
	12, // CAP_NET_ADMIN: eCapture's packet capture, and --reset-connections
	19, // CAP_SYS_PTRACE: which program and which sockets belong to a process
	21, // CAP_SYS_ADMIN: attach probes to programs, for which Linux has no smaller one
	38, // CAP_PERFMON: attach probes to the kernel
	39, // CAP_BPF: load probes, also for agents that start later
}
