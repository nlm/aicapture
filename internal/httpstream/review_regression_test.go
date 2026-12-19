package httpstream

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestHTTP1CompleteResponseBufferedBeforeRequestHeadersComplete(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP1Conn("c1", sink)
	t0 := time.Unix(14000, 0)
	body := `{"model":"gpt-4o-mini","stream":false}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	split := 25
	c.feed("request", []byte(req[:split]), t0, 42, "crush")
	resp := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}"
	c.feed("response", []byte(resp), t0.Add(100*time.Millisecond), 42, "crush")
	c.feed("request", []byte(req[split:]), t0.Add(200*time.Millisecond), 42, "crush")
	c.close(t0.Add(3 * time.Second))

	var respStatus int
	completed := false
	for _, ev := range *events {
		if ev.Kind == EventResponseHeaders && ev.Response != nil {
			respStatus = ev.Response.Status
		}
		if ev.Kind == EventResponseBodyComplete && ev.ExchangeID == "c1#1" {
			completed = true
		}
		if ev.Kind == EventError {
			t.Fatalf("unexpected error: %v (events %v)", ev.Err, kinds(*events))
		}
	}
	if respStatus != 200 || !completed {
		t.Fatalf("response lost: status=%d completed=%v events=%v", respStatus, completed, kinds(*events))
	}
}

func TestHTTP2InformationalResponseHeaders(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP2Conn("c1", sink)
	t0 := time.Unix(15000, 0)
	reqBlock := encodeH2(t, ":method", "POST", ":path", "/v1/chat/completions", ":authority", "api.openai.com")
	c.feed("request", h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 1, reqBlock), t0, 1, "p")
	infoBlock := encodeH2(t, ":status", "103", "link", "</x>; rel=preload")
	c.feed("response", h2Frame(h2HeadersFrame, tfEndHeaders, 1, infoBlock), t0.Add(time.Millisecond), 1, "p")
	finalBlock := encodeH2(t, ":status", "200", "content-type", "text/event-stream")
	c.feed("response", h2Frame(h2HeadersFrame, tfEndHeaders, 1, finalBlock), t0.Add(2*time.Millisecond), 1, "p")
	sseData := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"
	c.feed("response", h2Frame(h2DataFrame, tfEndStream, 1, []byte(sseData)), t0.Add(3*time.Millisecond), 1, "p")

	finalStatus := 0
	sseCount := 0
	for _, ev := range *events {
		if ev.Kind == EventResponseHeaders && ev.Response != nil && ev.Response.Status == 200 {
			finalStatus = ev.Response.Status
		}
		if ev.Kind == EventSSE {
			sseCount++
		}
	}
	if finalStatus != 200 || sseCount != 1 {
		t.Fatalf("informational headers swallowed final response: final=%d sse=%d events=%v", finalStatus, sseCount, kinds(*events))
	}
}

func TestReassemblerSweepsIdleHTTP2StreamWhileConnectionActive(t *testing.T) {
	events, sink := collectEvents()
	r := NewReassembler(sink)
	t0 := time.Unix(16000, 0)
	req1 := encodeH2(t, ":method", "POST", ":path", "/v1/chat/completions", ":authority", "api.openai.com")
	first := h2ClientPreface + string(h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 1, req1))
	r.Feed(rec("c1", "request", 0, t0, first))
	req3 := encodeH2(t, ":method", "POST", ":path", "/v1/messages", ":authority", "api.anthropic.com")
	frame3 := string(h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 3, req3))
	r.Feed(rec("c1", "request", uint64(len(first)), t0.Add(3*time.Minute), frame3))
	r.Sweep(t0.Add(4*time.Minute), 2*time.Minute)

	var err1, err3 bool
	for _, ev := range *events {
		if ev.Kind == EventError && errors.Is(ev.Err, ErrIncomplete) {
			if ev.ExchangeID == "c1#1" {
				err1 = true
			}
			if ev.ExchangeID == "c1#3" {
				err3 = true
			}
		}
	}
	if !err1 || err3 {
		t.Fatalf("per-stream idle sweep wrong: stream1=%v stream3=%v events=%v", err1, err3, kinds(*events))
	}
}
