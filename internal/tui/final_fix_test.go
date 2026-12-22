package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

func frameFitFixture(t *testing.T) Model {
	t.Helper()
	now := time.Unix(1_700_000_000, 0)
	ttft, total, tps := 12.01, 1500.0, 182.34
	inTok, outTok := int64(1250), int64(998)
	var reqs []metrics.Record
	agents := []string{"very-long-agent-name-crush", "claude-desktop-long", "opencode", "codex-cli", "aider", "gemini-cli"}
	models := []string{"claude-sonnet-very-long-model-name", "gpt-4o", "gemini-pro-long-name", "o3-mini"}
	for i := 0; i < 12; i++ {
		reqs = append(reqs, metrics.Record{
			ExchangeID:  "req-" + string(rune('a'+i)),
			Agent:       agents[i%len(agents)],
			Provider:    "provider-with-a-long-name",
			Model:       models[i%len(models)],
			Host:        "very-long-host.internal.example.com",
			Endpoint:    "/v1/messages/very/long/endpoint/path",
			Method:      "POST",
			PName:       "long-process-name",
			PID:         12345,
			Stream:      true,
			Finished:    true,
			Status:      200,
			StartedAt:   now.Add(-time.Duration(i+1) * time.Second),
			TTFTMS:      &ttft,
			TotalMS:     &total,
			OutputTPS:   &tps,
			InputTokens: &inTok, OutputTokens: &outTok,
		})
	}
	var aggs []live.AggregateRow
	for i := 0; i < 6; i++ {
		aggs = append(aggs, live.AggregateRow{
			Agent: agents[i%len(agents)], Provider: "provider-with-a-long-name",
			Model: models[i%len(models)], Stream: true, Count: int64(i + 1), Errors: int64(i % 2),
			TTFTP50: &ttft, TTFTP95: &ttft, TotalP50: &total, TotalP95: &total, TPSP50: &tps,
			InputTokens: 1250, OutputTokens: 998,
		})
	}
	var flows []live.Flow
	for i := 0; i < 12; i++ {
		flows = append(flows, live.Flow{
			FlowID: "flow-" + string(rune('a'+i)), Agent: agents[i%len(agents)], Comm: "long-comm",
			Protocol: "tcp", Host: "very-long-host.internal.example.com",
			RemoteAddr: "203.0.113.9:443", LocalAddr: "10.0.0.2:55555",
			HostSource: "sni", DNSNames: []string{"very-long-host.internal.example.com"},
			FirstSeen: now.Add(-time.Minute), LastSeen: now.Add(-time.Duration(i+1) * time.Second),
			BytesOut: 1229, BytesIn: 12698, Classification: live.ClassInference, InferenceDecoded: false,
		})
	}
	var ops []live.OpEvent
	for i := 0; i < 30; i++ {
		ops = append(ops, live.OpEvent{
			Time: now.Add(-time.Duration(i+1) * time.Second), Level: "info",
			Probe: "gotls:/usr/local/libexec/very/long/path/to/crush", Code: "probe_started",
			Message: "message with some detail that is reasonably long for testing",
		})
	}
	ds := &fakeSource{requests: reqs, aggregates: aggs, flows: flows, ops: ops}
	m := loaded(t, ds, now)
	m.profiles = []live.ProfileStatus{
		{Name: "crush", Enabled: true, MatchedPIDs: []int{10}, ProbeState: "running", GoTLS: []string{"/usr/local/libexec/very/long/path/to/crush"}},
		{Name: "claude", Enabled: true, MatchedPIDs: []int{11}, ProbeState: "configured"},
		{Name: "opencode", Enabled: true, ProbeState: "configured"},
		{Name: "codex", Enabled: true, MatchedPIDs: []int{12}, ProbeState: "configured"},
		{Name: "aider", Enabled: true},
		{Name: "gemini", Enabled: true},
	}
	m.engines = []live.EngineStatus{
		{Name: "tls", State: "running"},
		{Name: "gotls:/usr/local/libexec/very/long/path/to/crush", State: "ok", Detail: "attached"},
		{Name: "gnutls", State: "disabled"},
		{Name: "flow", State: "ok", Detail: "flow collector started"},
	}
	m.filter = ""
	return m
}

