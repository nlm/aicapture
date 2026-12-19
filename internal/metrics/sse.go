package metrics

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"

	"aicapture/internal/httpstream"
)

type sseOutcome struct {
	Content      bool
	Reasoning    bool
	Done         bool
	Runes        int
	InputTokens  *int64
	OutputTokens *int64
	Model        string
	StopReason   string
	Error        string
}

func parseSSE(ev httpstream.SSEEvent) sseOutcome {
	data := bytes.TrimSpace(ev.Data)
	if len(data) == 0 {
		return sseOutcome{}
	}
	if string(data) == "[DONE]" {
		return sseOutcome{Done: true}
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return sseOutcome{}
	}
	typ, _ := obj["type"].(string)
	if isAnthropicType(typ) {
		return parseAnthropic(typ, obj)
	}
	return parseOpenAI(obj)
}

func isAnthropicType(typ string) bool {
	switch typ {
	case "message_start", "content_block_start", "content_block_delta", "content_block_stop",
		"message_delta", "message_stop", "ping", "error":
		return true
	default:
		return false
	}
}

func parseAnthropic(typ string, obj map[string]any) sseOutcome {
	var out sseOutcome
	switch typ {
	case "message_start":
		if msg, ok := obj["message"].(map[string]any); ok {
			if s, ok := msg["model"].(string); ok {
				out.Model = s
			}
			if usage, ok := msg["usage"].(map[string]any); ok {
				if n, ok := int64Val(usage["input_tokens"]); ok {
					out.InputTokens = &n
				}
			}
		}
	case "content_block_delta":
		if delta, ok := obj["delta"].(map[string]any); ok {
			if s, ok := delta["text"].(string); ok && s != "" {
				out.Content = true
				out.Runes += utf8.RuneCountInString(s)
			}
			if s, ok := delta["thinking"].(string); ok && s != "" {
				out.Content = true
				out.Reasoning = true
				out.Runes += utf8.RuneCountInString(s)
			}
			if s, ok := delta["partial_json"].(string); ok && s != "" {
				out.Content = true
				out.Runes += utf8.RuneCountInString(s)
			}
		}
	case "message_delta":
		if delta, ok := obj["delta"].(map[string]any); ok {
			if s, ok := delta["stop_reason"].(string); ok {
				out.StopReason = s
			}
		}
		if usage, ok := obj["usage"].(map[string]any); ok {
			if n, ok := int64Val(usage["output_tokens"]); ok {
				out.OutputTokens = &n
			}
		}
	case "message_stop":
		out.Done = true
	case "error":
		if e, ok := obj["error"].(map[string]any); ok {
			if s, ok := e["message"].(string); ok {
				out.Error = s
			}
		}
	}
	return out
}

func parseOpenAI(obj map[string]any) sseOutcome {
	var out sseOutcome
	if usage, ok := obj["usage"].(map[string]any); ok {
		if n, ok := int64Val(usage["prompt_tokens"]); ok {
			out.InputTokens = &n
		}
		if n, ok := int64Val(usage["completion_tokens"]); ok {
			out.OutputTokens = &n
		}
		if out.InputTokens == nil {
			if n, ok := int64Val(usage["input_tokens"]); ok {
				out.InputTokens = &n
			}
		}
		if out.OutputTokens == nil {
			if n, ok := int64Val(usage["output_tokens"]); ok {
				out.OutputTokens = &n
			}
		}
	}
	if e, ok := obj["error"]; ok {
		switch v := e.(type) {
		case map[string]any:
			if s, ok := v["message"].(string); ok {
				out.Error = s
			}
		case string:
			out.Error = v
		}
	}
	if choices, ok := obj["choices"].([]any); ok {
		for _, c := range choices {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			if s, ok := cm["finish_reason"].(string); ok && s != "" {
				out.StopReason = s
			}
			delta, ok := cm["delta"].(map[string]any)
			if !ok {
				continue
			}
			if s, ok := delta["content"].(string); ok && s != "" {
				out.Content = true
				out.Runes += utf8.RuneCountInString(s)
			}
			if s, ok := delta["reasoning_content"].(string); ok && s != "" {
				out.Content = true
				out.Reasoning = true
				out.Runes += utf8.RuneCountInString(s)
			}
			if s, ok := delta["reasoning"].(string); ok && s != "" {
				out.Content = true
				out.Reasoning = true
				out.Runes += utf8.RuneCountInString(s)
			}
			if tc, ok := delta["tool_calls"].([]any); ok && len(tc) > 0 {
				out.Content = true
			}
			if fc, ok := delta["function_call"]; ok && fc != nil {
				out.Content = true
			}
		}
	}
	return out
}
