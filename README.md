# aicapture

`aicapture` is a Linux-local, out-of-data-path observer for HTTPS inference API
calls made by AI coding agents such as Crush, Claude Code, OpenCode, Codex,
Aider, and Gemini CLI. It observes decrypted TLS traffic with eCapture, records
per-request latency, streaming, token, and error metrics, and attributes each
request to an agent profile.

- `aicapture capture` captures traffic and streams records to the configured
  sink: JSONL on stdout (default) or Langfuse.
- `aicapture tui` is an interactive live dashboard. It always runs capture
  in-memory, needs no separate `capture` process, and writes no local data.
  Its default initial time window is `15m`.
- `aicapture doctor` checks prerequisites, profiles, and configuration.

## Purpose and non-goals

`aicapture` is transparent to the agent: there is no proxy, no MITM CA, no DNS
interception, and no base-URL or environment-variable changes. It observes
traffic after TLS decryption inside eCapture and never blocks, modifies, or
replays requests.

Non-goals in v1:

- Being in the data path (no forwarding proxy or MITM CA).
- Storing prompt or response bodies, request/response headers, Authorization
  values, cookies, or API keys.
- Persistent local history, cross-session queries, web dashboards, alerting,
  cross-machine aggregation, Windows, or macOS.
- HTTP/3 / QUIC payload decryption for inference metrics. HTTP/3 traffic is
  counted as unparsed transport, not recorded as request metrics.

Recognized calls are POST requests matching the configured endpoint patterns
(defaults: `/v1/chat/completions`, `/v1/completions`, `/v1/responses`,
`/v1/messages`), or any POST JSON body with a `model` string when
`detect_any_model_json` is enabled. Both OpenAI-compatible and Anthropic
streaming (SSE) and non-streaming JSON responses are supported over HTTP/1.1 and
HTTP/2.

## Requirements

- Linux with Go 1.26.8 or newer to build (no CGO).
- `ecapture` v2 or compatible binary available as `ecapture` (or configured via
  `ecapture_bin`) with pcapng text-source support and `--text-raw` output:
  `ecapture <module> --model text --text-source pcapng --text-raw`.
  The `tls`, `gotls`, and `gnutls` modules are supported for v1.
- Capture privileges: run `capture` or `tui` as root, or grant the service
  `CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN` (kernel 5.8+).

Build and test:

```bash
go test ./...
go build ./cmd/aicapture
# optional install
go build -o /usr/local/bin/aicapture ./cmd/aicapture
```

## Configuration

Config path resolution order:

1. CLI flag `--config`
2. Environment variable `AICAPTURE_CONFIG`
3. Defaults:
   - root: `/etc/aicapture/config.toml`
   - non-root: `$CONFIGURATION_DIRECTORY/config.toml` (when systemd sets it),
     then `$XDG_CONFIG_HOME/aicapture/config.toml` (fallback
     `~/.config/aicapture/config.toml`)

A missing config file is treated as an empty config using the defaults below.

Example `/etc/aicapture/config.toml` with all keys and defaults:

```toml
# Capture interface. Empty lets the capture engine choose; set e.g. "eth0".
interface = ""

# pcap filter passed to eCapture. Default captures HTTPS.
filter = "tcp port 443"

# eCapture binary name or path.
ecapture_bin = "ecapture"

# Print probe/ops diagnostics to stderr (same as capture --verbose).
verbose = false

# After a gotls probe starts, reset established port-443 sockets owned by that
# gotls binary so it reconnects and gotls can decrypt it (same as
# --reset-connections). Requires root/CAP_NET_ADMIN and may abort in-flight
# requests.
reset_connections = false

# Also recognize any POST JSON request whose body has a "model" string.
detect_any_model_json = false

# Capture sink: "json" (default) or "langfuse".
# json writes one JSON object per line to stdout and diagnostics to stderr.
# langfuse batches trace/generation events to the Langfuse ingestion API.
# Sink validation applies to capture and doctor. tui never writes to a sink and
# ignores this setting, including invalid or legacy values.
sink = "json"

# Inference endpoints to observe. Entries starting with "/" match a path suffix;
# entries like "api.example.com" or "api.example.com/v1/chat/completions" match
# a host (optionally with a path suffix). Scheme prefixes and ports are ignored.
# Glob wildcards are supported: * matches any non-/ sequence, ? matches one
# non-/ character (for example "*.example.com/v1/*/completions").
# A profile's endpoints list overrides these when non-empty.
endpoint_patterns = [
  "/v1/chat/completions",
  "/v1/completions",
  "/v1/responses",
  "/v1/messages",
]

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
gnutls = false    # GnuTLS probe; optional

# Profiles. Built-ins always exist; entries with the same name override only
# the fields they set (omitted or empty fields keep the built-in values).
# Each profile must define executables or cgroup.
[profiles.crush]
enabled = true
executables = ["crush"]
gotls = ["crush"]         # names resolved on PATH, absolute paths, or globs

[profiles.claude]
enabled = true
executables = ["claude"]

[profiles.opencode]
enabled = true
executables = ["opencode"]

[profiles.codex]
enabled = true
executables = ["codex"]

[profiles.aider]
enabled = true
executables = ["aider"]

[profiles.gemini]
enabled = true
executables = ["gemini"]

# Custom profile example:
# [profiles.myagent]
# enabled = true
# executables = ["myagent", "/opt/myagent/bin/*"]
# gotls = []              # empty auto-detects Go binaries from executables
# cgroup = ""             # optional cgroup v2 path restriction
# endpoints = []          # optional override; empty inherits global
# providers = {}          # host label overrides merged over global
```

