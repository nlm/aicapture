package metrics

import (
	"errors"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/httpstream"
)

var testStart = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func at(ms int) time.Time { return testStart.Add(time.Duration(ms) * time.Millisecond) }

// runSSE plays one streaming exchange, with one SSE event every 100ms.
func runSSE(t *testing.T, opt Options, path, req string, data ...string) Record {
	t.Helper()
	x := NewExtractor(opt)
	recs := handleAll(x, reqHeaders(at(0), "POST", path, "api.example.com"), reqBody(at(0), req), reqBodyComplete(at(0)),
		respHeaders(at(50), 200, "text/event-stream"))
	for i, d := range data {
		recs = append(recs, handleAll(x, sse(at(100*(i+1)), d))...)
	}
	recs = append(recs, handleAll(x, respBodyComplete(at(100*(len(data)+1))))...)
	if len(recs) != 2 || !recs[1].Finished {
		t.Fatalf("want a pending and a finished record, got %+v", recs)
	}
	return recs[1]
}

func runJSON(t *testing.T, opt Options, path, req, resp string) Record {
	t.Helper()
	x := NewExtractor(opt)
	recs := handleAll(x, reqHeaders(at(0), "POST", path, "api.example.com"), reqBody(at(0), req), reqBodyComplete(at(0)),
		respHeaders(at(50), 200, "application/json"), respBody(at(60), resp), respBodyComplete(at(60)))
	if len(recs) != 2 || !recs[1].Finished {
		t.Fatalf("want a pending and a finished record, got %+v", recs)
	}
	return recs[1]
}

func TestResponsesAPIStreamingMetrics(t *testing.T) {
	r := runSSE(t, baseOptions(), "/v1/responses", `{"model":"gpt-x","stream":true}`,
		`{"type":"response.created","response":{"model":"gpt-x-2026","usage":null,"error":null}}`,
		`{"type":"response.reasoning_summary_text.delta","delta":"think"}`,
		`{"type":"response.output_text.delta","delta":"hello"}`,
		`{"type":"response.function_call_arguments.delta","delta":"{}"}`,
		`{"type":"response.output_text.done","text":"hello"}`,
		`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":80},"output_tokens":20}}}`,
	)
	wantF(t, "ttft", r.TTFTMS, 200)
	wantF(t, "generation", r.GenerationMS, 200)
	wantF(t, "tps", r.OutputTPS, 100)
	wantI(t, "chunks", r.Chunks, 3)
	wantI64(t, "input", r.InputTokens, 100)
	wantI64(t, "cache read", r.CacheReadTokens, 80)
	wantI64(t, "output", r.OutputTokens, 20)
	if r.Model != "gpt-x" || !r.HasReasoning || r.StopReason != "completed" || r.Error != "" {
		t.Fatalf("record = %+v", r)
	}
}

func TestResponsesAPITerminalStates(t *testing.T) {
	for _, tc := range []struct{ name, data, stop, err string }{
		{"incomplete", `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`, "max_output_tokens", ""},
		{"failed", `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"boom"}}}`, "failed", "boom"},
		{"error event", `{"type":"error","code":"rate_limit","message":"slow down"}`, "", "slow down"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runSSE(t, baseOptions(), "/v1/responses", `{"model":"m","stream":true}`, tc.data)
			if r.StopReason != tc.stop || r.Error != tc.err {
				t.Fatalf("stop=%q err=%q, want %q %q", r.StopReason, r.Error, tc.stop, tc.err)
			}
		})
	}
}

func TestAnthropicInputIncludesCachedTokens(t *testing.T) {
	r := runSSE(t, baseOptions(), "/v1/messages", `{"model":"claude","stream":true}`,
		`{"type":"message_start","message":{"model":"claude","usage":{"input_tokens":4,"cache_read_input_tokens":90000,"cache_creation_input_tokens":2000,"output_tokens":1}}}`,
		`{"type":"content_block_delta","delta":{"text":"hi"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}`,
		`{"type":"message_stop"}`,
	)
	wantI64(t, "input", r.InputTokens, 92004)
	wantI64(t, "cache read", r.CacheReadTokens, 90000)
	wantI64(t, "cache write", r.CacheWriteTokens, 2000)
	wantI64(t, "output", r.OutputTokens, 9)
}

