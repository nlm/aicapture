# aicapture Capture Sinks Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace `aicapture watch` with `aicapture capture` supporting `sqlite`, `langfuse`, and `json` sinks, including a versioned JSONL contract and a bounded, retrying Langfuse ingestion client.

**Architecture:** `capture` keeps the existing probes, parser, metrics, flow tracker, and SQLite store path. The sink receives finalized `metrics.Record` values through `OnRecord`: `sqlite` prints compact lines and persists to a file, `langfuse` maps records into ingestion events and batches them over HTTP, and `json` writes one versioned JSON object per line through a bounded async writer. Non-sqlite sinks use an in-memory SQLite store for flow/ops state.

**Tech Stack:** Go 1.26, `net/http` + `httptest`, existing `metrics.Record`, `modernc.org/sqlite`, Go `testing` only. No new dependencies.

**Spec:** `docs/superpowers/specs/2026-12-21-capture-sinks-design.md`

## Global Constraints

- Go module `aicapture`; binary `cmd/aicapture`; no CGO; no new third-party dependencies.
- `watch` is removed, not aliased. `capture` is the only capture command in usage and dispatch.
- Never persist request/response bodies, headers, or `Authorization` values. Do not send them to Langfuse or JSON output.
- JSON sink contract: schema `aicapture.request.v1`; snake_case; all fields always present; UTC RFC3339Nano timestamps; absent timestamps/pointers are `null`; strings are `""` not `null`; `output_tokens_estimated` is separate from `output_tokens`.
- Langfuse defaults: batch size 50 records, flush interval 2s, request timeout 10s, max retries 3, retry backoff 200ms, queue size 256 records. HTTP endpoint is `<host>/api/public/ingestion`, Basic auth public/secret key, JSON body `{"batch":[...]}`. Any 2xx is success.
- Langfuse mapping: start time `RequestSentAt` fallback `StartedAt`; completion start `FirstTokenAt` only when `Stream`; end time `EndAt` omitted when zero; level `ERROR` when `Status >= 400 || Error != ""` else `DEFAULT`; `statusMessage = Record.Error`; usage contains only real `InputTokens`/`OutputTokens` with `unit:"TOKENS"`, omitted when both nil; estimated tokens only in metadata.
- Diagnostics go to stderr; sink output goes to stdout. Explicit `--db` is an error for non-sqlite sinks. Non-sqlite sinks open `store.Open(":memory:")` and create no DB file.
- Preserve all pre-existing uncommitted changes in the working tree. When committing, stage only the files for that task; if a file contains unrelated uncommitted hunks, commit only the task's hunks.
- Every task ends with `gofmt -w` on touched Go files, `go test ./...` passing, and a commit of the task's files.

## Review Focus

1. Downstream closes the JSON stdout pipe early (`EPIPE`): capture stops without hanging or panicking, and exits cleanly. (Tests in Task 1 and Task 5.)
2. Langfuse is slow or down while records arrive: `OnRecord` never blocks, queue is bounded, failed batches retry with identical event IDs, then report via `OnError`/ops. (Tests in Task 3 and Task 5.)
3. Estimated-only output tokens or non-streaming records with a first-token timestamp never leak estimated tokens into Langfuse `usage` or add `completionStartTime` for non-streaming. (Tests in Task 2.)
4. Invalid sink/config or `--db` with a non-sqlite sink fails before opening/creating a database file. (Tests in Task 4 and Task 5.)
5. Zero timestamps and nil metric pointers encode as `null` in JSON and are omitted/empty in Langfuse optional time fields. (Tests in Task 1 and Task 2.)

---

### Task 1: Versioned JSON sink package

**Files:**
- Create: `internal/jsonsink/sink.go`
- Create: `internal/jsonsink/sink_test.go`

**Interfaces:**
- Consumes: `metrics.Record` from `aicapture/internal/metrics`.
- Produces:
  - `jsonsink.Schema = "aicapture.request.v1"`
  - `func Encode(r metrics.Record) ([]byte, error)` (compact JSON object, no trailing newline)
  - `type Writer struct{...}`
  - `func NewWriter(out io.Writer, queueSize int) *Writer` (starts worker; queue size <= 0 means 256)
  - `func (w *Writer) Enqueue(r metrics.Record) bool` (non-blocking; false when queue is full or writer stopped)
  - `func (w *Writer) Done() <-chan struct{}` (closed on terminal write error or normal Close)
  - `func (w *Writer) Err() error` (first write error)
  - `func (w *Writer) Close(ctx context.Context) error` (drain/flush queued records, wait until done or ctx; returns first write error or ctx.Err())