The `tls` probe is required; failure to start it is fatal to `capture`. In
`tui`, a capture startup failure appears as a `capture_error` ops event while
the TUI stays open. Optional probes (`gnutls`, `gotls`) that are missing,
unhookable, or fail to start are skipped with an ops event. Go TLS binaries
come from enabled profiles: `gotls` entries are resolved on `PATH`, as
absolute paths, or as globs; when a profile's `gotls` list is omitted or
empty, executables matched by that profile that are detected as Go binaries
(via `debug/buildinfo`) are
added automatically. Configured `gotls` binaries are re-checked every 10
seconds; if the binary changes, the probe is restarted. Dead probes are retried
with a 2 second backoff.

Process scoping and Go TLS probe targets are profile-based: there is no global
`pid`/`cgroup_path` scope and no global `[probes].gotls` list.

### Profiles and attribution

- `executables`: basenames, absolute paths, or path globs matched against the
  process executable path and, for basenames, the process command name.
  Matching processes' descendants inherit the profile through their ancestor
  chain.
- `cgroup`: optional cgroup v2 path subtree selector, OR-ed with `executables`;
  processes in that subtree (and their descendants) belong to the profile even
  when the executable does not match.
- `gotls`: Go TLS probe targets for the profile (see above).
- `endpoints`: per-profile endpoint pattern override; empty inherits the
  global `endpoint_patterns`.
- `providers`: per-profile host labels merged over the global `[providers]`
  map.
- `enabled`: `false` disables the profile for normal runs. Passing `--profile`
  selects only the named profiles for that run; a disabled profile selected
  explicitly with `--profile` runs, and an unknown name exits non-zero.

Built-in profiles exist for `crush`, `claude`, `opencode`, `codex`, `aider`,
and `gemini` (`crush` includes `gotls = ["crush"]`; the others match their
same-named executable). Additional custom profiles are allowed.

When several enabled profiles match a process, the deepest cgroup path wins,
then the more specific executable match (exact path over glob, path over
basename), then profile name order.

Inference capture records all recognized requests because eCapture probes are
host-wide. Each record's `agent` is the name of the matching enabled profile,
or an empty string when no enabled profile matches (unattributed). Disabling a
profile limits attribution and its `gotls` probes; traffic from disabled or
unknown processes is still captured with an empty `agent` (`""`).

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
runs as the unprivileged `aicapture` user with ambient capabilities and an
explicit `--config /etc/aicapture/config.toml` path.
`ConfigurationDirectory=aicapture` creates `/etc/aicapture` before startup, and
`aicapture` honors the resulting `CONFIGURATION_DIRECTORY` variable for
non-root config defaults.

Under systemd, `capture`'s default JSONL sink writes one JSON object per line
to stdout (collected by journald), while diagnostics and warnings go to stderr.

To run as root instead, remove `User=`, `Group=`, and `AmbientCapabilities=` from
the unit and point `--config` at the root default
(`/etc/aicapture/config.toml`).

### Ambient capabilities (non-root)

To run as a dedicated unprivileged `aicapture` user, grant capabilities on the
systemd unit:

```ini
AmbientCapabilities=CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN
```

Ambient capabilities are inherited by child `ecapture` processes. Setting file
capabilities only on the `aicapture` binary with `setcap` is not supported
because the spawned `ecapture` binary would not inherit them.

### Data handling

`aicapture` keeps no persistent local data store. `capture` streams records to
its sink, and `tui` keeps observations only in memory: at most 24 hours of
history, bounded to 5,000 requests, 5,000 flows, and 2,000 ops events, with
oldest entries evicted first.

## Commands

### `aicapture capture`

