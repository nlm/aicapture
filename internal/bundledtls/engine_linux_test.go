//go:build linux && amd64

package bundledtls

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"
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
