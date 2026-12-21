# Agent Observability Traffic Collector Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add the process-scoped eBPF traffic audit collector, `aicapture.traffic.v1` JSONL sink, `capture --mode traffic`, `tui --mode all|inference|traffic`, inference correlation, and BTF doctor checks.

**Architecture:** A new `internal/flowspy` package wraps a CO-RE eBPF `Source` (in-process via `cilium/ebpf` + bpf2go) with a userspace `Collector` that aggregates sockets into flows, parses DNS/SNI/HTTP Host signals, classifies inference hosts, and correlates with decoded inference requests. `internal/trafficsink` encodes flow updates; CLI wires modes, scope refresh, and collectors into live store or JSONL.

**Tech Stack:** Go 1.26 (no CGO), `github.com/cilium/ebpf` + `bpf2go`, existing Bubble Tea TUI and eCapture pipeline.

**Spec:** `docs/superpowers/specs/2026-12-21-agent-observability-redesign-design.md`. This is Plan 2 of 3; it assumes Plan 1 (core) is complete. Plan 3 rebuilds the TUI views.

## Global Constraints

- Linux only; Go 1.26 or newer; no CGO; CO-RE BPF object built with bpf2go and committed generated files.
- Privileges: root or `CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN`; kernel 5.8+; BTF `/sys/kernel/btf/vmlinux` present.
- Traffic capture is strictly scoped to enabled profiles and descendants; loopback flows are excluded except DNS (remote port 53, UDP/TCP) used only for IP-to-name mapping and never exported.
- Payload copies are bounded, used only to extract DNS qname, TLS SNI, QUIC SNI (best effort), and plaintext HTTP `Host`, then discarded; no bodies/headers/paths persisted.
- Traffic JSONL schema `aicapture.traffic.v1`; flow updates emitted on open, at least every 30s while active, and on close/idle.
- `capture --mode inference|traffic` default `inference`; `tui --mode all|inference|traffic` default `all`; `langfuse` sink rejected for traffic mode.
- Host-namespace only; inference remains eCapture TLS with global filter; metrics definitions unchanged.

## Review Focus

1. DNS answers arriving for an IP whose flow was created earlier: host and `dns_names` update, `host_source` becomes `dns` only if no SNI/HTTP Host exists, and an update flow record is emitted.
2. Duplicate/overlapping events for the same flow (connect + send + recv + close in any order): bytes/packets accumulate once per event, no duplicate flow rows, `first_seen` never moves forward.
3. Event for a process that attributes to no enabled profile: dropped without creating a flow or DNS entry.
4. Loopback DNS endpoint: names are cached for IP mapping but no flow with a loopback remote address is ever emitted.
5. Collector tick/close path with active flows: periodic emission respects `EmitInterval`, idle flows emit final state then are removed, and `MarkInference` for an active flow re-emits it as `inference` with `inference_decoded=true`.

---

### Task 1: Credential-free profile scope snapshots

**Files:**
- Modify: `internal/profiles/matcher.go`, `internal/profiles/procfs.go` (create if Plan 1 put `ProcFS` elsewhere), `internal/profiles/matcher_test.go`

**Interfaces:**
- Consumes: `Matcher`, `ProcLookup` from Plan 1.
- Produces:
  - `type ProcEnumerator interface { List() []ProcInfo }`
  - `func (p ProcFS) List() []ProcInfo` (reads `/proc/<pid>/stat`, `exe`, `cgroup`)
  - `func (m *Matcher) ScopePIDs() []int64` (all current PIDs whose `Attribute` is non-empty)
  - `func (m *Matcher) MatchedPIDs(profile string) []int` (sorted; for status/TUI)

- [ ] **Step 1: Write failing test**

In `matcher_test.go`:

```go
type enumProcs struct {
	fakeProc
	list []ProcInfo
}
func (e enumProcs) List() []ProcInfo { return e.list }

func TestScopePIDsIncludesDescendants(t *testing.T) {
	s := testSet(t, map[string]config.Profile{"claude": {Executables: []string{"claude"}}})
	procs := enumProcs{
		fakeProc{
			10: {PID: 10, PPID: 1, Exe: "/opt/claude", Comm: "claude"},
			11: {PID: 11, PPID: 10, Exe: "/usr/bin/helper", Comm: "helper"},
			12: {PID: 12, PPID: 1, Exe: "/usr/bin/bash", Comm: "bash"},
		},
		[]ProcInfo{
			{PID: 10, PPID: 1, Exe: "/opt/claude", Comm: "claude"},
			{PID: 11, PPID: 10, Exe: "/usr/bin/helper", Comm: "helper"},
			{PID: 12, PPID: 1, Exe: "/usr/bin/bash", Comm: "bash"},
		},
	}
	m := NewMatcher(s, procs)
	got := m.ScopePIDs()
	if !equalInt64(got, []int64{10, 11}) {
		t.Fatalf("scope = %v, want [10 11]", got)
	}
	if !equalInts(m.MatchedPIDs("claude"), []int{10, 11}) {
		t.Fatalf("matched = %v", m.MatchedPIDs("claude"))
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/profiles -run TestScopePIDsIncludesDescendants -v`
Expected: FAIL (missing methods).

- [ ] **Step 3: Implement**

`ScopePIDs` returns sorted unique PIDs from `lookup.(ProcEnumerator)`, calling `Attribute(p.PID, p.Comm)`. `MatchedPIDs` filters the same list by attributed name. `ProcFS.List` ignores vanished/inaccessible PIDs and reads cgroup v2 line (`0::<path>`).

- [ ] **Step 4: Run tests**