- [ ] **Step 1: Write failing tests in `internal/jsonsink/sink_test.go`**

```go
package jsonsink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	"aicapture/internal/metrics"
)

func f64(v float64) *float64 { return &v }
func i(v int) *int           { return &v }
func i64(v int64) *int64     { return &v }

func TestEncodeSchemaAndNulls(t *testing.T) {
	loc := time.FixedZone("plus1", 3600)
	at := time.Date(2026, 12, 19, 10, 0, 0, 123456789, loc)
	r := metrics.Record{
		ExchangeID: "e1", StartedAt: at, Finished: true, Provider: "openai",
		Model: "gpt-4o-mini", Stream: true, Status: 200, OutputTokensEstimated: i64(14),
		HeadersMS: f64(100), TTFTMS: f64(300), Chunks: i(3),
	}
	raw, err := Encode(r)
	if err != nil { t.Fatal(err) }
	if strings.Contains(string(raw), "\n") { t.Fatalf("Encode returned newline: %q", raw) }
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil { t.Fatal(err) }
	if got["schema"] != Schema { t.Fatalf("schema = %v", got["schema"]) }
	if got["started_at"] != "2026-12-19T09:00:00.123456789Z" { t.Fatalf("started_at = %v", got["started_at"]) }
	if got["output_tokens"] != nil || got["output_tokens_estimated"] != float64(14) {
		t.Fatalf("estimated token handling: %v %v", got["output_tokens"], got["output_tokens_estimated"])
	}
	for _, key := range []string{"exchange_id", "end_at", "response_headers_at", "headers_ms", "ttft_ms", "generation_ms", "total_ms", "chunks", "input_tokens", "output_tokens", "output_tokens_estimated", "gap_p50_ms", "gap_p95_ms", "gap_max_ms", "output_tps", "stop_reason"} {
		if _, ok := got[key]; !ok { t.Fatalf("missing key %q in %s", key, raw) }
	}
}
```

Also add tests asserting: zero `metrics.Record{}` still contains every DTO key with `started_at`/metric pointers `null` and string fields `""`; `Writer` writes two newline-terminated valid JSON objects with `Close(context.Background()) == nil`; an `errWriter{err: syscall.EPIPE}` writer closes `Done()`, `Err()` and `Close` both satisfy `errors.Is(err, syscall.EPIPE)`, and further `Enqueue` returns false; a blocking writer with timeout causes `Close` to return `context.DeadlineExceeded`; with queue size 1 and a blocked worker, the third `Enqueue` returns false promptly.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/jsonsink -v`
Expected: FAIL with `no non-test Go files` / undefined symbols.

- [ ] **Step 3: Implement `internal/jsonsink/sink.go`**

Define `Schema`, the unexported DTO with exact JSON keys from the spec (`schema`, `exchange_id`, `connection_id`, `stream_id`, `protocol`, `started_at`, `finished`, `provider`, `host`, `endpoint`, `method`, `model`, `pid`, `process`, `stream`, `has_reasoning`, `status`, `error`, `request_bytes`, `response_bytes`, `request_sent_at`, `response_headers_at`, `first_token_at`, `last_token_at`, `end_at`, `headers_ms`, `ttft_ms`, `generation_ms`, `total_ms`, `chunks`, `input_tokens`, `output_tokens`, `output_tokens_estimated`, `gap_p50_ms`, `gap_p95_ms`, `gap_max_ms`, `output_tps`, `stop_reason`), and `Encode`. Convert non-zero `time.Time` values with `t.UTC().Format(time.RFC3339Nano)` into `*string`; nil/zero values stay nil. Keep all DTO fields non-`omitempty` so absent values are explicit `null`.

Implement `Writer` with a buffered channel, a worker goroutine that encodes one record per `Write(append(data, '\n'))`, a mutex-guarded close flag to avoid send-on-closed-channel panics, a `Done` channel closed on terminal write error or cleanup, and `Close` that is idempotent, drains the queue, and returns the first write error or `ctx.Err()` if ctx ends first. On a write error, set the error once, close `Done`, and discard remaining queued records instead of writing again.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/jsonsink -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/jsonsink/sink.go internal/jsonsink/sink_test.go
git commit -m "add versioned JSONL request sink"
```

