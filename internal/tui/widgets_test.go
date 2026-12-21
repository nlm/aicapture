package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

func TestHtopWidgetsAndHelp(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ttft := 250.0
	total := 800.0
	tps := 42.0
	inTok := int64(100)
	outTok := int64(50)
	ds := &fakeDS{
		requests: []metrics.Record{{
			StartedAt: now.Add(-30 * time.Second), Provider: "scaleway", Model: "m",
			PName: "crush", PID: 7, Stream: true, Finished: true, Status: 200,
			TTFTMS: &ttft, TotalMS: &total, OutputTPS: &tps,
			InputTokens: &inTok, OutputTokens: &outTok,
		}},
		aggregates: []store.AggregateRow{{Provider: "scaleway", Model: "m", Stream: true, Count: 1, TPSP50: &tps, TotalP50: &total}},
	}
	m := loaded(t, ds, now)
	v := m.View()
	for _, want := range []string{"REQ", "ERR", "TTFT", "TOK", "PROCS", "F1", "F10", "[" + windowLabel(m.window) + "]"} {
		if !strings.Contains(v, want) {
			t.Fatalf("view missing widget %q:\n%s", want, v)
		}
	}
	mm, _ := m.Update(keyMsg("?"))
	m = mm.(Model)
	if !m.help || !strings.Contains(m.View(), "Switch Live") {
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
	m := loaded(t, &fakeDS{requests: reqs}, now)
	m.height = 16
	m.selected = 10
	start, end := m.visibleRange(len(reqs))
	if start < 0 || end > len(reqs) || end-start >= len(reqs) || m.selected < start || m.selected >= end {
		t.Fatalf("viewport = [%d,%d) selected=%d", start, end, m.selected)
	}
	if !strings.Contains(m.View(), "rows ") {
		t.Fatalf("view missing row range:\n%s", m.View())
	}
}

func TestMinimumWindowSize(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m := loaded(t, &fakeDS{}, now)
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

func TestAuditTabAndDashboardWidgets(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ds := &fakeDS{
		flows: []store.ExternalFlow{{
			FlowID: "tls|c9", Probe: "tls", ConnectionID: "c9",
			FirstSeen: now.Add(-30 * time.Second), LastSeen: now.Add(-2 * time.Second),
			PID: 42, PName: "crush", LocalAddr: "10.0.0.2:55555", RemoteAddr: "203.0.113.9:443",
			Host: "api.scaleway.ai", Protocol: "http/1.1", BytesOut: 2048, BytesIn: 4096,
			Requests: 2, Errors: 1, Unparsed: true,
		}},
	}
	m := loaded(t, ds, now)
	v := m.View()
	for _, want := range []string{"EXT", "LAT", "TOP", "PROBES", "ERRORS", "ACTIVE"} {
		if !strings.Contains(v, want) {
			t.Fatalf("dashboard missing %q:\n%s", want, v)
		}
	}
	mm, _ := m.Update(keyMsg("4"))
	m = mm.(Model)
	v = m.View()
	for _, want := range []string{"External Traffic", "api.scaleway.ai", "203.0.113.9:443", "unparsed", "err=1"} {
		if !strings.Contains(v, want) {
			t.Fatalf("audit view missing %q:\n%s", want, v)
		}
	}
	mm, _ = m.Update(keyMsg("enter"))
	m = mm.(Model)
	if !strings.Contains(m.View(), "Local: 10.0.0.2:55555") {
		t.Fatalf("audit detail missing:\n%s", m.View())
	}
	mm, _ = m.Update(keyMsg("/"))
	m = mm.(Model)
	for _, ch := range []string{"s", "c", "a", "l", "e"} {
		mm, _ = m.Update(keyMsg(ch))
		m = mm.(Model)
	}
	mm, cmd := m.Update(keyMsg("enter"))
	m = mm.(Model)
	m = applyLoad(t, m, cmd)
	if m.filter != "scale" || len(m.filteredFlows()) != 1 {
		t.Fatalf("flow filter = %q flows=%d", m.filter, len(m.filteredFlows()))
	}
}
