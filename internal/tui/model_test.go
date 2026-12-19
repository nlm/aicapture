package tui

import (
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

type fakeDS struct {
	mu         sync.Mutex
	requests   []metrics.Record
	aggregates []store.AggregateRow
	ops        []store.OpEvent
	lastQuery  store.Query
	listCalls  int
}

func (f *fakeDS) ListRequests(q store.Query) ([]metrics.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastQuery = q
	f.listCalls++
	return append([]metrics.Record(nil), f.requests...), nil
}

func (f *fakeDS) Aggregates(q store.Query) ([]store.AggregateRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastQuery = q
	return append([]store.AggregateRow(nil), f.aggregates...), nil
}

func (f *fakeDS) RecentOps(since time.Time, limit int) ([]store.OpEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.OpEvent(nil), f.ops...), nil
}

func (f *fakeDS) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

func (f *fakeDS) query() store.Query {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastQuery
}

func ptrF(v float64) *float64 { return &v }
func ptrI(v int) *int         { return &v }
func ptrI64(v int64) *int64   { return &v }

func keyMsg(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "backspace":
		return tea.KeyMsg{Type: tea.KeyBackspace}
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
	}
}

func loaded(t *testing.T, ds *fakeDS, now time.Time) Model {
	t.Helper()
	m := NewModel(ds, Options{Since: 24 * time.Hour, Now: func() time.Time { return now }})
	m = applyLoad(t, m, m.loadCmd())
	return m
}

func applyLoad(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	msg := cmd()
	dm, ok := msg.(dataMsg)
	if !ok {
		t.Fatalf("expected dataMsg, got %T", msg)
	}
	mm, _ := m.Update(dm)
	return mm.(Model)
}

func TestTabsAndQuit(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeDS{}
	m := loaded(t, ds, now)
	if m.tab != 0 {
		t.Fatalf("start tab = %d", m.tab)
	}
	mm, _ := m.Update(keyMsg("2"))
	m = mm.(Model)
	if !strings.Contains(m.View(), "Aggregate") {
		t.Fatalf("view missing Aggregate:\n%s", m.View())
	}
	mm, cmd := m.Update(keyMsg("q"))
	_ = mm
	if cmd == nil {
		t.Fatal("q returned nil cmd")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("q cmd = %T, want tea.QuitMsg", cmd())
	}
}

func TestWindowCycle(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeDS{}
	m := loaded(t, ds, now)
	steps := []struct {
		label string
		dur   time.Duration
	}{
		{"7d", 7 * 24 * time.Hour},
		{"15m", 15 * time.Minute},
		{"1h", time.Hour},
	}
	for _, step := range steps {
		mm, cmd := m.Update(keyMsg("w"))
		m = mm.(Model)
		m = applyLoad(t, m, cmd)
		q := ds.query()
		if !q.Since.Equal(now.Add(-step.dur)) {
			t.Fatalf("query Since = %v, want %v", q.Since, now.Add(-step.dur))
		}
		if !strings.Contains(m.View(), "window "+step.label) {
			t.Fatalf("view missing window %s:\n%s", step.label, m.View())
		}
	}
}

func TestFilterMode(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeDS{}
	m := loaded(t, ds, now)
	mm, _ := m.Update(keyMsg("/"))
	m = mm.(Model)
	if !m.filtering {
		t.Fatal("/ should enter filter mode")
	}
	for _, ch := range []string{"c", "l", "a", "u", "d", "e"} {
		mm, _ = m.Update(keyMsg(ch))
		m = mm.(Model)
	}
	mm, cmd := m.Update(keyMsg("enter"))
	m = mm.(Model)
	m = applyLoad(t, m, cmd)
	if m.filter != "claude" || m.filtering {
		t.Fatalf("filter=%q filtering=%v", m.filter, m.filtering)
	}
	if ds.query().Filter != "claude" {
		t.Fatalf("query Filter = %q", ds.query().Filter)
	}
	if !strings.Contains(m.View(), "filter claude") {
		t.Fatalf("status bar missing filter:\n%s", m.View())
	}
	mm, _ = m.Update(keyMsg("/"))
	m = mm.(Model)
	mm, _ = m.Update(keyMsg("x"))
	m = mm.(Model)
	mm, _ = m.Update(keyMsg("esc"))
	m = mm.(Model)
	if m.filter != "claude" || m.filtering {
		t.Fatalf("esc should cancel edits: filter=%q filtering=%v", m.filter, m.filtering)
	}
}