---

### Task 2: Langfuse event mapping

**Files:**
- Create: `internal/langfuse/events.go`
- Create: `internal/langfuse/events_test.go`

**Interfaces:**
- Consumes: `metrics.Record`.
- Produces:
  - `const TraceName = "aicapture inference"`, `DefaultModelName = "inference"`
  - `type IngestionEvent struct { ID, Type, Timestamp string; Body any }` with JSON tags `id`, `type`, `timestamp`, `body`
  - `type TraceBody struct { ID, Name, Timestamp string }` with tags `id`, `name`, `timestamp`
  - `type GenerationBody struct { ID, TraceID, Name, StartTime, CompletionStartTime, EndTime, Model, Level, StatusMessage string; Usage *Usage; Metadata map[string]any }` with tags `id`, `traceId`, `name`, `startTime`, `completionStartTime,omitempty`, `endTime,omitempty`, `model,omitempty`, `level`, `statusMessage,omitempty`, `usage,omitempty`, `metadata`
  - `type Usage struct { Input, Output *int64; Unit string }` with tags `input,omitempty`, `output,omitempty`, `unit`
  - `func TraceID(exchangeID string) string` (32 lowercase hex chars = first 16 bytes of SHA-256 of `"aicapture:trace:"+exchangeID`)
  - `func Events(r metrics.Record) []IngestionEvent` (always 2 events: `trace-create`, then `generation-create`)

- [ ] **Step 1: Write failing tests in `internal/langfuse/events_test.go`**

```go
package langfuse

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"aicapture/internal/metrics"
)

func f64(v float64) *float64 { return &v }
func i(v int) *int           { return &v }
func i64(v int64) *int64     { return &v }

func TestTraceIDDeterministic(t *testing.T) {
	a := TraceID("e1")
	if a != TraceID("e1") || a == TraceID("e2") { t.Fatal("trace ID must be deterministic per exchange") }
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(a) { t.Fatalf("bad trace id %q", a) }
}

func TestEventsStreamingMapping(t *testing.T) {
	started := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	sent := started.Add(5 * time.Millisecond)
	first := started.Add(300 * time.Millisecond)
	end := started.Add(700 * time.Millisecond)
	r := metrics.Record{
		ExchangeID: "e1", StartedAt: started, RequestSentAt: sent, FirstTokenAt: first,
		EndAt: end, Finished: true, Provider: "openai", Host: "api.openai.com",
		Endpoint: "/v1/chat/completions", Method: "POST", Protocol: "http/1.1",
		Model: "gpt-4o-mini", PID: 42, PName: "crush", Stream: true, Status: 200,
		RequestBytes: 50, ResponseBytes: 250, TTFTMS: f64(300), TotalMS: f64(700),
		Chunks: i(4), InputTokens: i64(10), OutputTokens: i64(3),
		StopReason: "stop",
	}
	events := Events(r)
	if len(events) != 2 || events[0].Type != "trace-create" || events[1].Type != "generation-create" {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Body.(TraceBody).Timestamp != "2026-12-19T10:00:00.005Z" { t.Fatalf("trace body = %+v", events[0].Body) }
	gen := events[1].Body.(GenerationBody)
	if gen.TraceID != TraceID("e1") || gen.StartTime != "2026-12-19T10:00:00.005Z" ||
		gen.CompletionStartTime != "2026-12-19T10:00:00.3Z" || gen.EndTime != "2026-12-19T10:00:00.7Z" {
		t.Fatalf("generation times = %+v", gen)
	}
	if gen.Level != "DEFAULT" || gen.Usage == nil || *gen.Usage.Input != 10 || *gen.Usage.Output != 3 || gen.Usage.Unit != "TOKENS" {
		t.Fatalf("level/usage = %+v", gen)
	}
	if gen.Metadata["stream"] != true || gen.Metadata["ttft_ms"] != 300.0 || gen.Metadata["process"] != "crush" {
		t.Fatalf("metadata = %v", gen.Metadata)
	}
}
```

