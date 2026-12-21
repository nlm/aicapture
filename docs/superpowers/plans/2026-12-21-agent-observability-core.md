# Agent Observability Core Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Remove SQLite and `report`, add agent profiles and inference attribution to JSONL/Langfuse exports, and replace the TUI's SQLite data layer with a live in-memory store while keeping the existing four tabs working.

**Architecture:** Config gains built-in + user profiles; a new `internal/profiles` package resolves profiles and attributes PIDs by executable/cgroup/ancestor matching; a new `internal/live` in-memory store replaces `internal/store`; the pipeline loses its store dependency and routes events to per-agent extractors; `capture` streams JSONL or Langfuse with agent attribution; `tui` is always live and reads the in-memory store.

**Tech Stack:** Go 1.26 (no CGO), Bubble Tea v1, lipgloss, ultraviolet, BurntSushi/toml, eCapture CLI (spawned).

**Spec:** `docs/superpowers/specs/2026-12-21-agent-observability-redesign-design.md` (read it first). This is Plan 1 of 3; Plan 2 adds the eBPF traffic collector and traffic mode, Plan 3 rebuilds the TUI views.

## Global Constraints

- Linux only; Go 1.26 or newer; no CGO.
- eCapture remains a spawned CLI: `ecapture <module> --model text --text-source pcapng --text-raw`.
- Capabilities: root or `CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN`; kernel 5.8+.
- Observation only; never store bodies, Authorization/API keys, cookies, or arbitrary headers.
- Host-namespace processes only (no container/namespace handling).
- Inference stays on eCapture-decrypted TLS matching the global `filter` (default `tcp port 443`).
- No SQLite store/sink, no `report`, no `--db`, `--attach`, `AICAPTURE_DB`, `db_path`, `retention_days`.
- Sinks: `json` default, `langfuse` inference only; JSONL schema `aicapture.request.v1` plus additive `agent`.
- Profile defaults: crush (`gotls = ["crush"]`), claude, opencode, codex, aider, gemini.
- TUI windows: `15m`, `1h`, `24h`; default initial window `15m`.
- Privacy/time formatting/UI rules in the spec apply to later plans; raw JSON values stay unchanged.

## Review Focus

1. Process exits or PID is 0 mid-stream: attribution is cached per exchange on the first event so partial/finished records keep the same `agent`, and unattributed traffic never crashes.
2. `config.Load` with user profile defining only one field (for example `[profiles.crush] enabled = false`): the remaining built-in fields (`executables`, `gotls`) survive the merge.
3. Invalid/disabled `--profile` name or disabled profile explicitly selected: unknown name exits non-zero with an actionable error; selected disabled profile runs.
4. Duplicate `metrics.Record` writes to live store (pending then finished with same `ExchangeID`): upsert replaces, does not duplicate, and aggregation counts one row.
5. Live store eviction/retention while TUI has a selection: list shrinks safely and `itemCount`/selection stay in bounds.

---

### Task 1: Config profiles, sinks, and path cleanup

**Files:**
- Modify: `internal/config/config.go`
- Modify: `internal/config/config_test.go`
- Modify: `internal/config/review_regression_test.go`

**Interfaces:**
- Produces:
  - `const SinkJSON = "json"; const SinkLangfuse = "langfuse"` (remove `SinkSQLite`)
  - `type Profile struct { Enabled *bool; Executables []string; GoTLS []string; Cgroup string; Endpoints []string; Providers map[string]string }`
  - `type Probes struct { TLS bool; GnuTLS bool }`
  - `type Paths struct { Config string }`; `func ResolvePaths(flagConfig string, getenv func(string) string, isRoot bool) Paths`
  - `func (p Profile) IsEnabled() bool` (nil Enabled means true)
  - `Config.Profiles map[string]Profile` (TOML `profiles`); built-ins merged in `Load`/`Defaults`
  - Built-ins: crush (`Executables: ["crush"], GoTLS: ["crush"]`), claude, opencode, codex, aider, gemini (`Executables: [name]`)
  - Removed fields: `PID`, `CgroupPath`, `DBPath`, `RetentionDays`, `Probes.GoTLS`

- [ ] **Step 1: Write failing config tests**

In `internal/config/config_test.go` add:

