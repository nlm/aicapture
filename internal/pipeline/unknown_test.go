package pipeline

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

func TestInferenceAtUnknownEndpointIsReported(t *testing.T) {
	const (
		anthropic = `{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}`
		openAI    = `{"choices":[{"delta":{"content":"hi"}}]}`
		mcp       = `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"hi"}]}}`
	)
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	var ops []string
	agent := "claude"
	p := NewPipeline(Options{
		Metrics:   metrics.Options{EndpointPatterns: []string{"/v1/messages"}},
		Attribute: func(int64, string) string { return agent },
		OnRecord:  func(r metrics.Record) { t.Errorf("recorded %s", r.Endpoint) },
		OnOps: func(ev live.OpEvent) {
			if ev.Code == "unknown_endpoint" {
				ops = append(ops, fmt.Sprintf("%s %d %s", ev.Agent, ev.Count, ev.Message))
			}
		},
	})
	conn := 0
	ask := func(path, contentType, event string) {
		conn++
		id := fmt.Sprint("c", conn)
		request := "POST " + path + " HTTP/1.1\r\nHost: api.example.com\r\nContent-Length: 2\r\n\r\n{}"
		response := "HTTP/1.1 200 OK\r\nContent-Type: " + contentType + "\r\nTransfer-Encoding: chunked\r\n\r\n" + httpChunk("data: "+event+"\n\n") + httpChunk("data: "+event+"\n\n") + "0\r\n\r\n"
		feedStream(t, p, rawRecordProc(at, id, "request", 0, []byte(request), 1, "claude")+
			rawRecordProc(at.Add(time.Millisecond), id, "response", 0, []byte(response), 1, "claude")+
			streamEndRecord(at.Add(2*time.Millisecond), id, 1, "claude"))
	}
	ask("/v2/threads/thrd_01QA11ds/run?key=secret", "text/event-stream", anthropic)
	ask("/v2/threads/thrd_99ZZ99zz/run", "text/event-stream", anthropic)
	ask("/v2/chat", "text/event-stream", openAI)
	ask("/mcp", "text/event-stream", mcp)
	ask("/page", "text/html", anthropic)
	agent = "" // not an agent, so none of our business
	ask("/v3/chat", "text/event-stream", openAI)
	if len(ops) != 2 {
		t.Fatalf("reported at once: %q", ops)
	}
	p.FlushOps(at)
	p.FlushOps(at)
	want := []string{"claude 1 api.example.com/v2/threads/*/run ", "claude 1 api.example.com/v2/chat ", "claude 1 api.example.com/v2/threads/*/run "}
	if len(ops) != len(want) {
		t.Fatalf("got %q", ops)
	}
	for i := range want {
		if !strings.HasPrefix(ops[i], want[i]) {
			t.Errorf("%d: %q, want %q", i, ops[i], want[i])
		}
	}
	for agent, x := range p.extractors {
		if x.Tracks("c1#1") || len(p.exchangeAgent) > 0 {
			t.Errorf("%q still tracks exchanges: %v", agent, p.exchangeAgent)
		}
	}
}

func TestEndpointNamesAreSafeToShow(t *testing.T) {
	for in, want := range map[string]string{
		"/v1beta/models/gemini-2.5-pro:stream": "/v1beta/models/*",
		"/v1/chat/completions":                 "/v1/chat/completions",
		"/v1/\x1b[Jchat\u009b":                 "/v1/[Jchat",
	} {
		if got := urlPattern("", in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	if got := urlPattern(strings.Repeat("h", 5000), strings.Repeat("/p", 5000)); len(got) > 500 {
		t.Errorf("%d bytes long", len(got))
	}
}