Also add tests asserting: non-streaming records with a non-zero `FirstTokenAt` omit `completionStartTime`; `OutputTokensEstimated` never appears in `Usage` and is absent from `usage` JSON while present in metadata; `Status: 500`/non-empty `Error` yields `Level == "ERROR"` and `StatusMessage == Error`, including incomplete records; both token pointers nil omits `Usage`; zero `RequestSentAt` falls back to `StartedAt`; zero `EndAt` omits `endTime` and uses start for the generation event timestamp; empty model uses `DefaultModelName`; event IDs match UUID-format lowercase hex, are stable across calls, and differ between trace and generation.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/langfuse -v`
Expected: FAIL with undefined symbols.

- [ ] **Step 3: Implement `internal/langfuse/events.go`**

Use `crypto/sha256` and `encoding/hex` for IDs. `eventID(kind, exchangeID)` hashes `"aicapture:event:"+kind+":"+exchangeID`, takes the first 16 bytes, and formats them as `8-4-4-4-12` lowercase hex UUID. Format all timestamps with `UTC().Format(time.RFC3339Nano)`. Build metadata always containing `exchange_id`, `provider`, `host`, `endpoint`, `method`, `protocol`, `process`, `pid`, `stream`, `has_reasoning`, `status`, `stop_reason`, `request_bytes`, `response_bytes`; add optional keys only when their pointers are non-nil: `headers_ms`, `ttft_ms`, `generation_ms`, `total_ms`, `chunks`, `input_tokens`, `output_tokens`, `output_tokens_estimated`, `gap_p50_ms`, `gap_p95_ms`, `gap_max_ms`, `output_tps`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/langfuse -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/langfuse/events.go internal/langfuse/events_test.go
git commit -m "map request records to Langfuse ingestion events"
```

---

### Task 3: Langfuse ingestion client

**Files:**
- Create: `internal/langfuse/client.go`
- Create: `internal/langfuse/client_test.go`

**Interfaces:**
- Consumes: Task 2 `Events`, `IngestionEvent`, `metrics.Record`.
- Produces:
  - `type Config struct { Host, PublicKey, SecretKey string; BatchSize int; FlushInterval, RequestTimeout time.Duration; MaxRetries int; RetryBackoff time.Duration; QueueSize int; OnError func(error) }`
  - `func New(cfg Config) (*Client, error)` (validates host/public/secret, fills defaults 50/2s/10s/3/200ms/256, starts worker)
  - `func (c *Client) Enqueue(r metrics.Record) bool` (non-blocking; false + `OnError` when queue full or closed)
  - `func (c *Client) Close(ctx context.Context) error` (closes input, drains/flushes, waits for done or ctx cancellation)

- [ ] **Step 1: Write failing tests in `internal/langfuse/client_test.go`**

```go
func TestClientSendsBatchWithAuthAndRetriesIdempotently(t *testing.T) {
	var mu sync.Mutex
	var bodies [][]byte
	var paths []string
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		pub, sec, ok := r.BasicAuth()
		if !ok || pub != "pk" || sec != "sk" || r.Method != http.MethodPost {
			t.Fatalf("bad auth/method: %v %v %v", ok, pub, sec)
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, body)
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if attempts < 3 {
			http.Error(w, "retry", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
	}))
	defer srv.Close()
	var onErr []error
	c, err := New(Config{
		Host: srv.URL, PublicKey: "pk", SecretKey: "sk",
		BatchSize: 1, FlushInterval: time.Hour, MaxRetries: 3,
		RetryBackoff: time.Millisecond, QueueSize: 4,
		OnError: func(err error) { onErr = append(onErr, err) },
	})
	if err != nil { t.Fatal(err) }
	if !c.Enqueue(metrics.Record{ExchangeID: "e1", StartedAt: time.Now(), Finished: true}) {
		t.Fatal("enqueue failed")
	}
	if err := c.Close(context.Background()); err != nil { t.Fatal(err) }
	mu.Lock()
	defer mu.Unlock()
	if attempts != 3 || len(body) == 0 { t.Fatalf("attempts=%d bodies=%d", attempts, len(bodies)) }
	for _, body := range bodies {
		if !bytes.Equal(body, bodies[0]) { t.Fatalf("retry payload changed:\n%s\n%s", body, bodies[0]) }
	}
	var payload struct { Batch []IngestionEvent `json:"batch"` }
	if err := json.Unmarshal(bodies[0], &payload); err != nil || len(payload.Batch) != 2 {
		t.Fatalf("payload = %s err=%v", bodies[0], err)
	}
	if len(onErr) != 0 { t.Fatalf("unexpected OnError: %v", onErr) }
}
```

