# aicapture

**See what your AI coding agents do, from the outside.**

aicapture watches agents such as Claude Code, Codex, OpenCode and Crush on your
Linux machine: how fast their inference APIs answer, how many tokens they use,
and where else they connect. There is no proxy, no certificate to install, and
no plugin or setting in the agents.

![The Agents screen of the TUI, with example data](docs/images/agents.png)

## Features

- **All agents at a glance**: what each is doing now, requests, tokens and errors
- **Inference API performance**: time to first token, output speed, gaps between
  chunks, cached tokens, and error rates, for each request, agent and model
- **External traffic**: every destination an agent connects to, including
  through `git`, `npm` or whatever else it starts, with labels such as
  telemetry or code hosting
- **Sessions and subagents**: which session a request belongs to, and which of
  its subagents sent it
- **Live TUI** that keeps everything in memory
- **Data export** as JSON lines, to [Langfuse](https://langfuse.com), or as
  [Prometheus](https://prometheus.io) metrics
- **Honest about gaps**: shows which agents it can't read and why, and counts
  lost data

## Supported agents

| Agent | Requests and tokens | Sessions | Subagents | Connections |
| --- | --- | --- | --- | --- |
| Claude Code | yes | yes | yes | yes |
| Codex | yes | yes | yes | yes |
| OpenCode | yes | yes | yes | yes |
| Crush | yes | yes | as sessions of their own | yes |
| Aider, Gemini CLI | only if their Python or Node.js uses the system's OpenSSL | no | no | yes |
| [Your own](docs/configuration.md#profiles-and-attribution) | depends on its TLS library | no | no | yes |

A new version of an agent can make its requests unreadable. aicapture then says
so, and still shows its connections. `aicapture doctor` tells what works on your
machine.

It understands the OpenAI (Chat Completions and Responses), Anthropic and Gemini
APIs, and any provider that is compatible with them.

## Getting started

You need:

- Linux 5.8 or newer with BTF (`/sys/kernel/btf/vmlinux`); reading Claude Code,
  Codex and OpenCode takes x86-64 and Linux 5.17
- [eCapture](https://github.com/gojue/ecapture) v2 on the `PATH`
- Go 1.26.8 or newer, to build
- root, or [a few capabilities](docs/deployment.md#ambient-capabilities-non-root)

```bash
git clone https://github.com/nlm/aicapture
cd aicapture
go build -o aicapture ./cmd/aicapture
sudo ./aicapture doctor
sudo ./aicapture tui
```

> [!TIP]
> Start aicapture before Codex or Crush. If they are already running, their
> requests can only be read once they reconnect; `--reset-connections` makes them
> do that, but aborts requests in progress.

## Usage

### Watch live

```bash
sudo ./aicapture tui                       # everything
sudo ./aicapture tui --profile claude      # one agent
sudo ./aicapture tui --capture-payloads    # also show messages and tool calls
```

Press `?` for the keys. [More about the TUI](docs/tui.md)

### Export

```bash
sudo ./aicapture capture                   # requests, as JSON lines
sudo ./aicapture capture --mode traffic    # connections
sudo ./aicapture capture --mode all        # both, and notes on what is missing

# requests to Langfuse
sudo LANGFUSE_PUBLIC_KEY=... LANGFUSE_SECRET_KEY=... \
  ./aicapture capture --sink langfuse --langfuse-host https://cloud.langfuse.com
```

For example, model, time to first token and output speed of each request:

```bash
sudo ./aicapture capture | jq -r '[.agent, .model, .ttft_ms, .output_tps] | @tsv'
```

[More about the export and its fields](docs/export.md)

### Monitor

```bash
sudo ./aicapture prometheus                # http://127.0.0.1:9478/metrics
```

[The metrics, and how to collect them](docs/prometheus.md)

### Configure

No config file is needed. To change something, put it in
`/etc/aicapture/config.toml` or pass `--config`:

```toml
[providers]
"llm.example.com" = "my-provider"

[destinations]
"git.example.com" = "code_hosting"

[profiles.myagent]
executables = ["myagent"]
```

[All settings](docs/configuration.md)

## How it works

```mermaid
flowchart LR
    agent["AI agent"] <-->|"encrypted"| net(["Internet"])
    agent -.->|"before encryption,<br/>after decryption"| probes["TLS probes"]
    agent -.->|"socket calls"| flows["Traffic collector"]
    probes --> ai["aicapture"]
    flows --> ai
    ai --> tui["TUI"]
    ai --> json["JSON lines"]
    ai --> langfuse["Langfuse"]
    ai --> prom["Prometheus"]
```

eBPF probes in the kernel report what an agent passes to its TLS library, and
which connections it makes. aicapture turns that into requests, timings and
destinations. It only gets copies, and isn't part of the connection.

[How it works, in detail](docs/how-it-works.md)

## Privacy

Prompts, responses and API keys are never exported or written to disk. Records
hold metadata only: times, sizes, token counts, models, hosts, process names, and
the ids that agents give their sessions and subagents. Those ids are the only
thing taken from headers. `tui --capture-payloads` keeps messages in memory while it runs, for the
display only. [Details](docs/how-it-works.md#privacy)

## Limits

- Linux only, and only agents on the same machine
- No history: the TUI starts empty, and forgets everything when it ends
- HTTP/3 (QUIC) requests can't be read, only seen as connections

## Documentation

- [How it works](docs/how-it-works.md)
- [The TUI](docs/tui.md): screens, keys and filters
- [Exporting data](docs/export.md): flags, JSON fields and metric definitions
- [Prometheus](docs/prometheus.md): metrics and labels
- [Configuration](docs/configuration.md): all settings and profiles
- [Requirements and deployment](docs/deployment.md): systemd, running without root, `doctor`
- [Troubleshooting](docs/troubleshooting.md)
- [Roadmap](docs/ROADMAP.md)

## Development

```bash
go test ./...

# tests that load eBPF programs into the kernel
sudo AICAPTURE_BPF_INTEGRATION=1 go test ./internal/bundledtls ./internal/flowspy ./internal/privdrop

# the same on other kernels, in virtual machines
scripts/test-kernels.sh 5.15 6.12

# installed agents against a made-up API, in a private network: subagents,
# --reset-connections, and the systemd unit
sudo AICAPTURE_LIVE_TESTS=1 go test ./internal/livetest

# can the latest releases of Claude Code, Codex and OpenCode still be read?
scripts/check-agents.sh

# look for inputs that break a parser
go test ./internal/httpstream -run '^$' -fuzz FuzzReassembler -fuzztime 1m
```

After changing an eBPF program (`internal/*/bpf/*.c`), run `go generate ./...`,
which needs `clang` and `llvm-strip`.

## License

[MIT](LICENSE). The eBPF programs are also available under GPL-2.0.
