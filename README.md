# aicapture

`aicapture` is a Linux-local, out-of-data-path observer for HTTPS inference API
calls made by AI agents such as Crush and Claude Code. It watches decrypted TLS
traffic with eCapture and records per-request latency, streaming, token, and
error metrics in a local SQLite database.

- `aicapture watch` captures traffic and writes metrics.
- `aicapture tui` is an interactive read-only dashboard.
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
- Capture privileges: run `watch` as root, or grant the service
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
# this path is used.
db_path = ""

# Delete request and ops rows older than this many days (0 disables pruning).
retention_days = 30

# Also recognize any POST JSON request whose body has a "model" string.
detect_any_model_json = false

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

# Probe processes managed by the supervisor.
[probes]
tls = true        # OpenSSL/BoringSSL probe; required
gotls = []        # Go binaries to inspect with `ecapture gotls`, e.g. ["/usr/local/bin/crush"]
gnutls = false    # GnuTLS probe; optional
```

The `tls` probe is required; failure to start it is fatal to `watch`. Optional
probes (`gotls`, `gnutls`) that are missing, unhookable, or fail to start are
skipped with an ops event. Configured `gotls` binaries are re-checked every 10
seconds; if the binary changes, the probe is restarted. Dead probes are retried
with a 2 second backoff.

## Deployment

### Root systemd service

Running `aicapture watch` as root is the simplest deployment. A ready-to-adapt
unit is in [`examples/aicapture.service`](examples/aicapture.service).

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
with mode `0640`. SQLite runs in WAL mode so `watch` can write while `report`
and `tui` read concurrently in read-only mode. With a dedicated user, make the
database group readable (for example group `aicapture`) so unprivileged users
can run `aicapture report` and `aicapture tui`.

## Commands

### `aicapture watch`

```bash
sudo aicapture watch --config /etc/aicapture/config.toml
aicapture watch --db /var/lib/aicapture/aicapture.db --foreground
```

`watch` starts the configured probes, runs the record pipeline into SQLite, and
prints a compact line for each completed request. It writes a heartbeat ops
event every 10 seconds, unparsed-transport rollups every 60 seconds, sweeps idle
connections every 30 seconds, and prunes old rows hourly. Startup checks
`ecapture --help` for `--text-raw` and `--text-source`; a failed check emits a
warning and an `ecapture_check` ops event but the supervisor is still attempted.

### `aicapture tui`

```bash
aicapture tui --db /var/lib/aicapture/aicapture.db --since 24h
```

Read-only live dashboard polling SQLite every second. It needs no capture
privileges. Tabs are **Live** (requests and detail pane), **Aggregate**
(provider/model latency table), and **Ops** (probe/progress events). The status
bar shows `watch` heartbeat age, probe status, active tab, time window, and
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
```

Checks configuration validity, capabilities (root is OK), `ecapture --help` for
`--text-raw`/`--text-source`, database directory availability, configured
`gotls` binary paths, and the configured capture interface. It exits non-zero
when a required check fails. Missing `gotls` paths are reported as optional
failures without failing the exit status.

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

## Privacy

`aicapture` never persists request or response bodies, header values, API keys,
or `Authorization` tokens. Bodies and headers are held in memory only long
enough to extract model, stream flag, usage, stop reason, and error information,
then discarded. Only requests matching configured endpoint patterns (or the
optional any-model JSON rule) are stored. The SQLite database holds metadata,
timings, sizes, token counts, status/error text, pid/process name, and probe ops
events. Each request is stored once by its exchange id.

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
  `ecapture --help` advertises `--text-source` and `--text-raw` and that the
  binary is the v2-compatible build. `watch` still attempts to run if the check
  fails, but capture will not work without these flags.
- **Permission errors**: run `watch` as root or with the four ambient
  capabilities listed above; `doctor` reports missing capabilities for
  non-root users. `report` and `tui` only need read access to the database
  directory/file.
- **TLS probe fatal on startup**: inspect stderr/probe logs and run
  `aicapture doctor`; the default `tls` probe must start for `watch` to run.
