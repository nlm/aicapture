# aicapture redesign: agent observability with a btop-style TUI

Date: 2026-12-21

## Intent and why

aicapture becomes a Linux-local observer of AI coding agents on this machine
(Crush, Claude Code, OpenCode, Codex, and others), answering two questions:

1. **Inference observability (primary).** How are my agents using inference
   APIs? Token usage, TTFT, total latency, streaming pace, request and call
   counts, errors, per agent, provider, and model, across several agents at
   once.
2. **External traffic audit (secondary).** What other internet endpoints are
   those agents contacting, for security and audit reasons: destinations,
   DNS names, SNI/HTTP host, bytes, protocol, process attribution.

The interface is a btop-inspired full-screen terminal UI with several views,
replacing the current htop-like tabs. The tool stays transparent and
out-of-data-path: no proxy, no MITM CA, no agent reconfiguration, metadata
only, never blocks, modifies, or replays traffic. Profiles give each coding
agent a name and sensible defaults so multiple agents are observed together.

The product surface is redefined: the SQLite sink and `aicapture report` are
removed; `capture` has explicit modes (AI inference traffic vs other traffic);
`tui` is live-only and the primary interface; local persistence and history
across runs are gone (streaming sinks remain for export).

Success looks like: run `aicapture tui` as root (or with the required
capabilities), start or use any number of coding agents, and get a live
overview of inference performance per agent plus an audit view of every
external endpoint the profiled agents contact; run `aicapture capture --mode
inference` or `--mode traffic` to stream records as JSONL (or Langfuse for
inference); `aicapture doctor` verifies all prerequisites including the new
flow collector.

## Feature categories

1. **Inference analytics**: agent-attributed requests, models, tokens, TTFT,
   latency, throughput, errors, streaming detail, gaps, live feed.
2. **External traffic audit**: process-scoped connection and DNS metadata,
   host resolution (DNS / SNI / HTTP Host / QUIC SNI), bytes, classification
   (inference vs other), undecoded inference detection.
3. **Profiles and scoping**: built-in agent profiles plus user profiles;
   executable matching, descendants, gotls binaries, endpoint and provider
   overrides.
4. **Capture modes and sinks**: `inference`, `traffic`, and `all` (TUI);
   JSONL and Langfuse sinks; SQLite sink removed.
5. **TUI views and interaction**: five btop-style views with persistent
   header, status strip, footer hotkeys, help overlay, filters, pause, time
   windows, sorting.
6. **Health and diagnostics**: probe and collector status, profile
   match/liveness, ops events, doctor checks.
7. **Removed surface**: SQLite store/sink, `report`, attach/db flags and env,
   retention config, database docs.

## Goals

- Attribution of traffic to agent profiles, with multiple profiles active at
  once.
- Keep existing inference metrics and parsing: OpenAI-compatible and
  Anthropic endpoints, HTTP/1.1 and HTTP/2, SSE and non-streaming JSON,
  provider/model, headers/TTFT/generation/total timing, chunks, gaps, tokens
  reported or estimated, TPS, errors, incomplete rows.
- Add a process-scoped eBPF flow collector that observes all external
  connections from profiled processes and descendants: TCP and UDP, including
  TLS on any port, plaintext HTTP, QUIC, and DNS. See "Capture architecture".
- Scoped traffic capture only (no host-wide capture).
- TUI: responsive full-screen layout, minimum 80x24, live in-memory data,
  five views, btop-style persistent frame and graph widgets.
- Clean removal of SQLite and report; config, CLI, doctor, docs, and tests
  updated together.

## Non-goals

- In the data path: no proxy, no MITM CA, no DNS interception, no blocking,
  modifying, or replaying.
- Persisting content: no prompt or response bodies, no Authorization/API keys,
  no cookies or arbitrary headers, no URL paths or query strings for
  non-inference traffic.
- Durable local history, `--attach`, cross-session queries, web dashboard,
  alerting, cross-machine aggregation, Windows/macOS.
- Agents running inside containers, devcontainers, or other non-host
  namespaces: only host-namespace processes visible in `/proc` on the host
  are discovered and captured.
