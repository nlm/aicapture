package tui

import (
	"strings"
	"testing"
	"time"

	"aicapture/internal/live"
)

type probeDS struct {
	*fakeSource
	latest []live.OpEvent
	calls  int
}

func (p *probeDS) LatestProbeOps() []live.OpEvent {
	p.calls++
	return p.latest
}

func TestProbeStatusFromLatestProbeOps(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	base := &fakeSource{ops: []live.OpEvent{
		{Time: now.Add(-2 * time.Second), Level: "info", Probe: "watch", Code: "heartbeat"},
	}}
	ds := &probeDS{
		fakeSource: base,
		latest: []live.OpEvent{
			{Time: now.Add(-48 * time.Hour), Level: "info", Probe: "tls", Code: "probe_started"},
		},
	}
	m := NewModel(ds, Options{Since: 24 * time.Hour, Now: func() time.Time { return now }})
	m = applyLoad(t, m, m.loadCmd())
	v := m.View()
	if !strings.Contains(v, "tls=ok") || !strings.Contains(v, "watch: 2s ago") {
		t.Fatalf("probe status missing from long-running probe op:\n%s", v)
	}
	if ds.calls == 0 {
		t.Fatal("LatestProbeOps not used")
	}
}
