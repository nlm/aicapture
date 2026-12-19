package pipeline

import (
	"encoding/hex"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aicapture/internal/ecapture"
	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

func rawRecord(at time.Time, conn, dir string, offset uint64, payload []byte) string {
	return fmt.Sprintf("[log_type=event capture_format=text module=tls] [%s] http/1.1 %s 10.0.0.2:55555 -> 1.2.3.4:443 pid=42 pname=\"crush\" connection=%q kind=stream_chunk offset=%d length=%d encoding=hex metadata={}\n%s\n\n",
		at.UTC().Format(time.RFC3339Nano), dir, conn, offset, len(payload), hex.EncodeToString(payload))
}

func httpChunk(s string) string {
	return fmt.Sprintf("%x\r\n%s\r\n", len(s), s)
}

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "pipeline.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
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

func pipelineOptions() Options {
	return Options{Metrics: metrics.Options{
		EndpointPatterns: []string{"/v1/chat/completions", "/v1/completions", "/v1/responses", "/v1/messages"},
	}}
}

func TestPipelineOpenAIStreamEndToEnd(t *testing.T) {
	st := newTestStore(t)
	var onRecords []metrics.Record
	opts := pipelineOptions()
	opts.OnRecord = func(r metrics.Record) { onRecords = append(onRecords, r) }
	p := NewPipeline(st, opts)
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
	rows, err := st.ListRequests(store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	r := rows[0]
	if r.Model != "gpt-4o-mini" || !r.Stream || !r.Finished || r.TTFTMS == nil {
		t.Fatalf("row: %+v", r)
	}
	if r.OutputTokens == nil && r.OutputTokensEstimated == nil {
		t.Fatalf("expected token count: %+v", r)
	}
}

func TestPipelineNonStreaming(t *testing.T) {
	st := newTestStore(t)
	var onRecords []metrics.Record
	opts := pipelineOptions()
	opts.OnRecord = func(r metrics.Record) { onRecords = append(onRecords, r) }
	p := NewPipeline(st, opts)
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
	rows, err := st.ListRequests(store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	r := rows[0]
	if r.Stream || r.TTFTMS != nil {
		t.Fatalf("non-stream row: %+v", r)
	}
	if r.InputTokens == nil || *r.InputTokens != 4 || r.OutputTokens == nil || *r.OutputTokens != 2 {
		t.Fatalf("tokens: %+v", r)
	}
}

func TestPipelineSweepFinalizesIncomplete(t *testing.T) {
	st := newTestStore(t)
	p := NewPipeline(st, pipelineOptions())
	t0 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	reqBody := `{"model":"gpt-4o-mini","stream":true}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	respHead := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n"
	stream := rawRecord(t0, "c1", "request", 0, []byte(req)) +
		rawRecord(t0.Add(time.Millisecond), "c1", "response", 0, []byte(respHead))
	feedStream(t, p, stream)
	p.Sweep(t0.Add(3 * time.Minute))
	rows, err := st.ListRequests(store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !rows[0].Finished || !strings.Contains(rows[0].Error, "incomplete") {
		t.Fatalf("rows after sweep: %+v", rows)
	}
}

func TestPipelineUnparsedCounterRollup(t *testing.T) {
	st := newTestStore(t)
	var ops []store.OpEvent
	opts := pipelineOptions()
	opts.OnOps = func(ev store.OpEvent) { ops = append(ops, ev) }
	p := NewPipeline(st, opts)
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
	rows, err := st.ListRequests(store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("unparsed must not store rows: %+v", rows)
	}
}

func TestPipelinePendingVisible(t *testing.T) {
	st := newTestStore(t)
	p := NewPipeline(st, pipelineOptions())
	t0 := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	reqBody := `{"model":"gpt-4o-mini","stream":true}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	feedStream(t, p, rawRecord(t0, "c1", "request", 0, []byte(req)))
	rows, err := st.ListRequests(store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Finished || rows[0].Model != "gpt-4o-mini" || !rows[0].Stream {
		t.Fatalf("pending rows: %+v", rows)
	}
}

func TestPipelineStoreSaveFailureReported(t *testing.T) {
	st := newTestStore(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	var ops []store.OpEvent
	var logged []string
	var records int
	opts := pipelineOptions()
	opts.OnOps = func(ev store.OpEvent) { ops = append(ops, ev) }
	opts.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	opts.OnRecord = func(metrics.Record) { records++ }
	p := NewPipeline(st, opts)
	t0 := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	body := `{"model":"gpt-4o","stream":false}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	resp := `{"usage":{"prompt_tokens":1,"completion_tokens":2}}`
	stream := rawRecord(t0, "closed1", "request", 0, []byte(req)) +
		rawRecord(t0.Add(time.Millisecond), "closed1", "response", 0, []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: "+fmt.Sprint(len(resp))+"\r\n\r\n"+resp))
	feedStream(t, p, stream)
	if len(ops) == 0 || ops[0].Code != "store_save" || ops[0].Level != "error" {
		t.Fatalf("store failure ops = %+v", ops)
	}
	if len(logged) == 0 || !strings.Contains(logged[0], "store save error") {
		t.Fatalf("store failure logs = %v", logged)
	}
	if records != 1 {
		t.Fatalf("OnRecord calls = %d, want 1 despite save failure", records)
	}
}
