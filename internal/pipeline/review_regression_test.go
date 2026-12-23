package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/metrics"
)

func TestPipelineResponseBeforeRequestHeadersComplete(t *testing.T) {
	var updates []metrics.Record
	opts := pipelineOptions()
	opts.OnUpdate = func(r metrics.Record) { updates = append(updates, r) }
	p := NewPipeline(opts)
	t0 := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	reqBody := `{"model":"gpt-4o-mini","stream":true}`
	req := "POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: " + itoa(len(reqBody)) + "\r\n\r\n" + reqBody
	respHead := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n"
	sseData := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"
	body := httpChunk(sseData) + httpChunk("data: [DONE]\n\n") + "0\r\n\r\n"
	split := 20
	stream := rawRecord(t0, "c1", "request", 0, []byte(req[:split])) +
		rawRecord(t0.Add(100*time.Millisecond), "c1", "response", 0, []byte(respHead)) +
		rawRecord(t0.Add(110*time.Millisecond), "c1", "response", uint64(len(respHead)), []byte(body)) +
		rawRecord(t0.Add(200*time.Millisecond), "c1", "request", uint64(split), []byte(req[split:]))
	feedStream(t, p, stream)
	p.Close()
	if len(updates) == 0 {
		t.Fatalf("no records emitted")
	}
	last := updates[len(updates)-1]
	if !last.Finished || last.Status != 200 || last.Chunks == nil {
		t.Fatalf("cross-direction response lost: %+v", updates)
	}
	if last.Error != "" || strings.Contains(last.Error, "incomplete") {
		t.Fatalf("unexpected error: %+v", last)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
