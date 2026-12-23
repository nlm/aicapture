package cli

import (
	"os"
	"testing"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/probes"
	"github.com/nlm/aicapture/internal/profiles"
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
	got := profileStatuses(set, m, func(string) agentCoverage {
		return agentCoverage{state: live.Decoded, how: "h", why: "w"}
	})
	if len(got) != 1 || got[0].Name != "crush" || !got[0].Enabled || len(got[0].MatchedPIDs) != 1 || got[0].MatchedPIDs[0] != 10 {
		t.Fatalf("profile statuses = %+v", got)
	}
	if got[0].Coverage != live.Decoded || got[0].How != "h" || got[0].Why != "w" {
		t.Fatalf("coverage = %+v", got[0])
	}
	if len(got[0].Executables) != 1 || got[0].Executables[0] != "crush" {
		t.Fatalf("executables = %+v", got[0].Executables)
	}
	if len(got[0].GoTLS) != 1 || got[0].GoTLS[0] != "crush" {
		t.Fatalf("gotls = %+v", got[0].GoTLS)
	}
}
