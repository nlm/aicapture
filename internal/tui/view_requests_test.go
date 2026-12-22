package tui

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/metrics"
)

func TestRequestsViewDetailAndFormatting(t *testing.T) {
	ttft, total, gap := 240.5, 1500.0, 12.0129
	chunks := 40
	in, outTok := int64(120), int64(80)
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	m.requests = []metrics.Record{{
		ExchangeID: "e1", Agent: "crush", Provider: "anthropic", Model: "claude", PName: "crush", PID: 42,
		Endpoint: "/v1/messages", Stream: true, Status: 200, Finished: true,
		StartedAt: time.Now().Add(-time.Second), TTFTMS: &ttft, TotalMS: &total, GapP50MS: &gap,
		Chunks: &chunks, InputTokens: &in, OutputTokens: &outTok,
	}}
	out := m.viewRequests()
	if !strings.Contains(out, "crush") || !strings.Contains(out, "claude") || !strings.Contains(out, "240.5ms") {
		t.Fatalf("requests view:\n%s", out)
	}
	m.showDetail = true
	out = m.viewRequests()
	for _, want := range []string{"/v1/messages", "12.01ms", "1.5s", "80"} {
		if !strings.Contains(out, want) {
			t.Fatalf("detail missing %q:\n%s", want, out)
		}
	}
}

func TestRequestsViewEmptyFilterAndOrder(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	out := m.viewRequests()
	if !strings.Contains(out, "no requests in window") {
		t.Fatalf("empty requests view missing placeholder:\n%s", out)
	}
	now := time.Now()
	m.requests = []metrics.Record{
		{Agent: "older-agent", Provider: "p", Model: "old", StartedAt: now.Add(-2 * time.Minute)},
		{Agent: "crush", Provider: "anthropic", Model: "claude", StartedAt: now.Add(-time.Minute)},
	}
	out = m.viewRequests()
	if strings.Index(out, "claude") > strings.Index(out, "old") {
		t.Fatalf("requests not newest first:\n%s", out)
	}
	if !strings.Contains(out, "older-agent") {
		t.Fatalf("requests missing second row:\n%s", out)
	}
	m.filter = "CLAUDE"
	out = m.viewRequests()
	if strings.Contains(out, "older-agent") || !strings.Contains(out, "crush") {
		t.Fatalf("case-insensitive filter failed:\n%s", out)
	}
	m.filter = "does-not-match"
	out = m.viewRequests()
	if !strings.Contains(out, "no requests in window") {
		t.Fatalf("filtered-empty requests view missing placeholder:\n%s", out)
	}
	if m.itemCount() != 0 {
		t.Fatalf("itemCount = %d, want 0", m.itemCount())
	}
	m.showDetail = true
	if out := m.viewRequests(); !strings.Contains(out, "no requests in window") {
		t.Fatalf("empty detail view missing placeholder:\n%s", out)
	}
}

func TestRequestsViewNarrowTruncation(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 80, 30
	m.requests = []metrics.Record{{
		Agent: "verylongagentname", Provider: "verylongprovider", Model: "verylongmodelname",
		PName: "verylongcomm", PID: 123456, Endpoint: "/a/very/long/endpoint/path",
		Stream: true, Finished: true, Status: 200, Error: "a very long error message that must not overflow",
		StartedAt: time.Now(),
	}}
	out := m.viewRequests()
	if strings.Contains(out, "verylongagentname") || strings.Contains(out, "verylongmodelname") {
		t.Fatalf("long cells were not truncated:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if w := lipgloss.Width(line); w > 80 {
			t.Fatalf("line width %d exceeds 80: %q", w, line)
		}
	}
}

func TestRequestsViewExtremeMetricsEstimatedAndSelection(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	nan := math.NaN()
	inf := math.Inf(1)
	neg := -5.0
	huge := 1e18
	est := int64(37)
	m.requests = []metrics.Record{
		{
			Agent: "crush", Provider: "p", Model: "m", PName: "crush", PID: 1,
			Endpoint: "/v1/chat", Stream: true, Finished: false, Status: 0,
			StartedAt: time.Now(), HeadersMS: &nan, TTFTMS: &inf, GenerationMS: &neg, TotalMS: &huge,
			GapP50MS: &nan, GapP95MS: &neg, GapMaxMS: &inf, OutputTokensEstimated: &est,
		},
		{
			Agent: "claude", Provider: "p", Model: "m2", PName: "claude", PID: 2,
			Endpoint: "/v1/messages", Stream: false, Finished: true, Status: 500,
			StartedAt: time.Now().Add(-time.Minute), Error: "upstream exploded",
		},
	}
	out := m.viewRequests()
	if strings.Contains(out, "NaN") || strings.Contains(out, "Inf") {
		t.Fatalf("requests view exposed bad float:\n%s", out)
	}
	if !strings.Contains(out, "pending") || !strings.Contains(out, "!") {
		t.Fatalf("pending/error markers missing:\n%s", out)
	}
	m.showDetail = true
	m.selected = 99 // out of range: must clamp coherently to first row
	out = m.viewRequests()
	if !strings.Contains(out, "endpoint=/v1/chat") || !strings.Contains(out, "estimated") || !strings.Contains(out, "pending") {
		t.Fatalf("detail missing estimated/pending/identity fields:\n%s", out)
	}
	if strings.Contains(out, "NaN") || strings.Contains(out, "Inf") {
		t.Fatalf("detail exposed bad float:\n%s", out)
	}
	if !strings.Contains(out, "> ") {
		t.Fatalf("clamped selection marker missing:\n%s", out)
	}
}