Run: `go test ./internal/profiles`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/profiles
git commit -m "expose profile-scoped running pid snapshots"
```

---

### Task 2: Traffic JSONL sink

**Files:**
- Create: `internal/trafficsink/sink.go`
- Create: `internal/trafficsink/sink_test.go`

**Interfaces:**
- Consumes: `live.Flow`.
- Produces:
  - `const Schema = "aicapture.traffic.v1"`
  - `func Encode(f live.Flow) ([]byte, error)` with fields exactly: `schema`, `flow_id`, `agent`, `pid`, `comm`, `cgroup`, `protocol`, `local_addr`, `remote_addr`, `host`, `host_source`, `dns_names` (always array), `first_seen_ms`, `last_seen_ms`, `bytes_out`, `bytes_in`, `packets_out`, `packets_in`, `classification`, `inference_decoded`
  - `type Writer struct{...}` with `NewWriter(out io.Writer, queueSize int) *Writer`, `Enqueue(live.Flow) bool`, `Done() <-chan struct{}`, `Close(context.Context) error` mirroring `jsonsink.Writer` semantics (bounded queue, EPIPE closes cleanly)

- [ ] **Step 1: Write failing test**

```go
func TestEncodeTrafficSchema(t *testing.T) {
	f := live.Flow{FlowID: "f1", Agent: "crush", PID: 42, Comm: "crush", Protocol: "tcp",
		LocalAddr: "10.0.0.2:5000", RemoteAddr: "140.82.112.25:443", Host: "api.anthropic.com",
		HostSource: "sni", DNSNames: nil, FirstSeen: time.Unix(100, 0), LastSeen: time.Unix(101, 0),
		BytesOut: 10, BytesIn: 20, PacketsOut: 1, PacketsIn: 2, Classification: live.ClassInference, InferenceDecoded: true}
	b, err := Encode(f)
	if err != nil { t.Fatal(err) }
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil { t.Fatal(err) }
	if doc["schema"] != Schema || doc["agent"] != "crush" || doc["host_source"] != "sni" ||
		doc["classification"] != "inference" || doc["inference_decoded"] != true ||
		doc["first_seen_ms"].(float64) != 100000 {
		t.Fatalf("unexpected doc: %s", b)
	}
	if _, ok := doc["dns_names"].([]any); !ok {
		t.Fatalf("dns_names must be an array: %s", b)
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/trafficsink -v`
Expected: FAIL (package missing).

- [ ] **Step 3: Implement**

Copy the queue/done/close pattern from `internal/jsonsink/sink.go`; encode one JSON line per `Enqueue`. Always emit `dns_names` as `[]` when nil.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/trafficsink`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/trafficsink
git commit -m "add traffic JSONL sink"
```

---

### Task 3: Flow signal parsers and inference host classification

**Files:**
- Create: `internal/flowspy/parse.go`
- Create: `internal/flowspy/parse_test.go`
- Modify: `internal/metrics/extractor.go` (export host-pattern helper only if needed; keep existing behavior)

**Interfaces:**
- Consumes: none beyond stdlib and `metrics` matching rules.
- Produces:
  - `func ParseDNSQuery(payload []byte) (name string, ok bool)` (UDP/TCP DNS message with QR=0 and QDCOUNT>=1; returns lowercased qname without trailing dot)
  - `func ParseDNSAnswer(payload []byte) (name string, addrs []netip.Addr, ok bool)` (QR=1; A/AAAA answers; lowercased name)
  - `func ParseTLSSNI(payload []byte) (string, bool)` (TLS record/handshake ClientHello server_name extension; handles single record, multiple handshake bytes)
  - `func ParseHTTPHost(payload []byte) (string, bool)` (plaintext HTTP request line + `Host:` header, case-insensitive)
  - `func MatchesInferenceHost(host string, providerHosts map[string]string, patterns []string) bool` (host equal case-insensitive to provider key, or host part of an endpoint pattern matches via the same glob rules as `metrics` endpoint matching; path-only patterns return false; strips ports)

- [ ] **Step 1: Write failing parser tests**

`parse_test.go` (helpers build bytes with `encoding/binary`):

```go
func TestParseDNSQueryAndAnswer(t *testing.T) {
	q := buildDNSQuery("api.anthropic.com")
	name, ok := ParseDNSQuery(q)
	if !ok || name != "api.anthropic.com" { t.Fatalf("query = %q %v", name, ok) }
	a := buildDNSAnswer("api.anthropic.com", netip.MustParseAddr("160.79.104.10"))
	name, addrs, ok := ParseDNSAnswer(a)
	if !ok || name != "api.anthropic.com" || len(addrs) != 1 || addrs[0].String() != "160.79.104.10" {
		t.Fatalf("answer = %q %v %v", name, addrs, ok)
	}
}

func TestParseTLSSNIAndHTTPHost(t *testing.T) {
	ch := buildClientHello("api.openai.com")
	if sni, ok := ParseTLSSNI(ch); !ok || sni != "api.openai.com" { t.Fatalf("sni = %q %v", sni, ok) }
	req := []byte("GET / HTTP/1.1\r\nHost: Example.COM:8080\r\nUser-Agent: x\r\n\r\n")
	if h, ok := ParseHTTPHost(req); !ok || h != "example.com" { t.Fatalf("host = %q %v", h, ok) }
}

func TestMatchesInferenceHost(t *testing.T) {
	providers := map[string]string{"api.anthropic.com": "anthropic"}
	patterns := []string{"/v1/messages", "*.example.com/v1/*/completions", "api.custom.local"}
	if !MatchesInferenceHost("api.anthropic.com:443", providers, patterns) { t.Fatal("provider host") }
	if !MatchesInferenceHost("x.example.com", providers, patterns) { t.Fatal("glob host without path") }
	if !MatchesInferenceHost("api.custom.local", providers, patterns) { t.Fatal("host pattern") }
	if MatchesInferenceHost("evil.test", providers, patterns) { t.Fatal("unrelated host") }
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/flowspy -run 'TestParse|TestMatches' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Pure functions; bound reads to provided slice; reject truncated/malformed messages with `ok=false`. For `MatchesInferenceHost`, strip port (reuse logic from `metrics.hostWithoutPort` by exporting a helper or duplicating), check providers keys case-insensitive, and for patterns skip entries starting with `/`; take host part before `/` (strip `http(s)://`), match with glob (`*` any non-`/` chars, `?` one non-`/`).

- [ ] **Step 4: Run tests**

Run: `go test ./internal/flowspy`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/flowspy internal/metrics
git commit -m "parse flow host signals and classify inference hosts"
```

---

### Task 4: Flow collector aggregation, DNS mapping, and correlation

**Files:**
- Create: `internal/flowspy/source.go` (contract types only)
- Create: `internal/flowspy/collector.go`
- Create: `internal/flowspy/collector_test.go`

**Interfaces:**
- Consumes: `live.Flow`, `live.ClassInference`, `live.ClassOther`, `profiles` matcher via callback, parsers from Task 3.
- Produces:
  - `type Source` contract:
    ```go
    type EventKind uint8
    const (EventOpen EventKind = iota + 1; EventSend; EventRecv; EventClose)
    type SocketEvent struct {
        Kind EventKind; Time time.Time; PID int64; Comm, Protocol string
        LocalAddr, RemoteAddr netip.AddrPort; Bytes int64; Payload []byte
    }
    type Source interface {
        Run(ctx context.Context, emit func(SocketEvent)) error
        SetScope(pids []int64) error
        Close() error
    }
    ```
  - `type CollectorConfig struct { Attribute func(pid int64, comm string) string; ProvidersFor func(agent string) (map[string]string, []string); Now func() time.Time; IdleTimeout, EmitInterval, DNSMapTTL time.Duration }` (defaults `60s`, `30s`, `10m`)
  - `type Collector struct{...}`; `func NewCollector(cfg CollectorConfig, onFlow func(live.Flow)) *Collector`
  - `func (c *Collector) HandleEvent(ev SocketEvent)`
  - `func (c *Collector) MarkInference(pid int64, remote netip.AddrPort, agent string)`
  - `func (c *Collector) Tick(now time.Time)`
  - `func (c *Collector) Run(ctx context.Context, src Source, scope func() []int64) error` (refreshes scope every second, reads source events, calls `Tick` every second)

- [ ] **Step 1: Write failing collector tests**

```go
func TestCollectorFlowLifecycleAndLoopbackDNS(t *testing.T) {
	now := time.Unix(1000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(pid int64, comm string) string { return "crush" },
		ProvidersFor: func(agent string) (map[string]string, []string) {
			return map[string]string{"api.anthropic.com": "anthropic"}, []string{"/v1/messages"}
		},
		Now: func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	local := netip.MustParseAddrPort("10.0.0.2:50000")
	remote := netip.MustParseAddrPort("160.79.104.10:443")
	// Loopback DNS resolves the remote IP, must not emit a flow.
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "udp",
		LocalAddr: local, RemoteAddr: netip.MustParseAddrPort("127.0.0.53:53"),
		Payload: buildDNSAnswer("api.anthropic.com", remote.Addr())})
	if len(flows) != 0 { t.Fatalf("loopback DNS emitted flow: %+v", flows) }
	// External flow gets host from DNS mapping and inference classification.
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote, Bytes: 100})
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now.Add(time.Second), PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote, Bytes: 50})
	c.HandleEvent(SocketEvent{Kind: EventRecv, Time: now.Add(2 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote, Bytes: 300})
	if len(flows) == 0 {
		t.Fatal("no flow emitted")
	}
	last := flows[len(flows)-1]
	if last.Agent != "crush" || last.Host != "api.anthropic.com" || last.HostSource != "dns" ||
		last.Classification != live.ClassInference || last.InferenceDecoded ||
		last.BytesOut != 150 || last.BytesIn != 300 || !last.FirstSeen.Equal(now) {
		t.Fatalf("flow = %+v", last)
	}
	c.MarkInference(7, remote, "crush")
	last = flows[len(flows)-1]
	if !last.InferenceDecoded {
		t.Fatalf("MarkInference did not re-emit decoded flow: %+v", last)
	}
	c.HandleEvent(SocketEvent{Kind: EventClose, Time: now.Add(3 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote})
}

func TestCollectorLateDNSAnswerUpdatesFlow(t *testing.T) {
	now := time.Unix(1500, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "crush" },
		ProvidersFor: func(string) (map[string]string, []string) {
			return map[string]string{"api.anthropic.com": "anthropic"}, nil
		},
		Now: func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	local := netip.MustParseAddrPort("10.0.0.2:50001")
	remote := netip.MustParseAddrPort("160.79.104.10:443")
	c.HandleEvent(SocketEvent{Kind: EventOpen, Time: now, PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote})
	if len(flows) != 1 || flows[0].Host != "" { t.Fatalf("open flow = %+v", flows) }
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now.Add(time.Second), PID: 7, Comm: "crush", Protocol: "udp",
		LocalAddr: local, RemoteAddr: netip.MustParseAddrPort("127.0.0.11:53"),
		Payload: buildDNSAnswer("api.anthropic.com", remote.Addr())})
	last := flows[len(flows)-1]
	if last.Host != "api.anthropic.com" || last.HostSource != "dns" || last.Classification != live.ClassInference {
		t.Fatalf("late DNS update = %+v", last)
	}
}