- Inference metrics beyond eCapture-decrypted TLS matching the global
  `filter` (default `tcp port 443`): no plaintext HTTP or localhost/loopback
  inference endpoints (Ollama, LiteLLM), and no decryption for TLS stacks
  eCapture cannot hook. Non-443 inference is enabled only by editing
  `filter`; undecrypted inference-host traffic appears as audit or undecoded
  inference.
- Host-wide traffic capture. The eBPF flow collector is strictly scoped to
  enabled profiles and descendants; the existing eCapture inference probes
  remain host-wide by nature (attribution is by profile match).
- Decrypting HTTP/3/QUIC payloads for inference metrics. QUIC appears in audit
  flows only (best-effort SNI), not in inference analytics.
- Expanding eCapture's TLS stack coverage beyond what eCapture supports.

## Anti-goals

- Requiring the agent to be reconfigured or restarted to point at a proxy.
- Silently hiding traffic or attribution gaps: traffic to known inference
  hosts that was not decoded must be flagged as undecoded, and the Capture
  view must show collector/probe failures explicitly.
- Host-wide packet sniffing or unbounded in-memory growth.
- Keeping SQLite/report compatibility shims after removal.

## Constraints and findings

- Existing eCapture constraints still hold: eCapture is consumed as a spawned
  CLI; `--model text --text-source pcapng --text-raw`; probes per TLS stack
  (`tls` for OpenSSL/BoringSSL, `gotls` per Go binary, `gnutls`); statically
  linked or unsupported TLS stacks may not hook; privileges via root or
  `CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN`; kernel 5.8+.
- eCapture v2.12 (checked locally) has modules tls, gotls, gnutls, nspr,
  bash, zsh, mysqld, postgres. It has no general network-flow module, so the
  audit collector must be new.
- Current the audit data (`external_traffic`) comes only from eCapture probe
  records, so it sees only decrypted-hook-visible TLS matching the pcap filter
  (default `tcp port 443`), not DNS, QUIC, plaintext, or non-443 traffic.
- Current config is global (interface, filter, pid/cgroup, endpoint_patterns,
  providers, probes.gotls); there is no profile concept. Current TUI reads
  via SQLite (in-memory in live mode, file in attach mode).
- Target machine observations: `crush` is a Go ELF (needs `gotls`);
  `claude`, `opencode`, `codex` are ELF binaries (Bun/Node/Rust-based; `tls`
  probe where the linked TLS library is supported; flow audit always works).
- BTF is present (`/sys/kernel/btf/vmlinux`, kernel 7.0 here). New Go
  dependency for the collector: `cilium/ebpf` with `bpf2go`, CO-RE, embedded
  BPF objects, no CGO.
- Existing inference parser/metrics tests and behavior are retained; current
  SQLite aggregation SQL (percentiles, etc.) must be reimplemented in Go for
  the in-memory store.

## Approaches considered

### Audit traffic source

- **A. Reuse eCapture TLS probes only.** Minimal work, but blind to DNS,
  QUIC, plaintext, and non-443/unsupported-stack traffic. Fails the audit goal.
- **B. Add a process-scoped eBPF flow collector alongside eCapture.** (chosen)
  Socket/flow metadata for all external connections of profiled process
  trees, with DNS/SNI/Host extraction and process attribution. Keeps eCapture
  for decrypted inference metrics.
- **C. Whole-host packet capture with attribution.** Heavy overhead, racy
  attribution for short-lived flows, and violates the scoped-capture goal.

### Inference payload source

- **Keep eCapture** (chosen): already handles OpenSSL/BoringSSL/GnuTLS/Go TLS
  uprobes and decrypts without a proxy.
- **Own TLS uprobes**: duplicates harder maintenance (ABI/offsets across
  libraries and Go versions) for no gain.
- **Agent instrumentation or proxy**: requires changing agents, anti-goal.

### Persistence

- **SQLite local history + report** (current): dropped by request.
- **Live-only in-memory TUI + streaming sinks** (chosen): matches removal of
  SQLite sink and `report`; JSONL and Langfuse remain for export.

### TUI approach

- **Incrementally add tabs to current TUI**: weak fit for btop-style views
  and the new traffic/agents data.