```bash
sudo aicapture capture --config /etc/aicapture/config.toml
sudo aicapture capture --profile crush --profile claude
sudo aicapture capture --verbose   # or -v: startup info, probe logs, ops, heartbeats
sudo aicapture capture --reset-connections   # reset existing :443 sockets of gotls binaries
aicapture capture --sink json --config /etc/aicapture/config.toml
sudo aicapture capture --sink langfuse --config /etc/aicapture/config.toml --langfuse-host https://cloud.langfuse.com
```

Flags:

- `--config PATH`: config file path.
- `--profile NAME`: enable only the named profile(s) for this run; repeatable or
  comma-separated. Unknown names exit non-zero.
- `--sink json|langfuse`: select the capture sink, overriding config `sink`
  (including when the configured sink is invalid or legacy).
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
every 60 seconds, and sweeps idle connections every 30 seconds. Startup checks
`ecapture tls --help` for `--text-raw` and `--text-source`; a failed check emits
a warning and an `ecapture_check` ops event but the supervisor is still
attempted.

Sinks:

- `json` (default): writes one compact JSON object per line to stdout using
  schema `aicapture.request.v1`, with an additive `agent` field (the matching
  enabled profile name, or `""` when unattributed). Diagnostics go to stderr.
  The process ignores `SIGPIPE` and treats a closed stdout pipe as a clean
  shutdown. No local files are created.
- `langfuse`: sends `trace-create` and `generation-create` ingestion events in
  batches to `<host>/api/public/ingestion` using HTTP basic auth from
  `LANGFUSE_PUBLIC_KEY` and `LANGFUSE_SECRET_KEY`, with bounded retries and the
  host from `--langfuse-host` / `LANGFUSE_HOST` / `[langfuse] host`. The agent
  name is included in trace metadata (`agent`) and generation metadata. Its
  state stays in memory; export failures are written to stderr.

### `aicapture tui`

```bash
sudo aicapture tui                              # live capture, in-memory, no daemon needed
sudo aicapture tui --since 15m --config /etc/aicapture/config.toml
sudo aicapture tui --profile crush --since 1h
```

`tui` is always live and in-memory. It runs the configured probes and metric
pipeline itself, polling every second, so launching `aicapture tui` alone shows
live agent traffic without starting `capture`, using a sink, or persisting
anything. `tui` ignores config `sink` entirely, including invalid or legacy
values; sink validation applies to `capture` and `doctor`. The initial time
window is `15m` by default; `--since` accepts a Go duration or a day suffix
(`d`), and `w`/`F6` cycles `15m` -> `1h` -> `24h`.

Flags: `--config PATH`, `--profile NAME` (repeatable or comma-separated),
`--since DURATION` (default `15m`), and `--reset-connections`.

The htop-inspired header shows request/error/pending/stream/token meters,
average latency and TPS gauges, per-process bars, an REQ/ERR/TOK activity
sparkline, and an `EXT` external-traffic summary. Below it, the dashboard strip
shows latency histograms (TTFT/total), top provider/model traffic, probe
health, active requests, and recent errors; on wide terminals these sit in two
columns, and on narrower terminals they collapse into a compact stack. These
widgets are rendered as cell buffers with Charmbracelet's `ultraviolet`. The
TUI enforces a minimum terminal size of **80x24** and shows a centered resize
message below that, while still letting `q`/`F10` quit.

