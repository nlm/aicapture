package metrics

import (
	"math"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/httpstream"
)

func baseOptions() Options {
	return Options{EndpointPatterns: []string{"/v1/chat/completions", "/v1/completions", "/v1/responses", "/v1/messages"}}
}

func makeEvent(kind httpstream.EventKind, exchangeID string, at time.Time) httpstream.Event {
	return httpstream.Event{
		Time:         at,
		ExchangeID:   exchangeID,
		ConnectionID: "c1",
		StreamID:     "1",
		PID:          42,
		PName:        "crush",
		Kind:         kind,
	}
}

func reqHeaders(at time.Time, method, path, host string) httpstream.Event {
	e := makeEvent(httpstream.EventRequestHeaders, "e1", at)
	e.Request = &httpstream.RequestMeta{Protocol: "http/1.1", Method: method, Path: path, Host: host, Headers: map[string][]string{}}
	return e
}

func respHeaders(at time.Time, status int, contentType string) httpstream.Event {
	e := makeEvent(httpstream.EventResponseHeaders, "e1", at)
	e.Response = &httpstream.ResponseMeta{Status: status, Headers: map[string][]string{"Content-Type": {contentType}}}
	return e
}

func reqBody(at time.Time, data string) httpstream.Event {
	e := makeEvent(httpstream.EventRequestBodyChunk, "e1", at)
	e.Data = []byte(data)
	return e
}

func reqBodyComplete(at time.Time) httpstream.Event {
	return makeEvent(httpstream.EventRequestBodyComplete, "e1", at)
}

func respBody(at time.Time, data string) httpstream.Event {
	e := makeEvent(httpstream.EventResponseBodyChunk, "e1", at)
	e.Data = []byte(data)
	return e
}

func respBodyComplete(at time.Time) httpstream.Event {
	return makeEvent(httpstream.EventResponseBodyComplete, "e1", at)
}

func sse(at time.Time, data string) httpstream.Event {
	e := makeEvent(httpstream.EventSSE, "e1", at)
	e.SSE = &httpstream.SSEEvent{Event: "message", Data: []byte(data)}
	return e
}

// handleAll leaves out the update at the first token, see live_test.go.
func handleAll(x *Extractor, evs ...httpstream.Event) []Record {
	var out []Record
	for _, ev := range evs {
		for _, r := range x.Handle(ev) {
			if r.Finished || r.FirstTokenAt.IsZero() {
				out = append(out, r)
			}
		}
	}
	return out
}

func wantF(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s: nil, want %v", name, want)
	}
	if math.Abs(*got-want) > 1e-6 {
		t.Fatalf("%s = %v, want %v", name, *got, want)
	}
}

func wantI(t *testing.T, name string, got *int, want int) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %d", name, got, want)
	}
}

func wantI64(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %d", name, got, want)
	}
}

func TestOpenAIStreamingMetrics(t *testing.T) {
	x := NewExtractor(baseOptions())
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	evs := []httpstream.Event{
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0, `{"model":"gpt-4o-mini","stream":true}`),
		reqBodyComplete(t0),
		respHeaders(t0.Add(100*time.Millisecond), 200, "text/event-stream"),
		sse(t0.Add(400*time.Millisecond), `{"choices":[{"delta":{"content":"Hel"}}]}`),
		sse(t0.Add(420*time.Millisecond), `{"choices":[{"delta":{"content":"lo"}}]}`),
		sse(t0.Add(500*time.Millisecond), `{"choices":[{"delta":{"content":"!"}}]}`),
		sse(t0.Add(510*time.Millisecond), `{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":3}}`),
		sse(t0.Add(511*time.Millisecond), `[DONE]`),
	}
	records := handleAll(x, evs...)
	if len(records) != 2 {
		t.Fatalf("want pending+final records, got %d: %+v", len(records), records)
	}
	if records[0].Finished || !records[0].RequestSentAt.Equal(t0) || records[0].Model != "gpt-4o-mini" {
		t.Fatalf("pending record: %+v", records[0])
	}
	rec := records[1]
	if !rec.Finished {
		t.Fatal("final record not finished")
	}
	if rec.Provider != "api.openai.com" || rec.Model != "gpt-4o-mini" || rec.Endpoint != "/v1/chat/completions" || !rec.Stream || rec.Status != 200 {
		t.Fatalf("meta: %+v", rec)
	}
	wantF(t, "HeadersMS", rec.HeadersMS, 100)
	wantF(t, "TTFTMS", rec.TTFTMS, 400)
	wantF(t, "GenerationMS", rec.GenerationMS, 100)
	wantF(t, "TotalMS", rec.TotalMS, 511)
	wantI(t, "Chunks", rec.Chunks, 3)
	wantI64(t, "InputTokens", rec.InputTokens, 10)
	wantI64(t, "OutputTokens", rec.OutputTokens, 3)
	wantF(t, "OutputTPS", rec.OutputTPS, 30)
	wantF(t, "GapP50MS", rec.GapP50MS, 20)
	wantF(t, "GapP95MS", rec.GapP95MS, 80)
	wantF(t, "GapMaxMS", rec.GapMaxMS, 80)
	if rec.PID != 42 || rec.PName != "crush" {
		t.Fatalf("process: %d %q", rec.PID, rec.PName)
	}
}

