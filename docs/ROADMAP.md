# aicapture roadmap

Deferred polish and follow-up items from the v1 implementation review are listed
here for future iterations.

## Deferred minors

- **TUI diagnostics**: add a chunk-arrival gap sparkline, gap minimum, aggregate
  gap/token columns, and error-rate sorting.
- **Parser warnings**: surface parser skip counts and unknown-kind warnings as
  periodic ops event rollups.
- **Fuzz tests**: add fuzz targets for the eCapture record parser, SSE parser,
  HTTP/1 chunked decoder, HTTP/2 frame/HPACK decoder, and metrics parsers.
- **Unparsed map cleanup**: remove stale `unparsed` connection entries during
  `Sweep`/`Close` when `stream_end` never arrives.
- **Request method matching**: require `POST` (or justify non-POST capture) when
  matching configured endpoint patterns.
- **Shutdown drain**: flush final unparsed rollups before closing and drain
  remaining supervisor records without a shutdown race.
- **HPACK settings**: honor peer `SETTINGS_HEADER_TABLE_SIZE` updates instead of
  fixing HTTP/2 HPACK decoders at 4096 bytes.

## Out-of-scope futures

- Multi-sink fan-out.
- Durable Langfuse outbox.
- `export-langfuse` backfill.
- `traceparent` correlation.

## Follow-up checks

- Consider preflight verification for a pinned eCapture version range, kernel
  BTF availability, and probe symbol resolution once a validated eCapture range
  is established.
