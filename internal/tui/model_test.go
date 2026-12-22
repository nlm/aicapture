package tui

import (
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

type fakeSource struct {
	mu         sync.Mutex
	requests   []metrics.Record
	aggregates []live.AggregateRow
	ops        []live.OpEvent
	flows      []live.Flow
	lastQuery  live.Query
	listCalls  int
}

func (f *fakeSource) ListRequests(q live.Query) []metrics.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastQuery = q
	f.listCalls++
	return append([]metrics.Record(nil), f.requests...)
}

func (f *fakeSource) Aggregates(q live.Query) []live.AggregateRow {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastQuery = q
	return append([]live.AggregateRow(nil), f.aggregates...)
}

func (f *fakeSource) RecentOps(since time.Time, limit int) []live.OpEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]live.OpEvent(nil), f.ops...)
}

func (f *fakeSource) ListFlows(q live.Query) []live.Flow {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastQuery = q
	return append([]live.Flow(nil), f.flows...)
}

func (f *fakeSource) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

func (f *fakeSource) query() live.Query {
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
	case "shift+tab":
		return tea.KeyMsg{Type: tea.KeyShiftTab}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "pgup":
		return tea.KeyMsg{Type: tea.KeyPgUp}
	case "pgdown":
		return tea.KeyMsg{Type: tea.KeyPgDown}
	case "backspace":
		return tea.KeyMsg{Type: tea.KeyBackspace}
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	case "space":
		return tea.KeyMsg{Type: tea.KeySpace}
	case "f1":
		return tea.KeyMsg{Type: tea.KeyF1}
	case "f2":
		return tea.KeyMsg{Type: tea.KeyF2}
	case "f3":
		return tea.KeyMsg{Type: tea.KeyF3}
	case "f4":
		return tea.KeyMsg{Type: tea.KeyF4}
	case "f5":
		return tea.KeyMsg{Type: tea.KeyF5}
	case "f6":
		return tea.KeyMsg{Type: tea.KeyF6}
	case "f7":
		return tea.KeyMsg{Type: tea.KeyF7}
	case "f8":
		return tea.KeyMsg{Type: tea.KeyF8}
	case "f9":
		return tea.KeyMsg{Type: tea.KeyF9}
	case "f10":
		return tea.KeyMsg{Type: tea.KeyF10}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
	}
}

func key(t *testing.T, m Model, k string) Model {
	t.Helper()
	mm, _ := m.Update(keyMsg(k))
	return mm.(Model)
}