func TestFrameFitsAllViewsAndHelpAtMinimumSizes(t *testing.T) {
	m := frameFitFixture(t)
	sizes := [][2]int{{80, 24}, {100, 24}, {120, 40}}
	for _, size := range sizes {
		width, height := size[0], size[1]
		m.width, m.height = width, height
		for v := ViewOverview; v <= ViewCapture; v++ {
			for _, help := range []bool{false, true} {
				m.view = v
				m.help = help
				m.showDetail = !help && v == ViewTraffic
				m.detailOpen = false
				if !help && v == ViewRequests {
					if reqs := m.visibleRequests(); len(reqs) > 0 {
						m.detailRecord = reqs[0]
						m.detailOpen = true
					}
				}
				out := m.View()
				lines := strings.Split(out, "\n")
				if len(lines) > height {
					t.Fatalf("view %v help=%v at %dx%d: %d lines exceeds height:\n%s", v, help, width, height, len(lines), out)
				}
				for _, line := range lines {
					if w := lipgloss.Width(line); w > width {
						t.Fatalf("view %v help=%v at %dx%d: line width %d exceeds width: %q", v, help, width, height, w, line)
					}
				}
				for _, want := range []string{"1 Overview", "q quit"} {
					if !strings.Contains(stripANSI(out), want) {
						t.Fatalf("view %v help=%v at %dx%d missing %q:\n%s", v, help, width, height, want, out)
					}
				}
				if !help && v == ViewTraffic {
					if !strings.Contains(stripANSI(out), "> ") {
						t.Fatalf("view %v detail frame missing selection at %dx%d:\n%s", v, width, height, out)
					}
				}
			}
		}
		m.help = false
		m.showDetail = false
		m.detailOpen = false
	}
}

func TestStatusStripPrioritizesWindowFilterAndCompacts(t *testing.T) {
	m := frameFitFixture(t)
	m.window = 15 * time.Minute
	m.filter = "claude"
	for _, width := range []int{80, 100} {
		m.width, m.height = width, 24
		strip := m.statusStripView()
		for _, line := range strings.Split(strip, "\n") {
			if w := lipgloss.Width(line); w > width {
				t.Fatalf("status line width %d exceeds %d: %q", w, width, line)
			}
		}
		plain := stripANSI(strip)
		for _, want := range []string{"window 15m", "filter claude", "gotls:1"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("width %d status strip missing %q:\n%s", width, want, plain)
			}
		}
		if strings.Contains(plain, "configured") {
			t.Fatalf("width %d status strip includes default configured suffix:\n%s", width, plain)
		}
		if strings.Contains(plain, "/usr/local/libexec") {
			t.Fatalf("width %d status strip includes full gotls path:\n%s", width, plain)
		}
		capture := stripANSI(m.viewCapture())
		if !strings.Contains(capture, "/usr/local/libexec/very/long/path/to/crush") {
			t.Fatalf("capture view missing full gotls path:\n%s", capture)
		}
	}
}

func TestRequestsFilterMatchesEndpointMethodErrorWithLiveStore(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	st := live.New(live.Options{Now: func() time.Time { return now }})
	st.Save(metrics.Record{
		ExchangeID: "a", StartedAt: now.Add(-time.Second), Finished: true,
		Agent: "crush", Provider: "p", Model: "m", Host: "api.alpha", Endpoint: "/v1/messages", Method: "POST",
	})
	st.Save(metrics.Record{
		ExchangeID: "b", StartedAt: now.Add(-2 * time.Second), Finished: true,
		Agent: "claude", Provider: "p", Model: "m", Host: "api.beta", Endpoint: "/v1/chat", Method: "GET",
		Error: "upstream-boom",
	})
	m := NewModel(NewLiveSource(st), Options{Since: 15 * time.Minute, Now: func() time.Time { return now }})
	m = applyLoad(t, m, m.loadCmd())
	m.view = ViewRequests
	cases := []struct {
		filter string
		want   string
	}{
		{"/v1/messages", "a"},
		{"POST", "a"},
		{"GET", "b"},
		{"upstream-boom", "b"},
		{"api.beta", "b"},
	}
	for _, c := range cases {
		m.filter = c.filter
		m = applyLoad(t, m, m.loadCmd())
		reqs := m.visibleRequests()
		if len(reqs) != 1 || reqs[0].ExchangeID != c.want {
			t.Fatalf("filter %q returned %+v, want ExchangeID %q", c.filter, reqs, c.want)
		}
	}
}

