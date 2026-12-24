package privdrop

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"unsafe"

	"golang.org/x/sys/unix"
)

const nobody = 65534

// Drop starts the program again with the given arguments, as the user nobody
// and with only the needed capabilities. It returns nil if it isn't root
// anymore, and an error if root can't be given up, in which case nothing has
// changed.
//
// With attach, it keeps the right to attach probes to programs, if root has it.
//
// Privileges belong to threads, and Go programs have many. Starting again is
// what makes sure that none of them keeps more.
func Drop(args []string, attach bool) error {
	if os.Geteuid() != 0 {
		return nil
	}
	// Before Linux 5.11, eBPF maps count as locked memory. Only root can raise
	// that limit. If it fails, loading them reports it.
	_ = unix.Setrlimit(unix.RLIMIT_MEMLOCK, &unix.Rlimit{Cur: unix.RLIM_INFINITY, Max: unix.RLIM_INFINITY})
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	failed := make(chan error)
	go func() {
		// Without an unlock the thread ends with this function.
		runtime.LockOSThread()
		if err := dropThread(attach); err != nil {
			failed <- err
			return
		}
		failed <- fmt.Errorf("start %s as nobody: %w", exe, unix.Exec(exe, args, os.Environ()))
	}()
	return <-failed
}

func dropThread(attach bool) error {
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var have, keep [2]unix.CapUserData
	if err := unix.Capget(&header, &have[0]); err != nil {
		return fmt.Errorf("read capabilities: %w", err)
	}
	needed := needed
	if attach && have[0].Permitted&(1<<sysAdmin) != 0 {
		needed = append(slices.Clip(needed), sysAdmin)
	}
	for _, c := range needed {
		word, bit := c/32, uint32(1)<<(c%32)
		if have[word].Permitted&bit == 0 {
			return fmt.Errorf("capability %d is missing (CAP_BPF and CAP_PERFMON need Linux 5.8)", c)
		}
		keep[word].Permitted |= bit
		keep[word].Effective |= bit
		keep[word].Inheritable |= bit
	}
	for c := range uint(64) {
		if keep[c/32].Permitted&(1<<(c%32)) != 0 {
			continue
		}
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0); err != nil {
			if errors.Is(err, unix.EINVAL) {
				break // the kernel has no more
			}
			return fmt.Errorf("limit capabilities: %w", err)
		}
	}
	if err := unix.Prctl(unix.PR_SET_KEEPCAPS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("keep capabilities: %w", err)
	}
	// The functions of the syscall package would change all threads.
	for _, call := range []struct {
		name    string
		number  uintptr
		a, b, c uintptr
	}{
		{"leave all groups", unix.SYS_SETGROUPS, 0, 0, 0},
		{"change the group", unix.SYS_SETRESGID, nobody, nobody, nobody},
		{"change the user", unix.SYS_SETRESUID, nobody, nobody, nobody},
	} {
		if _, _, errno := unix.RawSyscall(call.number, call.a, call.b, call.c); errno != 0 {
			return fmt.Errorf("%s: %w", call.name, errno)
		}
	}
	if err := unix.Capset(&header, &keep[0]); err != nil {
		return fmt.Errorf("set capabilities: %w", err)
	}
	for _, c := range needed {
		if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_RAISE, uintptr(c), 0, 0); err != nil {
			return fmt.Errorf("pass on capability %d: %w", c, err)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("forbid new privileges: %w", err)
	}
	return forbid(forbidden...)
}

// forbidden are the calls that the capabilities allow but a capture never uses.
var forbidden = []uint32{
	// CAP_SYS_PTRACE is for looking at processes in /proc, not for this.
	unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV, unix.SYS_PIDFD_GETFD,
	// CAP_SYS_ADMIN could replace files of root by mounting something there.
	unix.SYS_MOUNT, unix.SYS_UMOUNT2, unix.SYS_PIVOT_ROOT, unix.SYS_OPEN_TREE, unix.SYS_MOVE_MOUNT, unix.SYS_MOUNT_SETATTR,
	unix.SYS_FSOPEN, unix.SYS_FSCONFIG, unix.SYS_FSMOUNT, unix.SYS_FSPICK, unix.SYS_SETNS, unix.SYS_UNSHARE, unix.SYS_OPEN_BY_HANDLE_AT,
}

// forbid makes system calls fail, also in child processes.
func forbid(calls ...uint32) error {
	const (
		numberAt = 0 // in struct seccomp_data
		archAt   = 4
		x32      = 0x40000000 // on x86-64, the same calls under other numbers
	)
	arch, ok := map[string]uint32{"amd64": unix.AUDIT_ARCH_X86_64, "arm64": unix.AUDIT_ARCH_AARCH64}[runtime.GOARCH]
	if !ok {
		return errors.New("not supported on " + runtime.GOARCH)
	}
	// Each jump gives how many instructions to skip to get to the refusal,
	// which is the last one.
	n := uint8(len(calls))
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: archAt},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: arch, Jf: n + 3},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: numberAt},
		{Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, K: x32, Jt: n + 1},
	}
	for i, call := range calls {
		filter = append(filter, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: call, Jt: n - uint8(i)})
	}
	filter = append(filter,
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)})
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&prog)), 0, 0); err != nil {
		return fmt.Errorf("forbid system calls: %w", err)
	}
	runtime.KeepAlive(filter)
	return nil
}
