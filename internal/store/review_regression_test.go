package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"aicapture/internal/metrics"
)

func TestLatestProbeOps(t *testing.T) {
	s := openTemp(t)
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	ops := []OpEvent{
		{Time: now.Add(-48 * time.Hour), Level: "info", Probe: "tls", Code: "probe_started", Message: "old"},
		{Time: now.Add(-25 * time.Hour), Level: "info", Probe: "gotls:/x", Code: "probe_started", Message: "old2"},
		{Time: now.Add(-time.Second), Level: "info", Probe: "watch", Code: "heartbeat"},
	}
	for _, op := range ops {
		if err := s.AddOp(op); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.LatestProbeOps()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("latest probe ops = %+v", got)
	}
	for _, op := range got {
		if op.Probe == "watch" || op.Code == "heartbeat" {
			t.Fatalf("heartbeat must be excluded: %+v", op)
		}
	}
}

func TestOpenSetsGroupReadableModesOnDBWALSHM(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "aicapture.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(metrics.Record{ExchangeID: "perm", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if fi, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o640 {
		t.Fatalf("db mode = %o, want 640", fi.Mode().Perm())
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		fi, err := os.Stat(path + suffix)
		if err != nil {
			continue
		}
		if fi.Mode().Perm() != 0o640 {
			t.Fatalf("%s mode = %o, want 640", suffix, fi.Mode().Perm())
		}
	}
}
