package metrics

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/httpstream"
)

func TestExtractorCapturesRequestAndResponsePayloads(t *testing.T) {
	x := NewExtractor(Options{CapturePayloads: true, EndpointPatterns: []string{"/v1/chat/completions"}})
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	req := `{"model":"m","messages":[{"content":"hello"}]}`
	resp := `{"choices":[{"message":{"content":"hi"}}]}`
	recs := handleAll(x,
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0.Add(time.Millisecond), req),
		reqBodyComplete(t0.Add(time.Millisecond)),
		respHeaders(t0.Add(2*time.Millisecond), 200, "application/json"),
		respBody(t0.Add(3*time.Millisecond), resp),
		respBodyComplete(t0.Add(4*time.Millisecond)),
	)
	if len(recs) != 2 {
		t.Fatalf("records = %d, want 2: %+v", len(recs), recs)
	}
	pending, final := recs[0], recs[1]
	if string(pending.RequestPayload) != req {
		t.Fatalf("pending request payload = %q, want %q", pending.RequestPayload, req)
	}
	if len(pending.ResponsePayload) != 0 {
		t.Fatalf("pending response payload = %q, want empty", pending.ResponsePayload)
	}
	if string(final.RequestPayload) != req {
		t.Fatalf("final request payload = %q, want %q", final.RequestPayload, req)
	}
	if string(final.ResponsePayload) != resp {
		t.Fatalf("final response payload = %q, want %q", final.ResponsePayload, resp)
	}
	if final.RequestPayloadTruncated || final.ResponsePayloadTruncated {
		t.Fatalf("unexpected truncation flags: %+v", final)
	}
}

func TestExtractorOmitsPayloadsByDefault(t *testing.T) {
	x := NewExtractor(baseOptions())
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	recs := handleAll(x,
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0.Add(time.Millisecond), `{"model":"m"}`),
		reqBodyComplete(t0.Add(time.Millisecond)),
		respHeaders(t0.Add(2*time.Millisecond), 200, "application/json"),
		respBody(t0.Add(3*time.Millisecond), `{"ok":true}`),
		respBodyComplete(t0.Add(4*time.Millisecond)),
	)
	if len(recs) < 2 {
		t.Fatalf("records = %d, want at least 2", len(recs))
	}
	for _, r := range recs {
		if len(r.RequestPayload) != 0 || len(r.ResponsePayload) != 0 {
			t.Fatalf("payload captured while disabled: %+v", r)
		}
		if r.RequestPayloadTruncated || r.ResponsePayloadTruncated {
			t.Fatalf("truncation set while disabled: %+v", r)
		}
	}
}

