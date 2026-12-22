package tui

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

var (
	titleStyle  = lipgloss.NewStyle().Bold(true)
	failedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	slowStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))

	brandStyle       = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39"))
	tabActiveStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color("39")).Padding(0, 1)
	tabInactiveStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Padding(0, 1)
	meterLabelStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("245"))
	meterInfoStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("39"))
	meterGoodStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("46"))
	meterWarnStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("220"))
	meterBadStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	meterEmptyStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("238"))
	dimStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	headerStyle      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("250"))
	selectedStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("45"))
	keyStyle         = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color("250"))
	detailBoxStyle   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("240")).Padding(0, 1)
	helpBoxStyle     = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("39")).Padding(1, 2)
	levelInfoStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("46"))
	levelWarnStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("220"))
	levelErrorStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
)

const (
	minTermWidth  = 80
	minTermHeight = 24
)

func (m Model) View() string {
	if m.width > 0 && m.height > 0 && (m.width < minTermWidth || m.height < minTermHeight) {
		return m.smallTerminalView()
	}
	var b strings.Builder
	b.WriteString(m.headerView())
	b.WriteString("\n")
	if m.view != ViewOverview {
		b.WriteString(m.uvMeterView())
		b.WriteString("\n")
		b.WriteString(m.uvTimelineView())
		b.WriteString("\n")
		if !m.help {
			b.WriteString(m.uvDashboardView())
			b.WriteString("\n")
		}
	}
	if m.help {
		b.WriteString(m.helpView())
	} else if !m.modeAllows(m.view) {
		b.WriteString(disabledView(fmt.Sprintf("%s view is disabled in %s mode", m.view, m.mode)))
	} else {
		switch m.view {
		case ViewOverview:
			b.WriteString(m.viewOverview())
		case ViewInference:
			b.WriteString(m.viewInference())
		case ViewRequests:
			b.WriteString(m.viewRequests())
		case ViewTraffic:
			b.WriteString(m.viewTraffic())
		case ViewCapture:
			b.WriteString(m.viewCapture())
		}
	}
	if m.err != nil {
		b.WriteString("\nerror: " + m.err.Error())
	}
	if m.filtering {
		b.WriteString("\nfilter: " + m.filterInput + "_")
	}
	b.WriteString("\n")
	b.WriteString(m.footerView())
	return b.String()
}

func disabledView(msg string) string {
	return headerStyle.Render("Disabled") + "\n" + dimStyle.Render(msg) + "\n"
}

func (m Model) smallTerminalView() string {
	msg := []string{
		"Terminal too small",
		fmt.Sprintf("need %dx%d, have %dx%d", minTermWidth, minTermHeight, m.width, m.height),
		"Resize the window, or press q / F10 to quit",
	}
	var b strings.Builder
	top := (m.height - len(msg)) / 2
	if top < 0 {
		top = 0
	}
	for i := 0; i < top; i++ {
		b.WriteString("\n")
	}
	for _, line := range msg {
		pad := (m.width - lipgloss.Width(line)) / 2
		if pad < 0 {
			pad = 0
		}
		b.WriteString(strings.Repeat(" ", pad))
		b.WriteString(brandStyle.Render(line))
		b.WriteString("\n")
	}
	return b.String()
}

func (m Model) headerView() string {
	var b strings.Builder
	b.WriteString(brandStyle.Render("aicapture"))
	b.WriteString("  ")
	tabs := []string{"1 Overview", "2 Inference", "3 Requests", "4 Traffic", "5 Capture"}
	for i, t := range tabs {
		if ViewKind(i) == m.view {
			b.WriteString(tabActiveStyle.Render(t))
		} else {
			b.WriteString(tabInactiveStyle.Render(t))
		}
		b.WriteString(" ")
	}
	b.WriteString("\n")
	b.WriteString(titleStyle.Render(m.statusBar()))
	return b.String()
}

