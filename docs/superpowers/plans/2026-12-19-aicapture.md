# aicapture Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a Linux-local, out-of-data-path observer for OpenAI-compatible and Anthropic HTTP inference calls that records per-request latency and streaming metrics in SQLite and exposes them through a CLI report and a Bubble Tea TUI.

**Architecture:** A privileged `aicapture watch` process supervises one or more `ecapture` subprocesses (pcapng text source, `--text-raw`), parses their plaintext chunk records, reassembles HTTP/1.1 and HTTP/2 streams and SSE events itself, extracts inference metrics, and stores rows in SQLite. Unprivileged `aicapture report` and `aicapture tui` read the same SQLite database.

**Tech Stack:** Go 1.26, `github.com/BurntSushi/toml`, `golang.org/x/net/http2/hpack`, `modernc.org/sqlite`, `github.com/charmbracelet/bubbletea`, `github.com/charmbracelet/lipgloss`, Go `testing` only.

**Spec:** `docs/superpowers/specs/2026-12-19-aicapture-design.md`

## Global Constraints

- Go module name: `aicapture`. Binary: `cmd/aicapture` (`go build ./cmd/aicapture`). No CGO.
- eCapture is spawned as a subprocess only; no eCapture or decryptor code is copied or linked. Capture args are `ecapture <module> --model text --text-source pcapng --text-raw` plus optional `-i <iface>`, `--pid <n>`, `--cgroup_path <path>`, and a trailing pcap filter (default `tcp port 443`). Supported modules in v1: `tls`, `gotls` (with `--elfpath <path>`), `gnutls`.
- Never persist request/response bodies, headers, or `Authorization` values. Bodies may be held in memory only to extract `model`, `stream`, `usage`, and error text. Store metadata, sizes, timings, token counts, and error strings only.
- Default endpoint patterns: `/v1/chat/completions`, `/v1/completions`, `/v1/responses`, `/v1/messages`, matched as path suffixes after stripping the query string.
- Root-mode paths: config `/etc/aicapture/config.toml`, DB `/var/lib/aicapture/aicapture.db`. Non-root defaults: `$XDG_CONFIG_HOME/aicapture/config.toml` (fallback `$HOME/.config/...`), `$XDG_STATE_HOME/aicapture/aicapture.db` (fallback `$HOME/.local/state/...`). Precedence: flags `--config`/`--db`, then `AICAPTURE_CONFIG`/`AICAPTURE_DB`, then defaults. DB directory root:aicapture 0750, DB file root:aicapture 0640. `watch` opens read-write, `report`/`tui` open read-only.
- Metrics definitions exactly as in the spec: content-bearing SSE events only; `ttft_ms = first_token - request_sent`; non-streaming rows have NULL `ttft_ms`, `generation_ms`, `chunks`, gap percentiles, `output_tps`; percentile method is nearest-rank: sorted ascending, index `ceil(p/100 * n) - 1` (clamped to `n-1`).
- Retained rows: `retention_days` default 30. Heartbeat ops event every 10s from `watch` (`level=info probe=watch code=heartbeat`).
- All parsers must never panic on malformed input and must have unit tests; parsers skip malformed input rather than aborting the process.
- Every task ends with `gofmt -w` on touched files, `go test ./...` passing, and a git commit.

## Review Focus

1. SSE lines and UTF-8 characters split across TLS/body chunk boundaries must reassemble without corrupting data or losing events. (Test in Task 3; rune counting checked in Task 6.)
2. HTTP/2 header blocks split across CONTINUATION frames and DATA frames with PADDING must decode and emit correct headers/chunks. (Test in Task 4.)
3. Out-of-order or interleaved chunk records across connections and streams must be ordered by offset per direction and isolated by exchange. (Test in Task 5.)
4. Keep-alive connection reuse and a stream aborted mid-response (chunked truncation, RST_STREAM, idle sweep) must finalize a single correct row with an error, never hang or duplicate. (Tests in Task 3, Task 5, Task 6.)
5. Interleaved eCapture log lines, malformed headers, bad hex, or metadata JSON containing spaces/quotes must be skipped without desynchronizing the record stream. (Test in Task 2.)

---

### Task 1: Scaffold module and config

**Files:**
- Create: `go.mod`, `internal/config/config.go`, `internal/config/config_test.go`
- Create: `.gitignore` (`/aicapture`, `*.db`, `*.db-wal`, `*.db-shm`)

**Interfaces:**
- Consumes: none.
- Produces:
  - `config.Config{Interface, Filter string; Probes Probes; Providers map[string]string; EndpointPatterns []string; DetectAnyModelJSON bool; PID uint32; CgroupPath, DBPath string; RetentionDays int; EcapBin string}`
  - `config.Probes{TLS bool; GoTLS []string; GnuTLS bool}`
  - `config.Defaults() Config`
  - `config.Load(path string) (Config, error)` (missing file returns `Defaults(), nil`; existing file decodes over defaults)
  - `(*config.Config).ApplyDefaults()`, `(config.Config).Validate() error`
  - `config.ResolvePaths(flagConfig, flagDB string, getenv func(string) string, isRoot bool) Paths` with `Paths{Config, DB string}`

- [ ] **Step 1: Initialize repository and module**

Run:
```bash
git init
git add docs && git commit -m "add aicapture design doc"
go mod init aicapture
go get github.com/BurntSushi/toml
```

- [ ] **Step 2: Write failing tests in `internal/config/config_test.go`**

```go
package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolvePathsPrecedence(t *testing.T) {
	empty := func(string) string { return "" }
	if p := ResolvePaths("", "", empty, true); p.Config != "/etc/aicapture/config.toml" || p.DB != "/var/lib/aicapture/aicapture.db" {
		t.Fatalf("root defaults: %+v", p)
	}
	env := func(k string) string {
		return map[string]string{"AICAPTURE_CONFIG": "/env/c.toml", "AICAPTURE_DB": "/env/d.db",
			"XDG_CONFIG_HOME": "/xdg/cfg", "XDG_STATE_HOME": "/xdg/state", "HOME": "/home/u"}[k]
	}
	if p := ResolvePaths("", "", env, true); p.Config != "/env/c.toml" || p.DB != "/env/d.db" {
		t.Fatalf("env overrides root: %+v", p)
	}
	if p := ResolvePaths("/flag/c.toml", "/flag/d.db", env, true); p.Config != "/flag/c.toml" || p.DB != "/flag/d.db" {
		t.Fatalf("flags override env: %+v", p)
	}
	if p := ResolvePaths("", "", env, false); p.Config != "/xdg/cfg/aicapture/config.toml" || p.DB != "/xdg/state/aicapture/aicapture.db" {
		t.Fatalf("xdg defaults: %+v", p)
	}
	homeOnly := func(k string) string { if k == "HOME" { return "/home/u" }; return "" }
	if p := ResolvePaths("", "", homeOnly, false); p.Config != "/home/u/.config/aicapture/config.toml" || p.DB != "/home/u/.local/state/aicapture/aicapture.db" {
		t.Fatalf("home fallback: %+v", p)
	}
}

func writeTemp(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
```
```go
func TestDefaultsAndLoad(t *testing.T) {
	d := Defaults()
	if !d.Probes.TLS || d.Filter != "tcp port 443" || d.RetentionDays != 30 || d.EcapBin != "ecapture" || len(d.EndpointPatterns) != 4 {
		t.Fatalf("bad defaults: %+v", d)
	}
	if d.DetectAnyModelJSON { t.Fatal("detect_any_model_json must default false") }
	path := writeTemp(t, `filter = "tcp port 8443"
[probes]
gotls = ["/usr/bin/crush"]
tls = false
retention_days = 7
`)
	c, err := Load(path)
	if err != nil { t.Fatal(err) }
	if c.Filter != "tcp port 8443" || c.Probes.TLS || len(c.Probes.GoTLS) != 1 || c.RetentionDays != 7 { t.Fatalf("%+v", c) }
	if len(c.EndpointPatterns) != 4 { t.Fatalf("patterns must survive config omission: %v", c.EndpointPatterns) }
	missing, err := Load("/nonexistent/config.toml")
	if err != nil || !missing.Probes.TLS { t.Fatalf("missing file should yield defaults: %+v %v", missing, err) }
}

func TestValidate(t *testing.T) {
	c := Defaults(); c.RetentionDays = -1
	if c.Validate() == nil { t.Fatal("negative retention must fail") }
	c = Defaults(); c.Filter = ""
	if err := c.Validate(); err != nil { t.Fatal("empty filter allowed (means no pcap filter)") }
	c = Defaults(); c.EcapBin = ""
	if c.Validate() == nil { t.Fatal("empty ecapture_bin must fail") }
}
```

