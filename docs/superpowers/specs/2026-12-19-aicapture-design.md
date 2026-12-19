# aicapture design

Date: 2026-12-19

## Intent and why

A Linux-local tool that observes HTTPS calls made by AI agents (Crush, Claude Code,
and other OpenAI-compatible clients) to remote inference APIs and records
performance data about those APIs: latency, time to first token, streaming pace,
token usage, errors, and request identity (provider, model, endpoint, process).

The operator wants to answer questions like "is this provider slower today than
last week", "which model endpoints have high TTFT", and "how fast does this agent
actually stream", without modifying the agent and without standing in the request
path. The tool is purely observational: if it is stopped or crashes, the agent's
traffic is unaffected.

Success looks like: run `aicapture watch` as a privileged service (or terminal
session) on the same machine as the agent; the agent keeps its normal
configuration; `aicapture tui` gives a live dashboard of recent requests and
per-provider/model latency and throughput, `aicapture report` gives scriptable
tables, and both read the same SQLite history over time.

## Goals

- Transparent capture: no proxy, no CA certificate, no base-URL changes, no
  environment variables in the agent. Capture fails harmless if unavailable.
- Observe plaintext HTTP request/response metadata and streaming chunk timing for
  connections made by processes on this machine, using eCapture as the capture
  engine (`ecapture` binary, spawned as a subprocess).
- Recognize OpenAI-compatible HTTP APIs (`/v1/chat/completions`,
  `/v1/completions`, `/v1/responses`, and similar POST endpoints whose JSON body
  carries `model`) and Anthropic Messages (`/v1/messages`, used by Claude Code).
  Handle both `stream: true` SSE responses and non-streaming JSON responses.
- Record per-request metrics: provider host, endpoint path, model, process
  (pid/comm), HTTP status, request/response byte counts, time to response headers,
  TTFT, generation duration, total duration, SSE chunk count, token counts when
  reported by the API (`usage`) or approximate counts otherwise, inter-chunk gap
  percentiles, stream errors/aborts.
- Support HTTP/1.1 and HTTP/2 over TCP (the transports used by Node/Bun, Python,
  and Go agents). Decode chunked transfer encoding and TLS-decrypted stream
  chunks.
- Local persistent storage, an interactive terminal dashboard (`aicapture tui`)
  for live monitoring and history exploration, and a reporting CLI
  (`aicapture report`, table and `--json`) for scripts.
- Diagnostic command (`aicapture doctor`) that checks privileges, eCapture binary
  version, probe compatibility (TLS library / Go binary symbol resolution), and
  capture interface.

## Non-goals

- Being in the data path. No local proxy, no MITM CA, no DNS interception.
- Modifying, blocking, or replaying traffic.
- Storing prompt or response bodies by default. Request/response content is not
  persisted; only metadata and timings (headers are parsed and discarded).
- Web dashboard or alerting in v1 (a later consumer of the same SQLite store is
  fine).
- HTTP/3 / QUIC capture in v1. If a client negotiates HTTP/3, its requests are
  recorded as "unparsed transport" counters, not full metrics.
- Cross-machine aggregation, multi-user server operation, Windows/macOS.

## Anti-goals

- Anything requiring the agent to be reconfigured or restarted to point at a
  proxy.
- Storing Authorization headers, API keys, or prompt content.
- Fragile parsing of eCapture's human-readable output across arbitrary versions;
  pin a tested eCapture version and fail loudly on mismatch.

## Constraints and findings from eCapture

Analyzed from `github.com/gojue/ecapture` (v2 module, current master, Dec 2026) and
its `github.com/gojue/ecapture_decryptor v1.4.7` dependency:

- eCapture's core (`internal/probe`, `internal/config`, `internal/output`, etc.) is
  Go `internal/` and cannot be imported from another module. `pkg/` only has
  event_processor/proc/upgrade/util. The decryptor engine is a separate module with
  a restrictive (non-Apache) license. Therefore aicapture consumes eCapture as a
  spawned CLI, not as a linked library. No eCapture or decryptor code is copied
  into aicapture.
