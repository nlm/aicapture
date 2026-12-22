package metrics

import (
	"strings"
	"unicode/utf8"
)

// geminiPath reads the model and streaming mode from a Gemini request path
// such as /v1beta/models/gemini-3-pro:streamGenerateContent.
func geminiPath(path string) (model string, stream bool) {
	rest, method, ok := strings.Cut(path[strings.LastIndexByte(path, '/')+1:], ":")
	if !ok || (method != "generateContent" && method != "streamGenerateContent") {
		return "", false
	}
	if strings.Contains(path, "/models/") {
		model = rest
	}
	return model, method == "streamGenerateContent"
}

// geminiBody returns the Gemini response in obj, unwrapping the envelope that
// the Code Assist API puts around it.
func geminiBody(obj map[string]any) (map[string]any, bool) {
	if inner, ok := obj["response"].(map[string]any); ok {
		obj = inner
	}
	_, candidates := obj["candidates"]
	_, usage := obj["usageMetadata"]
	return obj, candidates || usage
}

func parseGemini(obj map[string]any) sseOutcome {
	out := sseOutcome{Error: errorMessage(obj["error"])}
	out.ModelHint, _ = obj["modelVersion"].(string)
	if m, ok := obj["usageMetadata"].(map[string]any); ok {
		out.Input = tokenCount(m, "promptTokenCount")
		out.CacheRead = tokenCount(m, "cachedContentTokenCount")
		answer, thoughts := tokenCount(m, "candidatesTokenCount"), tokenCount(m, "thoughtsTokenCount")
		if answer != nil || thoughts != nil {
			out.Output = new(valueOf(answer) + valueOf(thoughts))
		}
	}
	candidates, _ := obj["candidates"].([]any)
	for _, c := range candidates {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if s, ok := cm["finishReason"].(string); ok && s != "" {
			out.StopReason = s
		}
		content, _ := cm["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, p := range parts {
			part, ok := p.(map[string]any)
			if !ok {
				continue
			}
			if s, ok := part["text"].(string); ok && s != "" {
				out.Content = true
				out.Runes += utf8.RuneCountInString(s)
				if thought, _ := part["thought"].(bool); thought {
					out.Reasoning = true
				}
			}
			if part["functionCall"] != nil {
				out.Content = true
			}
		}
	}
	return out
}