```go
func TestProfileMergeAndSinks(t *testing.T) {
	path := writeTemp(t, "sink = \"\"\n[profiles.crush]\nenabled = false\n[profiles.myagent]\nexecutables = [\"myagent\"]\ngotls = []\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sink != SinkJSON {
		t.Fatalf("default sink = %q, want json", cfg.Sink)
	}
	crush := cfg.Profiles["crush"]
	if crush.IsEnabled() {
		t.Fatal("crush should be disabled by user override")
	}
	if len(crush.Executables) != 1 || crush.Executables[0] != "crush" || len(crush.GoTLS) != 1 {
		t.Fatalf("builtin crush fields lost in merge: %+v", crush)
	}
	if len(cfg.Profiles["myagent"].Executables) != 1 || cfg.Profiles["myagent"].Executables[0] != "myagent" {
		t.Fatalf("custom profile missing: %+v", cfg.Profiles["myagent"])
	}
	if len(cfg.Profiles["claude"].Executables) != 1 || cfg.Profiles["claude"].Executables[0] != "claude" {
		t.Fatalf("builtin claude missing: %+v", cfg.Profiles["claude"])
	}
}

func TestConfigRejectsSQLiteSink(t *testing.T) {
	cfg := Defaults()
	cfg.Sink = "sqlite"
	if err := cfg.Validate(); err == nil {
		t.Fatal("sqlite sink must be rejected")
	}
}

func TestResolvePathsNoStateDir(t *testing.T) {
	env := map[string]string{"HOME": "/home/u", "STATE_DIRECTORY": "/var/lib/aicapture"}
	paths := ResolvePaths("", func(k string) string { return env[k] }, false)
	if paths.Config != "/home/u/.config/aicapture/config.toml" {
		t.Fatalf("config = %q", paths.Config)
	}
}
```

Replace `TestResolvePathsPrecedence` DB assertions, delete `TestRetentionZeroExplicit` from `review_regression_test.go`, and drop DB expectations from `TestResolvePathsSystemdListAndOverrides`/`TestResolvePathsSystemdDirectories` (config path assertions stay).

- [ ] **Step 2: Run tests to verify failure**

Run: `go test ./internal/config -run 'TestProfileMergeAndSinks|TestConfigRejectsSQLiteSink|TestResolvePathsNoStateDir' -v`
Expected: FAIL (Profile/Paths fields missing, sqlite accepted).

- [ ] **Step 3: Implement config changes**

Edit `config.go`: remove sqlite/db/pid/cgroup/retention fields, add Profile/Profiles, update `Defaults` (Sink JSON, default profiles cloned), `ApplyDefaults` (Sink JSON if empty, merge built-ins into `c.Profiles` preserving user values), `Validate` (only json/langfuse; each profile needs `len(Executables)>0 || Cgroup != ""`), `ResolvePaths` (config only; root `/etc/aicapture/config.toml`; non-root `CONFIGURATION_DIRECTORY/config.toml` then `XDG_CONFIG_HOME`/`HOME/.config`; no state/db paths).

- [ ] **Step 4: Run config package tests**

Run: `go test ./internal/config`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/config
git commit -m "redefine config around profiles and json/langfuse sinks"
```

---

### Task 2: Profile resolution and process attribution

**Files:**
- Create: `internal/profiles/profiles.go`
- Create: `internal/profiles/matcher.go`
- Create: `internal/profiles/profiles_test.go`
- Create: `internal/profiles/matcher_test.go`

**Interfaces:**
- Consumes: `config.Config`, `config.Profile`.
- Produces:
  - `type Resolved struct { Name string; Profile config.Profile }`
  - `type Set struct{ ... }`
  - `func Resolve(cfg config.Config, selected []string, lookup func(string) (string, error)) (*Set, error)`
  - `func (s *Set) Names() []string`; `func (s *Set) Get(name string) (Resolved, bool)`; `func (s *Set) GoTLSBinaries() []string`
  - `func (s *Set) EffectiveEndpoints(name string) []string` (profile override if non-empty else `cfg.EndpointPatterns`; `""` returns global)
  - `func (s *Set) EffectiveProviders(name string) map[string]string` (copy of global then profile overrides; `""` returns global)
  - `func DefaultLookup(name string) (string, error)` (exec.LookPath; paths returned as-is when they exist)
  - `type ProcInfo struct { PID, PPID int64; Comm, Exe, Cgroup string }`
  - `type ProcLookup interface { Lookup(pid int64) (ProcInfo, bool) }`
  - `type Matcher struct{ ... }`; `func NewMatcher(set *Set, lookup ProcLookup) *Matcher`
  - `func (m *Matcher) Attribute(pid int64, pname string) string` (profile name, or `""` = unattributed)

- [ ] **Step 1: Write failing matcher tests**

In `internal/profiles/matcher_test.go`:

```go
type fakeProc map[int64]ProcInfo
func (f fakeProc) Lookup(pid int64) (ProcInfo, bool) { p, ok := f[pid]; return p, ok }

func testSet(t *testing.T, profiles map[string]config.Profile) *Set {
	cfg := config.Defaults()
	cfg.Profiles = profiles
	s, err := Resolve(cfg, nil, fakeLookup{"crush": "/usr/bin/crush", "claude": "/opt/claude", "myagent": "/opt/myagent/bin/agent"})
	if err != nil { t.Fatal(err) }
	return s
}

func TestAttributeByExeAndDescendant(t *testing.T) {
	s := testSet(t, map[string]config.Profile{
		"crush":   {Executables: []string{"crush"}},
		"claude":  {Executables: []string{"claude"}},
	})
	procs := fakeProc{
		10: {PID: 10, PPID: 1, Exe: "/opt/claude", Comm: "claude"},
		11: {PID: 11, PPID: 10, Exe: "/usr/bin/something", Comm: "something"},
	}
	m := NewMatcher(s, procs)
	if got := m.Attribute(11, "something"); got != "claude" {
		t.Fatalf("descendant agent = %q, want claude", got)
	}
}

