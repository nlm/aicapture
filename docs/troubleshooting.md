# Troubleshooting

Start with `aicapture doctor`, and with the Health screen of the TUI. The names
in parentheses are codes from the log.

- **Probe skipped (`probe_skipped`)**: an optional `gotls` binary path is
  missing or could not be spawned, or an optional probe failed during startup.
  The `tls` probe remains required. Fix the profile's `gotls` entry or install
  the needed probe; skipped `gotls` paths are re-checked and started if they
  appear.
- **Unparsed transport (`unparsed`)**: traffic on the capture filter was not
  HTTP/1.1 or HTTP/2 (for example HTTP/3/QUIC or non-HTTP bytes). Such
  connections are counted in memory and rolled up to ops events every 60
  seconds instead of being emitted as request records. View them on verbose
  stderr or in the log on the TUI's Health screen.
- **Missing data (`data_lost`, `capture_error`)**: the probes missed some of
  the traffic, usually because the machine was busy. On kernels older than 6.0,
  the built-in probes also miss data that was swapped out. The affected requests say so
  in `capture_error`, and later requests on the connection are still recorded.
  A chunk counts as lost once it is two seconds late.
- **`traffic_lost`, `processes_unwatched`**: the traffic collector missed the first
  bytes of a connection or a DNS answer, so host names can be missing (byte counts
  are complete), or there were more processes than it can watch (32,768).
- **`connection_unreadable`**: the missing data included HTTP/2 headers, which
  later headers depend on, or the boundary between WebSocket messages, or
  HTTP/2 headers could not be decoded. Requests on that connection are hidden until the
  agent opens a new one, because their values could be wrong.
- **`connection_joined`**: an agent was already connected when capture started.
  HTTP/1 connections are readable from the next request, others once the agent
  reconnects (see
  [Agents that were already running](configuration.md#agents-that-were-already-running)).
- **`unknown_endpoint`**: an agent's requests get answers like those of an
  inference API, but match none of the `endpoint_patterns`, so they aren't
  recorded. Agents move to new endpoints from time to time. The message names
  the endpoint, with `*` for ids, as it can be added to
  [`endpoint_patterns`](configuration.md), or to `endpoints` of the agent's
  profile. Either list replaces the default one, so keep the entries you need.
- **`answer_unread`**: an answer was already running when capture started, and
  can't be read without its beginning. The TUI shows the agent as `answering`
  until it ends. HTTP/1 requests that come after it are recorded.
- **Compressed bodies**: gzip, deflate, brotli, and zstd are decoded for POST
  requests, up to 64 MiB per body, 8 MiB per captured chunk, and 64 bodies at a
  time. Beyond that, or with another encoding, status, sizes, and timings are
  still recorded and `capture_error` gives the reason.
- **`ecapture_check` warning / doctor eCapture failure**: verify that
  `ecapture tls --help` advertises `--text-source` and `--text-raw` and that the
  binary is the v2-compatible build. `capture` still attempts to run if the
  check fails, but capture will not work without these flags.
- **Permission errors**: run `capture` or `tui` as root or with the
  [ambient capabilities](deployment.md#ambient-capabilities-non-root); `doctor`
  shows which are missing. If it only fails since aicapture
  [gives up root](deployment.md#giving-up-root), try `--keep-root`.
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
