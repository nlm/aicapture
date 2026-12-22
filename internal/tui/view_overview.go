package tui

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// overviewMillis formats a millisecond value using the shared duration
// formatter, guarding non-finite and overflowing inputs.
func overviewMillis(ms float64) string {
	if !finiteFloat(ms) || ms <= 0 {
		return formatDuration(0)
	}
	maxMillis := float64(math.MaxInt64) / float64(time.Millisecond)
	if ms >= maxMillis {
		// Cap deterministically at the largest representable duration so the
		// float-to-Duration conversion can never wrap negative.
		return formatDuration(maxDuration)
	}
	d := time.Duration(ms * float64(time.Millisecond))
	if d <= 0 {
		return formatDuration(maxDuration)
	}
	return formatDuration(d)
}

const maxDuration = time.Duration(math.MaxInt64)

func splitRenderedLines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// viewOverview renders the btop-style pulse: global meters, per-agent rows,
// activity sparklines, top providers/models, top external endpoints, and the
// capture health strip.
func (m Model) viewOverview() string {
	now := m.now
	if now.IsZero() {
		now = m.currentNow()
	}
	title := []string{headerStyle.Render("Overview")}
	meters := splitRenderedLines(m.overviewMetersView())
	type overviewSection struct {
		lines []string
		min   int
	}
	minLines := func(lines []string) int {
		if len(lines) == 0 {
			return 0
		}
		min := len(lines)
		if min > 3 {
			min = 3
		}
		return min
	}
	sections := []overviewSection{
		{lines: splitRenderedLines(m.overviewAgentsView(now))},
		{lines: splitRenderedLines(m.overviewPulseView(now))},
		{lines: splitRenderedLines(m.overviewTopProvidersView())},
		{lines: splitRenderedLines(m.overviewTopEndpointsView())},
		{lines: splitRenderedLines(m.overviewCaptureHealthView())},
	}
	for i := range sections {
		sections[i].min = minLines(sections[i].lines)
	}
	// Keep pulse graphs intact; trim table rows before graph rows.
	sections[1].min = len(sections[1].lines)
	budget := m.contentHeight()
	total := len(title) + len(meters)
	for _, sec := range sections {
		total += len(sec.lines)
	}
	// Keep all sections visible where possible, shrinking rows from the
	// lowest-priority tables first, then dropping optional sections if the
	// terminal is extremely short.
	trimOrder := []int{3, 2, 0, 1, 4} // endpoints, providers, agents, pulse, capture
	for total > budget {
		progressed := false
		for _, idx := range trimOrder {
			if len(sections[idx].lines) > sections[idx].min {
				sections[idx].lines = sections[idx].lines[:len(sections[idx].lines)-1]
				total--
				progressed = true
				break
			}
		}
		if progressed {
			continue
		}
		dropped := false
		for _, idx := range []int{3, 2, 1, 4, 0} {
			if len(sections[idx].lines) > 0 {
				total -= len(sections[idx].lines)
				sections[idx].lines = nil
				dropped = true
				break
			}
		}
		if !dropped {
			break
		}
	}
	lines := make([]string, 0, total)
	lines = append(lines, title...)
	lines = append(lines, meters...)
	for _, sec := range sections {
		lines = append(lines, sec.lines...)
	}
	for i := range lines {
		lines[i] = clipLineToWidth(lines[i], m.width)
	}
	return strings.Join(lines, "\n") + "\n"
}

func (m Model) overviewMetersView() string {
	s := m.collectSummary()
	var captured int64
	for _, f := range m.flows {
		captured += f.BytesOut + f.BytesIn
	}
	errFrac := 0.0
	if s.total > 0 {
		errFrac = float64(s.errors) / float64(s.total)
	}
	ttft := "-"
	if s.ttftN > 0 {
		ttft = overviewMillis(s.avgTTFT)
	}
	var b strings.Builder
	b.WriteString(headerStyle.Render("GLOBAL ["+windowLabel(m.window)+"]") + "\n")
	b.WriteString(fmt.Sprintf("REQ %s  ERR %s (%s)  STREAM %s  PEND %s  BYTES %s\n",
		formatCount(int64(s.total)),
		formatCount(int64(s.errors)),
		formatPercent(errFrac),
		formatCount(int64(s.stream)),
		formatCount(int64(s.pending)),
		formatBytes(captured)))
	b.WriteString(fmt.Sprintf("TOK in=%s out=%s  TTFT %s  TPS %s\n",
		formatCount(s.inTok),
		formatCount(s.outTok),
		ttft,
		formatRate(s.avgTPS)))
	return b.String()
}

