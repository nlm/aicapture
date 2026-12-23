package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/flowspy"
	"github.com/nlm/aicapture/internal/langfuse"
	"github.com/nlm/aicapture/internal/metrics"
	"github.com/nlm/aicapture/internal/profiles"
)

type supervisorFn func(ctx context.Context, records chan<- ecapture.Record) error

func (f supervisorFn) Run(ctx context.Context, records chan<- ecapture.Record) error {
	return f(ctx, records)
}

type recordSink struct {
	records []metrics.Record
}

func (s *recordSink) Emit(r metrics.Record)       { s.records = append(s.records, r) }
func (s *recordSink) Done() <-chan struct{}       { return nil }
func (s *recordSink) Close(context.Context) error { return nil }

func testCaptureConfig(t *testing.T) (config.Config, *profiles.Set, *profiles.Matcher) {
	t.Helper()
	cfg := config.Defaults()
	set, err := profiles.Resolve(cfg, nil, func(string) (string, error) { return "", os.ErrNotExist })
	if err != nil {
		t.Fatal(err)
	}
	return cfg, set, profiles.NewMatcher(set, nil)
}

func TestFormatOpsLine(t *testing.T) {
	at := time.Date(2026, 12, 19, 10, 2, 3, 0, time.UTC)
	line := formatOpsLine(at, "warn", "tls", "probe_log", "missing_connection_start")
	for _, want := range []string{"10:02:03", "warn", "tls", "probe_log", "missing_connection_start"} {
		if !strings.Contains(line, want) {
			t.Fatalf("line %q missing %q", line, want)
		}
	}
}