func TestInferenceTableKeepsTPSAndTokensAtNarrowWidths(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	ttft, total, tps := 12.01, 1500.0, 182.34
	m.aggregates = []live.AggregateRow{{
		Agent: "very-long-agent-name", Provider: "very-long-provider", Model: "very-long-model-name",
		Stream: true, Count: 3, Errors: 1, TTFTP50: &ttft, TTFTP95: &ttft,
		TotalP50: &total, TotalP95: &total, TPSP50: &tps, InputTokens: 1250, OutputTokens: 998,
	}}
	for _, width := range []int{80, 100} {
		m.width, m.height = width, 30
		m.selected = 0
		out := stripANSI(m.viewInference())
		if !strings.Contains(out, "182.3 tok/s") || !strings.Contains(out, "1.25k/998") {
			t.Fatalf("width %d inference row dropped TPS/tokens:\n%s", width, out)
		}
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		var header, row string
		for _, line := range lines {
			if strings.Contains(line, "Count") && strings.Contains(line, "Err%") {
				header = line
			}
			if strings.Contains(line, "182.3 tok/s") {
				row = line
			}
		}
		if header == "" || row == "" {
			t.Fatalf("width %d missing header or row:\n%s", width, out)
		}
		for _, want := range []string{"Count", "Err%", "TTFT", "TPS", "Tokens", "Total"} {
			if !strings.Contains(header, want) {
				t.Fatalf("width %d header missing %q: %q", width, want, header)
			}
		}
		col := func(line, sub string) int {
			idx := strings.Index(line, sub)
			if idx < 0 {
				return -1
			}
			return lipgloss.Width(line[:idx])
		}
		if hi, ri := col(header, "TPS50"), col(row, "182.3 tok/s"); hi != ri {
			t.Fatalf("width %d TPS header col %d != value col %d\nheader: %q\nrow:    %q", width, hi, ri, header, row)
		}
		if hi, ri := col(header, "Tokens"), col(row, "1.25k/998"); hi != ri {
			t.Fatalf("width %d Tokens header col %d != value col %d\nheader: %q\nrow:    %q", width, hi, ri, header, row)
		}
		for _, line := range strings.Split(m.viewInference(), "\n") {
			if w := lipgloss.Width(line); w > width {
				t.Fatalf("width %d line exceeds width: %q", width, line)
			}
		}
	}
}

func TestInferenceShowsLatencyHistograms(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 80, 24
	ttftVals := []float64{5, 20, 100, 600, 2000}
	totalVals := []float64{15, 80, 300, 1500, 5000}
	for i := range ttftVals {
		ttft, total := ttftVals[i], totalVals[i]
		m.requests = append(m.requests, metrics.Record{
			ExchangeID: "r" + string(rune('a'+i)), Agent: "crush", Provider: "p", Model: "m",
			StartedAt: time.Unix(1_700_000_000, 0), Finished: true, TTFTMS: &ttft, TotalMS: &total,
		})
	}
	m.aggregates = []live.AggregateRow{{Agent: "crush", Provider: "p", Model: "m", Count: 5}}
	out := stripANSI(m.viewInference())
	for _, want := range []string{"TTFT", "Total", "hist", "<50ms", "50ms-250ms", "250ms-1s", "1s+"} {
		if !strings.Contains(out, want) {
			t.Fatalf("inference histograms missing %q:\n%s", want, out)
		}
	}
	if lines := strings.Split(m.View(), "\n"); len(lines) > 24 {
		t.Fatalf("inference frame exceeds height: %d lines", len(lines))
	}
}

func TestCaptureUnparsedCountSumsOpEventCount(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }})
	m.view = ViewCapture
	m.ops = []live.OpEvent{
		{Time: now.Add(-time.Second), Level: "error", Probe: "flow", Code: "unparsed", Message: "burst", Count: 3},
		{Time: now.Add(-2 * time.Second), Level: "warn", Probe: "pipeline", Code: "unparsed", Message: "one"},
	}
	if got := captureUnparsedOps(m.ops); got != 4 {
		t.Fatalf("captureUnparsedOps = %d, want 4", got)
	}
}

func TestAgentSummariesMatchedRequiresMatchedPIDs(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }})
	m.profiles = []live.ProfileStatus{
		{Name: "enabled-no-pids", Enabled: true},
		{Name: "enabled-with-pids", Enabled: true, MatchedPIDs: []int{42}},
	}
	summaries := m.agentSummaries(now)
	byName := map[string]agentSummary{}
	for _, s := range summaries {
		byName[s.Name] = s
	}
	if byName["enabled-no-pids"].Matched {
		t.Fatal("enabled profile with no matched PIDs must not be marked matched")
	}
	if !byName["enabled-with-pids"].Matched {
		t.Fatal("enabled profile with matched PIDs must be marked matched")
	}
}

