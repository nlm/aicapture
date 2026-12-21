# Agent Observability TUI Redesign Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Rebuild the TUI as a btop-inspired full-screen interface with five views (Overview, Inference, Requests, Traffic, Capture), compact formatting, profile/engine status, and updated controls, replacing the old four tabs.

**Architecture:** Keep Bubble Tea + ultraviolet cell-buffer widgets. Replace the tab model with a `ViewKind` view system and per-view render files; add shared number/duration formatters; extend the TUI data snapshot with profile and engine statuses from the live store; wire CLI status loops to populate those statuses.

**Tech Stack:** Go 1.26, Bubble Tea v1, lipgloss v1, ultraviolet cell buffers, existing `internal/live` store.

**Spec:** `docs/superpowers/specs/2026-12-21-agent-observability-redesign-design.md`. This is Plan 3 of 3; it assumes Plans 1 and 2 are complete.

## Global Constraints

- Full-screen alt-screen terminal UI, minimum 80x24 with centered resize message; `q`/`F10`/Ctrl+C quit.
- Five views: Overview, Inference, Requests, Traffic, Capture; keys `1`-`5`, `Tab`/`Shift+Tab`/`F2` cycle; default view Overview.
- Windows `15m`, `1h`, `24h`; default `15m`; live-only in-memory data.
- Durations: round to at most two decimals in the unit Go prints (`<1ms`: 10ns; `<1s`: 10µs; `>=1s`: 10ms), then `time.Duration.String()` (`850µs`, `12.01ms`, `2.51s`, `1m2s`, `1h2m3s`).
- Bytes: `B`/`KiB`/`MiB`/`GiB` at most one decimal (`512B`, `12.4KiB`); tokens/counts compact (`998`, `1.25k`, `1.2M`); percent at most one decimal (`0.4%`, `<0.1%`); rates like `182 tok/s`.
- Raw values in JSONL/Langfuse remain unchanged. Privacy rules unchanged; no SQLite/report/db flags.
- No new third-party TUI dependencies; reuse existing lipgloss/uv helpers.

## Review Focus

1. Empty state for every view (no requests, flows, ops, profiles, or engines): each view renders a clear placeholder/structure without panic or index errors.
2. Terminal resized below 80x24 and back: resize message appears with only `q`/`F10` quit working, and the normal view returns on resize without losing state.
3. Selection on lists when data shrinks, view switches, filter changes, or sort changes: selection clamps to a valid row and detail pane stays coherent.
4. Long/NaN/zero values in metrics: durations 0, negative, huge; nil TTFT/TPS pointers; zero percentages; filters matching nothing; all render compactly and never show `NaN` or long decimals.
5. Request/flow race: a request upserted while selected or shown in detail updates values in place; a flow closed/marked decoded while in Traffic detail shows the updated classification on next refresh.

---

### Task 1: Formatting helpers

**Files:**
- Create: `internal/tui/format.go`
- Create: `internal/tui/format_test.go`

**Interfaces:**
- Produces:
  - `func formatDuration(d time.Duration) string`
  - `func formatBytes(n int64) string`
  - `func formatCount(n int64) string`
  - `func formatRate(v float64) string`
  - `func formatPercent(frac float64) string`

- [ ] **Step 1: Write failing table tests**

```go
func TestFormatDuration(t *testing.T) {
	cases := map[time.Duration]string{
		0:                       "0s",
		850 * time.Microsecond:  "850µs",
		12*time.Millisecond + 12921210*time.Nanosecond: "12.01ms",
		2*time.Second + 512*time.Millisecond:          "2.51s",
		62 * time.Second:                               "1m2s",
		time.Hour + 2*time.Minute + 3*time.Second:      "1h2m3s",
	}
	for in, want := range cases {
		if got := formatDuration(in); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", in, got, want)
		}
	}
	if got := formatDuration(-time.Second); got != "0s" {
		t.Errorf("negative = %q, want 0s", got)
	}
}

func TestFormatUnits(t *testing.T) {
	if got := formatBytes(12698); got != "12.4KiB" { t.Errorf("bytes = %q", got) }
	if got := formatBytes(512); got != "512B" { t.Errorf("bytes = %q", got) }
	if got := formatCount(1250); got != "1.25k" { t.Errorf("count = %q", got) }
	if got := formatCount(1_200_000); got != "1.2M" { t.Errorf("count = %q", got) }
	if got := formatRate(182.34); got != "182.3 tok/s" { t.Errorf("rate = %q", got) }
	if got := formatPercent(0.0042); got != "0.4%" { t.Errorf("pct = %q", got) }
	if got := formatPercent(0.0004); got != "<0.1%" { t.Errorf("pct = %q", got) }
	if got := formatPercent(0); got != "0%" { t.Errorf("pct = %q", got) }
	if got := formatRate(math.NaN()); got != "-" { t.Errorf("NaN rate = %q", got) }
	if got := formatPercent(math.NaN()); got != "-" { t.Errorf("NaN pct = %q", got) }
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/tui -run 'TestFormat' -v`
Expected: FAIL (helpers missing).

