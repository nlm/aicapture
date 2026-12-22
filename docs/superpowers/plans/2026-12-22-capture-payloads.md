# Capture Payloads and Full Request Detail Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add opt-in in-memory request/response payload capture and a scrollable full-screen Requests detail overlay opened with Enter.

**Architecture:** Metrics records carry optional copied payload slices; the live store retains them under a 64 MiB budget with oldest-first eviction; the TUI renders a scrollable request detail overlay including sanitized payload text. Sinks explicitly ignore payload fields.

**Tech Stack:** Go 1.26, Bubble Tea, Lip Gloss, existing HTTP/1.1/2 parser.

**Spec:** `docs/superpowers/specs/2026-12-22-capture-payloads-design.md`

## Global Constraints

- Linux only; Go 1.26+; no CGO.
- Payload capture is opt-in and off by default; headers are never captured or displayed.
- Captured payloads live in process memory only; never written to JSONL or Langfuse.
- Per-body caps stay 1 MiB (request) and 8 MiB (response); live total payload cap is 64 MiB.
- Minimum TUI size 80x24; `fitFrame` height/width budget must never be exceeded.
- Untracked `aicapture.conf` must never be staged or committed.

## Review Focus

- Oversized request/response bodies: truncation flags and displayed byte counts match observed body bytes (`RequestBytes`/`ResponseBytes`).
- Binary/control/ANSI payload bytes: terminal output contains no raw escape/C0 bytes; long lines and Unicode stay within terminal width.
- Memory accounting with repeated `Save` for the same exchange ID: no double counting; eviction clears oldest payloads, sets `PayloadsEvicted`, and preserves metadata.
- Overlay lifecycle: opening from Requests, scrolling, closing, live data refresh, window changes, resizing, and disappearing exchanges keep a valid frame and selection.
- Streaming and incomplete/error exchanges: SSE response payloads and partial payloads on errors are captured (up to caps), not dropped.

---

### Task 1: Capture payload fields in metrics and keep sinks payload-free

**Files:**
- Modify: `internal/metrics/record.go`
- Modify: `internal/metrics/extractor.go`
- Create: `internal/metrics/payload_test.go`
- Modify: `internal/jsonsink/sink_test.go`
- Modify: `internal/langfuse/events_test.go`

**Interfaces:**
- Consumes: existing `httpstream.Event`, extractor buffers `st.reqBuf`/`st.respBuf` and counters `st.reqBytes`/`st.respBytes`.
- Produces:
  - `metrics.Options.CapturePayloads bool`
  - `metrics.Record.RequestPayload []byte`
  - `metrics.Record.ResponsePayload []byte`
  - `metrics.Record.RequestPayloadTruncated bool`
  - `metrics.Record.ResponsePayloadTruncated bool`
  - `metrics.Record.PayloadsEvicted bool`
  - `(*metrics.Extractor).Handle` populates payloads only when `Options.CapturePayloads` is true.

- [ ] **Step 1: Write failing extractor payload tests**

Create `internal/metrics/payload_test.go` with tests:

```go
func TestExtractorCapturesRequestAndResponsePayloads(t *testing.T)
func TestExtractorOmitsPayloadsByDefault(t *testing.T)
func TestExtractorMarksTruncatedPayloads(t *testing.T)
```