func TestSelectionKeyStableAcrossTopInsert(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	baseReqs := []metrics.Record{
		{ExchangeID: "r1", Agent: "a", Provider: "p", Model: "model-1", Endpoint: "/one", StartedAt: now.Add(-time.Minute), Finished: true},
		{ExchangeID: "r2", Agent: "b", Provider: "p", Model: "model-2", Endpoint: "/two", StartedAt: now.Add(-2 * time.Minute), Finished: true},
	}
	m := loaded(t, &fakeSource{requests: baseReqs}, now)
	m = key(t, m, "3")
	m = key(t, m, "down")
	m = key(t, m, "enter")
	if m.selectedKey != "req:r2" || m.selected != 1 || !m.detailOpen {
		t.Fatalf("initial request selection key=%q idx=%d detailOpen=%v", m.selectedKey, m.selected, m.detailOpen)
	}
	newest := metrics.Record{ExchangeID: "r0", Agent: "c", Provider: "p", Model: "model-new", Endpoint: "/new", StartedAt: now, Finished: true}
	mm, _ := m.Update(dataMsg{requests: append([]metrics.Record{newest}, baseReqs...)})
	m = mm.(Model)
	if m.selectedKey != "req:r2" || m.selected != 2 {
		t.Fatalf("request selection drifted: key=%q idx=%d", m.selectedKey, m.selected)
	}
	out := stripANSI(m.View())
	if !strings.Contains(out, "endpoint=/two") || strings.Contains(out, "endpoint=/new") {
		t.Fatalf("request detail did not stay on r2:\n%s", out)
	}
	// Removing the keyed record falls back to a valid clamped index.
	mm, _ = m.Update(dataMsg{requests: baseReqs[:1]})
	m = mm.(Model)
	if m.selected < 0 || m.selected >= m.itemCount() {
		t.Fatalf("request fallback selection invalid: idx=%d count=%d", m.selected, m.itemCount())
	}

	// Traffic selection follows FlowID across top inserts and keeps detail.
	baseFlows := []live.Flow{
		{FlowID: "f1", Agent: "a", Host: "one.example", Protocol: "tcp", LastSeen: now.Add(-time.Minute), Classification: live.ClassOther},
		{FlowID: "f2", Agent: "b", Host: "two.example", Protocol: "tcp", LastSeen: now.Add(-2 * time.Minute), Classification: live.ClassOther},
	}
	fm := loaded(t, &fakeSource{flows: baseFlows}, now)
	fm = key(t, fm, "4")
	fm = key(t, fm, "down")
	fm = key(t, fm, "enter")
	if fm.selectedKey != "flow:f2" || fm.selected != 1 || !fm.showDetail {
		t.Fatalf("initial flow selection key=%q idx=%d detail=%v", fm.selectedKey, fm.selected, fm.showDetail)
	}
	newFlow := live.Flow{FlowID: "f0", Agent: "c", Host: "new.example", Protocol: "tcp", LastSeen: now, Classification: live.ClassOther}
	mm, _ = fm.Update(dataMsg{flows: append([]live.Flow{newFlow}, baseFlows...)})
	fm = mm.(Model)
	if fm.selectedKey != "flow:f2" || fm.selected != 2 {
		t.Fatalf("flow selection drifted: key=%q idx=%d", fm.selectedKey, fm.selected)
	}
	out = stripANSI(fm.View())
	if !strings.Contains(out, "Flow: f2") || strings.Contains(out, "Flow: f0") {
		t.Fatalf("flow detail did not stay on f2:\n%s", out)
	}
	mm, _ = fm.Update(dataMsg{flows: baseFlows[:1]})
	fm = mm.(Model)
	if fm.selected < 0 || fm.selected >= fm.itemCount() {
		t.Fatalf("flow fallback selection invalid: idx=%d count=%d", fm.selected, fm.itemCount())
	}
}