- [ ] **Step 3: Implement**

Round duration by thresholds (`<1ms` -> `Round(10*time.Nanosecond)`, `<1s` -> `Round(10*time.Microsecond)`, else `Round(10*time.Millisecond)`), clamp negative/zero to `0s`, return `.String()`. Bytes base 1024 with one decimal trimmed; counts k/M/B with up to two decimals trimmed; rate one decimal trimmed + `" tok/s"` (guard NaN/Inf -> `"-"`); percent input fraction (`0.0042` -> `0.4%`, nonzero below 0.001 -> `<0.1%`, NaN -> `"-"`).

- [ ] **Step 4: Run tests**

Run: `go test ./internal/tui -run TestFormat`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tui/format.go internal/tui/format_test.go
git commit -m "add compact TUI metric formatters"
```

---

### Task 2: Five-view model and shared controls

**Files:**
- Modify: `internal/tui/model.go`, `internal/tui/model_test.go`, `internal/tui/widgets_test.go`
- Create: `internal/tui/views.go`

**Interfaces:**
- Consumes: `live.Store` via `live_source.go` (Plan 1), `metrics`.
- Produces:
  - `type ViewKind int` with `ViewOverview, ViewInference, ViewRequests, ViewTraffic, ViewCapture`; `func (v ViewKind) String() string` ("Overview", "Inference", "Requests", "Traffic", "Capture")
  - Model fields: `view ViewKind`, keeps `window`, `selected`, `showDetail`, `help`, `width`, `height`, `filter`, `filtering`, `filterInput`, `paused`, `sortField`; data: `requests`, `aggregates`, `flows`, `ops`, `probeOps`, `profiles []live.ProfileStatus`, `engines []live.EngineStatus`, `sessionStart time.Time`
  - `statusSource` interface: `ProfileStatuses() []live.ProfileStatus`, `EngineStatuses() []live.EngineStatus`; `live.Store` implements it; `loadCmd` fetches when supported
  - `Options.Mode string` (set by CLI in Plan 2; empty defaults to `all`); `func (m Model) modeAllows(v ViewKind) bool` (Inference/Requests need `all|inference`; Traffic needs `all|traffic`; Overview/Capture always); disabled views render a clear `mode ... disabled` placeholder
  - Keys: `1`-`5` views; `tab`/`f2` next; `shift+tab` previous; `up`/`down`/`j`/`k`; `pgup`/`pgdown` move 10; `enter`/`f8` detail on Requests/Traffic; `/`/`f4` filter; `c` clear; `w`/`f6` window; `s`/`f3` sort; `p`/`f7` pause; `r`/`f5` refresh; `?`/`f1` help; `esc` close help; `q`/`f10`/`ctrl+c` quit
  - Switching views resets `selected`, `showDetail`, and clears `filter`; switching window resets `selected`
  - `func (m Model) clampSelection() Model` invoked after data updates; `func (m Model) itemCount() int` per view (Overview/Capture: 0; Requests: `len(m.visibleRequests())`; Traffic: `len(m.visibleFlows())`; Inference: `len(sortedAggregates())`); filtering is applied in model helpers (`visibleRequests`, `visibleFlows`, aggregates filter) so tests and live refreshes stay consistent

- [ ] **Step 1: Write failing model tests**

Add to `model_test.go`:

```go
func TestViewNavigationAndKeys(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	if m.view != ViewOverview { t.Fatal("default view must be Overview") }
	m = key(t, m, "2")
	if m.view != ViewInference { t.Fatalf("view = %v", m.view) }
	m = key(t, m, "tab"); if m.view != ViewRequests { t.Fatalf("tab -> %v", m.view) }
	m = key(t, m, "shift+tab"); if m.view != ViewInference { t.Fatalf("shift+tab -> %v", m.view) }
	m = key(t, m, "5"); if m.view != ViewCapture { t.Fatalf("5 -> %v", m.view) }
	m = key(t, m, "1"); if m.view != ViewOverview { t.Fatalf("1 -> %v", m.view) }
}