func TestCollectorSNIPriorityAndUnprofiledDrop(t *testing.T) {
	now := time.Unix(2000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(pid int64, comm string) string { if comm == "claude" { return "claude" }; return "" },
		Now: func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	rem := netip.MustParseAddrPort("1.2.3.4:443")
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 1, Comm: "other", Protocol: "tcp",
		LocalAddr: netip.MustParseAddrPort("10.0.0.2:1"), RemoteAddr: rem, Payload: buildClientHello("x.test")})
	if len(flows) != 0 { t.Fatal("unprofiled process must be dropped") }
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 2, Comm: "claude", Protocol: "tcp",
		LocalAddr: netip.MustParseAddrPort("10.0.0.2:2"), RemoteAddr: rem, Payload: buildClientHello("api.openai.com"), Bytes: 5})
	if len(flows) != 1 || flows[0].Host != "api.openai.com" || flows[0].HostSource != "sni" {
		t.Fatalf("flows = %+v", flows)
	}
}

func TestCollectorTickEmitIntervalAndIdleClose(t *testing.T) {
	now := time.Unix(3000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "crush" },
		Now: func() time.Time { return now },
		EmitInterval: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}, func(f live.Flow) { flows = append(flows, f) })
	local := netip.MustParseAddrPort("10.0.0.2:50002")
	remote := netip.MustParseAddrPort("1.2.3.4:443")
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote, Bytes: 10})
	emitted := len(flows)
	c.Tick(now.Add(10 * time.Second))
	if len(flows) != emitted { t.Fatalf("re-emitted before interval: %d -> %d", emitted, len(flows)) }
	c.Tick(now.Add(31 * time.Second))
	if len(flows) != emitted+1 { t.Fatalf("expected periodic emit: %d -> %d", emitted, len(flows)) }
	c.Tick(now.Add(92 * time.Second)) // idle > 60s since last event at t0+0s after update at +31s
	final := len(flows)
	if final <= emitted+1 { t.Fatal("expected final emit on close") }
	c.Tick(now.Add(200 * time.Second))
	if len(flows) != final { t.Fatal("flow was not removed after idle close") }
}

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/flowspy -run TestCollector -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

