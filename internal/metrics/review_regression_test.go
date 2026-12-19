package metrics

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"aicapture/internal/httpstream"
)

func TestResponseEventsBufferedUntilRequestRecognition(t *testing.T) {
	x := NewExtractor(baseOptions())
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	events := []httpstream.Event{
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0, `{"model":"gpt-4o-mini","stream":true`),
		respHeaders(t0.Add(100*time.Millisecond), 200, "text/event-stream"),
		sse(t0.Add(200*time.Millisecond), `{"choices":[{"delta":{"content":"hi"}}]}`),
		sse(t0.Add(300*time.Millisecond), `{"choices":[{"delta":{"content":"!"}}]}`),
		sse(t0.Add(400*time.Millisecond), `[DONE]`),
		reqBody(t0, `}`),
		reqBodyComplete(t0),
	}
	records := handleAll(x, events...)
	var final *Record
	for i := range records {
		if records[i].Finished {
			final = &records[i]
		}
	}
	if final == nil {
		t.Fatalf("response events lost before request body complete: %+v", records)
	}
	if final.Status != 200 || final.Chunks == nil || *final.Chunks != 2 {
		t.Fatalf("final record: %+v", final)
	}
	if final.TTFTMS == nil || *final.TTFTMS != 200 {
		t.Fatalf("TTFT: %+v", final.TTFTMS)
	}
}

func TestResponseEventsBeforeRequestHeaders(t *testing.T) {
	x := NewExtractor(baseOptions())
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	events := []httpstream.Event{
		respHeaders(t0.Add(100*time.Millisecond), 200, "text/event-stream"),
		sse(t0.Add(200*time.Millisecond), `{"choices":[{"delta":{"content":"hi"}}]}`),
		sse(t0.Add(300*time.Millisecond), `[DONE]`),
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0, `{"model":"gpt-4o-mini","stream":true}`),
		reqBodyComplete(t0),
	}
	records := handleAll(x, events...)
	var final *Record
	for i := range records {
		if records[i].Finished {
			final = &records[i]
		}
	}
	if final == nil {
		t.Fatalf("response events before request headers lost: %+v", records)
	}
	if final.Model != "gpt-4o-mini" || final.Status != 200 || final.Chunks == nil || *final.Chunks != 1 {
		t.Fatalf("final record: %+v", final)
	}
}

func TestIncompleteRequestBodyFinalizesCandidateAndCleansState(t *testing.T) {
	x := NewExtractor(baseOptions())
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ev := makeEvent(httpstream.EventError, "e1", t0.Add(time.Second))
	ev.Err = fmt.Errorf("%w: request body", httpstream.ErrIncomplete)
	records := handleAll(x,
		reqHeaders(t0, "POST", "/v1/chat/completions", "api.openai.com"),
		reqBody(t0, `{"model":"gpt-4o-mini"`),
		ev,
	)
	if len(records) != 1 || !records[0].Finished || !strings.Contains(records[0].Error, "incomplete") {
		t.Fatalf("incomplete request body not finalized: %+v", records)
	}
	if len(x.states) != 0 {
		t.Fatalf("state leaked: %d", len(x.states))
	}

	nonCandidate := makeEvent(httpstream.EventError, "e1", t0.Add(time.Second))
	nonCandidate.Err = fmt.Errorf("%w: request body", httpstream.ErrIncomplete)
	recs := handleAll(x,
		reqHeaders(t0, "POST", "/other", "api.openai.com"),
		reqBody(t0, `{}`),
		nonCandidate,
	)
	if len(recs) != 0 {
		t.Fatalf("non-candidate aborted request should not store row: %+v", recs)
	}
	if len(x.states) != 0 {
		t.Fatalf("non-candidate state leaked: %d", len(x.states))
	}
}
