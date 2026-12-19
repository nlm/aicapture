package metrics

import (
	"testing"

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
