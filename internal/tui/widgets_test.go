package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

func TestHtopWidgetsAndHelp(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ttft := 250.0
	total := 800.0
	tps := 42.0
	inTok := int64(100)
	outTok := int64(50)
	ds := &fakeSource{
		requests: []metrics.Record{{
			StartedAt: now.Add(-30 * time.Second), Provider: "scaleway", Model: "m",
			PName: "crush", PID: 7, Stream: true, Finished: true, Status: 200,
			TTFTMS: &ttft, TotalMS: &total, OutputTPS: &tps,
			InputTokens: &inTok, OutputTokens: &outTok,
		}},
		aggregates: []live.AggregateRow{{Provider: "scaleway", Model: "m", Stream: true, Count: 1, TPSP50: &tps, TotalP50: &total}},
	}
	m := loaded(t, ds, now)
	v := m.View()
	for _, want := range []string{"REQ", "ERR", "TTFT", "TOK", "AGENTS", "F1", "F10", "[" + windowLabel(m.window) + "]"} {
		if !strings.Contains(v, want) {
			t.Fatalf("view missing widget %q:\n%s", want, v)
		}
	}
	mm, _ := m.Update(keyMsg("?"))
	m = mm.(Model)
	if !m.help || !strings.Contains(m.View(), "Switch Overview") {
		t.Fatalf("help overlay not shown:\n%s", m.View())
	}
	mm, _ = m.Update(keyMsg("esc"))
	m = mm.(Model)
	if m.help {
		t.Fatal("esc should close help")
	}
	mm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyF10})
	if cmd == nil {
		t.Fatal("F10 should quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("F10 cmd = %T", cmd())
	}
}

func TestSparklineAndViewport(t *testing.T) {
	if got := sparkline([]int{0, 1, 2, 3}); len([]rune(got)) != 4 || !strings.ContainsRune(got, '█') {
		t.Fatalf("sparkline = %q", got)
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reqs := make([]metrics.Record, 20)
	for i := range reqs {
		reqs[i] = metrics.Record{StartedAt: now.Add(-time.Duration(i) * time.Second), Provider: "p", Model: "m"}
	}
	m := loaded(t, &fakeSource{requests: reqs}, now)
	m.height = 16
	m.selected = 10
	start, end := m.visibleRange(len(reqs))
	if start < 0 || end > len(reqs) || end-start >= len(reqs) || m.selected < start || m.selected >= end {
		t.Fatalf("viewport = [%d,%d) selected=%d", start, end, m.selected)
	}
	if m.View() == "" {
		t.Fatal("view rendered empty")
	}
}

func TestMinimumWindowSize(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m := loaded(t, &fakeSource{}, now)
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 79, Height: 24})
	m = mm.(Model)
	v := m.View()
	if !strings.Contains(v, "Terminal too small") || !strings.Contains(v, "80x24") {
		t.Fatalf("small terminal view missing guard:\n%s", v)
	}
	mm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyF10})
	if cmd == nil {
		t.Fatal("small terminal should still allow quitting")
	}
	mm, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = mm.(Model)
	if strings.Contains(m.View(), "Terminal too small") {
		t.Fatalf("80x24 should not be too small:\n%s", m.View())
	}
}

func TestTrafficControlsAndDashboardWidgets(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ds := &fakeSource{
		flows: []live.Flow{{
			FlowID:    "tls|c9",
			FirstSeen: now.Add(-30 * time.Second), LastSeen: now.Add(-2 * time.Second),
			PID: 42, Agent: "crush", Comm: "crush",
			LocalAddr: "10.0.0.2:55555", RemoteAddr: "203.0.113.9:443",
			Host: "api.scaleway.ai", Protocol: "tcp", BytesOut: 2048, BytesIn: 4096,
			Classification: "other", Cgroup: "system.slice/crush.service",
		}},
	}
	m := loaded(t, ds, now)
	m = key(t, m, "4")
	if m.view != ViewTraffic {
		t.Fatalf("view = %v", m.view)
	}
	v := m.View()
	for _, want := range []string{"EXT", "LAT", "TOP", "PROBES", "ERRORS", "ACTIVE"} {
		if !strings.Contains(v, want) {
			t.Fatalf("dashboard missing %q:\n%s", want, v)
		}
	}
	m = key(t, m, "enter")
	if !m.showDetail {
		t.Fatal("enter on Traffic should show detail")
	}
	flows := m.visibleFlows()
	if len(flows) != 1 {
		t.Fatalf("visible flows = %d, want 1", len(flows))
	}
	detail := m.trafficDetailView(flows[0])
	for _, want := range []string{"Local: 10.0.0.2:55555", "api.scaleway.ai", "203.0.113.9:443", "crush", "other"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("flow detail missing %q:\n%s", want, detail)
		}
	}
	m = key(t, m, "/")
	for _, ch := range []string{"s", "c", "a", "l", "e"} {
		m = key(t, m, ch)
	}
	mm, cmd := m.Update(keyMsg("enter"))
	m = mm.(Model)
	m = applyLoad(t, m, cmd)
	if m.filter != "scale" || len(m.visibleFlows()) != 1 {
		t.Fatalf("flow filter = %q flows=%d", m.filter, len(m.visibleFlows()))
	}
	m.filter = "system.slice"
	if len(m.visibleFlows()) != 1 {
		t.Fatalf("cgroup flow filter = %q flows=%d", m.filter, len(m.visibleFlows()))
	}
}