Assertions:
- With `Options{CapturePayloads: true}`, feed `EventRequestHeaders` (`POST`, `api.openai.com`, `/v1/chat/completions`), `EventRequestBodyChunk` (`{"model":"m","messages":[{"content":"hello"}]}`), `EventRequestBodyComplete`, `EventResponseHeaders` (200), `EventResponseBodyChunk` (`{"choices":[{"message":{"content":"hi"}}]}`), `EventResponseBodyComplete`.
- The pending record has `RequestPayload` equal to the request body and nil/empty `ResponsePayload`; the finalized record has both payloads exactly equal to the bodies; both truncated flags false.
- With `Options{}` both payload fields are empty/nil and both truncated flags false.
- With `Options{CapturePayloads: true}` and a request body of `maxRequestBody+50` bytes containing a recognizable ASCII prefix and suffix, `len(RequestPayload) == maxRequestBody`, `RequestPayloadTruncated == true`, and `RequestBytes == maxRequestBody+50`; do the same for a response body of `maxResponseBody+50` bytes.
- Feed an SSE exchange (`Content-Type: text/event-stream`, `EventSSE` with `data: ...`, `Done: true`) and assert `ResponsePayload` contains the raw SSE bytes when capture is enabled.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/metrics -run 'TestExtractor(Captures|Omits|Marks)' -v`
Expected: FAIL because `CapturePayloads` and payload fields do not exist.

- [ ] **Step 3: Implement payload capture**

In `internal/metrics/record.go`, add `CapturePayloads bool` to `Options` and the five fields above to `Record`.

In `internal/metrics/extractor.go`:
- In `handleRequestBodyComplete`, populate `RequestPayload` with a fresh copy of `st.reqBuf` and `RequestPayloadTruncated` as `st.reqBytes > int64(len(st.reqBuf))` when `x.opt.CapturePayloads` is true.
- In `finalize`, populate both payload copies and both truncation flags the same way (`st.respBytes > int64(len(st.respBuf))`).
- Ensure copies are independent of `st.reqBuf`/`st.respBuf` (e.g. `append([]byte(nil), st.reqBuf...)`).

- [ ] **Step 4: Add sink omission tests and implement nothing in sinks**

Add to `internal/jsonsink/sink_test.go`:

```go
func TestEncodeOmitsPayloads(t *testing.T)
```

Encode a record with `RequestPayload: []byte("SECRET_REQ")`, `ResponsePayload: []byte("SECRET_RESP")`, `PayloadsEvicted: true`; assert encoded bytes contain neither secret nor `request_payload`/`response_payload`/`payloads_evicted`.

Add to `internal/langfuse/events_test.go`:

```go
func TestEventsMetadataOmitsPayloads(t *testing.T)
```

Marshal `Events(record)` to JSON and assert neither `SECRET_REQ` nor `SECRET_RESP` appears.

- [ ] **Step 5: Run tests**

Run: `go test ./internal/metrics ./internal/jsonsink ./internal/langfuse -v`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/metrics/record.go internal/metrics/extractor.go internal/metrics/payload_test.go internal/jsonsink/sink_test.go internal/langfuse/events_test.go
git commit -m "capture request and response payloads on metrics records"
```

---

### Task 2: Bound payload memory in the live store

**Files:**
- Modify: `internal/live/store.go`
- Modify: `internal/live/store_test.go`

**Interfaces:**
- Consumes: `metrics.Record` payload fields from Task 1.
- Produces:
  - `live.Options.MaxPayloadBytes int64` (default `64 << 20`)
  - `Store.Save` deep-copies payloads and enforces the payload budget.
  - Internal `Store.payloadBytes int64` kept in sync.

- [ ] **Step 1: Write failing store tests**

Add to `internal/live/store_test.go`:

```go
func TestStoreEvictsOldestPayloadsOverBudget(t *testing.T)
func TestStoreReplacesPayloadAccountingForSameExchange(t *testing.T)
func TestStoreClonesPayloadsOnSave(t *testing.T)
func TestStorePruneSubtractsPayloadBytes(t *testing.T)
```

Assertions:
- With `Options{MaxPayloadBytes: 10, Now: func() time.Time { return now }}`:
  - Save r1 (StartedAt now-3m, request payload 6 bytes), r2 (now-2m, 3 bytes), r3 (now-1m, 3 bytes). After r3, total would be 12 > 10, so r1's payloads are cleared and `r1.PayloadsEvicted == true`; r2/r3 payloads remain; all three records still exist in `ListRequests`.
