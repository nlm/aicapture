package tui

import (
	"strings"
	"testing"
	"time"

	"aicapture/internal/store"
)

type probeDS struct {
	*fakeDS
	latest []store.OpEvent
	calls  int
}

func (p *probeDS) LatestProbeOps() ([]store.OpEvent, error) {
	p.calls++
	return p.latest, nil
}

func TestProbeStatusFromLatestProbeOps(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	base := &fakeDS{ops: []store.OpEvent{
		{Time: now.Add(-2 * time.Second), Level: "info", Probe: "watch", Code: "heartbeat"},
	}}
	ds := &probeDS{
		fakeDS: base,
		latest: []store.OpEvent{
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