func (m Model) overviewAgentsView(now time.Time) string {
	summaries := m.agentSummaries(now)
	var b strings.Builder
	b.WriteString(headerStyle.Render("AGENTS") + "\n")
	if len(summaries) == 0 {
		b.WriteString(dimStyle.Render("no agents observed in window") + "\n")
		return b.String()
	}
	b.WriteString(fmt.Sprintf("%-14s %-5s %6s %7s %10s %9s %6s %12s\n",
		"AGENT", "MATCH", "ACTIVE", "REQ/MIN", "TOK/S", "TTFT p50", "ERR%", "TRAFFIC/MIN"))
	for _, s := range summaries {
		matched := "-"
		if s.Matched {
			matched = "*"
		}
		ttft := "-"
		if s.TTFTP50 != nil {
			ttft = overviewMillis(*s.TTFTP50)
		}
		b.WriteString(fmt.Sprintf("%-14s %-5s %6s %7s %10s %9s %6s %12s\n",
			s.Name,
			matched,
			formatCount(int64(s.Active)),
			formatCount(int64(s.ReqPerMin)),
			formatRate(s.TokPerSec),
			ttft,
			formatPercent(s.ErrorPct),
			formatBytes(s.TrafficBytesPerMin)))
	}
	return b.String()
}

func (m Model) ttftBuckets(now time.Time, width int) []int {
	out := make([]int, width)
	if width <= 0 || m.window <= 0 || now.IsZero() {
		return out
	}
	start := now.Add(-m.window)
	span := now.Sub(start)
	if span <= 0 {
		return out
	}
	sums := make([]float64, width)
	counts := make([]int, width)
	for _, r := range m.requests {
		if r.TTFTMS == nil || !finiteFloat(*r.TTFTMS) || *r.TTFTMS < 0 {
			continue
		}
		if r.StartedAt.Before(start) || r.StartedAt.After(now) {
			continue
		}
		idx := int(r.StartedAt.Sub(start) * time.Duration(width) / span)
		if idx < 0 {
			idx = 0
		}
		if idx >= width {
			idx = width - 1
		}
		sums[idx] += *r.TTFTMS
		counts[idx]++
	}
	avgs := make([]float64, width)
	maxAvg := 0.0
	for i := range avgs {
		if counts[i] > 0 {
			avgs[i] = sums[i] / float64(counts[i])
			if avgs[i] > maxAvg {
				maxAvg = avgs[i]
			}
		}
	}
	if maxAvg <= 0 {
		return out
	}
	for i, v := range avgs {
		if v <= 0 {
			continue
		}
		level := int(v/maxAvg*8 + 0.5)
		if level < 1 {
			level = 1
		}
		if level > 8 {
			level = 8
		}
		out[i] = level
	}
	return out
}

func (m Model) pulseGraphWidth() int {
	if m.width <= 0 {
		return 24
	}
	width := m.width - 6
	if width < 12 {
		width = 12
	}
	return width
}

func (m Model) pulseGraphRows() int {
	switch {
	case m.height >= 34:
		return 3
	case m.height >= 28:
		return 2
	default:
		return 1
	}
}

func styleGraphRune(r rune, style lipgloss.Style) string {
	switch r {
	case ' ':
		return " "
	case '·':
		return meterEmptyStyle.Render(string(r))
	default:
		return style.Render(string(r))
	}
}

