package metrics

import (
	"fmt"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/httpstream"
)

// lossRun feeds one streaming exchange to an extractor, 100 ms per event.
type lossRun struct {
	x   *Extractor
	at  time.Time
	rec *Record
}

func newLossRun() *lossRun {
	return &lossRun{x: NewExtractor(Options{EndpointPatterns: config.Defaults().EndpointPatterns}), at: time.Unix(1000, 0)}
}

func (l *lossRun) feed(ev httpstream.Event) {
	l.at = l.at.Add(100 * time.Millisecond)
	ev.Time, ev.ExchangeID, ev.ConnectionID = l.at, "c#1", "c"
	for _, r := range l.x.Handle(ev) {
		if r.Finished {
			l.rec = &r
		}
	}
}

func (l *lossRun) request() {
	l.feed(httpstream.Event{Kind: httpstream.EventRequestHeaders, Request: &httpstream.RequestMeta{Method: "POST", Path: "/v1/chat/completions", Host: "h"}})
}
func (l *lossRun) sent() { l.feed(httpstream.Event{Kind: httpstream.EventRequestBodyComplete}) }
func (l *lossRun) response(status int) {
	l.feed(httpstream.Event{Kind: httpstream.EventResponseHeaders, Response: &httpstream.ResponseMeta{Status: status, Headers: map[string][]string{"Content-Type": {"text/event-stream"}}}})
}
func (l *lossRun) token() {
	l.feed(httpstream.Event{Kind: httpstream.EventSSE, SSE: &httpstream.SSEEvent{Data: []byte(`{"choices":[{"delta":{"content":"hello"}}]}`)}})
}
func (l *lossRun) usage() {
	l.feed(httpstream.Event{Kind: httpstream.EventSSE, SSE: &httpstream.SSEEvent{Data: []byte(`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":7}}`)}})
}
func (l *lossRun) lose(dir string, n int64) {
	l.feed(httpstream.Event{Kind: httpstream.EventDataLost, Lost: n, Direction: dir})
}
func (l *lossRun) end() { l.feed(httpstream.Event{Kind: httpstream.EventResponseBodyComplete}) }
func (l *lossRun) fail(err error) {
	l.feed(httpstream.Event{Kind: httpstream.EventError, Err: err})
}

func (l *lossRun) finished(t *testing.T) Record {
	t.Helper()
	if l.rec == nil {
		t.Fatal("no finished record")
	}
	if l.rec.Error != "" {
		t.Fatalf("Error = %q for a capture problem", l.rec.Error)
	}
	if l.rec.CaptureError == "" {
		t.Fatal("CaptureError is empty")
	}
	return *l.rec
}

func TestLossBeforeFirstTokenLeavesTokenTimingsUnknown(t *testing.T) {
	l := newLossRun()
	l.request()
	l.sent()
	l.response(200)
	l.lose("response", 30)
	l.lose("response", 12)
	l.token()
	l.token()
	l.usage()
	l.end()
	r := l.finished(t)
	if r.CaptureError != "42 bytes missing from capture" {
		t.Fatalf("CaptureError = %q", r.CaptureError)
	}
	if r.TTFTMS != nil || r.GenerationMS != nil || r.OutputTPS != nil || r.Chunks != nil {
		t.Fatalf("token timings were guessed: %+v", r)
	}
	if r.TotalMS == nil || r.HeadersMS == nil || r.OutputTokens == nil || *r.OutputTokens != 7 {
		t.Fatalf("known values were dropped: %+v", r)
	}
}

func TestLossBetweenTokensIsNotATokenGap(t *testing.T) {
	l := newLossRun()
	l.request()
	l.sent()
	l.response(200)
	l.token()
	l.token()
	l.lose("response", 9)
	l.at = l.at.Add(time.Minute)
	l.token()
	l.usage()
	l.end()
	r := l.finished(t)
	if r.GapMaxMS == nil || *r.GapMaxMS > 101 {
		t.Fatalf("GapMaxMS = %v", r.GapMaxMS)
	}
	if r.TTFTMS == nil || r.GenerationMS == nil || r.OutputTPS == nil {
		t.Fatalf("known timings were dropped: %+v", r)
	}
}

func TestLossAfterLastTokenLeavesGenerationUnknown(t *testing.T) {
	l := newLossRun()
	l.request()
	l.sent()
	l.response(200)
	l.token()
	l.token()
	l.lose("response", 9)
	l.end()
	r := l.finished(t)
	if r.TTFTMS == nil || r.GenerationMS != nil || r.OutputTPS != nil || r.OutputTokensEstimated != nil {
		t.Fatalf("record = %+v", r)
	}
}

func TestLostRequestEndDoesNotGiveNegativeTimings(t *testing.T) {
	l := newLossRun()
	l.request()
	l.lose("request", 9)
	l.response(200)
	l.token()
	l.usage()
	l.sent() // inferred from the end of the response
	l.end()
	r := l.finished(t)
	if r.TTFTMS != nil || r.TotalMS != nil || r.HeadersMS != nil {
		t.Fatalf("timings from an unknown start: headers=%v ttft=%v total=%v", r.HeadersMS, r.TTFTMS, r.TotalMS)
	}
}

func TestUnfinishedAfterLossIsNotAnAPIError(t *testing.T) {
	for name, err := range map[string]error{
		"lost":       httpstream.ErrDataLost,
		"incomplete": fmt.Errorf("%w: stream 1", httpstream.ErrIncomplete),
	} {
		t.Run(name, func(t *testing.T) {
			l := newLossRun()
			l.request()
			l.sent()
			l.response(200)
			l.lose("response", 9)
			l.fail(err)
			if r := l.finished(t); r.TotalMS != nil {
				t.Fatalf("TotalMS = %v for an unseen end", *r.TotalMS)
			}
		})
	}
	l := newLossRun()
	l.request()
	l.sent()
	l.fail(httpstream.ErrDataLost)
	if r := l.finished(t); r.CaptureError != httpstream.ErrDataLost.Error() {
		t.Fatalf("CaptureError = %q", r.CaptureError)
	}
}

func TestHTTPErrorStaysAnErrorDespiteLoss(t *testing.T) {
	l := newLossRun()
	l.request()
	l.sent()
	l.response(500)
	l.lose("response", 9)
	l.end()
	if l.rec == nil || l.rec.Error != "http 500" || l.rec.CaptureError == "" {
		t.Fatalf("record = %+v", l.rec)
	}
}
