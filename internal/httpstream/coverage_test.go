package httpstream

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestReassemblerCloseFlushesOpenConnections(t *testing.T) {
	events, sink := collectEvents()
	r := NewReassembler(sink)
	t0 := time.Unix(17000, 0)
	req := "POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Length: 5\r\n\r\nhe"
	r.Feed(rec("c1", "request", 0, t0, req))
	r.Feed(rec("c2", "request", 0, t0, "P"))
	r.Close()

	var c1Err, c2Err bool
	for _, ev := range *events {
		if ev.Kind == EventError && errors.Is(ev.Err, ErrIncomplete) {
			if ev.ExchangeID == "c1#1" {
				c1Err = true
			}
			if ev.ExchangeID == "c2#0" {
				c2Err = true
			}
		}
	}
	if !c1Err || !c2Err {
		t.Fatalf("Close did not flush open connections: c1=%v c2=%v events=%+v", c1Err, c2Err, *events)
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
