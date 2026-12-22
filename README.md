# aicapture

`aicapture` is a Linux-local, out-of-data-path observer for AI coding agents
such as Crush, Claude Code, OpenCode, Codex, Aider, and Gemini CLI. It
observes decrypted TLS inference API traffic with eCapture and, for agents that
bring their own TLS library, with its own eBPF probes. It records
per-request latency, streaming, token, and error metrics, and attributes each
request to an agent profile. It can also audit external connections of
profiled agents (and their descendants) with a process-scoped eBPF flow
collector that records destinations, DNS names, SNI/HTTP host, bytes,
protocol, and classification.

- `aicapture capture` captures traffic and streams records to the configured
  sink: JSONL on stdout (default) or Langfuse. `--mode inference` (default)
  streams inference records (`aicapture.request.v1`); `--mode traffic` runs
  the flow collector and streams traffic records (`aicapture.traffic.v1`);
  `--mode all` streams both, plus notes on what is and isn't captured
  (`aicapture.event.v1`).
- `aicapture tui` is an interactive live dashboard. It always runs capture
  in-memory, needs no separate `capture` process, and writes no local data.
  `--mode all|inference|traffic` selects which engines run (default `all`).
  Its default initial time window is `15m`.
- `aicapture doctor` checks prerequisites, profiles, kernel/BTF support, and
  configuration.

## Purpose and non-goals

`aicapture` is transparent to the agent: there is no proxy, no MITM CA, no DNS
interception, and no base-URL or environment-variable changes. It observes
traffic after TLS decryption inside the agent and never blocks, modifies, or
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
`/backend-api/codex/responses`, `/v1/messages`, and four Gemini patterns), or any POST JSON body with a `model` string when
`detect_any_model_json` is enabled. Both OpenAI-compatible and Anthropic
streaming (SSE) and non-streaming JSON responses are supported over HTTP/1.1 and
HTTP/2, and so are Responses API turns over WebSockets, as Codex uses them.

## How each agent is read

| Agent | TLS library | Read by |
| --- | --- | --- |
| Claude Code, OpenCode | BoringSSL inside the program | built-in probes (`bundled`) |
| Codex | AWS-LC inside the program | built-in probes (`bundled`) |
| Crush | Go | `ecapture gotls` |
| Aider, Gemini CLI | depends on the Python or Node.js build | `ecapture tls` if it uses the system's OpenSSL |

`aicapture doctor` prints a `coverage:` line for each installed agent. The
built-in probes find the library's functions by their code, because these
programs have no symbols. If a new version of an agent changes too much, its
line says `traffic only`: connections are still visible in the traffic audit,
but there are no requests, tokens, or timings, and none are guessed. New and
updated programs are picked up within seconds. This needs x86-64 and Linux
5.17 or newer; elsewhere the rest works without it.

## Traffic audit

The traffic audit engine is a process-scoped CO-RE eBPF collector loaded
in-process (no separate daemon). It observes TCP and UDP socket lifecycle and
byte/packet counts for enabled profiles and their descendants only; traffic
from disabled or unknown processes is not captured, and no host-wide traffic
is recorded. It seeds already-open sockets for scoped processes at startup so
agents started before `aicapture` are visible. Observation is host-oriented:
scope comes from host `/proc` enumeration and host kernel probes, with no
container/namespace traversal or namespace filter. Containers are not specially
handled; a containerized process visible on the host with a matching
executable may still be observed.

Each flow record includes the profile (`agent`), PID/comm/cgroup, protocol
(`tcp`/`udp`), local and remote addresses, byte and packet counts, first/last
seen times, and classification. The display host is resolved by priority:
TLS SNI or plaintext HTTP `Host`, then a DNS answer mapping for the remote IP,
otherwise empty. `host_source` is `sni`, `http_host`, `dns`, or empty;
`quic_sni` is reserved in the schema but not currently emitted because QUIC
Initial SNI extraction is not implemented. `dns_names` lists names learned for
that flow. A flow is classified `inference` when correlated with a decoded
inference exchange
(`inference_decoded: true`), or when its host matches a configured provider
key or the host portion of an endpoint pattern without decoded correlation
(`inference_decoded: false`, undecoded inference); path-only patterns cannot
classify undecoded flows. Everything else is `other`.