func TestOverviewAndCaptureHaveNoSelection(t *testing.T) {
	m := NewModel(&fakeSource{requests: []metrics.Record{{ExchangeID: "a"}}}, Options{})
	m.view = ViewCapture
	m.selected = 3
	m = m.clampSelection()
	if m.selected != 0 { t.Fatalf("selected = %d, want 0", m.selected) }
}

func TestSelectionClampsAfterFilterSortAndViewSwitch(t *testing.T) {
	m := NewModel(&fakeSource{requests: []metrics.Record{{ExchangeID: "a"}, {ExchangeID: "b"}}}, Options{})
	m.view = ViewRequests
	m.requests = []metrics.Record{{ExchangeID: "a"}, {ExchangeID: "b"}}
	m.selected = 1
	m = key(t, m, "/")
	m.filterInput = "nomatch"
	m = key(t, m, "enter")
	if m.filter != "nomatch" { t.Fatalf("filter = %q", m.filter) }
	m = m.clampSelection()
	if m.selected != 0 { t.Fatalf("selected after filter = %d", m.selected) }
	m.filter = ""
	m.selected = 1
	m = key(t, m, "4")
	if m.selected != 0 || m.view != ViewTraffic { t.Fatalf("view/selection after switch: %v %d", m.view, m.selected) }
}

