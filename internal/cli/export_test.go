package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/eventsink"
	"github.com/nlm/aicapture/internal/flowspy"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
	"github.com/nlm/aicapture/internal/profiles"
)

func jsonLines(t *testing.T, text string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(text) {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("%v: %q", err, line)
		}
		out = append(out, obj)
	}
	return out
}

func TestTrafficCountsAreMergedButNeverLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		e := newExporter(&stdout, &stderr, false)
		sink := e.traffic()
		f := live.Flow{FlowID: "a", FirstSeen: time.Now()}
		for range 2500 { // 2.5 seconds
			f.BytesOut += 10
			f.LastSeen = time.Now()
			sink.Emit(f)
			time.Sleep(time.Millisecond)
		}
		f.Host = "example.com" // worth knowing at once
		sink.Emit(f)
		sink.Emit(live.Flow{FlowID: "b", BytesIn: 1})
		f.BytesOut += 5
		sink.Emit(f)
		if err := sink.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		lines := jsonLines(t, stdout.String())
		if len(lines) < 5 || len(lines) > 8 {
			t.Fatalf("%d lines", len(lines))
		}
		last := map[any]map[string]any{}
		for _, l := range lines {
			last[l["flow_id"]] = l
		}
		if last["a"]["bytes_out"] != 25005.0 || last["a"]["host"] != "example.com" || last["b"]["bytes_in"] != 1.0 {
			t.Fatalf("last = %v", last)
		}
		if stderr.Len() > 0 {
			t.Fatal(stderr.String())
		}
	})
}

func TestQuietTrafficIsWrittenWithinSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var stdout lockedBuffer
		e := newExporter(&stdout, io.Discard, false)
		e.traffic().Emit(live.Flow{FlowID: "a"})
		e.traffic().Emit(live.Flow{FlowID: "a", BytesIn: 7})
		time.Sleep(2500 * time.Millisecond)
		synctest.Wait()
		if lines := jsonLines(t, stdout.String()); len(lines) != 2 || lines[1]["bytes_in"] != 7.0 {
			t.Fatalf("lines = %v", lines)
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if len(e.flows) != 0 {
			t.Fatal("remembers finished connections")
		}
		e.close(t.Context())
	})
}

type lockedBuffer struct {
	mu   sync.Mutex
	b    bytes.Buffer
	hold chan struct{}
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	if b.hold != nil {
		<-b.hold
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestLostRequestsAreCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stdout := &lockedBuffer{hold: make(chan struct{})} // a stalled reader
		var stderr lockedBuffer
		e := newExporter(stdout, &stderr, true)
		for range exportQueue + 101 {
			e.requests().Emit(metrics.Record{ExchangeID: "x"})
		}
		time.Sleep(30 * time.Second)
		close(stdout.hold)
		time.Sleep(30 * time.Second)
		if err := e.close(t.Context()); err != nil {
			t.Fatal(err)
		}
		requests, lost := 0, 0.0
		for _, l := range jsonLines(t, stdout.String()) {
			if l["schema"] == eventsink.Schema {
				if l["type"] != "data_loss" || l["source"] != "export" {
					t.Fatalf("event = %v", l)
				}
				lost += l["count"].(float64)
				continue
			}
			requests++
		}
		if lost == 0 || requests+int(lost) != exportQueue+101 {
			t.Fatalf("%d written, %v reported lost", requests, lost)
		}
		if n := strings.Count(stderr.String(), "\n"); n == 0 || n > 4 {
			t.Fatalf("stderr: %q", stderr.String())
		}
	})
}

func TestCoverageEvents(t *testing.T) {
	cfg := config.Defaults()
	set, err := profiles.Resolve(cfg, nil, func(string) (string, error) { return "", os.ErrNotExist })
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	c := newCoverageTracker(set, func(e eventsink.Event) {
		got = append(got, strings.Join([]string{e.Type, e.Agent, e.Coverage, e.Code}, " "))
	})
	op := func(probe, code string) { c.op(live.OpEvent{Probe: probe, Code: code, Message: "m"}) }
	op("bundled:claude", "probe_started")
	op("bundled:claude", "probe_started")
	op("bundled:codex", "probe_skipped")
	op("gotls:/usr/bin/crush", "probe_started")
	op("gotls:/usr/bin/crush", "probe_exited")
	op("watch", "heartbeat")
	c.op(live.OpEvent{Code: "data_lost", Agent: "claude", Count: 2, Bytes: 10})
	c.op(live.OpEvent{Code: "connection_unreadable", Agent: "codex", Count: 1})

	c.op(live.OpEvent{Code: "traffic_lost", Count: 3})
	c.op(live.OpEvent{Code: "unknown_endpoint", Agent: "claude", Count: 1})
	c.op(live.OpEvent{Code: "answer_unread", Agent: "claude", Count: 1})
	c.op(live.OpEvent{Code: "answer_unread_end", Agent: "claude"})

	start := time.Unix(100, 0)
	flow := live.Flow{Agent: "gemini", Classification: live.ClassInference, BytesIn: 5, FirstSeen: start, LastSeen: start.Add(time.Second)}
	c.flow(flow) // too early to tell
	flow.LastSeen = start.Add(time.Minute)
	c.flow(flow)
	c.flow(flow)
	c.inference("gemini")
	flow.Agent = "claude" // its probe works, this is some other traffic
	c.flow(flow)
	want := []string{
		"coverage claude decoded ", "coverage codex traffic_only ", "coverage crush decoded ", "coverage crush traffic_only ",
		"data_loss claude  data_lost", "data_loss codex  connection_unreadable", "data_loss   traffic_lost",
		"data_loss claude  unknown_endpoint", "data_loss claude  answer_unread",
		"coverage gemini traffic_only ", "coverage gemini decoded ",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s", strings.Join(got, "\n"))
	}
}