func TestOpenAIReasoningAndUsageOnlyNotContent(t *testing.T) {
	x := NewExtractor(baseOptions())
	t0 := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	evs := []httpstream.Event{
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0, `{"model":"o1","stream":true}`),
		reqBodyComplete(t0),
		respHeaders(t0.Add(10*time.Millisecond), 200, "text/event-stream"),
		sse(t0.Add(20*time.Millisecond), `{"choices":[{"delta":{"role":"assistant"}}]}`),
		sse(t0.Add(30*time.Millisecond), `{"choices":[{"delta":{"reasoning_content":"think"}}]}`),
		sse(t0.Add(40*time.Millisecond), `{"choices":[{"delta":{"content":"hi"}}]}`),
		sse(t0.Add(50*time.Millisecond), `[DONE]`),
	}
	records := handleAll(x, evs...)
	rec := records[len(records)-1]
	if !rec.HasReasoning || rec.Chunks == nil || *rec.Chunks != 2 {
		t.Fatalf("reasoning record: %+v", rec)
	}
}

func TestAnthropicStreamingMetrics(t *testing.T) {
	x := NewExtractor(baseOptions())
	t0 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	evs := []httpstream.Event{
		reqHeaders(t0, "POST", "/v1/messages", "api.anthropic.com"),
		reqBody(t0, `{"stream":true}`),
		reqBodyComplete(t0),
		respHeaders(t0.Add(10*time.Millisecond), 200, "text/event-stream"),
		sse(t0.Add(100*time.Millisecond), `{"type":"message_start","message":{"model":"claude-sonnet","usage":{"input_tokens":12}}}`),
		sse(t0.Add(200*time.Millisecond), `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}`),
		sse(t0.Add(300*time.Millisecond), `{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"hmm"}}`),
		sse(t0.Add(400*time.Millisecond), `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`),
		sse(t0.Add(500*time.Millisecond), `{"type":"message_stop"}`),
	}
	records := handleAll(x, evs...)
	rec := records[len(records)-1]
	if !rec.Finished || rec.Model != "claude-sonnet" || !rec.HasReasoning {
		t.Fatalf("anthropic record: %+v", rec)
	}
	wantI(t, "Chunks", rec.Chunks, 2)
	wantI64(t, "InputTokens", rec.InputTokens, 12)
	wantI64(t, "OutputTokens", rec.OutputTokens, 7)
	if rec.StopReason != "end_turn" {
		t.Fatalf("stop reason = %q", rec.StopReason)
	}
	if !rec.EndAt.Equal(t0.Add(500 * time.Millisecond)) {
		t.Fatalf("end at = %v", rec.EndAt)
	}
}

func TestNonStreamingMetrics(t *testing.T) {
	x := NewExtractor(baseOptions())
	t0 := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)
	evs := []httpstream.Event{
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0, `{"model":"gpt-4o-mini","stream":false}`),
		reqBodyComplete(t0),
		respHeaders(t0.Add(100*time.Millisecond), 200, "application/json"),
		respBody(t0.Add(150*time.Millisecond), `{"id":"x","choices":[{"message":{"content":"hello world"}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`),
		respBodyComplete(t0.Add(200 * time.Millisecond)),
	}
	records := handleAll(x, evs...)
	rec := records[len(records)-1]
	if rec.Stream || !rec.Finished {
		t.Fatalf("non-stream record: %+v", rec)
	}
	if rec.TTFTMS != nil || rec.Chunks != nil || rec.GapP50MS != nil || rec.OutputTPS != nil {
		t.Fatalf("streaming fields must be nil: %+v", rec)
	}
	wantF(t, "TotalMS", rec.TotalMS, 200)
	wantI64(t, "InputTokens", rec.InputTokens, 4)
	wantI64(t, "OutputTokens", rec.OutputTokens, 2)
}

func TestErrorRow(t *testing.T) {
	x := NewExtractor(baseOptions())
	t0 := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	evs := []httpstream.Event{
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0, `{"model":"m","stream":false}`),
		reqBodyComplete(t0),
		respHeaders(t0.Add(10*time.Millisecond), 429, "application/json"),
		respBody(t0.Add(20*time.Millisecond), `{"error":{"message":"rate limit"}}`),
		respBodyComplete(t0.Add(30 * time.Millisecond)),
	}
	records := handleAll(x, evs...)
	rec := records[len(records)-1]
	if !rec.Finished || rec.Error != "http 429: rate limit" {
		t.Fatalf("429 record: %+v", rec)
	}

	x2 := NewExtractor(baseOptions())
	errEv := makeEvent(httpstream.EventError, "e1", t0.Add(500*time.Millisecond))
	errEv.Err = httpstream.ErrIncomplete
	recs := handleAll(x2,
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0, `{"model":"m","stream":true}`),
		reqBodyComplete(t0),
		respHeaders(t0.Add(100*time.Millisecond), 200, "text/event-stream"),
		sse(t0.Add(200*time.Millisecond), `{"choices":[{"delta":{"content":"hi"}}]}`),
		errEv,
	)
	if len(recs) != 2 || !recs[1].Finished || recs[1].Error != "incomplete" {
		t.Fatalf("incomplete record: %+v", recs)
	}
	if late := x2.Handle(respBodyComplete(t0.Add(time.Second))); len(late) != 0 {
		t.Fatalf("late event produced %+v", late)
	}
}

