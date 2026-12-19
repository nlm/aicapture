package pipeline

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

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