- Capture modes:
  - Hook text source (`ecapture tls --model text --text-source hook`) uprobes TLS
    functions and prints raw plaintext per SSL_read/SSL_write. No HTTP/SSE parsing,
    and text timestamps are millisecond precision. No pcap/TC or `CAP_NET_ADMIN`
    needed beyond BPF capabilities.
  - pcapng text source (`--text-source pcapng`, the default for text mode) combines
    TLS keylog uprobes with TC packet capture on an interface and decrypts in
    userspace via the decryptor SDK. Needs root or `CAP_BPF`, `CAP_PERFMON`,
    `CAP_SYS_PTRACE`, `CAP_NET_ADMIN` (kernel >= 5.8; 5.2+ for pid/cgroup filters).
    Text decode options (`--text-http-events`, `--text-raw`) work only in this mode.
- Structured HTTP mode (`--text-http-events`) emits `kind=headers`, `body_chunk`,
  `sse`, `trailers`, `end`, `grpc_message`, `http_error` events, with request
  `method`/`url`/`host`. However, in decryptor v1.4.7 every body chunk and SSE
  event of a message is stamped with the message's header-arrival time (`b.at` is
  never updated per packet). That makes TTFT and inter-chunk timing impossible with
  this mode. This is the key reason not to use it.
- Raw mode (`--text-raw`) emits `kind=stream_chunk` per TLS plaintext chunk, with
  offset, direction, connection id, pid/pname, and the packet-capture timestamp
  (nanosecond-formatted in the text header) updated per packet. Raw mode and
  HTTP-events mode are mutually exclusive.
- Console text output format for pcapng text records:
  `[log_type=event capture_format=text module=tls] [<ns-timestamp>] <proto>
  <direction> <src>:<port> -> <dst>:<port> pid=<pid> pname="<name>"
  connection="<id>" kind=<kind> offset=<n> length=<n> encoding=hex [stream=<id>]
  metadata=<json>` followed by the hex payload. JSONL via `--output` wraps the same
  payload in protobuf LogEntry JSON but its envelope timestamp is only seconds, so
  the embedded text header is the timing source either way.
- Probes are per TLS stack: `ecapture tls` covers OpenSSL/BoringSSL (Node, Bun,
  Python ssl, curl, etc.); `ecapture gotls` covers Go's crypto/tls and requires
  `--elfpath` pointing at the specific Go binary (e.g. the `crush` binary);
  `ecapture gnutls` covers GnuTLS. A single invocation runs one module, so the
  daemon manages multiple probe processes (e.g. one `tls` probe plus one `gotls`
  probe per configured Go binary). The NSPR/NSS probe is excluded from v1 because
  it is hook-only and does not emit the raw pcapng text stream aicapture parses.
- Statically linked or stripped TLS implementations may not expose hookable symbols;
  this is detected per probe and reported by `aicapture doctor`.
- TCP/OS buffering coalesces multiple SSE events into one TLS record/packet, so
  events in the same chunk share a timestamp. Inter-event timing is therefore
  chunk-arrival timing; it is a lower bound on inter-token generation time.

## Approaches considered

1. Local forwarding proxy / MITM (agent pointed at localhost). Simplest and most
   accurate parsing, but sits in the data path and requires client config.
   Rejected by the operator.
2. eCapture as subprocess with `--text-http-events`. Least parsing work, but
   timestamps of all SSE events equal response-header time, so TTFT and streaming
   pace cannot be measured. Rejected.
3. Fork/vendor eCapture internals into aicapture and link the decryptor SDK
   directly. Best data access, but requires carrying eBPF build/cgo, maintaining a
   fork, and linking a restrictively licensed SDK. Rejected.
4. **Chosen:** eCapture as subprocess in pcapng + `--text-raw` mode, with aicapture
   reassembling HTTP/1.1 and HTTP/2 streams and parsing SSE itself. Per-chunk
   timestamps are accurate, no data-path involvement, no code copied from eCapture.

## Design

Language and stack: Go (single static binary), SQLite via a pure-Go driver
(`modernc.org/sqlite`) for queryable history, `golang.org/x/net/http2/hpack` for
HTTP/2 header decoding, and Bubble Tea + lipgloss/bubbles for the TUI. No CGO.

### Components

