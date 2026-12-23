package metrics

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/nlm/aicapture/internal/httpstream"
)

type sseOutcome struct {
	tokenUsage
	Content   bool
	Reasoning bool
	Done      bool
	Runes     int
	Model     string
	// ModelHint is used only when the request did not name a model, because
	// some providers answer with a dated variant of the requested one.
	ModelHint  string
	StopReason string
	Error      string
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
	if strings.HasPrefix(typ, "response.") {
		return parseResponses(typ, obj)
	}
	if body, ok := geminiBody(obj); ok {
		return parseGemini(body)
	}
	return parseOpenAI(obj)
}

// errorMessage reads a provider's error value: a string or an object with a
// message.
func errorMessage(v any) string {
	switch e := v.(type) {
	case map[string]any:
		s, _ := e["message"].(string)
		return s
	case string:
		return e
	}
	return ""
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
			out.tokenUsage = parseUsage(msg["usage"])
			out.Output = nil // a placeholder until message_delta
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
		out.tokenUsage = parseUsage(obj["usage"])
	case "message_stop":
		out.Done = true
	case "error":
		// Anthropic nests the message; the Responses API does not.
		out.Error = errorMessage(obj["error"])
		if out.Error == "" {
			out.Error = errorMessage(obj["message"])
		}
	}
	return out
}

func parseOpenAI(obj map[string]any) sseOutcome {
	out := sseOutcome{tokenUsage: parseUsage(obj["usage"]), Error: errorMessage(obj["error"])}
	out.ModelHint, _ = obj["model"].(string)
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
