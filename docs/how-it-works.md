# How aicapture works

aicapture watches AI coding agents from the outside. It isn't a proxy, it
installs no certificate, and the agents need no plugin or setting. It uses
[eBPF](https://ebpf.io) to have the Linux kernel report two things:

- **what agents say to inference APIs**, read inside the agent's process, where
  the data isn't encrypted
- **which connections agents make**, read where the kernel handles sockets

Everything else is working out what those reports mean.

- [The big picture](#the-big-picture)
- [Reading encrypted requests](#reading-encrypted-requests)
- [From bytes to requests](#from-bytes-to-requests)
- [Timing a request](#timing-a-request)
- [Watching connections](#watching-connections)
- [Which agent does it belong to?](#which-agent-does-it-belong-to)
- [Knowing what can't be seen](#knowing-what-cant-be-seen)
- [Where the data goes](#where-the-data-goes)
- [Privacy](#privacy)
- [Where to find it in the code](#where-to-find-it-in-the-code)

## The big picture

```mermaid
flowchart LR
    agent["AI agents and the<br/>programs they start"]
    subgraph kernel["Watching, with eBPF"]
        ecap["eCapture<br/>(separate program)"]
        bundled["Built-in TLS probes"]
        flows["Traffic collector"]
    end
    subgraph app["Understanding"]
        pipeline["Request pipeline"]
        collector["Connection tracking"]
    end
    subgraph out["Output"]
        tui["TUI, in memory"]
        json["JSON lines"]
        langfuse["Langfuse"]
    end
    agent -->|"decrypted data"| ecap
    agent -->|"decrypted data"| bundled
    agent -->|"socket calls"| flows
    ecap --> pipeline
    bundled --> pipeline
    flows --> collector
    pipeline -->|"this connection<br/>carries requests"| collector
    pipeline --> tui
    pipeline --> json
    pipeline --> langfuse
    collector --> tui
    collector --> json
```

Requests and connections are captured independently. `--mode inference` captures
only requests, `--mode traffic` only connections, and `--mode all` both. If an agent's
requests can't be read, its connections still can be seen.

One run has one kind of output: the TUI, or an export to JSON lines or Langfuse.

## Reading encrypted requests

Agents talk to their APIs over TLS, so on the network there is nothing to read.
But every program hands its data to a TLS library before it is encrypted, and
gets it back after it is decrypted. A *uprobe* makes the kernel report each call
to such a function. How to find the function depends on the program:

```mermaid
flowchart TD
    start{"Which TLS library does<br/>the agent use?"}
    start -->|"the system's OpenSSL"| tls["<b>ecapture tls</b><br/>hooks the shared library"]
    start -->|"Go's own"| gotls["<b>ecapture gotls</b><br/>hooks the program"]
    start -->|"a copy inside<br/>the program"| locate["Search the program's code<br/>for the library's functions"]
    locate --> sure{"Found, beyond<br/>doubt?"}
    sure -->|yes| bundled["<b>Built-in probes</b><br/>hook the functions"]
    sure -->|no| none["Leave the program alone<br/>and say so: <b>traffic only</b>"]
```

| Agent | TLS library | Read by |
| --- | --- | --- |
| Claude Code, OpenCode | BoringSSL inside the program | built-in probes |
| Codex | AWS-LC inside the program | built-in probes |
| Crush | Go | `ecapture gotls` |
| Aider, Gemini CLI | depends on the Python or Node.js build | `ecapture tls`, if it is the system's OpenSSL |

### Finding functions without names

Programs such as Claude Code contain their TLS library without any function
names. aicapture finds the functions by what they do. Both libraries report
errors with the name of the source file and a reason number, and those stay the
same in every build, while the addresses change. So it looks for the code that
refers to that file name, collects the reason numbers that each function uses,
and compares them with those that the reading and writing functions are known to
use.

A hook in the wrong place could crash the agent. Unless the match is clear, the
program isn't touched, and the agent is shown as `traffic only`.

Every two seconds aicapture checks for new and updated programs. An update that
replaces the file of a running agent is no problem: the running version is read
through `/proc/<pid>/exe`.

### Which connection was that?

The TLS functions don't say which connection the data is for. The socket calls
do, and the same thread makes them right after (or during) the TLS call:

```mermaid
sequenceDiagram
    participant A as Agent
    participant T as TLS library in the agent
    participant K as Kernel
    participant C as aicapture
    A->>T: write "POST /v1/messages ..."
    T-->>C: uprobe: data, thread 42
    Note over C: held until the connection is known
    T->>K: send the encrypted data
    K-->>C: socket hook: thread 42 sent to 203.0.113.7:443
    Note over C: the data belongs to that connection
    K->>T: encrypted answer arrives
    K-->>C: socket hook: thread 42 received from 203.0.113.7:443
    T->>A: decrypted answer
    T-->>C: uprobe: data, thread 42
```

aicapture gets copies. The agent's calls carry on as usual, and nothing is held
back, changed or repeated.

### Joining late

What can be read of a connection that was open before aicapture started depends
on its protocol:

| Agent | Readable |
| --- | --- |
| Claude Code, OpenCode | from the next request: each HTTP/1 request stands for itself. An answer that is already streaming is missed |
| Codex | after it reconnects: HTTP/2 headers and WebSocket messages build on earlier data |
| Crush and other Go agents | after it reconnects: eCapture needs the start of the TLS connection |

Such a connection also shows no host name, as that is sent when it opens. It
gets the name from the first request that is read on it, or on another
connection of the same process to the same address.

`--reset-connections` closes the connections of the last two, so that they
reconnect. That aborts requests in progress.

## From bytes to requests

eCapture and the built-in probes deliver the same thing: numbered pieces of a
connection, in both directions. The pipeline turns them into requests.

```mermaid
flowchart TD
    pieces["Numbered pieces of data"] --> order["<b>Put in order</b><br/>and notice missing pieces"]
    order --> which{"How does it begin?"}
    which --> h1["HTTP/1.1"]
    which --> h2["HTTP/2"]
    which -->|"anything else"| unparsed["Counted as <i>unparsed</i>"]
    h1 -->|"upgrade"| ws["WebSocket"]
    h1 --> decode
    h2 --> decode
    decode["<b>Decompress</b><br/>gzip, deflate, brotli, zstd"] --> sse["<b>Split the stream</b><br/>into server-sent events"]
    sse --> extract
    ws --> extract["<b>Extract</b><br/>model, tokens, timing, errors"]
    extract --> known{"POST to an<br/>inference endpoint?"}
    known -->|yes| record["Request record"]
    known -->|no| drop["Forgotten"]
```

- **Missing data.** On a busy machine, pieces can get lost. Once a piece is two
  seconds late, it counts as lost. The request is marked with `capture_error`,
  and values that depend on the missing part are left empty, not guessed. Later
  requests on an HTTP/1 connection are fine. If HTTP/2 headers are lost, nothing
  after them can be trusted, so the connection is hidden until the agent opens a
  new one.
- **Which requests count.** Those that match the configured
  [endpoint patterns](configuration.md), such as `/v1/messages`. With
  `detect_any_model_json`, also any POST whose JSON has a `model`.
- **Tokens** come from the usage that the API reports. If it reports none, the
  output is estimated from the length of the text, and marked as an estimate.

## Timing a request

```mermaid
sequenceDiagram
    participant A as Agent
    participant P as Inference API
    A->>P: request
    Note over A,P: request_sent_at
    P-->>A: response headers
    Note over A,P: headers_ms ends
    P-->>A: first token
    Note over A,P: ttft_ms ends, generation_ms starts
    P-->>A: more tokens
    Note over A,P: gaps between chunks
    P-->>A: last token
    Note over A,P: generation_ms ends
    P-->>A: end of the response
    Note over A,P: total_ms ends
```

`headers_ms`, `ttft_ms` and `total_ms` all start at `request_sent_at`. The
output speed is `output_tokens` divided by the time of `generation_ms`. Only
chunks with content count as tokens, not pings or usage reports. The times are
taken on this machine, so they include the network, and they are what the agent
experienced. The exact definitions are in
[Exporting data](export.md#metric-definitions).

## Watching connections

The traffic collector is an eBPF program that aicapture loads itself. It hooks
the kernel functions that open, use and close TCP and UDP sockets, but reports
only processes on a list: the agents, and what they start.

```mermaid
flowchart TD
    exec["A program starts"] --> parent{"Was it started by a<br/>process on the list?"}
    parent -->|"yes, such as git<br/>started by an agent"| add["Put it on the list"]
    parent -->|no| ask{"aicapture: is<br/>it an agent?"}
    ask -->|yes| add
    ask -->|no| ignore["Not watched"]
    scan["Once a second:<br/>look through /proc"] --> add
    add --> events["Its socket calls are counted<br/>per connection, in the kernel"]
    events --> flow["Connection: process, addresses,<br/>bytes, packets, times"]
    flow --> name["<b>Name</b> the host"]
    name --> label["<b>Label</b> the destination"]
```

The kernel adds children itself, because a short command such as `git fetch`
could otherwise connect before aicapture has noticed it. Agents that were
running before are found in `/proc`, together with their open sockets.

The kernel keeps running totals for each connection and reports them at most ten
times a second. aicapture also reads all totals once a second, so bytes are
counted in full even when a program sends faster than anyone can follow.

**Name.** The host name comes from the first of these that is available:

1. the name in the TLS handshake (SNI) or the `Host` of an unencrypted request
2. an earlier DNS answer to the same agent for that address

To get it, the collector copies at most the first 1,024 bytes that a client
sends, and DNS answers. They are discarded once the name is found. DNS over
HTTPS can't be read, and neither can the name in QUIC connections; there, only
the address may be known.

**Label.** A connection is `inference` if a request was read on it, or if its
host is one of the `[providers]` or in an endpoint pattern. Other hosts are
labelled `telemetry`, `code_hosting` or `packages` from a built-in list, or
with your own labels from `[destinations]`, and otherwise `other`.

Local connections (loopback) are left out, except that DNS answers from a local
resolver are used for names. An idle connection is closed in the records after
60 seconds.

## Which agent does it belong to?

A *profile* describes an agent by its program's name or path, or by a cgroup.
aicapture goes from a process up through its parents until it finds a match:

```mermaid
flowchart BT
    npm["npm install<br/>pid 4300"] --> sh["bash<br/>pid 4250"]
    git["git push<br/>pid 4310"] --> sh
    sh --> claude["claude<br/>pid 4200"]
    claude --> shell["your shell<br/>pid 900"]
    claude -.->|"matches profile"| profile(["claude"])
```

Here the traffic of `npm` and `git` belongs to the agent `claude`, and the
record also names the process, in `child_process`. The TUI shows it in the
column `By`.

If more than one profile matches, the most specific one wins; see
[Profiles and attribution](configuration.md#profiles-and-attribution).

Requests and connections differ in scope. The traffic collector only watches
profiled agents. `ecapture tls` sees every program that uses the system's
OpenSSL, so requests of other programs can show up with an empty `agent`.

### Sessions and subagents

Agents tell their API which session a request belongs to. aicapture reads these
ids from a few headers, and ignores all others:

| Agent | Session | Subagent |
| --- | --- | --- |
| Claude Code | `x-claude-code-session-id` | `x-claude-code-agent-id`, `x-claude-code-parent-agent-id`, `x-claude-code-agent-type` |
| Codex | `session-id` | `thread-id`, `x-codex-parent-thread-id`, `x-openai-subagent` |
| OpenCode | `x-opencode-session-id`, `x-session-affinity` | `x-opencode-parent-session-id`, `x-parent-session-id` |
| Crush | `x-session-id`, `x-session-affinity` | none |

Over WebSockets, Codex sends them in the `client_metadata` of each message
instead. Values that don't look like an id are dropped.

## Knowing what can't be seen

A gap that nobody mentions looks like an agent that does nothing. So aicapture
keeps track of what it can see of each agent, called its *coverage*:

```mermaid
stateDiagram-v2
    state "not known yet" as unknown
    state "decoded" as decoded
    state "traffic only" as traffic
    [*] --> unknown
    unknown --> decoded: readable
    unknown --> traffic: not readable
    traffic --> decoded: became readable
    decoded --> traffic: probe ended
```

- An agent is **readable** once a probe is attached to it, or a request was read.
- It is **not readable** if its program can't be hooked, or if it exchanged data
  with an inference API for 30 seconds without one readable request.

The Health screen shows the coverage with the reason, and `capture --mode all`
exports each change as an event. Lost data is counted in the same way,
whether the kernel's buffers overflowed or the reader of the export was too slow.

## Where the data goes

```mermaid
flowchart LR
    records["Requests, connections,<br/>events"] --> choice{"Command"}
    choice -->|"aicapture tui"| store["<b>Memory</b><br/>up to 24 hours,<br/>5,000 requests,<br/>5,000 connections"]
    store --> screen["TUI"]
    choice -->|"aicapture capture"| queue["<b>Queue</b><br/>in memory, limited"]
    queue --> stdout["JSON lines<br/>on stdout"]
    queue --> batches["Batches to Langfuse<br/>retried for 15 minutes"]
    choice -->|"aicapture prometheus"| totals["<b>Totals</b><br/>in memory"]
    totals --> scrape["HTTP, /metrics"]
```

aicapture stores nothing on disk. A slow reader never slows down the capture:
when the queue is full, records are dropped and counted, and the count is
reported. Langfuse gets requests only; connections and events go to JSON lines.
Prometheus gets totals, without ids of sessions and without host names.

## Privacy

- **Not exported, ever:** prompts, responses, cookies, API keys, any header
  except the [ids of sessions and subagents](#sessions-and-subagents), and the
  paths of requests that aren't inference requests. The path of a request
  that is answered like one is named in a warning, without ids and query.
- **Exported:** metadata, such as times, sizes, token counts, status and error
  texts, the model, the endpoint, process names, addresses, host names, and the
  ids of sessions and subagents. The complete list is in [Exporting data](export.md#jsonl-schemas).
- **In memory:** to find the model, the tokens and errors, requests and
  responses are held while they run, and then discarded. Only
  `tui --capture-payloads` keeps their bodies for the display, up to 64 MiB, and
  only until it ends. Headers are never kept, except for those ids.
- Langfuse keys are read only from the environment.

aicapture itself needs root or strong capabilities, because it can read what
other programs encrypt. Treat access to it accordingly. Started as root, it
[gives up most of that](deployment.md#giving-up-root) before it looks at any
traffic.

## Where to find it in the code

| Package | What it does |
| --- | --- |
| `internal/cli` | commands, and how the parts are put together |
| `internal/privdrop` | gives up root |
| `internal/config`, `internal/profiles` | settings; matching processes to agents |
| `internal/probes`, `internal/ecapture` | runs eCapture, restarts it, and reads its output |
| `internal/bundledtls` | finds and hooks TLS libraries inside programs |
| `internal/httpstream` | puts pieces in order; HTTP/1.1, HTTP/2, WebSocket, compression |
| `internal/metrics` | turns requests and responses into records |
| `internal/pipeline` | connects the steps from data to records |
| `internal/flowspy`, `internal/destinations` | the traffic collector; labels for hosts |
| `internal/connreset` | closes connections for `--reset-connections` |
| `internal/live`, `internal/tui` | the data in memory; the screens |
| `internal/jsonl`, `jsonsink`, `trafficsink`, `eventsink`, `langfuse` | the exports |

The eBPF programs are `internal/bundledtls/bpf/tls.bpf.c` and
`internal/flowspy/bpf/trace.bpf.c`.
