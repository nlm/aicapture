package jsonsink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"aicapture/internal/metrics"
)

func f64(v float64) *float64 { return &v }
func i(v int) *int           { return &v }
func i64(v int64) *int64     { return &v }

var allJSONKeys = []string{
	"schema", "exchange_id", "connection_id", "stream_id", "protocol",
	"started_at", "finished", "provider", "host", "endpoint", "method",
	"model", "pid", "process", "agent", "stream", "has_reasoning", "status", "error", "capture_error",
	"request_bytes", "response_bytes", "request_sent_at",
	"response_headers_at", "first_token_at", "last_token_at", "end_at",
	"headers_ms", "ttft_ms", "generation_ms", "total_ms", "chunks",
	"input_tokens", "cache_read_tokens", "cache_write_tokens", "output_tokens", "output_tokens_estimated", "gap_p50_ms",
	"gap_p95_ms", "gap_max_ms", "output_tps", "stop_reason",
}

func TestEncodeSchemaAndNulls(t *testing.T) {
	loc := time.FixedZone("plus1", 3600)
	at := time.Date(2026, 12, 19, 10, 0, 0, 123456789, loc)
	r := metrics.Record{
		ExchangeID: "e1", StartedAt: at, Finished: true, Provider: "openai",
		Model: "gpt-4o-mini", Stream: true, Status: 200, OutputTokensEstimated: i64(14),
		HeadersMS: f64(100), TTFTMS: f64(300), Chunks: i(3),
	}
	raw, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "\n") {
		t.Fatalf("Encode returned newline: %q", raw)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["schema"] != Schema {
		t.Fatalf("schema = %v", got["schema"])
	}
	if got["started_at"] != "2026-12-19T09:00:00.123456789Z" {
		t.Fatalf("started_at = %v", got["started_at"])
	}
	if got["output_tokens"] != nil || got["output_tokens_estimated"] != float64(14) {
		t.Fatalf("estimated token handling: %v %v", got["output_tokens"], got["output_tokens_estimated"])
	}
	for _, key := range []string{"exchange_id", "end_at", "response_headers_at", "headers_ms", "ttft_ms", "generation_ms", "total_ms", "chunks", "input_tokens", "cache_read_tokens", "cache_write_tokens", "output_tokens", "output_tokens_estimated", "gap_p50_ms", "gap_p95_ms", "gap_max_ms", "output_tps", "stop_reason"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("missing key %q in %s", key, raw)
		}
	}
}

func TestEncodeAgent(t *testing.T) {
	raw, err := Encode(metrics.Record{ExchangeID: "e", Agent: "crush"})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["agent"] != "crush" {
		t.Fatalf("agent = %v, want crush", doc["agent"])
	}
	if doc["schema"] != "aicapture.request.v1" {
		t.Fatalf("schema = %v", doc["schema"])
	}
}

func TestEncodeZeroRecordHasAllKeysAndNulls(t *testing.T) {
	raw, err := Encode(metrics.Record{})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(allJSONKeys) {
		t.Fatalf("key count = %d, want %d: %s", len(got), len(allJSONKeys), raw)
	}
	for _, key := range allJSONKeys {
		if _, ok := got[key]; !ok {
			t.Fatalf("missing key %q in %s", key, raw)
		}
	}
	for _, key := range []string{"started_at", "request_sent_at", "response_headers_at", "first_token_at", "last_token_at", "end_at", "headers_ms", "ttft_ms", "generation_ms", "total_ms", "chunks", "input_tokens", "cache_read_tokens", "cache_write_tokens", "output_tokens", "output_tokens_estimated", "gap_p50_ms", "gap_p95_ms", "gap_max_ms", "output_tps"} {
		if got[key] != nil {
			t.Fatalf("%s = %v, want null", key, got[key])
		}
	}
	for _, key := range []string{"exchange_id", "connection_id", "stream_id", "protocol", "provider", "host", "endpoint", "method", "model", "process", "agent", "error", "stop_reason"} {
		if got[key] != "" {
			t.Fatalf("%s = %v, want empty string", key, got[key])
		}
	}
}

func TestWriterWritesJSONLines(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf, 4)
	if !w.Enqueue(metrics.Record{ExchangeID: "e1", StartedAt: time.Unix(1, 0).UTC(), Finished: true}) {
		t.Fatal("first enqueue failed")
	}
	if !w.Enqueue(metrics.Record{ExchangeID: "e2", StartedAt: time.Unix(2, 0).UTC(), Finished: true}) {
		t.Fatal("second enqueue failed")
	}
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSuffix(buf.String(), "\n")
	lines := strings.Split(text, "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d: %q", len(lines), buf.String())
	}
	for _, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("line not JSON: %v: %q", err, line)
		}
		if obj["schema"] != Schema {
			t.Fatalf("schema = %v", obj["schema"])
		}
	}
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

func TestWriterEPIPE(t *testing.T) {
	w := NewWriter(errWriter{err: syscall.EPIPE}, 4)
	if !w.Enqueue(metrics.Record{ExchangeID: "e1", Finished: false}) {
		t.Fatal("enqueue failed")
	}
	select {
	case <-w.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed after EPIPE")
	}
	if !errors.Is(w.Err(), syscall.EPIPE) {
		t.Fatalf("Err = %v, want EPIPE", w.Err())
	}
	if w.Enqueue(metrics.Record{ExchangeID: "e2"}) {
		t.Fatal("Enqueue should fail after terminal write error")
	}
	if err := w.Close(context.Background()); !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("Close = %v, want EPIPE", err)
	}
}

type blockingWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(p), nil
}

func TestWriterCloseTimeout(t *testing.T) {
	bw := &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	w := NewWriter(bw, 4)
	if !w.Enqueue(metrics.Record{ExchangeID: "e1"}) {
		t.Fatal("enqueue failed")
	}
	select {
	case <-bw.started:
	case <-time.After(time.Second):
		t.Fatal("worker did not start writing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err := w.Close(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v, want DeadlineExceeded", err)
	}
	close(bw.release)
	select {
	case <-w.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed after release")
	}
}

func TestWriterQueueFullNonBlocking(t *testing.T) {
	bw := &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	w := NewWriter(bw, 1)
	if !w.Enqueue(metrics.Record{ExchangeID: "e1"}) {
		t.Fatal("first enqueue failed")
	}
	select {
	case <-bw.started:
	case <-time.After(time.Second):
		t.Fatal("worker did not start writing")
	}
	if !w.Enqueue(metrics.Record{ExchangeID: "e2"}) {
		t.Fatal("second enqueue should fit queue")
	}
	done := make(chan bool, 1)
	go func() { done <- w.Enqueue(metrics.Record{ExchangeID: "e3"}) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("third enqueue should fail when queue is full")
		}
	case <-time.After(100 * time.Millisecond):
		close(bw.release)
		t.Fatal("Enqueue blocked on full queue")
	}
	close(bw.release)
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEncodeOmitsPayloads(t *testing.T) {
	r := metrics.Record{
		ExchangeID:      "e1",
		RequestPayload:  []byte("SECRET_REQ"),
		ResponsePayload: []byte("SECRET_RESP"),
		PayloadsEvicted: true,
	}
	raw, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{"SECRET_REQ", "SECRET_RESP", "request_payload", "response_payload", "payloads_evicted"} {
		if strings.Contains(text, want) {
			t.Fatalf("encoded record contains %q: %s", want, text)
		}
	}
}