func (m Model) statusBar() string {
	filter := m.filter
	if filter == "" {
		filter = "-"
	}
	parts := []string{
		"aicapture",
		"watch: " + m.watchAge(),
		"probes: " + m.probeStatuses(),
		m.view.String(),
		"mode:" + m.mode,
		"window " + windowLabel(m.window),
		"filter " + filter,
	}
	if m.paused {
		parts = append(parts, "paused")
	}
	return strings.Join(parts, " | ")
}

func (m Model) watchAge() string {
	var latest time.Time
	for _, op := range m.ops {
		if op.Probe == "watch" && op.Code == "heartbeat" && op.Time.After(latest) {
			latest = op.Time
		}
	}
	if latest.IsZero() {
		for _, r := range m.requests {
			if r.StartedAt.After(latest) {
				latest = r.StartedAt
			}
		}
	}
	if latest.IsZero() {
		return "-"
	}
	age := m.now.Sub(latest)
	if age < 0 {
		age = 0
	}
	return fmt.Sprintf("%ds ago", int(age/time.Second))
}

func (m Model) probeStatuses() string {
	source := m.probeOps
	if source == nil {
		source = m.ops
	}
	ops := append([]live.OpEvent(nil), source...)
	sort.SliceStable(ops, func(i, j int) bool { return ops[i].Time.After(ops[j].Time) })
	states := make(map[string]string)
	for _, op := range ops {
		if op.Probe == "" || op.Probe == "watch" {
			continue
		}
		if _, seen := states[op.Probe]; seen {
			continue
		}
		switch op.Code {
		case "probe_started":
			states[op.Probe] = "ok"
		case "probe_skipped", "probe_exited":
			states[op.Probe] = "down"
		case "binary_changed":
			states[op.Probe] = "restarted"
		}
	}
	if len(states) == 0 {
		return "-"
	}
	names := make([]string, 0, len(states))
	for name := range states {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+"="+states[name])
	}
	return strings.Join(parts, ", ")
}

type requestSummary struct {
	total, pending, errors, stream int
	avgTTFT, avgTotal, avgTPS      float64
	ttftN, totalN, tpsN            int
	inTok, outTok                  int64
}

func (m Model) collectSummary() requestSummary {
	var s requestSummary
	var ttftSum, totalSum, tpsSum float64
	for _, r := range m.requests {
		s.total++
		if !r.Finished {
			s.pending++
		}
		if r.Stream {
			s.stream++
		}
		if r.Error != "" || r.Status >= 400 {
			s.errors++
		}
		if r.TTFTMS != nil {
			ttftSum += *r.TTFTMS
			s.ttftN++
		}
		if r.TotalMS != nil {
			totalSum += *r.TotalMS
			s.totalN++
		}
		if r.OutputTPS != nil {
			tpsSum += *r.OutputTPS
			s.tpsN++
		}
		if r.InputTokens != nil {
			s.inTok += *r.InputTokens
		}
		if r.OutputTokens != nil {
			s.outTok += *r.OutputTokens
		} else if r.OutputTokensEstimated != nil {
			s.outTok += *r.OutputTokensEstimated
		}
	}
	if s.ttftN > 0 {
		s.avgTTFT = ttftSum / float64(s.ttftN)
	}
	if s.totalN > 0 {
		s.avgTotal = totalSum / float64(s.totalN)
	}
	if s.tpsN > 0 {
		s.avgTPS = tpsSum / float64(s.tpsN)
	}
	return s
}

func compactInt(v int64) string {
	abs := v
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= 1<<30:
		return fmt.Sprintf("%.1fG", float64(v)/float64(1<<30))
	case abs >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(v)/float64(1<<20))
	case abs >= 1000:
		return fmt.Sprintf("%.1fk", float64(v)/1000)
	default:
		return strconv.FormatInt(v, 10)
	}
}

