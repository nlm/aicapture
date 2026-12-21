# aicapture

`aicapture` is a Linux-local, out-of-data-path observer for HTTPS inference API
calls made by AI agents such as Crush and Claude Code. It observes decrypted TLS
traffic with eCapture and records per-request latency, streaming, token, and
error metrics.

- `aicapture capture` captures traffic and writes to the configured sink:
  SQLite (default), JSONL on stdout, or Langfuse.
- `aicapture tui` is an interactive live dashboard. By default it runs capture
  in-memory and needs no separate `capture` process or database file.
- `aicapture report` prints scriptable tables or JSON from SQLite.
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

# SQLite database path. Empty uses the resolved default above unless --db or
# AICAPTURE_DB is set. If this key is set and no flag/env override is given,
# this path is used by the sqlite capture sink, report, doctor, and
# `tui --attach`. Default `tui` runs live capture in memory and ignores this
# path; the json and langfuse sinks also ignore it.
db_path = ""

# Delete request and ops rows older than this many days (0 disables pruning).
retention_days = 30

# Also recognize any POST JSON request whose body has a "model" string.
detect_any_model_json = false

# Print probe/ops diagnostics to stderr (same as capture --verbose).
verbose = false

# After a gotls probe starts, reset established port-443 sockets owned by that
# gotls binary so it reconnects and gotls can decrypt it (same as
# --reset-connections). Requires root/CAP_NET_ADMIN and may abort in-flight
# requests.
reset_connections = false

# Capture sink: "sqlite" (default), "langfuse", or "json".
# sqlite stores request rows in SQLite and prints compact request lines to stdout.
# json writes one JSON object per line to stdout and diagnostics to stderr.
# langfuse batches trace/generation events to the Langfuse ingestion API.
sink = "sqlite"

# Inference endpoints to observe. Entries starting with "/" match a path suffix;
# entries like "api.example.com" or "api.example.com/v1/chat/completions" match
# a host (optionally with a path suffix). Scheme prefixes and ports are ignored.
# Glob wildcards are supported: * matches any non-/ sequence, ? matches one
# non-/ character (for example "*.example.com/v1/*/completions").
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
gotls = []        # Go binaries to inspect with `ecapture gotls`, e.g. ["/usr/bin/crush"]
gnutls = false    # GnuTLS probe; optional
```

The `tls` probe is required; failure to start it is fatal to `capture`. Optional
probes (`gotls`, `gnutls`) that are missing, unhookable, or fail to start are
skipped with an ops event. Configured `gotls` binaries are re-checked every 10
seconds; if the binary changes, the probe is restarted. Dead probes are retried
with a 2 second backoff.

**Go TLS (`gotls`) caveat:** `ecapture gotls` uses pcapng packet capture and
needs the TLS handshake to decrypt a connection. Connections opened before the
`gotls` probe starts, or long-lived keep-alive connections reused by an
already-running Go process (for example Crush), may be missed until that process
opens a new TLS connection (restarting the target process forces this). Pass
`--reset-connections` to `capture` or `tui` (or set `reset_connections = true`)
to reset matching established port-443 sockets owned by configured `gotls`
binaries after their probe starts; this forces reconnects but aborts in-flight
requests and requires root/`CAP_NET_ADMIN`.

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
sink can write while `report` and `tui --attach` open the database read-only
concurrently. With a dedicated
user, keep the database group readable (for example group `aicapture`) so
unprivileged users can run `aicapture report` and `aicapture tui --attach`.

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
sudo aicapture capture --verbose   # or -v: startup info, probe logs, ops, heartbeats
sudo aicapture capture --reset-connections   # reset existing :443 sockets of gotls binaries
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
- `--verbose` / `-v`: print startup summary, supervisor/pipeline ops events
  (including eCapture probe logs), and heartbeat lines to stderr.
- `--reset-connections`: reset existing port-443 sockets owned by configured
  `gotls` binaries after probe startup.

`capture` starts the configured probes and runs the record pipeline into the
selected sink. With `--verbose`/`-v` (or `verbose = true` in config), startup
summary, supervisor/pipeline ops events, and heartbeat lines go to stderr.
Diagnostics and warnings always go to stderr so they never mix with sink output.
It writes a heartbeat ops event every 10 seconds, unparsed-transport rollups
every 60 seconds, sweeps idle connections every 30 seconds, and prunes old
SQLite rows hourly. Startup checks `ecapture tls --help` for `--text-raw` and
`--text-source`; a failed check emits a warning and an `ecapture_check` ops
event but the supervisor is still attempted.

Sinks:

- `sqlite` (default): writes request metrics and ops to SQLite at `db_path` /
  `--db` / `AICAPTURE_DB`, and prints a compact line for each completed request
  to stdout. `aicapture report` and `aicapture tui --attach` remain SQLite-only;
  live `aicapture tui` stays in-memory and writes no database.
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
aicapture tui                              # live capture, in-memory, no daemon needed
aicapture tui --since 15m --config /etc/aicapture/config.toml
aicapture tui --attach                     # read-only view of the configured SQLite database
aicapture tui --db /var/lib/aicapture/aicapture.db --since 24h
```

