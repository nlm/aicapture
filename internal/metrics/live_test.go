package metrics

import (
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/httpstream"
)

func TestLiveRequestShowsItsFirstToken(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	x := NewExtractor(Options{EndpointPatterns: []string{"/v1/messages"}})
	handle := func(ms int, ev httpstream.Event) []Record {
		ev.ExchangeID, ev.Time = "x", start.Add(time.Duration(ms)*time.Millisecond)
		return x.Handle(ev)
	}
	delta := httpstream.Event{Kind: httpstream.EventSSE, SSE: &httpstream.SSEEvent{Event: "content_block_delta",
		Data: []byte(`{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}`)}}
	handle(0, httpstream.Event{Kind: httpstream.EventRequestHeaders, Request: &httpstream.RequestMeta{Method: "POST", Path: "/v1/messages"}})
	if got := handle(0, httpstream.Event{Kind: httpstream.EventRequestBodyComplete}); len(got) != 1 || got[0].Finished {
		t.Fatalf("sent: %+v", got)
	}
	handle(300, httpstream.Event{Kind: httpstream.EventResponseHeaders, Response: &httpstream.ResponseMeta{Status: 200,
		Headers: map[string][]string{"Content-Type": {"text/event-stream"}}}})
	got := handle(500, delta)
	if len(got) != 1 || got[0].Finished || got[0].TTFTMS == nil || *got[0].TTFTMS != 500 || got[0].Status != 200 || !got[0].Stream {
		t.Fatalf("first token: %+v", got)
	}
	if got := handle(600, delta); len(got) != 0 {
		t.Fatalf("second token: %+v", got)
	}
}