- Replace test: save `ExchangeID: "e1"` with 8-byte payload, then save same ID with 4-byte payload; save `"e2"` with 6-byte payload. With cap 10 no payload is evicted (`payloadBytes == 10`).
- Clone test: mutate the input byte slice after `Save`; `ListRequests` returns the original bytes. Mutating returned slice must not change stored bytes (optional check).
- Prune test: save an expired record with payload, advance the fake clock beyond `MaxAge`, call `ListRequests` to prune, then save a fresh record whose payload fits only if the pruned bytes were subtracted. Assert no eviction and expected `PayloadsEvicted` state.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/live -run 'TestStore(Evicts|Replaces|Clones|PruneSub)' -v`
Expected: FAIL on unknown field `MaxPayloadBytes` and payload accounting.

- [ ] **Step 3: Implement payload budget**

In `internal/live/store.go`:
- Add `const defaultMaxPayloadBytes int64 = 64 << 20`, `MaxPayloadBytes int64` to `Options`, initialize when `<= 0`, add `payloadBytes int64` to `Store`.
- In `Save`: clone non-nil payload slices (`append([]byte(nil), ...)`), subtract old record's payload bytes if the ID already exists, store new record, add its payload bytes, then call `prunePayloadsLocked()`.
- `prunePayloadsLocked` sorts request IDs with payload bytes oldest-first by `StartedAt` (tie-break ID), clears `RequestPayload`/`ResponsePayload`, sets `PayloadsEvicted = true`, updates map entry and `payloadBytes`, stopping once `payloadBytes <= MaxPayloadBytes`.
- In `pruneRequestsLocked`, subtract deleted record payload bytes before delete; add a helper `recordPayloadSize(r metrics.Record) int64`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/live -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/live/store.go internal/live/store_test.go
git commit -m "bound live payload memory with oldest-first eviction"
```

---

### Task 3: Wire config, CLI flag, and pipeline options

**Files:**
- Modify: `internal/config/config.go`
- Modify: `internal/config/config_test.go`
- Modify: `internal/cli/cli.go`
- Modify: `internal/cli/capture.go`
- Modify: `internal/pipeline/pipeline.go`
- Modify: `internal/pipeline/pipeline_test.go`
- Modify: `README.md`

**Interfaces:**
- Consumes: `metrics.Options.CapturePayloads`, `live.Options.MaxPayloadBytes`.
- Produces:
  - `config.Config.CapturePayloads bool` with TOML key `capture_payloads`.
  - `aicapture tui --capture-payloads` forces `cfg.CapturePayloads = true`.
  - `tui.Options.CapturePayloads bool` (used in Task 4).
  - `runCaptureLoop` passes `CapturePayloads` into both `metrics.Options` construction sites and `pipeline.zeroOptions` treats it as a non-zero option.

- [ ] **Step 1: Write failing config and pipeline tests**

Add to `internal/config/config_test.go`:

```go
func TestCapturePayloadsConfig(t *testing.T)
```

- `Defaults().CapturePayloads` is false.
- Loading an empty/nonexistent config leaves it false.
- Loading a TOML file containing `capture_payloads = true` yields true.

Add to `internal/pipeline/pipeline_test.go`:

```go
func TestPipelinePropagatesCapturePayloads(t *testing.T)
```

Build a `Pipeline` with `Metrics: metrics.Options{CapturePayloads: true, EndpointPatterns: []string{"/v1/chat/completions"}}` and `OnRecord` capturing the finalized record; feed the existing HTTP request/response raw records helper; assert the finalized record contains the request and response body payloads. Also test `MetricsFor` returning `metrics.Options{CapturePayloads: true}` while `Metrics` is zero-valued and assert capture still happens.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/config ./internal/pipeline -run 'CapturePayloads' -v`
Expected: FAIL because config/config field and propagation are missing.

- [ ] **Step 3: Implement config and CLI wiring**

- `internal/config/config.go`: add `CapturePayloads bool `toml:"capture_payloads"`` to `Config`; no validation error needed.
- `internal/cli/cli.go` `runTUICmd`:
  - add `capturePayloads := fs.Bool("capture-payloads", false, "capture request/response payloads in memory for the request detail view")`;
  - after `prepareTUI`, `if *capturePayloads { cfg.CapturePayloads = true }`;
  - pass `CapturePayloads: cfg.CapturePayloads` to `tui.NewModel(..., tui.Options{Since: since, Mode: mode, CapturePayloads: cfg.CapturePayloads})`.
- `internal/cli/capture.go`: set `CapturePayloads: cfg.CapturePayloads` in both `metricsFor`'s returned `metrics.Options` and `pipeline.Options.Metrics`.
- `internal/pipeline/pipeline.go`: include `opt.CapturePayloads` in `zeroOptions`.

- [ ] **Step 4: Update README**

- In the config example and config reference, document `capture_payloads = false` and that it is opt-in, memory-only, bodies not headers, and never exported to JSONL/Langfuse.
- In the `aicapture tui` flags list add `--capture-payloads` and explain it enables the Requests full-screen payload detail; mention config equivalent.
- In the Requests view description, note Enter opens a scrollable full-screen detail with payloads when capture is enabled (metadata-only otherwise).

- [ ] **Step 5: Run tests**

Run: `go test ./internal/config ./internal/pipeline ./internal/cli -v`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/config/config.go internal/config/config_test.go internal/cli/cli.go internal/cli/capture.go internal/pipeline/pipeline.go internal/pipeline/pipeline_test.go README.md
git commit -m "add opt-in payload capture flag and config wiring"
```

