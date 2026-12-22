package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

func TestFrameShowsPresetsStatusAndHelp(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{Mode: "all"})
	m.width, m.height = 120, 40
	m.engines = []live.EngineStatus{{Name: "tls", State: "running"}, {Name: "flow", State: "ok"}}
	m.profiles = []live.ProfileStatus{{Name: "crush", Enabled: true, MatchedPIDs: []int{10}}}
	out := m.View()
	for _, want := range []string{"1 Overview", "2 Inference", "3 Requests", "4 Traffic", "5 Capture", "tls", "flow", "15m", "mode:all", "q quit"} {
		if !strings.Contains(out, want) {
			t.Fatalf("frame missing %q:\n%s", want, out)
		}
	}
	m.help = true
	out = m.View()
	if !strings.Contains(out, "Key Help") && !strings.Contains(out, "Help") {
		t.Fatalf("help overlay missing:\n%s", out)
	}
	for _, want := range []string{"Esc", "Ctrl+C", "Quit", "Switch Overview"} {
		if !strings.Contains(out, want) {
			t.Fatalf("help overlay missing key %q:\n%s", want, out)
		}
	}
}

func TestSmallTerminalStillQuits(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 70, 20
	if !strings.Contains(m.View(), "Terminal too small") {
		t.Fatal("small message missing")
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if cmd == nil {
		t.Fatal("q must return quit command")
	}
	sizeMsg := tea.WindowSizeMsg{Width: 120, Height: 40}
	next, _ := m.Update(sizeMsg)
	if strings.Contains(next.(Model).View(), "Terminal too small") {
		t.Fatal("normal view did not return after resize")
	}
}

func TestSmallTerminalBlocksKeysAndRestoresOnResize(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	reqs := []metrics.Record{
		{ExchangeID: "a", StartedAt: now.Add(-2 * time.Minute), Provider: "p", Model: "a"},
		{ExchangeID: "b", StartedAt: now.Add(-time.Minute), Provider: "p", Model: "b"},
	}
	m := loaded(t, &fakeSource{requests: reqs}, now)
	m = key(t, m, "3")
	m = key(t, m, "down")
	m.width, m.height = 70, 20
	if !m.tooSmall() {
		t.Fatal("expected too-small state")
	}

	// All non-quit keys must be ignored while the resize message is shown.
	before := m
	for _, k := range []string{"2", "4", "tab", "down", "j", "up", "enter", "/", "x", "w", "s", "p", "?", "esc", "c", "r", "f1", "f2"} {
		next := key(t, m, k)
		if next.view != before.view || next.selected != before.selected || next.filter != before.filter ||
			next.filtering != before.filtering || next.window != before.window || next.sortField != before.sortField ||
			next.paused != before.paused || next.help != before.help || next.showDetail != before.showDetail ||
			next.detailOpen != before.detailOpen || next.detailScroll != before.detailScroll {
			t.Fatalf("small terminal key %q mutated state: %+v", k, next)
		}
	}
	for _, k := range []string{"f10", "ctrl+c"} {
		if _, cmd := m.Update(keyMsg(k)); cmd == nil {
			t.Fatalf("%s should quit on small terminal", k)
		}
	}

	// Resizing back restores the same view and selection.
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = next.(Model)
	if m.view != ViewRequests || m.selected != 1 {
		t.Fatalf("state lost after resize: view=%v selected=%d", m.view, m.selected)
	}
	if strings.Contains(m.View(), "Terminal too small") {
		t.Fatal("normal view did not return after resize")
	}
}

func TestFrameResponsiveWidths(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	ttft := 12.01292121
	total := 1234.5
	tps := 182.34
	inTok := int64(1250)
	outTok := int64(998)
	ds := &fakeSource{
		requests: []metrics.Record{{
			ExchangeID: "a", Agent: "crush", Provider: "anthropic", Model: "claude",
			PName: "crush", PID: 42, Stream: true, Finished: true, Status: 200,
			StartedAt: now.Add(-10 * time.Second), TTFTMS: &ttft, TotalMS: &total, OutputTPS: &tps,
			InputTokens: &inTok, OutputTokens: &outTok,
		}},
		aggregates: []live.AggregateRow{{
			Agent: "crush", Provider: "anthropic", Model: "claude", Stream: true, Count: 3,
			Errors: 1, TTFTP50: &ttft, TTFTP95: &ttft, TotalP50: &total, TPSP50: &tps,
			InputTokens: 1250, OutputTokens: 998,
		}},
		flows: []live.Flow{{
			FlowID: "f1", Agent: "crush", Comm: "crush", PID: 42, Protocol: "tcp",
			Host: "api.anthropic.com", HostSource: "sni", DNSNames: []string{"api.anthropic.com"},
			LocalAddr: "10.0.0.2:55555", RemoteAddr: "203.0.113.9:443",
			FirstSeen: now.Add(-time.Minute), LastSeen: now.Add(-time.Second),
			BytesOut: 1229, BytesIn: 12698,
			Classification: live.ClassInference, InferenceDecoded: false,
		}},
		ops: []live.OpEvent{{Time: now.Add(-time.Second), Level: "info", Probe: "tls", Code: "probe_started", Message: "started"}},
	}
	m := loaded(t, ds, now)
	m.profiles = []live.ProfileStatus{
		{Name: "crush", Enabled: true, MatchedPIDs: []int{10}, ProbeState: "running"},
		{Name: "claude", Enabled: true},
	}
	m.engines = []live.EngineStatus{{Name: "tls", State: "running"}, {Name: "flow", State: "ok"}}
	for _, width := range []int{80, 120, 160} {
		m.width, m.height = width, 30
		for v := ViewOverview; v <= ViewCapture; v++ {
			m.view = v
			m.showDetail = v == ViewTraffic
			m.detailOpen = false
			if v == ViewRequests {
				if reqs := m.visibleRequests(); len(reqs) > 0 {
					m.detailRecord = reqs[0]
					m.detailOpen = true
				}
			}
			out := m.View()
			for _, line := range strings.Split(out, "\n") {
				if w := lipgloss.Width(line); w > width {
					t.Fatalf("view %v at width %d: line width %d exceeds terminal: %q", v, width, w, line)
				}
			}
		}
	}
}

func TestFrameShowsPausedBadge(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{Mode: "inference"})
	m.width, m.height = 120, 40
	m.paused = true
	out := m.View()
	if !strings.Contains(out, "paused") || !strings.Contains(out, "mode:inference") {
		t.Fatalf("frame missing paused/mode badge:\n%s", out)
	}
	m.paused = false
	m.mode = ""
	if got := m.modeBadge(); got != "mode:all" {
		t.Fatalf("mode badge for empty mode = %q, want mode:all", got)
	}
}

func TestRequestsUpsertUpdatesDetailInPlace(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	ttft := 100.0
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }})
	m.width, m.height = 120, 40
	m.view = ViewRequests
	m.selected = 0
	m.requests = []metrics.Record{{ExchangeID: "a", Agent: "crush", Provider: "p", Model: "old-model",
		StartedAt: now, Finished: false, TTFTMS: &ttft}}
	if out := m.viewRequests(); !strings.Contains(out, "old-model") || !strings.Contains(out, "pending") {
		t.Fatalf("initial request view:\n%s", out)
	}
	m.requests = []metrics.Record{{ExchangeID: "a", Agent: "crush", Provider: "p", Model: "new-model",
		StartedAt: now, Finished: true, Status: 200, TTFTMS: &ttft}}
	out := m.viewRequests()
	if !strings.Contains(out, "new-model") || strings.Contains(out, "old-model") {
		t.Fatalf("request detail did not update in place:\n%s", out)
	}
}