- [ ] **Step 3: Run tests and confirm failure**

Run: `go test ./internal/config`
Expected: FAIL (package has no non-test files).

- [ ] **Step 4: Implement `internal/config/config.go`**

Behavior: `Defaults()` sets `Filter: "tcp port 443"`, `Probes: Probes{TLS: true}`, `EndpointPatterns: []string{"/v1/chat/completions", "/v1/completions", "/v1/responses", "/v1/messages"}`, `RetentionDays: 30`, `EcapBin: "ecapture"`. `ResolvePaths`: flags win; then env; then root defaults when `isRoot`; else XDG config/state using `getenv("XDG_CONFIG_HOME")`/`getenv("XDG_STATE_HOME")` with fallback to `getenv("HOME") + "/.config"` and `"/.local/state"`. `Load`: start `Defaults()`, if file not exists return defaults, else `toml.DecodeFile`, then `ApplyDefaults()` and `Validate()`. `ApplyDefaults`: fill zero `Filter`? Leave empty filter as intentional (no pcap filter), fill `RetentionDays<=0` to 30, empty `EcapBin` to `"ecapture"`, empty `EndpointPatterns` to defaults. `Validate`: reject `RetentionDays < 0` and empty `EcapBin`.

- [ ] **Step 5: Run tests**

Run: `go test ./internal/config`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add .gitignore go.mod go.sum internal/config
git commit -m "add config loading and path resolution"
```

---

### Task 2: eCapture console record adapter

**Files:**
- Create: `internal/ecapture/parser.go`, `internal/ecapture/parser_test.go`

**Interfaces:**
- Consumes: none.
- Produces:
  - `ecapture.Record{Time time.Time; Proto, Direction, SrcIP string; SrcPort uint32; DstIP string; DstPort uint32; PID int64; PName, ConnectionID, Kind string; Offset uint64; End bool; Length uint32; StreamID string; Metadata map[string]any; Data []byte}`
  - `NewParser(r io.Reader) *Parser`
  - `(*Parser).Next() (*Record, error)` (returns `io.EOF` at end; skips blank lines, `[log_type=log ...]` lines, non-structured records, and malformed records)
  - `(*Parser).Skipped() int`

- [ ] **Step 1: Write failing tests in `internal/ecapture/parser_test.go`**

Include a record line matching eCapture's console format exactly:
```
[log_type=event capture_format=text module=tls] [2026-12-19T10:00:00.123456789Z] http/1.1 request 10.0.0.2:55555 -> 1.2.3.4:443 pid=4242 pname="my \"agent\"" connection="c1" kind=stream_chunk offset=0 length=5 encoding=hex metadata={"host":"api.openai.com","n":1}
68656c6c6f

```
Tests:
- `TestParserParsesStructuredRecord`: assert Time equals `time.Date(2026,12,19,10,0,0,123456789,0,time.UTC)`, Proto `http/1.1`, Direction `request`, ports/PID/PName (`my "agent"`), ConnectionID `c1`, Kind `stream_chunk`, Offset 0, Length 5, Data `[]byte("hello")`, `Metadata["host"] == "api.openai.com"`.
- `TestParserSkipsBadInputWithoutDesync`: input interleaves a `[log_type=log module=tls] foo`, a blank line, a line with bad hex, a line with no `metadata=`, then a valid record; `Next()` returns the valid record and `Skipped()` is at least 3.
- `TestParserEOF`: empty input and truncated header return `io.EOF`.
- `TestParserOptionalFields`: line with `end=true stream=3`, empty payload => `End == true`, `StreamID == "3"`, `len(Data) == 0`.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test ./internal/ecapture`
Expected: FAIL (no implementation).

- [ ] **Step 3: Implement `internal/ecapture/parser.go`**

Parsing rules (order matters):
1. Read lines with `bufio.Reader.ReadString('\n')` (no fixed scanner limit). Strip a leading `[...] ` console prefix when the line starts with `[log_type=`. A structured record line starts with `[` and contains `] <proto> <direction> ` and ` kind=`.
2. Split metadata from the right: find the first ` metadata={` after `kind=`; the rest of the line must unmarshal as JSON object; on failure skip the record and continue scanning for the header line.
3. Tokenize the prefix before ` metadata=` respecting double-quoted strings (`pname`, `connection` use Go `strconv.Unquote` syntax). Required tokens: timestamp bracket, proto, direction, `src:port`, `->`, `dst:port`, `pid=N`, `pname="..."`, `connection="..."`, `kind=K`, `offset=N`, optional `end=true`, `length=N`, `encoding=hex`, optional `stream=S`. Parse timestamp with `time.RFC3339Nano`.
4. Read the next non-empty line, require `len(line) == 2*Length` hex chars, decode with `hex.DecodeString`; on mismatch or decode failure skip the whole record (already-consumed payload line is discarded) and increment Skipped.
5. On any skipped line or record, increment Skipped and continue to the next candidate; never return a parse error except `io.EOF`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/ecapture`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/ecapture
git commit -m "parse ecapture raw text records"
```

---

### Task 3: HTTP stream event types, SSE parser, and HTTP/1.1 parser

**Files:**
- Create: `internal/httpstream/types.go`, `internal/httpstream/sse.go`, `internal/httpstream/http1.go`, `internal/httpstream/sse_test.go`, `internal/httpstream/http1_test.go`

**Interfaces:**
- Consumes: none (Task 5 wires records to these).
- Produces:
  - `EventKind` constants: `EventRequestHeaders`, `EventRequestBodyChunk`, `EventRequestBodyComplete`, `EventResponseHeaders`, `EventResponseBodyChunk`, `EventResponseBodyComplete`, `EventSSE`, `EventError`
  - `SSEEvent{Event, ID string; Data []byte}`
  - `RequestMeta{Protocol, Method, Path, Host string; Headers map[string][]string}`
  - `ResponseMeta{Status int; Headers map[string][]string}`
  - `Event{Time time.Time; ExchangeID, ConnectionID, StreamID string; PID int64; PName string; Kind EventKind; Request *RequestMeta; Response *ResponseMeta; SSE *SSEEvent; Data []byte; Err error}`
  - `type Sink func(Event)`
  - `NewSSEParser() *SSEParser`, `(*SSEParser).Feed(data []byte) []SSEEvent`
  - internal `newHTTP1Conn(connID string, sink Sink) *http1Conn`, `(*http1Conn).feed(direction string, data []byte, at time.Time, pid int64, pname string)`, `(*http1Conn).close(at time.Time)`
  - `var ErrIncomplete = errors.New("incomplete")` and `var ErrUnparsed = errors.New("unparsed")`

- [ ] **Step 0: Add dependency**

Run: `go get golang.org/x/net@latest` (Task 4 uses `golang.org/x/net/http2/hpack`; Task 3 does not import it yet, so run this in Task 4 if preferred).

- [ ] **Step 1: Write failing SSE tests in `internal/httpstream/sse_test.go`**

```go
func TestSSEParserSplitLinesAndUTF8(t *testing.T) {
	p := NewSSEParser()
	if got := p.Feed([]byte("data: {\"x\":\"" + "\xe4\xb8")); len(got) != 0 { t.Fatalf("partial: %v", got) }
	// second chunk completes the 3-byte rune U+4E2D and the event
	got := p.Feed([]byte("\xad\"}\n\ndata: [DONE]\n\n"))
	if len(got) != 2 { t.Fatalf("want 2 events, got %v", got) }
	if got[0].Event != "message" || string(got[0].Data) != "{\"x\":\"中\"}" { t.Fatalf("event0: %+v", got[0]) }
	if string(got[1].Data) != "[DONE]" { t.Fatalf("event1: %+v", got[1]) }
}

func TestSSEMultilineDataIDAndCRLF(t *testing.T) {
	p := NewSSEParser()
	got := p.Feed([]byte("id: 7\r\nevent: error\r\ndata: line1\r\ndata: line2\r\n\r\n"))
	if len(got) != 1 || got[0].Event != "error" || got[0].ID != "7" || string(got[0].Data) != "line1\nline2" { t.Fatalf("%+v", got) }
}

func TestSSEParserIgnoresCommentsAndPingFields(t *testing.T) {
	p := NewSSEParser()
	if got := p.Feed([]byte(": keepalive\n\nretry: 1000\n\n")); len(got) != 0 { t.Fatalf("%+v", got) }
}
```