func TestAttributeCgroupORSpecificity(t *testing.T) {
	c := true
	s := testSet(t, map[string]config.Profile{
		"alpha": {Executables: []string{"/opt/*"}, Cgroup: ""},
		"beta":  {Executables: []string{"unrelated"}, Cgroup: "/user.slice/agent.scope"},
	})
	procs := fakeProc{20: {PID: 20, PPID: 1, Exe: "/opt/tool", Comm: "tool", Cgroup: "/user.slice/agent.scope"},
		21: {PID: 21, PPID: 1, Exe: "/opt/other", Comm: "other"}}
	m := NewMatcher(s, procs)
	if got := m.Attribute(20, "tool"); got != "beta" {
		t.Fatalf("deep cgroup match = %q, want beta", got)
	}
	if got := m.Attribute(21, "other"); got != "alpha" {
		t.Fatalf("glob match = %q, want alpha", got)
	}
	_ = c
}

func TestAttributeFallsBackToCommWhenProcMissing(t *testing.T) {
	s := testSet(t, map[string]config.Profile{"crush": {Executables: []string{"crush"}}})
	m := NewMatcher(s, fakeProc{})
	if got := m.Attribute(999, "crush"); got != "crush" {
		t.Fatalf("comm fallback = %q, want crush", got)
	}
	if got := m.Attribute(0, ""); got != "" {
		t.Fatalf("unknown = %q, want empty", got)
	}
}
```

In `profiles_test.go`:

```go
func TestResolveSelectionAndGoTLS(t *testing.T) {
	cfg := config.Defaults()
	cfg.Profiles["myagent"] = config.Profile{Executables: []string{"myagent"}}
	exe, err := os.Executable()
	if err != nil { t.Fatal(err) }
	cfg.Profiles["gotest"] = config.Profile{Executables: []string{exe}} // test binary is a Go ELF
	s, err := Resolve(cfg, []string{"crush", "gotest"}, fakeLookup{"crush": "/usr/bin/crush"})
	if err != nil { t.Fatal(err) }
	if _, ok := s.Get("claude"); ok {
		t.Fatal("unselected profile must not be enabled")
	}
	gotls := s.GoTLSBinaries()
	if !contains(gotls, "/usr/bin/crush") || !contains(gotls, exe) {
		t.Fatalf("gotls = %v, want resolved crush and auto-detected Go test binary", gotls)
	}
	if _, err := Resolve(cfg, []string{"bogus"}, fakeLookup{}); err == nil {
		t.Fatal("unknown selected profile must fail")
	}
}

func TestSelectedDisabledProfileRuns(t *testing.T) {
	cfg := config.Defaults()
	f := false
	cfg.Profiles["crush"] = config.Profile{Enabled: &f, Executables: []string{"crush"}, GoTLS: []string{"crush"}}
	if _, ok := mustResolve(t, cfg, nil).Get("crush"); ok {
		t.Fatal("disabled profile enabled by default")
	}
	if _, ok := mustResolve(t, cfg, []string{"crush"}).Get("crush"); !ok {
		t.Fatal("explicitly selected profile must run")
	}
}
```

- [ ] **Step 2: Run tests to verify failure**

Run: `go test ./internal/profiles -v`
Expected: FAIL (package/files missing).

- [ ] **Step 3: Implement resolution and matcher**

Resolution: selected names override `IsEnabled()`; unknown selected name -> error naming the profile; resolve `GoTLS` entries with `lookup`; when a profile's `GoTLS` is empty, resolve every `Executables` entry through `lookup` (and glob expansion) and add existing files whose `debug/buildinfo.ReadFile(path)` succeeds. Deduplicate/clean absolute paths for `GoTLSBinaries`.

Matcher scoring: walk `pid` and ancestors via `Lookup` (max 64 hops, cycle guard); fallback synthetic `ProcInfo{Comm: pname}` if lookup misses. Match executable patterns containing `/` with `filepath.Match` on `Exe`; bare names match `filepath.Base(Exe)` or `Comm` (exact or glob). Cgroup matches when `Cgroup == selector` or starts with `selector + "/"`. Best match order: deepest matching cgroup, exact path > glob, path > basename, then profile name ascending.

- [ ] **Step 4: Run profiles tests**

Run: `go test ./internal/profiles`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/profiles
git commit -m "resolve agent profiles and attribute processes"
```

---

### Task 3: In-memory live store

**Files:**
- Create: `internal/live/store.go`
- Create: `internal/live/query.go`
- Create: `internal/live/store_test.go`

