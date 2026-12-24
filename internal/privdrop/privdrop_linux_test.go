package privdrop

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// TestDrop starts this test again in a process of its own, which gives up root
// and then tries what a compromised one would.
func TestDrop(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	if os.Getenv("PRIVDROP_TEST_DIR") != "" {
		t.Fatalf("still root: %v", Drop(os.Args, os.Getenv("PRIVDROP_TEST_ATTACH") != ""))
	}
	const all, noAdmin = "000000c000281004", "000000c000081004"
	for _, c := range []struct {
		name, attach string
		without      uintptr // a capability that root doesn't have, as in containers
		caps         string
	}{
		{"attaching probes", "1", 0, all},
		{"only watching connections", "", 0, noAdmin},
		{"root without CAP_SYS_ADMIN", "1", sysAdmin, noAdmin},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "root-only"), []byte("agent"), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestDrop$|^TestDropped$", "-test.v")
			cmd.Env = append(os.Environ(), "PRIVDROP_TEST_DIR="+dir, "PRIVDROP_TEST_ATTACH="+c.attach, "PRIVDROP_TEST_CAPS="+c.caps)
			var out []byte
			var err error
			done := make(chan struct{})
			go func() {
				defer close(done)
				runtime.LockOSThread() // and never use it for anything else
				if c.without != 0 {
					if err = unix.Prctl(unix.PR_CAPBSET_DROP, c.without, 0, 0, 0); err != nil {
						return
					}
				}
				out, err = cmd.CombinedOutput()
			}()
			<-done
			if err != nil || !strings.Contains(string(out), "--- PASS: TestDropped") {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}

func TestDropped(t *testing.T) {
	dir := os.Getenv("PRIVDROP_TEST_DIR")
	if dir == "" || os.Geteuid() == 0 {
		t.Skip("run by TestDrop")
	}
	if err := Drop(os.Args, true); err != nil {
		t.Errorf("dropping again: %v", err)
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Join(strings.Fields(string(status)), " ")
	caps := os.Getenv("PRIVDROP_TEST_CAPS")
	for _, want := range []string{
		"Uid: 65534 65534 65534 65534", "Gid: 65534 65534 65534 65534", "Groups: NStgid", "NoNewPrivs: 1", "Seccomp: 2",
		"CapPrm: " + caps, "CapEff: " + caps, "CapBnd: " + caps, "CapAmb: " + caps,
	} {
		if !strings.Contains(fields, want) {
			t.Errorf("no %q in\n%s", want, status)
		}
	}
	// Agents' programs can still be read, but nothing can be changed.
	secret := filepath.Join(dir, "root-only")
	if _, err := os.ReadFile(secret); err != nil {
		t.Errorf("read: %v", err)
	}
	if err := os.WriteFile(secret, nil, 0); err == nil {
		t.Error("could write a file of root")
	}
	if err := os.WriteFile(filepath.Join(dir, "new"), nil, 0o600); err == nil {
		t.Error("could create a file in a directory of root")
	}
	// Reading other processes stays possible, but not taking them over.
	if _, err := os.Readlink("/proc/1/exe"); err != nil {
		t.Errorf("look at a process: %v", err)
	}
	for name, number := range map[string]uintptr{"ptrace": unix.SYS_PTRACE, "process_vm_writev": unix.SYS_PROCESS_VM_WRITEV, "process_vm_readv": unix.SYS_PROCESS_VM_READV, "pidfd_getfd": unix.SYS_PIDFD_GETFD,
		"mount": unix.SYS_MOUNT, "unshare": unix.SYS_UNSHARE, "setns": unix.SYS_SETNS, "move_mount": unix.SYS_MOVE_MOUNT} {
		if _, _, errno := unix.Syscall6(number, ^uintptr(0), ^uintptr(0), 0, 0, 0, 0); errno != unix.EPERM {
			t.Errorf("%s: %v", name, errno)
		}
	}
	if err := attachProbe(); err != nil && caps == "000000c000281004" {
		t.Errorf("attach a probe: %v", err)
	}
	// eCapture is a child process and needs the same.
	out, err := exec.Command("cat", "/proc/self/status").Output()
	if err != nil || !strings.Contains(string(out), "CapEff:\t"+caps) || !strings.Contains(string(out), "Seccomp:\t2") {
		t.Errorf("child: %v\n%s", err, out)
	}
}

// attachProbe puts a probe into this program, like the capture does with agents.
func attachProbe() error {
	kind, err := os.ReadFile("/sys/bus/event_source/devices/uprobe/type")
	if err != nil {
		return err
	}
	number, err := strconv.ParseUint(strings.TrimSpace(string(kind)), 10, 32)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	path, err := unix.BytePtrFromString(exe)
	if err != nil {
		return err
	}
	attr := unix.PerfEventAttr{Type: uint32(number), Sample: 1, Wakeup: 1, Bits: unix.PerfBitDisabled, Ext1: uint64(uintptr(unsafe.Pointer(path))), Ext2: 0x2000}
	attr.Size = uint32(unsafe.Sizeof(attr))
	fd, err := unix.PerfEventOpen(&attr, -1, 0, -1, unix.PERF_FLAG_FD_CLOEXEC)
	runtime.KeepAlive(path)
	if err != nil {
		return err
	}
	return unix.Close(fd)
}