Tabs are **Live** (scrollable requests with latency bars and detail pane),
**Aggregate** (provider/model latency table with error/TPS bars), **Ops**
(colored probe/progress events), and **Audit** (external traffic flow view
with detail pane and filtering). The status bar shows capture heartbeat age,
probe status, active tab, time window, and filter; the footer shows function-key
shortcuts. The Audit tab renders flows from the live store; the in-process
traffic collector that populates external flows is part of the upcoming agent
observability work (see [Upcoming](#upcoming)).

Keys:

| Key | Action |
| --- | --- |
| `1` / `2` / `3` / `4`, `Tab` / `F2` | Switch Live / Aggregate / Ops / Audit tabs |
| Up / Down, `j` / `k` | Move selection |
| `Enter` / `F8` | Toggle detail pane on Live or Audit tab |
| `/` / `F4` | Filter by provider/model/process or flow host/remote/process (`Enter` applies, `Esc` cancels) |
| `c` | Clear the active filter |
| `w` / `F6` | Cycle window `15m` -> `1h` -> `24h` |
| `s` / `F3` | Cycle aggregate sort `ttft_p95 -> total_p50 -> tps_p50 -> errors -> count` |
| `p` / `F7` | Pause/resume live refresh |
| `r` / `F5` | Reload now |
| `?` / `F1` | Toggle help overlay |
| `q` / `F10` | Quit |

### `aicapture doctor`

```bash
aicapture doctor --config /etc/aicapture/config.toml
aicapture doctor --config /etc/aicapture/config.toml --langfuse-host https://cloud.langfuse.com
```

`--langfuse-host` overrides the Langfuse host for the `langfuse` sink check.
Checks config validity, capabilities (root is OK), `ecapture tls --help` for
`--text-raw`/`--text-source`, resolved `gotls` binaries and configured profile
`gotls` entries, profile executable lookups, and the configured capture
interface when set. Per-sink checks depend on `sink`: `langfuse` performs a
required check of the host and `LANGFUSE_PUBLIC_KEY`/`LANGFUSE_SECRET_KEY`
(never printing key values); `json` emits a required `sink` check that
output goes to stdout with no storage. It exits non-zero when a required check
fails. Missing `gotls` paths and missing profile executables are optional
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
  p50, p95, and max are shown (the dashboard detail pane shows p50/p95/max).
  Coalescing caveat: TCP/OS buffering can put several SSE events in one TLS
  record or packet, so events in the same chunk share a timestamp. Inter-event
  timing is chunk-arrival timing, a lower bound on token generation time.
- `output_tps`: output tokens divided by `generation_ms / 1000`, only for
  streaming rows with positive generation time.
- Token counts: use `usage` values when present in the response
  (`prompt_tokens`/`completion_tokens` or `input_tokens`/`output_tokens`);
  otherwise output tokens are estimated from content as roughly four
  characters per token. Input tokens remain `-` when not present.
- Percentiles use nearest-rank over the window.
- Non-streaming rows have `ttft_ms`, `generation_ms`, `chunks`, gap fields, and
  `output_tps` as null; `headers_ms`, `total_ms`, status, bytes, and token
  counts are still recorded.

Records are produced per exchange (HTTP/1.1 keep-alive requests and HTTP/2
streams are separate records). In the live TUI store, a request becomes visible
as pending when the request body is complete and is upserted when the exchange
finishes or is finalized as `incomplete` after an idle timeout. `capture`
emits completed records to its sink.

See [`docs/ROADMAP.md`](docs/ROADMAP.md) for deferred improvements and follow-up
checks.

## Upcoming

This is the core agent observability release. Follow-up plans add:

- An in-process, profile-scoped eBPF traffic collector for DNS/QUIC/plaintext
  and non-443 external destination auditing, `capture --mode traffic`, and
  traffic records using schema `aicapture.traffic.v1`.
- A btop-style TUI rebuild with Overview, Inference, Requests, Traffic, and
  Capture views, shared number/duration formatting, and profile/engine health
  panels.

## Privacy

`aicapture` never persists request or response bodies, header values, cookies,
API keys, or `Authorization` tokens. Bodies and headers are held in memory only
long enough to extract model, stream flag, usage, stop reason, and error
information, then discarded. Only requests matching configured endpoint
patterns (or the optional any-model JSON rule) are recorded. Records hold only
metadata: timings, sizes, token counts, status/error text, PID/process name,
agent profile name, and probe ops events. The `json` and `langfuse` sinks emit
only those request metadata fields; bodies, header values, and API keys are
never included. Langfuse credentials are read only from the environment.

## Troubleshooting

- **Probe skipped (`probe_skipped`)**: an optional `gotls` binary path is
  missing or could not be spawned, or an optional probe failed during startup.
  The `tls` probe remains required. Fix the profile's `gotls` entry or install
  the needed probe; skipped `gotls` paths are re-checked and started if they
  appear.
- **Unparsed transport (`unparsed`)**: traffic on the capture filter was not
  HTTP/1.1 or HTTP/2 (for example HTTP/3/QUIC or non-HTTP bytes). Such
  connections are counted in memory and rolled up to ops events every 60
  seconds instead of being emitted as request records. View them on verbose
  stderr or in the TUI Ops tab.
- **`ecapture_check` warning / doctor eCapture failure**: verify that
  `ecapture tls --help` advertises `--text-source` and `--text-raw` and that the
  binary is the v2-compatible build. `capture` still attempts to run if the
  check fails, but capture will not work without these flags.
- **Permission errors**: run `capture` or `tui` as root or with the four
  ambient capabilities listed above; `doctor` shows missing capabilities for
  non-root users.
- **Unexpected or missing `agent` in output**: the `agent` field is the matching
  enabled profile name and is empty when no enabled profile matches the
  request's process or its ancestors. Check the profile's `executables`/`cgroup`
  entries and whether the profile is enabled or excluded by `--profile`; run
  `aicapture doctor` to verify profile executable and `gotls` lookups.
- **TLS probe fatal on startup**: inspect stderr/probe logs and run
  `aicapture doctor`; the default `tls` probe must start for capture to run.