**Interfaces:**
- Consumes: `internal/metrics`.
- Produces:
  - `type OpEvent struct { Time time.Time; Level, Probe, Code, Message string; Count int64 }`
  - `type Flow struct { FlowID, Agent string; PID int64; Comm, Cgroup, Protocol, LocalAddr, RemoteAddr, Host, HostSource string; DNSNames []string; FirstSeen, LastSeen time.Time; BytesOut, BytesIn, PacketsOut, PacketsIn int64; Classification string; InferenceDecoded bool }`
  - `type Classification` constants `ClassInference = "inference"`, `ClassOther = "other"`
  - `type ProfileStatus struct { Name string; Enabled bool; Executables, GoTLS []string; MatchedPIDs []int; ProbeState, LastError string }`
  - `type EngineStatus struct { Name, State, Detail string }`
  - `type Query struct { Since time.Time; Agent, Provider, Model, Process, Filter, Host, IP, Classification string; Limit int; OnlyFinished bool }`
  - `type AggregateRow struct { Agent, Provider, Model string; Stream bool; Count, Errors int64; TTFTP50, TTFTP95, TotalP50, TotalP95, TPSP50, GapP50, GapP95 *float64; InputTokens, OutputTokens int64 }`
  - `type Options struct { MaxAge time.Duration; MaxRequests, MaxFlows, MaxOps int; Now func() time.Time }`
  - `func New(opt Options) *Store`
  - `Save(metrics.Record)`, `ListRequests(Query) []metrics.Record`, `Aggregates(Query) []AggregateRow`
  - `AddOp(OpEvent)`, `RecentOps(since time.Time, limit int) []OpEvent`, `LatestProbeOps() []OpEvent`
  - `UpsertFlow(Flow)`, `ListFlows(Query) []Flow`
  - `SetProfileStatuses([]ProfileStatus)`, `ProfileStatuses() []ProfileStatus`
  - `SetEngineStatuses([]EngineStatus)`, `EngineStatuses() []EngineStatus`

- [ ] **Step 1: Write failing live-store tests**

`store_test.go`:

```go
func TestSaveUpsertsAndAggregatesByAgent(t *testing.T) {
	now := time.Now()
	s := New(Options{MaxAge: 24 * time.Hour, Now: func() time.Time { return now }})
	ttft, total, tps := 100.0, 500.0, 20.0
	r := metrics.Record{ExchangeID: "e1", StartedAt: now.Add(-time.Minute), Finished: false,
		Agent: "crush", Provider: "anthropic", Model: "claude", Stream: true, TTFTMS: &ttft, TotalMS: &total, OutputTPS: &tps}
	s.Save(r)
	r.Finished = true
	s.Save(r)
	reqs := s.ListRequests(Query{Since: now.Add(-time.Hour), OnlyFinished: true})
	if len(reqs) != 1 || reqs[0].Agent != "crush" || !reqs[0].Finished {
		t.Fatalf("requests = %+v", reqs)
	}
	rows := s.Aggregates(Query{Since: now.Add(-time.Hour), OnlyFinished: true})
	if len(rows) != 1 || rows[0].Agent != "crush" || rows[0].Count != 1 || rows[0].TTFTP50 == nil || *rows[0].TTFTP50 != 100 {
		t.Fatalf("aggregates = %+v", rows)
	}
	if rows[0].GapP50 != nil {
		t.Fatalf("missing gap should stay nil: %+v", rows[0])
	}
}

func TestLiveFilterAndEviction(t *testing.T) {
	now := time.Now()
	s := New(Options{MaxAge: time.Hour, MaxRequests: 2, Now: func() time.Time { return now }})
	for i := 0; i < 3; i++ {
		s.Save(metrics.Record{ExchangeID: fmt.Sprintf("e%d", i), StartedAt: now.Add(-time.Duration(3-i) * time.Minute),
			Finished: true, Agent: "claude", Provider: "openai", Model: "gpt", PName: "claude"})
	}
	if got := len(s.ListRequests(Query{})); got != 2 {
		t.Fatalf("retained = %d, want 2", got)
	}
	if got := len(s.ListRequests(Query{Filter: "claude"})); got != 2 {
		t.Fatalf("filter should match agent/process: %d", got)
	}
	s.UpsertFlow(Flow{FlowID: "f1", Agent: "crush", Host: "api.anthropic.com", Classification: ClassInference, LastSeen: now})
	if got := s.ListFlows(Query{Agent: "crush", Classification: ClassInference}); len(got) != 1 {
		t.Fatalf("flows = %+v", got)
	}
}

func TestLatestProbeOpsAndStatuses(t *testing.T) {
	s := New(Options{})
	s.AddOp(OpEvent{Time: time.Now(), Probe: "tls", Code: "probe_started"})
	s.AddOp(OpEvent{Time: time.Now(), Probe: "gotls:/usr/bin/crush", Code: "binary_changed"})
	if len(s.LatestProbeOps()) != 2 {
		t.Fatalf("probe ops = %+v", s.LatestProbeOps())
	}
	s.SetProfileStatuses([]ProfileStatus{{Name: "crush", Enabled: true}})
	s.SetEngineStatuses([]EngineStatus{{Name: "flow", State: "ok"}})
	if len(s.ProfileStatuses()) != 1 || len(s.EngineStatuses()) != 1 {
		t.Fatal("status setters failed")
	}
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `go test ./internal/live -v`
Expected: FAIL (package missing).

- [ ] **Step 3: Implement store**

Slice + mutex; index requests by `ExchangeID` (upsert) and flows by `FlowID`; prune on write and on list using `Now` and `MaxAge` + caps (evict oldest `StartedAt`/`LastSeen` first). `ListRequests` sort `StartedAt` desc; filters case-insensitive on provider/model/process; `Filter` matches agent/provider/model/process substrings; `OnlyFinished` drops pending. `Aggregates` forces `OnlyFinished`, groups by `(Agent, Provider, Model, Stream)`, errors counted when `Error != ""`, percentiles via `metrics.Percentile` (nearest rank), sums tokens, sorted agent/provider/model/stream. `LatestProbeOps`: last 200 ops where probe non-empty, probe != "watch", code in `probe_started|probe_skipped|probe_exited|binary_changed`, newest first. `ListFlows` filters since `LastSeen`, agent, host substring/line, IP, classification, filter substring, newest `LastSeen` first.

- [ ] **Step 4: Run live-store tests**

Run: `go test ./internal/live`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/live
git commit -m "add in-memory live observability store"
```