- [ ] **Step 2: Run tests to confirm failure**

Run: `go test ./internal/httpstream`
Expected: FAIL.

- [ ] **Step 3: Implement `types.go` and `sse.go`**

SSE rules: byte-oriented buffering so UTF-8 split across chunks is preserved; lines end at CR, LF, or CRLF (CR at end of chunk does not swallow a following LF in the next chunk); strip UTF-8 BOM from first line; `data` appends value + `\n`; dispatch on blank line as `Event` (default `"message"`), `Data` with trailing `\n` trimmed, `ID` last id; comment lines (`:`) and `retry` ignored; lines without `:` use whole line as field with empty value.

- [ ] **Step 4: Write failing HTTP/1.1 tests in `internal/httpstream/http1_test.go`**

Use a helper that records events into a slice. Tests:
- `TestHTTP1StreamingRequestResponse`: request headers and body in one chunk, then response headers, then chunked SSE body split so one SSE event straddles two body chunks; assert event kinds in order (`RequestHeaders`, `RequestBodyChunk`, `RequestBodyComplete`, `ResponseHeaders`, `ResponseBodyChunk`..., `SSE`..., `ResponseBodyComplete`), `RequestMeta{Method:"POST", Path:"/v1/chat/completions", Host:"api.openai.com"}`, `ResponseMeta{Status:200}`, SSE timestamps equal the chunk time that completed each event, and `ExchangeID == "c1#1"`.
- `TestHTTP1KeepAliveSecondRequest`: two sequential request/response pairs on one connection produce `c1#1` and `c1#2`.
- `TestHTTP1TruncatedChunkedResponseEmitsIncomplete`: connection closes before chunked terminator => `EventError` with `errors.Is(ev.Err, ErrIncomplete)` for exchange `c1#1`.
- `TestHTTP1NoContentLengthCloseDelimitedCompletes`: response without length/chunked completed by `close()` emits `ResponseBodyComplete` (not error).

- [ ] **Step 5: Implement `http1.go`**

Behavior:
- Parse request line + headers when `\r\n\r\n` present; headers canonicalized with `http.Header`; multi-line/duplicate headers supported via `textproto` or manual fold. On headers complete assign next `ExchangeID = connID + "#" + seq` (seq starts 1) and enqueue it. Emit `EventRequestHeaders` with `RequestMeta{Protocol:"http/1.1"}`.
- Request body framing: `Transfer-Encoding: chunked` (dechunk across chunks), `Content-Length`, or none (emit `EventRequestBodyComplete` at headers time). Emit `EventRequestBodyChunk` with raw body bytes (post-dechunk) at chunk time, then `EventRequestBodyComplete` when finished.
- Responses are processed FIFO against queued exchanges; hold unparsed response bytes until a request exists. Status line `HTTP/1.1 NNN ...`; emit `EventResponseHeaders`. No-body statuses (1xx, 204, 304) and HEAD complete immediately. Body framing same as request; unknown-length responses are close-delimited and complete on `close()`. If response `Content-Type` media type is `text/event-stream` (params ignored), create an `SSEParser` and feed every dechunked body chunk, emitting one `EventSSE` per returned event with that chunk's time. If `Content-Encoding` is present and not `identity`, emit `EventError` (`errors.New("unsupported content-encoding: <value>")`) and stop SSE parsing for the exchange.
- `close(at)` emits `EventResponseBodyComplete` for close-delimited in-progress responses, and emits `EventError{Err: ErrIncomplete}` for any exchange with unstarted/unfinished response or an unfinished chunked/Content-Length body. Connections with no open exchanges close silently.

- [ ] **Step 6: Run tests**

