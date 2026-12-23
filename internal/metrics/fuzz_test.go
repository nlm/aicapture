package metrics

import (
	"math"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/httpstream"
)

// FuzzExtractor feeds an exchange with any request, response and stream.
func FuzzExtractor(f *testing.F) {
	const model = `{"model":"m","stream":true}`
	f.Add("/v1/messages", model, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":1,"output_tokens":2}}`, `{"error":{"message":"no"}}`, 500, true)
	f.Add("/v1/chat/completions", model, `{"choices":[{"delta":{"content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`, `{"usage":{"prompt_tokens":1}}`, 200, false)
	f.Add("/v1/responses", model, `{"type":"response.completed","response":{"usage":{"input_tokens":1,"output_tokens":-2}}}`, `[]`, 200, true)
	f.Add("/v1beta/models/g:streamGenerateContent", `{}`, `{"candidates":[{"content":{"parts":[{"text":"a"}]}}],"usageMetadata":{"promptTokenCount":1}}`, `{}`, 200, true)
	f.Fuzz(func(t *testing.T, path, request, event, response string, status int, stream bool) {
		x := NewExtractor(Options{EndpointPatterns: []string{"/v1/messages", "/v1/chat/completions", "/v1/responses", "/models/*:streamGenerateContent"}, DetectAnyModelJSON: true})
		at := time.Unix(6000, 0)
		next := func() time.Time { at = at.Add(time.Millisecond); return at }
		contentType := "application/json"
		if stream {
			contentType = "text/event-stream"
		}
		events := []httpstream.Event{
			reqHeaders(next(), "POST", path, "h"), reqBody(next(), request), reqBodyComplete(next()),
			respHeaders(next(), status, contentType), respBody(next(), response),
		}
		if stream {
			events = append(events, sse(next(), event), sse(next(), event))
		}
		for _, r := range handleAll(x, append(events, respBodyComplete(next()))...) {
			for _, v := range []*float64{r.HeadersMS, r.TTFTMS, r.GenerationMS, r.TotalMS, r.OutputTPS} {
				if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0) {
					t.Fatalf("impossible value %v in %+v", *v, r)
				}
			}
		}
	})
}
