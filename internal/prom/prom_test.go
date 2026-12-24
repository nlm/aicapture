package prom

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil/promlint"

	"github.com/nlm/aicapture/internal/eventsink"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

func scrape(t *testing.T, m *Metrics) string {
	t.Helper()
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	return w.Body.String()
}

func expect(t *testing.T, got string, lines ...string) {
	t.Helper()
	for _, want := range lines {
		if !strings.Contains(got, "\n"+want+"\n") {
			t.Errorf("missing %s", want)
		}
	}
	if t.Failed() {
		for l := range strings.Lines(got) {
			if strings.HasPrefix(l, "aicapture_") && !strings.Contains(l, "_bucket") {
				t.Log(strings.TrimSpace(l))
			}
		}
	}
}

func request(id string) metrics.Record {
	return metrics.Record{ExchangeID: id, Agent: "claude", Provider: "anthropic", Model: "opus", StartedAt: time.Unix(1, 0)}
}

func answered(id string) metrics.Record {
	r := request(id)
	r.Finished, r.Status = true, 200
	r.TTFTMS, r.TotalMS, r.OutputTPS = new(1500.0), new(9000.0), new(80.0)
	r.InputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.OutputTokens = new(int64(1000)), new(int64(700)), new(int64(200)), new(int64(50))
	return r
}

func TestRequests(t *testing.T) {
	m := New("v1")
	m.Request(request("a"))
	m.Request(request("a")) // updates don't count twice
	m.Request(request("b"))
	m.Request(answered("a"))
	sub := answered("c")
	sub.Caller = metrics.Caller{SessionID: "s1", SubagentID: "a1"}
	m.Request(sub)
	refused := request("d")
	refused.Finished, refused.Status, refused.TotalMS = true, 429, new(100.0)
	m.Request(refused)
	partial := answered("e")
	partial.CaptureError, partial.OutputTokens, partial.OutputTokensEstimated = "10 bytes missing", nil, new(int64(7))
	m.Request(partial)

	got := scrape(t, m)
	const who, sent = `agent="claude",model="opus",provider="anthropic"`, `,subagent="false"`
	expect(t, got,
		`aicapture_build_info{version="v1"} 1`,
		`aicapture_requests_in_progress{agent="claude"} 1`,
		`aicapture_requests_total{agent="claude",code="200",model="opus",provider="anthropic",result="ok",subagent="false"} 1`,
		`aicapture_requests_total{agent="claude",code="200",model="opus",provider="anthropic",result="ok",subagent="true"} 1`,
		`aicapture_requests_total{agent="claude",code="429",model="opus",provider="anthropic",result="error",subagent="false"} 1`,
		`aicapture_requests_total{agent="claude",code="200",model="opus",provider="anthropic",result="incomplete",subagent="false"} 1`,
		`aicapture_input_tokens_total{`+who+sent+`} 2000`,
		`aicapture_cache_read_tokens_total{`+who+sent+`} 1400`,
		`aicapture_cache_write_tokens_total{`+who+sent+`} 400`,
		`aicapture_output_tokens_total{agent="claude",estimated="false",model="opus",provider="anthropic",subagent="false"} 50`,
		`aicapture_output_tokens_total{agent="claude",estimated="true",model="opus",provider="anthropic",subagent="false"} 7`,
		// Neither the refused nor the incomplete request says how fast the API is.
		`aicapture_time_to_first_token_seconds_sum{`+who+sent+`} 1.5`,
		`aicapture_time_to_first_token_seconds_count{`+who+sent+`} 1`,
		`aicapture_request_duration_seconds_sum{`+who+sent+`} 9`,
		`aicapture_output_tokens_per_second_count{`+who+sent+`} 1`,
	)
	if strings.Contains(got, "s1") || strings.Contains(got, `"a1"`) {
		t.Error("session ids make endless series, so they must not be labels")
	}
}