Run: `go test ./internal/httpstream`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/httpstream
git commit -m "parse SSE and HTTP/1.1 streams"
```

---

### Task 4: HTTP/2 frame and HPACK parser

**Files:**
- Create: `internal/httpstream/http2.go`, `internal/httpstream/http2_test.go`

**Interfaces:**
- Consumes: `Event`, `Sink`, `SSEParser`, `ErrIncomplete` from Task 3.
- Produces: internal `newHTTP2Conn(connID string, sink Sink) *http2Conn`, `(*http2Conn).feed(direction string, data []byte, at time.Time, pid int64, pname string)`, `(*http2Conn).close(at time.Time)` implementing the same behavior contract as `http1Conn`.

- [ ] **Step 0: Add dependency**

Run: `go get golang.org/x/net@latest`.

- [ ] **Step 1: Write failing tests in `internal/httpstream/http2_test.go`**

Test helpers:
```go
func h2Frame(typ, flags byte, stream uint32, payload []byte) []byte {
	out := []byte{byte(len(payload) >> 16), byte(len(payload) >> 8), byte(len(payload)), typ, flags, byte(stream >> 24), byte(stream >> 16), byte(stream >> 8), byte(stream)}
	return append(out, payload...)
}
```
Use `hpack.NewEncoder` to build header blocks: `:method POST`, `:scheme https`, `:path /v1/chat/completions`, `:authority api.openai.com`, and `content-type: text/event-stream`; `:status 200`.

Tests:
- `TestHTTP2RequestAndResponseHeaders`: request HEADERS with END_HEADERS (not END_STREAM) then DATA + END_STREAM; response HEADERS then DATA + END_STREAM. Assert `EventRequestHeaders` (`Method POST`, `Path /v1/chat/completions`, `Host api.openai.com`, `StreamID "1"`, `ExchangeID "c1#1"`), body chunks, completions, response status 200.
- `TestHTTP2ContinuationAndPadding`: split header block across HEADERS (no END_HEADERS) + CONTINUATION (END_HEADERS); DATA frame with PADDED flag (padding length byte and padding bytes must be stripped). Assert decoded headers and DATA payload without padding.
- `TestHTTP2SSEEventsWithSplitLines`: response content-type `text/event-stream`, two DATA frames splitting an SSE event; assert one `EventSSE` with time of second frame.
- `TestHTTP2RSTStreamEmitsError`: RST_STREAM on stream 3 => `EventError` for `c1#3` with non-nil error.
- `TestHTTP2CloseOnOpenStream`: `close(at)` with an unfinished stream emits `EventError` wrapping `ErrIncomplete`.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test ./internal/httpstream -run HTTP2`
Expected: FAIL.

- [ ] **Step 3: Implement `http2.go`**

Rules: separate request/response byte buffers and separate `hpack.Decoder` instances (dynamic tables are per direction) using `DecodeFull` on complete header blocks assembled from HEADERS + CONTINUATION. Frame header is 9 bytes big-endian: 24-bit length, 8-bit type, 8-bit flags, 31-bit stream id. Handle HEADERS (0x1, strips PADDED and PRIORITY fields), CONTINUATION (0x9), DATA (0x0, strips PADDED), RST_STREAM (0x3, error code -> `EventError` with `fmt.Errorf("http/2 rst_stream code %d", code)`), ignore SETTINGS/PING/WINDOW_UPDATE/PRIORITY/GOAWAY. Request headers map `:method`/`:path`/`:authority` (fallback `host`); response headers parse `:status`. HEADERS after response headers on the same stream with END_STREAM are trailers and complete the response. `END_STREAM` on request HEADERS/DATA emits `EventRequestBodyComplete`; on response emits `EventResponseBodyComplete`. ExchangeID is `connID + "#" + strconv.FormatUint(uint64(streamID), 10)`, StreamID the decimal string. Response `content-type: text/event-stream` (no non-identity `content-encoding`) attaches an `SSEParser` fed with DATA payload. Malformed frame/HPACK errors emit `EventError` for affected stream if known and drop the connection buffer state.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/httpstream`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/httpstream
git commit -m "parse HTTP/2 frames and headers"
```

---

### Task 5: Reassembler

**Files:**
- Create: `internal/httpstream/reassembler.go`, `internal/httpstream/reassembler_test.go`

**Interfaces:**
- Consumes: `ecapture.Record` (Task 2), `http1Conn`/`http2Conn` (Tasks 3-4).
- Produces:
  - `NewReassembler(sink Sink) *Reassembler`
  - `(*Reassembler).Feed(rec ecapture.Record)`
  - `(*Reassembler).Sweep(now time.Time, idle time.Duration)`
  - `(*Reassembler).Close()`

- [ ] **Step 1: Write failing tests in `internal/httpstream/reassembler_test.go`**

Tests (using helper `rec(conn, dir string, off uint64, at time.Time, data string) ecapture.Record` with `Kind: "stream_chunk"`, `PID: 42`, `PName: "crush"` and `endRec(conn, dir, at)` with `Kind: "stream_end"`):
- `TestReassemblerOrdersByOffset`: feed chunk at offset 10 before offset 0 for the same connection/direction; no events after first feed; after offset 0 arrives, request headers and body parse in order with correct data.
- `TestReassemblerInterleavesConnections`: two connections c1/c2 interleaved produce isolated events with matching `ConnectionID` and ExchangeIDs `c1#1`, `c2#1`.
- `TestReassemblerDetectsHTTP2Preface`: feed HTTP/2 preface split across two chunks then HEADERS frame; events use `ExchangeID c9#1` and HTTP/2 path.
- `TestReassemblerSweepIncomplete`: open exchange with no response, `Sweep(now, time.Minute)` past idle emits `EventError` wrapping `ErrIncomplete` for that exchange; a second `Sweep` does not emit again.
- `TestReassemblerStreamEndClosesConnection`: `stream_end` flushes buffered data then closes parser, emitting completion or incomplete error as appropriate.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test ./internal/httpstream -run Reassembler`
Expected: FAIL.

- [ ] **Step 3: Implement `reassembler.go`**

Behavior: per-connection state holds pending chunks per direction keyed by absolute offset (bytes, including zero-length records), next expected offset per direction (starts 0), last activity time, pid/pname, and a `connParser` chosen on first request-direction bytes: HTTP/2 if bytes start with the 24-byte preface `PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n` (buffer until 24 bytes available or a mismatch decides HTTP/1.1), otherwise HTTP/1.1. If the first request-direction bytes are neither a valid HTTP/1.1 method prefix (`GET `, `POST `, `PUT `, `HEAD `, `DELETE `, `PATCH `, `OPTIONS `, `CONNECT `, `TRACE `), the HTTP/2 preface prefix, nor a prefix of either, emit one `EventError{Err: fmt.Errorf("%w: transport", ErrUnparsed)}` for an exchange ID `connID + "#0"` and drop that connection's state (counts HTTP/3/QUIC and other unparsed transports). Duplicate offsets (`rec.Offset < nextExpected`) are ignored. Only `stream_chunk` and `stream_end` kinds are processed; others are ignored. `stream_end` flushes contiguous data then calls `parser.close(rec.Time)` and removes the connection. `Sweep(now, idle)` closes connections with `now.Sub(lastActivity) > idle`, passing `now`; `Close()` closes all connections with the current time. `Feed` never panics on malformed data.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/httpstream`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/httpstream
git commit -m "reassemble per-connection HTTP streams"
```

---

### Task 6: Metrics extraction

**Files:**
- Create: `internal/metrics/record.go`, `internal/metrics/sse.go`, `internal/metrics/extractor.go`, `internal/metrics/record_test.go`, `internal/metrics/extractor_test.go`

**Interfaces:**
- Consumes: `httpstream.Event`, `httpstream.EventRequestHeaders` etc., `httpstream.SSEEvent`, `httpstream.RequestMeta`, `httpstream.ResponseMeta`.
- Produces:
  - `metrics.Record` with fields: `ExchangeID, ConnectionID, StreamID, Protocol string; StartedAt time.Time; Finished bool; Provider, Host, Endpoint, Method, Model string; PID int64; PName string; Stream, HasReasoning bool; Status int; Error string; RequestBytes, ResponseBytes int64; RequestSentAt, ResponseHeadersAt, FirstTokenAt, LastTokenAt, EndAt time.Time; HeadersMS, TTFTMS, GenerationMS, TotalMS *float64; Chunks *int; InputTokens, OutputTokens, OutputTokensEstimated *int64; GapP50MS, GapP95MS, GapMaxMS, OutputTPS *float64; StopReason string`
  - `metrics.Options{Providers map[string]string; EndpointPatterns []string; DetectAnyModelJSON bool}`
  - `NewExtractor(opt Options) *Extractor`; `(*Extractor).Handle(ev httpstream.Event) []Record`
  - `Percentile(sorted []float64, p float64) float64` (nearest-rank; returns 0 for empty)
  - internal `parseSSE(ev httpstream.SSEEvent) sseOutcome` struct fields: `Content, Reasoning, Done bool; Runes int; InputTokens, OutputTokens *int64; Model, StopReason, Error string`
  - internal helpers `endpointMatches(path string, patterns []string) bool`, `providerFor(host string, providers map[string]string) string`

- [ ] **Step 1: Write failing tests in `internal/metrics/extractor_test.go`**

Drive `Handle` with events built from a small helper `ev(kind, exchangeID, at, ...)`. Cases with exact assertions:
- `TestOpenAIStreamingMetrics`: request `POST /v1/chat/completions` Host `api.openai.com` body `{"model":"gpt-4o-mini","stream":true}` completes at t0; response headers at t0+100ms; SSE content events at t0+400ms, +420ms, +500ms; usage-only event at +510ms with `{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":3}}`; `[DONE]` at +511ms. Expect two records returned (pending `Finished=false` after request body complete, final `Finished=true` after `[DONE]`). Final: `Provider=="api.openai.com"`, `Model=="gpt-4o-mini"`, `Endpoint=="/v1/chat/completions"`, `Stream==true`, `Status==200`, `HeadersMS==100`, `TTFTMS==300`, `GenerationMS==100`, `TotalMS==511`, `*Chunks==3`, `*InputTokens==10`, `*OutputTokens==3`, `*OutputTPS==30`, gaps sorted `[20,80]` => `GapP50MS==20`, `GapP95MS==80`, `GapMaxMS==80`, `PID==42`, `PName=="crush"`.
- `TestOpenAIReasoningAndUsageOnlyNotContent`: role-only delta `{"choices":[{"delta":{"role":"assistant"}}]}` then reasoning delta `{"choices":[{"delta":{"reasoning_content":"think"}}]}` then content delta; expect `HasReasoning==true`, `*Chunks==2`.
- `TestAnthropicStreamingMetrics`: `message_start` with model `claude-sonnet` and `input_tokens:12`; `content_block_delta` text `"Hi"`; `content_block_delta` thinking `"hmm"`; `message_delta` with `output_tokens:7` and `stop_reason:"end_turn"`; `message_stop`; expect `HasReasoning`, `*Chunks==2`, `*InputTokens==12`, `*OutputTokens==7`, `StopReason=="end_turn"`, finished at `message_stop`.
- `TestNonStreamingMetrics`: request `"stream":false`; response headers then body `{"id":"x","choices":[{"message":{"content":"hello world"}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}` complete; expect `Stream==false`, `TTFTMS==nil`, `Chunks==nil`, `GapP50MS==nil`, `OutputTPS==nil`, `TotalMS` set, tokens 4/2.
- `TestErrorRow`: status 429 with body `{"error":{"message":"rate limit"}}`; expect `Error=="http 429: rate limit"`, `Finished==true`. Separate case: `EventError` with `httpstream.ErrIncomplete` mid-stream yields `Error=="incomplete"` and finished, and a later response-complete event is ignored.
- `TestEndpointMatchingAndDetection`: non-matching path `/v1/embeddings` ignored; with `DetectAnyModelJSON:true`, `POST /custom` JSON with `"model":"m"` produces a record; `providerFor("api.openai.com:443", map[string]string{"api.openai.com":"openai"}) == "openai"`, unknown host returns host without port.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test ./internal/metrics`
Expected: FAIL.

- [ ] **Step 3: Implement `record.go` and `sse.go`**

`parseSSE` rules:
- `Data == "[DONE]"` => `Done=true`.
- Anthropic when JSON has `type` in `{message_start, content_block_start, content_block_delta, content_block_stop, message_delta, message_stop, ping, error}`: `message_start` extracts `message.model`, `message.usage.input_tokens`; `content_block_delta` reads `delta.text`, `delta.thinking`, `delta.partial_json` (non-empty => `Content=true`, `Runes += utf8.RuneCountInString`; `thinking` also `Reasoning=true`); `message_delta` extracts `usage.output_tokens`, `delta.stop_reason`; `message_stop` => `Done=true`; `error` extracts `error.message`.
- Otherwise OpenAI: empty `choices` or no content increments ignore; for each choice, `delta.content`, `delta.reasoning_content`, `delta.reasoning`, non-empty `tool_calls`, non-nil `function_call` are content increments (`Runes` counts string fields only; tool_calls count as content with 0 runes; `Reasoning=true` for reasoning fields); top-level `usage` fills `InputTokens`/`OutputTokens`; top-level `error.message` fills `Error`; choice `finish_reason` fills `StopReason`. Malformed JSON => zero outcome.
- `providerFor` strips a trailing `:port` and returns mapped provider or host. `endpointMatches` strips `?query` and returns true if path ends with any pattern.

- [ ] **Step 4: Implement `extractor.go`**

State per `ExchangeID`: request meta/buffers (`maxRequestBody = 1<<20`), response buffer (`maxResponseBody = 8<<20` for non-streaming JSON), flags `recognized`, `finished`, `contentTypeSSE`, gaps `[]float64`, rune count, timestamps, tokens, header state. Behavior:
- `EventRequestHeaders`: create state, `StartedAt=ev.Time`, capture host/path/method/protocol/pid/pname; check path pattern; remember if candidate.
- `EventRequestBodyChunk`: `RequestBytes += len(Data)`; append to capped buffer.
- `EventRequestBodyComplete`: `RequestSentAt=ev.Time`; parse JSON buffer for `model` and `stream`; recognized if path matched, or `DetectAnyModelJSON` and POST JSON has non-empty `model`; if not recognized mark state ignored and return nil. If recognized emit pending `Record{Finished:false, StartedAt, RequestSentAt, Host, Provider, Endpoint, Method, Model, PID, PName, Stream, StreamID, ConnectionID, Protocol, RequestBytes}`.
- `EventResponseHeaders`: if ignored, return nil; set `Status`, `ResponseHeadersAt`; `contentTypeSSE` from Content-Type media type `text/event-stream`; `Stream = Stream || contentTypeSSE` (streaming determined by request flag or SSE content type); if status >= 400 set base error `http <status>`.
- `EventResponseBodyChunk`: if ignored return; `ResponseBytes += len(Data)`; append to response buffer (both streaming and non-streaming, capped; used for error JSON and non-streaming parsing).
- `EventSSE`: apply `parseSSE`; if Content: append gap from previous content event time (ms, include 0), `FirstTokenAt` if zero, `LastTokenAt=ev.Time`, `Chunks++`, add runes; set flags/tokens/model/stopreason/error from outcome; if Done and not finished: `EndAt=ev.Time`, finalize, return final record. If ignored exchange, check event only for error? Return nil if state absent.
- `EventResponseBodyComplete`: if state exists, recognized, not finished: `EndAt=ev.Time`; if not SSE, parse response JSON for `usage`, `error.message`, `choices[0].message.content`/Anthropic text blocks (rune count estimate), `model` fallback; finalize and return final record.
- `EventError`: if state exists, recognized, not finished: set `Error=ev.Err.Error()` if empty, `EndAt=ev.Time`, finalize, return final record. If no recognized state return nil.
- Finalize (private): set `HeadersMS` if both times nonzero; `TotalMS` if EndAt and RequestSentAt nonzero; for streaming set `TTFTMS` when FirstTokenAt nonzero, `GenerationMS` when FirstToken/LastToken nonzero (0 allowed), gap percentiles/max when gaps exist, `Chunks`, `OutputTokensEstimated = int64(totalRunes/4)` when OutputTokens nil, `OutputTPS` when tokens (reported else estimated) and `GenerationMS>0` using generated tokens / seconds; non-streaming leaves those NULL. Set `OutputTokensEstimated` for non-streaming when OutputTokens nil from parsed content runes/4. Error rule: keep `errMsg` parsed from JSON/SSE error bodies separate from transport errors. On finalize, if a transport/SSE error was recorded (`EventError`, SSE error object) use its text; else if `Status>=400`: `errMsg != ""` -> `fmt.Sprintf("http %d: %s", Status, errMsg)`, otherwise `fmt.Sprintf("http %d", Status)`; else if `errMsg != ""` use `errMsg`. Deduplicate: once finished, later events for the exchange return nil.
- `Handle` returns zero, one (pending or final), or two (pending then final) records in order.

- [ ] **Step 5: Run tests**

Run: `go test ./internal/metrics`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/metrics
git commit -m "extract inference metrics from streams"
```

---

### Task 7: SQLite store

**Files:**
- Create: `internal/store/store.go`, `internal/store/store_test.go`

**Interfaces:**
- Consumes: `metrics.Record`, `metrics.Percentile`.
- Produces:
  - `Open(path string) (*Store, error)`, `OpenReadOnly(path string) (*Store, error)`, `(*Store).Close() error`
  - `(*Store).Save(r metrics.Record) error` (upsert on `exchange_id`)
  - `OpEvent{Time time.Time; Level, Probe, Code, Message string; Count int64}`
  - `(*Store).AddOp(ev OpEvent) error`
  - `(*Store).RecentOps(since time.Time, limit int) ([]OpEvent, error)` (newest first)
  - `Query{Since time.Time; Provider, Model, Process, Filter string; Limit int; OnlyFinished bool}`
  - `(*Store).ListRequests(q Query) ([]metrics.Record, error)` (newest first by `started_at`, `Limit` applied after filtering when > 0)
  - `AggregateRow{Provider, Model string; Stream bool; Count, Errors int64; TTFTP50, TTFTP95, TotalP50, TotalP95, TPSP50, GapP50, GapP95 *float64; InputTokens, OutputTokens int64}`
  - `(*Store).Aggregates(q Query) ([]AggregateRow, error)` (uses finished rows only; groups by provider, model, stream; sorted by provider, model, stream)
  - `(*Store).Prune(now time.Time, retentionDays int) (int64, error)` (deletes old rows from both tables, returns total deleted)

- [ ] **Step 0: Add dependency**

Run: `go get modernc.org/sqlite@latest`.

- [ ] **Step 1: Write failing tests in `internal/store/store_test.go`**

Use `t.TempDir()` db path. Tests:
- `TestSaveUpsertAndList`: Save pending record (`Finished:false`, minimal fields) then final record with same `ExchangeID` (same `StartedAt`, `Finished:true`, TTFT 100). `ListRequests(Query{})` returns 1 row, final fields restored (including *float64 pointers, timestamps at nanosecond precision, nullable nil preserved). `Query{OnlyFinished:true}` includes it; pending-only row excluded.
- `TestAggregatesSplitStreamAndSort`: seed 4 finished rows: openai/gpt stream 2 (ttft 100/300), openai/gpt non-stream 1, anthropic/sonnet stream 1 with error. Expect 3 groups; openai/gpt/stream Count 2, TTFTP50 100 (nearest-rank of [100,300]), TTFTP95 300, Errors 0; non-stream group has nil TTFTP50; anthropic group Errors 1. Assert sorted order.
- `TestQueryFilters`: filter by `Provider`, `Process` (pname contains, case-insensitive), `Filter` (substring across provider/model/pname), `Since`, `Limit`.
- `TestOpsAndPrune`: add 2 ops (one old, one new) and 2 requests (old/new); `RecentOps` returns newest first with limit; `Prune(now, 30)` deletes only rows older than 30 days from both tables and returns count 2.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test ./internal/store`
Expected: FAIL.

- [ ] **Step 3: Implement `store.go`**

Use `database/sql` with `_ "modernc.org/sqlite"`. DSN for write: `file:<path>?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)`; read-only: `file:<path>?mode=ro&_pragma=busy_timeout(5000)`. `Open` creates parent dirs with `0750`, opens, executes the schema from the plan/spec (tables `requests` and `ops_events` exactly as specified in the spec, with `id INTEGER PRIMARY KEY AUTOINCREMENT`, `exchange_id TEXT NOT NULL UNIQUE`, timestamp columns stored as Unix nanoseconds INTEGER, nullable metric columns REAL/INTEGER, indices `idx_requests_started(started_at)`, `idx_requests_group(provider, model, started_at)`, `idx_ops_time(time)`). `Save` uses `INSERT ... ON CONFLICT(exchange_id) DO UPDATE SET` updating all mutable columns. Nullable pointer conversion via helpers. `ListRequests` builds WHERE (`since`, `only_finished`, case-insensitive provider/model, pname LIKE `%process%`, and `Filter` matching provider OR model OR pname with LIKE), ORDER BY `started_at DESC`, applies `Limit`. `Aggregates` calls `ListRequests` with `OnlyFinished:true`, groups, sorts, and computes percentiles with `metrics.Percentile` over sorted slices for non-nil `TTFTMS`, `TotalMS`, `OutputTPS`, `GapP50MS` (use each row's `GapP50MS` values for `GapP50`; nil if all nil). `Errors` counts `Error != ""`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/store`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store
git commit -m "store requests and ops in SQLite"
```

---

### Task 8: Probe targets and command construction

**Files:**
- Create: `internal/probes/targets.go`, `internal/probes/targets_test.go`

**Interfaces:**
- Consumes: `config.Config`.
- Produces:
  - `Target{Name, Module, ELFPath string; Optional bool}`
  - `Targets(cfg config.Config) []Target`
  - `BuildArgs(t Target, cfg config.Config) []string`

- [ ] **Step 1: Write failing tests in `internal/probes/targets_test.go`**

Tests:
- `TestTargetsDefault`: `Targets(config.Defaults())` returns one target `{Name:"tls", Module:"tls", Optional:false}`.
- `TestTargetsGotlsDedupAndAbs`: config with `GoTLS: []string{"./bin/crush", absOf("./bin/crush")}`, `TLS:false`, `GnuTLS:true` returns gotls target (absolute cleaned path, `Name: "gotls:"+absPath`, `Optional:true`) then gnutls target `{Name:"gnutls", Module:"gnutls", Optional:true}`.
- `TestBuildArgsTLS`: default config => exact slice `[]string{"tls", "--model", "text", "--text-source", "pcapng", "--text-raw", "tcp port 443"}`. With `Interface:"eth0"`, `PID:77`, `CgroupPath:"/sys/fs/cgroup/agent"`, `Filter:"tcp port 443 or tcp port 8443"` => exact slice appending `-i eth0 --pid 77 --cgroup_path /sys/fs/cgroup/agent` before the trailing filter. With empty `Filter`, omit the trailing filter argument.
- `TestBuildArgsGotls`: target with `ELFPath:"/usr/bin/crush"` starts `[]string{"gotls", "--elfpath", "/usr/bin/crush", "--model", "text", "--text-source", "pcapng", "--text-raw"}`.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test ./internal/probes`
Expected: FAIL.