func exchangeRecords(t0 time.Time) (ecapture.Record, ecapture.Record) {
	reqBody := `{"model":"gpt-4o-mini","stream":true}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	sseData := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"
	done := "data: [DONE]\n\n"
	chunk := func(s string) string { return fmt.Sprintf("%x\r\n%s\r\n", len(s), s) }
	resp := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n" + chunk(sseData) + chunk(done) + "0\r\n\r\n"
	reqRec := ecapture.Record{
		Time: t0, ConnectionID: "c1", Direction: "request", Kind: "stream_chunk",
		SrcIP: "10.0.0.2", SrcPort: 55555, DstIP: "1.2.3.4", DstPort: 443,
		Offset: 0, Length: uint32(len(req)), Data: []byte(req), PID: 42, PName: "crush",
	}
	respRec := ecapture.Record{
		Time: t0.Add(500 * time.Millisecond), ConnectionID: "c1", Direction: "response", Kind: "stream_chunk",
		SrcIP: "1.2.3.4", SrcPort: 443, DstIP: "10.0.0.2", DstPort: 55555,
		Offset: 0, Length: uint32(len(resp)), Data: []byte(resp), PID: 42, PName: "crush",
	}
	return reqRec, respRec
}

func TestRunCaptureLoopWritesRows(t *testing.T) {
	cfg, set, matcher := testCaptureConfig(t)
	t0 := time.Now().Add(-time.Second)
	reqRec, respRec := exchangeRecords(t0)
	ctx, cancel := context.WithCancel(context.Background())
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		cancel()
		<-runCtx.Done()
		return nil
	})
	sink := &recordSink{}
	var updates []metrics.Record
	hooks := captureHooks{OnUpdate: func(r metrics.Record) { updates = append(updates, r) }}
	if err := runCaptureLoop(ctx, cfg, set, matcher, fake, sink, hooks, io.Discard); err != nil {
		t.Fatalf("runCaptureLoop = %v", err)
	}
	if len(sink.records) != 1 || !sink.records[0].Finished {
		t.Fatalf("records = %+v", sink.records)
	}
	rec := sink.records[0]
	if rec.Model != "gpt-4o-mini" || rec.Host != "api.openai.com" || rec.TTFTMS == nil || rec.Agent != "crush" {
		t.Fatalf("record = %+v", rec)
	}
	if len(updates) < 2 || !updates[len(updates)-1].Finished {
		t.Fatalf("updates = %+v", updates)
	}

	fatal := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		return errors.New("boom")
	})
	err := runCaptureLoop(context.Background(), cfg, set, matcher, fatal, &recordSink{}, captureHooks{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected propagated error, got %v", err)
	}
}

func TestRunCaptureLoopEmitsInferenceCorrelation(t *testing.T) {
	cfg, set, matcher := testCaptureConfig(t)
	t0 := time.Now().Add(-time.Second)
	reqRec, respRec := exchangeRecords(t0)
	ctx, cancel := context.WithCancel(context.Background())
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		cancel()
		<-runCtx.Done()
		return nil
	})
	type call struct {
		pid    int64
		remote string
		agent  string
	}
	var calls []call
	hooks := captureHooks{OnInference: func(pid int64, remote netip.AddrPort, agent, _ string) {
		calls = append(calls, call{pid, remote.String(), agent})
	}}
	if err := runCaptureLoop(ctx, cfg, set, matcher, fake, &recordSink{}, hooks, io.Discard); err != nil {
		t.Fatalf("runCaptureLoop = %v", err)
	}
	if len(calls) != 1 || calls[0].pid != 42 || calls[0].remote != "1.2.3.4:443" || calls[0].agent != "crush" {
		t.Fatalf("correlation calls = %+v", calls)
	}
}

func TestCaptureCommandFailsWithDoctorHint(t *testing.T) {
	bin := writeFakeEcapture(t, "ecapture", "case \"$*\" in *--help*) echo '--text-raw --text-source pcapng'; exit 0;; esac\nexit 1\n")
	cfgPath := writeCLIConfig(t, "ecapture_bin = \""+bin+"\"\n")
	var stdout, stderr bytes.Buffer
	code := Run([]string{"capture", "--mode", "inference", "--config", cfgPath}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("capture exit=%d stderr=%q", code, stderr.String())
	}
	for _, want := range []string{"exited during startup", "aicapture doctor"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("capture stderr missing %q: %q", want, stderr.String())
		}
	}
}

func TestCaptureSinkValidation(t *testing.T) {
	t.Setenv("LANGFUSE_HOST", "")
	t.Setenv("LANGFUSE_PUBLIC_KEY", "")
	t.Setenv("LANGFUSE_SECRET_KEY", "")

	var stdout, stderr bytes.Buffer
	if code := Run([]string{"capture", "--sink", "bogus", "--config", writeEmptyConfig(t)}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "sink") {
		t.Fatalf("bogus sink exit=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"watch"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage:") || !strings.Contains(stderr.String(), "capture") || strings.Contains(stderr.String(), "watch") {
		t.Fatalf("watch command exit=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	cfgSQLite := writeCLIConfig(t, "sink = \"sqlite\"\n")
	if code := Run([]string{"capture", "--config", cfgSQLite}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "invalid sink") {
		t.Fatalf("sqlite config exit=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	cfgPath := writeCLIConfig(t, "sink = \"langfuse\"\n")
	code := Run([]string{"capture", "--config", cfgPath}, &stdout, &stderr)
	if code != 1 || (!strings.Contains(stderr.String(), "langfuse host") && !strings.Contains(stderr.String(), "LANGFUSE_PUBLIC_KEY")) {
		t.Fatalf("langfuse missing config exit=%d stderr=%q", code, stderr.String())
	}
}

func TestCaptureLoopJSONSink(t *testing.T) {
	cfg, set, matcher := testCaptureConfig(t)
	t0 := time.Now().Add(-time.Second)
	reqRec, respRec := exchangeRecords(t0)
	ctx, cancel := context.WithCancel(context.Background())
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		cancel()
		<-runCtx.Done()
		return nil
	})
	var stdout, stderr bytes.Buffer
	sink := newJSONSink(&stdout, &stderr)
	if err := runCaptureLoop(ctx, cfg, set, matcher, fake, sink, captureHooks{}, &stderr); err != nil {
		t.Fatalf("runCaptureLoop = %v", err)
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("stdout lines = %d: %q (stderr=%q)", len(lines), stdout.String(), stderr.String())
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &obj); err != nil {
		t.Fatalf("stdout line not JSON: %v: %q", err, lines[0])
	}
	if obj["schema"] != "aicapture.request.v1" {
		t.Fatalf("schema = %v", obj["schema"])
	}
	if obj["agent"] != "crush" {
		t.Fatalf("agent = %v", obj["agent"])
	}
	if strings.TrimSpace(stderr.String()) != "" {
		t.Fatalf("unexpected stderr diagnostics: %q", stderr.String())
	}
}

func TestCaptureLoopLangfuseSink(t *testing.T) {
	batchCh := make(chan []string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Batch []struct {
				Type string `json:"type"`
			} `json:"batch"`
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("langfuse payload: %v", err)
		}
		types := make([]string, 0, len(payload.Batch))
		for _, ev := range payload.Batch {
			types = append(types, ev.Type)
		}
		batchCh <- types
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg, set, matcher := testCaptureConfig(t)
	t0 := time.Now().Add(-time.Second)
	reqRec, respRec := exchangeRecords(t0)
	ctx, cancel := context.WithCancel(context.Background())
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		cancel()
		<-runCtx.Done()
		return nil
	})
	var stdout, stderr bytes.Buffer
	sink, err := newLangfuseSink(config.LangfuseSettings{Host: srv.URL, PublicKey: "pk", SecretKey: "sk"}, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if err := runCaptureLoop(ctx, cfg, set, matcher, fake, sink, captureHooks{}, &stderr); err != nil {
		t.Fatalf("runCaptureLoop = %v", err)
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case types := <-batchCh:
		if len(types) != 2 || types[0] != "trace-create" || types[1] != "generation-create" {
			t.Fatalf("batch types = %v", types)
		}
	case <-time.After(time.Second):
		t.Fatal("langfuse batch not received")
	}
	if strings.TrimSpace(stderr.String()) != "" {
		t.Fatalf("unexpected stderr diagnostics: %q", stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "" {
		t.Fatalf("langfuse sink wrote stdout: %q", stdout.String())
	}
}

func TestDoctorLangfuseHostFlag(t *testing.T) {
	t.Setenv("LANGFUSE_HOST", "https://env-host.example")
	t.Setenv("LANGFUSE_PUBLIC_KEY", "pk-secret")
	t.Setenv("LANGFUSE_SECRET_KEY", "sk-secret")
	bin := writeFakeEcapture(t, "ecapture", "case \"$*\" in *--help*) echo '--text-raw --text-source pcapng'; exit 0;; esac\nexit 0\n")
	cfgPath := writeCLIConfig(t, "sink = \"langfuse\"\necapture_bin = \""+bin+"\"\n")
	var stdout, stderr bytes.Buffer
	code := Run([]string{"doctor", "--config", cfgPath, "--langfuse-host", "https://flag-host.example"}, &stdout, &stderr)
	out := stdout.String()
	if code != 0 {
		t.Fatalf("doctor exit=%d stdout=%q stderr=%q", code, out, stderr.String())
	}
	if !strings.Contains(out, "OK langfuse:") || !strings.Contains(out, "https://flag-host.example") {
		t.Fatalf("doctor output missing langfuse flag host:\n%s", out)
	}
	for _, secret := range []string{"pk-secret", "sk-secret"} {
		if strings.Contains(out, secret) || strings.Contains(stderr.String(), secret) {
			t.Fatalf("doctor output leaked key %q:\n%s\n%s", secret, out, stderr.String())
		}
	}
}

type epipeWriter struct {
	once  sync.Once
	wrote chan struct{}
}

func newEPIPEWriter() *epipeWriter {
	return &epipeWriter{wrote: make(chan struct{})}
}

func (w *epipeWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.wrote) })
	return 0, syscall.EPIPE
}

type failingSink struct {
	err error
}

func (failingSink) Emit(metrics.Record)           {}
func (failingSink) Done() <-chan struct{}         { return nil }
func (s failingSink) Close(context.Context) error { return s.err }

func TestRunCaptureLoopJSONSinkEPIPEStopsCleanly(t *testing.T) {
	cfg, set, matcher := testCaptureConfig(t)
	t0 := time.Now().Add(-time.Second)
	reqRec, respRec := exchangeRecords(t0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writer := newEPIPEWriter()
	var stderr bytes.Buffer
	sink := newJSONSink(writer, &stderr)
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		<-runCtx.Done()
		return nil
	})
	loopDone := make(chan error, 1)
	go func() {
		loopDone <- runCaptureLoop(ctx, cfg, set, matcher, fake, sink, captureHooks{}, &stderr)
	}()
	select {
	case err := <-loopDone:
		if err != nil {
			t.Fatalf("runCaptureLoop = %v, want nil on EPIPE", err)
		}
	case <-time.After(time.Second):
		t.Fatal("runCaptureLoop did not stop after JSON sink EPIPE")
	}
	select {
	case <-writer.wrote:
	case <-time.After(time.Second):
		t.Fatal("JSON sink never attempted a write")
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Second)
	defer closeCancel()
	if err := sink.Close(closeCtx); !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("Close = %v, want EPIPE", err)
	}
}

func TestCloseCaptureSinkEPIPEIsCleanExit(t *testing.T) {
	var stderr bytes.Buffer
	if code := closeCaptureSink(failingSink{err: syscall.EPIPE}, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("EPIPE close exit=%d stderr=%q", code, stderr.String())
	}
	if code := closeCaptureSink(failingSink{}, &stderr); code != 0 {
		t.Fatalf("nil close exit=%d stderr=%q", code, stderr.String())
	}
	stderr.Reset()
	if code := closeCaptureSink(failingSink{err: errors.New("boom")}, &stderr); code != 1 || !strings.Contains(stderr.String(), "boom") {
		t.Fatalf("error close exit=%d stderr=%q", code, stderr.String())
	}
}

func TestCaptureLoopLangfuseFailureReported(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedOnce.Do(func() { close(started) })
		<-release
		attempts.Add(1)
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer srv.Close()

	cfg, set, matcher := testCaptureConfig(t)
	t0 := time.Now().Add(-time.Second)
	reqRec, respRec := exchangeRecords(t0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		cancel()
		<-runCtx.Done()
		return nil
	})
	var stderr bytes.Buffer
	sink, err := newLangfuseSinkWithConfig(config.LangfuseSettings{Host: srv.URL, PublicKey: "pk", SecretKey: "sk"}, &stderr, langfuse.Config{
		BatchSize: 1, FlushInterval: time.Hour, MaxRetries: 2, RetryBackoff: time.Millisecond,
		QueueSize: 4, RequestTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	loopDone := make(chan error, 1)
	go func() {
		loopDone <- runCaptureLoop(ctx, cfg, set, matcher, fake, sink, captureHooks{}, &stderr)
	}()
	select {
	case err := <-loopDone:
		if err != nil {
			t.Fatalf("runCaptureLoop = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("runCaptureLoop blocked while Langfuse request was hanging")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("Langfuse request never started")
	}
	close(release)
	if err := sink.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
	if !strings.Contains(stderr.String(), "langfuse export error") {
		t.Fatalf("stderr missing export error: %q", stderr.String())
	}
}

type fakeFlowSource struct {
	events []flowspy.SocketEvent
	scopes [][]int64
	closed bool
}

func (f *fakeFlowSource) Run(ctx context.Context, emit func(flowspy.SocketEvent)) error {
	for _, ev := range f.events {
		emit(ev)
	}
	return nil
}

func (f *fakeFlowSource) SetScope(pids []int64) error {
	f.scopes = append(f.scopes, append([]int64(nil), pids...))
	return nil
}

func (f *fakeFlowSource) Close() error {
	f.closed = true
	return nil
}

type fakeProcLookup struct {
	procs map[int64]profiles.ProcInfo
}

func (f fakeProcLookup) Lookup(pid int64) (profiles.ProcInfo, bool) {
	p, ok := f.procs[pid]
	return p, ok
}

func (f fakeProcLookup) List() []profiles.ProcInfo {
	out := make([]profiles.ProcInfo, 0, len(f.procs))
	for _, p := range f.procs {
		out = append(out, p)
	}
	return out
}

func TestTrafficSinkFlowInput(t *testing.T) {
	oldFactory := flowSourceFactory
	t.Cleanup(func() { flowSourceFactory = oldFactory })

	src := &fakeFlowSource{events: []flowspy.SocketEvent{{
		Kind:       flowspy.EventSend,
		Time:       time.Unix(100, 0),
		PID:        42,
		Comm:       "crush",
		Protocol:   "tcp",
		LocalAddr:  netip.MustParseAddrPort("10.0.0.2:55555"),
		RemoteAddr: netip.MustParseAddrPort("203.0.113.9:443"),
		Bytes:      123,
	}}}
	flowSourceFactory = func() (flowspy.Source, error) { return src, nil }

	cfg := config.Defaults()
	set, err := profiles.Resolve(cfg, []string{"crush"}, func(string) (string, error) { return "", os.ErrNotExist })
	if err != nil {
		t.Fatal(err)
	}
	matcher := profiles.NewMatcher(set, fakeProcLookup{procs: map[int64]profiles.ProcInfo{
		42: {PID: 42, PPID: 1, Comm: "crush", Exe: "/usr/local/bin/crush", Cgroup: "/user.slice/agent.scope"},
	}})

	var stdout, stderr bytes.Buffer
	sink := newTrafficSink(&stdout, &stderr)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := runTraffic(ctx, set, matcher, sink, nil, io.Discard); err != nil {
		t.Fatalf("runTraffic = %v", err)
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("stdout lines = %d: %q (stderr=%q)", len(lines), stdout.String(), stderr.String())
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &obj); err != nil {
		t.Fatalf("stdout line not JSON: %v: %q", err, lines[0])
	}
	if obj["schema"] != "aicapture.traffic.v1" || obj["agent"] != "crush" || obj["bytes_out"] != float64(123) ||
		obj["cgroup"] != "/user.slice/agent.scope" {
		t.Fatalf("traffic record = %v", obj)
	}
	if len(src.scopes) == 0 {
		t.Fatal("SetScope was never called")
	}
	found := false
	for _, pid := range src.scopes[len(src.scopes)-1] {
		if pid == 42 {
			found = true
		}
	}
	if !found {
		t.Fatalf("scope = %v, want pid 42", src.scopes[len(src.scopes)-1])
	}
	if !src.closed {
		t.Fatal("source not closed")
	}
}

func TestCaptureTrafficCollectorStartFailure(t *testing.T) {
	oldFactory := flowSourceFactory
	t.Cleanup(func() { flowSourceFactory = oldFactory })
	flowSourceFactory = func() (flowspy.Source, error) { return nil, errors.New("BTF missing") }

	var stdout, stderr bytes.Buffer
	code := Run([]string{"capture", "--mode", "traffic", "--config", writeEmptyConfig(t)}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("traffic capture exit=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "BTF missing") {
		t.Fatalf("stderr missing collector error: %q", stderr.String())
	}
	if strings.Contains(stdout.String(), "aicapture.traffic.v1") {
		t.Fatalf("unexpected traffic output on failure: %q", stdout.String())
	}
}

func TestOpsLineIsSafeOnATerminal(t *testing.T) {
	line := formatOpsLine(time.Unix(0, 0), "warn", "tls", "x", "a\x1b[2Jb\nc\u009bd é")
	if strings.ContainsAny(line, "\x1b\n\u009b") || !strings.Contains(line, "é") {
		t.Fatalf("line = %q", line)
	}
}

func TestMaxRequestBodyReachesTheRecords(t *testing.T) {
	cfg, set, matcher := testCaptureConfig(t)
	cfg.CapturePayloads, cfg.MaxRequestBody = true, 10
	reqRec, respRec := exchangeRecords(time.Now().Add(-time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		cancel()
		<-runCtx.Done()
		return nil
	})
	sink := &recordSink{}
	if err := runCaptureLoop(ctx, cfg, set, matcher, fake, sink, captureHooks{}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(sink.records) != 1 || len(sink.records[0].RequestPayload) != 10 {
		t.Fatalf("records = %+v", sink.records)
	}
}
