# Exporting data

`aicapture capture` writes what it sees as JSON lines to stdout, or sends the
requests to Langfuse.

```bash
sudo aicapture capture --config /etc/aicapture/config.toml
sudo aicapture capture --mode traffic --config /etc/aicapture/config.toml
sudo aicapture capture --mode all --config /etc/aicapture/config.toml   # both in one stream
sudo aicapture capture --profile crush --profile claude
sudo aicapture capture --verbose   # or -v: startup info, probe logs, ops, heartbeats
sudo aicapture capture --reset-connections   # make a running Codex or Crush reconnect
aicapture capture --sink json --config /etc/aicapture/config.toml
sudo aicapture capture --sink langfuse --config /etc/aicapture/config.toml --langfuse-host https://cloud.langfuse.com
```

## Flags

- `--config PATH`: config file path.
- `--mode inference|traffic|all`: capture mode (default `inference`); unknown modes
  exit non-zero. `inference` runs the eCapture probes and inference pipeline.
  `traffic` runs only the process-scoped eBPF flow collector and streams
  `aicapture.traffic.v1` JSONL; `langfuse` sink is rejected in traffic mode.
  `all` runs both and writes requests, traffic and events to one JSONL stream,
  told apart by `schema`. It ends if either of them fails.
- `--profile NAME`: enable only the named profile(s) for this run; repeatable or
  comma-separated. Unknown names exit non-zero.
- `--sink json|langfuse`: select the capture sink, overriding config `sink`
  (including when the configured sink is invalid or legacy). The `traffic` and
  `all` modes require `json`.
- `--langfuse-host URL`: override `LANGFUSE_HOST` and `[langfuse] host` for the
  `langfuse` sink. Precedence is flag, then environment, then config.
- `--foreground`: run in the foreground (default true).
- `--verbose` / `-v`: print startup summary, supervisor/pipeline ops events
  (including eCapture probe logs), and heartbeat lines to stderr.