---

### Task 4: Agent field in records, exports, and profile-driven probes

**Files:**
- Modify: `internal/metrics/record.go`
- Modify: `internal/jsonsink/sink.go`, `internal/jsonsink/sink_test.go`
- Modify: `internal/langfuse/events.go`, `internal/langfuse/events_test.go`
- Modify: `internal/probes/targets.go`, `internal/probes/targets_test.go`, `internal/probes/supervisor.go`, `internal/probes/supervisor_test.go`

**Interfaces:**
- Consumes: `config.Config` without `Probes.GoTLS`/PID/cgroup.
- Produces:
  - `metrics.Record.Agent string`
  - `jsonsink` JSON field `"agent"` (always present; empty string when unattributed)
  - Langfuse trace metadata key `"agent"`
  - `probes.Targets(cfg config.Config, gotls []string) []Target`
  - `probes.NewSupervisor(cfg config.Config, gotls []string, opts Options) *Supervisor`
  - `BuildArgs` no longer passes `--pid`/`--cgroup_path`

- [ ] **Step 1: Write failing tests**

- `internal/jsonsink/sink_test.go`: encode `metrics.Record{ExchangeID: "e", Agent: "crush"}`; assert `doc["agent"] == "crush"` and `doc["schema"] == "aicapture.request.v1"`.
- `internal/langfuse/events_test.go`: `Events(metrics.Record{ExchangeID: "e", Agent: "claude", ...})[0].Body` metadata contains `"agent": "claude"`.
- `internal/probes/targets_test.go`: `Targets(cfg, []string{"/usr/bin/crush"})` returns `gotls:/usr/bin/crush`; `BuildArgs` omits `--pid` and `--cgroup_path`.
- `internal/probes/supervisor_test.go`: update constructor calls to `NewSupervisor(cfg, nil, opts)`; add case passing one gotls path asserts started target list contains `gotls:<path>`.

- [ ] **Step 2: Run tests to verify failure**

Run: `go test ./internal/metrics ./internal/jsonsink ./internal/langfuse ./internal/probes -v`
Expected: FAIL (compile/field errors).

- [ ] **Step 3: Implement**

Add `Agent` to Record/recordJSON/langfuse `metadata()`. Update probes package signatures and remove cfg.PID/CgroupPath branches in `BuildArgs`. Keep `Targets` dedupe/abs-clean behavior for supplied gotls paths.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/metrics ./internal/jsonsink ./internal/langfuse ./internal/probes`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/metrics internal/jsonsink internal/langfuse internal/probes
git commit -m "carry agent identity through records and profile-driven probes"
```

---

### Task 5: Pipeline decoupling and per-agent extraction

**Files:**
- Modify: `internal/pipeline/pipeline.go`
- Delete: `internal/pipeline/flows.go`, `internal/pipeline/flows_test.go`
- Modify: `internal/pipeline/pipeline_test.go`
- Modify: `internal/pipeline/review_regression_test.go` (if it references flows/store)

**Interfaces:**
- Consumes: `metrics.Extractor`, `httpstream.Reassembler`, `live.OpEvent`.
- Produces:
  - `type Options struct { Metrics metrics.Options; Attribute func(pid int64, pname string) string; MetricsFor func(agent string) metrics.Options; OnUpdate func(metrics.Record); OnRecord func(metrics.Record); OnOps func(live.OpEvent); Logf func(string, ...any) }`
  - `func NewPipeline(opts Options) *Pipeline`
  - `HandleRecord(ecapture.Record)`, `Sweep(time.Time)`, `FlushOps(time.Time)`, `Close()` (no store)

- [ ] **Step 1: Write failing pipeline tests**

