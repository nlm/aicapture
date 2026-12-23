//go:build linux && amd64

package bundledtls

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestDecodeEventRejectsShortOnes(t *testing.T) {
	raw := make([]byte, binary.Size(bpfHeader{})+3)
	binary.NativeEndian.PutUint32(raw[36:], 3) // len
	copy(raw[len(raw)-3:], "abc")
	if ev, ok := decodeEvent(raw); !ok || string(ev.data) != "abc" {
		t.Fatalf("event = %+v, %v", ev, ok)
	}
	for _, n := range []int{0, 10, len(raw) - 1} {
		if _, ok := decodeEvent(raw[:n]); ok {
			t.Errorf("accepted %d bytes", n)
		}
	}
}

// Needs root: AICAPTURE_BPF_INTEGRATION=1 AICAPTURE_AGENT_BINARIES=/path/a:/path/b
func TestProbesLoadAndAttach(t *testing.T) {
	if os.Getenv("AICAPTURE_BPF_INTEGRATION") != "1" {
		t.Skip("set AICAPTURE_BPF_INTEGRATION=1 to load the probes into the kernel")
	}
	att, err := openAttacher()
	if err != nil {
		t.Fatal(err)
	}
	defer att.close()
	for _, path := range filepath.SplitList(os.Getenv("AICAPTURE_AGENT_BINARIES")) {
		targets, err := Locate(path)
		if err != nil {
			t.Fatal(err)
		}
		detach, err := att.attach(path, targets)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if again, err := Locate(path); err != nil || !slices.Equal(again, targets) {
			t.Errorf("%s: with probes in place: %v, %v", path, again, err)
		}
		detach()
	}
}

// Requests with a long conversation are several megabytes in one write, and
// parts of them can be in swap.
func TestProbesReadWholeWrites(t *testing.T) {
	if os.Getenv("AICAPTURE_BPF_INTEGRATION") != "1" {
		t.Skip("set AICAPTURE_BPF_INTEGRATION=1 to load the probes into the kernel")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "writer")
	if out, err := exec.Command("gcc", "-O1", "-no-pie", "-o", bin, "testdata/writer.c").CombinedOutput(); err != nil {
		t.Skipf("needs gcc: %v %s", err, out)
	}
	target := Target{Library: BoringSSL, Read: symbolOffset(t, bin, "fake_read"), Write: symbolOffset(t, bin, "fake_write")}
	want := make([]byte, 5_000_000)
	for i := range want {
		want[i] = byte(i / 4096 * 7)
	}
	input := filepath.Join(dir, "input")
	if err := os.WriteFile(input, want, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, memory := range []string{"present", "absent"} {
		t.Run(memory, func(t *testing.T) {
			att, err := openAttacher()
			if err != nil {
				t.Fatal(err)
			}
			defer att.close()
			detach, err := att.attach(bin, []Target{target})
			if err != nil {
				t.Fatal(err)
			}
			defer detach()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			failed := make(chan error, 1)
			go func() { failed <- exec.CommandContext(ctx, bin, input, memory).Run() }()
			var got []byte
			err = att.run(ctx, func(ev event) {
				if ev.kind != eventData {
					return
				}
				if ev.offset != uint64(len(got)) {
					t.Errorf("piece at %d after %d bytes", ev.offset, len(got))
				}
				if got = append(got, ev.data...); len(got) >= len(want) || t.Failed() {
					cancel()
				}
			}, func(time.Time) {})
			if err != nil {
				t.Error(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("read %d of %d bytes", len(got), len(want))
			}
			if err := <-failed; err != nil && ctx.Err() == nil {
				t.Error(err)
			}
		})
	}
}

func symbolOffset(t *testing.T, path, name string) uint64 {
	t.Helper()
	f, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	symbols, err := f.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range symbols {
		if s.Name != name {
			continue
		}
		for _, p := range f.Progs {
			if p.Type == elf.PT_LOAD && s.Value >= p.Vaddr && s.Value < p.Vaddr+p.Filesz {
				return s.Value - p.Vaddr + p.Off
			}
		}
	}
	t.Fatalf("no %s in %s", name, path)
	return 0
}

func TestProbesLoadOnOlderKernels(t *testing.T) {
	if os.Getenv("AICAPTURE_BPF_INTEGRATION") != "1" {
		t.Skip("set AICAPTURE_BPF_INTEGRATION=1 to load the probes into the kernel")
	}
	for _, wait := range []bool{true, false} {
		var objs bpfObjects
		if err := loadProbes(&objs, wait); err != nil {
			t.Errorf("wait = %v: %v", wait, err)
			continue
		}
		objs.Close()
	}
}
