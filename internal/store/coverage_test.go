package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aicapture/internal/metrics"
)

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
