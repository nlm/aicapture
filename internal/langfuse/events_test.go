package langfuse

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/metrics"
)

func f64(v float64) *float64 { return &v }
func i(v int) *int           { return &v }
func i64(v int64) *int64     { return &v }

func TestTraceIDDeterministic(t *testing.T) {
	a := TraceID("e1")
	if a != TraceID("e1") || a == TraceID("e2") {
		t.Fatal("trace ID must be deterministic per exchange")
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(a) {
		t.Fatalf("bad trace id %q", a)
	}
}

func TestEventsStreamingMapping(t *testing.T) {
	started := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	sent := started.Add(5 * time.Millisecond)
	first := started.Add(300 * time.Millisecond)
	end := started.Add(700 * time.Millisecond)
	r := metrics.Record{
		ExchangeID: "e1", StartedAt: started, RequestSentAt: sent, FirstTokenAt: first,
		EndAt: end, Finished: true, Provider: "openai", Host: "api.openai.com",
		Endpoint: "/v1/chat/completions", Method: "POST", Protocol: "http/1.1",
		Model: "gpt-4o-mini", PID: 42, PName: "crush", Stream: true, Status: 200,
		RequestBytes: 50, ResponseBytes: 250, TTFTMS: f64(300), TotalMS: f64(700),
		Chunks: i(4), InputTokens: i64(10), OutputTokens: i64(3),
		StopReason: "stop",
	}
	events := Events(r)
	if len(events) != 2 || events[0].Type != "trace-create" || events[1].Type != "generation-create" {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Body.(TraceBody).Timestamp != "2026-12-19T10:00:00.005Z" {
		t.Fatalf("trace body = %+v", events[0].Body)
	}
	gen := events[1].Body.(GenerationBody)
	if gen.TraceID != TraceID(exchangeKey(r)) || gen.StartTime != "2026-12-19T10:00:00.005Z" ||
		gen.CompletionStartTime != "2026-12-19T10:00:00.3Z" || gen.EndTime != "2026-12-19T10:00:00.7Z" {
		t.Fatalf("generation times = %+v", gen)
	}
	if gen.Level != "DEFAULT" || gen.Usage == nil || *gen.Usage.Input != 10 || *gen.Usage.Output != 3 || gen.Usage.Unit != "TOKENS" {
		t.Fatalf("level/usage = %+v", gen)
	}
	if gen.Metadata["stream"] != true || gen.Metadata["ttft_ms"] != 300.0 || gen.Metadata["process"] != "crush" {
		t.Fatalf("metadata = %v", gen.Metadata)
	}
}

func TestEventsNonStreamingOmitsCompletionAndEstimatedUsage(t *testing.T) {
	started := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	r := metrics.Record{
		ExchangeID: "e2", StartedAt: started, FirstTokenAt: started.Add(100 * time.Millisecond),
		Finished: true, Status: 200, Stream: false,
		InputTokens: i64(5), OutputTokensEstimated: i64(14),
	}
	events := Events(r)
	if events[1].Timestamp != "2026-12-19T10:00:00Z" {
		t.Fatalf("generation event timestamp = %q", events[1].Timestamp)
	}
	gen := events[1].Body.(GenerationBody)
	if gen.Name != DefaultModelName || gen.StartTime != "2026-12-19T10:00:00Z" {
		t.Fatalf("generation = %+v", gen)
	}
	if gen.CompletionStartTime != "" || gen.EndTime != "" {
		t.Fatalf("optional times should be empty: %+v", gen)
	}
	if gen.Usage == nil || gen.Usage.Input == nil || *gen.Usage.Input != 5 || gen.Usage.Output != nil {
		t.Fatalf("usage must contain real input only: %+v", gen.Usage)
	}
	if gen.Metadata["output_tokens_estimated"] != int64(14) {
		t.Fatalf("estimated tokens missing from metadata: %v", gen.Metadata)
	}
	raw, err := json.Marshal(gen)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, absent := range []string{`"completionStartTime"`, `"endTime"`, `"model"`} {
		if strings.Contains(text, absent) {
			t.Fatalf("JSON should omit %s: %s", absent, text)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	usage, ok := decoded["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage missing: %s", text)
	}
	if _, exists := usage["output"]; exists {
		t.Fatalf("estimated tokens leaked into usage: %s", text)
	}
}

func TestEventsErrorAndNoUsage(t *testing.T) {
	cases := []metrics.Record{
		{ExchangeID: "err1", Status: 500, Error: "", Finished: true},
		{ExchangeID: "err2", Status: 0, Error: "incomplete response", Finished: true},
	}
	for _, r := range cases {
		events := Events(r)
		gen := events[1].Body.(GenerationBody)
		if gen.Level != "ERROR" {
			t.Fatalf("record %+v level = %q", r, gen.Level)
		}
		if gen.StatusMessage != r.Error {
			t.Fatalf("statusMessage = %q, want %q", gen.StatusMessage, r.Error)
		}
		if gen.Usage != nil {
			t.Fatalf("usage should be nil without token counts: %+v", gen.Usage)
		}
		raw, err := json.Marshal(gen)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"usage"`) {
			t.Fatalf("usage should be omitted: %s", raw)
		}
	}
	ok := Events(metrics.Record{ExchangeID: "ok", Status: 200})[1].Body.(GenerationBody)
	if ok.Level != "DEFAULT" {
		t.Fatalf("status 200 level = %q", ok.Level)
	}
}

func TestEventsMetadataIncludesAllOptionalMetrics(t *testing.T) {
	r := metrics.Record{
		ExchangeID: "meta", Provider: "anthropic", Host: "api.anthropic.com",
		Endpoint: "/v1/messages", Method: "POST", Protocol: "http/2", PName: "claude",
		PID: 99, Stream: true, HasReasoning: true, Status: 200, StopReason: "end_turn",
		RequestBytes: 10, ResponseBytes: 20, HeadersMS: f64(1), TTFTMS: f64(2),
		GenerationMS: f64(3), TotalMS: f64(4), Chunks: i(5), InputTokens: i64(6),
		OutputTokens: i64(7), OutputTokensEstimated: i64(8), GapP50MS: f64(9),
		GapP95MS: f64(10), GapMaxMS: f64(11), OutputTPS: f64(12),
	}
	meta := Events(r)[1].Body.(GenerationBody).Metadata
	want := map[string]any{
		"exchange_id": "meta", "provider": "anthropic", "host": "api.anthropic.com",
		"endpoint": "/v1/messages", "method": "POST", "protocol": "http/2",
		"process": "claude", "pid": int64(99), "stream": true, "has_reasoning": true,
		"status": 200, "stop_reason": "end_turn", "request_bytes": int64(10),
		"response_bytes": int64(20), "headers_ms": 1.0, "ttft_ms": 2.0,
		"generation_ms": 3.0, "total_ms": 4.0, "chunks": 5,
		"input_tokens": int64(6), "output_tokens": int64(7),
		"output_tokens_estimated": int64(8), "gap_p50_ms": 9.0,
		"gap_p95_ms": 10.0, "gap_max_ms": 11.0, "output_tps": 12.0,
	}
	for k, v := range want {
		if meta[k] != v {
			t.Fatalf("metadata[%q] = %#v, want %#v", k, meta[k], v)
		}
	}
}

func TestEventsMetadataIncludesAgent(t *testing.T) {
	r := metrics.Record{ExchangeID: "e", Agent: "claude", PName: "claude", Status: 200}
	trace := Events(r)[0].Body.(TraceBody)
	if trace.Metadata["agent"] != "claude" {
		t.Fatalf("trace metadata agent = %v, want claude", trace.Metadata["agent"])
	}
	gen := Events(r)[1].Body.(GenerationBody)
	if gen.Metadata["agent"] != "claude" {
		t.Fatalf("generation metadata agent = %v, want claude", gen.Metadata["agent"])
	}
}

func TestEventsIDsDeterministicUUIDFormat(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	a := Events(metrics.Record{ExchangeID: "e1"})
	b := Events(metrics.Record{ExchangeID: "e1"})
	if len(a) != 2 {
		t.Fatalf("events = %d", len(a))
	}
	if !re.MatchString(a[0].ID) || !re.MatchString(a[1].ID) {
		t.Fatalf("bad event IDs: %q %q", a[0].ID, a[1].ID)
	}
	if a[0].ID != b[0].ID || a[1].ID != b[1].ID {
		t.Fatal("event IDs must be stable")
	}
	if a[0].ID == a[1].ID {
		t.Fatal("trace and generation event IDs must differ")
	}
	c := Events(metrics.Record{ExchangeID: "e2"})
	if c[0].ID == a[0].ID || c[1].ID == a[1].ID {
		t.Fatal("event IDs must depend on exchange")
	}
}

func TestEventsMetadataOmitsPayloads(t *testing.T) {
	r := metrics.Record{
		ExchangeID:      "e1",
		RequestPayload:  []byte("SECRET_REQ"),
		ResponsePayload: []byte("SECRET_RESP"),
		PayloadsEvicted: true,
	}
	raw, err := json.Marshal(Events(r))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "SECRET_REQ") || strings.Contains(text, "SECRET_RESP") {
		t.Fatalf("langfuse events leaked payloads: %s", text)
	}
}

func TestEventsNameSessionAndSubagent(t *testing.T) {
	r := metrics.Record{ExchangeID: "e1", Agent: "claude", Caller: metrics.Caller{SessionID: "s1", SubagentID: "a2", ParentID: "a1", SubagentType: "Explore"}}
	events := Events(r)
	if got := events[0].Body.(TraceBody).SessionID; got != "s1" {
		t.Errorf("trace session = %q, want s1", got)
	}
	got := events[1].Body.(GenerationBody).Metadata
	for key, want := range map[string]string{"session_id": "s1", "subagent_id": "a2", "parent_subagent_id": "a1", "subagent_type": "Explore"} {
		if got[key] != want {
			t.Errorf("%s = %v, want %s", key, got[key], want)
		}
	}
	if _, ok := Events(metrics.Record{ExchangeID: "e2"})[1].Body.(GenerationBody).Metadata["subagent_id"]; ok {
		t.Error("a request without a subagent has a subagent_id")
	}
}
