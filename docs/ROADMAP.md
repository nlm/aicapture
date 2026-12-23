# aicapture roadmap

Deferred polish and follow-up items from the v1 and agent observability
implementation reviews are listed here for future iterations.

## Reading agents from the start

Tested with Claude Code 2.1.357, already running when the capture starts: it
uses HTTP/1.1, and everything is readable from its next request, on the same
connection. Only an answer that is already streaming is missed. It is
compressed, and can't be decompressed without its beginning. Closing
connections would not help: on an idle one nothing is missed, and on a busy one
it would abort the answer.

- **Say that an answer is being missed**: show the agent as answering, with an
  unknown start, instead of nothing until its next request.
- **Notice unknown endpoints**: an agent's streaming POST to an inference host
  that matches no endpoint pattern is dropped silently. Report it on the Health
  screen and as an event. Claude Code's move to `/v1/messages/threads/` went
  unnoticed because of this.
- **Host names of joined connections**: take the name from the first request
  that was read. Without the TLS handshake or a DNS answer they only show an
  address.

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