func TestAnthropicMessageDeltaZeroUsageKeepsInput(t *testing.T) {
	r := runSSE(t, baseOptions(), "/v1/messages", `{"model":"claude","stream":true}`,
		`{"type":"message_start","message":{"model":"claude","usage":{"input_tokens":50}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":0,"output_tokens":9}}`,
		`{"type":"message_stop"}`,
	)
	wantI64(t, "input", r.InputTokens, 50)
}

func TestNonStreamingCachedTokens(t *testing.T) {
	for _, tc := range []struct {
		name, path, resp   string
		input, read, write int64
	}{
		{"anthropic", "/v1/messages", `{"usage":{"input_tokens":5,"cache_read_input_tokens":70,"cache_creation_input_tokens":25,"output_tokens":3}}`, 100, 70, 25},
		{"openai chat", "/v1/chat/completions", `{"usage":{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":70,"cache_write_tokens":25},"completion_tokens":3}}`, 100, 70, 25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runJSON(t, baseOptions(), tc.path, `{"model":"m"}`, tc.resp)
			wantI64(t, "input", r.InputTokens, tc.input)
			wantI64(t, "cache read", r.CacheReadTokens, tc.read)
			wantI64(t, "cache write", r.CacheWriteTokens, tc.write)
		})
	}
}

func TestCacheTokensStayUnknownWhenNotReported(t *testing.T) {
	r := runJSON(t, baseOptions(), "/v1/chat/completions", `{"model":"m"}`, `{"usage":{"prompt_tokens":10,"completion_tokens":3}}`)
	if r.CacheReadTokens != nil || r.CacheWriteTokens != nil {
		t.Fatalf("cache tokens = %v %v, want nil", r.CacheReadTokens, r.CacheWriteTokens)
	}
}

func defaultEndpointOptions(t *testing.T) Options {
	t.Helper()
	return Options{EndpointPatterns: config.Defaults().EndpointPatterns}
}

func TestGeminiStreamingMetrics(t *testing.T) {
	r := runSSE(t, defaultEndpointOptions(t), "/v1beta/models/gemini-3-pro:streamGenerateContent?alt=sse", `{"contents":[]}`,
		`{"candidates":[{"content":{"parts":[{"text":"hmm","thought":true}]}}],"usageMetadata":{"promptTokenCount":100}}`,
		`{"candidates":[{"content":{"parts":[{"text":"hello"},{"functionCall":{"name":"f"}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":60,"candidatesTokenCount":15,"thoughtsTokenCount":5}}`,
	)
	if r.Model != "gemini-3-pro" || !r.Stream || !r.HasReasoning || r.StopReason != "STOP" {
		t.Fatalf("record = %+v", r)
	}
	wantF(t, "ttft", r.TTFTMS, 100)
	wantI(t, "chunks", r.Chunks, 2)
	wantI64(t, "input", r.InputTokens, 100)
	wantI64(t, "cache read", r.CacheReadTokens, 60)
	wantI64(t, "output", r.OutputTokens, 20)
}

func TestGeminiCodeAssistWrappedResponse(t *testing.T) {
	r := runSSE(t, defaultEndpointOptions(t), "/v1internal:streamGenerateContent?alt=sse", `{"model":"gemini-3-flash","request":{}}`,
		`{"response":{"candidates":[{"content":{"parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":2}}}`,
	)
	if r.Model != "gemini-3-flash" {
		t.Fatalf("model = %q", r.Model)
	}
	wantF(t, "ttft", r.TTFTMS, 100)
	wantI64(t, "input", r.InputTokens, 7)
	wantI64(t, "output", r.OutputTokens, 2)
}