func fmtAvgMS(ms float64, n int) string {
	if n == 0 {
		return "-"
	}
	if ms >= 1000 {
		return fmt.Sprintf("%.2fs", ms/1000)
	}
	if ms >= 10 {
		return fmt.Sprintf("%.0fms", ms)
	}
	return fmt.Sprintf("%.1fms", ms)
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func renderBar(frac float64, width int, fill lipgloss.Style) string {
	if width <= 0 {
		return ""
	}
	frac = clamp01(frac)
	filled := int(math.Round(frac * float64(width)))
	if frac > 0 && filled == 0 {
		filled = 1
	}
	if filled > width {
		filled = width
	}
	return fill.Render(strings.Repeat("█", filled)) + meterEmptyStyle.Render(strings.Repeat("░", width-filled))
}

func errorBarStyle(frac float64) lipgloss.Style {
	switch {
	case frac >= 0.2:
		return meterBadStyle
	case frac >= 0.05:
		return meterWarnStyle
	default:
		return meterGoodStyle
	}
}

func latencyBarStyle(ms, limit float64) lipgloss.Style {
	frac := ms / limit
	switch {
	case frac >= 0.8:
		return meterBadStyle
	case frac >= 0.4:
		return meterWarnStyle
	default:
		return meterGoodStyle
	}
}

type procSummary struct {
	name          string
	count, errors int
	inTok, outTok int64
}

func (m Model) processSummary(limit int) []procSummary {
	byName := make(map[string]*procSummary)
	for _, r := range m.requests {
		name := r.PName
		if name == "" {
			name = "-"
		}
		p := byName[name]
		if p == nil {
			p = &procSummary{name: name}
			byName[name] = p
		}
		p.count++
		if r.Error != "" || r.Status >= 400 {
			p.errors++
		}
		if r.InputTokens != nil {
			p.inTok += *r.InputTokens
		}
		if r.OutputTokens != nil {
			p.outTok += *r.OutputTokens
		} else if r.OutputTokensEstimated != nil {
			p.outTok += *r.OutputTokensEstimated
		}
	}
	out := make([]procSummary, 0, len(byName))
	for _, p := range byName {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].count != out[j].count {
			return out[i].count > out[j].count
		}
		return out[i].name < out[j].name
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func fmtAvgTPS(v float64, n int) string {
	if n == 0 {
		return "-"
	}
	return strconv.FormatFloat(v, 'f', 1, 64) + " tok/s"
}

func sparkline(vals []int) string {
	levels := []rune{'·', '▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}
	maxVal := 0
	for _, v := range vals {
		if v > maxVal {
			maxVal = v
		}
	}
	var b strings.Builder
	for _, v := range vals {
		if v <= 0 || maxVal <= 0 {
			b.WriteRune(levels[0])
			continue
		}
		level := 1 + int(float64(v)/float64(maxVal)*float64(len(levels)-2))
		if level >= len(levels) {
			level = len(levels) - 1
		}
		b.WriteRune(levels[level])
	}
	return b.String()
}

func (m Model) footerView() string {
	hints := []struct{ key, label string }{
		{"1-5", "Views"}, {"F1", "Help"}, {"F2", "Next view"}, {"F3", "Sort"}, {"F4", "Filter"},
		{"F5", "Refresh"}, {"F6", "Window"}, {"F7", "Pause"}, {"F8", "Detail"},
		{"F10", "Quit"},
	}
	parts := make([]string, 0, len(hints))
	for _, h := range hints {
		parts = append(parts, keyStyle.Render(h.key)+" "+dimStyle.Render(h.label))
	}
	return strings.Join(parts, " ")
}

func (m Model) helpView() string {
	lines := []string{
		"Keys",
		"1..5              Switch Overview / Inference / Requests / Traffic / Capture",
		"Tab / Shift+Tab   Next / previous view (F2 next)",
		"Up/Down j/k       Move selection",
		"PgUp / PgDn       Move selection 10 rows",
		"Enter / F8        Toggle request or flow detail",
		"/ / F4            Filter active view",
		"c                 Clear filter",
		"w / F6            Cycle time window",
		"s / F3            Cycle sort",
		"r / F5            Refresh now",
		"p / F7            Pause/resume",
		"? / F1            Toggle help",
		"q / F10           Quit",
	}
	return helpBoxStyle.Render(strings.Join(lines, "\n"))
}

func (m Model) visibleRange(total int) (int, int) {
	if total == 0 || m.height <= 0 {
		return 0, total
	}
	chrome := 18
	if m.showDetail {
		chrome += 6
	}
	avail := m.height - chrome
	if avail < 3 {
		avail = 3
	}
	if total <= avail {
		return 0, total
	}
	start := m.selected - avail/2
	if start < 0 {
		start = 0
	}
	if start+avail > total {
		start = total - avail
	}
	return start, start + avail
}

func fmtMSPtr(p *float64) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatFloat(*p, 'f', -1, 64) + "ms"
}

func fmtNumPtr(p *float64) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatFloat(*p, 'f', -1, 64)
}

func fmtInt64Ptr(p *int64) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatInt(*p, 10)
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("15:04:05.000")
}

