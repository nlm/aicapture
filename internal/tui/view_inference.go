package tui

import (
	"fmt"
	"strings"
	"time"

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

const inferenceColumnCount = 12

// inferenceColumnWidths allocates fixed cell widths for the inference table.
// Numeric columns (Count/Err%/TTFT/Total/TPS/Tokens) keep their full values at
// 80-100 columns while Agent/Provider/Model shrink and truncate as needed.
func inferenceColumnWidths(width int) [inferenceColumnCount]int {
	if width <= 0 {
		width = 120
	}
	const prefix, separators = 2, inferenceColumnCount - 1
	usable := width - prefix - separators
	if usable < inferenceColumnCount {
		usable = inferenceColumnCount
	}
	// S, Count, Err%, TTFT50, TTFT95, Tot50, Tot95, TPS50, Tokens
	fixedSum := 1 + 5 + 5 + 7 + 7 + 7 + 7 + 11 + 9
	names := usable - fixedSum
	if names < 3 {
		names = 3
	}
	var agent, provider, model int
	if names >= 20 {
		extra := names - 20
		agent = 5 + extra/3
		provider = 9 + extra/3
		model = names - agent - provider
		if agent > 16 {
			model += agent - 16
			agent = 16
		}
		if provider > 16 {
			model += provider - 16
			provider = 16
		}
	} else {
		agent = names * 5 / 20
		provider = names * 9 / 20
		if agent < 1 {
			agent = 1
		}
		if provider < 1 {
			provider = 1
		}
		model = names - agent - provider
		if model < 1 {
			model = 1
		}
	}
	return [inferenceColumnCount]int{
		agent, provider, model, // Agent, Provider, Model
		1, 5, 5, // S, Count, Err%
		7, 7, // TTFT p50, TTFT p95
		7, 7, // Total p50, Total p95
		11, // TPS p50
		9,  // Tokens in/out
	}
}

func inferencePadCell(s string, width int) string {
	s = truncateRequestCell(s, width)
	if w := lipgloss.Width(s); w < width {
		return s + strings.Repeat(" ", width-w)
	}
	return s
}

func joinInferenceCells(cells []string, widths [inferenceColumnCount]int) string {
	var b strings.Builder
	for i, c := range cells {
		if i > 0 {
			b.WriteByte(' ')
		}
		if i < len(widths) {
			b.WriteString(inferencePadCell(c, widths[i]))
		} else {
			b.WriteString(c)
		}
	}
	return strings.TrimRight(b.String(), " ")
}

func (m Model) inferenceLatencyValues() ([]float64, []float64) {
	needle := strings.ToLower(m.filter)
	var ttft, total []float64
	for _, r := range m.requests {
		if needle != "" {
			hay := strings.ToLower(strings.Join([]string{r.Agent, r.Provider, r.Model}, " "))
			if !strings.Contains(hay, needle) {
				continue
			}
		}
		if r.TTFTMS != nil && finiteFloat(*r.TTFTMS) && *r.TTFTMS >= 0 {
			ttft = append(ttft, *r.TTFTMS)
		}
		if r.TotalMS != nil && finiteFloat(*r.TotalMS) && *r.TotalMS >= 0 {
			total = append(total, *r.TotalMS)
		}
	}
	return ttft, total
}

// inferenceHistogramLine renders a compact one-line latency histogram using
// shared duration labels and bar rendering.
func inferenceHistogramLine(label string, vals []float64, width int) string {
	type bucket struct {
		hi    float64
		label string
	}
	buckets := []bucket{
		{50, "<" + formatDuration(50*time.Millisecond)},
		{250, formatDuration(50*time.Millisecond) + "-" + formatDuration(250*time.Millisecond)},
		{1000, formatDuration(250*time.Millisecond) + "-" + formatDuration(time.Second)},
		{0, "1s+"},
	}
	counts := make([]int, len(buckets))
	for _, v := range vals {
		idx := len(buckets) - 1
		for i := 0; i < len(buckets)-1; i++ {
			if v < buckets[i].hi {
				idx = i
				break
			}
		}
		counts[idx]++
	}
	maxCount := 0
	for _, c := range counts {
		if c > maxCount {
			maxCount = c
		}
	}
	prefix := fmt.Sprintf("%-5s hist ", label)
	countLabels := make([]string, len(buckets))
	fixed := lipgloss.Width(prefix)
	for i, bucket := range buckets {
		countLabels[i] = formatCount(int64(counts[i]))
		if i > 0 {
			fixed += 3
		}
		fixed += lipgloss.Width(bucket.label) + 2 + lipgloss.Width(countLabels[i])
	}
	barWidth := 8
	if width > 0 {
		barWidth = (width - fixed) / len(buckets)
		if barWidth > 12 {
			barWidth = 12
		}
		if barWidth < 2 {
			barWidth = 2
		}
	}
	var b strings.Builder
	b.WriteString(prefix)
	for i, bucket := range buckets {
		if i > 0 {
			b.WriteString(" | ")
		}
		frac := 0.0
		if maxCount > 0 {
			frac = float64(counts[i]) / float64(maxCount)
		}
		barStyle := meterInfoStyle
		if i < len(histBucketStyles) {
			barStyle = histBucketStyles[i]
		}
		b.WriteString(bucket.label)
		b.WriteByte(' ')
		b.WriteString(renderBar(frac, barWidth, barStyle))
		b.WriteByte(' ')
		b.WriteString(countLabels[i])
	}
	line := b.String()
	if width > 0 {
		line = clipLineToWidth(line, width)
	}
	return line
}

// viewInference renders the rebuilt inference analytics view: aggregate rows
// per agent/provider/model with shared compact formatting, sorting by the
// active sort field, selection, and TTFT/total latency histograms. Top
// provider/model and endpoint panels live on the Overview view.
func (m Model) viewInference() string {
	rows := m.sortedAggregates()
	title := headerStyle.Render(fmt.Sprintf("Inference (sorted by %s)", sortFields[m.sortField]))
	if len(rows) == 0 {
		return title + "\n" + dimStyle.Render("no inference requests in window") + "\n"
	}
	width := m.width
	if width <= 0 {
		width = 120
	}
	showBars := width >= 120
	tableWidth := width
	const barsWidth = 1 + 6 + 1 + 8 + 1 + 8 // leading space plus three bars
	if showBars {
		tableWidth = width - barsWidth - 1
	}
	widths := inferenceColumnWidths(tableWidth)
	ttftVals, totalVals := m.inferenceLatencyValues()
	histLines := []string{
		inferenceHistogramLine("TTFT", ttftVals, width),
		inferenceHistogramLine("Total", totalVals, width),
	}

	budget := m.contentHeight()
	fixed := 2 + len(histLines) // title + column header + histograms
	avail := budget - fixed
	if avail < 1 {
		avail = 1
	}
	start, end := m.visibleRangeFor(len(rows), avail)
	rangeLine := start > 0 || end < len(rows)
	if rangeLine && avail > 1 {
		avail--
		start, end = m.visibleRangeFor(len(rows), avail)
	}
	if rangeLine && avail <= 1 {
		rangeLine = false
	}

	headerCells := []string{"Agent", "Provider", "Model", "S", "Count", "Err%", "TTFT50", "TTFT95", "Total50", "Total95", "TPS50", "Tokens"}
	var lines []string
	lines = append(lines, title)
	if rangeLine {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("rows %d-%d of %d", start+1, end, len(rows))))
	}
	lines = append(lines, "  "+headerStyle.Render(joinInferenceCells(headerCells, widths)))

	var maxTotal, maxTPS float64
	for _, g := range rows {
		if g.TotalP50 != nil && finiteFloat(*g.TotalP50) && *g.TotalP50 > maxTotal {
			maxTotal = *g.TotalP50
		}
		if g.TPSP50 != nil && finiteFloat(*g.TPSP50) && *g.TPSP50 > maxTPS {
			maxTPS = *g.TPSP50
		}
	}
	for i := start; i < end; i++ {
		g := rows[i]
		errFrac := inferenceErrorFrac(g)
		stream := "-"
		if g.Stream {
			stream = "S"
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
		cells := []string{
			agent, provider, model, stream,
			formatCount(g.Count),
			formatPercent(errFrac),
			inferenceMillis(g.TTFTP50), inferenceMillis(g.TTFTP95),
			inferenceMillis(g.TotalP50), inferenceMillis(g.TotalP95),
			inferenceRate(g.TPSP50),
			inferenceTokens(g),
		}
		line := joinInferenceCells(cells, widths)
		if showBars {
			bars := renderBar(errFrac, 6, errorBarStyle(errFrac))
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
			line += " " + bars
		}
		if i == m.selected {
			line = selectedStyle.Render("> ") + line
		} else {
			line = "  " + line
		}
		lines = append(lines, line)
	}
	lines = append(lines, histLines...)
	for i := range lines {
		lines[i] = clipLineToWidth(lines[i], width)
	}
	return strings.Join(lines, "\n") + "\n"
}
