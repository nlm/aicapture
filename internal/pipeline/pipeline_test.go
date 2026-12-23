package pipeline

import (
	"encoding/hex"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

func rawRecord(at time.Time, conn, dir string, offset uint64, payload []byte) string {
	return rawRecordProc(at, conn, dir, offset, payload, 42, "crush")
}

func rawRecordProc(at time.Time, conn, dir string, offset uint64, payload []byte, pid int64, pname string) string {
	return fmt.Sprintf("[log_type=event capture_format=text module=tls] [%s] http/1.1 %s 10.0.0.2:55555 -> 1.2.3.4:443 pid=%d pname=%q connection=%q kind=stream_chunk offset=%d length=%d encoding=hex metadata={}\n%s\n\n",
		at.UTC().Format(time.RFC3339Nano), dir, pid, pname, conn, offset, len(payload), hex.EncodeToString(payload))
}

func streamEndRecord(at time.Time, conn string, pid int64, pname string) string {
	return fmt.Sprintf("[log_type=event capture_format=text module=tls] [%s] http/1.1 response 1.2.3.4:443 -> 10.0.0.2:55555 pid=%d pname=%q connection=%q kind=stream_end offset=0 end=true length=0 encoding=hex metadata={}\n\n",
		at.UTC().Format(time.RFC3339Nano), pid, pname, conn)
}

func httpChunk(s string) string {
	return fmt.Sprintf("%x\r\n%s\r\n", len(s), s)
}

func feedStream(t *testing.T, p *Pipeline, stream string) {
	t.Helper()
	parser := ecapture.NewParser(strings.NewReader(stream))
	for {
		rec, err := parser.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		p.HandleRecord(*rec)
	}
}

func feedExchange(t *testing.T, p *Pipeline, host, path string, pid int64, pname string) {
	t.Helper()
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	reqBody := `{"model":"claude-sonnet-4","stream":false}`
	reqHead := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", path, host, len(reqBody))
	respBody := `{"id":"x","choices":[{"message":{"content":"hello"}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`
	respHead := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", len(respBody))
	conn := "ex1"
	stream := rawRecordProc(t0, conn, "request", 0, []byte(reqHead), pid, pname) +
		rawRecordProc(t0.Add(time.Millisecond), conn, "request", uint64(len(reqHead)), []byte(reqBody), pid, pname) +
		rawRecordProc(t0.Add(2*time.Millisecond), conn, "response", 0, []byte(respHead), pid, pname) +
		rawRecordProc(t0.Add(3*time.Millisecond), conn, "response", uint64(len(respHead)), []byte(respBody), pid, pname) +
		streamEndRecord(t0.Add(4*time.Millisecond), conn, pid, pname)
	feedStream(t, p, stream)
}

func rawRecordTuple(at time.Time, conn, dir, src, dst string, offset uint64, payload []byte, pid int64, pname string) string {
	return fmt.Sprintf("[log_type=event capture_format=text module=tls] [%s] http/1.1 %s %s -> %s pid=%d pname=%q connection=%q kind=stream_chunk offset=%d length=%d encoding=hex metadata={}\n%s\n\n",
		at.UTC().Format(time.RFC3339Nano), dir, src, dst, pid, pname, conn, offset, len(payload), hex.EncodeToString(payload))
}

func streamEndRecordTuple(at time.Time, conn, src, dst string, pid int64, pname string) string {
	return fmt.Sprintf("[log_type=event capture_format=text module=tls] [%s] http/1.1 response %s -> %s pid=%d pname=%q connection=%q kind=stream_end offset=0 end=true length=0 encoding=hex metadata={}\n\n",
		at.UTC().Format(time.RFC3339Nano), src, dst, pid, pname, conn)
}

func feedExchangeWithTuple(t *testing.T, p *Pipeline, host, path string, pid int64, pname, local, remote string) {
	t.Helper()
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	reqBody := `{"model":"claude-sonnet-4","stream":false}`
	reqHead := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", path, host, len(reqBody))
	respBody := `{"id":"x","choices":[{"message":{"content":"hello"}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`
	respHead := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", len(respBody))
	conn := "ex1"
	stream := rawRecordTuple(t0, conn, "request", local, remote, 0, []byte(reqHead), pid, pname) +
		rawRecordTuple(t0.Add(time.Millisecond), conn, "request", local, remote, uint64(len(reqHead)), []byte(reqBody), pid, pname) +
		rawRecordTuple(t0.Add(2*time.Millisecond), conn, "response", remote, local, 0, []byte(respHead), pid, pname) +
		rawRecordTuple(t0.Add(3*time.Millisecond), conn, "response", remote, local, uint64(len(respHead)), []byte(respBody), pid, pname) +
		streamEndRecordTuple(t0.Add(4*time.Millisecond), conn, remote, local, pid, pname)
	feedStream(t, p, stream)
}

func TestPipelineEmitsInferenceCorrelationOnce(t *testing.T) {
	type call struct {
		pid    int64
		remote string
		agent  string
		host   string
	}
	var calls []call
	opts := Options{
		Metrics:   metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
		Attribute: func(int64, string) string { return "claude" },
		OnInference: func(pid int64, remote netip.AddrPort, agent, host string) {
			calls = append(calls, call{pid, remote.String(), agent, host})
		},
	}
	p := NewPipeline(opts)
	feedExchangeWithTuple(t, p, "api.anthropic.com", "/v1/messages", 42, "claude", "10.0.0.2:50000", "1.2.3.4:443")
	if len(calls) != 1 || calls[0].pid != 42 || calls[0].remote != "1.2.3.4:443" || calls[0].agent != "claude" || calls[0].host != "api.anthropic.com" {
		t.Fatalf("correlation calls = %+v", calls)
	}
}

func pipelineOptions() Options {
	return Options{Metrics: metrics.Options{
		EndpointPatterns: []string{"/v1/chat/completions", "/v1/completions", "/v1/responses", "/v1/messages"},
	}}
}

func TestPipelineOpenAIStreamEndToEnd(t *testing.T) {
	var updates []metrics.Record
	var onRecords []metrics.Record
	opts := pipelineOptions()
	opts.OnUpdate = func(r metrics.Record) { updates = append(updates, r) }
	opts.OnRecord = func(r metrics.Record) { onRecords = append(onRecords, r) }
	p := NewPipeline(opts)
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	reqBody := `{"model":"gpt-4o-mini","stream":true}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	respHead := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n"
	part1 := `data: {"choices":[{"delta":{"content":"hel`
	part2 := "lo\"}}]}\n\n"
	usage := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3}}\n\n"
	done := "data: [DONE]\n\n"
	c1 := httpChunk(part1)
	c2 := httpChunk(part2)
	c3 := httpChunk(usage)
	c4 := httpChunk(done) + "0\r\n\r\n"
	stream := rawRecord(t0, "c1", "request", 0, []byte(req)) +
		rawRecord(t0.Add(100*time.Millisecond), "c1", "response", 0, []byte(respHead))
	off := uint64(len(respHead))
	stream += rawRecord(t0.Add(400*time.Millisecond), "c1", "response", off, []byte(c1))
	off += uint64(len(c1))
	stream += rawRecord(t0.Add(420*time.Millisecond), "c1", "response", off, []byte(c2))
	off += uint64(len(c2))
	stream += rawRecord(t0.Add(510*time.Millisecond), "c1", "response", off, []byte(c3))
	off += uint64(len(c3))
	stream += rawRecord(t0.Add(511*time.Millisecond), "c1", "response", off, []byte(c4))
	feedStream(t, p, stream)

	if len(onRecords) != 1 || !onRecords[0].Finished {
		t.Fatalf("OnRecord calls = %+v", onRecords)
	}
	if len(updates) < 2 {
		t.Fatalf("OnUpdate calls = %+v, want pending and finished", updates)
	}
	r := onRecords[0]
	if r.Model != "gpt-4o-mini" || !r.Stream || !r.Finished || r.TTFTMS == nil {
		t.Fatalf("record: %+v", r)
	}
	if r.OutputTokens == nil && r.OutputTokensEstimated == nil {
		t.Fatalf("expected token count: %+v", r)
	}
}

func TestPipelineNonStreaming(t *testing.T) {
	var updates []metrics.Record
	var onRecords []metrics.Record
	opts := pipelineOptions()
	opts.OnUpdate = func(r metrics.Record) { updates = append(updates, r) }
	opts.OnRecord = func(r metrics.Record) { onRecords = append(onRecords, r) }
	p := NewPipeline(opts)
	t0 := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	reqBody := `{"model":"gpt-4o-mini","stream":false}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	respHead := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n"
	jsonBody := `{"id":"x","choices":[{"message":{"content":"hello world"}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`
	body := httpChunk(jsonBody) + "0\r\n\r\n"
	stream := rawRecord(t0, "c1", "request", 0, []byte(req)) +
		rawRecord(t0.Add(100*time.Millisecond), "c1", "response", 0, []byte(respHead)) +
		rawRecord(t0.Add(150*time.Millisecond), "c1", "response", uint64(len(respHead)), []byte(body))
	feedStream(t, p, stream)
	if len(onRecords) != 1 || !onRecords[0].Finished {
		t.Fatalf("OnRecord calls = %+v", onRecords)
	}
	if len(updates) < 2 {
		t.Fatalf("OnUpdate calls = %+v, want pending and finished", updates)
	}
	r := onRecords[0]
	if r.Stream || r.TTFTMS != nil {
		t.Fatalf("non-stream record: %+v", r)
	}
	if r.InputTokens == nil || *r.InputTokens != 4 || r.OutputTokens == nil || *r.OutputTokens != 2 {
		t.Fatalf("tokens: %+v", r)
	}
}

func TestPipelineSweepFinalizesIncomplete(t *testing.T) {
	var updates []metrics.Record
	opts := pipelineOptions()
	opts.OnUpdate = func(r metrics.Record) { updates = append(updates, r) }
	p := NewPipeline(opts)
	t0 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	reqBody := `{"model":"gpt-4o-mini","stream":true}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	respHead := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n"
	stream := rawRecord(t0, "c1", "request", 0, []byte(req)) +
		rawRecord(t0.Add(time.Millisecond), "c1", "response", 0, []byte(respHead))
	feedStream(t, p, stream)
	p.Sweep(t0.Add(3 * time.Minute))
	if len(updates) < 2 {
		t.Fatalf("updates after sweep: %+v", updates)
	}
	last := updates[len(updates)-1]
	if !last.Finished || !strings.Contains(last.Error, "incomplete") {
		t.Fatalf("records after sweep: %+v", updates)
	}
}

func TestPipelineUnparsedCounterRollup(t *testing.T) {
	var updates []metrics.Record
	var ops []live.OpEvent
	opts := pipelineOptions()
	opts.OnUpdate = func(r metrics.Record) { updates = append(updates, r) }
	opts.OnOps = func(ev live.OpEvent) { ops = append(ops, ev) }
	p := NewPipeline(opts)
	t0 := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)
	stream := rawRecord(t0, "u1", "request", 0, []byte{0x00, 0x01, 0x02, 0x03})
	feedStream(t, p, stream)
	p.FlushOps(t0.Add(time.Minute))
	if len(ops) != 1 || ops[0].Code != "unparsed" || ops[0].Count != 1 {
		t.Fatalf("ops after flush: %+v", ops)
	}
	p.FlushOps(t0.Add(2 * time.Minute))
	if len(ops) != 1 {
		t.Fatalf("second flush emitted: %+v", ops)
	}
	if len(updates) != 0 {
		t.Fatalf("unparsed must not emit records: %+v", updates)
	}
}

func TestPipelinePendingVisible(t *testing.T) {
	var updates []metrics.Record
	opts := pipelineOptions()
	opts.OnUpdate = func(r metrics.Record) { updates = append(updates, r) }
	p := NewPipeline(opts)
	t0 := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	reqBody := `{"model":"gpt-4o-mini","stream":true}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	feedStream(t, p, rawRecord(t0, "c1", "request", 0, []byte(req)))
	if len(updates) != 1 || updates[0].Finished || updates[0].Model != "gpt-4o-mini" || !updates[0].Stream {
		t.Fatalf("pending updates: %+v", updates)
	}
}

func TestPipelineNilCallbacksAreSafe(t *testing.T) {
	p := NewPipeline(pipelineOptions())
	t0 := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	reqBody := `{"model":"gpt-4o","stream":false}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	resp := `{"usage":{"prompt_tokens":1,"completion_tokens":2}}`
	stream := rawRecord(t0, "c1", "request", 0, []byte(req)) +
		rawRecord(t0.Add(time.Millisecond), "c1", "response", 0, []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: "+fmt.Sprint(len(resp))+"\r\n\r\n"+resp))
	feedStream(t, p, stream)
	p.Close()
}

func TestPipelineRoutesAgentOptionsAndCachesAttribution(t *testing.T) {
	var updates, finished []metrics.Record
	opts := Options{
		Metrics: metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
		Attribute: func(pid int64, pname string) string {
			if pname == "claude" {
				return "claude"
			}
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
		Metrics:   metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
		Attribute: func(pid int64, pname string) string { calls++; return "claude" },
		OnRecord:  func(r metrics.Record) {},
	}
	p := NewPipeline(opts)
	feedExchange(t, p, "api.anthropic.com", "/v1/messages", 42, "claude")
	if calls != 1 {
		t.Fatalf("Attribute calls = %d, want cached once per exchange", calls)
	}
}

func TestPipelineEmptyAgentFallsBackToBaseMetrics(t *testing.T) {
	var finished []metrics.Record
	opts := Options{
		Metrics:    metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
		MetricsFor: func(agent string) metrics.Options { return metrics.Options{} },
		OnRecord:   func(r metrics.Record) { finished = append(finished, r) },
	}
	p := NewPipeline(opts)
	feedExchange(t, p, "api.anthropic.com", "/v1/messages", 42, "claude")
	if len(finished) != 1 || finished[0].Agent != "" {
		t.Fatalf("finished = %+v", finished)
	}
}

func feedExchangeProcs(t *testing.T, p *Pipeline, host, path string, firstPID int64, firstPName string, laterPID int64, laterPName string) {
	t.Helper()
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	reqBody := `{"model":"claude-sonnet-4","stream":false}`
	reqHead := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", path, host, len(reqBody))
	respBody := `{"id":"x","choices":[{"message":{"content":"hello"}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`
	respHead := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", len(respBody))
	conn := "ex1"
	stream := rawRecordProc(t0, conn, "request", 0, []byte(reqHead), firstPID, firstPName) +
		rawRecordProc(t0.Add(time.Millisecond), conn, "request", uint64(len(reqHead)), []byte(reqBody), laterPID, laterPName) +
		rawRecordProc(t0.Add(2*time.Millisecond), conn, "response", 0, []byte(respHead), laterPID, laterPName) +
		rawRecordProc(t0.Add(3*time.Millisecond), conn, "response", uint64(len(respHead)), []byte(respBody), laterPID, laterPName) +
		streamEndRecord(t0.Add(4*time.Millisecond), conn, laterPID, laterPName)
	feedStream(t, p, stream)
}

func TestPipelineReleasesExchangeAgentCache(t *testing.T) {
	var finished []metrics.Record
	opts := Options{
		Metrics:   metrics.Options{EndpointPatterns: []string{"/v1/chat/completions", "/v1/messages"}},
		Attribute: func(int64, string) string { return "claude" },
		OnRecord:  func(r metrics.Record) { finished = append(finished, r) },
	}
	p := NewPipeline(opts)
	feedExchange(t, p, "api.openai.com", "/v1/chat/completions", 42, "claude")
	if len(finished) != 1 || !finished[0].Finished {
		t.Fatalf("finished = %+v", finished)
	}
	if len(p.exchangeAgent) != 0 {
		t.Fatalf("agent cache leaked after completed exchange: %+v", p.exchangeAgent)
	}

	var swept []metrics.Record
	sweepOpts := opts
	sweepOpts.OnRecord = func(r metrics.Record) { swept = append(swept, r) }
	ps := NewPipeline(sweepOpts)
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	reqBody := `{"model":"gpt-4o-mini","stream":true}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	respHead := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n"
	feedStream(t, ps, rawRecord(t0, "s1", "request", 0, []byte(req))+rawRecord(t0.Add(time.Millisecond), "s1", "response", 0, []byte(respHead)))
	if len(ps.exchangeAgent) != 1 {
		t.Fatalf("active exchange not cached: %+v", ps.exchangeAgent)
	}
	ps.Sweep(t0.Add(3 * time.Minute))
	if len(swept) != 1 || !strings.Contains(swept[0].Error, "incomplete") {
		t.Fatalf("swept records = %+v", swept)
	}
	if len(ps.exchangeAgent) != 0 {
		t.Fatalf("agent cache leaked after swept exchange: %+v", ps.exchangeAgent)
	}

	pi := NewPipeline(opts)
	ignoredReq := fmt.Sprintf("POST /v1/not-observed HTTP/1.1\r\nHost: api.openai.com\r\nContent-Length: 2\r\n\r\n{}")
	ignoredRespBody := `{"ok":true}`
	ignoredRespHead := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", len(ignoredRespBody))
	feedStream(t, pi, rawRecord(t0, "i1", "request", 0, []byte(ignoredReq))+
		rawRecord(t0.Add(time.Millisecond), "i1", "response", 0, []byte(ignoredRespHead))+
		rawRecord(t0.Add(2*time.Millisecond), "i1", "response", uint64(len(ignoredRespHead)), []byte(ignoredRespBody)))
	if len(pi.exchangeAgent) != 0 {
		t.Fatalf("agent cache leaked after ignored exchange: %+v", pi.exchangeAgent)
	}
	if x := pi.extractors["claude"]; x != nil && x.Tracks("i1#1") {
		t.Fatal("extractor state leaked after ignored exchange")
	}
}

func TestPipelineIgnoredExchangeWithResponseDoesNotLeakOrReattribute(t *testing.T) {
	attrCalls := 0
	var updates, finished []metrics.Record
	opts := Options{
		Metrics: metrics.Options{EndpointPatterns: []string{"/v1/chat/completions"}},
		Attribute: func(pid int64, pname string) string {
			attrCalls++
			return "claude"
		},
		OnUpdate: func(r metrics.Record) { updates = append(updates, r) },
		OnRecord: func(r metrics.Record) { finished = append(finished, r) },
	}
	p := NewPipeline(opts)
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	req := fmt.Sprintf("POST /v1/embeddings HTTP/1.1\r\nHost: api.openai.com\r\nContent-Length: 2\r\n\r\n{}")
	respBody := `{"data":[]}`
	respHead := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", len(respBody))
	stream := rawRecord(t0, "i1", "request", 0, []byte(req)) +
		rawRecord(t0.Add(time.Millisecond), "i1", "response", 0, []byte(respHead)) +
		rawRecord(t0.Add(2*time.Millisecond), "i1", "response", uint64(len(respHead)), []byte(respBody)) +
		streamEndRecord(t0.Add(3*time.Millisecond), "i1", 42, "claude")
	feedStream(t, p, stream)
	if len(updates) != 0 || len(finished) != 0 {
		t.Fatalf("ignored exchange emitted records: updates=%+v finished=%+v", updates, finished)
	}
	if len(p.exchangeAgent) != 0 {
		t.Fatalf("agent cache leaked: %+v", p.exchangeAgent)
	}
	if x := p.extractors["claude"]; x == nil || x.Tracks("i1#1") {
		t.Fatalf("extractor state missing or leaked: %+v", x)
	}
	if attrCalls != 1 {
		t.Fatalf("Attribute calls = %d, want 1 across all events", attrCalls)
	}
}

func TestPipelineErrorThenContinueDoesNotLeak(t *testing.T) {
	attrCalls := 0
	var finished []metrics.Record
	opts := Options{
		Metrics: metrics.Options{EndpointPatterns: []string{"/v1/chat/completions"}},
		Attribute: func(pid int64, pname string) string {
			attrCalls++
			return "claude"
		},
		OnRecord: func(r metrics.Record) { finished = append(finished, r) },
	}
	p := NewPipeline(opts)
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	reqBody := `{"model":"m","stream":false}`
	reqHead := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", len(reqBody))
	respBody := `{"choices":[]}`
	respHead := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: nonsense\r\n\r\n"
	stream := rawRecord(t0, "e1", "request", 0, []byte(reqHead)) +
		rawRecord(t0.Add(time.Millisecond), "e1", "request", uint64(len(reqHead)), []byte(reqBody)) +
		rawRecord(t0.Add(2*time.Millisecond), "e1", "response", 0, []byte(respHead)) +
		rawRecord(t0.Add(3*time.Millisecond), "e1", "response", uint64(len(respHead)), []byte(respBody)) +
		streamEndRecord(t0.Add(4*time.Millisecond), "e1", 42, "claude")
	feedStream(t, p, stream)
	if len(finished) != 1 || !strings.Contains(finished[0].Error, "bad response") {
		t.Fatalf("finished = %+v", finished)
	}
	if len(p.exchangeAgent) != 0 {
		t.Fatalf("agent cache leaked after error-then-continue: %+v", p.exchangeAgent)
	}
	if x := p.extractors["claude"]; x == nil || x.Tracks("e1#1") || x.Retired("e1#1") == false {
		t.Fatalf("extractor state/retired mismatch: %+v", x)
	}
	if attrCalls != 1 {
		t.Fatalf("Attribute calls = %d, want 1", attrCalls)
	}
}

func TestPipelineRetainsCachedAgentWhenLaterEventsHaveNoPID(t *testing.T) {
	attrCalls := 0
	var finished []metrics.Record
	opts := Options{
		Metrics: metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
		Attribute: func(pid int64, pname string) string {
			attrCalls++
			if pid == 42 && pname == "claude" {
				return "claude"
			}
			return "other"
		},
		OnRecord: func(r metrics.Record) { finished = append(finished, r) },
	}
	p := NewPipeline(opts)
	feedExchangeProcs(t, p, "api.anthropic.com", "/v1/messages", 42, "claude", 0, "")
	if len(finished) != 1 || !finished[0].Finished {
		t.Fatalf("finished = %+v", finished)
	}
	if finished[0].Agent != "claude" {
		t.Fatalf("agent = %q, want original cached claude", finished[0].Agent)
	}
	if attrCalls != 1 {
		t.Fatalf("Attribute calls = %d, want 1", attrCalls)
	}
	if len(p.exchangeAgent) != 0 {
		t.Fatalf("agent cache leaked after exchange: %+v", p.exchangeAgent)
	}
}

func TestPipelineUnattributedZeroPIDExchange(t *testing.T) {
	var finished []metrics.Record
	opts := Options{
		Metrics: metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
		Attribute: func(pid int64, pname string) string {
			if pid == 0 || pname == "" {
				return ""
			}
			return "claude"
		},
		OnRecord: func(r metrics.Record) { finished = append(finished, r) },
	}
	p := NewPipeline(opts)
	feedExchangeProcs(t, p, "api.anthropic.com", "/v1/messages", 0, "", 0, "")
	if len(finished) != 1 || !finished[0].Finished {
		t.Fatalf("finished = %+v", finished)
	}
	if finished[0].Agent != "" {
		t.Fatalf("agent = %q, want empty", finished[0].Agent)
	}
	if len(p.exchangeAgent) != 0 {
		t.Fatalf("agent cache leaked after exchange: %+v", p.exchangeAgent)
	}
}

func TestPipelinePropagatesCapturePayloads(t *testing.T) {
	reqBody := `{"model":"claude-sonnet-4","stream":false}`
	respBody := `{"id":"x","choices":[{"message":{"content":"hello"}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`
	cases := []struct {
		name string
		opts Options
	}{
		{
			name: "metrics",
			opts: Options{Metrics: metrics.Options{CapturePayloads: true, EndpointPatterns: []string{"/v1/messages"}}},
		},
		{
			name: "metricsFor",
			opts: Options{
				Metrics:   metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
				Attribute: func(int64, string) string { return "claude" },
				MetricsFor: func(string) metrics.Options {
					return metrics.Options{CapturePayloads: true, EndpointPatterns: []string{"/v1/messages"}}
				},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var final metrics.Record
			opts := tc.opts
			opts.OnRecord = func(r metrics.Record) { final = r }
			p := NewPipeline(opts)
			feedExchange(t, p, "api.anthropic.com", "/v1/messages", 42, "claude")
			if string(final.RequestPayload) != reqBody {
				t.Fatalf("request payload = %q, want %q", final.RequestPayload, reqBody)
			}
			if string(final.ResponsePayload) != respBody {
				t.Fatalf("response payload = %q, want %q", final.ResponsePayload, respBody)
			}
		})
	}
}

func TestZeroOptionsIncludesCapturePayloads(t *testing.T) {
	if zeroOptions(metrics.Options{CapturePayloads: true}) {
		t.Fatal("zeroOptions must treat CapturePayloads as non-zero")
	}
}