`Collector` state: `flows map[flowKey]*flowState`, `dns map[dnsKey]dnsEntry` (key `{agent, ip}` with name/expiry), `inference map[inferenceKey]struct{}` (`{pid, remote}`), `emitted map[flowKey]time.Time`. Key flows by `(agent, pid, protocol, local, remote)`; generate `FlowID` as `fmt.Sprintf("%s|%d|%s|%s>%s", agent, pid, protocol, local, remote)`. DNS handling: if remote is loopback and `RemoteAddr.Port() == 53` and protocol udp/tcp, parse query/answer only (update dns cache on answer for the agent; ignore malformed) and return; all other loopback events dropped. Non-loopback: drop if agent empty; update bytes/packets by Kind (`EventSend` adds BytesOut/PacketsOut, `EventRecv` adds BytesIn/PacketsIn, `EventOpen` no bytes, `EventClose` emits final and removes). Payload extraction order per flow: once SNI (`host_source="sni"`) or HTTP Host (`"http_host"`) found, don't overwrite; DNS mapping used when host empty or `host_source="dns"` (refresh `host`/`dns_names` when cache changes). Classification: inference if host matches `MatchesInferenceHost(host, providers, patterns)` (or prior hostless `MarkInference`), or `inference[pid,remote]` -> `InferenceDecoded=true`, `Agent` updated from mark if empty. Emit on first event, when host/classification/decoded changes, on close, and on Tick when `EmitInterval` elapsed; emit copies with cloned `DNSNames`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/flowspy`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/flowspy
git commit -m "aggregate scoped socket events into live audit flows"
```

---

### Task 5: Inference correlation callback from pipeline

**Files:**
- Modify: `internal/pipeline/pipeline.go`, `internal/pipeline/pipeline_test.go`
- Modify: `internal/cli/capture.go`, `internal/cli/capture_test.go` (wire hook; `OnInference` is now present)

**Interfaces:**
- Produces:
  - `pipeline.Options.OnInference func(pid int64, remote netip.AddrPort, agent string)` (called once per recognized exchange on first emitted record)
  - Pipeline tracks connection tuples from `ecapture.Record` (`ConnectionID` -> local/remote `netip.AddrPort` using request-direction src/dst; fallback dst for other directions)
- Consumes: existing `captureHooks.OnInference` from Plan 1.

- [ ] **Step 1: Write failing test**

In `pipeline_test.go`:

```go
func TestPipelineEmitsInferenceCorrelationOnce(t *testing.T) {
	type call struct { pid int64; remote string; agent string }
	var calls []call
	opts := Options{
		Metrics: metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
		Attribute: func(int64, string) string { return "claude" },
		OnInference: func(pid int64, remote netip.AddrPort, agent string) {
			calls = append(calls, call{pid, remote.String(), agent})
		},
	}
	p := NewPipeline(opts)
	feedExchangeWithTuple(t, p, "api.anthropic.com", "/v1/messages", 42, "claude", "10.0.0.2:50000", "1.2.3.4:443")
	if len(calls) != 1 || calls[0].pid != 42 || calls[0].remote != "1.2.3.4:443" || calls[0].agent != "claude" {
		t.Fatalf("correlation calls = %+v", calls)
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/pipeline -run TestPipelineEmitsInferenceCorrelationOnce -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

In `HandleRecord`, if `rec.ConnectionID != ""` and `rec.SrcIP != ""`/`rec.DstIP != ""`, parse `netip.AddrPort` and store by `rec.Probe + "|" + rec.ConnectionID` (matching how events carry `ConnectionID`; also store bare `rec.ConnectionID`). On emitted record, if `!seenInference[r.ExchangeID]`, mark and call `OnInference(r.PID, tuple.remote, agent)` when tuple found. Wire in CLI `runCapture`: pipeline `OnInference: hooks.OnInference`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/pipeline ./internal/cli`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pipeline internal/cli
git commit -m "correlate recognized inference exchanges with socket flows"
```

---

### Task 6: eBPF Source implementation (in-process)

**Files:**
- Create: `internal/flowspy/bpf/trace.bpf.c`
- Generate: `internal/flowspy/bpf2go` outputs (`bpf_bpfel.go`, `bpf_bpfel.o`) via bpf2go
- Create: `internal/flowspy/bpf.go`
- Create: `internal/flowspy/bpf_integration_test.go`
- Modify: `go.mod`, `go.sum` (`github.com/cilium/ebpf`)

**Interfaces:**
- Consumes: `Source`, `SocketEvent`, `EventKind` from Task 4.
- Produces:
  - `func NewBPFSource() (Source, error)` using embedded CO-RE object (calls `newBPFSource("/sys/kernel/btf/vmlinux")`)
  - `func newBPFSource(btfPath string) (Source, error)` (testable BTF check)
  - `type BPFStatus struct { Loaded bool; Error string }` and `func (s *bpfSource) Status() BPFStatus` (optional; engine status uses returned error + Run state)

- [ ] **Step 1: Write failing compile/integration tests**

`bpf_integration_test.go`:

```go
func TestBPFSourceIntegration(t *testing.T) {
	if os.Getenv("AICAPTURE_BPF_INTEGRATION") != "1" {
		t.Skip("set AICAPTURE_BPF_INTEGRATION=1 with root and BTF to run")
	}
	src, err := NewBPFSource()
	if err != nil { t.Fatal(err) }
	defer src.Close()
	if err := src.SetScope([]int64{int64(os.Getpid())}); err != nil { t.Fatal(err) }
	if err := src.Run(context.Background(), func(SocketEvent) {}); err != nil { t.Fatal(err) }
}
```

Also add `//go:generate` directive and a unit test `TestBPFSourceRequiresBTF` that calls `newBPFSource(`filepath.Join(t.TempDir(), "missing-btf")`)` expecting an error mentioning BTF.

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/flowspy -run 'TestBPFSource' -v`
Expected: FAIL (missing source).

- [ ] **Step 3: Implement**

- Add `github.com/cilium/ebpf` (compatible latest; `go get`).
- Write a CO-RE BPF program tracing process-scoped socket events: attach to socket syscalls/kprobes/tracepoints needed for connect/send/recv/close, capture pid/tgid, comm, 5-tuple (IPv4+IPv6), byte counts, bounded first-payload copy for client sends (cap 1024 bytes), and an exec tracepoint to wake userspace scope refresh; filter with a BPF map of in-scope PIDs filled by `SetScope`. Use ring buffer to userspace. BPF program layout is the builder's choice; keep program bounded and verifier-friendly.
- `NewBPFSource` loads the embedded collection with `rlimit.RemoveMemlock` (or memcg accounting) and verifies `/sys/kernel/btf/vmlinux` readability; failure returns actionable error ("flow collector requires kernel BTF ...").
- At `Run` start (and after scope updates), seed already-open sockets for the scoped PIDs from `/proc/net/{tcp,tcp6,udp,udp6}` joined with `/proc/<pid>/fd` socket inodes, emitting initial `EventOpen` (and close events once they disappear) so agents started before aicapture are visible.
- `Run` reads ringbuf records, converts to `SocketEvent` (time from monotonic/ktime to wall clock at receipt), calls `emit`; exits on ctx/Close. `SetScope` replaces kernel pid map entries. `Close` closes links/maps/ringbuf safely (idempotent).
- Generate with `go generate ./internal/flowspy` and verify generated files compile with `go build ./internal/flowspy`.

- [ ] **Step 4: Run tests**

Run: `go build ./... && go test ./internal/flowspy && go test ./internal/flowspy -run TestBPFSourceRequiresBTF`
Expected: PASS; integration test skipped without env.
Manual check (documented in commit body): as root with BTF, run integration env against a small TCP/UDP client.

- [ ] **Step 5: Commit**

```bash
git add internal/flowspy go.mod go.sum
git commit -m "add process-scoped eBPF flow source"
```

---

### Task 7: Capture and TUI mode wiring

**Files:**
- Modify: `internal/cli/capture.go`, `internal/cli/cli.go`, `internal/cli/cli_test.go`, `internal/cli/capture_test.go`

**Interfaces:**
- Produces:
  - `capture --mode inference|traffic` (default `inference`, reject unknown; traffic requires `sink == "json"` and exits non-zero on collector start failure)
  - `tui --mode all|inference|traffic` (default `all`); sets `tui.Options.Mode` (add `Mode string` to `tui.Options` in this task) for mode badge and disabled-view placeholders
  - `func runTraffic(ctx context.Context, set *profiles.Set, matcher *profiles.Matcher, sink trafficSink, onOps func(live.OpEvent), stderr io.Writer) error` where `type trafficSink interface { Emit(live.Flow); Done() <-chan struct{}; Close(context.Context) error }`; `trafficsink.Writer` implements it for `capture --mode traffic`; the TUI passes a small ad-hoc sink forwarding `Emit` to `liveStore.UpsertFlow` with `Done() == nil` and no-op `Close`.
  - TUI scope loop: every 1s `src.SetScope(matcher.ScopePIDs())`; collector wired to `liveStore.UpsertFlow`; `runCapture` hooks include `OnInference: collector.MarkInference` (guard nil collector when inference-only mode).
  - Engine status updates in live store: `SetEngineStatuses` with inference probe statuses + `{Name:"flow", State:"ok"|"error"|"disabled", Detail:...}` on start/error.

- [ ] **Step 1: Write failing CLI tests**

- `TestCaptureModeValidation`: `capture --mode bogus` exit 1; `capture --mode traffic --sink langfuse` exit 1 with message that langfuse is inference-only; `tui --mode bogus` exit 2/1.
- `TestTrafficSinkFlowInput` (unit): `runTraffic` uses package variable `flowSourceFactory = flowspy.NewBPFSource`; tests replace it with a fake source emitting one flow; run short context, assert JSON line with schema `aicapture.traffic.v1` on stdout and exit 0. Use `t.Cleanup` to restore factory.
- Existing capture tests adapt to `--mode`.

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/cli -run 'TestCaptureModeValidation|TestTrafficSinkFlowInput' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

- Define `flowSourceFactory` var and traffic sink adapters. `capture --mode`: inference path unchanged from Plan 1 (pipeline via eCapture); traffic path builds collector with `Attribute: matcher.Attribute`, `ProvidersFor` from set (providers, endpoints), `onFlow` calls sink.Emit with throttling by collector's EmitInterval; resolves scope loop; on collector/source error return error (exit 1) and emit ops.
- `capture` traffic mode: sinks `json` only; write diagnostics/ops to stderr verbose; SIGPIPE ignored for stdout.
- `tui`: parse `--mode`; start inference capture unless mode == traffic; start flow collector unless mode == inference; wire `OnInference` → `collector.MarkInference`; ensure errors mark engine status and ops, capture still runs in degraded mode for `all`.
- Scope loop uses `time.NewTicker(time.Second)`; initial `SetScope(matcher.ScopePIDs())`.

- [ ] **Step 4: Run tests/build**

Run: `go test ./internal/cli ./internal/flowspy ./internal/trafficsink && go build ./cmd/aicapture`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cli
git commit -m "add traffic capture mode and tui mode wiring"
```

---

### Task 8: Doctor kernel/BTF checks and docs

**Files:**
- Modify: `internal/cli/doctor.go`, `internal/cli/doctor_test.go`
- Modify: `README.md`, `docs/ROADMAP.md`, `examples/aicapture.service`

**Interfaces:**
- Produces:
  - `DoctorEnv` additions: `KernelRelease string`, `ReadFile func(string) ([]byte, error)` or `Stat` reused for `/sys/kernel/btf/vmlinux`; `RunChecks` appends required `btf` CheckResult (`"BTF available at /sys/kernel/btf/vmlinux"` or fail detail) and kernel version check (parse major.minor >= 5.8 from `KernelRelease`; fail detail when lower)
  - README: capture modes/JSONL schemas, traffic audit description, BTF/kernel requirement, loopback DNS exception, privacy scope; ROADMAP: drop stale items.

- [ ] **Step 1: Write failing doctor tests**

```go
func TestDoctorBTFAndKernelChecks(t *testing.T) {
	cfg := config.Defaults()
	set := mustResolveProfiles(t, cfg)
	env := baseDoctorEnv()
	env.Stat = func(p string) (os.FileInfo, error) {
		if p == "/sys/kernel/btf/vmlinux" { return fakeFileInfo{name: "vmlinux"}, nil }
		return nil, os.ErrNotExist
	}
	env.KernelRelease = "6.8.0-40-generic"
	res := RunChecks(cfg, set, env)
	mustHave(t, res, "btf", true, true)
	mustHave(t, res, "kernel", true, true)
	env.KernelRelease = "4.19.0"
	env.Stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	res = RunChecks(cfg, set, env)
	mustHave(t, res, "btf", true, false)
	mustHave(t, res, "kernel", true, false)
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/cli -run TestDoctorBTFAndKernelChecks -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Add checks to `RunChecks`; populate `KernelRelease` in `runDoctorCmd` from `uname -r` via `execRun` or reading `/proc/sys/kernel/osrelease`. Update README/ROADMAP/examples; verify no removed terms introduced.

- [ ] **Step 4: Full verification**

Run: `go test ./... && go build ./cmd/aicapture`
Expected: PASS/build OK.

- [ ] **Step 5: Commit**

```bash
git add internal/cli README.md docs/ROADMAP.md examples/aicapture.service
git commit -m "check flow collector prerequisites and document traffic audit"
```