- [ ] **Step 3: Implement `targets.go`**

Exact arg order: module, (`--elfpath`, path for gotls), `--model`, `text`, `--text-source`, `pcapng`, `--text-raw`, optional `-i`, iface, optional `--pid`, pid, optional `--cgroup_path`, path, optional trailing filter. `Targets`: include tls first when `cfg.Probes.TLS`; then each `GoTLS` path made absolute with `filepath.Abs`/`filepath.Clean`, deduplicated preserving first occurrence; then gnutls when `cfg.Probes.GnuTLS`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/probes`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/probes
git commit -m "build ecapture probe commands"
```

---

### Task 9: Probe supervisor

**Files:**
- Create: `internal/probes/supervisor.go`, `internal/probes/supervisor_test.go`

**Interfaces:**
- Consumes: `config.Config`, `ecapture.Parser`, `ecapture.Record`, `Targets`, `BuildArgs`.
- Produces:
  - `Process interface{ Stdout() io.ReadCloser; Stderr() io.ReadCloser; PID() int; Wait() error; Kill() error }`
  - `Spawner interface{ Start(ctx context.Context, bin string, args []string) (Process, error) }`
  - `OpsEvent{Time time.Time; Level, Probe, Code, Message string; Count int64}`
  - `Options{Spawner Spawner; Now func() time.Time; Backoff, StartupGrace, StatInterval time.Duration; Stat func(string) (os.FileInfo, error); Ops func(OpsEvent)}` (zero fields use defaults: real exec spawner, time.Now, 2s, 5s, 10s, os.Stat, no-op)
  - `Status{Name, Module string; Running, Skipped bool; LastError string; PID int}`
  - `NewSupervisor(cfg config.Config, opts Options) *Supervisor`
  - `(*Supervisor).Run(ctx context.Context, records chan<- ecapture.Record) error`
  - `(*Supervisor).Statuses() []Status`