1. **Probe supervisor** (`internal/probes`)
   - Reads config of capture targets: `tls` (OpenSSL/BoringSSL, one process, covers
     all dynamically linked processes using libssl), `gotls` per configured Go
     binary path, optional `gnutls`.
   - Spawns one `ecapture <module> --model text --text-source pcapng --text-raw
     --output stdout ...` process per target. Passes `-i <iface>` when configured,
     BPF filter (default `tcp port 443` plus configured ports), and optional
     `--pid`/`--cgroup_path` scoping. On startup verifies `ecapture --version`
     matches the tested range; mismatch is a warning in `watch`, error in `doctor`.
   - Startup policy: the `tls` (OpenSSL/BoringSSL) probe is core and required; its
     failure to start is fatal to `watch` with a doctor-style explanation. Optional
     configured probes (`gotls`, `gnutls`) that are absent, missing symbols,
     or otherwise unhookable are skipped with a warning and an ops event; `doctor`
     reports the reason. Configured `gotls` binary paths are re-stat'ed every 10s;
     if inode, size, or mtime changes (agent upgraded), that probe is restarted
     against the new binary and an ops event is recorded.
   - Restarts dead probes with backoff; surfaces probe stderr logs as operational
     events; never blocks or influences agent traffic.

2. **Record adapter** (`internal/ecapture`)
   - Parses the console stream: header line (timestamp, connection id, direction,
     pid, pname, kind, offset, metadata JSON) plus hex payload lines.
   - Emits typed `ChunkEvent{Time, ConnectionID, Direction, Offset, PID, PName,
     Kind, Data, Metadata}`. Unknown kinds/lines are skipped and counted, not
     fatal.

3. **Protocol reassembly** (`internal/httpstream`)
   - Per connection (and per HTTP/2 stream), ordered by offset, using direction and
     offset from eCapture. Handles interleaving and out-of-order line arrival
     within a connection.
   - HTTP/1.1: request line, headers, Content-Length and chunked request/response
     bodies, keep-alive multiple requests per connection, `text/event-stream`
     responses and SSE framing (CR/LF line endings, `data:`/`event:`/`id:` fields,
     multi-line data, `[DONE]`).
   - HTTP/2: connection preface, SETTINGS/ACK, HPACK header block decode
     (CONTINUATION, dynamic table), HEADERS/END_HEADERS/END_STREAM, DATA frames
     with padding, RST_STREAM/GOAWAY, per-stream request/response assembly,
     trailers. Streams carry `:method`, `:path`, `:authority` in place of the
     HTTP/1.1 request line/Host.
   - HTTP/3/QUIC and any unrecognised stream are counted as unparsed, not stored
     as requests.

4. **API extraction and metrics** (`internal/metrics`)
   - Identifies inference calls: POST request whose path matches configured or
     default patterns (`/v1/chat/completions`, `/v1/completions`, `/v1/responses`,
     `/v1/messages`, or any POST JSON body with a `model` string when
     `detect_any_model_json` is enabled), host not excluded.
   - Request side: parse JSON body as it streams in to extract `model`, `stream`,
     `max_tokens`/`max_completion_tokens`; discard the body after extraction.
   - Response side:
     - OpenAI SSE: `choices[].delta` with `content`, `reasoning_content`,
       `reasoning`, `tool_calls`; `usage` in final chunk or non-streaming body;
       top-level `error` objects; `[DONE]`.
     - Anthropic SSE: `message_start` (`message.model`, `usage.input_tokens`),
       `content_block_delta` (`delta.text`, `thinking`, `partial_json`),
       `message_delta` (`usage.output_tokens`, stop_reason), `error` events.
     - Non-streaming JSON responses: `usage`, `choices`/`content`, error body.
   - Content-bearing event (the unit for first/last token, chunk count, gaps):
     a streaming event that carries generated output incrementally. OpenAI: an SSE
     event whose `choices[].delta` has non-empty `content`, `reasoning_content`,
     `reasoning`, `tool_calls`, or `function_call`. Anthropic: `content_block_delta`
     with `text`, `thinking`, or `input_json_delta`. Reasoning/thinking deltas count
     as content-bearing; rows with any reasoning delta also set `has_reasoning` so
     reports can separate them. Not content-bearing: role-only deltas, usage-only
     final chunks, `[DONE]`, pings, `message_start`/`message_stop`,
     `content_block_start`/`content_block_stop`, `message_delta` (stop_reason and
     usage only).
   - Definitions (all times from chunk arrival timestamps):
     - `t_request_sent`: timestamp of last request chunk.
     - `t_response_headers`: timestamp of response header completion.
     - Streaming: `t_first_token` = timestamp of first content-bearing event,
       `t_last_token` = timestamp of last content-bearing event; `t_end` = stream
       completion (`[DONE]`/`message_stop`), body completion, or connection close.
     - Non-streaming: `t_first_token`, `t_last_token`, `ttft_ms`, `generation_ms`,
       `chunks`, gap percentiles, and `output_tps` are NULL (any content arrives as
       one body, so streaming pace is undefined); `t_end` = body completion;
       `total_ms = t_end - t_request_sent`; tokens come from `usage` when present,
       else parsed from content; `stream = false`.
     - `ttft_ms = t_first_token - t_request_sent`; also store
       `headers_ms = t_response_headers - t_request_sent`.
     - `generation_ms = t_last_token - t_first_token`; `total_ms = t_end -
       t_request_sent`.
     - `chunks` = content-bearing event count; `input_tokens`/`output_tokens` from
       reported `usage` when present (nullable), else `output_tokens_estimated`
       from content delta characters/4 stated clearly as an estimate.
     - `gap_p50_ms`, `gap_p95_ms`, `gap_max_ms` between consecutive content
       timestamps.
     - `output_tps = output_tokens / (generation_ms/1000)` when tokens and positive
       duration are known (streaming only).
     - `status` HTTP status; `error` text for HTTP >= 400, JSON error object, SSE
       error event, RST/abort, or incomplete stream at connection close.
     - Report convention: TTFT, gap, and TPS percentiles are computed only over
       streaming rows; streaming and non-streaming rows are always grouped
       separately (split on `stream`).
   - Provider attribution: `host` from Host/`:authority` (or SNI/domain metadata
     from eCapture when present); map to provider name via config
     (`api.openai.com` = openai, etc.), default to the host itself. Store host
     always, provider label additionally.
   - Process attribution: pid + process name from eCapture chunk events. Store
     both; filter by configured pid/comm patterns if scoping is wanted.