func TestEndpointMatchingAndDetection(t *testing.T) {
	patterns := []string{"/v1/chat/completions", "/v1/messages"}
	if endpointMatches("/v1/embeddings", patterns) {
		t.Fatal("embeddings must not match")
	}
	if !endpointMatches("/v1/chat/completions?foo=1", patterns) {
		t.Fatal("query should be stripped before matching")
	}
	if providerFor("api.openai.com:443", map[string]string{"api.openai.com": "openai"}) != "openai" {
		t.Fatal("provider mapping failed")
	}
	if providerFor("unknown.example:443", nil) != "unknown.example" {
		t.Fatal("unknown host should strip port")
	}

	t0 := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	noDetect := NewExtractor(Options{EndpointPatterns: patterns})
	recs := handleAll(noDetect,
		reqHeaders(t0, "POST", "/custom", "host"),
		reqBody(t0, `{"model":"m"}`),
		reqBodyComplete(t0),
	)
	if len(recs) != 0 {
		t.Fatalf("non-matching path should be ignored: %+v", recs)
	}

	detect := NewExtractor(Options{EndpointPatterns: patterns, DetectAnyModelJSON: true})
	recs = handleAll(detect,
		reqHeaders(t0, "POST", "/custom", "host"),
		reqBody(t0, `{"model":"m"}`),
		reqBodyComplete(t0),
		respHeaders(t0.Add(time.Millisecond), 200, "application/json"),
		respBody(t0.Add(2*time.Millisecond), `{"choices":[]}`),
		respBodyComplete(t0.Add(3*time.Millisecond)),
	)
	if len(recs) < 1 || recs[len(recs)-1].Model != "m" || recs[len(recs)-1].Endpoint != "/custom" {
		t.Fatalf("detect any model records: %+v", recs)
	}
}

func TestResponseJSONVariants(t *testing.T) {
	st := &exchangeState{respBuf: []byte(`{
		"model":"m2",
		"usage":{"input_tokens":9,"output_tokens":8},
		"error":{"message":"bad"},
		"choices":[{"message":{"content":"hello"}}]
	}`)}
	parseResponseJSON(st)
	if st.model != "m2" || st.usage.Input == nil || *st.usage.Input != 9 || st.usage.Output == nil || *st.usage.Output != 8 || st.bodyErrMsg != "bad" || st.runes != 5 {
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
	if !endpointMatchesHost("api.scaleway.ai", "/c5ca/v1/chat/completions", []string{"api.scaleway.ai/v1/chat/completions"}) {
		t.Fatal("host+path endpoint match failed")
	}
	if endpointMatchesHost("other.example", "/v1/chat/completions", []string{"api.scaleway.ai/v1/chat/completions"}) {
		t.Fatal("host endpoint pattern must not match another host")
	}
	if !endpointMatchesHost("api.scaleway.ai:443", "/custom", []string{"https://api.scaleway.ai"}) {
		t.Fatal("host-only endpoint match failed")
	}
	if !endpointMatchesHost("api.scaleway.ai", "/c5ca/v1/chat/completions", []string{"*.scaleway.ai/v1/*/completions"}) {
		t.Fatal("wildcard endpoint match failed")
	}
	if endpointMatchesHost("api.other.ai", "/v1/chat/completions", []string{"*.scaleway.ai"}) {
		t.Fatal("wildcard host must not match another domain")
	}
	if !endpointMatchesHost("api.scaleway.ai", "/prefix/v1/chat/completions", []string{"/v1/*/completions"}) {
		t.Fatal("wildcard path suffix match failed")
	}
	if !endpointMatchesHost("api.scaleway.ai", "/v1/chat/completions", []string{"/v1/chat/completion?"}) {
		t.Fatal("single-char wildcard match failed")
	}
	if endpointMatchesHost("api.scaleway.ai", "/v1/chat/completions", []string{"/v1/*"}) {
		t.Fatal("* must not cross a slash")
	}
	if endpointMatchesHost("api.scaleway.ai", "/v1/chat/completions", []string{"/v1/chat?completions"}) {
		t.Fatal("? must not match a slash")
	}
	if !endpointMatchesHost("api.scaleway.ai", "/v1/chat/completions", []string{"/v1/*/*"}) {
		t.Fatal("multiple wildcard segments should match")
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