func loaded(t *testing.T, ds DataSource, now time.Time) Model {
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

func TestViewNavigationAndKeys(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	if m.view != ViewOverview {
		t.Fatal("default view must be Overview")
	}
	m = key(t, m, "2")
	if m.view != ViewInference {
		t.Fatalf("view = %v", m.view)
	}
	m = key(t, m, "tab")
	if m.view != ViewRequests {
		t.Fatalf("tab -> %v", m.view)
	}
	m = key(t, m, "shift+tab")
	if m.view != ViewInference {
		t.Fatalf("shift+tab -> %v", m.view)
	}
	m = key(t, m, "5")
	if m.view != ViewCapture {
		t.Fatalf("5 -> %v", m.view)
	}
	m = key(t, m, "1")
	if m.view != ViewOverview {
		t.Fatalf("1 -> %v", m.view)
	}
}

func TestOverviewAndCaptureHaveNoSelection(t *testing.T) {
	m := NewModel(&fakeSource{requests: []metrics.Record{{ExchangeID: "a"}}}, Options{})
	m.view = ViewCapture
	m.selected = 3
	m = m.clampSelection()
	if m.selected != 0 {
		t.Fatalf("selected = %d, want 0", m.selected)
	}
}

func TestSelectionClampsAfterFilterSortAndViewSwitch(t *testing.T) {
	m := NewModel(&fakeSource{requests: []metrics.Record{{ExchangeID: "a"}, {ExchangeID: "b"}}}, Options{})
	m.view = ViewRequests
	m.requests = []metrics.Record{{ExchangeID: "a"}, {ExchangeID: "b"}}
	m.selected = 1
	m = key(t, m, "/")
	m.filterInput = "nomatch"
	m = key(t, m, "enter")
	if m.filter != "nomatch" {
		t.Fatalf("filter = %q", m.filter)
	}
	m = m.clampSelection()
	if m.selected != 0 {
		t.Fatalf("selected after filter = %d", m.selected)
	}
	m.filter = ""
	m.selected = 1
	m = key(t, m, "4")
	if m.selected != 0 || m.view != ViewTraffic {
		t.Fatalf("view/selection after switch: %v %d", m.view, m.selected)
	}
}

func TestViewSwitchClearsFilterAndWindowResetsSelection(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeSource{requests: []metrics.Record{
		{ExchangeID: "a", Model: "xray", StartedAt: now.Add(-2 * time.Minute)},
		{ExchangeID: "b", Model: "xray", StartedAt: now.Add(-time.Minute)},
	}}
	m := loaded(t, ds, now)
	m = key(t, m, "3")
	m.filter = "xray"
	m.filterInput = "xray"
	m.selected = 1
	mm, cmd := m.Update(keyMsg("2"))
	m = mm.(Model)
	if m.view != ViewInference || m.filter != "" || m.filterInput != "" || m.selected != 0 || m.showDetail {
		t.Fatalf("view switch state: view=%v filter=%q input=%q selected=%d detail=%v", m.view, m.filter, m.filterInput, m.selected, m.showDetail)
	}
	if cmd == nil {
		t.Fatal("clearing an active filter on view switch should reload")
	}
	m = key(t, m, "3")
	m.selected = 1
	m = key(t, m, "w")
	if m.selected != 0 {
		t.Fatalf("window switch selection = %d, want 0", m.selected)
	}
}

type aggregateQuerySource struct {
	*fakeSource
	lastAggQuery *live.Query
}

func (s *aggregateQuerySource) Aggregates(q live.Query) []live.AggregateRow {
	cp := q
	s.lastAggQuery = &cp
	rows := s.fakeSource.Aggregates(q)
	if q.Filter == "" {
		return rows
	}
	needle := strings.ToLower(q.Filter)
	out := rows[:0]
	for _, r := range rows {
		hay := strings.ToLower(r.Agent + " " + r.Provider + " " + r.Model)
		if strings.Contains(hay, needle) {
			out = append(out, r)
		}
	}
	return out
}

func TestInferenceFilterAppliedOnlyByModelHelper(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	base := &fakeSource{aggregates: []live.AggregateRow{
		{Agent: "crush", Provider: "openai", Model: "model-a", Count: 1},
		{Agent: "claude", Provider: "anthropic", Model: "model-b", Count: 1},
	}}
	ds := &aggregateQuerySource{fakeSource: base}
	m := loaded(t, ds, now)
	m = key(t, m, "2")
	m.filter = "openai"
	m = applyLoad(t, m, m.loadCmd())
	if ds.lastAggQuery == nil || ds.lastAggQuery.Filter != "" {
		t.Fatalf("aggregate query filter = %+v, want empty", ds.lastAggQuery)
	}
	rows := m.sortedAggregates()
	if len(rows) != 1 || rows[0].Model != "model-a" {
		t.Fatalf("filtered aggregates = %+v", rows)
	}
	m.filter = "nomatch"
	m = applyLoad(t, m, m.loadCmd())
	if ds.lastAggQuery.Filter != "" {
		t.Fatalf("aggregate query filter = %q, want empty", ds.lastAggQuery.Filter)
	}
	if len(m.sortedAggregates()) != 0 || m.itemCount() != 0 {
		t.Fatalf("non-matching filter rows=%d itemCount=%d", len(m.sortedAggregates()), m.itemCount())
	}
}

func TestDetailToggleIgnoredOnEmptyList(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m = key(t, m, "3")
	m = key(t, m, "enter")
	if m.showDetail {
		t.Fatal("enter on empty Requests must not show detail")
	}
	m = key(t, m, "4")
	m = key(t, m, "f8")
	if m.showDetail {
		t.Fatal("f8 on empty Traffic must not show detail")
	}
}

func TestEmptyViewsRenderWithoutPanic(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 100, 30
	for v := ViewOverview; v <= ViewCapture; v++ {
		m.view = v
		if got := m.View(); got == "" {
			t.Fatalf("view %v rendered empty", v)
		}
	}
}

func TestDisabledViewByMode(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{Mode: "inference"})
	m.width, m.height = 100, 30
	m.view = ViewTraffic
	out := m.View()
	if !strings.Contains(out, "disabled") {
		t.Fatalf("traffic view in inference mode should explain it is disabled:\n%s", out)
	}
}

