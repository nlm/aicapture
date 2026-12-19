package metrics

import (
	"encoding/json"
	"testing"
	"time"

	"aicapture/internal/httpstream"
)

func TestSSEParserVariantBranches(t *testing.T) {
	if out := parseSSE(httpstream.SSEEvent{}); out != (sseOutcome{}) {
		t.Fatalf("empty SSE = %+v", out)
	}
	if out := parseSSE(httpstream.SSEEvent{Data: []byte("not json")}); out != (sseOutcome{}) {
		t.Fatalf("bad JSON SSE = %+v", out)
	}
	out := parseSSE(httpstream.SSEEvent{Data: []byte(`{"type":"ping"}`)})
	if out != (sseOutcome{}) {
		t.Fatalf("ping = %+v", out)
	}
	out = parseSSE(httpstream.SSEEvent{Data: []byte(`{
		"usage":{"input_tokens":3,"output_tokens":4},
		"error":"bad",
		"choices":[{"finish_reason":"stop","delta":{
			"content":"hi","reasoning_content":"r","reasoning":"r2",
			"tool_calls":[{}],"function_call":{"name":"f"}
		}}]
	}`)})
	if !out.Content || !out.Reasoning || out.StopReason != "stop" || out.Error != "bad" || out.Runes != 5 {
		t.Fatalf("OpenAI branch outcome = %+v", out)
	}
	if out.InputTokens == nil || *out.InputTokens != 3 || out.OutputTokens == nil || *out.OutputTokens != 4 {
		t.Fatalf("OpenAI usage = %+v", out)
	}
	out = parseSSE(httpstream.SSEEvent{Data: []byte(`{"error":{"message":"oops"},"usage":{"prompt_tokens":1,"completion_tokens":2}}`)})
	if out.Error != "oops" || out.InputTokens == nil || *out.InputTokens != 1 || out.OutputTokens == nil || *out.OutputTokens != 2 {
		t.Fatalf("OpenAI error/usage = %+v", out)
	}

	anth := []struct {
		data string
		want sseOutcome
	}{
		{`{"type":"message_start","message":{"model":"claude","usage":{"input_tokens":10}}}`, sseOutcome{Model: "claude", InputTokens: ptrI64m(10)}},
		{`{"type":"content_block_start","index":0}`, sseOutcome{}},
		{`{"type":"content_block_delta","delta":{"text":"","thinking":"think"}}`, sseOutcome{Content: true, Reasoning: true, Runes: 5}},
		{`{"type":"content_block_delta","delta":{"partial_json":"{}"}}`, sseOutcome{Content: true, Runes: 2}},
		{`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`, sseOutcome{StopReason: "end_turn", OutputTokens: ptrI64m(7)}},
		{`{"type":"message_stop"}`, sseOutcome{Done: true}},
		{`{"type":"error","error":{"message":"rate"}}`, sseOutcome{Error: "rate"}},
	}
	for _, tc := range anth {
		got := parseSSE(httpstream.SSEEvent{Data: []byte(tc.data)})
		if (tc.want.InputTokens == nil) != (got.InputTokens == nil) || (tc.want.OutputTokens == nil) != (got.OutputTokens == nil) {
			t.Fatalf("anthropic %s tokens = %+v", tc.data, got)
		}
		if tc.want.InputTokens != nil && *tc.want.InputTokens != *got.InputTokens {
			t.Fatalf("anthropic %s input = %+v", tc.data, got)
		}
		if tc.want.OutputTokens != nil && *tc.want.OutputTokens != *got.OutputTokens {
			t.Fatalf("anthropic %s output = %+v", tc.data, got)
		}
		if tc.want.Model != got.Model || tc.want.StopReason != got.StopReason || tc.want.Done != got.Done || tc.want.Error != got.Error || tc.want.Content != got.Content || tc.want.Reasoning != got.Reasoning || tc.want.Runes != got.Runes {
			t.Fatalf("anthropic %s = %+v, want %+v", tc.data, got, tc.want)
		}
	}
}

func ptrI64m(v int64) *int64 { return &v }