Loopback is excluded from exported flows. The one exception is DNS traffic
(remote port 53, UDP or TCP) from a scoped process to a loopback stub resolver
such as `127.0.0.53` or `127.0.0.11`: it is observed only to parse qnames and
A/AAAA answers for IP-to-name mapping and is never emitted as a flow record.
DNS over HTTPS/TLS is not decoded; those connections appear as ordinary flows
to the resolver, with labels from destination SNI/HTTP Host.

Payload copies are bounded (first client payload bytes up to 1024 bytes, and
DNS-sized receive payloads) and used only transiently to extract DNS qname,
TLS SNI, and plaintext HTTP `Host`; the bytes are discarded after parsing. No
bodies, header values, or URL paths are stored or exported. Flow updates are
emitted on open, at least every 30 seconds while active, and on close or after
an idle timeout (60 seconds). Kernel-side BPF maps and the ring buffer are
bounded; userspace flows are retired after the idle timeout rather than capped
by a fixed table size.

## Requirements

- Linux with Go 1.26.8 or newer to build (no CGO).
- `ecapture` v2 or compatible binary available as `ecapture` (or configured via
  `ecapture_bin`) with pcapng text-source support and `--text-raw` output:
  `ecapture <module> --model text --text-source pcapng --text-raw`.
  The `tls`, `gotls`, and `gnutls` modules are supported for v1.
- Capture privileges: run `capture` or `tui` as root, or grant the service
  `CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN` (kernel 5.8+).
- Traffic audit collector: Linux kernel 5.8+ with readable kernel BTF at
  `/sys/kernel/btf/vmlinux` (CO-RE eBPF, loaded in-process). Observation is
  host-oriented; containers are not specially traversed. `capture --mode
  traffic` and `tui --mode all|traffic` need
  these; `doctor` verifies them as required `kernel` and `btf` checks.
  `capture --mode inference` and `tui --mode inference` run only the eCapture
  inference path.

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

# After a gotls probe or the one for Codex starts, reset the established port-443
# sockets of that program so it reconnects and can be read (same as
# --reset-connections). Requires root/CAP_NET_ADMIN and may abort in-flight
# requests.
reset_connections = false

# Opt-in: capture request/response payload bodies in the TUI's in-memory live
# store (same as tui --capture-payloads). Headers are never captured, and
# payloads are never written to JSONL or sent to Langfuse. Off by default.
capture_payloads = false

# Also recognize any POST JSON request whose body has a "model" string.
detect_any_model_json = false

# Capture sink: "json" (default) or "langfuse".
# json writes one JSON object per line to stdout and diagnostics to stderr.
# langfuse batches trace/generation events to the Langfuse ingestion API and is
# valid only for inference mode; the traffic and all modes reject langfuse.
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
  "/backend-api/codex/responses",   # Codex with a ChatGPT login
  "/v1/messages",
  # plus the four default Gemini patterns (generateContent and
  # streamGenerateContent); setting this list replaces all of the defaults
]

# Optional hostname-to-provider labels, e.g.
# "api.anthropic.com" = "anthropic"
# "api.openai.com" = "openai"
# Unmapped hosts use the hostname itself as provider.
[providers]

# Optional labels for destinations in the traffic export. An entry stands for
# the host and everything below it, and the most specific one wins. Common
# telemetry, code hosting and package hosts are built in.
# "git.example.com" = "code_hosting"
[destinations]

# Langfuse host used when sink = "langfuse". Precedence: --langfuse-host,
# LANGFUSE_HOST, then this value. LANGFUSE_PUBLIC_KEY and LANGFUSE_SECRET_KEY
# are required and read only from the environment (never stored in config).
[langfuse]
host = ""

