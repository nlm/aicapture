# aicapture roadmap

Deferred polish and follow-up items from the v1 and agent observability
implementation reviews are listed here for future iterations.

## To research

- **Reading Claude Code from the moment the TUI starts.** Connections that were
  open before may not be readable, or not at once. To find out first:
  - What is missed in practice? By design, an HTTP/1 connection is readable from
    its next request, and an answer that is already streaming is missed. Check
    this with real sessions, both idle and busy, and see whether Claude Code
    keeps other connections, such as HTTP/2 ones, that stay unreadable.
  - Can more be read without touching the connection, such as showing an answer
    that is already streaming as a request with an unknown start?
  - Only if that isn't enough: closing connections. It must not harm the
    session, so never during a request, only idle connections, and only after
    checking that Claude Code reconnects without an error or a lost message.
    `--reset-connections` leaves Claude Code alone today, and doesn't check
    whether a connection is idle.

## Deferred minors

- **Parser warnings**: surface parser skip counts and unknown-kind warnings as
  periodic ops event rollups.
- **Unparsed map cleanup**: remove stale `unparsed` connection entries during
  `Sweep`/`Close` when `stream_end` never arrives.
- **Shutdown drain**: drain remaining supervisor records without a shutdown
  race.

## Traffic collector follow-ups

- **QUIC detail**: QUIC Initial SNI extraction is not implemented; `quic_sni`
  is reserved in the traffic schema for future use. HTTP/3/QUIC payloads are
  not decrypted and do not produce inference metrics.
- **Seeding coverage**: already-open sockets are seeded from `/proc` for scoped
  host PIDs; consider additional seed sources for long-lived sockets.
- **Compatibility matrix**: validate CO-RE object layouts and socket tracing
  across more kernel versions around the pre-6.3 `iov_iter` split and record a
  supported kernel matrix.

## Out-of-scope futures

- Multi-sink fan-out.
- Durable Langfuse outbox.
- `traceparent` correlation.

## Follow-up checks

- Consider preflight verification for a pinned eCapture version range and probe
  symbol resolution once a validated eCapture range is established.