func TestViewsAndQuit(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeSource{}
	m := loaded(t, ds, now)
	if m.view != ViewOverview {
		t.Fatalf("start view = %v", m.view)
	}
	m = key(t, m, "2")
	if m.view != ViewInference {
		t.Fatalf("view = %v", m.view)
	}
	if !strings.Contains(m.View(), "Inference") {
		t.Fatalf("view missing Inference:\n%s", m.View())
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
	ds := &fakeSource{}
	m := loaded(t, ds, now)
	steps := []struct {
		label string
		dur   time.Duration
	}{
		{"15m", 15 * time.Minute},
		{"1h", time.Hour},
		{"24h", 24 * time.Hour},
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

func TestWindowPresetsAndDefault(t *testing.T) {
	m := NewModel(nil, Options{})
	if m.window != 15*time.Minute {
		t.Fatalf("default window = %v, want 15m", m.window)
	}
	if nextWindow(24*time.Hour) != 15*time.Minute {
		t.Fatalf("cycle must wrap 24h -> 15m")
	}
}

func TestSelectionRemainsValidAfterListShrinks(t *testing.T) {
	src := &fakeSource{requests: []metrics.Record{{ExchangeID: "a"}, {ExchangeID: "b"}}}
	m := NewModel(src, Options{Since: 15 * time.Minute})
	m.view = ViewRequests
	m.requests = []metrics.Record{{ExchangeID: "a"}, {ExchangeID: "b"}}
	m.selected = 1
	m.requests = []metrics.Record{{ExchangeID: "a"}}
	m = m.clampSelection()
	if m.selected != 0 {
		t.Fatalf("selected = %d, want 0", m.selected)
	}
}

func TestFilterMode(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeSource{}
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
	ds := &fakeSource{}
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

func TestDetailToggleAndRequestData(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ttft := 300.0
	total := 511.0
	tps := 30.0
	chunks := 4
	ds := &fakeSource{
		flows: []live.Flow{{FlowID: "f1", Host: "api.example.com", LastSeen: now.Add(-time.Second)}},
		requests: []metrics.Record{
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
	if len(m.requests) != 3 {
		t.Fatalf("requests = %d, want 3", len(m.requests))
	}
	m = key(t, m, "enter")
	if m.showDetail {
		t.Fatal("enter on Overview must not show detail")
	}
	m = key(t, m, "3")
	m = key(t, m, "enter")
	if !m.showDetail {
		t.Fatal("enter on Requests should show detail")
	}
	detail := detailView(m.visibleRequests()[0])
	for _, want := range []string{"sent", "headers", "first token", "last token", "end", "gaps", "upstream failed"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail view missing %q:\n%s", want, detail)
		}
	}
	m = key(t, m, "f8")
	if m.showDetail {
		t.Fatal("f8 on Requests should hide detail")
	}
	m = key(t, m, "4")
	m = key(t, m, "f8")
	if !m.showDetail {
		t.Fatal("f8 on Traffic should show detail")
	}
	m = key(t, m, "2")
	if m.showDetail {
		t.Fatal("switching views must reset detail")
	}
	m = key(t, m, "enter")
	if m.showDetail {
		t.Fatal("enter on Inference must not show detail")
	}
}

func TestSortCycle(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeSource{aggregates: []live.AggregateRow{
		{Provider: "openai", Model: "model-a", Stream: true, Count: 1, TTFTP50: ptrF(100), TTFTP95: ptrF(100), TotalP50: ptrF(900), TotalP95: ptrF(900)},
		{Provider: "anthropic", Model: "model-b", Stream: true, Count: 1, TTFTP50: ptrF(500), TTFTP95: ptrF(500), TotalP50: ptrF(100), TotalP95: ptrF(100)},
	}}
	m := loaded(t, ds, now)
	m = key(t, m, "2")
	if m.view != ViewInference {
		t.Fatalf("view = %v", m.view)
	}
	rows := m.sortedAggregates()
	if sortFields[m.sortField] != "ttft_p95" {
		t.Fatalf("sort field = %s", sortFields[m.sortField])
	}
	if len(rows) != 2 || rows[0].Model != "model-b" {
		t.Fatalf("expected model-b first at ttft_p95 sort: %+v", rows)
	}
	m = key(t, m, "s")
	rows = m.sortedAggregates()
	if sortFields[m.sortField] != "total_p50" {
		t.Fatalf("sort field = %s", sortFields[m.sortField])
	}
	if len(rows) != 2 || rows[0].Model != "model-a" {
		t.Fatalf("expected model-a first at total_p50 sort: %+v", rows)
	}
}

func TestProbeStatusAndHeartbeat(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ds := &fakeSource{ops: []live.OpEvent{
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

func TestItemCountAndInit(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ds := &fakeSource{
		requests:   []metrics.Record{{ExchangeID: "r1", Provider: "p", Model: "m"}},
		aggregates: []live.AggregateRow{{Provider: "p", Model: "m", Count: 1}},
		flows:      []live.Flow{{FlowID: "f1", Host: "h"}},
		ops: []live.OpEvent{
			{Time: now.Add(-time.Second), Level: "info", Probe: "tls", Code: "probe_started"},
			{Time: now.Add(-2 * time.Second), Level: "warn", Probe: "pipeline", Code: "unparsed", Message: "x"},
		},
	}
	m := loaded(t, ds, now)
	if cmd := m.Init(); cmd == nil {
		t.Fatal("Init returned nil cmd")
	}
	cases := map[ViewKind]int{
		ViewOverview:  0,
		ViewInference: 1,
		ViewRequests:  1,
		ViewTraffic:   1,
		ViewCapture:   0,
	}
	for view, want := range cases {
		m.view = view
		if got := m.itemCount(); got != want {
			t.Fatalf("itemCount(view=%v) = %d, want %d", view, got, want)
		}
	}
	m.view = ViewRequests
	m.filter = "nomatch"
	if got := m.itemCount(); got != 0 {
		t.Fatalf("itemCount with non-matching filter = %d, want 0", got)
	}
}

func TestNavigationAndMiscKeys(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ds := &fakeSource{
		requests: []metrics.Record{
			{StartedAt: now.Add(-2 * time.Minute), Provider: "p", Model: "old"},
			{StartedAt: now.Add(-time.Minute), Provider: "p", Model: "new"},
		},
		aggregates: []live.AggregateRow{{Provider: "p", Model: "m", Count: 1}},
	}
	m := loaded(t, ds, now)
	m = key(t, m, "3")
	if m.view != ViewRequests {
		t.Fatalf("view = %v", m.view)
	}
	reqs := m.visibleRequests()
	if len(reqs) != 2 || reqs[0].Model != "new" {
		t.Fatalf("visible requests = %+v", reqs)
	}
	m = key(t, m, "down")
	if m.selected != 1 {
		t.Fatalf("down selection = %d", m.selected)
	}
	m = key(t, m, "down")
	if m.selected != 1 {
		t.Fatalf("down clamped selection = %d", m.selected)
	}
	m = key(t, m, "up")
	if m.selected != 0 {
		t.Fatalf("up selection = %d", m.selected)
	}
	// Tab cycles forward through views and wraps back to Overview.
	m = key(t, m, "tab")
	if m.view != ViewTraffic {
		t.Fatalf("tab cycle = %v", m.view)
	}
	m = key(t, m, "tab")
	if m.view != ViewCapture {
		t.Fatalf("tab cycle 2 = %v", m.view)
	}
	m = key(t, m, "tab")
	if m.view != ViewOverview {
		t.Fatalf("tab wrap = %v", m.view)
	}
	m = key(t, m, "shift+tab")
	if m.view != ViewCapture {
		t.Fatalf("shift+tab wrap = %v", m.view)
	}
	m = key(t, m, "2")
	if m.view != ViewInference {
		t.Fatalf("view = %v", m.view)
	}
	m = key(t, m, "enter")
	if m.showDetail {
		t.Fatal("enter outside Requests/Traffic must not show detail")
	}
	mm, cmd := m.Update(keyMsg("r"))
	m = mm.(Model)
	if cmd == nil {
		t.Fatal("r should reload")
	}
	m = applyLoad(t, m, cmd)
	mm, cmd = m.Update(tickMsg(now.Add(time.Second)))
	_ = mm
	if cmd == nil {
		t.Fatal("unpaused tick should schedule next tick and reload")
	}
}

func TestPageKeysMoveTen(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reqs := make([]metrics.Record, 25)
	for i := range reqs {
		reqs[i] = metrics.Record{ExchangeID: string(rune('a' + i)), StartedAt: now.Add(-time.Duration(i) * time.Second)}
	}
	m := loaded(t, &fakeSource{requests: reqs}, now)
	m = key(t, m, "3")
	m = key(t, m, "pgdown")
	if m.selected != 10 {
		t.Fatalf("pgdown = %d", m.selected)
	}
	m = key(t, m, "pgdown")
	if m.selected != 20 {
		t.Fatalf("pgdown 2 = %d", m.selected)
	}
	m = key(t, m, "pgdown")
	if m.selected != 24 {
		t.Fatalf("pgdown clamp = %d", m.selected)
	}
	m = key(t, m, "pgup")
	if m.selected != 14 {
		t.Fatalf("pgup = %d", m.selected)
	}
	m = key(t, m, "pgup")
	if m.selected != 4 {
		t.Fatalf("pgup 2 = %d", m.selected)
	}
	m = key(t, m, "pgup")
	if m.selected != 0 {
		t.Fatalf("pgup clamp = %d", m.selected)
	}
}

func TestFilterEditingEdgeCases(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m := loaded(t, &fakeSource{}, now)
	mm, _ := m.Update(keyMsg("/"))
	m = mm.(Model)
	mm, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace})
	m = mm.(Model)
	mm, _ = m.Update(keyMsg("a"))
	m = mm.(Model)
	if m.filterInput != " a" {
		t.Fatalf("filterInput = %q", m.filterInput)
	}
	mm, _ = m.Update(keyMsg("backspace"))
	m = mm.(Model)
	mm, _ = m.Update(keyMsg("backspace"))
	m = mm.(Model)
	if m.filterInput != "" {
		t.Fatalf("filterInput after backspaces = %q", m.filterInput)
	}
	mm, cmd := m.Update(keyMsg("ctrl+c"))
	_ = mm
	if cmd == nil {
		t.Fatal("ctrl+c in filter mode should quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("ctrl+c cmd = %T", cmd())
	}
}

func TestNilDataSourceAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m := NewModel(nil, Options{Since: time.Hour, Now: func() time.Time { return now }})
	msg := m.loadCmd()()
	dm, ok := msg.(dataMsg)
	if !ok || len(dm.requests) != 0 {
		t.Fatalf("nil data source load = %#v", msg)
	}
	m.err = errors.New("boom")
	if !strings.Contains(m.View(), "error: boom") {
		t.Fatalf("view missing error:\n%s", m.View())
	}
	// Filtering view marker.
	m.filtering = true
	m.filterInput = "abc"
	if !strings.Contains(m.View(), "filter: abc_") {
		t.Fatalf("view missing filter input:\n%s", m.View())
	}
}

type errString string

func TestWindowHelpers(t *testing.T) {
	cases := []struct {
		cur, want time.Duration
	}{
		{15 * time.Minute, time.Hour},
		{time.Hour, 24 * time.Hour},
		{24 * time.Hour, 15 * time.Minute},
		{5 * time.Minute, 15 * time.Minute},
		{30 * 24 * time.Hour, 15 * time.Minute},
	}
	for _, c := range cases {
		if got := nextWindow(c.cur); got != c.want {
			t.Fatalf("nextWindow(%v) = %v, want %v", c.cur, got, c.want)
		}
	}
	labels := map[time.Duration]string{
		15 * time.Minute: "15m",
		time.Hour:        "1h",
		24 * time.Hour:   "24h",
		2 * time.Hour:    "2h0m0s",
	}
	for d, want := range labels {
		if got := windowLabel(d); got != want {
			t.Fatalf("windowLabel(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestAggregateSortAndHelpers(t *testing.T) {
	small, large := 1.0, 2.0
	agg := live.AggregateRow{Provider: "p", Model: "m", Stream: true, Count: 3, Errors: 2, TPSP50: &large, TotalP50: &small}
	if got := aggSortValue(agg, "ttft_p95"); !math.IsInf(got, -1) {
		t.Fatalf("nil ttft sort = %v", got)
	}
	if aggSortValue(agg, "tps_p50") != 2 || aggSortValue(agg, "total_p50") != 1 || aggSortValue(agg, "errors") != 2 || aggSortValue(agg, "count") != 3 || aggSortValue(agg, "bogus") != 0 {
		t.Fatal("aggSortValue mismatch")
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m := loaded(t, &fakeSource{}, now)
	m.aggregates = []live.AggregateRow{
		{Provider: "b", Model: "m", Stream: true, Count: 1, Errors: 0, TotalP50: &small, TPSP50: &large, TTFTP95: &small},
		{Provider: "a", Model: "m", Stream: true, Count: 1, Errors: 0, TotalP50: &small, TPSP50: &large, TTFTP95: &small},
		{Provider: "a", Model: "m", Stream: false, Count: 1, Errors: 0, TotalP50: &small, TPSP50: &large, TTFTP95: &small},
		{Provider: "a", Model: "b", Stream: true, Count: 1, Errors: 0, TotalP50: &small, TPSP50: &large, TTFTP95: &small},
	}
	for field := range sortFields {
		m.sortField = field
		rows := m.sortedAggregates()
		if len(rows) != 4 {
			t.Fatalf("sorted rows = %d", len(rows))
		}
		// Tie-break order must always be deterministic.
		if rows[0].Provider != "a" || rows[0].Model != "b" {
			t.Fatalf("tie-break first row = %+v for field %s", rows[0], sortFields[field])
		}
	}
	slowTTFT, slowTotal := 2001.0, 10001.0
	if !isSlow(metrics.Record{TTFTMS: &slowTTFT}) || !isSlow(metrics.Record{TotalMS: &slowTotal}) {
		t.Fatal("isSlow thresholds not honored")
	}
	if isSlow(metrics.Record{}) {
		t.Fatal("zero record should not be slow")
	}
	if fmtInt64Ptr(nil) != "-" || fmtNumPtr(nil) != "-" || fmtMSPtr(nil) != "-" || fmtTime(time.Time{}) != "-" {
		t.Fatal("nil formatting expected '-'")
	}
	if got := formatLiveRow(metrics.Record{}); !strings.Contains(got, "-/- -[0]") {
		t.Fatalf("empty live row = %q", got)
	}
}

func TestWatchAgeFallbackAndProbeStates(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m := NewModel(&fakeSource{}, Options{Since: 24 * time.Hour, Now: func() time.Time { return now }})
	if got := m.watchAge(); got != "-" {
		t.Fatalf("no data watchAge = %q", got)
	}
	m.requests = []metrics.Record{{StartedAt: now.Add(-5 * time.Second)}}
	if got := m.watchAge(); got != "5s ago" {
		t.Fatalf("fallback watchAge = %q", got)
	}
	m.requests = []metrics.Record{{StartedAt: now.Add(10 * time.Second)}}
	if got := m.watchAge(); got != "0s ago" {
		t.Fatalf("future watchAge = %q", got)
	}
	m.ops = []live.OpEvent{
		{Time: now.Add(-2 * time.Second), Probe: "watch", Code: "heartbeat"},
		{Time: now.Add(-3 * time.Second), Probe: "tls", Code: "binary_changed"},
		{Time: now.Add(-4 * time.Second), Probe: "gotls:/x", Code: "probe_exited"},
		{Time: now.Add(-5 * time.Second), Probe: "tls", Code: "probe_started"},
	}
	m.probeOps = nil
	if got := m.probeStatuses(); got != "gotls:/x=down, tls=restarted" {
		t.Fatalf("probeStatuses = %q", got)
	}
}

func TestLiveSourceDelegates(t *testing.T) {
	t0 := time.Now().Add(-time.Minute)
	total := 123.0
	st := live.New(live.Options{})
	st.Save(metrics.Record{
		ExchangeID: "src1", StartedAt: t0, Finished: true, Provider: "openai", Model: "m", Stream: true, TotalMS: &total,
	})
	st.AddOp(live.OpEvent{Time: t0, Level: "info", Probe: "tls", Code: "probe_started"})
	st.UpsertFlow(live.Flow{
		FlowID: "f1", Host: "api.example.com", RemoteAddr: "203.0.113.9:443",
		Protocol: "tcp", Agent: "crush", Classification: "other",
		FirstSeen: t0, LastSeen: t0,
	})
	st.SetProfileStatuses([]live.ProfileStatus{{Name: "crush", Enabled: true}})
	st.SetEngineStatuses([]live.EngineStatus{{Name: "flow", State: "ok"}})
	src := NewLiveSource(st)
	rows := src.ListRequests(live.Query{})
	if len(rows) != 1 {
		t.Fatalf("ListRequests = %+v", rows)
	}
	aggs := src.Aggregates(live.Query{})
	if len(aggs) != 1 {
		t.Fatalf("Aggregates = %+v", aggs)
	}
	ops := src.RecentOps(time.Time{}, 10)
	if len(ops) != 1 {
		t.Fatalf("RecentOps = %+v", ops)
	}
	latest := src.(probeOpsSource).LatestProbeOps()
	if len(latest) != 1 || latest[0].Probe != "tls" {
		t.Fatalf("LatestProbeOps = %+v", latest)
	}
	flows := src.(flowSource).ListFlows(live.Query{})
	if len(flows) != 1 || flows[0].Host != "api.example.com" {
		t.Fatalf("ListFlows = %+v", flows)
	}
	profiles := src.(statusSource).ProfileStatuses()
	if len(profiles) != 1 || profiles[0].Name != "crush" {
		t.Fatalf("ProfileStatuses = %+v", profiles)
	}
	engines := src.(statusSource).EngineStatuses()
	if len(engines) != 1 || engines[0].Name != "flow" {
		t.Fatalf("EngineStatuses = %+v", engines)
	}
}

type statusSourceFake struct {
	*fakeSource
	profiles []live.ProfileStatus
	engines  []live.EngineStatus
}

func (s *statusSourceFake) ProfileStatuses() []live.ProfileStatus { return s.profiles }

func (s *statusSourceFake) EngineStatuses() []live.EngineStatus { return s.engines }

func TestLoadFetchesProfileAndEngineStatuses(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ds := &statusSourceFake{
		fakeSource: &fakeSource{},
		profiles:   []live.ProfileStatus{{Name: "crush", Enabled: true}},
		engines:    []live.EngineStatus{{Name: "flow", State: "ok"}},
	}
	m := loaded(t, ds, now)
	if len(m.profiles) != 1 || m.profiles[0].Name != "crush" {
		t.Fatalf("profiles = %+v", m.profiles)
	}
	if len(m.engines) != 1 || m.engines[0].Name != "flow" {
		t.Fatalf("engines = %+v", m.engines)
	}
	if !m.sessionStart.Equal(now) {
		t.Fatalf("sessionStart = %v, want %v", m.sessionStart, now)
	}
}

func TestModeBadgeAndDisabledPlaceholders(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	all := NewModel(&fakeSource{}, Options{Since: time.Hour, Now: func() time.Time { return now }})
	if all.mode != "all" || !strings.Contains(all.View(), "mode:all") {
		t.Fatalf("default mode view missing badge:\n%s", all.View())
	}
	for _, v := range []ViewKind{ViewOverview, ViewInference, ViewRequests, ViewTraffic, ViewCapture} {
		if !all.modeAllows(v) {
			t.Fatalf("all mode should allow %v", v)
		}
	}

	traffic := NewModel(&fakeSource{}, Options{Since: time.Hour, Now: func() time.Time { return now }, Mode: "traffic"})
	v := traffic.View()
	if !strings.Contains(v, "mode:traffic") {
		t.Fatalf("traffic mode view missing badge:\n%s", v)
	}
	if traffic.modeAllows(ViewInference) || traffic.modeAllows(ViewRequests) {
		t.Fatal("traffic mode should disable inference/requests views")
	}
	if !traffic.modeAllows(ViewTraffic) || !traffic.modeAllows(ViewOverview) || !traffic.modeAllows(ViewCapture) {
		t.Fatal("traffic mode should allow overview/traffic/capture views")
	}
	for _, k := range []string{"2", "3"} {
		m := key(t, traffic, k)
		v = m.View()
		if !strings.Contains(v, "disabled") || !strings.Contains(v, "traffic mode") {
			t.Fatalf("traffic mode view %s missing disabled placeholder:\n%s", k, v)
		}
	}
	m := key(t, traffic, "4")
	if strings.Contains(m.View(), "disabled") {
		t.Fatalf("traffic view should stay enabled in traffic mode:\n%s", m.View())
	}

	inference := NewModel(&fakeSource{}, Options{Since: time.Hour, Now: func() time.Time { return now }, Mode: "inference"})
	if inference.modeAllows(ViewTraffic) {
		t.Fatal("inference mode should disable traffic view")
	}
	if !inference.modeAllows(ViewInference) || !inference.modeAllows(ViewRequests) {
		t.Fatal("inference mode should allow inference/requests views")
	}
	m = key(t, inference, "4")
	v = m.View()
	if !strings.Contains(v, "mode:inference") || !strings.Contains(v, "disabled") || !strings.Contains(v, "inference mode") {
		t.Fatalf("inference mode traffic view missing badge/placeholder:\n%s", v)
	}
	m = key(t, inference, "3")
	if strings.Contains(m.View(), "disabled") {
		t.Fatalf("requests view should stay enabled in inference mode:\n%s", m.View())
	}
}