func (m Model) sortedRequests() []metrics.Record {
	reqs := append([]metrics.Record(nil), m.requests...)
	sort.SliceStable(reqs, func(i, j int) bool {
		return reqs[i].StartedAt.After(reqs[j].StartedAt)
	})
	return reqs
}

func (m Model) visibleRequests() []metrics.Record {
	reqs := m.sortedRequests()
	if m.filter == "" {
		return reqs
	}
	needle := strings.ToLower(m.filter)
	out := make([]metrics.Record, 0, len(reqs))
	for _, r := range reqs {
		parts := []string{
			r.Agent, r.Provider, r.Host, r.Endpoint, r.Model, r.PName, r.Method, r.Error,
		}
		if strings.Contains(strings.ToLower(strings.Join(parts, " ")), needle) {
			out = append(out, r)
		}
	}
	return out
}

func isSlow(r metrics.Record) bool {
	if r.TTFTMS != nil && *r.TTFTMS > 2000 {
		return true
	}
	if r.TotalMS != nil && *r.TotalMS > 10000 {
		return true
	}
	return false
}

func formatLiveRow(r metrics.Record) string {
	ts := "-"
	if !r.StartedAt.IsZero() {
		ts = r.StartedAt.Local().Format("15:04:05")
	}
	prov := r.Provider
	if prov == "" {
		prov = "-"
	}
	model := r.Model
	if model == "" {
		model = "-"
	}
	pname := r.PName
	if pname == "" {
		pname = "-"
	}
	mode := "nonstream"
	if r.Stream {
		mode = "stream"
	}
	tps := "-"
	if r.OutputTPS != nil {
		tps = fmtNumPtr(r.OutputTPS) + " tok/s"
	}
	pending := ""
	if !r.Finished {
		pending = " pending"
	}
	return fmt.Sprintf("%s %s/%s %s[%d] %s %d ttft=%s tps=%s total=%s%s",
		ts, prov, model, pname, r.PID, mode, r.Status, fmtMSPtr(r.TTFTMS), tps, fmtMSPtr(r.TotalMS), pending)
}

func detailView(r metrics.Record) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Model: %s Provider: %s Endpoint: %s Status: %d\n", r.Model, r.Provider, r.Endpoint, r.Status))
	b.WriteString(fmt.Sprintf("sent=%s headers=%s first token=%s last token=%s end=%s\n",
		fmtTime(r.RequestSentAt), fmtTime(r.ResponseHeadersAt), fmtTime(r.FirstTokenAt), fmtTime(r.LastTokenAt), fmtTime(r.EndAt)))
	chunks := "-"
	if r.Chunks != nil {
		chunks = strconv.Itoa(*r.Chunks)
	}
	b.WriteString(fmt.Sprintf("gaps p50=%s p95=%s max=%s chunks=%s\n",
		fmtMSPtr(r.GapP50MS), fmtMSPtr(r.GapP95MS), fmtMSPtr(r.GapMaxMS), chunks))
	outTok := r.OutputTokens
	if outTok == nil {
		outTok = r.OutputTokensEstimated
	}
	b.WriteString(fmt.Sprintf("tokens in=%s out=%s\n", fmtInt64Ptr(r.InputTokens), fmtInt64Ptr(outTok)))
	if r.Error != "" {
		b.WriteString("error: " + r.Error + "\n")
	}
	return b.String()
}

