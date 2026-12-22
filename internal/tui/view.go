package tui

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

var (
	failedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	slowStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))

	brandStyle       = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39"))
	tabActiveStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color("39"))
	tabInactiveStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	meterInfoStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("39"))
	meterGoodStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("46"))
	meterWarnStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("220"))
	meterBadStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	meterEmptyStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("238"))
	pausedStyle      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("220"))
	dimStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	headerStyle      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("250"))
	selectedStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("45"))
	hintStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("250"))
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

var viewPresets = []string{"1 Overview", "2 Inference", "3 Requests", "4 Traffic", "5 Capture"}

func (m Model) View() string {
	if m.tooSmall() {
		return m.smallTerminalView()
	}
	var b strings.Builder
	b.WriteString(m.topBarView())
	b.WriteString("\n")
	b.WriteString(m.statusStripView())
	b.WriteString("\n")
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

// tooSmall reports whether the terminal is below the 80x24 minimum. A terminal
// whose size has not yet been reported (width or height zero) is not guarded.
func (m Model) tooSmall() bool {
	return m.width > 0 && m.height > 0 &&
		(m.width < minTermWidth || m.height < minTermHeight)
}

func disabledView(msg string) string {
	return headerStyle.Render("Disabled") + "\n" + dimStyle.Render(msg) + "\n"
}

func (m Model) smallTerminalView() string {
	msg := []string{
		"Terminal too small",
		fmt.Sprintf("need %dx%d, have %dx%d", minTermWidth, minTermHeight, m.width, m.height),
		"Resize the window, or press q / F10 / Ctrl+C to quit",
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

func (m Model) clockLabel() string {
	now := m.now
	if now.IsZero() {
		now = m.currentNow()
	}
	return now.Local().Format("15:04:05")
}

// modeFromEngines infers a mode badge from reported engine statuses when the
// model has no explicit mode set (for example a directly constructed Model).
func (m Model) modeFromEngines() string {
	if len(m.engines) == 0 {
		return "all"
	}
	hasFlow, hasInference := false, false
	for _, e := range m.engines {
		if strings.EqualFold(strings.TrimSpace(e.Name), "flow") {
			hasFlow = true
		} else {
			hasInference = true
		}
	}
	switch {
	case hasFlow && hasInference:
		return "all"
	case hasFlow:
		return "traffic"
	case hasInference:
		return "inference"
	default:
		return "all"
	}
}

func (m Model) modeBadge() string {
	mode := m.mode
	if mode == "" {
		mode = m.modeFromEngines()
	}
	return "mode:" + normalizeMode(mode)
}

func (m Model) topBarView() string {
	leftParts := make([]string, 0, len(viewPresets)+1)
	leftParts = append(leftParts, brandStyle.Render("aicapture"))
	for i, label := range viewPresets {
		if ViewKind(i) == m.view {
			leftParts = append(leftParts, tabActiveStyle.Render(label))
		} else {
			leftParts = append(leftParts, tabInactiveStyle.Render(label))
		}
	}
	left := strings.Join(leftParts, " ")

	clock := m.clockLabel()
	badge := meterInfoStyle.Render(m.modeBadge())
	rightParts := []string{clock, badge}
	if m.paused {
		rightParts = append(rightParts, pausedStyle.Render("paused"))
	}
	right := strings.Join(rightParts, "  ")

	if m.width <= 0 {
		return left + "  " + right
	}
	lw, rw := lipgloss.Width(left), lipgloss.Width(right)
	if lw+1+rw <= m.width {
		return left + strings.Repeat(" ", m.width-lw-rw) + right
	}
	// Narrow terminals collapse the clock and badges onto a second line
	// rather than dropping them.
	if lw <= m.width && rw <= m.width {
		pad := m.width - rw
		if pad < 0 {
			pad = 0
		}
		return left + "\n" + strings.Repeat(" ", pad) + right
	}
	if lw <= m.width {
		return left
	}
	return truncateRequestCell(stripANSI(left), m.width)
}

func (m Model) statusStripView() string {
	filter := m.filter
	if filter == "" {
		filter = "-"
	}
	rest := strings.Join([]string{
		"engines: " + m.engineHealthStrip(),
		"watch: " + m.watchAge(),
		"window " + windowLabel(m.window),
		"filter " + filter,
	}, "  ")
	profiles := m.profileStrip()
	full := profiles + "  " + rest
	if m.width <= 0 || lipgloss.Width(full) <= m.width {
		return headerStyle.Render(full)
	}
	// Collapse to two compact strips on narrow terminals instead of dropping
	// engine or window information.
	return headerStyle.Render(truncateRequestCell(profiles, m.width)) + "\n" +
		headerStyle.Render(truncateRequestCell(rest, m.width))
}

func (m Model) profileStrip() string {
	if len(m.profiles) == 0 {
		return "profiles: -"
	}
	parts := make([]string, 0, len(m.profiles))
	for _, p := range m.profiles {
		if !p.Enabled {
			continue
		}
		name := p.Name
		if name == "" {
			name = "-"
		}
		mark := "-"
		if len(p.MatchedPIDs) > 0 {
			mark = "*"
		}
		token := name + mark
		if p.ProbeState != "" {
			token += ":" + requestSanitize(p.ProbeState)
		}
		parts = append(parts, token)
	}
	if len(parts) == 0 {
		return "profiles: -"
	}
	return "profiles: " + strings.Join(parts, " ")
}

func (m Model) engineHealthStrip() string {
	if len(m.engines) == 0 {
		return m.probeStatuses()
	}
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
		parts = append(parts, name+"="+requestSanitize(state))
	}
	return strings.Join(parts, " ")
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
		{"1-5", "views"}, {"tab", "next"}, {"?", "help"}, {"q", "quit"},
	}
	switch m.view {
	case ViewOverview:
		hints = append(hints, struct{ key, label string }{"w", "window"}, struct{ key, label string }{"p", "pause"}, struct{ key, label string }{"r", "refresh"})
	case ViewInference:
		hints = append(hints,
			struct{ key, label string }{"enter", "detail"},
			struct{ key, label string }{"s", "sort"},
			struct{ key, label string }{"/", "filter"},
			struct{ key, label string }{"w", "window"},
			struct{ key, label string }{"p", "pause"},
		)
	case ViewRequests:
		hints = append(hints,
			struct{ key, label string }{"enter", "detail"},
			struct{ key, label string }{"/", "filter"},
			struct{ key, label string }{"c", "clear"},
			struct{ key, label string }{"w", "window"},
			struct{ key, label string }{"p", "pause"},
		)
	case ViewTraffic:
		hints = append(hints,
			struct{ key, label string }{"enter", "detail"},
			struct{ key, label string }{"s", "sort"},
			struct{ key, label string }{"/", "filter"},
			struct{ key, label string }{"c", "clear"},
			struct{ key, label string }{"w", "window"},
			struct{ key, label string }{"p", "pause"},
		)
	case ViewCapture:
		hints = append(hints,
			struct{ key, label string }{"/", "filter"},
			struct{ key, label string }{"w", "window"},
			struct{ key, label string }{"p", "pause"},
			struct{ key, label string }{"r", "refresh"},
		)
	}
	parts := make([]string, 0, len(hints))
	used := 0
	for _, h := range hints {
		part := hintStyle.Render(h.key + " " + h.label)
		w := lipgloss.Width(part)
		sep := 0
		if len(parts) > 0 {
			sep = 2
		}
		if m.width > 0 && used+sep+w > m.width {
			break
		}
		parts = append(parts, part)
		used += sep + w
	}
	return strings.Join(parts, "  ")
}

func (m Model) helpView() string {
	lines := []string{
		"Key Help",
		"",
		"1..5              Switch Overview / Inference / Requests / Traffic / Capture",
		"Tab / Shift+Tab   Next / previous view (F2 next)",
		"Up/Down j/k       Move selection",
		"PgUp / PgDn       Move selection 10 rows",
		"Enter / F8        Toggle detail pane (Requests, Traffic)",
		"/ / F4            Filter active view",
		"c                 Clear filter",
		"w / F6            Cycle window 15m -> 1h -> 24h",
		"s / F3            Cycle sort (Inference)",
		"p / F7            Pause / resume refresh",
		"r / F5            Refresh now",
		"? / F1            Toggle help overlay",
		"Esc               Close help overlay",
		"q / F10 / Ctrl+C  Quit",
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

// stripANSI removes ANSI escape sequences for the rare fallback where a
// styled line must be plain-clipped to a very narrow width.
func stripANSI(s string) string {
	var b strings.Builder
	inEsc := false
	for _, r := range s {
		if inEsc {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEsc = false
			}
			continue
		}
		if r == 0x1b {
			inEsc = true
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
