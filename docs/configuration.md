# Configuration

Everything has a default, so `aicapture` runs without a config file.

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

# Started as root, capture and tui continue as nobody with only the capabilities
# they need. This turns it off (same as --keep-root).
keep_root = false

# Opt-in: capture request/response payload bodies in the TUI's in-memory live
# store (same as tui --capture-payloads). Headers are never captured, and
# payloads are never written to JSONL or sent to Langfuse. Off by default.
capture_payloads = false

# How much is read of each request body (same as --max-request-body): a number of
# bytes, or KiB or MiB, up to 64MiB. A longer request is still recorded, but its
# messages aren't shown, and its model is only known from the answer.
max_request_body = "1MiB"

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
  "/v1/messages/threads/*/messages", # Claude Code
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

## Profiles and attribution

A profile describes one agent. [How it works](how-it-works.md#which-agent-does-it-belong-to)
shows how processes are matched to them.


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

## Agents that were already running

`ecapture gotls` uses pcapng packet capture and
needs the TLS handshake to decrypt a connection. Connections opened before the
`gotls` probe starts, or long-lived keep-alive connections reused by an
already-running Go process (for example Crush), may be missed until that process
opens a new TLS connection (restarting the target process forces this). Pass
`--reset-connections` to `capture` or `tui` (or set `reset_connections = true`)
to reset matching established port-443 sockets owned by configured `gotls`
binaries after their probe starts; this forces reconnects but aborts in-flight
requests and requires root/`CAP_NET_ADMIN`. The same goes for a Codex that was
already running, because HTTP/2 and WebSockets can only be read from their
start. Claude Code and OpenCode are readable from their next request, and are
never reset. The reset uses `ss` from iproute2.