func liveRowBar(r metrics.Record) string {
	if r.TotalMS == nil {
		return ""
	}
	return " " + renderBar(*r.TotalMS/10000, 6, latencyBarStyle(*r.TotalMS, 10000))
}

func (m Model) viewLive() string {
	reqs := m.sortedRequests()
	if len(reqs) == 0 {
		return "no requests in window\n"
	}
	var b strings.Builder
	start, end := m.visibleRange(len(reqs))
	if start > 0 || end < len(reqs) {
		b.WriteString(dimStyle.Render(fmt.Sprintf("rows %d-%d of %d", start+1, end, len(reqs))) + "\n")
	}
	b.WriteString(headerStyle.Render("Time Provider/Model Process Mode Status TTFT TPS Total") + "\n")
	for i := start; i < end; i++ {
		r := reqs[i]
		line := formatLiveRow(r) + liveRowBar(r)
		if i == m.selected {
			line = selectedStyle.Render("> ") + line
		} else {
			line = "  " + line
		}
		if r.Error != "" || r.Status >= 400 {
			line = failedStyle.Render(line)
		} else if isSlow(r) {
			line = slowStyle.Render(line)
		}
		b.WriteString(line + "\n")
	}
	if m.showDetail {
		idx := m.selected
		if idx < 0 {
			idx = 0
		}
		if idx >= len(reqs) {
			idx = len(reqs) - 1
		}
		b.WriteString("\n")
		b.WriteString(detailBoxStyle.Render(strings.TrimSuffix(detailView(reqs[idx]), "\n")))
	}
	return b.String()
}

func aggSortValue(r live.AggregateRow, field string) float64 {
	get := func(p *float64) float64 {
		if p == nil {
			return math.Inf(-1)
		}
		return *p
	}
	switch field {
	case "ttft_p95":
		return get(r.TTFTP95)
	case "total_p50":
		return get(r.TotalP50)
	case "tps_p50":
		return get(r.TPSP50)
	case "errors":
		return float64(r.Errors)
	case "count":
		return float64(r.Count)
	}
	return 0
}

func (m Model) sortedAggregates() []live.AggregateRow {
	rows := append([]live.AggregateRow(nil), m.aggregates...)
	if m.filter != "" {
		needle := strings.ToLower(m.filter)
		out := rows[:0]
		for _, row := range rows {
			hay := strings.ToLower(strings.Join([]string{row.Agent, row.Provider, row.Model}, " "))
			if strings.Contains(hay, needle) {
				out = append(out, row)
			}
		}
		rows = out
	}
	field := sortFields[m.sortField]
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		va, vb := aggSortValue(a, field), aggSortValue(b, field)
		if va != vb {
			return va > vb
		}
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		return !a.Stream && b.Stream
	})
	return rows
}