Also add tests asserting: `New` rejects missing/invalid host and missing keys; `Enqueue` batches up to `BatchSize` (e.g. 3 records with size 2 and long flush interval produces batches of 4 events then 2 events on Close); `FlushInterval` sends a partial batch before Close; `OnError` receives the error after `MaxRetries` attempts (e.g. max retries 2 = 3 requests) and `Close` still succeeds; queue-full behavior with a blocked handler makes `Enqueue` return false without blocking and invokes `OnError` with a message containing `queue full`; `Close` with an already-expired/short context returns a context error while a blocked request is in flight.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/langfuse -v`
Expected: FAIL with undefined `Client`/`Config`/`New`.

- [ ] **Step 3: Implement `internal/langfuse/client.go`**

Validate with `net/url`: trimmed host must parse, have scheme `http` or `https`, and a non-empty host; public/secret keys must be non-empty. Store `strings.TrimRight(host, "/")`. Create HTTP client with `RequestTimeout`. Worker collects records from `queue` up to `BatchSize`, flushing when full or when `FlushInterval` elapses after the first record; on close drain remaining records. Marshal `struct { Batch []IngestionEvent `json:"batch"` }` with `Events(r)` expanded per record. POST `<host>/api/public/ingestion` with `SetBasicAuth`, `Content-Type: application/json`; accept 200-299; retry up to `MaxRetries` with `RetryBackoff << attempt` (cap at 2s), sleeping with context awareness; after retries call `OnError(fmt.Errorf("langfuse export: %w", err))`. Use non-blocking send in `Enqueue`; on full queue call `OnError(fmt.Errorf("langfuse queue full"))` and return false. `Close` closes the queue once and waits for worker completion or `ctx.Done()`, cancelling in-flight requests on timeout and returning `ctx.Err()`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/langfuse -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/langfuse/client.go internal/langfuse/client_test.go
git commit -m "add batched retrying Langfuse ingestion client"
```

---

### Task 4: Config and doctor sink support

**Files:**
- Modify: `internal/config/config.go`
- Modify: `internal/config/config_test.go`
- Modify: `internal/cli/doctor.go`
- Modify: `internal/cli/doctor_test.go`

**Interfaces:**
- Consumes: existing config/doctor patterns.
- Produces:
  - `const SinkSQLite = "sqlite"`, `SinkLangfuse = "langfuse"`, `SinkJSON = "json"`
  - `Config` gains `Sink` with TOML tag `sink` and `Langfuse` with TOML tag `langfuse`
  - `type Langfuse struct { Host string }` with TOML tag `host`
  - `type LangfuseSettings struct { Host, PublicKey, SecretKey string }`
  - `func ResolveLangfuse(flagHost string, cfg Config, getenv func(string) string) (LangfuseSettings, error)`
  - `DoctorEnv` adds `Getenv func(string) string` and `LangfuseHost string`
  - `RunChecks` switches storage checks by effective sink (`sqlite` -> `db_dir`; `langfuse` -> required `langfuse` check; `json` -> required `sink` OK check, no `db_dir`)

- [ ] **Step 1: Write failing config tests in `internal/config/config_test.go`**

