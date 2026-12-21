# aicapture

`aicapture` is a Linux-local, out-of-data-path observer for HTTPS inference API
calls made by AI agents such as Crush and Claude Code. It watches decrypted TLS
traffic with eCapture and records per-request latency, streaming, token, and
error metrics.

- `aicapture capture` captures traffic and writes to the configured sink:
  SQLite (default), JSONL on stdout, or Langfuse.
- `aicapture tui` is an interactive read-only dashboard over SQLite.
- `aicapture report` prints scriptable tables or JSON.
- `aicapture doctor` checks prerequisites and configuration.

## Purpose and non-goals

`aicapture` is transparent to the agent: there is no proxy, no MITM CA, no DNS
interception, and no base-URL or environment-variable changes. It observes
traffic after TLS decryption inside eCapture and never blocks, modifies, or
replays requests.

Non-goals in v1:

- Being in the data path (no forwarding proxy or MITM CA).
- Storing prompt or response bodies, request/response headers, Authorization
  values, or API keys.
- Web dashboards, alerting, cross-machine aggregation, Windows, or macOS.
- HTTP/3 / QUIC capture. HTTP/3 traffic is counted as unparsed transport, not
  stored as request metrics.

Recognized calls are POST requests matching the configured endpoint patterns
(defaults: `/v1/chat/completions`, `/v1/completions`, `/v1/responses`,
`/v1/messages`), or any POST JSON body with a `model` string when
`detect_any_model_json` is enabled. Both OpenAI-compatible and Anthropic
streaming (SSE) and non-streaming JSON responses are supported over HTTP/1.1 and
HTTP/2.

## Requirements

- Linux with Go 1.26 or newer to build (no CGO).
- `ecapture` v2 or compatible binary available as `ecapture` (or configured via
  `ecapture_bin`) with pcapng text-source support and `--text-raw` output:
  `ecapture <module> --model text --text-source pcapng --text-raw`.
  The `tls`, `gotls`, and `gnutls` modules are supported for v1.
- Capture privileges: run `capture` as root, or grant the service
  `CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN` (kernel 5.8+; 5.2+ for
  `--pid`/`--cgroup_path` scoping).
- SQLite is embedded through `modernc.org/sqlite`; no SQLite package is needed.

Build and test:

```bash
go test ./...
go build ./cmd/aicapture
# optional install
go build -o /usr/local/bin/aicapture ./cmd/aicapture
```

## Configuration

Paths resolve in this order:

1. CLI flags `--config` and `--db`
2. Environment variables `AICAPTURE_CONFIG` and `AICAPTURE_DB`
3. Defaults:
   - root: `/etc/aicapture/config.toml`, `/var/lib/aicapture/aicapture.db`
   - non-root: `$XDG_CONFIG_HOME/aicapture/config.toml` (fallback
     `~/.config`), `$XDG_STATE_HOME/aicapture/aicapture.db` (fallback
     `~/.local/state`)

Example `/etc/aicapture/config.toml` with all keys and defaults:

```toml
# Capture interface. Empty lets the capture engine choose; set e.g. "eth0".
interface = ""

# pcap filter passed to eCapture. Default captures HTTPS.
filter = "tcp port 443"

# Restrict capture to one pid or cgroup path (0 / "" disables scoping).
pid = 0
cgroup_path = ""

# SQLite database path for the sqlite capture sink, report, doctor, and tui.
# Empty uses the resolved default above unless --db or AICAPTURE_DB is set.
# The json and langfuse sinks keep their store in memory and do not create a
# database file.
db_path = ""

# Delete request and ops rows older than this many days (0 disables pruning).
retention_days = 30

# Also recognize any POST JSON request whose body has a "model" string.
detect_any_model_json = false

# Capture sink: "sqlite" (default), "langfuse", or "json".
# sqlite stores request rows in SQLite and prints compact request lines to stdout.
# json writes one JSON object per line to stdout and diagnostics to stderr.
# langfuse batches trace/generation events to the Langfuse ingestion API.
sink = "sqlite"

# Inference endpoint paths to observe.
endpoint_patterns = [
  "/v1/chat/completions",
  "/v1/completions",
  "/v1/responses",
  "/v1/messages",
]

# eCapture binary name or path.
ecapture_bin = "ecapture"

# Optional hostname-to-provider labels, e.g.
# "api.anthropic.com" = "anthropic"
# "api.openai.com" = "openai"
# Unmapped hosts use the hostname itself as provider.
[providers]

# Langfuse host used when sink = "langfuse". Precedence: --langfuse-host,
# LANGFUSE_HOST, then this value. LANGFUSE_PUBLIC_KEY and LANGFUSE_SECRET_KEY
# are required and read only from the environment (never stored in config).
[langfuse]
host = ""

# Probe processes managed by the supervisor.
[probes]
tls = true        # OpenSSL/BoringSSL probe; required
gotls = []        # Go binaries to inspect with `ecapture gotls`, e.g. ["/usr/local/bin/crush"]
gnutls = false    # GnuTLS probe; optional
```

The `tls` probe is required; failure to start it is fatal to `capture`. Optional
probes (`gotls`, `gnutls`) that are missing, unhookable, or fail to start are
skipped with an ops event. Configured `gotls` binaries are re-checked every 10
seconds; if the binary changes, the probe is restarted. Dead probes are retried
with a 2 second backoff.

## Deployment

### systemd service

The ready-to-adapt unit in [`examples/aicapture.service`](examples/aicapture.service)
runs as the unprivileged `aicapture` user with ambient capabilities and explicit
`--db /var/lib/aicapture/aicapture.db` paths. `StateDirectory=aicapture` and
`ConfigurationDirectory=aicapture` create `/var/lib/aicapture` and
`/etc/aicapture` before startup, and `aicapture` honors the resulting
`STATE_DIRECTORY` and `CONFIGURATION_DIRECTORY` variables for non-root defaults.

To run as root instead, remove `User=`, `Group=`, and `AmbientCapabilities=` from
the unit and point `--config`/`--db` at the root defaults
(`/etc/aicapture/config.toml`, `/var/lib/aicapture/aicapture.db`).

### Ambient capabilities (non-root)

To run as a dedicated unprivileged `aicapture` user, grant capabilities on the
systemd unit:

```ini
AmbientCapabilities=CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN
```

Ambient capabilities are inherited by child `ecapture` processes. Setting file
capabilities only on the `aicapture` binary with `setcap` is not supported
because the spawned `ecapture` binary would not inherit them.

### Database path and permissions

The store creates the database directory with mode `0750` and the database file
with mode `0640`. If a group named `aicapture` exists, the store also attempts
to set group ownership on the directory, database, and `-wal`/`-shm` files so
group members can read them. SQLite runs in WAL mode so the `sqlite` capture
sink can write while `report` and `tui` open the database read-only
concurrently. With a dedicated user, keep the database group readable (for
example group `aicapture`) so unprivileged users can run `aicapture report` and
`aicapture tui`.

SQLite still needs a writable directory to create `-shm` while a WAL is active.
While the `sqlite` capture sink is running, a read-only `report`/`tui` only
needs read access to the DB, WAL, and SHM files. When `capture` is stopped and a
clean checkpoint has removed the WAL, `OpenReadOnly` falls back to an immutable
read-only open so reads work from a non-writable directory. If a non-empty
`-wal` exists with no writer and the state directory is not group-writable,
`report`/`tui` exit with an actionable error: run them as root, make the state
directory group-writable (for example `0770`), or keep `capture` running.

## Commands

### `aicapture capture`

```bash
sudo aicapture capture --config /etc/aicapture/config.toml
aicapture capture --db /var/lib/aicapture/aicapture.db --foreground
aicapture capture --sink json --config /etc/aicapture/config.toml
sudo aicapture capture --sink langfuse --config /etc/aicapture/config.toml --langfuse-host https://cloud.langfuse.com
```

