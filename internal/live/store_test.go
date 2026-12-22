package live

import (
	"fmt"
	"testing"
	"time"

	"aicapture/internal/metrics"
)

func TestSaveUpsertsAndAggregatesByAgent(t *testing.T) {
	now := time.Now()
	s := New(Options{MaxAge: 24 * time.Hour, Now: func() time.Time { return now }})
	ttft, total, tps := 100.0, 500.0, 20.0
	r := metrics.Record{ExchangeID: "e1", StartedAt: now.Add(-time.Minute), Finished: false,
		Agent: "crush", Provider: "anthropic", Model: "claude", Stream: true, TTFTMS: &ttft, TotalMS: &total, OutputTPS: &tps}
	s.Save(r)
	r.Finished = true
	s.Save(r)
	reqs := s.ListRequests(Query{Since: now.Add(-time.Hour), OnlyFinished: true})
	if len(reqs) != 1 || reqs[0].Agent != "crush" || !reqs[0].Finished {
		t.Fatalf("requests = %+v", reqs)
	}
	rows := s.Aggregates(Query{Since: now.Add(-time.Hour), OnlyFinished: true})
	if len(rows) != 1 || rows[0].Agent != "crush" || rows[0].Count != 1 || rows[0].TTFTP50 == nil || *rows[0].TTFTP50 != 100 {
		t.Fatalf("aggregates = %+v", rows)
	}
	if rows[0].GapP50 != nil {
		t.Fatalf("missing gap should stay nil: %+v", rows[0])
	}
}

func TestLiveFilterAndEviction(t *testing.T) {
	now := time.Now()
	s := New(Options{MaxAge: time.Hour, MaxRequests: 2, Now: func() time.Time { return now }})
	for i := 0; i < 3; i++ {
		s.Save(metrics.Record{ExchangeID: fmt.Sprintf("e%d", i), StartedAt: now.Add(-time.Duration(3-i) * time.Minute),
			Finished: true, Agent: "claude", Provider: "openai", Model: "gpt", PName: "claude"})
	}
	if got := len(s.ListRequests(Query{})); got != 2 {
		t.Fatalf("retained = %d, want 2", got)
	}
	if got := len(s.ListRequests(Query{Filter: "claude"})); got != 2 {
		t.Fatalf("filter should match agent/process: %d", got)
	}
	s.UpsertFlow(Flow{FlowID: "f1", Agent: "crush", Host: "api.anthropic.com", Classification: ClassInference, LastSeen: now})
	if got := s.ListFlows(Query{Agent: "crush", Classification: ClassInference}); len(got) != 1 {
		t.Fatalf("flows = %+v", got)
	}
}

func TestLatestProbeOpsAndStatuses(t *testing.T) {
	s := New(Options{})
	s.AddOp(OpEvent{Time: time.Now(), Probe: "tls", Code: "probe_started"})
	s.AddOp(OpEvent{Time: time.Now(), Probe: "gotls:/usr/bin/crush", Code: "binary_changed"})
	if len(s.LatestProbeOps()) != 2 {
		t.Fatalf("probe ops = %+v", s.LatestProbeOps())
	}
	s.SetProfileStatuses([]ProfileStatus{{Name: "crush", Enabled: true}})
	s.SetEngineStatuses([]EngineStatus{{Name: "flow", State: "ok"}})
	if len(s.ProfileStatuses()) != 1 || len(s.EngineStatuses()) != 1 {
		t.Fatal("status setters failed")
	}
}

func TestAggregatesIgnoresPendingAndSorts(t *testing.T) {
	now := time.Now()
	s := New(Options{MaxAge: 24 * time.Hour, Now: func() time.Time { return now }})
	total := 100.0
	s.Save(metrics.Record{ExchangeID: "p", StartedAt: now, Finished: false, Agent: "crush", Provider: "openai", Model: "gpt", TotalMS: &total})
	s.Save(metrics.Record{ExchangeID: "a", StartedAt: now, Finished: true, Agent: "claude", Provider: "openai", Model: "gpt", Stream: true})
	s.Save(metrics.Record{ExchangeID: "b", StartedAt: now, Finished: true, Agent: "claude", Provider: "openai", Model: "gpt", Stream: false})
	rows := s.Aggregates(Query{})
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Agent != "claude" || rows[0].Stream || !rows[1].Stream || rows[1].Count != 1 {
		t.Fatalf("sort/group = %+v", rows)
	}
	reqs := s.ListRequests(Query{Filter: "gpt"})
	if len(reqs) != 3 {
		t.Fatalf("pending request should be visible without OnlyFinished: %+v", reqs)
	}
}