// pulseGraphLines renders a colored single-row sparkline or multi-row area plot.
func pulseGraphLines(vals []int, width, rows int, style lipgloss.Style) []string {
	if rows < 1 {
		rows = 1
	}
	if width < 1 {
		width = 1
	}
	if len(vals) < width {
		padded := make([]int, width)
		copy(padded, vals)
		vals = padded
	}
	maxVal := 0
	for _, v := range vals[:width] {
		if v > maxVal {
			maxVal = v
		}
	}
	lines := make([]string, rows)
	if rows == 1 {
		levels := []rune{'·', '▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}
		var b strings.Builder
		for i := 0; i < width; i++ {
			v := vals[i]
			if v <= 0 || maxVal <= 0 {
				b.WriteString(styleGraphRune('·', style))
				continue
			}
			level := 1 + int(float64(v)/float64(maxVal)*float64(len(levels)-2))
			if level >= len(levels) {
				level = len(levels) - 1
			}
			b.WriteString(styleGraphRune(levels[level], style))
		}
		lines[0] = b.String()
		return lines
	}
	blockLevels := []rune{' ', '▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}
	for r := 0; r < rows; r++ {
		var b strings.Builder
		for i := 0; i < width; i++ {
			v := vals[i]
			units := 0
			if v > 0 && maxVal > 0 {
				units = int(math.Round(float64(v) / float64(maxVal) * float64(rows*8)))
				if units < 1 {
					units = 1
				}
				if units > rows*8 {
					units = rows * 8
				}
			}
			level := units - (rows-1-r)*8
			if level < 0 {
				level = 0
			}
			if level > 8 {
				level = 8
			}
			if level == 0 && r == rows-1 && v <= 0 {
				b.WriteString(styleGraphRune('·', style))
				continue
			}
			b.WriteString(styleGraphRune(blockLevels[level], style))
		}
		lines[r] = b.String()
	}
	return lines
}

func (m Model) overviewPulseView(now time.Time) string {
	graphWidth := m.pulseGraphWidth()
	pulseModel := m
	if pulseModel.now.IsZero() {
		pulseModel.now = now
	}
	reqs, errs, toks := pulseModel.timelineBuckets(graphWidth)
	ttfts := pulseModel.ttftBuckets(now, graphWidth)
	var b strings.Builder
	b.WriteString(headerStyle.Render("PULSE ["+windowLabel(m.window)+"]") + "\n")
	rows := []struct {
		label string
		vals  []int
		style lipgloss.Style
	}{
		{"REQ", reqs, graphReqStyle},
		{"ERR", errs, graphErrStyle},
		{"TOK", toks, graphTokStyle},
		{"TTFT", ttfts, graphTTFTStyle},
	}
	rowsPerGraph := m.pulseGraphRows()
	for _, row := range rows {
		graphLines := pulseGraphLines(row.vals, graphWidth, rowsPerGraph, row.style)
		for i, line := range graphLines {
			label := ""
			if i == 0 {
				label = row.label
			}
			b.WriteString(fmt.Sprintf("%-5s %s\n", label, line))
		}
	}
	return b.String()
}

type overviewProviderRow struct {
	key           string
	count         int
	errors        int
	inTok, outTok int64
	ttftSum       float64
	ttftN         int
	genTokens     float64
	genSeconds    float64
}

func (m Model) overviewTopProvidersView() string {
	byKey := make(map[string]*overviewProviderRow)
	for _, r := range m.requests {
		prov := r.Provider
		if prov == "" {
			prov = "-"
		}
		modelName := r.Model
		if modelName == "" {
			modelName = "-"
		}
		key := prov + "/" + modelName
		g := byKey[key]
		if g == nil {
			g = &overviewProviderRow{key: key}
			byKey[key] = g
		}
		g.count++
		if r.Error != "" || r.Status >= 400 {
			g.errors++
		}
		if r.InputTokens != nil {
			g.inTok += *r.InputTokens
		}
		if r.OutputTokens != nil {
			g.outTok += *r.OutputTokens
		} else if r.OutputTokensEstimated != nil {
			g.outTok += *r.OutputTokensEstimated
		}
		if r.TTFTMS != nil && finiteFloat(*r.TTFTMS) && *r.TTFTMS >= 0 {
			g.ttftSum += *r.TTFTMS
			g.ttftN++
		}
		if r.Stream {
			if gen := recordGenerationSeconds(r); gen > 0 {
				g.genSeconds += gen
				if r.OutputTokens != nil {
					g.genTokens += float64(*r.OutputTokens)
				} else if r.OutputTokensEstimated != nil {
					g.genTokens += float64(*r.OutputTokensEstimated)
				}
			}
		}
	}
	rows := make([]overviewProviderRow, 0, len(byKey))
	for _, g := range byKey {
		rows = append(rows, *g)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].count != rows[j].count {
			return rows[i].count > rows[j].count
		}
		return rows[i].key < rows[j].key
	})
	if len(rows) > 5 {
		rows = rows[:5]
	}
	var b strings.Builder
	b.WriteString(headerStyle.Render("TOP PROVIDERS / MODELS") + "\n")
	if len(rows) == 0 {
		b.WriteString(dimStyle.Render("no requests in window") + "\n")
		return b.String()
	}
	b.WriteString(fmt.Sprintf("%-28s %6s %6s %10s %10s %9s\n",
		"PROVIDER/MODEL", "REQ", "ERR%", "TOK in/out", "TTFT", "TOK/S"))
	for _, g := range rows {
		errFrac := 0.0
		if g.count > 0 {
			errFrac = float64(g.errors) / float64(g.count)
		}
		ttft := "-"
		if g.ttftN > 0 {
			ttft = overviewMillis(g.ttftSum / float64(g.ttftN))
		}
		toks := "-"
		if g.inTok > 0 || g.outTok > 0 {
			toks = formatCount(g.inTok) + "/" + formatCount(g.outTok)
		}
		tps := "-"
		if g.genSeconds > 0 {
			tps = formatRate(g.genTokens / g.genSeconds)
		}
		b.WriteString(fmt.Sprintf("%-28s %6s %6s %10s %10s %9s\n",
			g.key,
			formatCount(int64(g.count)),
			formatPercent(errFrac),
			toks,
			ttft,
			tps))
	}
	return b.String()
}