func TestPauseStopsReload(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeDS{}
	m := loaded(t, ds, now)
	mm, _ := m.Update(keyMsg("p"))
	m = mm.(Model)
	if !m.paused {
		t.Fatal("p should pause")
	}
	before := ds.calls()
	mm, cmd := m.Update(tickMsg(now.Add(time.Second)))
	m = mm.(Model)
	if ds.calls() != before {
		t.Fatalf("paused tick reloaded: %d -> %d", before, ds.calls())
	}
	if cmd != nil {
		t.Fatal("paused tick should not schedule next tick")
	}
	mm, cmd = m.Update(keyMsg("p"))
	m = mm.(Model)
	if m.paused {
		t.Fatal("p should resume")
	}
	if cmd == nil {
		t.Fatal("resume should schedule reload/tick")
	}
}

func TestDetailToggleAndView(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ttft := 300.0
	total := 511.0
	tps := 30.0
	chunks := 4
	ds := &fakeDS{requests: []metrics.Record{
		{
			StartedAt: now.Add(-3 * time.Minute), Provider: "openai", Model: "gpt-4o-pending",
			Stream: true, Finished: false, PName: "crush", PID: 1,
		},
		{
			StartedAt: now.Add(-2 * time.Minute), Provider: "openai", Model: "gpt-4o-mini",
			Stream: true, Finished: true, Status: 200, PName: "crush", PID: 2,
			TTFTMS: &ttft, TotalMS: &total, OutputTPS: &tps, Chunks: &chunks,
			OutputTokens: ptrI64(3), RequestSentAt: now.Add(-2 * time.Minute),
			ResponseHeadersAt: now.Add(-2*time.Minute + 100*time.Millisecond),
			FirstTokenAt:      now.Add(-2*time.Minute + 400*time.Millisecond),
			LastTokenAt:       now.Add(-2*time.Minute + 700*time.Millisecond),
			EndAt:             now.Add(-2*time.Minute + 900*time.Millisecond),
		},
		{
			StartedAt: now.Add(-time.Minute), Provider: "anthropic", Model: "claude-sonnet",
			Stream: true, Finished: true, Status: 500, Error: "upstream failed", PName: "claude", PID: 3,
			TTFTMS: &ttft, TotalMS: &total, RequestSentAt: now.Add(-time.Minute),
		},
	}}
	m := loaded(t, ds, now)
	v := m.View()
	for _, want := range []string{"gpt-4o-mini", "ttft", "pending"} {
		if !strings.Contains(v, want) {
			t.Fatalf("live view missing %q:\n%s", want, v)
		}
	}
	mm, _ := m.Update(keyMsg("enter"))
	m = mm.(Model)
	v = m.View()
	for _, want := range []string{"sent", "headers", "first token", "last token", "end", "gaps", "upstream failed"} {
		if !strings.Contains(v, want) {
			t.Fatalf("detail view missing %q:\n%s", want, v)
		}
	}
}

func TestSortCycle(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeDS{aggregates: []store.AggregateRow{
		{Provider: "openai", Model: "model-a", Stream: true, Count: 1, TTFTP50: ptrF(100), TTFTP95: ptrF(100), TotalP50: ptrF(900), TotalP95: ptrF(900)},
		{Provider: "anthropic", Model: "model-b", Stream: true, Count: 1, TTFTP50: ptrF(500), TTFTP95: ptrF(500), TotalP50: ptrF(100), TotalP95: ptrF(100)},
	}}
	m := loaded(t, ds, now)
	mm, _ := m.Update(keyMsg("2"))
	m = mm.(Model)
	v := m.View()
	if !strings.Contains(v, "ttft_p95") {
		t.Fatalf("aggregate view missing sort field:\n%s", v)
	}
	if strings.Index(v, "model-b") > strings.Index(v, "model-a") {
		t.Fatalf("expected model-b first at ttft_p95 sort:\n%s", v)
	}
	mm, _ = m.Update(keyMsg("s"))
	m = mm.(Model)
	v = m.View()
	if !strings.Contains(v, "total_p50") {
		t.Fatalf("aggregate view missing new sort field:\n%s", v)
	}
	if strings.Index(v, "model-a") > strings.Index(v, "model-b") {
		t.Fatalf("expected model-a first at total_p50 sort:\n%s", v)
	}
}

func TestProbeStatusAndHeartbeat(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeDS{ops: []store.OpEvent{
		{Time: now.Add(-3 * time.Second), Level: "info", Probe: "watch", Code: "heartbeat"},
		{Time: now.Add(-10 * time.Second), Level: "info", Probe: "tls", Code: "probe_started"},
	}}
	m := loaded(t, ds, now)
	v := m.View()
	for _, want := range []string{"watch: 3s ago", "tls"} {
		if !strings.Contains(v, want) {
			t.Fatalf("view missing %q:\n%s", want, v)
		}
	}
}