func TestSelectionResetsOnFilterSortAndViewSwitch(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	reqs := []metrics.Record{
		{ExchangeID: "r1", Agent: "a", Provider: "p", Model: "alpha", StartedAt: now.Add(-time.Minute), Finished: true},
		{ExchangeID: "r2", Agent: "b", Provider: "p", Model: "beta", StartedAt: now.Add(-2 * time.Minute), Finished: true},
	}
	m := loaded(t, &fakeSource{requests: reqs}, now)
	m = key(t, m, "3")
	m = key(t, m, "down")
	if m.selected != 1 || m.selectedKey != "req:r2" {
		t.Fatalf("pre-filter selection idx=%d key=%q", m.selected, m.selectedKey)
	}
	m = key(t, m, "/")
	for _, ch := range []string{"b", "e", "t", "a"} {
		m = key(t, m, ch)
	}
	mm, cmd := m.Update(keyMsg("enter"))
	m = mm.(Model)
	if cmd != nil {
		m = applyLoad(t, m, cmd)
	}
	if m.selected != 0 || m.selectedKey != "req:r2" || m.view != ViewRequests {
		// r2 is the only match and becomes index 0; key still points at it.
		t.Fatalf("filter reset selection idx=%d key=%q view=%v", m.selected, m.selectedKey, m.view)
	}
	m = key(t, m, "2")
	if m.selected != 0 || m.selectedKey != "" || m.showDetail || m.detailOpen {
		t.Fatalf("view switch reset selection idx=%d key=%q detail=%v detailOpen=%v", m.selected, m.selectedKey, m.showDetail, m.detailOpen)
	}
	aggs := []live.AggregateRow{
		{Agent: "a", Provider: "p", Model: "m", Count: 1, TTFTP95: ptrF(10)},
		{Agent: "b", Provider: "p", Model: "n", Count: 2, TTFTP95: ptrF(5)},
		{Agent: "c", Provider: "p", Model: "o", Count: 3, TTFTP95: ptrF(1)},
	}
	am := loaded(t, &fakeSource{aggregates: aggs}, now)
	am = key(t, am, "2")
	am = key(t, am, "down")
	am = key(t, am, "s")
	if am.sortField != 1 || am.selected != 0 || am.selectedKey != "" {
		t.Fatalf("sort reset selection sort=%d idx=%d key=%q", am.sortField, am.selected, am.selectedKey)
	}
}

func TestAdvertisedControlsAreLiveAndCaptureFilterWorks(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	m := loaded(t, &fakeSource{ops: []live.OpEvent{
		{Time: now.Add(-time.Second), Level: "error", Probe: "tls", Code: "probe_skipped", Message: "missing symbols"},
		{Time: now.Add(-2 * time.Second), Level: "info", Probe: "watch", Code: "heartbeat", Message: "tick"},
		{Time: now.Add(-3 * time.Second), Level: "warn", Probe: "pipeline", Code: "unparsed", Message: "bad payload"},
	}}, now)

	m.view = ViewInference
	if strings.Contains(stripANSI(m.footerView()), "detail") {
		t.Fatalf("Inference footer advertises dead detail control: %s", stripANSI(m.footerView()))
	}
	m.view = ViewTraffic
	if strings.Contains(stripANSI(m.footerView()), "sort") {
		t.Fatalf("Traffic footer advertises dead sort control: %s", stripANSI(m.footerView()))
	}
	if !strings.Contains(stripANSI(m.helpView()), "Cycle sort (Inference)") {
		t.Fatalf("help must document sort as Inference-only:\n%s", stripANSI(m.helpView()))
	}

	m.view = ViewCapture
	m.filter = "unparsed"
	if got := m.itemCount(); got != 1 {
		t.Fatalf("capture filtered itemCount = %d, want 1", got)
	}
	out := stripANSI(m.viewCapture())
	if strings.Contains(out, "missing symbols") || strings.Contains(out, "heartbeat") || !strings.Contains(out, "bad payload") {
		t.Fatalf("capture filter did not apply to ops log:\n%s", out)
	}
	for _, probe := range []string{"pipeline", "unparsed"} {
		if !strings.Contains(out, probe) {
			t.Fatalf("capture filtered view missing %q:\n%s", probe, out)
		}
	}
	m.filter = "does-not-match"
	if got := m.itemCount(); got != 0 {
		t.Fatalf("capture non-matching itemCount = %d, want 0", got)
	}
	if out := stripANSI(m.viewCapture()); !strings.Contains(out, "no ops match filter") {
		t.Fatalf("capture filtered-empty placeholder missing:\n%s", out)
	}
	m.filter = ""
	if got := m.itemCount(); got != 3 {
		t.Fatalf("capture unfiltered itemCount = %d, want 3", got)
	}
}
