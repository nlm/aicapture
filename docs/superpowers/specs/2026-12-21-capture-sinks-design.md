# aicapture capture sinks design

Date: 2026-12-21

## Intent

Replace the `watch` command with a primary `capture` command that feeds completed
inference records to a selectable sink:

- `sqlite` (default): preserve the current SQLite history and compact request lines.
- `langfuse`: export trace/generation events to a Langfuse ingestion endpoint.
- `json`: emit one versioned JSON object per completed request to stdout.

The capture engine, probes, HTTP parsing, metrics, and flow tracking remain
unchanged. `report` and `tui --attach` continue to read SQLite only; live `tui`
continues to use its own in-memory SQLite view.

## CLI and configuration

- Command: `aicapture capture [flags]`. Remove `watch` entirely; it is not kept as
  an alias. Usage text lists `capture`.
- Flags:
  - `--config`, `--db`, `--foreground`, `--verbose`/`-v`, `--reset-connections`
    as today.
  - `--sink sqlite|langfuse|json` overrides `sink` from config.
  - `--langfuse-host` overrides the Langfuse host for the `langfuse` sink.
- Config additions:
  ```toml
  sink = "sqlite" # sqlite | langfuse | json

  [langfuse]
  host = "https://cloud.langfuse.com"
  ```
- Sink selection precedence: `--sink` flag, then config `sink`, then default
  `sqlite`.
- Langfuse host precedence: `--langfuse-host`, then `LANGFUSE_HOST`, then
  `[langfuse].host`. Credentials come from `LANGFUSE_PUBLIC_KEY` and
  `LANGFUSE_SECRET_KEY`. Missing host/credentials or an invalid http(s) host is
  a startup error.
- Fail fast rules:
  - Unknown sink values are rejected by config validation.
  - Explicit `--db` is rejected unless the sink is `sqlite`.
  - Non-sqlite sinks use an in-memory SQLite store (`":memory:"`) internally so
    external flow tracking and ops remain available without creating a DB file.
- Diagnostics (warnings, verbose probe logs, ops lines, errors) go to stderr.
  Sink output goes to stdout: request lines for `sqlite`, JSONL for `json`, and
  nothing for `langfuse`.

## SQLite sink

Identical to the current `watch` persistence path: `store.Open(dbPath)`, upsert
each request, store ops, print `FormatRequestLine(r)` to stdout, and retain the
existing heartbeat/prune/sweep loop.

## JSON sink

- One compact JSON object per finished request, one per line, flushed per record.
- Uses a bounded asynchronous writer (queue size 256). `OnRecord` never blocks on
  stdout; drops are reported on stderr. `EPIPE` (for example piping into `head`)
  stops the writer and lets capture exit cleanly. `SIGPIPE` is ignored in the
  capture process so the writer receives the error instead of terminating.
- Contract: schema `aicapture.request.v1`; snake_case keys; all keys always
  present; timestamps are UTC RFC3339Nano strings; absent timestamps, pointer
  metrics, and unavailable token counts are JSON `null`; strings are never null.
- Fields:
  `schema`, `exchange_id`, `connection_id`, `stream_id`, `protocol`,
  `started_at`, `finished`, `provider`, `host`, `endpoint`, `method`, `model`,
  `pid`, `process`, `stream`, `has_reasoning`, `status`, `error`,
  `request_bytes`, `response_bytes`, `request_sent_at`, `response_headers_at`,
  `first_token_at`, `last_token_at`, `end_at`, `headers_ms`, `ttft_ms`,
  `generation_ms`, `total_ms`, `chunks`, `input_tokens`, `output_tokens`,
  `output_tokens_estimated`, `gap_p50_ms`, `gap_p95_ms`, `gap_max_ms`,
  `output_tps`, `stop_reason`.
- `output_tokens_estimated` is emitted separately and never substituted for
  `output_tokens`.

## Langfuse sink

- New `internal/langfuse` package with a mapping from `metrics.Record` to two
  ingestion events per record:
  - `trace-create` with deterministic trace ID (`TraceID(exchangeID)` = first
    16 bytes of SHA-256(`"aicapture:trace:" + exchangeID`) as 32 lowercase hex),
    name `aicapture inference`, timestamp = start time.
  - `generation-create` with deterministic event IDs, trace ID, model name
    (fallback `inference`), startTime (`RequestSentAt` fallback `StartedAt`),
    completionStartTime (`FirstTokenAt`, only for streaming), endTime (`EndAt`,
    omitted when zero), level (`ERROR` when status >= 400 or error non-empty,
    else `DEFAULT`), `statusMessage = Record.Error`, usage from real
    `InputTokens`/`OutputTokens` only (`unit: "TOKENS"`; omit usage when both
    nil; never use estimated output tokens), and metadata for provider, host,
    endpoint, method, protocol, process, pid, stream, reasoning, status,
    bytes, stop reason, timings, chunks, real and estimated tokens, gaps, tps.
  - No request/response bodies, prompts, headers, or API keys are sent.
  - Error, timeout, and incomplete finalized records are included.
- HTTP client:
  - `POST <host>/api/public/ingestion` with HTTP Basic auth
    (`LANGFUSE_PUBLIC_KEY`:`LANGFUSE_SECRET_KEY`) and JSON body
    `{"batch":[...]}`. Event IDs are deterministic so retries are idempotent.
  - Bounded non-blocking queue (256 records). Batch size 50 records, flush
    interval 2s, request timeout 10s, max retries 3 with exponential backoff
    (200ms base), all overridable in `langfuse.Config` for tests.
  - Successful status is any 2xx. Failed batches are retried with the identical
    payload, then reported to the CLI error callback.
  - Graceful shutdown drains the queue and flushes within a timeout (5s from CLI).
- CLI wiring records failures as ops events with `probe=langfuse`,
  `code=langfuse_export_error`, and logs the error to stderr.

## Doctor

- `sqlite`: keep the current `db_dir` check.
- `langfuse`: report a required `langfuse` check validating host and credentials;
  never print key values; skip `db_dir`.
- `json`: no storage check; report sink validity.

## Rejected alternatives

- Keeping `watch` as an alias: user explicitly allowed breaking compatibility
  and asked to remove `watch`.
- Separate `export-langfuse` SQLite poller/daemon: `capture` already receives
  every finalized record through `OnRecord`, so polling adds cursors,
  duplicate-writer risks, and extra process management.
- Naming the stdout sink `stdout`: renamed to `json` at user request.
- Synchronous Langfuse HTTP calls or synchronous stdout writes from `OnRecord`:
  would block capture and risk losing live observations during slow network or
  downstream pipes.

## Out of scope

- Multi-sink fan-out (`--sinks a,b`).
- Durable disk outbox for Langfuse outages.
- `export-langfuse` backfill command.
- `traceparent` correlation or other distributed tracing propagation.
