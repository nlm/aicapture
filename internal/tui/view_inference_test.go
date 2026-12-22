package tui

import (
	"math"
	"strings"
	"testing"

	"aicapture/internal/live"
)

func TestInferenceViewFormatsAndSorts(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	ttft := 12.01292121
	m.aggregates = []live.AggregateRow{
		{Agent: "crush", Provider: "anthropic", Model: "claude", Stream: true, Count: 3, TTFTP50: &ttft},
		{Agent: "claude", Provider: "openai", Model: "gpt", Stream: false, Count: 10},
	}
	out := m.viewInference()
	if !strings.Contains(out, "crush") || !strings.Contains(out, "12.01ms") || !strings.Contains(out, "10") {
		t.Fatalf("inference view:\n%s", out)
	}
	if !strings.Contains(out, "Agent") || !strings.Contains(out, "claude") {
		t.Fatalf("inference view missing agent column:\n%s", out)
	}
	m.sortField = 4 // count sort field per sortFields
	out = m.viewInference()
	openai := strings.Index(out, "openai")
	anthropic := strings.Index(out, "anthropic")
	if openai < 0 || anthropic < 0 || openai > anthropic {
		t.Fatalf("expected count sort to put count=10 before count=3:\n%s", out)
	}
}

func TestInferenceViewEmptyState(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	out := m.viewInference()
	if !strings.Contains(out, "no inference requests in window") {
		t.Fatalf("empty inference view missing placeholder:\n%s", out)
	}
	if strings.Contains(out, "NaN") || strings.Contains(strings.ReplaceAll(out, "Inference", ""), "Inf") {
		t.Fatalf("empty inference view exposed bad float:\n%s", out)
	}
	m.aggregates = []live.AggregateRow{{Agent: "crush", Provider: "p", Model: "m", Count: 1}}
	m.filter = "does-not-match"
	if out := m.viewInference(); !strings.Contains(out, "no inference requests in window") {
		t.Fatalf("filtered-empty inference view missing placeholder:\n%s", out)
	}
	if m.itemCount() != 0 {
		t.Fatalf("itemCount = %d, want 0", m.itemCount())
	}
}

func TestInferenceViewHandlesExtremeMetrics(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	neg := -5.0
	huge := 1e15
	nan := math.NaN()
	inf := math.Inf(1)
	m.aggregates = []live.AggregateRow{
		{
			Agent: "crush", Provider: "p", Model: "m", Stream: true, Count: 2, Errors: 1,
			TTFTP50: &neg, TTFTP95: &huge, TotalP50: &nan, TotalP95: &inf, TPSP50: &neg,
		},
		{Agent: "claude", Provider: "p", Model: "m", Count: 0},
	}
	out := m.viewInference()
	if strings.Contains(out, "NaN") || strings.Contains(strings.ReplaceAll(out, "Inference", ""), "Inf") {
		t.Fatalf("inference view exposed bad float:\n%s", out)
	}
	for _, want := range []string{"0s", "50%", "0%"} {
		if !strings.Contains(out, want) {
			t.Fatalf("inference view missing %q:\n%s", want, out)
		}
	}
	m.selected = 1
	out = m.viewInference()
	if !strings.Contains(out, "> ") {
		t.Fatalf("selected row marker missing:\n%s", out)
	}
}
