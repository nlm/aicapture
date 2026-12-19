package httpstream

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func collectEvents() (*[]Event, Sink) {
	var events []Event
	sink := func(ev Event) { events = append(events, ev) }
	return &events, sink
}

func kinds(events []Event) []EventKind {
	out := make([]EventKind, 0, len(events))
	for _, ev := range events {
		out = append(out, ev.Kind)
	}
	return out
}

func hasKind(events []Event, kind EventKind) bool {
	for _, ev := range events {
		if ev.Kind == kind {
			return true
		}
	}
	return false
}

func TestHTTP1StreamingRequestResponse(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP1Conn("c1", sink)
	t0 := time.Unix(1000, 0)
	body := `{"model":"gpt-4o-mini","stream":true}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	c.feed("request", []byte(req), t0, 42, "crush")
	if len(*events) == 0 {
		t.Fatal("no request events")
	}
	first := (*events)[0]
	if first.Kind != EventRequestHeaders || first.ExchangeID != "c1#1" || first.Request == nil {
		t.Fatalf("first event: %+v", first)
	}
	if first.Request.Method != "POST" || first.Request.Path != "/v1/chat/completions" || first.Request.Host != "api.openai.com" || first.Request.Protocol != "http/1.1" {
		t.Fatalf("request meta: %+v", first.Request)
	}
	if *events == nil || !hasKind(*events, EventRequestBodyChunk) || !hasKind(*events, EventRequestBodyComplete) {
		t.Fatalf("missing request body events: %v", kinds(*events))
	}

	t1 := t0.Add(100 * time.Millisecond)
	c.feed("response", []byte("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n"), t1, 42, "crush")

	t2 := t0.Add(400 * time.Millisecond)
	part1 := `data: {"choices":[{"delta":{"content":"hel`
	part2 := `lo"}}]}` + "\n\n"
	chunk := func(s string) string { return fmt.Sprintf("%x\r\n%s\r\n", len(s), s) }
	c.feed("response", []byte(chunk(part1)), t2, 42, "crush")
	t3 := t2.Add(10 * time.Millisecond)
	buf := chunk(part2)
	donePart := "data: [DONE]\n\n"
	buf += chunk(donePart) + "0\r\n\r\n"
	c.feed("response", []byte(buf), t3, 42, "crush")

	ks := kinds(*events)
	wantOrder := []EventKind{EventRequestHeaders, EventRequestBodyChunk, EventRequestBodyComplete, EventResponseHeaders, EventResponseBodyChunk, EventResponseBodyChunk, EventSSE, EventSSE, EventResponseBodyComplete}
	if len(ks) != len(wantOrder) {
		t.Fatalf("kinds = %v, want %v", ks, wantOrder)
	}
	for i := range wantOrder {
		if ks[i] != wantOrder[i] {
			t.Fatalf("kinds[%d] = %v, want %v (all %v)", i, ks[i], wantOrder[i], ks)
		}
	}
	var respMeta *ResponseMeta
	var sseEvents []Event
	for _, ev := range *events {
		if ev.Kind == EventResponseHeaders {
			respMeta = ev.Response
		}
		if ev.Kind == EventSSE {
			sseEvents = append(sseEvents, ev)
		}
		if ev.ExchangeID != "c1#1" {
			t.Fatalf("bad exchange id on %+v", ev)
		}
		if ev.ConnectionID != "c1" || ev.PID != 42 || ev.PName != "crush" {
			t.Fatalf("bad identity fields: %+v", ev)
		}
	}
	if respMeta == nil || respMeta.Status != 200 {
		t.Fatalf("response meta: %+v", respMeta)
	}
	if len(sseEvents) != 2 {
		t.Fatalf("sse events: %+v", sseEvents)
	}
	if string(sseEvents[0].SSE.Data) != `{"choices":[{"delta":{"content":"hello"}}]}` || !sseEvents[0].Time.Equal(t3) {
		t.Fatalf("first sse: %+v at %v want %v", sseEvents[0], sseEvents[0].Time, t3)
	}
	if string(sseEvents[1].SSE.Data) != "[DONE]" || !sseEvents[1].Time.Equal(t3) {
		t.Fatalf("second sse: %+v", sseEvents[1])
	}
	c.close(t3.Add(time.Second))
	for _, ev := range *events {
		if ev.Kind == EventError {
			t.Fatalf("unexpected error after clean close: %v", ev.Err)
		}
	}
}

func TestHTTP1KeepAliveSecondRequest(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP1Conn("c1", sink)
	t0 := time.Unix(2000, 0)
	c.feed("request", []byte("GET /one HTTP/1.1\r\nHost: h\r\n\r\n"), t0, 1, "p")
	c.feed("response", []byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"), t0.Add(time.Millisecond), 1, "p")
	c.feed("request", []byte("GET /two HTTP/1.1\r\nHost: h\r\n\r\n"), t0.Add(2*time.Millisecond), 1, "p")
	c.feed("response", []byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"), t0.Add(3*time.Millisecond), 1, "p")
	seen := map[string]bool{}
	for _, ev := range *events {
		if ev.Kind == EventRequestHeaders {
			seen[ev.ExchangeID] = true
		}
	}
	if !seen["c1#1"] || !seen["c1#2"] {
		t.Fatalf("exchange ids = %v", seen)
	}
	for _, ev := range *events {
		if ev.Kind == EventError {
			t.Fatalf("unexpected error: %v", ev.Err)
		}
	}
}

func TestHTTP1TruncatedChunkedResponseEmitsIncomplete(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP1Conn("c1", sink)
	t0 := time.Unix(3000, 0)
	c.feed("request", []byte("POST /v1/chat/completions HTTP/1.1\r\nHost: h\r\nContent-Length: 0\r\n\r\n"), t0, 1, "p")
	c.feed("response", []byte("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n"), t0, 1, "p")
	c.feed("response", []byte("a\r\n0123456789\r\n"), t0, 1, "p")
	c.close(t0.Add(time.Second))
	found := false
	for _, ev := range *events {
		if ev.Kind == EventError && errors.Is(ev.Err, ErrIncomplete) && ev.ExchangeID == "c1#1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no incomplete error in %+v", *events)
	}
}

func TestHTTP1NoContentLengthCloseDelimitedCompletes(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP1Conn("c1", sink)
	t0 := time.Unix(4000, 0)
	c.feed("request", []byte("GET /x HTTP/1.1\r\nHost: h\r\n\r\n"), t0, 1, "p")
	c.feed("response", []byte("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\nhi"), t0, 1, "p")
	c.close(t0.Add(time.Second))
	completed := false
	for _, ev := range *events {
		if ev.Kind == EventResponseBodyComplete && ev.ExchangeID == "c1#1" {
			completed = true
		}
		if ev.Kind == EventError {
			t.Fatalf("unexpected error: %v", ev.Err)
		}
	}
	if !completed {
		t.Fatalf("missing body complete in %+v", *events)
	}
}

func TestHTTP1UnsupportedContentEncoding(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP1Conn("c1", sink)
	t0 := time.Unix(5000, 0)
	c.feed("request", []byte("POST /v1/chat/completions HTTP/1.1\r\nHost: h\r\nContent-Length: 0\r\n\r\n"), t0, 1, "p")
	c.feed("response", []byte("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Encoding: gzip\r\nTransfer-Encoding: chunked\r\n\r\n"), t0, 1, "p")
	foundErr := false
	for _, ev := range *events {
		if ev.Kind == EventError && ev.Err != nil && strings.Contains(ev.Err.Error(), "unsupported content-encoding") {
			foundErr = true
		}
	}
	if !foundErr {
		t.Fatalf("want unsupported content-encoding error in %+v", *events)
	}
}

func TestHTTP1MalformedAndChunkedRequestHandling(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP1Conn("c1", sink)
	t0 := time.Unix(18000, 0)
	c.feed("request", []byte("NOTHTTP\r\n\r\n"), t0, 1, "p")
	if !hasKind(*events, EventError) {
		t.Fatalf("bad request should emit error: %v", kinds(*events))
	}

	events2, sink2 := collectEvents()
	c2 := newHTTP1Conn("c2", sink2)
	req := "POST /v1/chat/completions HTTP/1.1\r\nHost: h\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n0\r\n\r\n"
	c2.feed("request", []byte(req), t0, 2, "p")
	if !hasKind(*events2, EventRequestBodyChunk) || !hasKind(*events2, EventRequestBodyComplete) {
		t.Fatalf("chunked request events: %v", kinds(*events2))
	}
	var body string
	for _, ev := range *events2 {
		if ev.Kind == EventRequestBodyChunk {
			body += string(ev.Data)
		}
	}
	if body != "hello" {
		t.Fatalf("chunked request body = %q", body)
	}

	events3, sink3 := collectEvents()
	c3 := newHTTP1Conn("c3", sink3)
	trunc := "POST /v1/chat/completions HTTP/1.1\r\nHost: h\r\nContent-Length: 5\r\n\r\nhe"
	c3.feed("request", []byte(trunc), t0, 3, "p")
	c3.close(t0.Add(time.Second))
	errCount := 0
	for _, ev := range *events3 {
		if ev.Kind == EventError && errors.Is(ev.Err, ErrIncomplete) && ev.ExchangeID == "c3#1" {
			errCount++
		}
	}
	if errCount != 1 {
		t.Fatalf("truncated request body incomplete errors = %d, events=%+v", errCount, *events3)
	}
}

func TestHTTP1InformationalResponseHeaders(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP1Conn("c1", sink)
	t0 := time.Unix(19000, 0)
	c.feed("request", []byte("POST /v1/messages HTTP/1.1\r\nHost: h\r\nContent-Length: 0\r\n\r\n"), t0, 1, "p")
	c.feed("response", []byte("HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"), t0.Add(time.Millisecond), 1, "p")
	var statuses []int
	completed := false
	for _, ev := range *events {
		if ev.Kind == EventResponseHeaders && ev.Response != nil {
			statuses = append(statuses, ev.Response.Status)
		}
		if ev.Kind == EventResponseBodyComplete {
			completed = true
		}
		if ev.Kind == EventError {
			t.Fatalf("unexpected error: %v", ev.Err)
		}
	}
	if len(statuses) != 2 || statuses[0] != 100 || statuses[1] != 200 || !completed {
		t.Fatalf("statuses=%v completed=%v events=%v", statuses, completed, kinds(*events))
	}
}

func TestRequestPathFallback(t *testing.T) {
	if got := requestPath(&http.Request{RequestURI: "/x?y=1"}); got != "/x" {
		t.Fatalf("RequestURI fallback = %q", got)
	}
	if got := requestPath(&http.Request{URL: &url.URL{Path: "/p"}, RequestURI: "/other"}); got != "/p" {
		t.Fatalf("URL path = %q", got)
	}
	if got := requestPath(&http.Request{}); got != "" {
		t.Fatalf("empty path = %q", got)
	}
}