func TestEmptyViewsRenderWithoutPanic(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 100, 30
	for v := ViewOverview; v <= ViewCapture; v++ {
		m.view = v
		if got := m.View(); got == "" { t.Fatalf("view %v rendered empty", v) }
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
```

Include a helper `key(t, m, k)` dispatching `tea.KeyMsg{Type: ..., String: k}` (use `tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}` for single keys and typed keys for `tab`/`shift+tab`/etc.).

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/tui -run 'TestView|TestOverview|TestEmptyViews' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Add `views.go` with `ViewKind` and `String`. Refactor `Model.Update` for the key map and view switching; extend `dataMsg` + `loadCmd` to fetch `ProfileStatuses`/`EngineStatuses` when data source implements `statusSource`; set `sessionStart` in `NewModel` using `currentNow()`. Remove `tab` field; render dispatch in `view.go` switches on `m.view` calling `viewOverview()`, `viewInference()`, `viewRequests()`, `viewTraffic()`, `viewCapture()` (temporary stubs returning "soon" until later tasks in this plan, then replaced task-by-task).

- [ ] **Step 4: Run tests**

Run: `go test ./internal/tui`
Expected: PASS (old view tests may need adaption to new dispatch; update them with Task 3-7).

- [ ] **Step 5: Commit**

```bash
git add internal/tui
git commit -m "introduce five-view TUI model and key controls"
```

---

### Task 3: Overview view (btop-style pulse)

**Files:**
- Create: `internal/tui/view_overview.go`
- Create: `internal/tui/view_overview_test.go`
- Modify: `internal/tui/model.go` (overview stats helpers), `internal/tui/view.go` (wire viewOverview)

**Interfaces:**
- Consumes: model snapshot data + `format*` + existing uv widgets.
- Produces:
  - `func (m Model) viewOverview() string`
  - `type agentSummary struct { Name string; Matched bool; Active int; ReqPerMin int; TokPerSec float64; TTFT P50 *float64; ErrorPct float64; TrafficBytesPerMin int64 }`
  - `func (m Model) agentSummaries(now time.Time) []agentSummary`

- [ ] **Step 1: Write failing overview tests**

```go
func TestOverviewShowsAgentMetricsAndTopEndpoints(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	ttft := 12.01292121
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }, Since: 15 * time.Minute})
	m.width, m.height = 120, 40
	m.requests = []metrics.Record{
		{ExchangeID: "a", Agent: "crush", Provider: "anthropic", Model: "claude", StartedAt: now.Add(-10 * time.Second), Finished: true, TTFTMS: &ttft, Error: ""},
		{ExchangeID: "b", Agent: "crush", Provider: "anthropic", Model: "claude", StartedAt: now.Add(-5 * time.Second), Finished: false},
	}
	m.flows = []live.Flow{{FlowID: "f", Agent: "crush", Host: "api.anthropic.com", LastSeen: now.Add(-time.Second), BytesIn: 2048}}
	out := m.viewOverview()
	for _, want := range []string{"crush", "anthropic", "api.anthropic.com", "12.01ms", "2.0KiB"} {
		if !strings.Contains(out, want) { t.Fatalf("overview missing %q:\n%s", want, out) }
	}
}
```

Look for exact formatted substrings your implementation uses (adjust the expected bytes string only if your formatter chooses a different standard rounding; `2048` must be `2KiB` per formatter).

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/tui -run TestOverview -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Overview panels: top global meters (total requests in window, errors, active streams/pending, tokens in/out, captured bytes), per-agent rows using `agentSummaries` (active = unfinished requests; req/min = finished requests started in last 60s scaled to per-minute; tok/s = sum output tokens / sum generation seconds for streaming rows; TTFT p50 from `TTFTMS` values; error fraction of finished with `Error != ""`; traffic bytes/min from flows last seen in last 60s), sparkline graphs from existing uv sparkline helpers (requests/tokens over window buckets), top providers/models table, top external endpoints table from flows, and capture health strip from `m.profiles`/`m.engines`. Use `formatDuration`, `formatBytes`, `formatCount`, `formatRate`, `formatPercent` everywhere.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/tui -run TestOverview`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tui
git commit -m "add btop-style overview view"
```

---

### Task 4: Inference view

**Files:**
- Create: `internal/tui/view_inference.go`
- Create: `internal/tui/view_inference_test.go`
- Modify: `internal/tui/view.go` (wire viewInference; remove/merge old aggregate rendering helpers)

**Interfaces:**
- Produces:
  - `func (m Model) viewInference() string` (uses `m.aggregates`, sorting by `sortFields`, detail/selection row)
  - Agent column added to aggregate rows; all latency/rate/token cells formatted via Task 1 helpers (`formatDuration` on ms values as `time.Duration(v*float64(time.Millisecond))`)

- [ ] **Step 1: Write failing tests**

```go
func TestInferenceViewFormatsAndSorts(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	ttft := 12.01292121
	m.aggregates = []live.AggregateRow{
		{Agent: "crush", Provider: "anthropic", Model: "claude", Stream: true, Count: 3, TTFTP50: &ttft},
		{Agent: "claude", Provider: "openai", Model: "gpt", Stream: false, Count: 10},
	}
	out := m.viewInference()
	if !strings.Contains(out, "crush") || !strings.Contains(out, "12.01ms") || !strings.Contains(out, "10") {
		t.Fatalf("inference view:\n%s", out)
	}
	m.sortField = 4 // count sort field per sortFields
	out = m.viewInference()
	if strings.Index(out, "claude") > strings.Index(out, "crush") {
		t.Fatalf("expected count sort to put count=10 before count=3:\n%s", out)
	}
}
```

(Adjust the sort assertion to the implementation's sort direction: existing `s` cycles `ttft_p95 -> total_p50 -> tps_p50 -> errors -> count`; ensure selecting count sorts descending by count and test the actual string positions.)

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/tui -run TestInferenceView -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Port existing `viewAggregate` table into `viewInference` adding Agent column, keep latency histograms/top panels, replace raw `%.1fms`/`%.0f` formatting with Task 1 helpers, sort by current `sortField` ascending/descending consistent with existing behavior (errors/count descending), show detail line/help when empty (`"no inference requests in window"`).

- [ ] **Step 4: Run tests**

Run: `go test ./internal/tui -run TestInferenceView`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tui
git commit -m "rebuild inference analytics view"
```

---

### Task 5: Requests view and detail pane

**Files:**
- Create: `internal/tui/view_requests.go`
- Create: `internal/tui/view_requests_test.go`
- Modify: `internal/tui/view.go` (wire viewRequests; remove old live view code/tests)

**Interfaces:**
- Produces: `func (m Model) viewRequests() string`; uses `m.requests` filtered by current filter (agent/provider/model/process substring case-insensitive), newest first; detail pane when `m.showDetail` selected row.

- [ ] **Step 1: Write failing tests**