func TestTraffic(t *testing.T) {
	m := New("v1")
	now := time.Unix(1000, 0)
	m.now = func() time.Time { return now }
	f := live.Flow{FlowID: "f1", Agent: "claude", Destination: "packages", FirstSeen: time.Unix(10, 0), LastSeen: time.Unix(11, 0), BytesOut: 100, BytesIn: 1000}
	m.Flow(f)
	m.Flow(f)
	f.LastSeen, f.BytesOut, f.BytesIn = time.Unix(12, 0), 150, 4000
	m.Flow(f)
	// The same addresses again: another connection, with counters of its own.
	f.FirstSeen, f.LastSeen, f.BytesOut, f.BytesIn = time.Unix(100, 0), time.Unix(101, 0), 200, 5000
	m.Flow(f)
	m.Flow(live.Flow{FlowID: "f2", BytesOut: 5})
	now = now.Add(settleTime)
	expect(t, scrape(t, m),
		`aicapture_connections_total{agent="claude",destination="packages"} 2`,
		`aicapture_traffic_bytes_total{agent="claude",destination="packages",direction="sent"} 350`,
		`aicapture_traffic_bytes_total{agent="claude",destination="packages",direction="received"} 9000`,
		`aicapture_traffic_bytes_total{agent="",destination="other",direction="sent"} 5`,
	)
}

// The host is only known after the first bytes.
func TestTrafficWaitsForItsDestination(t *testing.T) {
	m := New("v1")
	f := live.Flow{FlowID: "f1", Agent: "claude", Destination: "other", BytesOut: 100}
	m.Flow(f)
	if got := scrape(t, m); strings.Contains(got, "aicapture_traffic_bytes_total{") {
		t.Error("counted before the destination is known")
	}
	f.Destination, f.BytesOut = "inference", 300
	m.Flow(f)
	got := scrape(t, m)
	expect(t, got, `aicapture_traffic_bytes_total{agent="claude",destination="inference",direction="sent"} 300`)
	if strings.Contains(got, `destination="other"`) {
		t.Error("some of it is counted as other")
	}
}

func TestForgetsOldConnections(t *testing.T) {
	m := New("v1")
	now := time.Unix(1000, 0)
	m.now = func() time.Time { return now }
	for i := range 5000 {
		now = now.Add(time.Second)
		m.Flow(live.Flow{FlowID: fmt.Sprint(i)})
	}
	if n := len(m.flows); n > 2*int(flowRetention/time.Second) {
		t.Errorf("remembers %d connections", n)
	}
}

func TestEvents(t *testing.T) {
	m := New("v1")
	m.Event(eventsink.Event{Type: eventsink.TypeCoverage, Agent: "claude", Coverage: eventsink.Decoded})
	m.Event(eventsink.Event{Type: eventsink.TypeCoverage, Agent: "codex", Coverage: eventsink.TrafficOnly})
	m.Event(eventsink.Event{Type: eventsink.TypeDataLoss, Agent: "claude", Code: "data_lost", Count: 3})
	m.Event(eventsink.Event{Type: eventsink.TypeDataLoss, Code: "answer_unread"})
	expect(t, scrape(t, m),
		`aicapture_agent_readable{agent="claude"} 1`,
		`aicapture_agent_readable{agent="codex"} 0`,
		`aicapture_missed_total{agent="claude",code="data_lost"} 3`,
		`aicapture_missed_total{agent="",code="answer_unread"} 1`,
	)
}

// Model and host names come from outside.
func TestStrangeNames(t *testing.T) {
	m := New("v1")
	r := answered("a")
	r.Model = "bad\xff\"\n"
	m.Request(r)
	r.Model = strings.Repeat("m", 5000)
	m.Request(r)
	for i := range 3 * maxModels {
		r.Model = fmt.Sprint("model", i)
		m.Request(r)
	}
	got := scrape(t, m)
	if n := strings.Count(got, "aicapture_input_tokens_total{"); n > maxModels+1 {
		t.Errorf("%d series, want at most %d", n, maxModels+1)
	}
	expect(t, got, fmt.Sprintf(`aicapture_input_tokens_total{agent="claude",model="other",provider="other",subagent="false"} %d`, 1000*(3*maxModels+2-maxModels)))
	for l := range strings.Lines(got) {
		if len(l) > 1000 {
			t.Fatalf("a line of %d bytes", len(l))
		}
	}
}

// Over a WebSocket, the status is any number that the server sends.
func TestStrangeStatuses(t *testing.T) {
	m := New("v1")
	for i := range 2000 {
		r := answered("a")
		r.Status = i * 7
		m.Request(r)
	}
	if n := strings.Count(scrape(t, m), "aicapture_requests_total{"); n > 502 {
		t.Errorf("%d series", n)
	}
}

func TestLint(t *testing.T) {
	m := New("v1")
	m.Request(answered("a"))
	m.Flow(live.Flow{FlowID: "f"})
	problems, err := promlint.New(strings.NewReader(scrape(t, m))).Lint()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("%s: %s", p.Metric, p.Text)
	}
}
