package tui

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

func TestOpsTabItemCountAndInit(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ds := &fakeDS{
		requests:   []metrics.Record{{ExchangeID: "r1"}},
		aggregates: []store.AggregateRow{{Provider: "p", Model: "m", Count: 1}},
		ops: []store.OpEvent{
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
	ds := &fakeDS{
		requests: []metrics.Record{
			{StartedAt: now.Add(-2 * time.Minute), Provider: "p", Model: "old"},
			{StartedAt: now.Add(-time.Minute), Provider: "p", Model: "new"},
		},
		aggregates: []store.AggregateRow{{Provider: "p", Model: "m", Count: 1}},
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
	m := loaded(t, &fakeDS{}, now)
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
	m.err = errString("boom")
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

func (e errString) Error() string { return string(e) }

func TestWindowHelpers(t *testing.T) {
	cases := []struct {
		cur, want time.Duration
	}{
		{15 * time.Minute, time.Hour},
		{time.Hour, 24 * time.Hour},
		{24 * time.Hour, 7 * 24 * time.Hour},
		{7 * 24 * time.Hour, 15 * time.Minute},
		{5 * time.Minute, 15 * time.Minute},
		{30 * 24 * time.Hour, 15 * time.Minute},
	}
	for _, c := range cases {
		if got := nextWindow(c.cur); got != c.want {
			t.Fatalf("nextWindow(%v) = %v, want %v", c.cur, got, c.want)
		}
	}
	labels := map[time.Duration]string{
		15 * time.Minute:   "15m",
		time.Hour:          "1h",
		24 * time.Hour:     "24h",
		7 * 24 * time.Hour: "7d",
		2 * time.Hour:      "2h0m0s",
	}
	for d, want := range labels {
		if got := windowLabel(d); got != want {
			t.Fatalf("windowLabel(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestAggregateSortAndHelpers(t *testing.T) {
	small, large := 1.0, 2.0
	agg := store.AggregateRow{Provider: "p", Model: "m", Stream: true, Count: 3, Errors: 2, TPSP50: &large, TotalP50: &small}
	if got := aggSortValue(agg, "ttft_p95"); !math.IsInf(got, -1) {
		t.Fatalf("nil ttft sort = %v", got)
	}
	if aggSortValue(agg, "tps_p50") != 2 || aggSortValue(agg, "total_p50") != 1 || aggSortValue(agg, "errors") != 2 || aggSortValue(agg, "count") != 3 || aggSortValue(agg, "bogus") != 0 {
		t.Fatal("aggSortValue mismatch")
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m := loaded(t, &fakeDS{}, now)
	m.aggregates = []store.AggregateRow{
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
	m := NewModel(&fakeDS{}, Options{Since: 24 * time.Hour, Now: func() time.Time { return now }})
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
	m.ops = []store.OpEvent{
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

func TestStoreSourceDelegates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t0 := time.Now().Add(-time.Minute)
	total := 123.0
	if err := st.Save(metrics.Record{
		ExchangeID: "src1", StartedAt: t0, Finished: true, Provider: "openai", Model: "m", Stream: true, TotalMS: &total,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddOp(store.OpEvent{Time: t0, Level: "info", Probe: "tls", Code: "probe_started"}); err != nil {
		t.Fatal(err)
	}
	src := NewStoreSource(st)
	rows, err := src.ListRequests(store.Query{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListRequests = %+v, %v", rows, err)
	}
	aggs, err := src.Aggregates(store.Query{})
	if err != nil || len(aggs) != 1 {
		t.Fatalf("Aggregates = %+v, %v", aggs, err)
	}
	ops, err := src.RecentOps(time.Time{}, 10)
	if err != nil || len(ops) != 1 {
		t.Fatalf("RecentOps = %+v, %v", ops, err)
	}
	latest, err := src.(probeOpsSource).LatestProbeOps()
	if err != nil || len(latest) != 1 || latest[0].Probe != "tls" {
		t.Fatalf("LatestProbeOps = %+v, %v", latest, err)
	}
}
