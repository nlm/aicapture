package tui

import (
	"math"
	"strings"
	"testing"
	"time"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

func TestOverviewShowsAgentMetricsAndTopEndpoints(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	ttft := 12.01292121
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }, Since: 15 * time.Minute})
	m.width, m.height = 120, 40
	m.requests = []metrics.Record{
		{ExchangeID: "a", Agent: "crush", Provider: "anthropic", Model: "claude", StartedAt: now.Add(-10 * time.Second), Finished: true, TTFTMS: &ttft, Error: ""},
		{ExchangeID: "b", Agent: "crush", Provider: "anthropic", Model: "claude", StartedAt: now.Add(-5 * time.Second), Finished: false},
	}
	m.flows = []live.Flow{{FlowID: "f", Agent: "crush", Host: "api.anthropic.com", LastSeen: now.Add(-time.Second), BytesIn: 2048}}
	out := m.viewOverview()
	for _, want := range []string{"crush", "anthropic", "api.anthropic.com", "12.01ms", "2KiB"} {
		if !strings.Contains(out, want) {
			t.Fatalf("overview missing %q:\n%s", want, out)
		}
	}
}

func TestAgentSummariesMetrics(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	ttftA := 12.01292121
	ttftB := 20.0
	outTok := int64(100)
	genMS := 2000.0
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }, Since: 15 * time.Minute})
	m.profiles = []live.ProfileStatus{{Name: "crush", Enabled: true, MatchedPIDs: []int{10}}}
	m.requests = []metrics.Record{
		{ExchangeID: "a", Agent: "crush", StartedAt: now.Add(-10 * time.Second), Finished: true, Stream: true, TTFTMS: &ttftA, OutputTokens: &outTok, GenerationMS: &genMS},
		{ExchangeID: "b", Agent: "crush", StartedAt: now.Add(-20 * time.Second), Finished: true, Stream: true, TTFTMS: &ttftB, OutputTokens: &outTok, GenerationMS: &genMS, Error: "boom"},
		{ExchangeID: "c", Agent: "crush", StartedAt: now.Add(-5 * time.Second), Finished: false},
		{ExchangeID: "d", Agent: "crush", StartedAt: now.Add(-2 * time.Minute), Finished: true},
		{ExchangeID: "e", Agent: "claude", StartedAt: now.Add(-10 * time.Second), Finished: true},
	}
	m.flows = []live.Flow{
		{FlowID: "f1", Agent: "crush", LastSeen: now.Add(-time.Second), BytesIn: 2048, BytesOut: 1024},
		{FlowID: "f2", Agent: "crush", LastSeen: now.Add(-2 * time.Minute), BytesIn: 9999},
	}
	summaries := m.agentSummaries(now)
	byName := make(map[string]agentSummary, len(summaries))
	for _, s := range summaries {
		byName[s.Name] = s
	}
	crush, ok := byName["crush"]
	if !ok {
		t.Fatalf("summaries missing crush: %+v", summaries)
	}
	if !crush.Matched {
		t.Fatal("crush should be matched to its enabled profile")
	}
	if crush.Active != 1 {
		t.Fatalf("active = %d, want 1", crush.Active)
	}
	if crush.ReqPerMin != 2 {
		// a and b finished within the last minute; d is outside it.
		t.Fatalf("req/min = %d, want 2", crush.ReqPerMin)
	}
	if crush.TokPerSec != 50 {
		t.Fatalf("tok/s = %v, want 50", crush.TokPerSec)
	}
	if crush.TTFTP50 == nil {
		t.Fatal("p50 TTFT is nil")
	} else if want := metrics.Percentile([]float64{ttftA, ttftB}, 50); math.Abs(*crush.TTFTP50-want) > 1e-9 {
		t.Fatalf("p50 TTFT = %v, want nearest-rank %v", *crush.TTFTP50, want)
	}
	if math.Abs(crush.ErrorPct-1.0/3.0) > 1e-9 {
		t.Fatalf("error pct = %v, want 1/3", crush.ErrorPct)
	}
	if crush.TrafficBytesPerMin != 3072 {
		t.Fatalf("traffic bytes/min = %d, want 3072", crush.TrafficBytesPerMin)
	}
	claude, ok := byName["claude"]
	if !ok {
		t.Fatalf("summaries missing claude: %+v", summaries)
	}
	if claude.Matched {
		t.Fatal("claude has no profile and must not be matched")
	}
}

func TestOverviewShowsCaptureHealthAndEmptyState(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }, Since: 15 * time.Minute})
	m.width, m.height = 80, 24
	empty := m.viewOverview()
	if strings.TrimSpace(empty) == "" {
		t.Fatal("empty overview rendered blank")
	}
	if strings.Contains(empty, "NaN") {
		t.Fatalf("empty overview contains NaN:\n%s", empty)
	}
	m.profiles = []live.ProfileStatus{{
		Name: "crush", Enabled: true, MatchedPIDs: []int{10, 11}, ProbeState: "running",
	}}
	m.engines = []live.EngineStatus{
		{Name: "flow", State: "ok"},
		{Name: "tls", State: "error", Detail: "missing symbols"},
	}
	out := m.viewOverview()
	for _, want := range []string{"crush", "running", "flow", "ok", "tls", "error", "missing symbols"} {
		if !strings.Contains(out, want) {
			t.Fatalf("overview missing capture health %q:\n%s", want, out)
		}
	}
}

func TestOverviewHandlesNilAndExtremeMetrics(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }, Since: 15 * time.Minute})
	m.width, m.height = 120, 40
	neg := -5.0
	huge := 1e15
	m.requests = []metrics.Record{
		{
			ExchangeID: "a", Agent: "crush", Provider: "anthropic", Model: "claude",
			StartedAt: now.Add(-time.Second), Finished: true, Stream: true,
			TTFTMS: &neg, GenerationMS: &huge,
		},
		{
			ExchangeID: "b", Agent: "crush", Provider: "anthropic", Model: "claude",
			StartedAt: now.Add(-time.Second), Finished: false,
		},
	}
	out := m.viewOverview()
	if strings.Contains(out, "NaN") || strings.Contains(out, "Inf") {
		t.Fatalf("overview exposed bad float:\n%s", out)
	}
}