func TestListFlowsFiltersAndUpsert(t *testing.T) {
	now := time.Now()
	s := New(Options{MaxAge: time.Hour, MaxFlows: 2, Now: func() time.Time { return now }})
	s.UpsertFlow(Flow{FlowID: "f1", Agent: "crush", Comm: "crush", Host: "api.anthropic.com", RemoteAddr: "1.2.3.4:443", Classification: ClassInference, LastSeen: now.Add(-3 * time.Minute)})
	s.UpsertFlow(Flow{FlowID: "f2", Agent: "claude", Comm: "claude", Host: "example.com", RemoteAddr: "5.6.7.8:443", Classification: ClassOther, LastSeen: now.Add(-2 * time.Minute)})
	s.UpsertFlow(Flow{FlowID: "f2", Agent: "claude", Comm: "claude", Host: "example.com", RemoteAddr: "5.6.7.8:443", Classification: ClassOther, LastSeen: now})
	fl := s.ListFlows(Query{IP: "5.6.7.8", Classification: ClassOther})
	if len(fl) != 1 || fl[0].LastSeen != now {
		t.Fatalf("ip/classification = %+v", fl)
	}
	if got := s.ListFlows(Query{Host: "anthropic"}); len(got) != 1 || got[0].FlowID != "f1" {
		t.Fatalf("host filter = %+v", got)
	}
	if got := s.ListFlows(Query{}); len(got) != 2 || got[0].FlowID != "f2" {
		t.Fatalf("newest first = %+v", got)
	}
}

func TestStoreEvictsOldestPayloadsOverBudget(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	s := New(Options{MaxAge: 24 * time.Hour, MaxPayloadBytes: 10, Now: func() time.Time { return now }})
	s.Save(metrics.Record{ExchangeID: "r1", StartedAt: now.Add(-3 * time.Minute), RequestPayload: []byte("123456")})
	s.Save(metrics.Record{ExchangeID: "r2", StartedAt: now.Add(-2 * time.Minute), ResponsePayload: []byte("abc")})
	s.Save(metrics.Record{ExchangeID: "r3", StartedAt: now.Add(-time.Minute), RequestPayload: []byte("xyz")})
	reqs := s.ListRequests(Query{})
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want 3", len(reqs))
	}
	byID := make(map[string]metrics.Record)
	for _, r := range reqs {
		byID[r.ExchangeID] = r
	}
	if !byID["r1"].PayloadsEvicted || len(byID["r1"].RequestPayload) != 0 || len(byID["r1"].ResponsePayload) != 0 {
		t.Fatalf("oldest payload not evicted: %+v", byID["r1"])
	}
	if byID["r1"].ExchangeID == "" {
		t.Fatal("metadata dropped with payload")
	}
	if string(byID["r2"].ResponsePayload) != "abc" || string(byID["r3"].RequestPayload) != "xyz" {
		t.Fatalf("newer payloads evicted: r2=%+v r3=%+v", byID["r2"], byID["r3"])
	}
	if s.payloadBytes != 6 {
		t.Fatalf("payloadBytes = %d, want 6", s.payloadBytes)
	}
}

func TestStoreReplacesPayloadAccountingForSameExchange(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	s := New(Options{MaxAge: 24 * time.Hour, MaxPayloadBytes: 10, Now: func() time.Time { return now }})
	s.Save(metrics.Record{ExchangeID: "e1", StartedAt: now.Add(-2 * time.Minute), RequestPayload: []byte("12345678")})
	s.Save(metrics.Record{ExchangeID: "e1", StartedAt: now.Add(-2 * time.Minute), RequestPayload: []byte("1234")})
	s.Save(metrics.Record{ExchangeID: "e2", StartedAt: now.Add(-time.Minute), ResponsePayload: []byte("abcdef")})
	if s.payloadBytes != 10 {
		t.Fatalf("payloadBytes = %d, want 10", s.payloadBytes)
	}
	for _, r := range s.ListRequests(Query{}) {
		if r.PayloadsEvicted {
			t.Fatalf("unexpected eviction with total at budget: %+v", r)
		}
	}
}

func TestStoreClonesPayloadsOnSave(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	s := New(Options{MaxAge: 24 * time.Hour, Now: func() time.Time { return now }})
	req := []byte("original-request")
	resp := []byte("original-response")
	s.Save(metrics.Record{ExchangeID: "e1", StartedAt: now, RequestPayload: req, ResponsePayload: resp})
	req[0] = 'X'
	resp[0] = 'Y'
	reqs := s.ListRequests(Query{})
	if len(reqs) != 1 || string(reqs[0].RequestPayload) != "original-request" || string(reqs[0].ResponsePayload) != "original-response" {
		t.Fatalf("stored payload aliased caller slice: %+v", reqs)
	}
}

func TestStorePruneSubtractsPayloadBytes(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	s := New(Options{MaxAge: time.Minute, MaxPayloadBytes: 8, Now: func() time.Time { return now }})
	s.Save(metrics.Record{ExchangeID: "old", StartedAt: now.Add(-2 * time.Minute), RequestPayload: []byte("12345678")})
	now = now.Add(time.Second)
	s.Save(metrics.Record{ExchangeID: "fresh", StartedAt: now, RequestPayload: []byte("abcdefgh")})
	reqs := s.ListRequests(Query{})
	if len(reqs) != 1 || reqs[0].ExchangeID != "fresh" || reqs[0].PayloadsEvicted || string(reqs[0].RequestPayload) != "abcdefgh" {
		t.Fatalf("pruned payload bytes not subtracted: %+v payloadBytes=%d", reqs, s.payloadBytes)
	}
}