func TestGeminiNonStreamingMetrics(t *testing.T) {
	const obj = `{"candidates":[{"content":{"parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":2}}`
	for name, resp := range map[string]string{"object": obj, "array": "[" + obj + "]"} {
		t.Run(name, func(t *testing.T) {
			r := runJSON(t, defaultEndpointOptions(t), "/v1beta/models/gemini-3-pro:generateContent", `{"contents":[]}`, resp)
			wantI64(t, "input", r.InputTokens, 7)
			wantI64(t, "output", r.OutputTokens, 2)
			if r.StopReason != "STOP" || r.Stream {
				t.Fatalf("record = %+v", r)
			}
		})
	}
}

func TestGeminiCountTokensIsNotInference(t *testing.T) {
	x := NewExtractor(defaultEndpointOptions(t))
	if recs := handleAll(x, reqHeaders(at(0), "POST", "/v1beta/models/gemini-3-pro:countTokens", "h"), reqBodyComplete(at(0))); len(recs) != 0 {
		t.Fatalf("records = %+v", recs)
	}
}

// Capture problems are ours, not the provider's: they must not count as API
// errors, and must not leave made-up token counts behind.
func TestUndecodedResponseIsNotAnAPIError(t *testing.T) {
	x := NewExtractor(baseOptions())
	bad := makeEvent(httpstream.EventDecodeError, "e1", at(50))
	bad.Err = errors.New("unsupported content-encoding: snappy")
	body := makeEvent(httpstream.EventResponseBodyChunk, "e1", at(60))
	body.EncodedSize = 321
	recs := handleAll(x, reqHeaders(at(0), "POST", "/v1/messages", "h"), reqBody(at(0), `{"model":"m","stream":true}`), reqBodyComplete(at(0)),
		respHeaders(at(50), 200, "text/event-stream"), bad, body, respBodyComplete(at(100)))
	if len(recs) != 2 {
		t.Fatalf("records = %+v", recs)
	}
	r := recs[1]
	if r.Error != "" || r.CaptureError != "unsupported content-encoding: snappy" || r.Status != 200 || r.ResponseBytes != 321 {
		t.Fatalf("record = %+v", r)
	}
	wantF(t, "total", r.TotalMS, 100)
	if r.TTFTMS != nil || r.Chunks != nil || r.OutputTokens != nil || r.OutputTokensEstimated != nil {
		t.Fatalf("invented figures: %+v", r)
	}
}

// Codex asks for a WebSocket with a GET to the same path that it later uses
// for inference.
func TestOnlyPOSTIsInference(t *testing.T) {
	x := NewExtractor(Options{EndpointPatterns: config.Defaults().EndpointPatterns})
	for _, kind := range []httpstream.EventKind{httpstream.EventRequestHeaders, httpstream.EventRequestBodyComplete} {
		if got := x.Handle(httpstream.Event{Kind: kind, ExchangeID: "e", Request: &httpstream.RequestMeta{Method: "GET", Path: "/v1/responses", Host: "h"}}); len(got) != 0 {
			t.Fatalf("records = %+v", got)
		}
	}
}

func TestCodexWithChatGPTLoginIsInference(t *testing.T) {
	if !endpointMatches("/backend-api/codex/responses", config.Defaults().EndpointPatterns) {
		t.Fatal("not matched")
	}
}

// Claude Code sends only what is new in a conversation to this endpoint.
func TestAnthropicThreadsAreInference(t *testing.T) {
	patterns := config.Defaults().EndpointPatterns
	if !endpointMatches("/v1/messages/threads/thrd_01Ab/messages?beta=true", patterns) {
		t.Fatal("not recognized")
	}
	if endpointMatches("/v1/messages/threads/thrd_01Ab", patterns) {
		t.Fatal("a thread itself is not a request to a model")
	}
}