func TestExtractorMarksTruncatedPayloads(t *testing.T) {
	x := NewExtractor(Options{CapturePayloads: true, EndpointPatterns: []string{"/v1/chat/completions"}})
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	reqSize := maxRequestBody + 50
	respSize := maxResponseBody + 50
	req := bytes.Repeat([]byte("a"), reqSize)
	copy(req, "REQ_START")
	copy(req[reqSize-9:], "REQ_END!!")
	resp := bytes.Repeat([]byte("b"), respSize)
	copy(resp, "RES_START")
	copy(resp[respSize-9:], "RES_END!!")
	reqEv := makeEvent(httpstream.EventRequestBodyChunk, "e1", t0.Add(time.Millisecond))
	reqEv.Data = req
	respEv := makeEvent(httpstream.EventResponseBodyChunk, "e1", t0.Add(3*time.Millisecond))
	respEv.Data = resp
	recs := handleAll(x,
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqEv,
		reqBodyComplete(t0.Add(time.Millisecond)),
		respHeaders(t0.Add(2*time.Millisecond), 200, "application/json"),
		respEv,
		respBodyComplete(t0.Add(4*time.Millisecond)),
	)
	if len(recs) < 2 {
		t.Fatalf("records = %d, want at least 2", len(recs))
	}
	final := recs[len(recs)-1]
	if len(final.RequestPayload) != maxRequestBody {
		t.Fatalf("request payload len = %d, want %d", len(final.RequestPayload), maxRequestBody)
	}
	if !final.RequestPayloadTruncated {
		t.Fatal("request truncation flag not set")
	}
	if final.RequestBytes != int64(reqSize) {
		t.Fatalf("request bytes = %d, want %d", final.RequestBytes, reqSize)
	}
	if len(final.ResponsePayload) != maxResponseBody {
		t.Fatalf("response payload len = %d, want %d", len(final.ResponsePayload), maxResponseBody)
	}
	if !final.ResponsePayloadTruncated {
		t.Fatal("response truncation flag not set")
	}
	if final.ResponseBytes != int64(respSize) {
		t.Fatalf("response bytes = %d, want %d", final.ResponseBytes, respSize)
	}
	if !strings.HasPrefix(string(final.RequestPayload), "REQ_START") {
		t.Fatal("request payload missing prefix")
	}
	if bytes.Contains(final.RequestPayload, []byte("REQ_END!!")) {
		t.Fatal("request payload included bytes past the cap")
	}
	if !strings.HasPrefix(string(final.ResponsePayload), "RES_START") {
		t.Fatal("response payload missing prefix")
	}
	if bytes.Contains(final.ResponsePayload, []byte("RES_END!!")) {
		t.Fatal("response payload included bytes past the cap")
	}
}

func TestExtractorCapturesPartialPayloadsOnError(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	t.Run("partial response before error", func(t *testing.T) {
		x := NewExtractor(Options{CapturePayloads: true, EndpointPatterns: []string{"/v1/chat/completions"}})
		req := `{"model":"m","stream":true}`
		partialResp := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"
		errEv := makeEvent(httpstream.EventError, "e1", t0.Add(4*time.Millisecond))
		errEv.Err = fmt.Errorf("stream reset")
		recs := handleAll(x,
			reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
			reqBody(t0.Add(time.Millisecond), req),
			reqBodyComplete(t0.Add(time.Millisecond)),
			respHeaders(t0.Add(2*time.Millisecond), 200, "text/event-stream"),
			respBody(t0.Add(3*time.Millisecond), partialResp),
			errEv,
		)
		if len(recs) < 2 {
			t.Fatalf("records = %d, want at least 2: %+v", len(recs), recs)
		}
		final := recs[len(recs)-1]
		if !final.Finished || !strings.Contains(final.Error, "stream reset") {
			t.Fatalf("error record = %+v", final)
		}
		if string(final.RequestPayload) != req {
			t.Fatalf("request payload = %q, want %q", final.RequestPayload, req)
		}
		if string(final.ResponsePayload) != partialResp {
			t.Fatalf("response payload = %q, want %q", final.ResponsePayload, partialResp)
		}
		if final.RequestBytes != int64(len(req)) || final.ResponseBytes != int64(len(partialResp)) {
			t.Fatalf("bytes = %d/%d, want %d/%d", final.RequestBytes, final.ResponseBytes, len(req), len(partialResp))
		}
		if final.RequestPayloadTruncated || final.ResponsePayloadTruncated {
			t.Fatalf("unexpected truncation flags: %+v", final)
		}
	})

	t.Run("incomplete request body error", func(t *testing.T) {
		x := NewExtractor(Options{CapturePayloads: true, EndpointPatterns: []string{"/v1/chat/completions"}})
		partialReq := `{"model":"gpt-4o-mini"`
		errEv := makeEvent(httpstream.EventError, "e1", t0.Add(time.Second))
		errEv.Err = fmt.Errorf("%w: request body", httpstream.ErrIncomplete)
		recs := handleAll(x,
			reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
			reqBody(t0, partialReq),
			errEv,
		)
		if len(recs) != 1 || !recs[0].Finished {
			t.Fatalf("records = %+v, want one finished record", recs)
		}
		final := recs[0]
		if string(final.RequestPayload) != partialReq {
			t.Fatalf("request payload = %q, want %q", final.RequestPayload, partialReq)
		}
		if len(final.ResponsePayload) != 0 {
			t.Fatalf("response payload = %q, want empty", final.ResponsePayload)
		}
		if final.RequestBytes != int64(len(partialReq)) || final.ResponseBytes != 0 {
			t.Fatalf("bytes = %d/%d, want %d/0", final.RequestBytes, final.ResponseBytes, len(partialReq))
		}
		if final.RequestPayloadTruncated || final.ResponsePayloadTruncated {
			t.Fatalf("unexpected truncation flags: %+v", final)
		}
	})
}