Add to `pipeline_test.go`:

```go
func TestPipelineRoutesAgentOptionsAndCachesAttribution(t *testing.T) {
	var updates, finished []metrics.Record
	opts := Options{
		Metrics: metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
		Attribute: func(pid int64, pname string) string {
			if pname == "claude" { return "claude" }
			return ""
		},
		MetricsFor: func(agent string) metrics.Options {
			if agent == "claude" {
				return metrics.Options{EndpointPatterns: []string{"/custom/chat"}, Providers: map[string]string{"api.anthropic.com": "anthropic"}}
			}
			return metrics.Options{EndpointPatterns: []string{"/v1/messages"}}
		},
		OnUpdate: func(r metrics.Record) { updates = append(updates, r) },
		OnRecord: func(r metrics.Record) { finished = append(finished, r) },
	}
	p := NewPipeline(opts)
	feedExchange(t, p, "api.anthropic.com", "/custom/chat", 42, "claude")
	if len(finished) != 1 || finished[0].Agent != "claude" {
		t.Fatalf("finished = %+v", finished)
	}
	if len(updates) < 2 {
		t.Fatalf("expected pending and finished updates, got %d", len(updates))
	}
}

func TestPipelineCachesAgentAcrossEvents(t *testing.T) {
	calls := 0
	opts := Options{
		Metrics: metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
		Attribute: func(pid int64, pname string) string { calls++; return "claude" },
		OnRecord: func(r metrics.Record) {},
	}
	p := NewPipeline(opts)
	feedExchange(t, p, "api.anthropic.com", "/v1/messages", 42, "claude")
	if calls != 1 {
		t.Fatalf("Attribute calls = %d, want cached once per exchange", calls)
	}
}
```

Use existing test helpers in `pipeline_test.go` for `ecapture.Record`/`httpstream` events; add `feedExchange` helper that emits request headers, body complete, response headers, body complete, end. Existing pipeline tests must be rewritten to pass `Options` directly (no store); use `OnUpdate` to inspect records.

- [ ] **Step 2: Run tests to verify failure**

Run: `go test ./internal/pipeline -v`
Expected: FAIL (signature/type errors).

- [ ] **Step 3: Implement**

Remove `st`, `flows`, and store imports. Keep unparsed counters and `OnOps(live.OpEvent)`. Add `extractors map[string]*metrics.Extractor` and `exchangeAgent map[string]string`; on each event choose agent from cache, else `Attribute(ev.PID, ev.PName)` (guard nil Attribute -> ""), store in cache; select extractor for agent (lazy create with `MetricsFor(agent)` when non-nil, else `Metrics`; for `agent == ""` prefer `Metrics` if `MetricsFor` returns zero). For each record set `r.Agent = agent`, call `OnUpdate` (if non-nil), and if `r.Finished` call `OnRecord`. `Close`/`Sweep` unchanged minus flows. Delete flow tracker files.

- [ ] **Step 4: Run pipeline tests**

Run: `go test ./internal/pipeline`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pipeline
git commit -m "decouple pipeline from storage and attribute requests per profile"
```

---

### Task 6: CLI cleanup, capture modes foundation, doctor

**Files:**
- Modify: `internal/cli/cli.go`, `internal/cli/capture.go`
- Delete: `internal/cli/report.go`, `internal/cli/report_test.go`
- Modify: `internal/cli/cli_test.go`, `internal/cli/capture_test.go`, `internal/cli/doctor.go`, `internal/cli/doctor_test.go`, `internal/cli/review_regression_test.go`

**Interfaces:**
- Consumes: `config`, `profiles`, `live`, `probes`, `pipeline`, `jsonsink`, `langfuse`.
- Produces:
  - Usage: `usage: aicapture <capture|doctor|tui|version> [flags]`
  - `capture` flags: `--profile` (repeatable/comma), `--sink`, `--langfuse-host`, `--config`, `--verbose|-v`, `--reset-connections`, `--foreground`
  - `type captureHooks struct { OnUpdate func(metrics.Record); OnOps func(live.OpEvent); OnInference func(pid int64, remote netip.AddrPort, agent string); OnStatus func([]probes.Status) }`
  - `func runCapture(ctx context.Context, cfg config.Config, set *profiles.Set, matcher *profiles.Matcher, sink captureSink, hooks captureHooks, stderr io.Writer) error` (Plan 2 fills `OnInference`; Plan 3 fills `OnStatus`; unused hooks are nil-checked)
  - Sink: json/langfuse only (sqlite rejected); langfuse sink takes `(settings config.LangfuseSettings, stderr io.Writer)` (no store)
  - TUI flags planned in Task 7; `resolveConfig(flagConfig string)` returns `(config.Config, error)`
  - Doctor: remove `--db`; `RunChecks(cfg config.Config, set *profiles.Set, env DoctorEnv)` with `DoctorEnv.LookPath func(string)(string,error)`; no `db_dir`; sink json/langfuse checks only; profile gotls existence checks

- [ ] **Step 1: Write failing CLI/doctor tests**

In `cli_test.go`:
- Delete report tests and `TestTUILiveModeSelection`.
- Add:

```go
func TestUsageOmitsReport(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"report"}, &stdout, &stderr); code != 2 {
		t.Fatalf("report exit = %d, want 2", code)
	}
	if strings.Contains(stderr.String(), "report") {
		t.Fatalf("usage still mentions report: %q", stderr.String())
	}
}

