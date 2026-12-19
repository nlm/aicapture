package httpstream

import (
	"bytes"
	"encoding/binary"
	"errors"
	"golang.org/x/net/http2/hpack"
	"testing"
	"time"
)

func h2Frame(typ, flags byte, stream uint32, payload []byte) []byte {
	out := []byte{byte(len(payload) >> 16), byte(len(payload) >> 8), byte(len(payload)), typ, flags, byte(stream >> 24), byte(stream >> 16), byte(stream >> 8), byte(stream)}
	return append(out, payload...)
}

func encodeH2(t *testing.T, pairs ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := hpack.NewEncoder(&buf)
	for i := 0; i+1 < len(pairs); i += 2 {
		if err := enc.WriteField(hpack.HeaderField{Name: pairs[i], Value: pairs[i+1]}); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

const (
	h2HeadersFrame      = 0x1
	h2DataFrame         = 0x0
	h2RSTStreamFrame    = 0x3
	h2ContinuationFrame = 0x9
	tfEndStream         = 0x1
	tfEndHeaders        = 0x4
	tfPadded            = 0x8
)

func TestHTTP2RequestAndResponseHeaders(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP2Conn("c1", sink)
	t0 := time.Unix(6000, 0)
	reqBlock := encodeH2(t, ":method", "POST", ":scheme", "https", ":path", "/v1/chat/completions", ":authority", "api.openai.com")
	c.feed("request", h2Frame(h2HeadersFrame, tfEndHeaders, 1, reqBlock), t0, 77, "crush")
	c.feed("request", h2Frame(h2DataFrame, tfEndStream, 1, []byte(`{"stream":true}`)), t0.Add(time.Millisecond), 77, "crush")
	respBlock := encodeH2(t, ":status", "200", "content-type", "application/json")
	c.feed("response", h2Frame(h2HeadersFrame, tfEndHeaders, 1, respBlock), t0.Add(2*time.Millisecond), 77, "crush")
	c.feed("response", h2Frame(h2DataFrame, tfEndStream, 1, []byte("hi")), t0.Add(3*time.Millisecond), 77, "crush")

	var reqEv *Event
	var respEv *Event
	for i := range *events {
		ev := &(*events)[i]
		if ev.Kind == EventRequestHeaders {
			reqEv = ev
		}
		if ev.Kind == EventResponseHeaders {
			respEv = ev
		}
		if ev.ExchangeID != "c1#1" || ev.StreamID != "1" {
			t.Fatalf("bad ids: %+v", ev)
		}
	}
	if reqEv == nil || reqEv.Request.Method != "POST" || reqEv.Request.Path != "/v1/chat/completions" || reqEv.Request.Host != "api.openai.com" {
		t.Fatalf("request headers: %+v", reqEv)
	}
	if respEv == nil || respEv.Response.Status != 200 {
		t.Fatalf("response headers: %+v", respEv)
	}
	for _, want := range []EventKind{EventRequestBodyChunk, EventRequestBodyComplete, EventResponseBodyChunk, EventResponseBodyComplete} {
		if !hasKind(*events, want) {
			t.Fatalf("missing kind %d in %v", want, kinds(*events))
		}
	}
}

func TestHTTP2ContinuationAndPadding(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP2Conn("c1", sink)
	t0 := time.Unix(7000, 0)
	block := encodeH2(t, ":method", "POST", ":scheme", "https", ":path", "/v1/messages", ":authority", "api.anthropic.com")
	split := len(block) / 2
	c.feed("request", h2Frame(h2HeadersFrame, 0, 1, block[:split]), t0, 1, "p")
	c.feed("request", h2Frame(h2ContinuationFrame, tfEndHeaders, 1, block[split:]), t0.Add(time.Millisecond), 1, "p")
	payload := append([]byte{3, 'h', 'i'}, 0, 0, 0)
	c.feed("request", h2Frame(h2DataFrame, tfPadded|tfEndStream, 1, payload), t0.Add(2*time.Millisecond), 1, "p")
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
	if headers == nil || headers.Request.Method != "POST" || headers.Request.Path != "/v1/messages" || headers.Request.Host != "api.anthropic.com" {
		t.Fatalf("headers: %+v", headers)
	}
	if string(body) != "hi" {
		t.Fatalf("body = %q", body)
	}
	if !hasKind(*events, EventRequestBodyComplete) {
		t.Fatalf("missing request complete: %v", kinds(*events))
	}
}

func TestHTTP2SSEEventsWithSplitLines(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP2Conn("c1", sink)
	t0 := time.Unix(8000, 0)
	reqBlock := encodeH2(t, ":method", "POST", ":scheme", "https", ":path", "/v1/completions", ":authority", "api.openai.com")
	c.feed("request", h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 1, reqBlock), t0, 1, "p")
	respBlock := encodeH2(t, ":status", "200", "content-type", "text/event-stream")
	c.feed("response", h2Frame(h2HeadersFrame, tfEndHeaders, 1, respBlock), t0.Add(time.Millisecond), 1, "p")
	c.feed("response", h2Frame(h2DataFrame, 0, 1, []byte(`data: {"a":`)), t0.Add(2*time.Millisecond), 1, "p")
	t2 := t0.Add(3 * time.Millisecond)
	c.feed("response", h2Frame(h2DataFrame, tfEndStream, 1, []byte("1}\n\n")), t2, 1, "p")
	var sse []Event
	for _, ev := range *events {
		if ev.Kind == EventSSE {
			sse = append(sse, ev)
		}
	}
	if len(sse) != 1 || string(sse[0].SSE.Data) != `{"a":1}` || !sse[0].Time.Equal(t2) {
		t.Fatalf("sse events: %+v", sse)
	}
	if !hasKind(*events, EventResponseBodyComplete) {
		t.Fatalf("missing response complete: %v", kinds(*events))
	}
}

func TestHTTP2RSTStreamEmitsError(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP2Conn("c1", sink)
	t0 := time.Unix(9000, 0)
	reqBlock := encodeH2(t, ":method", "POST", ":scheme", "https", ":path", "/v1/messages", ":authority", "api.anthropic.com")
	c.feed("request", h2Frame(h2HeadersFrame, tfEndHeaders, 3, reqBlock), t0, 1, "p")
	payload := make([]byte, 4)
	binary.BigEndian.PutUint32(payload, 2)
	c.feed("response", h2Frame(h2RSTStreamFrame, 0, 3, payload), t0.Add(time.Millisecond), 1, "p")
	found := false
	for _, ev := range *events {
		if ev.Kind == EventError && ev.ExchangeID == "c1#3" && ev.Err != nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("no rst error in %+v", *events)
	}
}

func TestHTTP2CloseOnOpenStream(t *testing.T) {
	events, sink := collectEvents()
	c := newHTTP2Conn("c1", sink)
	t0 := time.Unix(10000, 0)
	reqBlock := encodeH2(t, ":method", "POST", ":scheme", "https", ":path", "/v1/messages", ":authority", "api.anthropic.com")
	c.feed("request", h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 1, reqBlock), t0, 1, "p")
	respBlock := encodeH2(t, ":status", "200", "content-type", "text/event-stream")
	c.feed("response", h2Frame(h2HeadersFrame, tfEndHeaders, 1, respBlock), t0.Add(time.Millisecond), 1, "p")
	c.close(t0.Add(time.Second))
	found := false
	for _, ev := range *events {
		if ev.Kind == EventError && ev.ExchangeID == "c1#1" && errors.Is(ev.Err, ErrIncomplete) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no incomplete error in %+v", *events)
	}
}