---

### Task 4: Full-screen scrollable Requests detail overlay

**Files:**
- Modify: `internal/tui/model.go`
- Modify: `internal/tui/view.go`
- Modify: `internal/tui/view_requests.go`
- Create: `internal/tui/view_request_detail.go`
- Modify: `internal/tui/view_requests_test.go`
- Modify: `internal/tui/model_test.go`
- Modify: `internal/tui/final_fix_test.go`
- Modify: `internal/tui/frame_test.go`
- Modify: `README.md`

**Interfaces:**
- Consumes: `metrics.Record` payload fields, `Options.CapturePayloads`.
- Produces:
  - `tui.Options.CapturePayloads bool`
  - `Model.detailOpen bool`, `Model.detailRecord metrics.Record`, `Model.detailScroll int`
  - `requestDetailLines(r metrics.Record, capturePayloads bool, width int) []string` in `view_request_detail.go`
  - `requestDetailView(r metrics.Record) string` remains as the metadata-only summary helper used by tests/overlay.
  - `viewRequestDetail()` overlay renderer.

- [ ] **Step 1: Write failing overlay tests**

Create tests in `internal/tui/view_requests_test.go`:

```go
func TestRequestDetailOverlayShowsPayloadsAndScrolls(t *testing.T)
func TestRequestDetailOverlayPayloadStates(t *testing.T)
func TestRequestDetailOverlaySanitizesAndWraps(t *testing.T)
```

Assertions:
- Model with `Options{CapturePayloads: true}`, width 80, height 24, one finished request with metadata including `ExchangeID`, `Host`, `Method`, `Protocol`, `RequestPayload` containing `"PROMPT_START\n"` plus 40 lines, and `ResponsePayload: []byte("RESPONSE_BODY")`.
- `key(t, m, "enter")` on Requests sets `detailOpen == true` (not `showDetail`); `m.View()` contains `PROMPT_START`, `RESPONSE_BODY`, metadata fields (host, method, protocol, exchange id), and every rendered line width <= 80 and line count <= 24.
- Press `end` (or repeated `pgdown`); `m.View()` contains the final payload line marker `"PROMPT_END"` and `"lines "` scroll status; press `home` returns to top.
- Press `esc` (and separately open then `f8`/`enter`) closes overlay (`detailOpen == false`) and preserves `m.view == ViewRequests` and `m.selected`.
- Payload state test:
  - `Options{CapturePayloads: false}` overlay contains `payload capture disabled` and no payload text.
  - `RequestPayloadTruncated: true`, `RequestBytes: 100`, payload 3 bytes → overlay contains `truncated: showing 3 of 100 bytes`.
  - `PayloadsEvicted: true` → overlay contains `payload evicted from live memory`.
  - Capture enabled with empty payload → overlay contains `(empty)`.
- Sanitize/wrap test: payload `"\x1b[31mRED\x1b[0m\x01\x7f" + strings.Repeat("x", 300)`; assert `m.View()` contains no `\x1b`, `\x01`, or `\x7f`; contains `RED` and wrapped content; all line widths <= 80.

- [ ] **Step 2: Update existing TUI tests to the overlay model**

- In `view_requests_test.go`, replace `m.showDetail = true` Requests detail checks with opening the overlay (`m = key(t, m, "enter")` or setting `m.detailOpen`/`detailRecord`) and asserting overlay content.
- In `model_test.go`, update `TestDetailToggleAndRequestData` (Requests enters `detailOpen`, F8/Enter closes; Traffic still toggles `showDetail`; view switch resets both), `TestDetailToggleIgnoredOnEmptyList`, and other `showDetail` assertions for Requests.
- In `final_fix_test.go`, Requests selection/detail persistence tests check `detailOpen` and overlay content; Traffic checks keep `showDetail`; view-switch reset checks both.
- In `frame_test.go` frame test loop, set Requests to `detailOpen` with a selected record snapshot (or open via key) and Traffic to `showDetail`; include `detailOpen` in the small-terminal state comparison.