Add:
```go
func TestSinkConfigAndValidation(t *testing.T) {
	if Defaults().Sink != SinkSQLite { t.Fatalf("default sink = %q", Defaults().Sink) }
	c, err := Load(writeTemp(t, "sink = \"json\"\n[langfuse]\nhost = \"https://langfuse.example\"\n"))
	if err != nil { t.Fatal(err) }
	if c.Sink != SinkJSON || c.Langfuse.Host != "https://langfuse.example" { t.Fatalf("loaded = %+v", c) }
	if _, err := Load(writeTemp(t, "sink = \"bogus\"\n")); err == nil || !strings.Contains(err.Error(), "sink") {
		t.Fatalf("unknown sink error = %v", err)
	}
	c = Config{}
	c.ApplyDefaults()
	if c.Sink != SinkSQLite { t.Fatalf("ApplyDefaults sink = %q", c.Sink) }
}

func TestResolveLangfuse(t *testing.T) {
	cfg := Config{Langfuse: Langfuse{Host: "https://from-config"}}
	env := func(k string) string {
		return map[string]string{"LANGFUSE_HOST": "https://from-env/", "LANGFUSE_PUBLIC_KEY": "pk", "LANGFUSE_SECRET_KEY": "sk"}[k]
	}
	s, err := ResolveLangfuse("https://from-flag", cfg, env)
	if err != nil || s.Host != "https://from-flag" || s.PublicKey != "pk" || s.SecretKey != "sk" { t.Fatalf("settings = %+v err=%v", s, err) }
	s, err = ResolveLangfuse("", cfg, env)
	if err != nil || s.Host != "https://from-env" { t.Fatalf("env precedence = %+v err=%v", s, err) }
	noKeys := func(k string) string { if k == "LANGFUSE_HOST" { return "https://x" }; return "" }
	if _, err := ResolveLangfuse("", Config{}, noKeys); err == nil || !strings.Contains(err.Error(), "LANGFUSE_PUBLIC_KEY") { t.Fatalf("missing key error = %v", err) }
	if _, err := ResolveLangfuse("ftp://bad", cfg, env); err == nil { t.Fatal("non-http host must fail") }
}
```

- [ ] **Step 2: Write failing doctor tests in `internal/cli/doctor_test.go`**

Add tests using `config.Defaults()`, setting `cfg.Sink`, `DoctorEnv{UID:0, CapEff:^uint64(0), Stat:os.Stat, CheckEcap:..., Getenv:...}`: `SinkJSON` has no `db_dir` result and produces a successful required `sink` result; `SinkLangfuse` with `LANGFUSE_HOST=https://langfuse.example`, `LANGFUSE_PUBLIC_KEY=pk-secret`, `LANGFUSE_SECRET_KEY=sk-secret` yields required OK `langfuse` check whose detail contains the host and does not contain `pk-secret` or `sk-secret`, and no `db_dir`; `SinkLangfuse` with missing credentials yields required failing `langfuse` check mentioning `LANGFUSE_PUBLIC_KEY`; `cfg.Sink = SinkSQLite` still yields `db_dir`.

- [ ] **Step 3: Run tests to verify they fail**

Run: `go test ./internal/config ./internal/cli -run 'TestSinkConfig|TestResolveLangfuse|TestDoctor|TestRunChecks' -v`
Expected: FAIL with undefined sink constants/fields/functions.

- [ ] **Step 4: Implement config changes**

Add constants, fields, defaults (`ApplyDefaults` sets empty `Sink` to `SinkSQLite`), and `Validate` rejecting any non-empty sink outside the three constants. Implement `ResolveLangfuse`: trim host from `flagHost`, then `getenv("LANGFUSE_HOST")`, then `cfg.Langfuse.Host`; trim trailing `/`; require non-empty host, parse URL, require scheme `http`/`https` and non-empty hostname; require `LANGFUSE_PUBLIC_KEY` and `LANGFUSE_SECRET_KEY` non-empty. Error strings must mention `langfuse host`, `LANGFUSE_PUBLIC_KEY`, or `LANGFUSE_SECRET_KEY` as appropriate.

- [ ] **Step 5: Implement doctor changes**

`DoctorEnv.Getenv` defaults to `os.Getenv` when nil. Replace the unconditional `db_dir` block with a switch on effective sink: `sqlite` runs existing `db_dir` logic; `langfuse` resolves with `config.ResolveLangfuse(env.LangfuseHost, cfg, getenv)` and appends `CheckResult{Name:"langfuse", Required:true, OK:..., Detail:...}` (OK detail includes host and `"credentials configured"`; never include key values); `json` appends `CheckResult{Name:"sink", Required:true, OK:true, Detail:"json output to stdout (no storage)"}`. `RunChecks` should call `cfg.Validate()` as today and handle empty sink as `SinkSQLite`.

- [ ] **Step 6: Run tests to verify they pass**

