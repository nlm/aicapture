package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aicapture/internal/metrics"
)

func ptrF(v float64) *float64 { return &v }
func ptrI(v int) *int         { return &v }
func ptrI64(v int64) *int64   { return &v }

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "aicapture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOpenInMemory(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Save(metrics.Record{ExchangeID: "mem1", StartedAt: time.Now(), Finished: true, Provider: "scaleway", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	reqs, err := s.ListRequests(Query{Since: time.Now().Add(-time.Hour), Limit: 10})
	if err != nil || len(reqs) != 1 || reqs[0].ExchangeID != "mem1" {
		t.Fatalf("memory store roundtrip: %+v err=%v", reqs, err)
	}
}

func TestSaveUpsertAndList(t *testing.T) {
	s := openTemp(t)
	started := time.Date(2026, 12, 19, 10, 0, 0, 123456789, time.UTC)
	end := started.Add(1500 * time.Millisecond)
	pending := metrics.Record{
		ExchangeID:    "e1",
		ConnectionID:  "c1",
		StreamID:      "1",
		Protocol:      "http/1.1",
		StartedAt:     started,
		Finished:      false,
		Provider:      "openai",
		Host:          "api.openai.com",
		Endpoint:      "/v1/chat/completions",
		Method:        "POST",
		Model:         "gpt-4o-mini",
		PID:           42,
		PName:         "crush",
		Stream:        true,
		RequestBytes:  12,
		RequestSentAt: started,
	}
	if err := s.Save(pending); err != nil {
		t.Fatal(err)
	}
	final := pending
	final.Finished = true
	final.HasReasoning = true
	final.Status = 200
	final.ResponseBytes = 345
	final.ResponseHeadersAt = started.Add(100 * time.Millisecond)
	final.FirstTokenAt = started.Add(250 * time.Millisecond)
	final.LastTokenAt = started.Add(450 * time.Millisecond)
	final.EndAt = end
	final.HeadersMS = ptrF(100)
	final.TTFTMS = ptrF(100)
	final.GenerationMS = ptrF(200)
	final.TotalMS = ptrF(1500)
	final.Chunks = ptrI(3)
	final.InputTokens = ptrI64(10)
	final.OutputTokens = ptrI64(5)
	final.GapP50MS = ptrF(12.5)
	final.GapP95MS = ptrF(50)
	final.GapMaxMS = ptrF(50)
	final.OutputTPS = ptrF(25)
	final.StopReason = "stop"
	if err := s.Save(final); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListRequests(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 upserted row, got %d", len(got))
	}
	r := got[0]
	if r.ExchangeID != "e1" || r.ConnectionID != "c1" || r.StreamID != "1" || r.Protocol != "http/1.1" {
		t.Fatalf("identity: %+v", r)
	}
	if !r.StartedAt.Equal(started) || !r.ResponseHeadersAt.Equal(final.ResponseHeadersAt) || !r.FirstTokenAt.Equal(final.FirstTokenAt) || !r.LastTokenAt.Equal(final.LastTokenAt) || !r.EndAt.Equal(end) {
		t.Fatalf("timestamps: %+v", r)
	}
	if !r.Finished || !r.Stream || !r.HasReasoning || r.Status != 200 || r.Provider != "openai" || r.Host != "api.openai.com" || r.Endpoint != "/v1/chat/completions" || r.Method != "POST" || r.Model != "gpt-4o-mini" || r.PID != 42 || r.PName != "crush" || r.StopReason != "stop" {
		t.Fatalf("fields: %+v", r)
	}
	if r.RequestBytes != 12 || r.ResponseBytes != 345 {
		t.Fatalf("bytes: %+v", r)
	}
	if r.HeadersMS == nil || *r.HeadersMS != 100 || r.TTFTMS == nil || *r.TTFTMS != 100 || r.GenerationMS == nil || *r.GenerationMS != 200 || r.TotalMS == nil || *r.TotalMS != 1500 {
		t.Fatalf("timings: %+v", r)
	}
	if r.Chunks == nil || *r.Chunks != 3 || r.InputTokens == nil || *r.InputTokens != 10 || r.OutputTokens == nil || *r.OutputTokens != 5 {
		t.Fatalf("tokens/chunks: %+v", r)
	}
	if r.OutputTokensEstimated != nil {
		t.Fatalf("estimated must stay nil: %+v", r.OutputTokensEstimated)
	}
	if r.GapP50MS == nil || *r.GapP50MS != 12.5 || r.GapP95MS == nil || *r.GapP95MS != 50 || r.GapMaxMS == nil || *r.GapMaxMS != 50 || r.OutputTPS == nil || *r.OutputTPS != 25 {
		t.Fatalf("gaps/tps: %+v", r)
	}

	pendingOnly := pending
	pendingOnly.ExchangeID = "e2"
	pendingOnly.StartedAt = started.Add(time.Second)
	if err := s.Save(pendingOnly); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListRequests(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("want 2 rows, got %d", len(all))
	}
	finished, err := s.ListRequests(Query{OnlyFinished: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || finished[0].ExchangeID != "e1" {
		t.Fatalf("OnlyFinished: %+v", finished)
	}
}

func TestAggregatesSplitStreamAndSort(t *testing.T) {
	s := openTemp(t)
	t0 := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	rows := []metrics.Record{
		{ExchangeID: "a1", StartedAt: t0, Finished: true, Provider: "openai", Model: "gpt", Stream: true, TTFTMS: ptrF(100), TotalMS: ptrF(500), OutputTPS: ptrF(10), GapP50MS: ptrF(5), GapP95MS: ptrF(10), InputTokens: ptrI64(10), OutputTokens: ptrI64(3)},
		{ExchangeID: "a2", StartedAt: t0.Add(time.Second), Finished: true, Provider: "openai", Model: "gpt", Stream: true, TTFTMS: ptrF(300), TotalMS: ptrF(700), OutputTPS: ptrF(20), GapP50MS: ptrF(15), GapP95MS: ptrF(30), InputTokens: ptrI64(5), OutputTokens: ptrI64(2)},
		{ExchangeID: "b1", StartedAt: t0.Add(2 * time.Second), Finished: true, Provider: "openai", Model: "gpt", Stream: false, TotalMS: ptrF(400)},
		{ExchangeID: "c1", StartedAt: t0.Add(3 * time.Second), Finished: true, Provider: "anthropic", Model: "sonnet", Stream: true, TTFTMS: ptrF(200), TotalMS: ptrF(600), Error: "boom"},
	}
	for _, r := range rows {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	groups, err := s.Aggregates(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 3 {
		t.Fatalf("want 3 groups, got %d: %+v", len(groups), groups)
	}
	if groups[0].Provider != "anthropic" || groups[0].Model != "sonnet" || !groups[0].Stream || groups[0].Errors != 1 {
		t.Fatalf("group0: %+v", groups[0])
	}
	if groups[1].Provider != "openai" || groups[1].Stream || groups[2].Provider != "openai" || !groups[2].Stream {
		t.Fatalf("sort order: %+v", groups)
	}
	g := groups[2]
	if g.Count != 2 || g.Errors != 0 || g.TTFTP50 == nil || *g.TTFTP50 != 100 || g.TTFTP95 == nil || *g.TTFTP95 != 300 {
		t.Fatalf("openai stream group: %+v", g)
	}
	if g.TotalP50 == nil || *g.TotalP50 != 500 || g.TotalP95 == nil || *g.TotalP95 != 700 || g.TPSP50 == nil || *g.TPSP50 != 10 {
		t.Fatalf("percentiles: %+v", g)
	}
	if g.GapP50 == nil || *g.GapP50 != 5 || g.GapP95 == nil || *g.GapP95 != 30 {
		t.Fatalf("gaps: %+v", g)
	}
	if g.InputTokens != 15 || g.OutputTokens != 5 {
		t.Fatalf("tokens: %+v", g)
	}
	if groups[1].TTFTP50 != nil || groups[1].TTFTP95 != nil || groups[1].TPSP50 != nil || groups[1].GapP50 != nil {
		t.Fatalf("non-stream streaming metrics must be nil: %+v", groups[1])
	}
}

func TestQueryFilters(t *testing.T) {
	s := openTemp(t)
	t0 := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	rows := []metrics.Record{
		{ExchangeID: "q1", StartedAt: t0, Finished: true, Provider: "openai", Model: "gpt-4o", PName: "Crush"},
		{ExchangeID: "q2", StartedAt: t0.Add(time.Hour), Finished: true, Provider: "anthropic", Model: "claude-sonnet", PName: "node"},
		{ExchangeID: "q3", StartedAt: t0.Add(2 * time.Hour), Finished: true, Provider: "openai", Model: "gpt-4o-mini", PName: "crush"},
	}
	for _, r := range rows {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	byProvider, err := s.ListRequests(Query{Provider: "OpenAI"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byProvider) != 2 || byProvider[0].ExchangeID != "q3" || byProvider[1].ExchangeID != "q1" {
		t.Fatalf("provider filter: %+v", byProvider)
	}
	byProcess, err := s.ListRequests(Query{Process: "CRUSH"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byProcess) != 2 {
		t.Fatalf("process filter: %+v", byProcess)
	}
	byFilter, err := s.ListRequests(Query{Filter: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byFilter) != 1 || byFilter[0].ExchangeID != "q2" {
		t.Fatalf("filter: %+v", byFilter)
	}
	bySince, err := s.ListRequests(Query{Since: t0.Add(90 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if len(bySince) != 1 || bySince[0].ExchangeID != "q3" {
		t.Fatalf("since: %+v", bySince)
	}
	limited, err := s.ListRequests(Query{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(limited) != 1 || limited[0].ExchangeID != "q3" {
		t.Fatalf("limit: %+v", limited)
	}
}

func TestOpsAndPrune(t *testing.T) {
	s := openTemp(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	old := now.Add(-40 * 24 * time.Hour)
	recent := now.Add(-24 * time.Hour)
	oldOp := OpEvent{Time: old, Level: "info", Probe: "tls", Code: "started", Message: "old", Count: 1}
	newOp := OpEvent{Time: recent, Level: "warn", Probe: "tls", Code: "unparsed", Message: "new", Count: 5}
	if err := s.AddOp(oldOp); err != nil {
		t.Fatal(err)
	}
	if err := s.AddOp(newOp); err != nil {
		t.Fatal(err)
	}
	ops, err := s.RecentOps(time.Time{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1 || ops[0].Code != "unparsed" || ops[0].Count != 5 || !ops[0].Time.Equal(recent) {
		t.Fatalf("recent ops limit: %+v", ops)
	}
	both, err := s.RecentOps(old.Add(-time.Second), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(both) != 2 || both[0].Code != "unparsed" || both[1].Code != "started" {
		t.Fatalf("recent ops order: %+v", both)
	}

	if err := s.Save(metrics.Record{ExchangeID: "old", StartedAt: old, Finished: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(metrics.Record{ExchangeID: "new", StartedAt: recent, Finished: true}); err != nil {
		t.Fatal(err)
	}
	deleted, err := s.Prune(now, 30)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2", deleted)
	}
	remaining, err := s.ListRequests(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0].ExchangeID != "new" {
		t.Fatalf("remaining requests: %+v", remaining)
	}
	remainingOps, err := s.RecentOps(time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(remainingOps) != 1 || remainingOps[0].Code != "unparsed" {
		t.Fatalf("remaining ops: %+v", remainingOps)
	}
}

func TestOpenReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ro.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(metrics.Record{ExchangeID: "r1", StartedAt: time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC), Finished: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	rows, err := ro.ListRequests(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ExchangeID != "r1" {
		t.Fatalf("ro rows: %+v", rows)
	}
	if err := ro.Save(metrics.Record{ExchangeID: "r2"}); err == nil {
		t.Fatal("read-only store accepted a write")
	}
}

func TestOpenReadOnlyErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	if _, err := OpenReadOnly(missing); err == nil {
		t.Fatal("OpenReadOnly missing db should fail")
	} else if !strings.Contains(err.Error(), "open read-only db") || !strings.Contains(err.Error(), "group-readable") {
		t.Fatalf("missing db error lacks guidance: %v", err)
	}
	if _, err := OpenReadOnly(t.TempDir()); err == nil {
		t.Fatal("OpenReadOnly directory should fail")
	}
}

func TestQueryModelAndAggregateFilters(t *testing.T) {
	s := openTemp(t)
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	rows := []metrics.Record{
		{ExchangeID: "f1", StartedAt: t0, Finished: true, Provider: "openai", Model: "gpt-4o", PName: "crush", TotalMS: ptrF(100)},
		{ExchangeID: "f2", StartedAt: t0.Add(time.Hour), Finished: true, Provider: "openai", Model: "gpt-4o-mini", PName: "crush", TotalMS: ptrF(200)},
		{ExchangeID: "f3", StartedAt: t0.Add(2 * time.Hour), Finished: true, Provider: "anthropic", Model: "claude", PName: "claude-code", TotalMS: ptrF(300)},
	}
	for _, r := range rows {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	byModel, err := s.ListRequests(Query{Model: "gpt-4o"})
	if err != nil || len(byModel) != 1 || byModel[0].ExchangeID != "f1" {
		t.Fatalf("model filter = %+v, %v", byModel, err)
	}
	byProcessAndProvider, err := s.ListRequests(Query{Provider: "openai", Process: "crush"})
	if err != nil || len(byProcessAndProvider) != 2 {
		t.Fatalf("provider+process filter = %+v, %v", byProcessAndProvider, err)
	}
	aggs, err := s.Aggregates(Query{Provider: "openai", Model: "gpt-4o-mini"})
	if err != nil || len(aggs) != 1 || aggs[0].Count != 1 || aggs[0].TotalP50 == nil || *aggs[0].TotalP50 != 200 {
		t.Fatalf("aggregate provider/model filter = %+v, %v", aggs, err)
	}
	recent, err := s.Aggregates(Query{Since: t0.Add(90 * time.Minute)})
	if err != nil || len(recent) != 1 || recent[0].Provider != "anthropic" {
		t.Fatalf("aggregate since filter = %+v, %v", recent, err)
	}
}
