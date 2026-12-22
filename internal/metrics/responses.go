package metrics

import (
	"strings"
	"unicode/utf8"
)

// parseResponses reads one event of an OpenAI Responses API stream.
func parseResponses(typ string, obj map[string]any) sseOutcome {
	var out sseOutcome
	if strings.HasSuffix(typ, ".delta") {
		if s, ok := obj["delta"].(string); ok && s != "" {
			out.Content = true
			out.Reasoning = strings.HasPrefix(typ, "response.reasoning")
			out.Runes = utf8.RuneCountInString(s)
		}
		return out
	}
	resp, _ := obj["response"].(map[string]any)
	out.ModelHint, _ = resp["model"].(string)
	switch typ {
	case "response.completed", "response.incomplete", "response.failed":
		out.Done = true
		out.tokenUsage = parseUsage(resp["usage"])
		out.Error = errorMessage(resp["error"])
		out.StopReason, _ = resp["status"].(string)
		if details, ok := resp["incomplete_details"].(map[string]any); ok {
			if reason, ok := details["reason"].(string); ok && reason != "" {
				out.StopReason = reason
			}
		}
	}
	return out
}
