# The TUI

```bash
sudo aicapture tui                              # live capture, in-memory, no daemon needed
sudo aicapture tui --mode traffic --since 15m --config /etc/aicapture/config.toml
sudo aicapture tui --mode inference --profile crush --since 1h
```

`tui` is always live and in memory. It runs the capture engines itself, so it
needs no running `capture`, uses no sink (`sink` in the config is ignored) and
writes nothing to disk.

![The Agents screen](images/agents.png)

The pictures on this page show made-up example data.

## Flags

- `--mode all|inference|traffic`: what to capture. `all` is the default. In
  the other modes, the screen without data says so.
- `--since DURATION`: the time window at the start, `15m` by default. It accepts
  Go durations and days (`2d`).
- `--profile NAME` (repeatable or comma-separated), `--config PATH`,
  see [Configuration](configuration.md).
- `--reset-connections`: close the connections of Codex and of Go agents that
  were [already running](configuration.md#agents-that-were-already-running), so
  that they reconnect and can be read. Requests in progress are aborted.
- `--capture-payloads`: keep requests and responses in memory, so that a
  request's page can show its messages. Headers are never kept, and nothing of
  it is exported.
- `--max-request-body SIZE`: how much of each request body to read, `1MiB` by
  default and up to `64MiB`. Raise it if the messages of long conversations
  aren't shown. All kept bodies together take up to 64 MiB, and the oldest are
  dropped first, so longer ones leave room for fewer requests.

## Screens

- **Agents**: one row per agent that runs or was seen, with what it is doing
  now, requests, median TTFT and output speed, tokens, errors, traffic of the
  last minute, and coverage. `answering` is an answer that can't be read, because
  it began before aicapture did. Below it, the selected agent at a glance. `Enter`
  opens the agent's own page: speed over time, models, destinations and latest
  requests.
- **Requests**: every request in the time window, running ones included, with a
  bar for waiting and generating. `Enter` opens a request: timing, gaps between
  chunks, tokens including cached ones, and the new messages and tool calls if
  payloads are captured (`v` shows the raw data).
- **Traffic**: who connects where, as a tree of agents, destinations and
  connections (`g` groups it by destination or by process instead). `By` is the
  process, such as `git` or `npm` started by an agent, and `What` is the
  destination's label. Destinations that weren't used before are listed below.
- **Health**: what can be read of each agent, how, and why not; what needs
  attention, such as lost data or requests to an unknown endpoint; the capture engines; and the log. `r` looks
  again at programs that couldn't be read.

![The Requests screen](images/requests.png)

![The Traffic screen](images/traffic.png)

![The Health screen](images/health.png)

Coverage is `decoded` (requests are read), `traffic only` (just connections and
bytes) or `no requests` (nothing told yet). Requests with missing data are
marked `incomplete` and left out of averages. `~` marks estimated tokens.

## Filter and keys

The filter and the time window apply to every screen. A filter is one or more
words that must all match, for example `claude github`; `agent:claude` matches
only that agent.

| Key | Action |
| --- | --- |
| `1`..`4`, `Tab`, `Shift+Tab` | Switch screens |
| Up / Down, `j` / `k`, PgUp / PgDn, `Home` / `End` | Move, or scroll |
| `Enter` | Open, or expand |
| `Esc` | Go back, then clear the filter |
| `/`, `c` | Filter, clear the filter |
| `s`, `S` | Sort by the next column, reverse |
| `w` | Time window: `15m`, `1h`, `24h` |
| `p` | Pause the display; the capture goes on |
| `r`, `t` | On an agent: its requests, its traffic |
| `e` | Requests: errors only |
| `n`, `p`, `v` | On a request: next, previous, raw data |
| `g` | Traffic: group differently |
| `l`, `r` | Health: warnings only, check again |
| `?` | Help |
| `q`, `Ctrl+C` | Quit |

The mouse works too: click tabs, rows and column titles, and scroll. Hold
`Shift` to select text. Colors follow the terminal's light or dark background,
and `NO_COLOR` turns them off. Small terminals get fewer columns.