```go
func TestRequestsViewDetailAndFormatting(t *testing.T) {
	ttft, total, gap := 240.5, 1500.0, 12.0129
	chunks := 40
	in, outTok := int64(120), int64(80)
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	m.requests = []metrics.Record{{
		ExchangeID: "e1", Agent: "crush", Provider: "anthropic", Model: "claude", PName: "crush", PID: 42,
		Endpoint: "/v1/messages", Stream: true, Status: 200, Finished: true,
		StartedAt: time.Now().Add(-time.Second), TTFTMS: &ttft, TotalMS: &total, GapP50MS: &gap,
		Chunks: &chunks, InputTokens: &in, OutputTokens: &outTok,
	}}
	out := m.viewRequests()
	if !strings.Contains(out, "crush") || !strings.Contains(out, "claude") || !strings.Contains(out, "240.5ms") {
		t.Fatalf("requests view:\n%s", out)
	}
	m.showDetail = true
	out = m.viewRequests()
	for _, want := range []string{"/v1/messages", "12.01ms", "1.5s", "80"} {
		if !strings.Contains(out, want) { t.Fatalf("detail missing %q:\n%s", want, out) }
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/tui -run TestRequestsView -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

List columns: time (`15:04:05`), agent, provider/model, stream marker, status, TTFT, total, tokens, error marker; fixed-width truncation for narrow terminals; filter applies. Detail pane: identity (agent, pid/comm, endpoint, provider/model, stream, status), waterfall timings via `formatDuration` from `HeadersMS`/`TTFTMS`/`GenerationMS`/`TotalMS`, gaps p50/p95/max, tokens (mark estimated when `OutputTokensEstimated` set), error text, pending indicator. Empty list placeholder.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/tui -run TestRequestsView`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tui
git commit -m "rebuild live requests view with detail pane"
```

---

### Task 6: Traffic view (audit)

**Files:**
- Create: `internal/tui/view_traffic.go`
- Create: `internal/tui/view_traffic_test.go`
- Modify: `internal/tui/view.go` (wire viewTraffic; remove old audit view code/tests)

**Interfaces:**
- Produces: `func (m Model) viewTraffic() string`; uses `m.flows` filtered by filter substring (agent/host/remote/classification) and classification/host via model filter; newest `LastSeen` first; detail pane; side summary.

- [ ] **Step 1: Write failing tests**

```go
func TestTrafficViewAuditStates(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }, Since: 15 * time.Minute})
	m.sessionStart = now.Add(-2 * time.Minute)
	m.width, m.height = 120, 40
	m.flows = []live.Flow{
		{FlowID: "f1", Agent: "crush", Comm: "crush", PID: 7, Protocol: "tcp", RemoteAddr: "160.79.104.10:443",
			Host: "api.anthropic.com", HostSource: "sni", DNSNames: []string{"api.anthropic.com"},
			FirstSeen: now.Add(-time.Minute), LastSeen: now.Add(-time.Second), BytesOut: 100, BytesIn: 2048,
			Classification: live.ClassInference, InferenceDecoded: true},
		{FlowID: "f2", Agent: "claude", Comm: "claude", Protocol: "udp", RemoteAddr: "8.8.8.8:443",
			FirstSeen: now.Add(-time.Minute), LastSeen: now.Add(-time.Second), BytesOut: 50, BytesIn: 60,
			Classification: live.ClassInference, InferenceDecoded: false},
	}
	out := m.viewTraffic()
	for _, want := range []string{"crush", "api.anthropic.com", "2KiB", "inference (undecoded)", "new"} {
		if !strings.Contains(out, want) { t.Fatalf("traffic view missing %q:\n%s", want, out) }
	}
	m.selected = 1
	m.showDetail = true
	out = m.viewTraffic()
	for _, want := range []string{"8.8.8.8:443", "udp", "claude"} {
		if !strings.Contains(out, want) { t.Fatalf("traffic detail missing %q:\n%s", want, out) }
	}
	m.flows[1].Host = "updated.test"
	m.flows[1].InferenceDecoded = true
	out = m.viewTraffic()
	if !strings.Contains(out, "updated.test") { t.Fatalf("detail did not reflect updated flow:\n%s", out) }
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/tui -run TestTrafficView -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