By default the TUI runs the configured probes and metric pipeline itself into an
in-memory SQLite database, polling every second, so launching `aicapture tui`
alone shows live agent traffic without starting `capture` or writing to disk. The
htop-inspired header shows request/error/pending/stream/token meters, average
latency and TPS gauges, per-process bars, an REQ/ERR/TOK activity sparkline, and
an `EXT` external-traffic summary. Below it, the dashboard strip shows latency
histograms (TTFT/total), top provider/model traffic, probe health, active
requests, and recent errors; on wide terminals these sit in two columns, and on
narrower terminals they collapse into a compact stack. These widgets are
rendered as cell buffers with Charmbracelet's `ultraviolet`. The TUI enforces a
minimum terminal size of **80x24** and shows a centered resize message below
that, while still letting `q`/`F10` quit.
Use `--attach` (or an explicit `--db`/`AICAPTURE_DB`) to open an existing
SQLite database read-only instead. Pass `--reset-connections` in live mode to
reset existing TLS sockets of `gotls` binaries after their probe starts. Tabs
are **Live** (scrollable requests with latency bars and detail pane),
**Aggregate** (provider/model latency table with error/TPS bars), **Ops**
(colored probe/progress events), and **Audit** (external traffic flows for
security auditing, with detail pane and filtering). The status bar shows
capture heartbeat age, probe status, active tab, time window, and filter; the
footer shows function-key shortcuts.

The pipeline records every observed connection flow (not just recognized LLM
exchanges) in the `external_traffic` table: process/PID, local and remote
address, HTTP host or TLS SNI when visible, probe name, bytes out/in, request
and error counts, and unparsed/closed flags. The **Audit** tab lists these flows
newest first and flags errors or unparsed traffic. Scope is limited to traffic
visible to the configured probes (TLS/gotls and the configured filter, usually
port 443); DNS, QUIC, and plaintext traffic require additional probes/config.

Keys:

| Key | Action |
| --- | --- |
| `1` / `2` / `3` / `4`, `Tab` / `F2` | Switch Live / Aggregate / Ops / Audit tabs |
| Up / Down, `j` / `k` | Move selection |
| `Enter` / `F8` | Toggle detail pane on Live or Audit tab |
| `/` / `F4` | Filter by provider/model/process or flow host/remote/process (`Enter` applies, `Esc` cancels) |
| `c` | Clear the active filter |
| `w` / `F6` | Cycle window `15m -> 1h -> 24h -> 7d` |
| `s` / `F3` | Cycle aggregate sort `ttft_p95 -> total_p50 -> tps_p50 -> errors -> count` |
| `p` / `F7` | Pause/resume live refresh |
| `r` / `F5` | Reload now |
| `?` / `F1` | Toggle help overlay |
| `q` / `F10` | Quit |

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
