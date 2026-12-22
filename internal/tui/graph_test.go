package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

func TestPulseGraphsUseColorsAndGrow(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	outTok := int64(50)
	var reqs []metrics.Record
	for i := 0; i < 8; i++ {
		ttft := float64(10 + i*5)
		rec := metrics.Record{
			ExchangeID:   "r" + string(rune('a'+i)),
			StartedAt:    now.Add(-time.Duration(i+1) * time.Minute),
			Finished:     true,
			TTFTMS:       &ttft,
			OutputTokens: &outTok,
		}
		if i%2 == 0 {
			rec.Error = "boom"
		}
		reqs = append(reqs, rec)
	}
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }, Since: 15 * time.Minute})
	m.requests = reqs
	m.width, m.height = 120, 24
	pulse := m.overviewPulseView(now)
	lines := strings.Split(strings.TrimRight(pulse, "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("short pulse lines = %d, want 5:\n%s", len(lines), pulse)
	}
	if w := lipgloss.Width(lines[1]); w <= 46 {
		t.Fatalf("pulse graph width = %d, want wider than old 46-col cap", w)
	}
	for name, style := range map[string]lipgloss.Style{
		"req":  graphReqStyle,
		"err":  graphErrStyle,
		"tok":  graphTokStyle,
		"ttft": graphTTFTStyle,
	} {
		if !strings.Contains(pulse, style.Render("█")) {
			t.Fatalf("pulse %s graph is not colored:\n%q", name, pulse)
		}
	}

	m.height = 40
	tall := m.overviewPulseView(now)
	if got := len(strings.Split(strings.TrimRight(tall, "\n"), "\n")); got != 13 {
		t.Fatalf("tall pulse lines = %d, want 13 (header + 4*3 rows):\n%s", got, tall)
	}
}

func TestInferenceHistogramsUseColorsAndWiderBars(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	ttftVals := []float64{5, 20, 100, 600, 2000}
	totalVals := []float64{15, 80, 300, 1500, 5000}
	for i := range ttftVals {
		ttft, total := ttftVals[i], totalVals[i]
		m.requests = append(m.requests, metrics.Record{
			ExchangeID: "r" + string(rune('a'+i)),
			Agent:      "crush", Provider: "p", Model: "m",
			StartedAt: time.Unix(1_700_000_000, 0), Finished: true,
			TTFTMS: &ttft, TotalMS: &total,
		})
	}
	m.aggregates = []live.AggregateRow{{Agent: "crush", Provider: "p", Model: "m", Count: 5}}
	raw := m.viewInference()
	for i, style := range histBucketStyles {
		if !strings.Contains(raw, style.Render("█")) {
			t.Fatalf("histogram bucket %d is not using its severity color:\n%q", i, raw)
		}
	}
	plain := stripANSI(raw)
	var ttftLine string
	for _, line := range strings.Split(plain, "\n") {
		if strings.Contains(line, "hist") && strings.HasPrefix(line, "TTFT") {
			ttftLine = line
			break
		}
	}
	if ttftLine == "" {
		t.Fatalf("missing TTFT histogram line:\n%s", plain)
	}
	if w := lipgloss.Width(ttftLine); w > 120 {
		t.Fatalf("TTFT histogram width = %d, exceeds 120", w)
	}
	bars := strings.Count(ttftLine, "█") + strings.Count(ttftLine, "░")
	if bars <= 12 {
		t.Fatalf("TTFT histogram bars = %d, want wider than old 12 cells: %q", bars, ttftLine)
	}

	narrow := inferenceHistogramLine("TTFT", ttftVals, 80)
	if w := lipgloss.Width(narrow); w > 80 {
		t.Fatalf("narrow TTFT histogram width = %d, exceeds 80: %q", w, stripANSI(narrow))
	}
	narrowPlain := stripANSI(narrow)
	narrowBars := strings.Count(narrowPlain, "█") + strings.Count(narrowPlain, "░")
	if narrowBars <= 12 {
		t.Fatalf("narrow histogram bars = %d, want wider than old 12 cells: %q", narrowBars, narrowPlain)
	}
}