Flags:

- `--config PATH`: config file path.
- `--db PATH`: SQLite database path; valid only with the `sqlite` sink (rejected
  for `json` and `langfuse`).
- `--sink sqlite|langfuse|json`: select the capture sink, overriding config
  `sink`.
- `--langfuse-host URL`: override `LANGFUSE_HOST` and `[langfuse] host` for the
  `langfuse` sink. Precedence is flag, then environment, then config.
- `--foreground`: run in the foreground (default true).

`capture` starts the configured probes and runs the record pipeline into the
selected sink. Diagnostics and warnings go to stderr so they never mix with sink
output. It writes a heartbeat ops event every 10 seconds, unparsed-transport
rollups every 60 seconds, sweeps idle connections every 30 seconds, and prunes
old SQLite rows hourly. Startup checks `ecapture tls --help` for `--text-raw`
and `--text-source`; a failed check emits a warning and an `ecapture_check` ops
event but the supervisor is still attempted.

Sinks:

- `sqlite` (default): writes request metrics and ops to SQLite at `db_path` /
  `--db` / `AICAPTURE_DB`, and prints a compact line for each completed request
  to stdout. `aicapture report` and `aicapture tui` remain SQLite-only read-only
  views and are unaffected by the other sink choices.
- `json`: writes one compact JSON object per line to stdout using schema
  `aicapture.request.v1`; no SQLite database is used or created. Diagnostics go
  to stderr. The process ignores `SIGPIPE` and treats a closed stdout pipe as a
  clean shutdown.
- `langfuse`: sends `trace-create` and `generation-create` ingestion events in
  batches to `<host>/api/public/ingestion` using HTTP basic auth from
  `LANGFUSE_PUBLIC_KEY` and `LANGFUSE_SECRET_KEY`, with bounded retries and the
  host from `--langfuse-host` / `LANGFUSE_HOST` / `[langfuse] host`. Its store
  stays in memory; export failures go to stderr and ops events.

### `aicapture tui`

```bash
aicapture tui --db /var/lib/aicapture/aicapture.db --since 24h
```

Read-only live dashboard polling SQLite every second. It needs no capture
privileges. Tabs are **Live** (requests and detail pane), **Aggregate**
(provider/model latency table), and **Ops** (probe/progress events). The status
bar shows capture heartbeat age, probe status, active tab, time window, and
filter.

Keys:

| Key | Action |
| --- | --- |
| `1` / `2` / `3`, `Tab` | Switch Live / Aggregate / Ops tabs |
| Up / Down, `j` / `k` | Move selection |
| `Enter` | Toggle detail pane on Live tab |
| `/` | Filter by provider/model/process (`Enter` applies, `Esc` cancels) |
| `w` | Cycle window `15m -> 1h -> 24h -> 7d` |
| `s` | Cycle aggregate sort `ttft_p95 -> total_p50 -> tps_p50 -> errors -> count` |
| `p` | Pause/resume live refresh |
| `r` | Reload now |
| `q` / `Ctrl+C` | Quit |

### `aicapture report`

```bash
aicapture report --since 24h
aicapture report --since 7d --provider openai --model gpt-4o-mini
aicapture report --since 24h --ops
aicapture report --since 7d --json
aicapture report --since 24h --json --ops
```

`report` opens the database read-only and prints aggregates split by streaming
and non-streaming rows. Columns are provider, model, stream, count, err%,
TTFT p50/p95, total p50/p95, output tok/s p50, gap p50/p95, input tokens, and
output tokens. Missing values render as `-`. `--ops` adds recent ops rows;
`--json` emits `since_ms`, `groups`, and (with `--ops`) `ops`.

### `aicapture doctor`

```bash
aicapture doctor --config /etc/aicapture/config.toml
aicapture doctor --config /etc/aicapture/config.toml --langfuse-host https://cloud.langfuse.com
```

