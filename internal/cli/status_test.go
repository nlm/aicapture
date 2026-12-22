package cli

import (
	"os"
	"testing"
	"time"

	"aicapture/internal/config"
	"aicapture/internal/live"
	"aicapture/internal/probes"
	"aicapture/internal/profiles"
)

type fakeProcForStatus struct{}

func (fakeProcForStatus) Lookup(pid int64) (profiles.ProcInfo, bool) {
	if pid == 10 {
		return profiles.ProcInfo{
			PID:  10,
			PPID: 1,
			Comm: "crush",
			Exe:  "/usr/local/bin/crush",
		}, true
	}
	return profiles.ProcInfo{}, false
}

func (fakeProcForStatus) List() []profiles.ProcInfo {
	return []profiles.ProcInfo{{
		PID:  10,
		PPID: 1,
		Comm: "crush",
		Exe:  "/usr/local/bin/crush",
	}}
}

func testProfilesSet(t *testing.T) *profiles.Set {
	t.Helper()
	cfg := config.Defaults()
	set, err := profiles.Resolve(cfg, []string{"crush"}, func(string) (string, error) {
		return "", os.ErrNotExist
	})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestEngineAndFlowStatusMerge(t *testing.T) {
	got := engineStatuses([]probes.Status{
		{Name: "tls", Running: true},
		{Name: "gnutls", Skipped: true},
		{Name: "gotls:/x", LastError: "boom"},
	})
	if len(got) != 3 || got[0].State != "running" || got[1].State != "skipped" || got[2].State != "stopped" || got[2].Detail != "boom" {
		t.Fatalf("engine statuses = %+v", got)
	}
	merged := mergeFlowStatus(got, live.EngineStatus{Name: "flow", State: "ok"})
	if len(merged) != 4 || merged[3].Name != "flow" {
		t.Fatalf("merged = %+v", merged)
	}
}

func TestProfileStatusesMatchedPIDs(t *testing.T) {
	set := testProfilesSet(t)
	m := profiles.NewMatcher(set, fakeProcForStatus{})
	got := profileStatuses(set, m)
	if len(got) != 1 || got[0].Name != "crush" || !got[0].Enabled || len(got[0].MatchedPIDs) != 1 || got[0].MatchedPIDs[0] != 10 {
		t.Fatalf("profile statuses = %+v", got)
	}
	if got[0].ProbeState != "configured" {
		t.Fatalf("default probe state = %q", got[0].ProbeState)
	}
	if len(got[0].Executables) != 1 || got[0].Executables[0] != "crush" {
		t.Fatalf("executables = %+v", got[0].Executables)
	}
	if len(got[0].GoTLS) != 1 || got[0].GoTLS[0] != "crush" {
		t.Fatalf("gotls = %+v", got[0].GoTLS)
	}
}

func TestProfileStatusesProbeOpsAndSorting(t *testing.T) {
	cfg := config.Defaults()
	set, err := profiles.Resolve(cfg, []string{"crush", "claude"}, func(string) (string, error) {
		return "", os.ErrNotExist
	})
	if err != nil {
		t.Fatal(err)
	}
	m := profiles.NewMatcher(set, fakeProcForStatus{})
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	ops := []live.OpEvent{
		{Time: now, Probe: "gotls:/usr/local/bin/crush", Code: "probe_started"},
		{Time: now.Add(-time.Second), Probe: "gotls:/usr/local/bin/crush", Code: "probe_skipped", Message: "old error"},
	}
	got := profileStatusesWithOps(set, m, ops)
	if len(got) != 2 || got[0].Name != "claude" || got[1].Name != "crush" {
		t.Fatalf("sorted profile statuses = %+v", got)
	}
	if got[0].ProbeState != "configured" || got[1].ProbeState != "running" || got[1].LastError != "" {
		t.Fatalf("probe states = %+v", got)
	}
	ops = []live.OpEvent{
		{Time: now, Probe: "gotls:/usr/local/bin/crush", Code: "probe_skipped", Message: "binary missing"},
		{Time: now.Add(-time.Second), Probe: "gotls:/usr/local/bin/crush", Code: "probe_started"},
	}
	got = profileStatusesWithOps(set, m, ops)
	if got[1].ProbeState != "down" || got[1].LastError != "binary missing" {
		t.Fatalf("skipped probe status = %+v", got[1])
	}
}
