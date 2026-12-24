# Prometheus

`aicapture prometheus` serves what it sees as metrics, for Prometheus to
collect and for Grafana to draw.

```bash
sudo aicapture prometheus                             # http://127.0.0.1:9478/metrics
sudo aicapture prometheus --listen 10.0.0.5:9478      # for another machine
sudo aicapture prometheus --mode inference --profile claude
```

```yaml
scrape_configs:
  - job_name: aicapture
    static_configs:
      - targets: ["127.0.0.1:9478"]
```

> [!WARNING]
> There is no password and no encryption. Whoever can reach the address sees
> which agents and models are used, and how much. Keep the default address, or
> let a firewall or a reverse proxy decide who gets in.

It is a separate command: it doesn't write JSON lines or send anything to
Langfuse. To have both, run `capture` next to it.

The flags are those of [`capture`](export.md#flags), without the ones for sinks.
`--mode` is `all` unless you say otherwise.

## Metrics

| Metric | Labels | What it is |
| --- | --- | --- |
| `aicapture_requests_total` | `agent`, `provider`, `model`, `subagent`, `code`, `result` | Finished requests |
| `aicapture_requests_in_progress` | `agent` | Running requests |
| `aicapture_input_tokens_total` | `agent`, `provider`, `model`, `subagent` | Input tokens, cached ones included |
| `aicapture_cache_read_tokens_total` | same | Input tokens read from the prompt cache |
| `aicapture_cache_write_tokens_total` | same | Input tokens written to it |
| `aicapture_output_tokens_total` | same, and `estimated` | Output tokens |
| `aicapture_time_to_first_token_seconds` | `agent`, `provider`, `model`, `subagent` | Histogram |
| `aicapture_request_duration_seconds` | `agent`, `provider`, `model`, `subagent` | Histogram |
| `aicapture_output_tokens_per_second` | `agent`, `provider`, `model`, `subagent` | Histogram, one value for each request |
| `aicapture_connections_total` | `agent`, `destination` | Connections |
| `aicapture_traffic_bytes_total` | `agent`, `destination`, `direction` | Bytes sent and received |
| `aicapture_agent_readable` | `agent` | 1 if its requests can be read, 0 if only its connections are seen |
| `aicapture_missed_total` | `agent`, `code` | What the capture missed, see [Events](export.md#events) |
| `aicapture_build_info` | | The version |

There are also the usual `go_*` and `process_*` metrics of aicapture itself.

- `subagent` is `true` for requests of a subagent. Ids of sessions and names of
  hosts aren't labels, because each new one would add series forever. Use
  [`capture`](export.md) for these.
- `result` is `ok`, `error`, or `incomplete` if part of the request was missed.
  Only `ok` requests count in the histograms.
- `code` is the HTTP status of a request, or empty without an answer.
- `estimated` is `true` for output tokens that the API didn't report.
- `destination` is [the label of a connection](export.md#traffic). A connection
  that is quiet for a minute counts again when it goes on. A new one appears once
  its host name is known, or after ten seconds.
- After 300 combinations of agent, provider and model, further ones are counted
  as `other`.

## Examples

```promql
# time to first token, 95th percentile
histogram_quantile(0.95, sum by (le, model) (rate(aicapture_time_to_first_token_seconds_bucket[5m])))

# share of input tokens that came from the cache
sum by (agent) (rate(aicapture_cache_read_tokens_total[1h])) / sum by (agent) (rate(aicapture_input_tokens_total[1h]))

# errors by agent and status
sum by (agent, code) (rate(aicapture_requests_total{result="error"}[5m]))

# an agent that can't be read anymore, for an alert
aicapture_agent_readable == 0
```