func TestCaptureRejectsSQLiteSink(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"capture", "--sink", "sqlite", "--config", writeEmptyConfig(t)}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "invalid sink") {
		t.Fatalf("exit=%d stderr=%q", code, stderr.String())
	}
}
```

In `doctor_test.go`: add check that `RunChecks` has no `db_dir` result and returns `sink` OK for default json; update calls to new signature with resolved profile set; add `TestDoctorChecksProfileGoTLS`: profile crush gotls resolved to missing path yields optional `gotls:<path>` FAIL.

- [ ] **Step 2: Run tests to verify failure**

Run: `go test ./internal/cli -v`
Expected: FAIL.

- [ ] **Step 3: Implement CLI changes**

- `cli.go`: remove report case/dispatch; `resolveConfig(flagConfig)` uses `config.ResolvePaths(flagConfig, os.Getenv, isRoot)`; remove `Paths.DB` usage, `tuiLiveMode`, AICAPTURE_DB.
- Add `type multiFlag []string` implementing `flag.Value` (`Set` splits on commas, trims; `String` joins).
- `capture.go`: remove `lineSink`, sqlite/db code, store usage. Build identical `captureSink` implementations for json/langfuse (langfuse receives onError writing stderr; no store op events). Build `profiles.Resolve(cfg, selected, profiles.DefaultLookup)` and `profiles.NewMatcher(set, profiles.ProcFS{})`. Use `pipeline.Options` with `Attribute: matcher.Attribute`, `MetricsFor` from `set.EffectiveProviders/Endpoints` + `DetectAnyModelJSON`, `OnRecord: sink.Emit`, `OnUpdate: hooks.OnUpdate`, `OnOps`: call `hooks.OnOps` and verbose stderr. On startup ops/heartbeat/unparsed go through the same `OnOps`. Remove prune ticker/retention; keep sweep/ops/heartbeat tickers; on each heartbeat tick call `hooks.OnStatus(sup.Statuses())` when non-nil. `runCapture` also takes over supervisor creation (`probes.NewSupervisor(cfg, set.GoTLSBinaries(), ...)`) and reset-connection handling (no store; emit ops via hooks.OnOps).
- `capture` command: parse flags; reject `--sink` not json/langfuse with "invalid sink ... must be json or langfuse"; validate langfuse creds via `ResolveLangfuse`; call `runCapture(..., captureHooks{}, ...)` with sink emit; signal handling as today.
- `doctor.go`: remove db_dir/sqlite and `checkDirRW`; default sink json; iterate `set.GoTLSBinaries()` with env.Stat (optional failures); sink json check; langfuse check; profile executable lookup optional informational check using env.LookPath (skip when nil); keep capability/ecapture/interface checks. Update `runDoctorCmd` to resolve profiles (error -> required `profiles` check fail) and pass `LookPath: exec.LookPath` or a wrapper with `execRun`? Use `exec.LookPath`.
- Delete report files and any report-only tests.

- [ ] **Step 4: Run CLI tests**

Run: `go test ./internal/cli`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cli
git commit -m "remove sqlite and report; wire profiles into capture and doctor"
```

---

### Task 7: TUI live-only store and removal of SQLite package

**Files:**
- Modify: `internal/tui/model.go`, `internal/tui/view.go`, `internal/tui/model_test.go`, `internal/tui/widgets_test.go`, `internal/tui/review_regression_test.go`
- Create: `internal/tui/live_source.go`
- Delete: `internal/tui/store_source.go`
- Delete: `internal/store/` (all files)
- Modify: `internal/cli/cli.go` (`runTUICmd`), `internal/cli/cli_test.go`
- Modify: `go.mod`, `go.sum` (`go mod tidy` removes `modernc.org/sqlite` and related indirect deps)

**Interfaces:**
- Consumes: `internal/live`.
- Produces:
  - `tui.NewLiveSource(*live.Store) DataSource`
  - `type DataSource interface { ListRequests(live.Query) []metrics.Record; Aggregates(live.Query) []live.AggregateRow; RecentOps(time.Time, int) []live.OpEvent }`
  - `probeOpsSource { LatestProbeOps() []live.OpEvent }`
  - `flowSource { ListFlows(live.Query) []live.Flow }`
  - `tui.Options` keeps `Since`, `Now`; remove `DBPath`
  - `windowPresets = []time.Duration{15 * time.Minute, time.Hour, 24 * time.Hour}`; default window `15m`
  - `tui` flags: `--config`, `--profile`, `--since` (default `15m`), `--reset-connections`