- [ ] **Step 1: Write failing tests in `internal/probes/supervisor_test.go`**

Fake process/spawner with in-memory pipes: `Start` returns error for missing binaries or a `fakeProc` whose stdout is fed by a pipe; tests configure spawner by target name/args.

Tests:
- `TestRunRequiredStartFailure`: tls spawner returns error; `Run(ctx, ch)` returns non-nil error.
- `TestRunSkipsMissingGotls`: config with `Probes.TLS=true`, `GoTLS: []string{"/nonexistent/agent"}` and a fake spawner that succeeds for tls; cancel ctx after startup; expect no error, ops contains code `probe_skipped` for probe `gotls:/nonexistent/agent`, `Statuses()` shows tls Running true and gotls Skipped true.
- `TestRunForwardsRecords`: fake tls process stdout writes one valid eCapture record line then stays open; `Run` delivers it on `records`; cancel ctx and assert `Run` returns nil.
- `TestRunRestartsAfterExit`: fake process exits after `StartupGrace` elapsed (use `StartupGrace: 20*time.Millisecond`); assert spawn count reaches 2 and ops includes `probe_exited`.
- `TestRunRestartsGotlsOnBinaryChange`: temp file path as gotls binary; `StatInterval: 10*time.Millisecond`; after first spawn, rewrite the file via rename to change inode; assert spawn count for gotls becomes 2 and ops includes `binary_changed`.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test ./internal/probes -run Supervisor\|Run`
Expected: FAIL.

- [ ] **Step 3: Implement `supervisor.go`**

Behavior:
- `Run` builds targets. For each target: if gotls and `Stat(t.ELFPath)` fails: required => return error; optional => record skipped status + ops event `{Level:"warn", Probe:t.Name, Code:"probe_skipped", Message:err.Error()}` and continue. Spawn via `spawner.Start(ctx, cfg.EcapBin, BuildArgs(...))`; Start error: required => return `fmt.Errorf("start probe %s: %w", t.Name, err)`, optional => skip as above. On success set status running, emit ops `{Level:"info", Probe:t.Name, Code:"probe_started"}`.
- Per process: goroutine drains `Stdout()` with `ecapture.NewParser` and sends records to channel (non-blocking? blocking send with ctx select), draining `Stderr()` line-by-line into ops `probe_log` (level warn if line contains "error"/"fatal" case-insensitive else info, message trimmed to 500 chars). A waiter goroutine calls `Wait()`; if `now - startedAt < StartupGrace`: treat as startup failure for that target (required => deliver error to Run via errCh; optional => kill/stop and record `probe_skipped`); otherwise emit ops `probe_exited` and restart after `Backoff` (retry loop until ctx done).
- Binary watcher: ticker `StatInterval`: for each running gotls target compare stat `(ModTime, Size, and inode/device via syscall.Stat_t)`; if changed, kill process, emit ops `probe_restart` code `binary_changed`, respawn with new args. For skipped gotls targets, re-check `Stat` each tick; when it appears, spawn and emit `probe_started`.
- On `ctx.Done()`: kill all child processes, wait for goroutines with short wait, return nil (any stored fatal error returned first).
- `Statuses()` returns snapshot sorted by Name. `NewSupervisor` must default options and create the real exec spawner using `exec.CommandContext` with `StdoutPipe`/`StderrPipe`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/probes`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/probes
git commit -m "supervise ecapture probe processes"
```

---

### Task 10: Pipeline integration

**Files:**
- Create: `internal/pipeline/pipeline.go`, `internal/pipeline/pipeline_test.go`

**Interfaces:**
- Consumes: `ecapture.Record`, `httpstream.NewReassembler`, `metrics.NewExtractor`, `store.Store`.
- Produces:
  - `pipeline.Options{Metrics metrics.Options; OnRecord func(metrics.Record); OnOps func(store.OpEvent); Logf func(format string, args ...any)}`
  - `NewPipeline(st *store.Store, opts Options) *Pipeline`
  - `(*Pipeline).HandleRecord(rec ecapture.Record)`
  - `(*Pipeline).Sweep(now time.Time)` (idle window `2 * time.Minute`)
  - `(*Pipeline).FlushOps(now time.Time)`
  - `(*Pipeline).Close()`

- [ ] **Step 1: Write failing tests in `internal/pipeline/pipeline_test.go`**

Build raw console records with a test helper `rawRecord(t, at, conn, dir, offset, payload)` that formats the exact Task 2 header + hex. Feed through `ecapture.NewParser(strings.NewReader(stream))` into `Pipeline.HandleRecord`. Use temp SQLite store.

Tests:
- `TestPipelineOpenAIStreamEndToEnd`: stream contains request chunk (HTTP/1.1 POST `/v1/chat/completions`, Host `api.openai.com`, JSON body `{"model":"gpt-4o-mini","stream":true}`), response headers (chunked, `text/event-stream`), chunked SSE body split across chunks including one split SSE line, `[DONE]`; `OnRecord` called once with a finished record; `ListRequests` returns 1 finished row with `Model=="gpt-4o-mini"`, `Stream==true`, `TTFTMS!=nil`, `OutputTokens` from usage or estimate non-nil.
- `TestPipelineNonStreaming`: request `stream:false`, chunked JSON response with usage; one finished row with `Stream==false`, `TTFTMS==nil`, tokens set.
- `TestPipelineSweepFinalizesIncomplete`: feed request and response headers but no response completion, then call `Sweep(lastEventTime + 3*time.Minute)`; expect finished row with `Error` containing `incomplete`.
- `TestPipelineUnparsedCounterRollup`: feed a chunk whose first bytes are not HTTP (`\x00\x01\x02\x03`); `FlushOps(now)` calls `OnOps` once with `Code=="unparsed"` and `Count==1`, and no request row is stored.
- `TestPipelinePendingVisible`: after request body complete (no response yet), `ListRequests(Query{OnlyFinished:false})` contains a pending row (`Finished=false`).

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test ./internal/pipeline`
Expected: FAIL.