Run: `go test ./internal/config ./internal/cli -run 'TestSinkConfig|TestResolveLangfuse|TestDoctor|TestRunChecks' -v`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/config/config.go internal/config/config_test.go internal/cli/doctor.go internal/cli/doctor_test.go
git commit -m "add sink configuration and doctor checks"
```

---

### Task 5: `capture` command replacing `watch`

**Files:**
- Modify: `internal/cli/cli.go`
- Create: `internal/cli/capture.go`
- Delete: `internal/cli/watch.go`
- Rename/update: `internal/cli/watch_test.go` -> `internal/cli/capture_test.go`
- Modify: `internal/cli/cli_test.go`
- Modify: `internal/cli/doctor.go` only if needed for compile (Task 4 already changed)

**Interfaces:**
- Consumes: config sinks/Task 4, jsonsink/Task 1, langfuse/Task 3, existing `pipeline`, `probes`, `store`, `SupervisorRunner`.
- Produces:
  - `type captureSink interface { Emit(metrics.Record); Done() <-chan struct{}; Close(context.Context) error }`
  - `func newLineSink(out io.Writer) captureSink`
  - `func newJSONSink(out, warn io.Writer) captureSink`
  - `func newLangfuseSink(settings config.LangfuseSettings, st *store.Store, stderr io.Writer) (captureSink, error)`
  - `type discardSink struct{}` (for live TUI)
  - `func runCaptureLoop(ctx context.Context, cfg config.Config, st *store.Store, sup SupervisorRunner, sink captureSink, stderr io.Writer) error`
  - `func runCapture(ctx context.Context, cfg config.Config, st *store.Store, sink captureSink, stderr io.Writer) error` (supervisor setup, calls `runCaptureLoop`)
  - `func runCaptureCmd(args []string, stdout, stderr io.Writer) int`
  - Remove `runWatch`/`runWatchCmd`; usage becomes `usage: aicapture <capture|report|doctor|tui|version> [flags]`

- [ ] **Step 1: Rewrite/extend CLI tests to fail**

- Rename `watch_test.go` to `capture_test.go`; update `TestRunWatchWritesRows` to `TestRunCaptureLoopWritesRows` calling `runCaptureLoop(ctx, config.Defaults(), st, fake, newLineSink(&out), io.Discard)`. Keep line formatting tests and fatal supervisor propagation.
- Change `TestWatchCommandFailsWithDoctorHint` to `TestCaptureCommandFailsWithDoctorHint` running `Run([]string{"capture", "--config", cfgPath, "--db", dbPath}, ...)` and asserting exit 1 plus `"exited during startup"` and `"aicapture doctor"`.
- Add `TestCaptureSinkValidation` covering:
  - `Run([]string{"capture", "--sink", "bogus"}, ...)` -> exit 1, stderr contains `sink`.
  - `watch` subcommand -> exit 2 and usage contains `capture` (not `watch`).
  - `capture --sink json --db <tempfile>` -> exit 1, stderr contains `--db`, and file does not exist.
  - `capture --sink langfuse --config <cfg with db_path=<tempfile>>` with `LANGFUSE_*` emptied -> exit 1, stderr mentions host or `LANGFUSE_PUBLIC_KEY`, no DB file created.
  - `--sink json` overrides a config `sink = "sqlite"` when combined with `--db` (still rejects `--db`).
- Add `TestCaptureLoopJSONSink`: fake supervisor emits one HTTP/1.1 request/response exchange; run `runCaptureLoop` with `newJSONSink(&stdout, &stderr)`; assert stdout has one valid JSON line with `schema == "aicapture.request.v1"`, and no diagnostics are mixed into stdout.
- Add `TestCaptureLoopLangfuseSink`: httptest server captures ingestion batch; build `newLangfuseSink(config.LangfuseSettings{Host: srv.URL, PublicKey: "pk", SecretKey: "sk"}, st, &stderr)`, run loop with fake supervisor emitting a finished exchange, close sink with `context.Background()`, assert server received a `batch` with trace/generation events and stderr has no failure.
- Add `TestDoctorLangfuseHostFlag` ensuring `doctor --langfuse-host` is accepted/forwarded without printing keys.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/cli -run 'TestRunCapture|TestCapture|TestDoctorLangfuseHostFlag' -v`
Expected: FAIL with undefined `runCaptureLoop`/`newJSONSink` and `watch` command behavior.

- [ ] **Step 3: Implement `internal/cli/capture.go` and CLI wiring**