# Probe processes managed by the supervisor.
[probes]
tls = true        # OpenSSL/BoringSSL probe; required
gnutls = false    # GnuTLS probe; optional
bundled = true    # built-in probes for agents with their own TLS library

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
profile limits attribution and its `gotls` probes; inference traffic from
disabled or unknown processes is still captured with an empty `agent` (`""`).

Traffic audit capture is strictly scoped to enabled profiles and their
descendants. Events for processes that attribute to no enabled profile are
dropped without creating a flow or DNS mapping, and every traffic record's
`agent` is a matching enabled profile name. Disabling a profile or passing
`--profile` also limits which processes the flow collector observes.

**Go TLS (`gotls`) caveat:** `ecapture gotls` uses pcapng packet capture and
needs the TLS handshake to decrypt a connection. Connections opened before the
`gotls` probe starts, or long-lived keep-alive connections reused by an
already-running Go process (for example Crush), may be missed until that process
opens a new TLS connection (restarting the target process forces this). Pass
`--reset-connections` to `capture` or `tui` (or set `reset_connections = true`)
to reset matching established port-443 sockets owned by configured `gotls`
binaries after their probe starts; this forces reconnects but aborts in-flight
requests and requires root/`CAP_NET_ADMIN`. The same goes for a Codex that was
already running, because HTTP/2 and WebSockets can only be read from their
start. Claude Code and OpenCode are readable from their next request.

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
The unit sets `LimitMEMLOCK=infinity` for the eBPF flow collector and runs
`aicapture doctor` as `ExecStartPre` so missing kernel 5.8+/BTF support is
caught before startup. Use `capture --mode traffic` to stream the traffic audit
JSONL sink, or run `aicapture tui` interactively for live inference and
traffic views.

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
sudo aicapture capture --mode traffic --config /etc/aicapture/config.toml
sudo aicapture capture --mode all --config /etc/aicapture/config.toml   # both in one stream
sudo aicapture capture --profile crush --profile claude
sudo aicapture capture --verbose   # or -v: startup info, probe logs, ops, heartbeats
sudo aicapture capture --reset-connections   # reset existing :443 sockets of gotls binaries
aicapture capture --sink json --config /etc/aicapture/config.toml
sudo aicapture capture --sink langfuse --config /etc/aicapture/config.toml --langfuse-host https://cloud.langfuse.com
```

Flags:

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
- `--reset-connections`: reset existing port-443 sockets owned by configured
  `gotls` binaries and by Codex after probe startup.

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
See [Traffic audit](#traffic-audit) for scoping, host resolution, and privacy.

Sinks:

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
  name is included in trace metadata (`agent`) and generation metadata. Its
  state stays in memory. During an outage each batch is retried for up to 15
  minutes while up to 10,000 further requests wait in memory. Requests that are
  given up, don't fit, or are rejected by Langfuse are counted on stderr.

### JSONL schemas

Inference JSONL (`capture --mode inference --sink json`, schema
`aicapture.request.v1`) keeps the existing request metadata fields (timings,
status, bytes, token counts, model, provider, endpoint, PID/process name, error
text, and additive `agent`). See [Metric definitions](#metric-definitions).

Traffic JSONL (`capture --mode traffic`, schema `aicapture.traffic.v1`) emits
one upsert record per flow update. `dns_names` is always a JSON array (empty
when no names are known). `host_source` is `sni`, `http_host`, `dns`, or empty;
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

Events (`capture --mode all` only, schema `aicapture.event.v1`) say how complete
the rest is. Every event has `time`, `type`, `agent` (empty if unknown) and a
readable `detail`.

- `coverage`: how much can be seen of an agent has changed. `coverage` is
  `decoded` (requests are read) or `traffic_only` (only connections are seen).
- `data_loss`: something is missing. `source` is `capture` (missed while
  watching) or `export` (seen, but not written), `code` gives the kind, and
  `count` and `bytes` the amount where known.

```json
{"schema":"aicapture.event.v1","time":"2026-01-01T10:00:00Z","type":"coverage","agent":"codex","detail":"bundled:codex: /usr/bin/codex","coverage":"decoded"}
{"schema":"aicapture.event.v1","time":"2026-01-01T10:05:00Z","type":"data_loss","agent":"codex","detail":"4096 bytes missing from captured traffic","source":"capture","code":"data_lost","count":1,"bytes":4096}
```

### `aicapture tui`

```bash
sudo aicapture tui                              # live capture, in-memory, no daemon needed
sudo aicapture tui --mode traffic --since 15m --config /etc/aicapture/config.toml
sudo aicapture tui --mode inference --profile crush --since 1h
```

`tui` is always live and in-memory. It runs the inference probes and/or the
eBPF flow collector itself, polling every second, so launching `aicapture tui`
alone shows live agent traffic without starting `capture`, using a sink, or
persisting anything. `--mode all` (default) runs both engines, `--mode
inference` runs only inference capture (traffic views show a disabled
placeholder), and `--mode traffic` runs only the flow collector (inference
views show a disabled placeholder). `tui` ignores config `sink` entirely,
including invalid or legacy values; sink validation applies to `capture` and
`doctor`, and a `langfuse` config does not make `tui --mode traffic` fail. The
initial time window is `15m` by default; `--since` accepts a Go duration or a
day suffix (`d`), and `w`/`F6` cycles `15m` -> `1h` -> `24h`.

Flags: `--config PATH`, `--profile NAME` (repeatable or comma-separated),
`--mode all|inference|traffic` (default `all`), `--since DURATION` (default
`15m`), `--reset-connections`, and `--capture-payloads`.

The TUI is a btop-inspired full-screen interface with a persistent frame:

- **Top bar**: `aicapture` brand, numbered view presets `1 Overview`,
  `2 Inference`, `3 Requests`, `4 Traffic`, `5 Capture` with the active view
  highlighted, a wall clock, a mode badge (`mode:all`, `mode:inference`, or
  `mode:traffic`), and a `paused` badge when refresh is paused.
- **Status strip**: enabled profiles with matched (`*`) and probe-state
  indicators, compact engine health such as `tls=running`, `gotls:1=ok`, and
  `flow=ok` (full gotls paths remain in Capture; probe states are used when
  engine statuses are unavailable), capture heartbeat age, the active window
  label (`15m`, `1h`, `24h`), and the active filter. Window and filter are
  prioritized on narrow terminals.
- **Content**: one of the five views below. Traffic lays its summary beside
  the flow list on wide terminals; narrower terminals stack panels, cap rows
  to the terminal height, and truncate cells to fit.
- **Footer**: context key hints for the active view, including `q quit`. The
  `?`/`F1` help overlay lists every key, including `Esc` to close help and
  `Ctrl+C` to quit.

The TUI enforces a minimum terminal size of **80x24** and shows a centered
resize message below that. While the resize message is displayed only
`q`/`F10`/`Ctrl+C` quit; other keys leave the view, selection, filter, and
window unchanged, and the previous state returns when the terminal is resized
back.

Views:

- **Overview**: global meters (requests, errors, streams, pending, bytes,
  tokens, TTFT, TPS), per-agent rows (matched, active requests, req/min,
  tok/s, TTFT p50, error %, traffic/min), colored request/error/token/TTFT
  sparklines (full-width, expanding to multi-row area plots on tall terminals),
  top providers/models, top external endpoints, and a capture health strip.
- **Inference**: sortable aggregate table per agent/provider/model/stream with
  count, err%, TTFT p50/p95, total p50/p95, TPS p50, tokens in/out, and (on
  wide terminals) error, latency, and throughput bars, plus colored TTFT and
  total latency histograms with wider severity-colored bars. Top
  providers/models and top external endpoints are shown on Overview rather
  than duplicated here.
- **Requests**: newest-first live request list (time, agent,
  provider/model, stream marker, status, TTFT, total, tokens, error marker)
  with selection, filtering, and an Enter-opened request detail view showing
  identity, endpoint, timing waterfall (headers, TTFT, generation, total), gaps
  p50/p95/max, tokens (reported vs estimated), and status/error. With
  `--capture-payloads` (or `capture_payloads = true`) the detail view also
  shows the request and response payload bodies, captured in memory only and
  never headers or exported to sinks.
- **Traffic**: newest-first audit flow list (time, agent, host or IP:port,
  protocol, classification, bytes in/out, new marker) with filtering and a
  side summary (top endpoints, per-agent bytes, and an undecoded-inference
  warning). Details show host signals (`dns_names`, SNI/HTTP Host, source),
  local/remote address, pid/comm/cgroup, first/last seen, bytes/packets, and
  classification (`inference`, `inference (undecoded)`, or `other`).
- **Capture**: configured profiles (name, enabled, executables, gotls paths,
  matched pids, probe state, last error), engine status badges
  (`tls`/`gotls`/`gnutls`/`flow`), summary counters (unparsed ops,
  unattributed requests, probe statuses), and the filterable, selectable
  newest-first ops log (filter matches level, probe, code, and message).

The TUI is live-only and in-memory: it reads snapshots from the live store,
refreshes once per second, and never writes to a sink or keeps local history.
In `--mode inference` the Traffic view and in `--mode traffic` the Inference
and Requests views render a clear disabled placeholder, while Overview and
Capture remain available. The initial window is `15m` and `w`/`F6` cycles
`15m` -> `1h` -> `24h`.

Displayed metrics use one shared compact formatter (raw JSONL/Langfuse values
are unchanged): durations like `850µs`, `12.01ms`, `2.51s`, `1m2s`; bytes like
`512B`, `12.4KiB`; counts like `998`, `1.25k`, `1.2M`; rates like
`182 tok/s`; and percentages like `0.4%` or `<0.1%`.

Keys:

| Key | Action |
| --- | --- |
| `1`..`5` | Switch to Overview / Inference / Requests / Traffic / Capture |
| `Tab` / `Shift+Tab`, `F2` | Cycle views |
| Up / Down, `j` / `k`, PgUp / PgDn | Move selection; scroll full-screen request detail when open |
| `Home` / `End` | Jump request detail to top / bottom |
| `Enter` / `F8` | Open full-screen request detail (Requests); toggle detail pane (Traffic) |
| `/` / `F4` | Filter active view (`Enter` applies, `Esc` cancels) |
| `c` | Clear the active filter |
| `w` / `F6` | Cycle window `15m` -> `1h` -> `24h` |
| `s` / `F3` | Cycle sort `ttft_p95 -> total_p50 -> tps_p50 -> errors -> count` (Inference) |
| `p` / `F7` | Pause/resume view refresh (capture continues) |
| `r` / `F5` | Refresh now |
| `?` / `F1` | Toggle help overlay |
| `Esc` | Close help or request detail overlay |
| `q` / `F10` / `Ctrl+C` | Quit |

### `aicapture doctor`

```bash
aicapture doctor --config /etc/aicapture/config.toml
aicapture doctor --config /etc/aicapture/config.toml --langfuse-host https://cloud.langfuse.com
```

`--langfuse-host` overrides the Langfuse host for the `langfuse` sink check.
Checks config validity, capabilities (root is OK), kernel release (`kernel`
required check: major.minor 5.8 or newer for the flow collector), kernel BTF at
`/sys/kernel/btf/vmlinux` (`btf` required check), `ecapture tls --help` for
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
  count captured bytes only. In the TUI these requests are marked `?`.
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

## Privacy

`aicapture` never persists request or response bodies, header values, cookies,
API keys, `Authorization` tokens, or URL paths/queries for non-inference
traffic. Inference bodies and headers are held in memory only long enough to
extract model, stream flag, usage, stop reason, and error information, then
discarded. Only inference requests matching configured endpoint patterns (or
the optional any-model JSON rule) are recorded. Inference records hold only
metadata: timings, sizes, token counts, status/error text, endpoint path,
PID/process name, agent profile name, and probe ops events.

The traffic audit collector is scoped to enabled profiles and descendants and
exports only flow metadata: agent/profile, PID/comm/cgroup, protocol, local
and remote addresses, resolved host name and source (`sni`, `http_host`, `dns`,
or empty; `quic_sni` is reserved in the schema but not yet emitted), `dns_names`,
byte and packet counts, timings, classification, and `inference_decoded`. To
extract names, the BPF program copies only bounded first-payload/DNS-sized
bytes into userspace; they are parsed for DNS qname, TLS SNI, and plaintext
HTTP `Host` and then discarded, never stored or exported. Loopback DNS answers
observed for IP-to-name mapping are held in memory only and are never emitted
as flows. The
`json` and `langfuse` sinks emit only the metadata fields described above;
bodies, header values, paths, and API keys are never included. Langfuse
credentials are read only from the environment.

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
  stderr or in the TUI Capture view ops log.
- **Missing data (`data_lost`, `capture_error`)**: eCapture dropped some of the
  traffic, usually because the machine was busy. The affected requests say so
  in `capture_error`, and later requests on the connection are still recorded.
  A chunk counts as lost once it is two seconds late.
- **`traffic_lost`, `processes_unwatched`**: the traffic collector missed socket
  events, so byte counts can be too low, or there were more processes than it can
  watch (32,768).
- **`connection_unreadable`**: the missing data included HTTP/2 headers, which
  later headers depend on, or the boundary between WebSocket messages. Requests on that connection are hidden until the
  agent opens a new one, because their values could be wrong.
- **`connection_joined`**: an agent was already connected when capture started.
  HTTP/1 connections are readable from the next request, others once the agent
  reconnects (see `--reset-connections`).
- **Compressed bodies**: gzip, deflate, brotli, and zstd are decoded for POST
  requests, up to 64 MiB per body, 8 MiB per captured chunk, and 64 bodies at a
  time. Beyond that, or with another encoding, status, sizes, and timings are
  still recorded and `capture_error` gives the reason.
- **`ecapture_check` warning / doctor eCapture failure**: verify that
  `ecapture tls --help` advertises `--text-source` and `--text-raw` and that the
  binary is the v2-compatible build. `capture` still attempts to run if the
  check fails, but capture will not work without these flags.
- **Permission errors**: run `capture` or `tui` as root or with the four
  ambient capabilities listed above; `doctor` shows missing capabilities for
  non-root users.
- **Traffic collector failure / doctor `btf` or `kernel` failure**: the flow
  collector requires Linux kernel 5.8+ and readable kernel BTF at
  `/sys/kernel/btf/vmlinux`. `capture --mode traffic` exits non-zero on BPF
  load/BTF/permission failure; in `tui --mode all`, inference capture continues
  in a degraded state while the flow engine status shows the error. Verify with
  `aicapture doctor` and check `/sys/kernel/btf/vmlinux`.
- **Missing or wrong host names in traffic audit**: hosts come from TLS SNI,
  plaintext HTTP `Host`, then DNS answers for port 53 (including loopback stub
  resolvers, used only for mapping and never exported as flows). DNS over
  HTTPS/TLS is not decoded, and QUIC Initial SNI extraction is not implemented
  (`quic_sni` is reserved in the schema but not emitted), so QUIC flows
  generally have an empty host unless resolved by DNS. Only enabled profile
  processes and descendants are observed.
- **Unexpected or missing `agent` in output**: the `agent` field is the matching
  enabled profile name and is empty when no enabled profile matches the
  request's process or its ancestors. Check the profile's `executables`/`cgroup`
  entries and whether the profile is enabled or excluded by `--profile`; run
  `aicapture doctor` to verify profile executable and `gotls` lookups.
- **TLS probe fatal on startup**: inspect stderr/probe logs and run
  `aicapture doctor`; the default `tls` probe must start for capture to run.