type overviewEndpointRow struct {
	name  string
	flows int
	bytes int64
}

func (m Model) overviewTopEndpointsView() string {
	byName := make(map[string]*overviewEndpointRow)
	for _, f := range m.flows {
		name := f.Host
		if name == "" && len(f.DNSNames) > 0 {
			name = f.DNSNames[0]
		}
		if name == "" {
			name = f.RemoteAddr
		}
		if name == "" {
			name = "-"
		}
		g := byName[name]
		if g == nil {
			g = &overviewEndpointRow{name: name}
			byName[name] = g
		}
		g.flows++
		g.bytes += f.BytesOut + f.BytesIn
	}
	rows := make([]overviewEndpointRow, 0, len(byName))
	for _, g := range byName {
		rows = append(rows, *g)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].bytes != rows[j].bytes {
			return rows[i].bytes > rows[j].bytes
		}
		return rows[i].name < rows[j].name
	})
	if len(rows) > 5 {
		rows = rows[:5]
	}
	var b strings.Builder
	b.WriteString(headerStyle.Render("TOP EXTERNAL ENDPOINTS") + "\n")
	if len(rows) == 0 {
		b.WriteString(dimStyle.Render("no external traffic flows in window") + "\n")
		return b.String()
	}
	b.WriteString(fmt.Sprintf("%-34s %6s %10s\n", "ENDPOINT", "FLOWS", "BYTES"))
	for _, g := range rows {
		b.WriteString(fmt.Sprintf("%-34s %6s %10s\n",
			g.name,
			formatCount(int64(g.flows)),
			formatBytes(g.bytes)))
	}
	return b.String()
}

func (m Model) overviewCaptureHealthView() string {
	var b strings.Builder
	b.WriteString(headerStyle.Render("CAPTURE HEALTH") + "\n")
	if len(m.profiles) == 0 {
		b.WriteString(dimStyle.Render("Profiles: none configured") + "\n")
	} else {
		parts := make([]string, 0, len(m.profiles))
		for _, p := range m.profiles {
			name := p.Name
			if name == "" {
				name = "-"
			}
			state := "disabled"
			if p.Enabled {
				state = "enabled"
			}
			detail := fmt.Sprintf("%s %s pids=%s", name, state, formatCount(int64(len(p.MatchedPIDs))))
			if p.ProbeState != "" && !strings.EqualFold(p.ProbeState, "configured") {
				detail += " probe=" + requestSanitize(p.ProbeState)
			}
			if p.LastError != "" {
				detail += " err=" + requestSanitize(p.LastError)
			}
			parts = append(parts, detail)
		}
		b.WriteString("Profiles: " + strings.Join(parts, " | ") + "\n")
	}
	if len(m.engines) == 0 {
		b.WriteString(dimStyle.Render("Engines: none reported") + "\n")
	} else {
		parts := make([]string, 0, len(m.engines))
		for _, e := range m.engines {
			name := e.Name
			if name == "" {
				name = "-"
			}
			state := e.State
			if state == "" {
				state = "unknown"
			}
			detail := name + "=" + requestSanitize(state)
			if e.Detail != "" {
				detail += " (" + requestSanitize(e.Detail) + ")"
			}
			parts = append(parts, detail)
		}
		b.WriteString("Engines: " + strings.Join(parts, " | ") + "\n")
	}
	return b.String()
}
