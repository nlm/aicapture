package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/live"
)

// inferenceMillis formats a millisecond aggregate value using the shared
// duration formatter, guarding nil, non-finite, negative, and overflowing
// inputs.
func inferenceMillis(p *float64) string {
	if p == nil {
		return "-"
	}
	return overviewMillis(*p)
}

func inferenceRate(p *float64) string {
	if p == nil {
		return "-"
	}
	v := *p
	if !finiteFloat(v) || v < 0 {
		return "-"
	}
	return formatRate(v)
}

func inferenceTokens(g live.AggregateRow) string {
	if g.InputTokens == 0 && g.OutputTokens == 0 {
		return "-"
	}
	return formatCount(g.InputTokens) + "/" + formatCount(g.OutputTokens)
}

func inferenceErrorFrac(g live.AggregateRow) float64 {
	if g.Count <= 0 {
		return 0
	}
	return float64(g.Errors) / float64(g.Count)
}

func inferenceDetailView(g live.AggregateRow) string {
	agent := g.Agent
	if agent == "" {
		agent = "-"
	}
	provider := g.Provider
	if provider == "" {
		provider = "-"
	}
	model := g.Model
	if model == "" {
		model = "-"
	}
	stream := "nonstream"
	if g.Stream {
		stream = "stream"
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Agent: %s Provider: %s Model: %s Stream: %s\n", agent, provider, model, stream))
	b.WriteString(fmt.Sprintf("Count: %s Errors: %s (%s)\n",
		formatCount(g.Count), formatCount(g.Errors), formatPercent(inferenceErrorFrac(g))))
	b.WriteString(fmt.Sprintf("TTFT p50=%s p95=%s Total p50=%s p95=%s TPS p50=%s\n",
		inferenceMillis(g.TTFTP50), inferenceMillis(g.TTFTP95),
		inferenceMillis(g.TotalP50), inferenceMillis(g.TotalP95),
		inferenceRate(g.TPSP50)))
	b.WriteString(fmt.Sprintf("Tokens in=%s out=%s\n", formatCount(g.InputTokens), formatCount(g.OutputTokens)))
	return b.String()
}

// viewInference renders the rebuilt inference analytics view: aggregate rows
// per agent/provider/model with shared compact formatting, sorting by the
// active sort field, selection, and optional detail.
func (m Model) viewInference() string {
	var b strings.Builder
	b.WriteString(headerStyle.Render(fmt.Sprintf("Inference (sorted by %s)", sortFields[m.sortField])) + "\n")
	rows := m.sortedAggregates()
	if len(rows) == 0 {
		b.WriteString(dimStyle.Render("no inference requests in window") + "\n")
		return b.String()
	}
	start, end := m.visibleRange(len(rows))
	if start > 0 || end < len(rows) {
		b.WriteString(dimStyle.Render(fmt.Sprintf("rows %d-%d of %d", start+1, end, len(rows))) + "\n")
	}
	var maxTotal, maxTPS float64
	for _, g := range rows {
		if g.TotalP50 != nil && finiteFloat(*g.TotalP50) && *g.TotalP50 > maxTotal {
			maxTotal = *g.TotalP50
		}
		if g.TPSP50 != nil && finiteFloat(*g.TPSP50) && *g.TPSP50 > maxTPS {
			maxTPS = *g.TPSP50
		}
	}
	header := "Agent Provider Model Stream Count Err% TTFT p50 TTFT p95 Total p50 Total p95 TPS p50 Tokens in/out Bars"
	if m.width > 2 {
		header = truncateRequestCell(header, m.width-2)
	}
	b.WriteString(headerStyle.Render(header) + "\n")
	for i := start; i < end; i++ {
		g := rows[i]
		errFrac := inferenceErrorFrac(g)
		stream := "nonstream"
		if g.Stream {
			stream = "stream"
		}
		agent := g.Agent
		if agent == "" {
			agent = "-"
		}
		provider := g.Provider
		if provider == "" {
			provider = "-"
		}
		model := g.Model
		if model == "" {
			model = "-"
		}
		line := fmt.Sprintf("%s %s %s %s %s %s %s %s %s %s %s %s",
			agent, provider, model, stream,
			formatCount(g.Count),
			formatPercent(errFrac),
			inferenceMillis(g.TTFTP50), inferenceMillis(g.TTFTP95),
			inferenceMillis(g.TotalP50), inferenceMillis(g.TotalP95),
			inferenceRate(g.TPSP50),
			inferenceTokens(g))
		bars := " " + renderBar(errFrac, 6, errorBarStyle(errFrac))
		if maxTotal > 0 && g.TotalP50 != nil && finiteFloat(*g.TotalP50) && *g.TotalP50 > 0 {
			bars += " " + renderBar(*g.TotalP50/maxTotal, 8, meterWarnStyle)
		} else {
			bars += " " + renderBar(0, 8, meterWarnStyle)
		}
		if maxTPS > 0 && g.TPSP50 != nil && finiteFloat(*g.TPSP50) && *g.TPSP50 > 0 {
			bars += " " + renderBar(*g.TPSP50/maxTPS, 8, meterGoodStyle)
		} else {
			bars += " " + renderBar(0, 8, meterGoodStyle)
		}
		if m.width > 0 && lipgloss.Width(line)+lipgloss.Width(bars)+2 > m.width {
			line = truncateRequestCell(line, m.width-2)
		} else {
			line += bars
		}
		if i == m.selected {
			line = selectedStyle.Render("> ") + line
		} else {
			line = "  " + line
		}
		b.WriteString(line + "\n")
	}
	if m.showDetail {
		idx := m.selected
		if idx < 0 {
			idx = 0
		}
		if idx >= len(rows) {
			idx = len(rows) - 1
		}
		b.WriteString("\n")
		detail := strings.TrimSuffix(inferenceDetailView(rows[idx]), "\n")
		if w := m.width - 4; w > 0 {
			detail = clipDetailLines(detail, w)
		}
		b.WriteString(detailBoxStyle.Render(detail))
	}
	return b.String()
}