- [ ] **Step 3: Implement `pipeline.go`**

`NewPipeline` creates reassembler with a sink closure: events with `errors.Is(ev.Err, httpstream.ErrUnparsed)` increment an internal `map[string]int64` counter keyed by `ev.Err.Error()` and are not passed to the extractor; all other events go to `extractor.Handle(ev)`, then for each returned record call `st.Save`; on save error call `Logf` and `OnOps` (`Level:"error", Probe:"pipeline", Code:"store_save"`); if `r.Finished && opts.OnRecord != nil` call `OnRecord(r)`. `HandleRecord` passes to reassembler. `Sweep` calls `reassembler.Sweep(now, 2*time.Minute)`. `FlushOps(now)` emits one `store.OpEvent{Time: now, Level:"warn", Probe:"pipeline", Code:"unparsed", Message: key, Count: n}` via `opts.OnOps` for each nonzero unparsed counter and resets the map. `Close` calls `reassembler.Close()`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/pipeline`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pipeline
git commit -m "wire capture pipeline into the store"
```

---

### Task 11: CLI report, watch, doctor, and main

**Files:**
- Create: `cmd/aicapture/main.go`, `internal/cli/cli.go`, `internal/cli/report.go`, `internal/cli/doctor.go`, `internal/cli/watch.go`, `internal/cli/cli_test.go`, `internal/cli/report_test.go`, `internal/cli/doctor_test.go`, `internal/cli/watch_test.go`

**Interfaces:**
- Consumes: `config`, `store`, `metrics`, `probes`, `pipeline`, `ecapture`.
- Produces:
  - `cli.Run(args []string, stdout, stderr io.Writer) int`
  - `ParseSince(s string) (time.Duration, error)` (Go durations plus `Nd` days)
  - `ReportOptions{Since time.Duration; Provider, Model string; IncludeOps, JSON bool}`
  - `FormatReport(groups []store.AggregateRow, ops []store.OpEvent, opt ReportOptions, w io.Writer) error`
  - `ReportJSON(groups []store.AggregateRow, ops []store.OpEvent, opt ReportOptions) ([]byte, error)`
  - `FormatRequestLine(r metrics.Record) string`
  - Doctor helpers: `ParseCapEff(status string) uint64`, `MissingCapabilities(euid int, capEff uint64) []string`, `CheckResult{Name string; OK, Required bool; Detail string}`, `CheckEcapture(bin string, run func(name string, args ...string) ([]byte, error)) CheckResult`, `DoctorEnv{UID int; CapEff uint64; Stat func(string) (os.FileInfo, error); CheckEcap func() CheckResult; Interfaces []string}`, `RunChecks(cfg config.Config, env DoctorEnv) []CheckResult`, `FormatChecks(results []CheckResult, w io.Writer)`
  - `SupervisorRunner interface{ Run(ctx context.Context, records chan<- ecapture.Record) error }`
  - internal `runWatch(ctx context.Context, cfg config.Config, st *store.Store, sup SupervisorRunner, out io.Writer) error`

- [ ] **Step 1: Write failing tests**

`report_test.go`:
- `TestParseSince`: `"24h"` -> 24h, `"7d"` -> 168h, `"90m"` -> 90m, `"x"` -> error, `""` -> error.
- `TestFormatReport`: two groups (one streaming with TTFT P50 310/P95 680, one non-streaming with nil TTFT); output contains header `provider model stream count err% ttft_p50 ttft_p95 total_p50 total_p95 tps_p50 gap_p50 gap_p95 input_tok output_tok`, model names, `310ms`/`680ms`, `-` for nil TTFT, and ops lines when `IncludeOps:true`; parse output lines count sanity (header + sep + rows).
- `TestReportJSON`: with `IncludeOps:false` JSON has keys `since_ms`, `groups` and no `ops`; with `IncludeOps:true` includes `ops` array.

`doctor_test.go`:
- `TestParseCapEff`: parse `CapEff:\t000001ffffffffff` (hex) -> low bits set incl 12, 19, 38, 39; `MissingCapabilities(0, 0)` returns empty (root ok); `MissingCapabilities(1000, 1<<12)` returns `CAP_BPF`, `CAP_PERFMON`, `CAP_SYS_PTRACE` missing.
- `TestCheckEcapture`: fake run returning `"--text-raw ... --text-source ..."` => OK; missing `--text-raw` => not OK mentioning `--text-raw`; run error => not OK.
- `TestRunChecksAndFormat`: config with gotls path missing => optional check failed but overall format prints `FAIL` line and `FormatChecks` writes details.

`watch_test.go`:
- `TestFormatRequestLine`: finished streaming row => line contains provider/model, `ttft=300ms`, tokens, `tok/s`, `total=511ms`, pname/pid; error row shows `error=`.
- `TestRunWatchWritesRows`: fake `SupervisorRunner` sends two raw records (request+response for one stream call built like Task 10 helper) then cancels ctx; `runWatch` returns nil; DB has one finished row; `out` contains formatted request line. Also test supervisor returning a fatal error propagates.