List: time (`LastSeen`), agent, endpoint (`Host` if set else `RemoteAddr`), protocol, classification label (`inference`, `inference (undecoded)`, `other`), bytes in/out via `formatBytes`. New endpoints (flows with `FirstSeen.After(m.sessionStart)`) get a `new` marker. Detail: all `DNSNames`, SNI/Host source, local/remote, pid/comm/cgroup (if set), first/last seen as clock or duration ago using `formatDuration(now.Sub(...))`, bytes/packets. Summary side panel: top endpoints, per-agent total bytes, undecoded inference count warning. Empty placeholder `"no external traffic in window"`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/tui -run TestTrafficView`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tui
git commit -m "rebuild traffic audit view with undecoded warnings"
```

---

### Task 7: Capture view (profiles, engines, ops)

**Files:**
- Create: `internal/tui/view_capture.go`
- Create: `internal/tui/view_capture_test.go`
- Modify: `internal/tui/view.go` (wire viewCapture; remove old ops view code/tests)

**Interfaces:**
- Produces: `func (m Model) viewCapture() string`; uses `m.profiles`, `m.engines`, `m.ops` (newest first, scrollable with selection), `m.probeOps`.

- [ ] **Step 1: Write failing test**

```go
func TestCaptureViewProfilesEnginesAndOps(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	m.profiles = []live.ProfileStatus{{Name: "crush", Enabled: true, Executables: []string{"crush"},
		GoTLS: []string{"/usr/bin/crush"}, MatchedPIDs: []int{10, 11}, ProbeState: "running"}}
	m.engines = []live.EngineStatus{{Name: "flow", State: "error", Detail: "flow collector requires kernel BTF"}}
	m.ops = []live.OpEvent{{Time: time.Now(), Level: "warn", Probe: "tls", Code: "probe_skipped", Message: "missing symbols"}}
	out := m.viewCapture()
	for _, want := range []string{"crush", "/usr/bin/crush", "flow", "error", "missing symbols"} {
		if !strings.Contains(out, want) { t.Fatalf("capture view missing %q:\n%s", want, out) }
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/tui -run TestCaptureView -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Sections: Profiles list (name, enabled/disabled, executables, resolved gotls, matched PIDs or `no matching processes`, probe state/last error); Engines status line/badges (`tls`, `gotls:...`, `gnutls`, `flow` with state and detail); summary counts of unparsed ops events and unattributed requests (`Agent == ""` in `m.requests`); Ops log with level colors (reuse existing level styles), selectable rows, newest first, empty placeholder `"no ops events yet"`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/tui -run TestCaptureView`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tui
git commit -m "add capture health and profiles view"
```

---

### Task 8: Populate profile and engine statuses from CLI

**Files:**
- Create: `internal/cli/status.go`
- Create: `internal/cli/status_test.go`
- Modify: `internal/cli/capture.go`, `internal/cli/cli.go`

**Interfaces:**
- Consumes: `profiles.Set`, `profiles.Matcher`, `probes.Status`, `live.ProfileStatus`, `live.EngineStatus`.
- Produces:
  - `func profileStatuses(set *profiles.Set, matcher *profiles.Matcher) []live.ProfileStatus` (sorted by name; `MatchedPIDs` from `matcher.MatchedPIDs`; probe state from latest probe ops or `"configured"` default)
  - `func engineStatuses(statuses []probes.Status) []live.EngineStatus` (`Name`, `State` = `running`/`skipped`/`stopped`, `Detail` = `LastError`)
  - `func mergeFlowStatus(inference []live.EngineStatus, flow live.EngineStatus) []live.EngineStatus`
  - TUI runtime: `captureHooks.OnStatus` stores latest inference engine statuses and updates live store merged with current flow status; a 1s ticker updates profile statuses in live store using `matcher.ScopePIDs()`/`MatchedPIDs`; flow goroutine sets `flow` engine `ok`/`error`/`disabled` + detail.

- [ ] **Step 1: Write failing tests**

```go
func TestEngineAndFlowStatusMerge(t *testing.T) {
	got := engineStatuses([]probes.Status{{Name: "tls", Running: true}, {Name: "gnutls", Skipped: true}, {Name: "gotls:/x", LastError: "boom"}})
	if len(got) != 3 || got[0].State != "running" || got[2].State != "stopped" || got[2].Detail != "boom" {
		t.Fatalf("engine statuses = %+v", got)
	}
	merged := mergeFlowStatus(got, live.EngineStatus{Name: "flow", State: "ok"})
	if len(merged) != 4 || merged[3].Name != "flow" { t.Fatalf("merged = %+v", merged) }
}

