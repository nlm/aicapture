package httpstream

import (
	"errors"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/ecapture"
)

func rec(conn, dir string, off uint64, at time.Time, data string) ecapture.Record {
	return ecapture.Record{
		Time:         at,
		Direction:    dir,
		ConnectionID: conn,
		Kind:         "stream_chunk",
		Offset:       off,
		Length:       uint32(len(data)),
		Data:         []byte(data),
		PID:          42,
		PName:        "crush",
	}
}

func endRec(conn, dir string, at time.Time) ecapture.Record {
	return ecapture.Record{
		Time:         at,
		Direction:    dir,
		ConnectionID: conn,
		Kind:         "stream_end",
		PID:          42,
		PName:        "crush",
	}
}

func TestReassemblerOrdersByOffset(t *testing.T) {
	events, sink := collectEvents()
	r := NewReassembler(sink)
	t0 := time.Unix(11000, 0)
	req := "POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Length: 5\r\n\r\nhello"
	r.Feed(rec("c1", "request", 10, t0.Add(time.Millisecond), req[10:]))
	if len(*events) != 0 {
		t.Fatalf("events before gap filled: %+v", *events)
	}
	r.Feed(rec("c1", "request", 0, t0, req[:10]))
	var headers *Event
	var body []byte
	for i := range *events {
		ev := (*events)[i]
		if ev.Kind == EventRequestHeaders {
			headers = &(*events)[i]
		}
		if ev.Kind == EventRequestBodyChunk {
			body = append(body, ev.Data...)
		}
	}
	if headers == nil || headers.Request.Path != "/v1/chat/completions" || headers.Request.Host != "api.openai.com" {
		t.Fatalf("headers: %+v", headers)
	}
	if string(body) != "hello" {
		t.Fatalf("body = %q", body)
	}
}

func TestReassemblerInterleavesConnections(t *testing.T) {
	events, sink := collectEvents()
	r := NewReassembler(sink)
	t0 := time.Unix(12000, 0)
	req1 := "POST /v1/chat/completions HTTP/1.1\r\nHost: a\r\nContent-Length: 0\r\n\r\n"
	req2 := "POST /v1/messages HTTP/1.1\r\nHost: b\r\nContent-Length: 0\r\n\r\n"
	resp := "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"
	r.Feed(rec("c1", "request", 0, t0, req1[:8]))
	r.Feed(rec("c2", "request", 0, t0, req2))
	r.Feed(rec("c1", "request", 8, t0, req1[8:]))
	r.Feed(rec("c1", "response", 0, t0.Add(time.Millisecond), resp))
	r.Feed(rec("c2", "response", 0, t0.Add(time.Millisecond), resp))
	seen := map[string]string{}
	for _, ev := range *events {
		if ev.Kind == EventRequestHeaders {
			seen[ev.ConnectionID] = ev.ExchangeID
		}
	}
	if seen["c1"] != "c1#1" || seen["c2"] != "c2#1" {
		t.Fatalf("exchange ids by connection: %v (events %+v)", seen, *events)
	}
}

func TestReassemblerDetectsHTTP2Preface(t *testing.T) {
	events, sink := collectEvents()
	r := NewReassembler(sink)
	t0 := time.Unix(13000, 0)
	preface := "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	r.Feed(rec("c9", "request", 0, t0, preface[:10]))
	r.Feed(rec("c9", "request", 10, t0.Add(time.Millisecond), preface[10:]))
	block := encodeH2(t, ":method", "POST", ":scheme", "https", ":path", "/v1/chat/completions", ":authority", "api.openai.com")
	frame := h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 1, block)
	r.Feed(rec("c9", "request", 24, t0.Add(2*time.Millisecond), string(frame)))
	var headers *Event
	for i := range *events {
		if (*events)[i].Kind == EventRequestHeaders {
			headers = &(*events)[i]
		}
	}
	if headers == nil || headers.ExchangeID != "c9#1" || headers.StreamID != "1" || headers.Request.Path != "/v1/chat/completions" {
		t.Fatalf("http2 headers: %+v (events %+v)", headers, *events)
	}
}

func TestReassemblerSweepIncomplete(t *testing.T) {
	events, sink := collectEvents()
	r := NewReassembler(sink)
	t0 := time.Unix(14000, 0)
	req := "POST /v1/chat/completions HTTP/1.1\r\nHost: a\r\nContent-Length: 0\r\n\r\n"
	r.Feed(rec("c1", "request", 0, t0, req))
	r.Sweep(t0.Add(2*time.Minute), time.Minute)
	found := false
	for _, ev := range *events {
		if ev.Kind == EventError && ev.ExchangeID == "c1#1" && errors.Is(ev.Err, ErrIncomplete) {
			found = true
		}
	}
	if !found {
		t.Fatalf("want incomplete error after sweep: %+v", *events)
	}
	before := len(*events)
	r.Sweep(t0.Add(3*time.Minute), time.Minute)
	if len(*events) != before {
		t.Fatalf("second sweep emitted more events: %+v", *events)
	}
}

func TestReassemblerUnparsedTransport(t *testing.T) {
	events, sink := collectEvents()
	r := NewReassembler(sink)
	t0 := time.Unix(15000, 0)
	r.Feed(rec("q1", "request", 0, t0, "NOT-HTTP-DATA"))
	found := false
	for _, ev := range *events {
		if ev.Kind == EventError && ev.ExchangeID == "q1#0" && errors.Is(ev.Err, ErrUnparsed) {
			found = true
		}
	}
	if !found {
		t.Fatalf("want ErrUnparsed: %+v", *events)
	}
}

func TestReassemblerStreamEndClosesConnection(t *testing.T) {
	events, sink := collectEvents()
	r := NewReassembler(sink)
	t0 := time.Unix(16000, 0)
	req := "POST /v1/chat/completions HTTP/1.1\r\nHost: a\r\nContent-Length: 0\r\n\r\n"
	r.Feed(rec("c1", "request", 0, t0, req))
	r.Feed(rec("c1", "response", 0, t0.Add(time.Millisecond), "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\nhi"))
	r.Feed(endRec("c1", "response", t0.Add(2*time.Millisecond)))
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
		t.Fatalf("missing completion: %+v", *events)
	}

	r.Feed(rec("c2", "request", 0, t0, req))
	r.Feed(rec("c2", "response", 0, t0.Add(time.Millisecond), "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nhi"))
	r.Feed(endRec("c2", "response", t0.Add(2*time.Millisecond)))
	foundErr := false
	for _, ev := range *events {
		if ev.Kind == EventError && ev.ExchangeID == "c2#1" && errors.Is(ev.Err, ErrIncomplete) {
			foundErr = true
		}
	}
	if !foundErr {
		t.Fatalf("want incomplete error for c2#1: %+v", *events)
	}
}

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