`cli_test.go`:
- `Run([]string{"report", "--db", path, "--json"}, ...)` returns 0 and emits JSON with groups from a seeded store; unknown subcommand returns 2 with usage on stderr.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test ./internal/cli`
Expected: FAIL.

- [ ] **Step 3: Implement CLI**

Use stdlib `flag.NewFlagSet` per subcommand (no cobra). Common path resolution helper uses `os.Geteuid()==0`, `os.Getenv`, `config.ResolvePaths`. Subcommands:
- `watch`: flags `--config`, `--db`, `--foreground` (bool accepted; foreground is the only mode). Loads config, resolves paths, sets `cfg.DBPath` from resolved DB unless config has db_path and flag/env not set (rule: DB path = resolved DB if config file absent; else config.DBPath if non-empty, unless `--db`/env given). Opens store, builds supervisor via `probes.NewSupervisor`, runs `runWatch` with signal context (`signal.NotifyContext` for SIGINT/SIGTERM). Prints fatal error to stderr and returns 1.
- `runWatch`: creates pipeline with `OnRecord` printing `FormatRequestLine` to `out` and `OnOps` storing events; channels `records`; goroutine calls `sup.Run(ctx, records)` sending return to `errCh`; loop selects ctx.Done, errCh (nonzero err returned; nil with ctx done clean), records (handle), sweep ticker 30s (pipeline.Sweep(now), prune hourly via `st.Prune`), ops-rollup ticker 60s (pipeline.FlushOps(now)), heartbeat ticker 10s (`st.AddOp(OpEvent{Time: now, Level:"info", Probe:"watch", Code:"heartbeat"})`). On ctx done: pipeline.Close, drain nothing further, return nil.
- `watch` startup also runs `CheckEcapture(cfg.EcapBin, execRun)`; if not OK it prints a warning to stderr and calls `st.AddOp(store.OpEvent{Time: now, Level:"warn", Probe:"watch", Code:"ecapture_check", Message: res.Detail})` but still attempts to run the supervisor. Supervisor options are wired with `Ops` converting `probes.OpsEvent` to `store.OpEvent` and calling `st.AddOp`.
- `report`: flags `--config`, `--db`, `--since` (default `24h`), `--provider`, `--model`, `--ops`, `--json`. Resolve paths, open read-only store, query `Aggregates(Query{Since: now-since, Provider, Model})`; if `--ops` fetch `RecentOps(now-72h? use since, 200)`; call FormatReport or ReportJSON. Print to stdout; errors to stderr return 1.
- `doctor`: flags `--config`; load config + paths; build `DoctorEnv` from `/proc/self/status` `CapEff:` line, `os.Stat`, and `CheckEcapture(cfg.EcapBin, execRun)`; `RunChecks` includes: config valid, capabilities (required only if euid != 0: root ok), ecapture binary + help flags, DB parent dir writable/readable, gotls paths exist (required false), config interface present in `net.Interfaces()` if set. Print with `FormatChecks`; return 1 if any Required check failed, else 0.
- `tui`: flags `--config`, `--db`, `--since` (default `24h`); implemented in Task 12; for this task stub returning error `"tui not implemented"` then Task 12 replaces.
- `version`: print `aicapture dev`.
- `main.go`: `os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))`.
- Compact line `FormatRequestLine`: `HH:MM:SS provider/model stream|nonstream status ttft=<ms>|<-> tok=<n>|<-> <tps>|<-> tok/s total=<ms> pname[pid]` plus ` has_reasoning` and ` error="..."` when set. Exact template:
  `fmt.Sprintf("%s %s/%s %s %d ttft=%s tok=%s %s total=%s %s[%d]%s%s", ...)` where missing values render `-`. Tests assert substrings, not exact full string.

- [ ] **Step 4: Run tests and build**

Run: `go test ./... && go build ./cmd/aicapture`
Expected: PASS, binary builds.

- [ ] **Step 5: Commit**

```bash
git add cmd internal/cli
git commit -m "add watch, report, and doctor commands"
```

---

### Task 12: TUI

**Files:**
- Create: `internal/tui/model.go`, `internal/tui/view.go`, `internal/tui/model_test.go`
- Modify: `internal/cli/cli.go` (tui subcommand wiring), add `internal/tui/store_source.go`

**Interfaces:**
- Consumes: `store` (`ListRequests`, `Aggregates`, `RecentOps`), `metrics.Record`, `store.AggregateRow`, `store.OpEvent`.
- Produces:
  - `tui.DataSource interface{ ListRequests(store.Query) ([]metrics.Record, error); Aggregates(store.Query) ([]store.AggregateRow, error); RecentOps(time.Time, int) ([]store.OpEvent, error) }`
  - `tui.Options{DBPath string; Since time.Duration; Now func() time.Time}`
  - `tui.NewModel(ds DataSource, opts Options) Model`
  - `(Model).Init() tea.Cmd`, `(Model).Update(tea.Msg) (tea.Model, tea.Cmd)`, `(Model).View() string`
  - `tui.NewStoreSource(st *store.Store) DataSource`
  - CLI `tui` opens store read-only, builds model, runs `tea.NewProgram(model).Run()`.

- [ ] **Step 0: Add dependencies**

Run: `go get github.com/charmbracelet/bubbletea@latest github.com/charmbracelet/lipgloss@latest`.

- [ ] **Step 1: Write failing tests in `internal/tui/model_test.go`**

Use a fake `DataSource` returning fixed records/aggregates/ops and recording last `store.Query`. Helper `keyMsg(s string) tea.KeyMsg`.

Tests:
- `TestTabsAndQuit`: model starts on tab 0; send `"2"`, assert view shows `Aggregate` header; send `"q"`, returned cmd is `tea.Quit`.
- `TestWindowCycle`: model starts at 24h; `"w"` cycles in order `15m -> 1h -> 24h -> 7d` (24h -> 7d -> 15m -> 1h for three presses); assert the loaded query `Since` and the View status bar label match after each press.
- `TestFilterMode`: send `"/"` enters filter input; type `"claude"`; `Enter` commits; subsequent load query has `Filter=="claude"`; `Esc` cancels edits.
- `TestPauseStopsReload`: send `"p"`; update with tick msg; `ListRequests` call count unchanged; send `"p"` again resumes.
- `TestDetailToggleAndView`: seed one finished streaming record; View at tab 0 contains model name, `ttft`, row; send `"enter"`; View contains `sent`, `first token`, `gaps` and error text for error record; pending record renders with `pending` marker.
- `TestSortCycle`: tab 1 (`"2"`), send `"s"` changing sort; aggregates view order changes accordingly (seed rows with differing TTFT P95) and header shows sort field.
- `TestProbeStatusAndHeartbeat`: ops with `watch heartbeat` 3s ago and `probe_started` for tls; View contains `watch:` age and `tls`.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test ./internal/tui`
Expected: FAIL.

- [ ] **Step 3: Implement TUI**

Use Bubble Tea + lipgloss. Model fields: `ds`, `opts`, `tab int` (0 Live, 1 Aggregate, 2 Ops), `window time.Duration` (initial `opts.Since`), `selected int`, `showDetail bool`, `filter string`, `filtering bool`, `filterInput string`, `paused bool`, `sortField int`, `requests []metrics.Record`, `aggregates []store.AggregateRow`, `ops []store.OpEvent`, `err error`, `now time.Time`. Messages: `tickMsg time.Time`, `dataMsg{...}`, `loadCmd` builds query `Store.Query{Since: now-window, Filter: filter, Limit: 500}` (requests) + aggregates query without limit + `RecentOps(now-24h, 200)`; `Init` returns `tea.Batch(loadCmd, tickCmd)`; tick sends `tickMsg` every second and schedules next tick unless paused. Key handling as spec (`1/2/3`, tab, up/down/j/k, enter, `/`, esc, enter in filter mode, w cycles `15m, 1h, 24h, 7d`, s cycles sort fields `ttft_p95,total_p50,tps_p50,errors,count`, p pause, r reload, q/ctrl+c quit). Status bar: `aicapture | watch: <age>s ago | probes: <derived> | tab | window <label> | filter <value>`. Probe status derivation scans ops newest-to-oldest per probe; codes `probe_started` -> `ok`, `probe_skipped`/`probe_exited` -> `down`, `binary_changed` -> `restarted`; heartbeat probe `watch` excluded from probe list. Live view: rows newest first with pending marker when `!Finished`; detail pane shows timing breakdown line using times (`sent`, `headers`, `first token`, `last token`, `end` with `-` for missing), `gaps min/p50/p95/max`, `chunks`, tokens, error. Aggregate tab: header with sorted by current sort field, columns Provider, Model, Stream, Count, Err%, TTFT p50/p95, Total p50/p95, TPS p50. Ops tab: Time, Level, Probe, Code, Message. Empty states: `no requests in window`. Color slow/failed rows with lipgloss styles only when terminal supports color (lipgloss handles this); no coloring logic needed in tests.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/tui ./internal/cli`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tui internal/cli
git commit -m "add interactive TUI dashboard"
```

---

### Task 13: Docs and packaging

**Files:**
- Create: `README.md`, `examples/aicapture.service`

**Interfaces:**
- Consumes: CLI behavior from Tasks 11-12.
- Produces: user-facing docs only.

- [ ] **Step 1: Write `README.md`**

Include: purpose and non-goals; install/build (`go build ./cmd/aicapture`); eCapture prerequisite (`ecapture` with v2 pcapng text-source and `--text-raw` support) and required capabilities; config example covering all keys with defaults; deployment with root systemd or ambient capabilities; DB path/permissions; commands `watch`, `tui`, `report`, `doctor`, `version` with examples; TUI key list; metric definitions (TTFT, gaps, tokens, non-streaming NULL semantics, chunk-coalescing caveat); privacy statement; troubleshooting (probe skipped, unparsed transport, eCapture help check).

- [ ] **Step 2: Write `examples/aicapture.service`**

Unit with `ExecStart=/usr/local/bin/aicapture watch`, `Restart=on-failure`, `AmbientCapabilities=CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN`, `User=aicapture` comment note that root or this unit works, `StateDirectory=aicapture`, `ExecStartPre=/usr/local/bin/aicapture doctor --config /etc/aicapture/config.toml` (allow failure? use `ExecStartPre=-...`? Use `ExecStartPre=/usr/local/bin/aicapture doctor --config /etc/aicapture/config.toml` and note).

- [ ] **Step 3: Verify full build and tests**

Run: `gofmt -l . && go vet ./... && go test ./... && go build ./cmd/aicapture`
Expected: no gofmt output, vet clean, all tests PASS, binary builds.

- [ ] **Step 4: Commit**

```bash
git add README.md examples/aicapture.service
git commit -m "document usage and service packaging"
```