Move the existing `runWatch` loop into `runCaptureLoop(ctx, cfg, st, sup, sink, stderr)`; replace `fmt.Fprintln(out, FormatRequestLine(r))` with `sink.Emit(r)`; print verbose/ops/heartbeat/prune diagnostics to `stderr`. In the loop select, also watch `sink.Done()`; when it closes, drain and return nil. `runCapture` keeps supervisor creation and connects `eCapture` warnings/verbose/reset-connection diagnostics to `stderr`, calling `runCaptureLoop` with the passed sink. Update live TUI in `runTUICmd` to call `runCapture(ctx, cfg, st, discardSink{}, io.Discard)`.

Implement `runCaptureCmd` flags (`--config`, `--db`, `--sink`, `--langfuse-host`, `--foreground`, `--verbose`/`-v`, `--reset-connections`): load config via `resolveConfig`, apply flag overrides, validate `cfg.Validate()`, reject explicit `--db` with non-sqlite sink, resolve Langfuse settings via `config.ResolveLangfuse` for langfuse, select `":memory:"` store for non-sqlite else `dbPath`, open store, build sink, ignore `SIGPIPE` for JSON, run capture under signal context, then close sink with a 5s timeout. Treat `errors.Is(closeErr, syscall.EPIPE)` as success; print other errors to stderr and return 1. Update `runDoctorCmd` to accept `--langfuse-host` and populate `DoctorEnv.LangfuseHost` and `Getenv: os.Getenv`. Update usage and dispatch (`capture` added, `watch` removed).

- [ ] **Step 4: Run tests to verify they pass**

Run: `gofmt -w internal/cli/capture.go internal/cli/cli.go internal/cli/capture_test.go internal/cli/cli_test.go internal/cli/doctor.go && go test ./internal/cli -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cli/cli.go internal/cli/capture.go internal/cli/watch.go internal/cli/capture_test.go internal/cli/watch_test.go internal/cli/cli_test.go internal/cli/doctor.go
git commit -m "replace watch with capture sink command"
```

---

### Task 6: Documentation and service packaging

**Files:**
- Modify: `README.md`
- Modify: `examples/aicapture.service`
- Modify: `docs/ROADMAP.md`

- [ ] **Step 1: Update docs and service**

Replace `aicapture watch` with `aicapture capture` throughout README and examples; update systemd `ExecStart` to `aicapture capture --config /etc/aicapture/config.toml --db /var/lib/aicapture/aicapture.db`. Add a `capture` flags section documenting `--sink sqlite|langfuse|json`, config `sink` + `[langfuse] host`, `LANGFUSE_PUBLIC_KEY`/`LANGFUSE_SECRET_KEY`/`LANGFUSE_HOST`, JSONL schema `aicapture.request.v1` (one JSON object per line, stdout only, diagnostics stderr), and that `report`/`tui --attach` remain SQLite-only while live `tui` stays in-memory. Update doctor docs for per-sink checks. Add out-of-scope futures to `docs/ROADMAP.md`: multi-sink fan-out, durable Langfuse outbox, `export-langfuse` backfill, `traceparent` correlation.

- [ ] **Step 2: Verify docs and full test suite**

Run:
```bash
grep -R "aicapture watch" -n README.md examples docs || true
gofmt -l .
go vet ./...
go test ./... -count=1
go build ./cmd/aicapture
rm -f aicapture
```
Expected: grep prints no `aicapture watch` command references; gofmt prints nothing; vet/tests/build pass.

- [ ] **Step 3: Commit**

```bash
git add README.md examples/aicapture.service docs/ROADMAP.md
git commit -m "document capture sinks and update service example"
```

---

## Self-Review

- Spec coverage: CLI removal/addition (Task 5), config/sink precedence/fail-fast (Tasks 4-5), SQLite behavior (Task 5), JSON schema/writer/EPIPE (Tasks 1, 5), Langfuse mapping/client/ops (Tasks 2, 3, 5), doctor per sink (Task 4), docs/service (Task 6), out-of-scope futures (Task 6).
- Type consistency: `metrics.Record` field names are used verbatim; JSON keys match the spec; `config.LangfuseSettings` is shared by CLI/doctor; `captureSink` methods are consistent across all three sink implementations.
- Review Focus: all five uncovered failure modes have explicit tests in the owning tasks (EPIPE Task 1/5, non-blocking Langfuse Task 3/5, estimated/non-stream mapping Task 2, fail-fast config Task 4/5, null/omitted timestamps Task 1/2).