func TestExtractorCapturesSSEPayload(t *testing.T) {
	x := NewExtractor(Options{CapturePayloads: true, EndpointPatterns: []string{"/v1/chat/completions"}})
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	raw := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"
	recs := handleAll(x,
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0.Add(time.Millisecond), `{"model":"m","stream":true}`),
		reqBodyComplete(t0.Add(time.Millisecond)),
		respHeaders(t0.Add(2*time.Millisecond), 200, "text/event-stream"),
		respBody(t0.Add(3*time.Millisecond), raw),
		sse(t0.Add(3*time.Millisecond), `{"choices":[{"delta":{"content":"hi"}}]}`),
		sse(t0.Add(4*time.Millisecond), `[DONE]`),
	)
	if len(recs) == 0 {
		t.Fatal("no finalized record")
	}
	final := recs[len(recs)-1]
	if !final.Finished {
		t.Fatalf("record not finished: %+v", final)
	}
	if string(final.ResponsePayload) != raw {
		t.Fatalf("SSE response payload = %q, want %q", final.ResponsePayload, raw)
	}
}

func TestMaxRequestBody(t *testing.T) {
	body := []byte(`{"model":"m1","input":"` + strings.Repeat("x", 2<<20) + `"}`)
	for _, c := range []struct {
		limit, kept int
		model       string // while waiting for the answer
	}{
		{0, 1 << 20, ""},
		{4 << 20, len(body), "m1"},
		{10, 10, ""},
	} {
		x := NewExtractor(Options{CapturePayloads: true, MaxRequestBody: c.limit, EndpointPatterns: []string{"/v1/chat/completions"}})
		at := time.Unix(1000, 0)
		chunk := makeEvent(httpstream.EventRequestBodyChunk, "e1", at)
		chunk.Data = body
		recs := handleAll(x, reqHeaders(at, "POST", "/v1/chat/completions", "api.openai.com"), chunk, reqBodyComplete(at),
			respHeaders(at, 200, "application/json"), respBodyComplete(at))
		if len(recs) != 2 {
			t.Fatalf("limit %d: %d records", c.limit, len(recs))
		}
		if recs[0].Model != c.model {
			t.Errorf("limit %d: model %q, want %q", c.limit, recs[0].Model, c.model)
		}
		for _, r := range recs {
			if len(r.RequestPayload) != c.kept || r.RequestPayloadTruncated != (c.kept < len(body)) {
				t.Errorf("limit %d: kept %d, truncated %v", c.limit, len(r.RequestPayload), r.RequestPayloadTruncated)
			}
		}
	}
	// A small limit is about what is kept, and doesn't hide the model.
	x := NewExtractor(Options{CapturePayloads: true, MaxRequestBody: 10, EndpointPatterns: []string{"/v1/chat/completions"}})
	at := time.Unix(1000, 0)
	chunk := makeEvent(httpstream.EventRequestBodyChunk, "e1", at)
	chunk.Data = []byte(`{"model":"m1","input":"hello"}`)
	recs := handleAll(x, reqHeaders(at, "POST", "/v1/chat/completions", "api.openai.com"), chunk, reqBodyComplete(at))
	if len(recs) != 1 || recs[0].Model != "m1" || string(recs[0].RequestPayload) != `{"model":"` || !recs[0].RequestPayloadTruncated {
		t.Errorf("got %+v", recs)
	}
}