- `--reset-connections`: close the connections of Codex and of Go agents that
  were [already running](configuration.md#agents-that-were-already-running), so
  that they reconnect and can be read. Requests in progress are aborted.
- `--max-request-body SIZE`: how much of each request body to read, `1MiB` by
  default and up to `64MiB`. Bodies are never exported; this only matters for
  the model of longer requests, which is otherwise taken from the answer.
- `--keep-root`: don't [give up root](deployment.md#giving-up-root) at the start.

`capture --mode inference` (the default) starts the configured eCapture probes
and runs the inference record pipeline into the selected sink. With
`--verbose`/`-v` (or `verbose = true` in config), startup summary,
supervisor/pipeline ops events, and heartbeat lines go to stderr. Diagnostics
and warnings always go to stderr so they never mix with sink output. It writes
a heartbeat ops event every 10 seconds, unparsed-transport rollups every 60
seconds, and sweeps idle connections every 30 seconds. Startup checks
`ecapture tls --help` for `--text-raw` and `--text-source`; a failed check emits
a warning and an `ecapture_check` ops event but the supervisor is still
attempted.

`capture --mode traffic` runs the eBPF flow collector only (no eCapture
probes), scoped to enabled profiles and descendants, and writes one
`aicapture.traffic.v1` JSON object per line to stdout. Flow updates are emitted
on open, when something other than the counters changes, at most once a second
and at least every 30 seconds while active, and on close or idle timeout.
Collector or BPF load/BTF failures exit non-zero and are written to stderr (and
as `flow` ops events when verbose); run `aicapture doctor` to diagnose them.
See [How it works](how-it-works.md#watching-connections) for scoping and host
resolution.

## Sinks

- `json` (default): writes one compact JSON object per line to stdout.
  Inference mode uses schema `aicapture.request.v1` with an additive `agent`
  field (the matching enabled profile name, or `""` when unattributed); traffic
  mode uses schema `aicapture.traffic.v1`. Diagnostics go to stderr. The
  process ignores `SIGPIPE` and treats a closed stdout pipe as a clean
  shutdown. No local files are created. If the reader is too slow, up to 4096
  lines are held in memory; what doesn't fit is counted on stderr and, in `all`
  mode, in a `data_loss` event.
- `langfuse`: inference mode only. Sends
  `trace-create` and `generation-create` ingestion events in batches to
  `<host>/api/public/ingestion` using HTTP basic auth from
  `LANGFUSE_PUBLIC_KEY` and `LANGFUSE_SECRET_KEY`, and the
  host from `--langfuse-host` / `LANGFUSE_HOST` / `[langfuse] host`. The agent
  name is included in trace metadata (`agent`) and generation metadata, and so are
  the subagent's id and type. Requests of one session are grouped as a Langfuse
  session. Its
  state stays in memory. During an outage each batch is retried for up to 15
  minutes while up to 10,000 further requests wait in memory. Requests that are
  given up, don't fit, or are rejected by Langfuse are counted on stderr.

## JSONL schemas

### Requests

`capture --mode inference` and `all` write one record per finished request.
Fields that aren't known are null or empty. See
[Metric definitions](#metric-definitions).

```json
{
  "schema": "aicapture.request.v1",
  "exchange_id": "string",
  "connection_id": "string",
  "stream_id": "string",
  "protocol": "h2",
  "started_at": "2026-01-01T10:00:00Z",
  "finished": true,
  "provider": "anthropic",
  "host": "api.anthropic.com",
  "endpoint": "/v1/messages",
  "method": "POST",
  "model": "string",
  "pid": 1234,
  "process": "claude",
  "agent": "claude",
  "session_id": "4c1f7a52-0b5e-4c55-9d7e-1f2a3b4c5d6e",
  "subagent_id": "a480d494e25a2b370",
  "parent_subagent_id": "",
  "subagent_type": "Explore",
  "stream": true,
  "has_reasoning": false,
  "status": 200,
  "error": "",
  "capture_error": "",
  "request_bytes": 48211,
  "response_bytes": 9120,
  "request_sent_at": "2026-01-01T10:00:00.01Z",
  "response_headers_at": "2026-01-01T10:00:00.81Z",
  "first_token_at": "2026-01-01T10:00:01.11Z",
  "last_token_at": "2026-01-01T10:00:05.11Z",
  "end_at": "2026-01-01T10:00:05.13Z",
  "headers_ms": 800,
  "ttft_ms": 1100,
  "generation_ms": 4000,
  "total_ms": 5120,
  "chunks": 90,
  "input_tokens": 12000,
  "cache_read_tokens": 11000,
  "cache_write_tokens": 500,
  "output_tokens": 280,
  "output_tokens_estimated": null,
  "gap_p50_ms": 40,
  "gap_p95_ms": 95,
  "gap_max_ms": 210,
  "output_tps": 70,
  "stop_reason": "end_turn"
}
```

`session_id` is the agent's own id of the session, and `subagent_id` that of the
subagent that sent the request; it is empty for the main agent.
`parent_subagent_id` is set if a subagent was started by another one, and
`subagent_type` if the agent names it. Claude Code only does that with
Anthropic's own API. Crush gives each subagent a session of its own, without
telling which one started it.

### Traffic

Traffic JSONL (`capture --mode traffic`, schema `aicapture.traffic.v1`) emits
one upsert record per flow update. `dns_names` is always a JSON array (empty
when no names are known). `host_source` is `sni`, `http_host`, `dns`,
`request` (the host of a request that was read on a connection of the same
process to the same address), or empty;
`quic_sni` is reserved in the schema but not yet emitted because QUIC Initial
SNI extraction is not implemented. `classification` is `inference` or `other`.
`destination` is `inference`, `telemetry`, `code_hosting`, `packages`, `other`,
or a label of your own from `[destinations]`. `child_process` names the process
if it is one that the agent started, such as `git`, and is empty for the agent
itself.

```json
{
  "schema": "aicapture.traffic.v1",
  "flow_id": "string",
  "agent": "crush",
  "pid": 1234,
  "comm": "crush",
  "cgroup": "",
  "protocol": "tcp",
  "local_addr": "10.0.0.5:43210",
  "remote_addr": "140.82.112.25:443",
  "host": "api.anthropic.com",
  "host_source": "sni",
  "dns_names": ["api.anthropic.com"],
  "first_seen_ms": 0,
  "last_seen_ms": 0,
  "bytes_out": 0,
  "bytes_in": 0,
  "packets_out": 0,
  "packets_in": 0,
  "classification": "inference",
  "inference_decoded": true,
  "child_process": "",
  "destination": "inference"
}
```

### Events

Events (`capture --mode all` only, schema `aicapture.event.v1`) say how complete
the rest is. Every event has `time`, `type`, `agent` (empty if unknown) and a
readable `detail`.

- `coverage`: how much can be seen of an agent has changed. `coverage` is
  `decoded` (requests are read) or `traffic_only` (only connections are seen).
- `data_loss`: something is missing. `source` is `capture` (missed while
  watching) or `export` (seen, but not written), `code` gives the kind, and
  `count` and `bytes` the amount where known. Codes worth acting on:
  `unknown_endpoint` (requests that look like inference but match no
  `endpoint_patterns` entry, so they aren't exported) and `answer_unread` (an
  answer was already running when the capture started).

```json
{"schema":"aicapture.event.v1","time":"2026-01-01T10:00:00Z","type":"coverage","agent":"codex","detail":"bundled:codex: /usr/bin/codex","coverage":"decoded"}
{"schema":"aicapture.event.v1","time":"2026-01-01T10:05:00Z","type":"data_loss","agent":"codex","detail":"4096 bytes missing from captured traffic","source":"capture","code":"data_lost","count":1,"bytes":4096}
```

## Metric definitions

- `headers_ms`: time from request sent (or start) to response headers.
- `ttft_ms`: time from request sent to the first content-bearing streaming
  token, including the wait for response headers. Only set for streaming rows.
- `generation_ms`: last content-bearing token time minus first token time.
  Streaming only.
- `total_ms`: end time minus request sent.
- `chunks`: count of content-bearing SSE events (OpenAI content/reasoning/tool
  deltas, Anthropic text/thinking/partial JSON deltas), not control events such
  as role-only deltas, usage-only chunks, `[DONE]`, pings, or block lifecycle
  events. Streaming only.
- Inter-chunk gaps: timing between consecutive content-bearing SSE events;
  p50, p95, and max are shown (the Requests detail pane shows p50/p95/max).
  Coalescing caveat: TCP/OS buffering can put several SSE events in one TLS
  record or packet, so events in the same chunk share a timestamp. Inter-event
  timing is chunk-arrival timing, a lower bound on token generation time.
- `output_tps`: output tokens divided by `generation_ms / 1000`, only for
  streaming rows with positive generation time.
- Token counts: use the usage reported by the OpenAI Chat Completions and
  Responses APIs, Anthropic Messages, and Gemini; otherwise output tokens are
  estimated from content as roughly four characters per token. Input tokens
  remain `-` when not present.
- `input_tokens` always includes cached tokens, whichever API reports them.
  `cache_read_tokens` and `cache_write_tokens` say how many of them were read
  from or written to the prompt cache. Langfuse gets the same numbers as
  separate `input`, `input_cache_read`, and `input_cache_creation` amounts.
- `capture_error`: what `aicapture` could not observe, such as missing data or
  an unsupported compression. It is separate from `error`, which only reports
  problems with the request itself, and it does not count towards error rates.
  Values that can't be known because of it are null rather than guessed. Sizes
  count captured bytes only. In the TUI these requests are marked `incomplete`.
- Percentiles use nearest-rank over the window.
- Non-streaming rows have `ttft_ms`, `generation_ms`, `chunks`, gap fields, and
  `output_tps` as null; `headers_ms`, `total_ms`, status, bytes, and token
  counts are still recorded.

Records are produced per exchange (HTTP/1.1 keep-alive requests and HTTP/2
streams are separate records). In the live TUI store, a request becomes visible
as waiting when the request body is complete, as streaming from its first token,
and is updated when the exchange finishes or is finalized as `incomplete` after
an idle timeout. `capture` emits completed records to its sink.
