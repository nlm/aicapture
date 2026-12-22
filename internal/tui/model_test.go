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

func loaded(t *testing.T, ds *fakeSource, now time.Time) Model {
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
	ds := &fakeSource{}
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

func TestDetailToggleAndView(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ttft := 300.0
	total := 511.0
	tps := 30.0
	chunks := 4
	ds := &fakeSource{requests: []metrics.Record{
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
	ds := &fakeSource{aggregates: []live.AggregateRow{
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

func TestOpsTabItemCountAndInit(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ds := &fakeSource{
		requests:   []metrics.Record{{ExchangeID: "r1"}},
		aggregates: []live.AggregateRow{{Provider: "p", Model: "m", Count: 1}},
		ops: []live.OpEvent{
			{Time: now.Add(-time.Second), Level: "info", Probe: "tls", Code: "probe_started"},
			{Time: now.Add(-2 * time.Second), Level: "warn", Probe: "pipeline", Code: "unparsed", Message: "x"},
		},
	}
	m := loaded(t, ds, now)
	if cmd := m.Init(); cmd == nil {
		t.Fatal("Init returned nil cmd")
	}
	for tab, want := range map[int]int{0: 1, 1: 1, 2: 2} {
		m.tab = tab
		if got := m.itemCount(); got != want {
			t.Fatalf("itemCount(tab=%d) = %d, want %d", tab, got, want)
		}
	}
	m.tab = 0
	mm, _ := m.Update(keyMsg("3"))
	m = mm.(Model)
	if m.tab != 2 || !strings.Contains(m.View(), "Ops") {
		t.Fatalf("tab 3 should select ops:\n%s", m.View())
	}
	// Newest op first, selected row marked.
	v := m.View()
	if strings.Index(v, "probe_started") > strings.Index(v, "unparsed") {
		t.Fatalf("ops should sort newest first:\n%s", v)
	}
	if !strings.Contains(v, "> ") {
		t.Fatalf("selected ops row missing marker:\n%s", v)
	}
	m.ops = nil
	if v := m.View(); !strings.Contains(v, "no ops events") {
		t.Fatalf("empty ops view:\n%s", v)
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
	if !strings.Contains(m.View(), "new") {
		t.Fatalf("live view missing request:\n%s", m.View())
	}
	mm, _ := m.Update(keyMsg("down"))
	m = mm.(Model)
	if m.selected != 1 {
		t.Fatalf("down selection = %d", m.selected)
	}
	mm, _ = m.Update(keyMsg("down"))
	m = mm.(Model)
	if m.selected != 1 {
		t.Fatalf("down clamped selection = %d", m.selected)
	}
	mm, _ = m.Update(keyMsg("up"))
	m = mm.(Model)
	if m.selected != 0 {
		t.Fatalf("up selection = %d", m.selected)
	}
	mm, _ = m.Update(keyMsg("tab"))
	m = mm.(Model)
	if m.tab != 1 {
		t.Fatalf("tab cycle = %d", m.tab)
	}
	mm, _ = m.Update(keyMsg("enter"))
	m = mm.(Model)
	if m.showDetail {
		t.Fatal("enter outside live tab must not show detail")
	}
	mm, _ = m.Update(keyMsg("tab"))
	m = mm.(Model)
	if m.tab != 2 {
		t.Fatalf("tab cycle 2 = %d", m.tab)
	}
	mm, _ = m.Update(keyMsg("tab"))
	m = mm.(Model)
	if m.tab != 3 {
		t.Fatalf("tab cycle 3 = %d", m.tab)
	}
	mm, _ = m.Update(keyMsg("tab"))
	m = mm.(Model)
	if m.tab != 0 {
		t.Fatalf("tab wrap = %d", m.tab)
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
}

func TestModeBadgeAndDisabledPlaceholders(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	all := NewModel(&fakeSource{}, Options{Since: time.Hour, Now: func() time.Time { return now }})
	if all.mode != "all" || !strings.Contains(all.View(), "mode:all") {
		t.Fatalf("default mode view missing badge:\n%s", all.View())
	}

	traffic := NewModel(&fakeSource{}, Options{Since: time.Hour, Now: func() time.Time { return now }, Mode: "traffic"})
	v := traffic.View()
	if !strings.Contains(v, "mode:traffic") || !strings.Contains(v, "disabled") || !strings.Contains(v, "traffic mode") {
		t.Fatalf("traffic mode view missing badge/placeholder:\n%s", v)
	}
	mm, _ := traffic.Update(keyMsg("4"))
	traffic = mm.(Model)
	if strings.Contains(traffic.View(), "Inference views are disabled") {
		t.Fatalf("audit tab should stay enabled in traffic mode:\n%s", traffic.View())
	}

	inference := NewModel(&fakeSource{}, Options{Since: time.Hour, Now: func() time.Time { return now }, Mode: "inference"})
	mm, _ = inference.Update(keyMsg("4"))
	inference = mm.(Model)
	v = inference.View()
	if !strings.Contains(v, "mode:inference") || !strings.Contains(v, "disabled") || !strings.Contains(v, "inference mode") {
		t.Fatalf("inference mode audit view missing badge/placeholder:\n%s", v)
	}
}