func (m Model) viewAggregate() string {
	var b strings.Builder
	b.WriteString(headerStyle.Render(fmt.Sprintf("Aggregate (sorted by %s)", sortFields[m.sortField])) + "\n")
	if len(m.aggregates) == 0 {
		b.WriteString("no requests in window\n")
		return b.String()
	}
	rows := m.sortedAggregates()
	start, end := m.visibleRange(len(rows))
	if start > 0 || end < len(rows) {
		b.WriteString(dimStyle.Render(fmt.Sprintf("rows %d-%d of %d", start+1, end, len(rows))) + "\n")
	}
	var maxTotal, maxTPS float64
	for _, g := range rows {
		if g.TotalP50 != nil && *g.TotalP50 > maxTotal {
			maxTotal = *g.TotalP50
		}
		if g.TPSP50 != nil && *g.TPSP50 > maxTPS {
			maxTPS = *g.TPSP50
		}
	}
	b.WriteString(headerStyle.Render("Provider Model Stream Count Err% TTFT p50 TTFT p95 Total p50 Total p95 TPS p50 Bars") + "\n")
	for i := start; i < end; i++ {
		g := rows[i]
		errPct := 0.0
		if g.Count > 0 {
			errPct = float64(g.Errors) / float64(g.Count) * 100
		}
		stream := "nonstream"
		if g.Stream {
			stream = "stream"
		}
		line := fmt.Sprintf("%s %s %s %d %s %s %s %s %s %s",
			g.Provider, g.Model, stream, g.Count,
			strconv.FormatFloat(errPct, 'f', 1, 64),
			fmtMSPtr(g.TTFTP50), fmtMSPtr(g.TTFTP95),
			fmtMSPtr(g.TotalP50), fmtMSPtr(g.TotalP95),
			fmtNumPtr(g.TPSP50))
		errFrac := 0.0
		if g.Count > 0 {
			errFrac = float64(g.Errors) / float64(g.Count)
		}
		line += " " + renderBar(errFrac, 6, errorBarStyle(errFrac))
		if maxTotal > 0 && g.TotalP50 != nil {
			line += " " + renderBar(*g.TotalP50/maxTotal, 8, meterWarnStyle)
		} else {
			line += " " + renderBar(0, 8, meterWarnStyle)
		}
		if maxTPS > 0 && g.TPSP50 != nil {
			line += " " + renderBar(*g.TPSP50/maxTPS, 8, meterGoodStyle)
		} else {
			line += " " + renderBar(0, 8, meterGoodStyle)
		}
		if i == m.selected {
			line = selectedStyle.Render("> ") + line
		} else {
			line = "  " + line
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func (m Model) viewOps() string {
	var b strings.Builder
	b.WriteString(headerStyle.Render("Ops") + "\n")
	if len(m.ops) == 0 {
		b.WriteString("no ops events\n")
		return b.String()
	}
	ops := append([]live.OpEvent(nil), m.ops...)
	sort.SliceStable(ops, func(i, j int) bool { return ops[i].Time.After(ops[j].Time) })
	start, end := m.visibleRange(len(ops))
	if start > 0 || end < len(ops) {
		b.WriteString(dimStyle.Render(fmt.Sprintf("rows %d-%d of %d", start+1, end, len(ops))) + "\n")
	}
	b.WriteString(headerStyle.Render("Time Level Probe Code Message") + "\n")
	for i := start; i < end; i++ {
		op := ops[i]
		ts := "-"
		if !op.Time.IsZero() {
			ts = op.Time.Local().Format("15:04:05")
		}
		levelStyle := levelInfoStyle
		switch strings.ToLower(op.Level) {
		case "warn", "warning":
			levelStyle = levelWarnStyle
		case "error", "fatal":
			levelStyle = levelErrorStyle
		}
		line := fmt.Sprintf("%s %s %s %s %s", ts, levelStyle.Render(op.Level), op.Probe, op.Code, op.Message)
		if i == m.selected {
			line = selectedStyle.Render("> ") + line
		} else {
			line = "  " + line
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func compactBytes(v int64) string {
	abs := v
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= 1<<30:
		return fmt.Sprintf("%.1fG", float64(v)/float64(1<<30))
	case abs >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(v)/float64(1<<20))
	case abs >= 1<<10:
		return fmt.Sprintf("%.1fK", float64(v)/1024)
	default:
		return fmt.Sprintf("%dB", v)
	}
}

func (m Model) visibleFlows() []live.Flow {
	flows := append([]live.Flow(nil), m.flows...)
	if m.filter != "" {
		needle := strings.ToLower(m.filter)
		out := flows[:0]
		for _, f := range flows {
			parts := []string{
				f.Host, f.RemoteAddr, f.LocalAddr, f.Agent, f.Comm, f.Cgroup,
				f.Protocol, f.HostSource, f.Classification,
			}
			parts = append(parts, f.DNSNames...)
			hay := strings.ToLower(strings.Join(parts, " "))
			if strings.Contains(hay, needle) {
				out = append(out, f)
			}
		}
		flows = out
	}
	sort.SliceStable(flows, func(i, j int) bool {
		if !flows[i].LastSeen.Equal(flows[j].LastSeen) {
			return flows[i].LastSeen.After(flows[j].LastSeen)
		}
		return flows[i].FlowID < flows[j].FlowID
	})
	return flows
}

func flowFlags(f live.Flow) string {
	var flags []string
	if f.Classification != "" {
		flags = append(flags, f.Classification)
	} else {
		flags = append(flags, "unclassified")
	}
	if f.InferenceDecoded {
		flags = append(flags, "decoded")
	}
	if len(f.DNSNames) > 0 {
		flags = append(flags, "dns")
	}
	return strings.Join(flags, ",")
}

func flowHasIssue(f live.Flow) bool {
	return f.Classification == ""
}

func flowDetailView(f live.Flow) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Flow: %s Agent: %s Protocol: %s\n", f.FlowID, f.Agent, f.Protocol))
	b.WriteString(fmt.Sprintf("Local: %s Remote: %s Host: %s (%s)\n", f.LocalAddr, f.RemoteAddr, f.Host, f.HostSource))
	if len(f.DNSNames) > 0 {
		b.WriteString("DNS: " + strings.Join(f.DNSNames, ", ") + "\n")
	}
	name := f.Comm
	if name == "" {
		name = f.Agent
	}
	b.WriteString(fmt.Sprintf("Process: %s[%d]\n", name, f.PID))
	b.WriteString(fmt.Sprintf("first seen=%s last seen=%s\n", fmtTime(f.FirstSeen), fmtTime(f.LastSeen)))
	b.WriteString(fmt.Sprintf("bytes out=%s in=%s classification=%s inference_decoded=%v\n",
		compactBytes(f.BytesOut), compactBytes(f.BytesIn), f.Classification, f.InferenceDecoded))
	return b.String()
}

func (m Model) viewAudit() string {
	flows := m.visibleFlows()
	var b strings.Builder
	b.WriteString(headerStyle.Render("External Traffic") + "\n")
	if len(flows) == 0 {
		b.WriteString("no external traffic flows in window\n")
		return b.String()
	}
	start, end := m.visibleRange(len(flows))
	if start > 0 || end < len(flows) {
		b.WriteString(dimStyle.Render(fmt.Sprintf("rows %d-%d of %d", start+1, end, len(flows))) + "\n")
	}
	b.WriteString(headerStyle.Render("Last Agent/Comm[PID] Remote Host Proto Out In Flags") + "\n")
	for i := start; i < end; i++ {
		f := flows[i]
		process := "-"
		name := f.Agent
		if name == "" {
			name = f.Comm
		}
		if name != "" && f.PID != 0 {
			process = fmt.Sprintf("%s[%d]", name, f.PID)
		} else if name != "" {
			process = name
		} else if f.PID != 0 {
			process = fmt.Sprintf("-[%d]", f.PID)
		}
		host := f.Host
		if host == "" && len(f.DNSNames) > 0 {
			host = f.DNSNames[0]
		}
		if host == "" {
			host = "-"
		}
		remote := f.RemoteAddr
		if remote == "" {
			remote = "-"
		}
		proto := f.Protocol
		if proto == "" {
			proto = "-"
		}
		line := fmt.Sprintf("%s %s %s %s %s %s %s %s",
			fmtTime(f.LastSeen), process, remote, host, proto,
			compactBytes(f.BytesOut), compactBytes(f.BytesIn), flowFlags(f))
		if i == m.selected {
			line = selectedStyle.Render("> ") + line
		} else {
			line = "  " + line
		}
		if flowHasIssue(f) {
			line = failedStyle.Render(line)
		}
		b.WriteString(line + "\n")
	}
	if m.showDetail {
		idx := m.selected
		if idx < 0 {
			idx = 0
		}
		if idx >= len(flows) {
			idx = len(flows) - 1
		}
		b.WriteString("\n")
		b.WriteString(detailBoxStyle.Render(strings.TrimSuffix(flowDetailView(flows[idx]), "\n")))
	}
	return b.String()
}
