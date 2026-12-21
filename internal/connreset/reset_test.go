package connreset

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestResetKillsOnlyScopedConnections(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "crush")
	if err := os.WriteFile(bin, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	proc := filepath.Join(root, "proc")
	pidDir := filepath.Join(proc, "123")
	fdDir := filepath.Join(pidDir, "fd")
	if err := os.MkdirAll(fdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, filepath.Join(pidDir, "exe")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[111]", filepath.Join(fdDir, "7")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[222]", filepath.Join(fdDir, "8")); err != nil {
		t.Fatal(err)
	}
	// Unrelated process whose socket should not be selected.
	otherDir := filepath.Join(proc, "456")
	otherFD := filepath.Join(otherDir, "fd")
	if err := os.MkdirAll(otherFD, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/sh", filepath.Join(otherDir, "exe")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[999]", filepath.Join(otherFD, "3")); err != nil {
		t.Fatal(err)
	}

	var calls [][]string
	run := func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if name == "ss" && len(args) >= 2 && args[0] == "-tneH" {
			return []byte(strings.Join([]string{
				"0 0 10.0.0.2:50000 1.2.3.4:443 timer:(keepalive,1sec,0) ino:111 sk:1",
				"0 0 10.0.0.2:50001 1.2.3.4:443 ino:222 sk:2",
				"0 0 10.0.0.2:50002 1.2.3.4:8443 ino:111 sk:3",
				"0 0 10.0.0.2:50003 1.2.3.4:443 ino:999 sk:4",
			}, "\n")), nil
		}
		return nil, nil
	}
	res, err := Reset([]string{bin}, Options{ProcRoot: proc, Run: run})
	if err != nil {
		t.Fatal(err)
	}
	if res.Processes != 1 || res.Inodes != 2 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if len(res.Matched) != 2 {
		t.Fatalf("matched = %+v", res.Matched)
	}
	if len(res.Killed) != 2 || len(res.Errors) != 0 {
		t.Fatalf("result = %+v", res)
	}
	wantKill := []string{"ss", "-K", "-t", "src", "10.0.0.2", "sport", "=", ":50000", "dst", "1.2.3.4", "dport", "=", ":443"}
	if len(calls) != 3 || !reflect.DeepEqual(calls[1], wantKill) {
		t.Fatalf("kill calls = %#v", calls)
	}
}

func TestResetDoesNotRunSSWithoutMatchingProcess(t *testing.T) {
	proc := t.TempDir()
	called := false
	res, err := Reset([]string{"/definitely/missing"}, Options{
		ProcRoot: proc,
		Run: func(name string, args ...string) ([]byte, error) {
			called = true
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if called || res.Processes != 0 || len(res.Matched) != 0 {
		t.Fatalf("called=%v res=%+v", called, res)
	}
}