- [ ] **Step 1: Write failing TUI tests**

Adapt `model_test.go` to new DataSource; add:

```go
func TestWindowPresetsAndDefault(t *testing.T) {
	m := NewModel(nil, Options{})
	if m.window != 15*time.Minute {
		t.Fatalf("default window = %v, want 15m", m.window)
	}
	if nextWindow(24*time.Hour) != 15*time.Minute {
		t.Fatalf("cycle must wrap 24h -> 15m")
	}
}

func TestSelectionRemainsValidAfterListShrinks(t *testing.T) {
	src := &fakeSource{requests: []metrics.Record{{ExchangeID: "a"}, {ExchangeID: "b"}}}
	m := NewModel(src, Options{Since: 15 * time.Minute})
	m.selected = 1
	m.requests = []metrics.Record{{ExchangeID: "a"}}
	m = m.clampSelection()
	if m.selected != 0 {
		t.Fatalf("selected = %d, want 0", m.selected)
	}
}
```

`fakeSource` implements the new DataSource returning live types. Update every reference from `store.*` to `live.*`; Audit view assertions use `live.Flow{Host: ..., RemoteAddr: ..., Protocol: "tcp", Agent: "crush", Classification: "other"}`.

In `cli_test.go`: `TestTUICommandEarlyErrors`/`--since bad` stays; add that `--attach` and `--db` are rejected (flag parse error exit 2).

- [ ] **Step 2: Run tests to verify failure**

Run: `go test ./internal/tui ./internal/cli -v`
Expected: FAIL.

- [ ] **Step 3: Implement TUI/store migration**

- Implement `live_source.go` adapter delegating to `live.Store`; delete `store_source.go`; replace all `store.*` references in tui with `live.*`.
- `loadCmd`: no errors from data source (remove err combining; keep `m.err = nil` unless source error impossible); calls `ListRequests(live.Query{Since: since, Filter: filter, Limit: 500})`, `Aggregates(live.Query{Since: since, Filter: filter, OnlyFinished: true})` (store's `Aggregates` forces finished internally; live semantics same), ops/flows from interfaces.
- Add `clampSelection()` called after data updates and window changes so `selected < itemCount()` (or 0).
- `runTUICmd`: flags config/profile/since/reset-connections; default since 15m; resolve profiles; build `live.New(live.Options{MaxAge: 24 * time.Hour})`; start `runCapture(ctx, cfg, set, matcher, discardSink{}, captureHooks{OnUpdate: liveStore.Save, OnOps: func(ev live.OpEvent){ liveStore.AddOp(ev) }}, io.Discard)` in goroutine; TUI model uses `tui.NewLiveSource(liveStore)`; remove attach/db/live-mode branch and `store.Open`.
- Delete `internal/store`; run `go mod tidy`; confirm no `modernc.org/sqlite` in `go.mod`.
- Update audit/live views minimally to compile with `live.Flow` fields (`Agent`, `Comm`, `Host`, `HostSource`, `DNSNames`, `Protocol`, `LocalAddr`, `RemoteAddr`, `BytesOut`, `BytesIn`, `Classification`, `InferenceDecoded`, `FirstSeen`, `LastSeen`); keep existing tab layout for Plan 3.

- [ ] **Step 4: Run full tests and build**

Run: `go test ./... && go build ./cmd/aicapture`
Expected: PASS/build OK.

- [ ] **Step 5: Commit**

```bash
git add internal/tui internal/cli internal/store go.mod go.sum
git commit -m "replace sqlite store with live in-memory TUI data"
```

---

### Task 8: Documentation and config example cleanup

**Files:**
- Modify: `README.md`
- Modify: `examples/aicapture.service`
- Modify: `docs/ROADMAP.md`

**Interfaces:**
- Consumes: the CLI/config from Tasks 1-7.

- [ ] **Step 1: Update docs**

README: remove `report`, SQLite sink, `--db`, `--attach`, `AICAPTURE_DB`, `db_path`, `retention_days`, SQLite deployment/permissions and WAL sections; document new config (profiles, default json sink, removed pid/cgroup/gotls probe config); document `capture` json/langfuse with `agent`, profile attribution in `unattributed` cases; document `tui` as always live in-memory with default 15m window; mention Plans 2/3 features as upcoming only if needed. Systemd example: remove `StateDirectory` and `--db`/DB env; keep `ConfigurationDirectory`. Roadmap: delete SQLite/report-bound items.

- [ ] **Step 2: Verify docs contain no removed terms**

Run: `grep -niE 'sqlite|report|AICAPTURE_DB|--attach|retention_days|db_path' README.md examples/aicapture.service || true`
Expected: no matches (or only explicit "removed" historical note; prefer none).

- [ ] **Step 3: Full verification**

Run: `go test ./... && go build ./cmd/aicapture`
Expected: PASS/build OK.

- [ ] **Step 4: Commit**

```bash
git add README.md examples/aicapture.service docs/ROADMAP.md
git commit -m "document profile-based capture and removal of sqlite/report"
```