5. **Store** (`internal/store`)
   - Deployment and paths (primary mode: root-owned daemon, either a systemd unit
     running as root or `sudo aicapture watch`). Root-mode defaults: config
     `/etc/aicapture/config.toml`, DB `/var/lib/aicapture/aicapture.db`. Directory
     `/var/lib/aicapture` is root:aicapture 0750 and the DB file root:aicapture 0640,
     so members of group `aicapture` can run `aicapture report` unprivileged; `watch`
     opens it read-write, `report` opens it read-only. Non-root/development mode
     (no root, no `/etc/aicapture/config.toml`): defaults to
     `$XDG_CONFIG_HOME/aicapture/config.toml` and
     `$XDG_STATE_HOME/aicapture/aicapture.db`. Precedence everywhere: `--config`/
     `--db` flags, then `AICAPTURE_CONFIG`/`AICAPTURE_DB`, then the mode defaults
     above. Suggested privileged deployment is systemd with
     `AmbientCapabilities=CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN`
     (children inherit ambient capabilities, so the spawned `ecapture` works) or
     running as root; plain `setcap` on the `aicapture` binary alone is unsupported
     because the capability does not propagate to the child.
   - Table `requests` with the fields above plus `id`, `started_at`, `connection_id`,
     `scheme/protocol`, `endpoint`, `stream` bool, `has_reasoning` bool,
     `request_bytes`, `response_bytes`, `created_at`. Index on `(started_at)`,
     `(provider, model, started_at)`. WAL mode. Insert on request completion;
     records older than `retention_days` pruned periodically. Requests still open
     when a connection closes without end markers are finalized with `incomplete`
     status after an idle timeout.
   - Table `ops_events` (`id`, `time`, `level`, `probe`, `code`, `message`,
     `count`) stores probe lifecycle events, parser warnings, and periodic rollups
     of unparsed/undecryptable connection counters (one row per probe/code per
     flush interval, 60s). Same retention and pruning as `requests`. `report
     --ops` prints recent rows; `report --json --ops` adds an `"ops"` array
     (default report JSON contains requests aggregates only). `watch` also prints
     ops events live to stderr.