- **btop-inspired view/preset rework reusing Bubble Tea + ultraviolet**
  (chosen): keep the rendering stack and widget helpers, replace the tab
  model with five views and a persistent frame.

## Decisions

Decided with the user:

- Two domains, inference first, other external traffic second.
- Remove SQLite sink and `report`.
- `capture` has modes: AI inference traffic or other traffic.
- Per-agent profiles with sensible defaults, observing multiple agents.
- btop-inspired full-screen TUI with several views and categorized features.
- Capture architecture B: eCapture remains for decryption; new eBPF flow
  collector for audit.
- Host-namespace processes only; container/namespace agents out of scope.
- Inference capture sticks with eCapture TLS and the global `filter` for now.
- Standard Go duration formatting in the TUI (`time.Duration.String()`)
  rounded to at most two decimal places in the displayed unit (`12.01ms`,
  `2.51s`, `1m2s`), with compact units for other metrics.

Calls made here (can be overridden):

- Remove SQLite entirely, not only the sink: store package, `--db`,
  `--attach`, `AICAPTURE_DB`, `db_path`, `retention_days`, report code, and
  the `modernc.org/sqlite` dependency. TUI data lives in a new in-memory
  store. `json` and `langfuse` sinks stay; `capture` default sink becomes
  `json`.
- Five TUI views (Overview, Inference, Requests, Traffic, Capture), keys
  `1`-`5`, persistent status bars, Live/Aggregate merged into
  Requests/Inference, Ops merged into Capture.
- `capture --mode` defaults to `inference`; `tui --mode` defaults to `all`.
- Profile config schema and shipped defaults below.
- Inference capture records all recognized inference requests; `agent` is the
  matching enabled profile or `"unattributed"`. Traffic capture is strictly
  scoped to enabled profiles and descendants.
- Traffic records use schema `aicapture.traffic.v1`; inference records keep
  `aicapture.request.v1` with an additive `agent` field.
- TUI is live-only; the default initial window is `15m`, cycling `15m` ->
  `1h` -> `24h`.

## Configuration

Paths: config only. `--config`, `AICAPTURE_CONFIG`, then root
`/etc/aicapture/config.toml` or non-root `$XDG_CONFIG_HOME/aicapture/config.toml`
(fallback `~/.config`). State/db path resolution is removed.

TOML shape (existing flat keys retained where still meaningful):

```toml
interface = ""            # eCapture TC interface; "" lets eCapture choose
filter = "tcp port 443"   # eCapture pcap filter
ecapture_bin = "ecapture"
verbose = false
reset_connections = false
detect_any_model_json = false

# "json" (default) or "langfuse". langfuse is valid only for inference mode.
sink = "json"

# Global inference endpoint patterns; profiles may override.
endpoint_patterns = [
  "/v1/chat/completions",
  "/v1/completions",
  "/v1/responses",
  "/v1/messages",
  "/v1beta/models/*",
]

# Global host-to-provider labels; profiles may merge/override.
[providers]
"api.anthropic.com" = "anthropic"
"api.openai.com" = "openai"
"generativelanguage.googleapis.com" = "google"
"openrouter.ai" = "openrouter"
"api.groq.com" = "groq"
"api.mistral.ai" = "mistral"
"api.deepseek.com" = "deepseek"
"api.x.ai" = "xai"
"api.together.xyz" = "together"
"api.cohere.com" = "cohere"

[langfuse]
host = ""

[probes]
tls = true                # global OpenSSL/BoringSSL probe
gnutls = false            # global GnuTLS probe
# gotls binaries come from profiles

# Profiles merge field-by-field over built-ins of the same name.
[profiles.crush]
enabled = true
executables = ["crush"]
gotls = ["crush"]         # names resolved on PATH or absolute paths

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

# Custom example:
# [profiles.myagent]
# enabled = true
# executables = ["myagent", "/opt/myagent/bin/*"]
# gotls = []
# cgroup = ""             # optional cgroup v2 path restriction
# endpoints = []          # optional per-profile override; empty inherits global
# providers = {}          # optional extra/override host labels
```