func TestProfileStatusesMatchedPIDs(t *testing.T) {
	set := testProfilesSet(t) // helper builds a Set with crush enabled
	m := profiles.NewMatcher(set, fakeProcForStatus{})
	got := profileStatuses(set, m)
	if len(got) != 1 || got[0].Name != "crush" || !got[0].Enabled || len(got[0].MatchedPIDs) != 1 || got[0].MatchedPIDs[0] != 10 {
		t.Fatalf("profile statuses = %+v", got)
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/cli -run 'TestEngineAndFlowStatusMerge|TestProfileStatuses' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Add helpers and wire in `runTUICmd`: create `statusState` with mutex holding `inference []live.EngineStatus` and `flow live.EngineStatus`; `publishStatuses()` calls `liveStore.SetEngineStatuses(mergeFlowStatus(...))`; `captureHooks.OnStatus` updates `inference` + publish; flow collector start/finish/error updates `flow` + publish; 1s ticker calls `liveStore.SetProfileStatuses(profileStatuses(set, matcher))` and refreshes scope. When inference mode disabled, set probe statuses to disabled/empty (`flow` disabled when traffic disabled, with Detail "disabled by mode"). Do not break `capture` command (hooks.OnStatus nil or verbose logging only).

- [ ] **Step 4: Run tests**

Run: `go test ./internal/cli`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cli
git commit -m "populate live profile and engine statuses for TUI"
```

---

### Task 9: Frame, help, responsive layout, old-view cleanup, and docs

**Files:**
- Modify: `internal/tui/view.go` (top bar, status strip, footer, help overlay)
- Modify: `internal/tui/*_test.go` (remove obsolete tab tests; update snapshots)
- Modify: `internal/tui/uv_widgets.go` if shared bar/graph helpers need Agent/secondary labels
- Modify: `README.md` (TUI section, keys, views, formatting)
- Modify: `docs/ROADMAP.md`

**Interfaces:**
- Produces: final `Model.View()` frame: top bar (brand, `1 Overview`..`5 Capture` presets with active highlight, clock, mode badge if available from engine statuses, paused badge), status strip (profiles with matched/probe dots, engine health, window label, active filter), content (`viewOverview` etc.), footer context key hints, help overlay; min-size check unchanged (80x24).

- [ ] **Step 1: Write failing frame tests**

```go
func TestFrameShowsPresetsStatusAndHelp(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{Mode: "all"})
	m.width, m.height = 120, 40
	m.engines = []live.EngineStatus{{Name: "tls", State: "running"}, {Name: "flow", State: "ok"}}
	m.profiles = []live.ProfileStatus{{Name: "crush", Enabled: true, MatchedPIDs: []int{10}}}
	out := m.View()
	for _, want := range []string{"1 Overview", "2 Inference", "3 Requests", "4 Traffic", "5 Capture", "tls", "flow", "15m", "mode:all", "q quit"} {
		if !strings.Contains(out, want) { t.Fatalf("frame missing %q:\n%s", want, out) }
	}
	m.help = true
	out = m.View()
	if !strings.Contains(out, "Key Help") && !strings.Contains(out, "Help") { t.Fatalf("help overlay missing:\n%s", out) }
}

func TestSmallTerminalStillQuits(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 70, 20
	if !strings.Contains(m.View(), "Terminal too small") { t.Fatal("small message missing") }
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if cmd == nil { t.Fatal("q must return quit command") }
	sizeMsg := tea.WindowSizeMsg{Width: 120, Height: 40}
	next, _ := m.Update(sizeMsg)
	if strings.Contains(next.(Model).View(), "Terminal too small") { t.Fatal("normal view did not return after resize") }
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/tui -run 'TestFrame|TestSmallTerminal' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Build the frame in `view.go`; footer shows keys relevant to active view; help overlay lists all keys from the spec table; reuse existing styles and uv widgets, ensure wide terminals use columns and narrow collapse. Remove now-unused old tab view functions (viewLive/viewAggregate/viewOps/viewAudit) and their tests once all five new views pass. Update README TUI section with the five views, keys table, live-only model, formatting examples, and profile/traffic descriptions; update ROADMAP to remove completed TUI items.

- [ ] **Step 4: Full verification**

Run: `gofmt -l . && go vet ./... && go test ./... && go build ./cmd/aicapture`
Expected: no gofmt output, vet/test/build PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tui README.md docs/ROADMAP.md
git commit -m "complete btop-style TUI frame, help, and docs"
```