6. **TUI** (`internal/tui`)
   - `aicapture tui [--db] [--since 24h]` is the interactive human view. It is a
     read-only SQLite reader, so it runs unprivileged (group `aicapture`) alongside
     the root `watch` daemon and never needs capture privileges. SQLite WAL allows
     concurrent readers; the TUI polls for new rows and aggregates on a 1s tick.
   - Layout: top status bar with daemon liveness (age of newest request and of the
     last `watch` heartbeat ops event), per-probe status derived from `ops_events`,
     active time window, and active filter. Three tabs:
     1. **Live**: newest-first request list (time, provider/model, process, stream,
        status, TTFT, output tok/s, total). Selecting a row shows a detail pane
        with the timing breakdown (request sent, response headers, first token,
        last token, end), token/chunk counts, gap min/p50/p95/max, a sparkline of
        chunk-arrival gaps, and any error text. In-flight requests appear as
        pending rows.
     2. **Aggregate**: provider/model table with the same metrics as
        `aicapture report`, streaming and non-streaming split, sortable (TTFT p95,
        throughput, error rate, count), over the selected window.
     3. **Ops**: recent `ops_events` (probe lifecycle, unparsed/undecryptable
        rollups, parser warnings).
   - Keys: `1`/`2`/`3` or Tab switch tabs, arrows/`j`/`k` navigate, `Enter` toggle
     detail pane, `/` filter by provider/model/process, `w` cycle window
     (15m/1h/24h/7d), `s` change sort, `p` pause live refresh, `r` refresh, `q`
     quit. Color highlights slow and failed requests; degrades to plain text on
     dumb terminals.
   - `report` and `--json` remain the scriptable surfaces; the TUI does not replace
     them. `watch` continues to emit compact lines to stderr/journald.

7. **CLI** (`internal/cli`)
   - `aicapture watch [--config] [--db] [--foreground]`: runs supervisor + pipeline,
     writes SQLite, prints a compact line per completed request and periodic
     probe/error notices, and writes a periodic heartbeat ops event used by the
     TUI status bar. Foreground only in v1; systemd unit example in docs.
   - `aicapture report [--since 24h|7d] [--provider] [--model] [--ops] [--json]`:
     grouped by provider and model (streaming and non-streaming split) with count,
     error rate, TTFT p50/p95, total p50/p95, output tps p50, gap percentiles,
     token usage totals. Reads SQLite read-only.
   - `aicapture doctor [--config]`: checks kernel/BTF, capabilities, interface,
     ecapture binary version, symbol resolution for each configured probe target,
     and writes/reads permission; prints actionable failures.
   - Config is a TOML file (path precedence above): `interface`, `filter`, `probes`
     (tls, gotls paths, gnutls), `hosts`/`providers`, `endpoint_patterns`,
     optional `pids`/`cgroups`, `db_path`, `retention_days`, `ecapture_bin`.
     Sensible defaults allow zero-config startup on a typical laptop/desktop (auto
     interface detection delegated to eCapture unless configured, default patterns
     enabled).

### Privacy and safety

- Never write request/response bodies, headers, or `Authorization` values to disk
  or logs. Bodies exist in memory only for model/usage extraction.
- Only requests matching inference endpoint patterns are persisted; everything else
  captured by eCapture is discarded after parsing.
- Capture is read-only by construction (keylog uprobes + TC sniffing); aicapture
  never transmits captured data off-machine.

### Failure handling

- Missing capabilities, unsupported kernel, or ecapture start failure: `watch`
  exits with instructions from `doctor`; existing agent continues unmodified.
- Probe died: supervisor restarts; report shows operation events; no fake requests.
- Undecryptable connection (missing keylog, unsupported cipher/TLS stack): counted
  as unparsed in operational stats; not a request row.
- Truncated/corrupt stream or parser ambiguity: request row marked `incomplete`
  with error reason; parser must never panic on malformed input (fuzz tests).

## What is left to the builder

- Repository layout, package names, concrete SQL schema/types, config file syntax
  details, and TUI styling, column widths, and keybinding polish beyond the
  behavior above.
- Exact adapter for ecapture's console records (and whether to pin a specific
  eCapture release or vendor a small parser fixture suite), including how to
  surface eCapture's operational log lines from stderr/stdout.
- HTTP/2 and SSE state machine implementation details, buffering limits, and
  memory bounds for very large streams; unit tests with synthetic chunk streams
  and fuzz tests for parsers.
- Provider/model mapping defaults, report query set, TUI component structure,
  systemd unit and container packaging docs (following the root/ambient-capabilities
  deployment rules above).
- E2E test approach: local TLS test server speaking OpenAI-style streaming, plus
  recorded pcapng/event fixtures for deterministic parser tests; `doctor` checks
  for real agents like Crush (Go) and Node/Bun clients.