Profile semantics:

- `executables`: basenames or path globs; matched against the process
  executable path (and argv[0] script path for interpreter-wrapped agents,
  best effort). Matching processes and all descendants inherit the profile.
- `cgroup`: optional cgroup v2 subtree selector, OR-ed with `executables`:
  a process in that subtree belongs to the profile even if its executable
  does not match. Descendants inherit.
- Resolution when several profiles match: the deepest cgroup path, then the
  more specific executable pattern (exact path over glob), then profile name
  order.
- Built-in profiles always exist; user entries with the same name override
  fields. Unknown profiles are allowed.
- `gotls`: paths or names resolved on PATH; these are added to the gotls
  probe set (eCapture needs an exact ELF path; resolution occurs at startup
  and on file change as today). If `gotls` is omitted or empty for a profile,
  matched executable ELFs detected as Go (`debug/buildinfo`) are auto-added.
  A non-empty list is used as given.
- Global `pid`/`cgroup_path` and `probes.gotls` are removed (replaced by
  profile scoping and profile `gotls`).
- Built-in defaults must cover the known agents above; users override or add
  profiles for their own agents.

## CLI

Commands: `capture`, `tui`, `doctor`, `version`. `report` is removed.

```
aicapture capture [--mode inference|traffic] [--profile NAME]...
                  [--sink json|langfuse] [--langfuse-host URL]
                  [--config PATH] [--verbose|-v] [--reset-connections]

aicapture tui [--mode all|inference|traffic] [--profile NAME]...
              [--since 15m|1h|24h] [--config PATH] [--reset-connections]

aicapture doctor [--config PATH] [--langfuse-host URL]
```

- `--profile` is repeatable (also accept comma-separated). If given, only
  those profiles are enabled for this run; unknown names are an error.
  Disabling a profile limits attribution, its gotls probes, and traffic
  capture, but does not hide its inferred requests: inference capture still
  records all recognized requests, labeling non-enabled/unknown processes as
  `unattributed`.
- `capture` modes:
  - `inference` (default): eCapture probes + pipeline + inference sink
    (`json` or `langfuse`). No flow collector needed; agent attribution uses
    pid/comm matching against enabled profiles.
  - `traffic`: eBPF flow collector only + JSONL traffic sink on stdout.
    `--sink langfuse` is rejected in traffic mode.
- `tui` modes: `all` (default) runs both engines in-process; `inference` or
  `traffic` runs one and the other views show a clear disabled placeholder.
  The TUI never writes sinks: it ignores config `sink` (no `--sink` flag) and
  feeds only the in-memory live store. `sink` and its validation apply to
  `capture`; a `langfuse` config does not make `tui --mode traffic` fail.
- `capture --sink json` writes one JSON object per line to stdout; diagnostics
  and ops go to stderr. `langfuse` behaves as today, adding agent identity to
  emitted trace metadata. The previous compact request line sink is dropped.
- Remove flags and env: `--db`, `AICAPTURE_DB`, `--attach`, `--foreground`
  stays if still useful (it is currently a no-op default), `report`.

## Capture architecture

Three collectors/engines plus shared attribution:

### 1. Profiles and attribution

A profile runtime layer loads built-ins + config, resolves executables, and
maintains a pid-to-profile map (including descendants) from `/proc` at startup
and process exec/exit events. It also supplies:

- enabled profile list and gotls ELF paths to the eCapture supervisor;
- provider/endpoint resolution per profile (profile override else global);
- profile status (matched pids, commands, probe state) to the TUI and doctor.

For inference records, `agent` is the profile matched to the record's
pid/pname, or `"unattributed"` when none matches. For traffic records, only
pids belonging to enabled profiles (or their descendants) are captured.

### 2. Inference engine (existing, extended)

Keep the eCapture supervisor, probes, record parser, HTTP stream reassembler,
metrics extractor, stream/JSON sinks, Langfuse mapping, connection reset, and
pipeline behavior. Changes:

- add `Agent` to the inference record and persistence/export schemas;
- gotls target list comes from profiles;
- remove SQLite/store path from the pipeline; `capture` events go to the
  configured sink, while TUI-run events go only to the in-memory live store
  (never to sinks);
