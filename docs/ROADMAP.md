# aicapture roadmap

Deferred polish and follow-up items from the v1 and agent observability
implementation reviews are listed here for future iterations.

## Deferred minors

- **TUI diagnostics**: add a chunk-arrival gap sparkline, gap minimum,
  aggregate gap columns, and error-rate sorting.
- **Traffic sorting**: Traffic stays newest-first by `LastSeen`; `s`/`F3`
  sorts Inference only.
- **Inference top panels**: top providers/models and top external endpoints
  live on Overview rather than being duplicated inside Inference.
- **Parser warnings**: surface parser skip counts and unknown-kind warnings as
  periodic ops event rollups.
- **Fuzz tests**: add fuzz targets for the eCapture record parser, SSE parser,
  HTTP/1 chunked decoder, HTTP/2 frame/HPACK decoder, and metrics parsers.
- **Unparsed map cleanup**: remove stale `unparsed` connection entries during
  `Sweep`/`Close` when `stream_end` never arrives.
- **Request method matching**: require `POST` (or justify non-POST capture) when
  matching configured endpoint patterns.
- **Shutdown drain**: drain remaining supervisor records without a shutdown
  race.
- **HTTP/2 stream cleanup**: forget completed streams on long-lived
  connections.
- **HPACK settings**: honor peer `SETTINGS_HEADER_TABLE_SIZE` updates instead of
  fixing HTTP/2 HPACK decoders at 4096 bytes.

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
- Add privileged BPF integration coverage in CI on a BTF-capable kernel.