func TestInt64ValAndResponseJSONVariants(t *testing.T) {
	cases := []struct {
		in   any
		want int64
		ok   bool
	}{
		{float64(3), 3, true},
		{int64(4), 4, true},
		{int(5), 5, true},
		{json.Number("12"), 12, true},
		{json.Number("bad"), 0, false},
		{"6", 0, false},
	}
	for _, tc := range cases {
		got, ok := int64Val(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("int64Val(%#v) = %d, %v; want %d, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}

	st := &exchangeState{respBuf: []byte(`{
		"model":"m2",
		"usage":{"input_tokens":9,"output_tokens":8},
		"error":{"message":"bad"},
		"choices":[{"message":{"content":"hello"}}]
	}`)}
	parseResponseJSON(st)
	if st.model != "m2" || st.inputTokens == nil || *st.inputTokens != 9 || st.outputTokens == nil || *st.outputTokens != 8 || st.bodyErrMsg != "bad" || st.runes != 5 {
		t.Fatalf("parseResponseJSON = %+v", st)
	}

	st2 := &exchangeState{respBuf: []byte(`{"error":"oops","content":[{"type":"text","text":"hé"},{"type":"image"},7]}`)}
	parseResponseJSON(st2)
	if st2.bodyErrMsg != "oops" || st2.runes != 2 {
		t.Fatalf("parseResponseJSON anthropic/error = %+v", st2)
	}

	unchanged := &exchangeState{model: "keep", respBuf: []byte("not json")}
	parseResponseJSON(unchanged)
	if unchanged.model != "keep" {
		t.Fatalf("invalid JSON changed state: %+v", unchanged)
	}
	empty := &exchangeState{}
	parseResponseJSON(empty)
	if empty.model != "" {
		t.Fatalf("empty response changed state: %+v", empty)
	}
}

func TestProviderAndEndpointHelpers(t *testing.T) {
	if got := providerFor("host:abc", nil); got != "host" {
		t.Fatalf("non-numeric port provider = %q", got)
	}
	if got := providerFor("host:99999", nil); got != "host" {
		t.Fatalf("numeric port provider = %q", got)
	}
	if got := providerFor("api.example.com:443", map[string]string{"API.EXAMPLE.COM": "custom"}); got != "custom" {
		t.Fatalf("case-insensitive provider = %q", got)
	}
	if got := providerFor("[::1]:443", nil); got != "::1" {
		t.Fatalf("ipv6 provider = %q", got)
	}
	if endpointMatches("/v1/chat/completions", []string{""}) {
		t.Fatal("empty endpoint pattern must not match")
	}
	if !endpointMatches("/prefix/v1/messages", []string{"/v1/messages"}) {
		t.Fatal("suffix endpoint match failed")
	}
}

func TestComputeErrorPrecedence(t *testing.T) {
	cases := []struct {
		st   exchangeState
		want string
	}{
		{exchangeState{transportErr: "t", sseError: "s", status: 500, bodyErrMsg: "b"}, "t"},
		{exchangeState{sseError: "s", status: 500, bodyErrMsg: "b"}, "s"},
		{exchangeState{status: 500, bodyErrMsg: "b"}, "http 500: b"},
		{exchangeState{status: 500}, "http 500"},
		{exchangeState{status: 200, bodyErrMsg: "weird"}, "weird"},
		{exchangeState{}, ""},
	}
	for _, c := range cases {
		if got := computeError(&c.st); got != c.want {
			t.Fatalf("computeError(%+v) = %q, want %q", c.st, got, c.want)
		}
	}
}

func TestEstimatedTokensAndSSEError(t *testing.T) {
	x := NewExtractor(baseOptions())
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	records := handleAll(x,
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0, `{"model":"m","stream":true}`),
		reqBodyComplete(t0),
		respHeaders(t0.Add(10*time.Millisecond), 200, "text/event-stream"),
		sse(t0.Add(20*time.Millisecond), `{"choices":[{"delta":{"content":"abcd"}}]}`),
		sse(t0.Add(40*time.Millisecond), `{"choices":[{"delta":{"content":"efgh"}}]}`),
		sse(t0.Add(50*time.Millisecond), `[DONE]`),
	)
	rec := records[len(records)-1]
	if rec.OutputTokensEstimated == nil || *rec.OutputTokensEstimated != 2 || rec.OutputTPS == nil || *rec.OutputTPS <= 0 {
		t.Fatalf("estimated tokens/TPS = %+v", rec)
	}

	errExtractor := NewExtractor(baseOptions())
	recs := handleAll(errExtractor,
		reqHeaders(t0, "POST", "/v1/messages", "api.anthropic.com"),
		reqBody(t0, `{"model":"claude","stream":true}`),
		reqBodyComplete(t0),
		respHeaders(t0.Add(10*time.Millisecond), 200, "text/event-stream"),
		sse(t0.Add(20*time.Millisecond), `{"type":"error","error":{"message":"overloaded"}}`),
		sse(t0.Add(30*time.Millisecond), `{"type":"message_stop"}`),
	)
	if len(recs) == 0 || recs[len(recs)-1].Error != "overloaded" {
		t.Fatalf("SSE error record = %+v", recs)
	}
}

func TestNonStreamingEstimateAndNilRequestHeaders(t *testing.T) {
	x := NewExtractor(baseOptions())
	if recs := x.Handle(httpstream.Event{Kind: httpstream.EventRequestHeaders}); len(recs) != 0 {
		t.Fatalf("nil request headers produced %+v", recs)
	}
	if recs := x.Handle(reqBodyComplete(time.Now())); len(recs) != 0 {
		t.Fatalf("body complete without state produced %+v", recs)
	}
	ev := makeEvent(httpstream.EventError, "e9", time.Now())
	if recs := x.Handle(ev); len(recs) != 0 {
		t.Fatalf("error without state produced %+v", recs)
	}
	t0 := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	records := handleAll(x,
		reqHeaders(t0, "POST", "/v1/messages", "api.anthropic.com"),
		reqBody(t0, `{"model":"claude","stream":false}`),
		reqBodyComplete(t0),
		respHeaders(t0.Add(10*time.Millisecond), 200, "application/json"),
		respBody(t0.Add(20*time.Millisecond), `{"content":[{"type":"text","text":"abcdefgh"}]}`),
		respBodyComplete(t0.Add(30*time.Millisecond)),
	)
	rec := records[len(records)-1]
	if rec.OutputTokensEstimated == nil || *rec.OutputTokensEstimated != 2 || rec.InputTokens != nil {
		t.Fatalf("non-stream estimate = %+v", rec)
	}
}