- inference capture records all recognized requests (eCapture probes are
  host-wide); `agent` is the matching enabled profile or `unattributed`;
- flow tracking for audit is replaced by the flow collector's data (the old
  probe-record-derived external flows are dropped).

### 3. Traffic audit collector (new, `cilium/ebpf`, in-process)

Process-scoped eBPF programs loaded in-process (CO-RE, embedded BPF object
built with bpf2go into generated Go files):

- Trace socket lifecycle and I/O (`connect`, send/recv paths, close, UDP
  sends) with process identity and the exec/exit tracepoints used for scoping.
  Filter in-kernel to scoped pid/cgroup set where possible to avoid host-wide
  overhead. Seed already-open sockets at startup via socket iteration or
  /proc-based socket discovery so agents started before aicapture are seen.
- Emit via ring buffer to userspace: flow start/update/close, byte/packet
  counts, and bounded copies of the first client payload bytes needed only to
  parse names (DNS query/response, TLS ClientHello SNI, QUIC Initial SNI
  best-effort, plaintext HTTP `Host`). Payload copies are discarded after
  parsing and never stored or exported.
- Userspace flow table keyed by (profile, pid, protocol, local, remote);
  aggregate bytes/packets, first/last seen. Resolve a display host by
  priority: SNI / QUIC SNI / HTTP Host, then DNS response mapping (A/AAAA),
  else empty; keep `dns_names` list and `host_source`.
- Loopback is excluded from exported flows, with one exception: DNS traffic
  (remote port 53, UDP and TCP) between a scoped process and a loopback stub
  resolver (for example systemd-resolved at 127.0.0.53 or container embedded
  DNS at 127.0.0.11) is observed solely to parse qnames and A/AAAA answers
  for IP-to-name mapping and is never exported as a flow. DNS over HTTPS/TLS
  is not decoded; those flows appear as ordinary flows to the resolver host,
  and destination host labels come from destination SNI/Host.
- Correlate with inference streams by 5-tuple/pid when the inference engine
  runs, marking flows as inference and setting `inference_decoded`. Without
  correlation, a destination whose host matches a `[providers]` key or the
  host portion of a global/profile endpoint pattern (exact or glob) is
  marked `inference` with `inference_decoded=false` (undecoded); path-only
  patterns cannot classify undecoded flows; everything else is `other`.
- External means any non-loopback remote address. Only configured enabled
  profiles and descendants are in scope.
- Emit flow updates to the live store continuously; for JSONL sink, emit an
  upsert record on flow open, at least every 30s while active, and on
  close/idle timeout so long-lived connections are visible.
- Failure handling: BPF load/permission/BTF errors surface as an ops event
  and a persistent error status in the Capture view and doctor. In
  `capture --mode traffic`, collection failure exits non-zero. In TUI `all`
  mode, inference continues in a visibly degraded state.

### 4. Live in-memory store (new)

Replaces SQLite for the TUI:

- Accepts inference request updates (pending + finished), traffic flow
  updates, ops events, profile/probe status.
- Time-bucketed aggregates for windows 15m, 1h, 24h (nearest-rank p50/p95 as
  today): per agent, provider, model, stream: count, errors, TTFT/total/gap
  percentiles, TPS, tokens in/out. Traffic aggregates: per agent/endpoint
  bytes, counts, classification.
- Bounded retention (max 24h and an overall cap; evict oldest first) with the
  exact memory structure left to the builder.
- TUI reads snapshots; no SQL dependency.

## TUI design

Keep Bubble Tea (alt screen) and ultraviolet cell-buffer widgets, restyled as
a btop-like frame:

- Persistent top bar: brand, numbered view presets with active highlight,
  clock, mode badge (`all`/`inference`/`traffic`), paused badge.
- Status strip: enabled profiles with match/probe dots, engine health
  (`tls`, `gotls:N`, `gnutls`, `flow`), window label, active filter.
- Content area with rounded bordered panels, colored bars/graphs, responsive
  columns collapsing on narrower terminals; minimum 80x24 with the existing
  centered resize message and quit keys.