- [ ] **Step 3: Run tests to verify they fail**

Run: `go test ./internal/tui -run 'TestRequestDetail|TestDetail|TestFrame|TestSelection|TestSmallTerminal' -v`
Expected: FAIL because overlay state and functions do not exist.

- [ ] **Step 4: Implement overlay**

In `internal/tui/model.go`:
- Add `CapturePayloads bool` to `Options`; add `detailOpen bool`, `detailRecord metrics.Record`, `detailScroll int` to `Model`.
- Key handling:
  - On Requests, `enter`/`f8` opens overlay if `itemCount() > 0` and not already open; when open it closes.
  - On Traffic, keep existing `showDetail` toggle.
  - While `detailOpen`: `q`/`ctrl+c`/`f10` quit; `esc`/`enter`/`f8` close; `up`/`k`, `down`/`j`, `pgup`, `pgdown`, `home`, `end` adjust `detailScroll` clamped by `detailMaxScroll()`; all other keys ignored.
  - `switchView` resets `detailOpen`, `detailScroll`, `detailRecord`.
  - `dataMsg` refreshes `detailRecord` from `m.requests` when an entry with the same `ExchangeID` exists; otherwise keeps the snapshot. Clamp scroll after data/resize.
- On `WindowSizeMsg`, clamp `detailScroll`.

In `internal/tui/view.go`:
- In `View()`, after help/disabled checks, render `m.viewRequestDetail()` when `m.detailOpen`.
- Update Requests footer `enter` hint to full request detail; update `helpView` line to `"Enter / F8        Full-screen request detail (Requests); toggle detail pane (Traffic)"` and add overlay scroll/close keys documentation while keeping help clipped within frame.
- Remove Requests inline detail handling from `viewRequests` (Traffic stays unchanged); budget calculation no longer reserves detail rows for Requests.

In `internal/tui/view_requests.go`:
- Extend `requestDetailView(r)` with all stored metadata fields listed in the spec (host, method, protocol, IDs, timestamps, request/response bytes, stop reason, output TPS, reasoning flag, full error) while keeping existing labels used by tests (`endpoint=`, `waterfall`, `headers=`, `ttft=`, `generation=`, `total=`, `gaps`).

In `internal/tui/view_request_detail.go`:
- Implement `sanitizePayload([]byte) string`: valid UTF-8 (`strings.ToValidUTF8`), strip ANSI escape sequences, normalize CRLF/CR to LF, expand tabs to spaces, replace remaining C0/DEL controls (except newline) with spaces.
- Implement wrapping to terminal width using `lipgloss.Width` per rune, preserving explicit newlines and not exceeding width.
- Implement `requestDetailLines(r, capturePayloads, width)` with metadata lines and labeled `Request payload:` / `Response payload:` sections in the five states (disabled, evicted, truncated, empty, content). Truncated label uses `len(payload)` and `r.RequestBytes` / `r.ResponseBytes`.
- Implement overlay layout: title line (`Request <exchange id>`), scroll status line showing line range and controls, then body slice for current `detailScroll` limited to `contentHeight()-2` lines; ensure total lines <= `contentHeight()`.
- Implement `detailMaxScroll()` and clamping helper using the same wrapping widths/heights.

- [ ] **Step 5: Run TUI tests**

Run: `go test ./internal/tui -v`
Expected: PASS.

- [ ] **Step 6: Update README TUI Requests/keys sections**

- Update the Requests view bullet: Enter/F8 opens full-screen scrollable detail with metadata and request/response payloads (capture enabled) or metadata only.
- Update key table row for Enter/F8 and add scroll keys (Up/Down, PgUp/PgDn, Home/End, Esc close) documented for the overlay.

- [ ] **Step 7: Run full verification**

Run: `gofmt -l . && go vet ./... && go test ./... && go build ./cmd/aicapture`
Expected: empty gofmt output and all commands exit 0.

- [ ] **Step 8: Commit**

```bash
git add internal/tui/model.go internal/tui/view.go internal/tui/view_requests.go internal/tui/view_request_detail.go internal/tui/view_requests_test.go internal/tui/model_test.go internal/tui/final_fix_test.go internal/tui/frame_test.go README.md
git commit -m "open full-screen scrollable request detail with payloads"
```