func TestCoverageExplainsItself(t *testing.T) {
	set, err := profiles.Resolve(config.Defaults(), nil, func(string) (string, error) { return "", os.ErrNotExist })
	if err != nil {
		t.Fatal(err)
	}
	c := newCoverageTracker(set, func(eventsink.Event) {})
	c.op(live.OpEvent{Probe: "bundled:claude", Code: "probe_started", Message: "/usr/bin/claude"})
	c.inference("claude")
	c.op(live.OpEvent{Probe: "bundled:codex", Code: "probe_skipped", Message: "/usr/bin/codex: traffic only: no safe place"})
	c.op(live.OpEvent{Probe: "gotls:/usr/bin/crush", Code: "probe_started"})
	c.inference("gemini")
	c.flow(live.Flow{Agent: "aider", Classification: live.ClassInference, BytesIn: 5, LastSeen: time.Time{}.Add(time.Minute)})
	for agent, want := range map[string]agentCoverage{
		"claude":   {live.Decoded, "aicapture probe", "/usr/bin/claude"},
		"codex":    {live.TrafficOnly, "connections only", "no safe place"},
		"crush":    {live.Decoded, "eCapture, Go TLS", "/usr/bin/crush"},
		"gemini":   {live.Decoded, "eCapture, OpenSSL", ""},
		"aider":    {live.TrafficOnly, "connections only", "uses an inference API, but its requests can't be read"},
		"opencode": {},
	} {
		if got := c.of(agent); got != want {
			t.Errorf("%s: %+v", agent, got)
		}
	}
}

func TestCaptureAllWritesOneStream(t *testing.T) {
	cfg, set, _ := testCaptureConfig(t)
	matcher := profiles.NewMatcher(set, fakeProcLookup{procs: map[int64]profiles.ProcInfo{42: {PID: 42, Comm: "crush", Exe: "/usr/bin/crush"}}})
	flows := &fakeFlowSource{events: []flowspy.SocketEvent{{Kind: flowspy.EventSend, Time: time.Now(), PID: 42, Comm: "crush", Protocol: "tcp",
		LocalAddr: netip.MustParseAddrPort("10.0.0.2:55555"), RemoteAddr: netip.MustParseAddrPort("1.2.3.4:443"), Bytes: 9}}}
	var stdout bytes.Buffer
	e := newExporter(&stdout, io.Discard, true)
	ctx, cancel := context.WithCancel(t.Context())
	req, resp := exchangeRecords(time.Now())
	err := runAll(ctx, set, matcher, e, func() (flowspy.Source, error) { return flows, nil }, io.Discard, func(ctx context.Context, hooks captureHooks) error {
		hooks.OnOps(live.OpEvent{Probe: "gotls:/usr/bin/crush", Code: "probe_started"})
		return runCaptureLoop(ctx, cfg, set, matcher, supervisorFn(func(ctx context.Context, records chan<- ecapture.Record) error {
			records <- req
			records <- resp
			time.Sleep(200 * time.Millisecond)
			cancel()
			<-ctx.Done()
			return nil
		}), e.requests(), hooks, io.Discard)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.close(t.Context()); err != nil {
		t.Fatal(err)
	}
	last := map[any]map[string]any{}
	for _, l := range jsonLines(t, stdout.String()) {
		last[l["schema"]] = l
	}
	if last["aicapture.request.v1"]["agent"] != "crush" || last["aicapture.event.v1"]["coverage"] != "decoded" {
		t.Fatalf("got %v", last)
	}
	if f := last["aicapture.traffic.v1"]; f["inference_decoded"] != true || f["destination"] != "inference" {
		t.Fatalf("flow = %v", f)
	}
}

func TestCaptureAllStopsWhenOneSideFails(t *testing.T) {
	_, set, matcher := testCaptureConfig(t)
	boom := errors.New("boom")
	wait := func(ctx context.Context, _ captureHooks) error { <-ctx.Done(); return nil }
	e := newExporter(io.Discard, io.Discard, true)
	if err := runAll(t.Context(), set, matcher, e, func() (flowspy.Source, error) { return nil, boom }, io.Discard, wait); !errors.Is(err, boom) {
		t.Fatalf("flow failure: %v", err)
	}
	fail := func(context.Context, captureHooks) error { return boom }
	if err := runAll(t.Context(), set, matcher, e, func() (flowspy.Source, error) { return &fakeFlowSource{}, nil }, io.Discard, fail); !errors.Is(err, boom) {
		t.Fatalf("capture failure: %v", err)
	}
	e.close(t.Context())
}

func TestAllModeNeedsJSON(t *testing.T) {
	path := t.TempDir() + "/c.toml"
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := runCaptureCmd([]string{"--config", path, "--mode", "all", "--sink", "langfuse"}, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), "all mode requires --sink json") {
		t.Fatalf("code %d, stderr %q", code, stderr.String())
	}
}
