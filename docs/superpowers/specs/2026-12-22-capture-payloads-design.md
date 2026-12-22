# Opt-in Payload Capture for the Requests View

## Intent

Let an operator inspect the full request and response payloads for an
inference exchange, from the TUI Requests view, when they explicitly opt in.
Payloads are sensitive prompt/response content, so capture stays off by
default and never reaches persistent sinks.

## Goals

- Capture request and response payload bodies (HTTP message bodies only, never
  headers) when `capture_payloads` is enabled.
- Keep captured payloads in live process memory only; never write them to the
  JSONL sink or send them to Langfuse.
- Enable capture with `aicapture tui --capture-payloads` or
  `capture_payloads = true` in the config file. Default is off.
- Pressing `Enter` (or `F8`) on a selected request opens a full-screen,
  scrollable request detail overlay showing every stored metadata field plus
  Request payload and Response payload.
- Bound memory: keep the existing per-body caps (1 MiB request, 8 MiB response)
  and cap total retained payload bytes in the live store (64 MiB), evicting the
  oldest payloads first while keeping metadata.
- Mark truncated, evicted, empty, and capture-disabled payloads distinctly.

## Non-goals

- No header capture or display.
- No payload export to JSONL or Langfuse (schema unchanged).
- No payload persistence, search, or filtering.
- No change to traffic/flow views or non-inference endpoints.

## Constraints

- Linux only; Go 1.26+; no CGO.
- Existing global privacy rule is amended only by this explicit opt-in: when
  disabled, no payload bytes are retained on records or stored anywhere.
- Payloads must be sanitized before terminal rendering (strip control/escape
  bytes except newline and tab) and wrapped to terminal width.
- Existing `80x24` minimum frame budget and `fitFrame` clipping remain intact.
- Untracked `aicapture.conf` must never be staged or committed.

## Approaches Considered

1. **Payload storage**
   - Chosen: in-memory live store only, with a byte budget and eviction.
   - Rejected: adding payload fields to JSONL/Langfuse schemas; broader
     privacy blast radius and not needed for the Requests panel.
2. **Full-content viewing**
   - Chosen: full-screen scrollable detail overlay opened with `Enter` from
     Requests.
   - Rejected: inline scrollable detail pane; too cramped for prompts and
     streaming responses at 80x24.

## Design

### Config and CLI

- Add `CapturePayloads bool` to `config.Config` (`toml:"capture_payloads"`),
  default false.
- Add `--capture-payloads` to `aicapture tui`, which forces config capture on
  when passed. `aicapture capture` may also read the config value for internal
  extraction, but sinks ignore payload fields so nothing is exported.
- Payloads never appear in `internal/jsonsink` or `internal/langfuse` output.

### Extraction and records

- `metrics.Options` gains `CapturePayloads bool`.
- `metrics.Record` gains `RequestPayload []byte`, `ResponsePayload []byte`,
  `RequestPayloadTruncated bool`, `ResponsePayloadTruncated bool`, and
  `PayloadsEvicted bool`.
- Extractor copies its existing buffered request/response body bytes into the
  record only when capture is enabled. Truncation is true when observed body
  bytes exceed the copied buffer length. `RequestBytes`/`ResponseBytes` stay as
  today.
- The extractor continues to cap buffers at 1 MiB request / 8 MiB response.
- Pending updates carry request payload when available; finalized records carry
  both payloads.

### Live store

- `live.Options.MaxPayloadBytes` defaults to 64 MiB.
- `Save` deep-copies payload slices, replaces existing record accounting for the
  same exchange ID, and evicts oldest records' payloads (setting
  `PayloadsEvicted = true` and clearing both payloads) until under budget.
- Pruning requests for age/count subtracts their payload bytes.

### Requests detail overlay

- Requests `Enter`/`F8` opens a full-screen overlay; it no longer uses the
  inline detail pane. Traffic keeps its inline detail pane.
- Overlay state: `detailOpen`, `detailRecord`, `detailScroll`.
- Overlay content: all stored metadata fields (including host, method, protocol,
  IDs, timestamps, byte counts, stop reason, output TPS, tools/reasoning flags,
  full error) followed by `Request payload:` and `Response payload:` sections.
- Scroll with Up/Down, j/k, PgUp/PgDn, Home/End; close with Enter, Esc, or F8;
  `q`/Ctrl+C/F10 still quit.
- Payload states:
  - capture disabled: message explaining the flag/config;
  - evicted: memory eviction note;
  - truncated: note showing captured bytes out of total `RequestBytes` /
    `ResponseBytes`;
  - empty: `(empty)`;
  - otherwise sanitized, newline-preserving, hard-wrapped body text.
- Data refreshes update the open overlay if the exchange still exists; if it
  disappears, the last snapshot remains viewable.
- Footer and help text describe `Enter` as full-screen request detail and add
  overlay scroll keys.

## Builder Notes

- Keep overlay rendering/wrapping in a new focused
  `internal/tui/view_request_detail.go`; keep table rendering in
  `view_requests.go`.
- Update existing TUI tests that set `showDetail` for Requests to use the
  overlay state, while Traffic detail tests keep `showDetail`.
- Document the flag, config key, memory-only guarantee, and overlay controls in
  `README.md`.