- Footer: context key hints; `?`/`F1` opens the help overlay.

### Views

1. **Overview** (btop-style pulse of everything)
   - Per-agent rows/cards: matched status, active requests, req/min,
     tok/s, TTFT p50, error %, traffic bytes/min.
   - Global meters: requests, tokens in/out, errors, active streams.
   - Sparklines: requests/errors, tokens, TTFT; top providers/models; top
     external endpoints; capture health strip.
2. **Inference** (aggregate analytics)
   - Table per agent/provider/model/stream: count, err%, TTFT p50/p95, total
     p50/p95, tok/s, gap p50/p95, tokens in/out; selectable, sortable via
     `s`; latency histograms (TTFT, total) and throughput/pulse graphs.
3. **Requests** (live feed + detail)
   - Newest-first request list: time, agent, provider/model, stream marker,
     status, TTFT, total, tokens, error marker. Filterable.
   - Detail pane (`Enter`/`F8`): identity (agent, pid/name, endpoint,
     provider/model, stream), timing waterfall (headers, TTFT, generation,
     total), gaps p50/p95/max, tokens (reported vs estimated), status/error.
4. **Traffic** (security/audit)
   - Newest-first flow list: time, agent, host or IP:port, protocol,
     classification (inference, inference undecoded, other), bytes in/out,
     flows/count. Filter by agent/host/ip/classification.
   - Detail pane: host signals (`dns_names`, SNI, HTTP Host, source),
     local/remote address, pid/comm/cgroup, first/last seen, bytes/packets,
     correlated inference count.
   - Side/summary emphasis: top endpoints, new/unseen endpoints (first seen
     during session), per-agent totals, undecoded inference warnings.
5. **Capture** (profiles + health + ops)
   - Profiles: name, enabled, executables, matched pids, gotls paths, probe
     status.
   - Engine status: capture mode, `tls`/`gotls`/`gnutls`/flow collector state
     and errors, unparsed counts, unprofiled inference warnings.
   - Ops event log (colored, scrollable), merging the old Ops view.

### Number and duration formatting

Displayed metrics use compact human formats with limited decimals (trailing
zeros trimmed); raw values stay unchanged in JSONL and Langfuse:

- Durations: round the `time.Duration` to at most two decimal places in the
  unit Go will print (`d < 1ms`: 10ns; `< 1s`: 10µs; `>= 1s`: 10ms), then use
  standard Go `time.Duration.String()` output: `850µs`, `12.01ms`, `2.51s`,
  `1m2s`, `1h2m3s`. Clock labels (wall-clock times) stay `HH:MM:SS`; window
  labels stay `15m`, `1h`, `24h`.
- Byte counts: `B`, `KiB`, `MiB`, `GiB` with at most one decimal
  (`512B`, `12.4KiB`, `1.2MiB`).
- Token counts and rates: compact suffix for large counts (`998`, `1.25k`,
  `1.2M`); rates like `182 tok/s` (at most one decimal).
- Percentages: at most one decimal (`0.4%`); smaller nonzero values as
  `<0.1%`.
- One shared formatting helper is used everywhere in the TUI (meters,
  tables, detail panes, graph labels) and covered by table-driven tests.

### Keys (shared)

| Key | Action |
| --- | --- |
| `1`..`5` | Switch to Overview / Inference / Requests / Traffic / Capture |
| `Tab` / `Shift+Tab`, `F2` | Cycle views |
| Up/Down, `j`/`k`, PgUp/PgDn | Move selection |
| `Enter` / `F8` | Toggle detail pane (Requests, Traffic) |
| `/` / `F4`, `c` | Filter active view / clear filter |
| `w` / `F6` | Cycle window `15m` -> `1h` -> `24h` |
| `s` / `F3` | Cycle sort (Inference, Traffic) |
| `p` / `F7` | Pause/resume view refresh (capture continues) |
| `r` / `F5` | Refresh now |
| `?` / `F1` | Help overlay |
| `q` / `F10` / Ctrl+C | Quit |

Sketch of the frame:

```
 aicapture  [1 Overview] 2 Inference  3 Requests  4 Traffic  5 Capture      12:34:56  mode:all
 profiles: crush* claude* opencode*   probes: tls ok gotls:1 ok flow ok   win:15m  filter:-
+-- Agents ----------------------------------+-- Activity ------------------------+
| crush    * active 2   14 req/m  182 tok/s  | REQ  ..::|||i;.                    |
| claude   * active 1    4 req/m   95 tok/s  | TOK  ..:|||i;;:.                  |
| opencode   idle        0 req/m    0 tok/s  | TTFT .:i;..                       |
+--------------------------------------------+-----------------------------------+
| Top providers/models                        | Top external endpoints            |
| ...                                         | ...                               |
+---------------------------------------------+-----------------------------------+
 1-5 views  tab next  / filter  w window  s sort  p pause  ? help  q quit
```

## Export schemas

- Inference JSONL: `aicapture.request.v1` unchanged plus additive `agent`
  (profile name or `"unattributed"`).
- Traffic JSONL: `aicapture.traffic.v1`:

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
  "inference_decoded": true
}
```

`host_source` is one of `sni`, `quic_sni`, `http_host`, `dns`, or empty.
`classification` is `inference` or `other`.

## Doctor

Checks: config + profile validity; privileges (root or required caps);
kernel/BTF for the flow collector; eCapture binary and `--text-raw` /
`--text-source` support; configured interface; matched processes / found
executables per profile (optional info/warn, missing binaries do not fail);
sink prerequisites (`json` reports stdout only; `langfuse` requires host and
keys without printing key values). Database checks and `--db` are removed.
Non-zero exit on required failures as today.

## Privacy and security

Stored/exported: existing inference metadata; agent/profile; process pid,
comm, cgroup; remote IP/port; DNS qname, SNI, HTTP Host; byte and packet
counts; timings and classification. Never stored or exported: request/response
bodies, Authorization or API keys, cookies or other headers, non-inference URL
paths/queries, payload contents used transiently for name extraction. BPF
programs are scoped and use bounded copies; ring buffer and flow table are
bounded.

## Removals and documentation

- Remove `internal/store` persistence and SQLite dependency; remove
  `internal/cli/report.go` and report tests; remove db/TUI attach code; remove
  `report` from usage/dispatch; remove `db_path`, `retention_days`, `--db`,
  `AICAPTURE_DB`, `--attach`; update doctor, systemd example, and README
  (commands, config, privacy, requirements: add BTF/kernel note and eBPF
  collector description, remove SQLite sections).
- Update roadmap: drop items tied to SQLite/report; note collector follow-ups.

## Testing and verification

- Unit tests: profile merge, executable matching, descendants, CLI mode and
  profile flag validation, JSON schemas, Langfuse mapping with agent,
  in-memory aggregation/percentiles/windows/eviction, DNS/SNI/HTTP
  Host/QUIC SNI parser vectors, flow aggregation and correlation, doctor
  checks, TUI view snapshots at 80x24 and wide sizes plus key transitions.
- Existing parser/metrics/httpstream tests stay green after adapting to the
  record change and data-layer move.
- Collector: BPF program built via bpf2go with generated artifacts checked
  in; parser/aggregation tested without kernel; privileged integration test
  (skipped without root/BTF) with a synthetic profiled process doing
  loopback-excluded external-style TCP/UDP/DNS if feasible; manual
  verification against real agents (Crush, Claude Code, OpenCode) for
  inference and audit views.
- Acceptance: `tui` shows live inference and traffic for multiple agents;
  `capture --mode inference --sink json|langfuse` and `--mode traffic --sink
  json` stream records; `report`, SQLite flags/env, and db paths are gone;
  `doctor` passes/fails accurately.

## Left to the builder

- BPF program layout, map/ringbuf record format, in-kernel filtering strategy
  (pid map vs cgroup), initial socket seeding implementation.
- Package boundaries and event interfaces between collectors, live store,
  sinks, and TUI.
- Concrete in-memory data structures, caps, and bucket granularity.
- Exact layout math, palette, and panel proportions within the frame/views
  described.
- Additional built-in profile executables/provider hosts beyond the list, and
  exact QUIC Initial SNI parsing scope (best effort).