`--langfuse-host` overrides the Langfuse host for the `langfuse` sink check.
Checks configuration validity, capabilities (root is OK), `ecapture tls --help`
for `--text-raw`/`--text-source`, configured `gotls` binary paths, and the
configured capture interface. Per-sink checks depend on `sink`: `sqlite` checks
`db_dir`; `langfuse` performs a required `langfuse` check of the host and
`LANGFUSE_PUBLIC_KEY`/`LANGFUSE_SECRET_KEY` (never printing key values); `json`
reports a required `sink` check that output goes to stdout with no storage. It
exits non-zero when a required check fails. Missing `gotls` paths are reported
as optional failures without failing the exit status.

### `aicapture version`

Prints `aicapture dev`.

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
  reports p50, p95, and max (the dashboard detail pane shows p50/p95/max).
  Coalescing caveat: TCP/OS buffering can put several SSE events in one TLS
  record or packet, so events in the same chunk share a timestamp. Inter-event
  timing is chunk-arrival timing, a lower bound on token generation time.
- `output_tps`: output tokens divided by `generation_ms / 1000`, only for
  streaming rows with positive generation time.
- Token counts: reported `usage` values when present (`prompt_tokens`/
  `completion_tokens` or `input_tokens`/`output_tokens`); otherwise output tokens
  are estimated from content as roughly four characters per token. Input tokens
  remain `-` when not reported.
- Percentiles use nearest-rank over the window.
- Non-streaming rows have `ttft_ms`, `generation_ms`, `chunks`, gap fields, and
  `output_tps` as NULL; `headers_ms`, `total_ms`, status, bytes, and token counts
  are still recorded.

Rows are stored per exchange (HTTP/1.1 keep-alive requests and HTTP/2 streams
are separate rows). A row becomes visible as pending when the request body is
complete and is upserted when the exchange finishes or is finalized as
`incomplete` after an idle timeout.

See [`docs/ROADMAP.md`](docs/ROADMAP.md) for deferred improvements and follow-up
checks.

## Privacy

`aicapture` never persists request or response bodies, header values, API keys,
or `Authorization` tokens. Bodies and headers are held in memory only long
enough to extract model, stream flag, usage, stop reason, and error information,
then discarded. Only requests matching configured endpoint patterns (or the
optional any-model JSON rule) are stored. The SQLite database holds metadata,
timings, sizes, token counts, status/error text, pid/process name, and probe ops
events. Each request is stored once by its exchange id. The `json` and
`langfuse` sinks emit only the same request metadata fields; bodies, header
values, and API keys are never included.

## Troubleshooting

- **Probe skipped (`probe_skipped`)**: an optional `gotls` binary path is
  missing or could not be spawned, or an optional probe failed during startup.
  The `tls` probe remains required. Fix the binary path or install the needed
  probe; skipped `gotls` paths are re-checked and started if they appear.
- **Unparsed transport (`unparsed`)**: traffic on the capture filter was not
  HTTP/1.1 or HTTP/2 (for example HTTP/3/QUIC or non-HTTP bytes). Such
  connections are counted in memory and rolled up to `ops_events` every 60
  seconds instead of being stored as request rows. View them with
  `aicapture report --ops` or the TUI Ops tab.
- **`ecapture_check` warning / doctor eCapture failure**: verify that
  `ecapture tls --help` advertises `--text-source` and `--text-raw` and that the
  binary is the v2-compatible build. `capture` still attempts to run if the
  check fails, but capture will not work without these flags.
- **Permission errors**: run `capture` as root or with the four ambient
  capabilities listed above; `doctor` reports missing capabilities for
  non-root users. `report` and `tui` only need read access to the database
  directory/file.
- **TLS probe fatal on startup**: inspect stderr/probe logs and run
  `aicapture doctor`; the default `tls` probe must start for `capture` to run.
