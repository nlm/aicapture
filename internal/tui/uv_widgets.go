package tui

import (
	"fmt"
	"image/color"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/ultraviolet/screen"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

var (
	uvColorText  = color.RGBA{R: 220, G: 223, B: 228, A: 255}
	uvColorGray  = color.RGBA{R: 139, G: 148, B: 158, A: 255}
	uvColorDim   = color.RGBA{R: 75, G: 82, B: 92, A: 255}
	uvColorCyan  = color.RGBA{R: 86, G: 182, B: 194, A: 255}
	uvColorGreen = color.RGBA{R: 152, G: 195, B: 121, A: 255}
	uvColorWarn  = color.RGBA{R: 229, G: 192, B: 123, A: 255}
	uvColorBad   = color.RGBA{R: 224, G: 108, B: 117, A: 255}

	uvLabelStyle = uv.Style{Fg: uvColorGray, Attrs: uv.AttrBold}
	uvValueStyle = uv.Style{Fg: uvColorText}
	uvDimStyle   = uv.Style{Fg: uvColorDim}
	uvInfoStyle  = uv.Style{Fg: uvColorCyan}
	uvGoodStyle  = uv.Style{Fg: uvColorGreen}
	uvWarnStyle  = uv.Style{Fg: uvColorWarn}
	uvBadStyle   = uv.Style{Fg: uvColorBad}
)

func uvDrawText(buf *uv.Window, ctx *screen.Context, x, y int, text string, style uv.Style) int {
	if x >= buf.Width() {
		return x
	}
	ctx.SetStyle(style)
	ctx.DrawString(text, x, y)
	return x + lipgloss.Width(text)
}

func uvDrawKV(buf *uv.Window, ctx *screen.Context, x, y int, label, value string) int {
	x = uvDrawText(buf, ctx, x, y, label, uvLabelStyle)
	x = uvDrawText(buf, ctx, x, y, " ", uvValueStyle)
	return uvDrawText(buf, ctx, x, y, value, uvValueStyle)
}

func uvDrawBar(buf *uv.Window, x, y, width int, frac float64, fill, empty uv.Style) int {
	frac = clamp01(frac)
	filled := int(frac*float64(width) + 0.5)
	if frac > 0 && filled == 0 {
		filled = 1
	}
	if filled > width {
		filled = width
	}
	for i := 0; i < width; i++ {
		cell := uv.Cell{Content: "░", Width: 1, Style: empty}
		if i < filled {
			cell.Content = "█"
			cell.Style = fill
		}
		buf.SetCell(x+i, y, &cell)
	}
	return x + width
}

func uvMeterStyle(frac float64) uv.Style {
	switch {
	case frac >= 0.8:
		return uvBadStyle
	case frac >= 0.4:
		return uvWarnStyle
	default:
		return uvGoodStyle
	}
}

func uvErrorStyle(frac float64) uv.Style {
	switch {
	case frac >= 0.2:
		return uvBadStyle
	case frac >= 0.05:
		return uvWarnStyle
	default:
		return uvGoodStyle
	}
}

func uvRenderBuffer(buf *uv.Window) string {
	lines := make([]string, 0, buf.Height())
	for i := 0; i < buf.Height(); i++ {
		line := buf.Line(i).Render()
		lines = append(lines, strings.TrimRight(line, " "))
	}
	return strings.Join(lines, "\n")
}

// uvMeterView renders the htop-style resource meters as a cell buffer with
// ultraviolet, using colored block gauges and per-process bars.
func (m Model) uvMeterView() string {
	width := m.width
	if width <= 0 {
		width = 120
	}
	if width < 20 {
		width = 20
	}
	s := m.collectSummary()
	procs := m.processSummary(4)
	ext := m.externalSummary()
	extY := 2
	if len(procs) > 0 {
		extY = 3
	}
	buf := uv.NewWindow(width, extY+1, nil)
	ctx := screen.NewContext(buf)

	errFrac, pendingFrac, streamFrac := 0.0, 0.0, 0.0
	if s.total > 0 {
		errFrac = float64(s.errors) / float64(s.total)
		pendingFrac = float64(s.pending) / float64(s.total)
		streamFrac = float64(s.stream) / float64(s.total)
	}

	x := uvDrawKV(buf, ctx, 0, 0, "REQ", strconv.Itoa(s.total))
	x = uvDrawText(buf, ctx, x, 0, "  ", uvValueStyle)
	x = uvDrawKV(buf, ctx, x, 0, "ERR", fmt.Sprintf("%d (%.1f%%)", s.errors, errFrac*100))
	x = uvDrawText(buf, ctx, x, 0, " ", uvValueStyle)
	x = uvDrawBar(buf, x, 0, 10, errFrac, uvErrorStyle(errFrac), uvDimStyle)
	x += 2
	x = uvDrawKV(buf, ctx, x, 0, "PEND", strconv.Itoa(s.pending))
	x = uvDrawText(buf, ctx, x, 0, " ", uvValueStyle)
	x = uvDrawBar(buf, x, 0, 6, pendingFrac, uvWarnStyle, uvDimStyle)
	x += 2
	x = uvDrawText(buf, ctx, x, 0, "STREAM", uvLabelStyle)
	x = uvDrawText(buf, ctx, x, 0, " "+strconv.Itoa(s.stream)+" ", uvValueStyle)
	x = uvDrawBar(buf, x, 0, 6, streamFrac, uvInfoStyle, uvDimStyle)
	x += 2
	x = uvDrawKV(buf, ctx, x, 0, "TOK", fmt.Sprintf("in=%s out=%s", compactInt(s.inTok), compactInt(s.outTok)))

	x = uvDrawKV(buf, ctx, 0, 1, "TTFT", fmtAvgMS(s.avgTTFT, s.ttftN))
	x = uvDrawText(buf, ctx, x, 1, " ", uvValueStyle)
	x = uvDrawBar(buf, x, 1, 8, s.avgTTFT/2000, uvMeterStyle(s.avgTTFT/2000), uvDimStyle)
	x += 2
	x = uvDrawKV(buf, ctx, x, 1, "TOTAL", fmtAvgMS(s.avgTotal, s.totalN))
	x = uvDrawText(buf, ctx, x, 1, " ", uvValueStyle)
	x = uvDrawBar(buf, x, 1, 8, s.avgTotal/10000, uvMeterStyle(s.avgTotal/10000), uvDimStyle)
	x += 2
	x = uvDrawKV(buf, ctx, x, 1, "TPS", fmtAvgTPS(s.avgTPS, s.tpsN))
	x = uvDrawText(buf, ctx, x, 1, " ", uvValueStyle)
	uvDrawBar(buf, x, 1, 8, s.avgTPS/200, uvGoodStyle, uvDimStyle)

	if len(procs) > 0 {
		maxCount := procs[0].count
		x = uvDrawText(buf, ctx, 0, 2, "PROCS", uvLabelStyle)
		for _, p := range procs {
			if x+len(p.name)+10 >= width {
				break
			}
			x = uvDrawText(buf, ctx, x, 2, "  ", uvValueStyle)
			x = uvDrawText(buf, ctx, x, 2, p.name, uvValueStyle)
			x = uvDrawText(buf, ctx, x, 2, " "+strconv.Itoa(p.count)+" ", uvLabelStyle)
			frac := 0.0
			if maxCount > 0 {
				frac = float64(p.count) / float64(maxCount)
			}
			style := uvInfoStyle
			if p.errors > 0 {
				style = uvBadStyle
			}
			x = uvDrawBar(buf, x, 2, 6, frac, style, uvDimStyle)
		}
	}
	extValue := fmt.Sprintf("flows=%d endpoints=%d active=%d out=%s in=%s flagged=%d",
		ext.flows, ext.endpoints, ext.active, compactBytes(ext.out), compactBytes(ext.in), ext.flagged)
	if ext.top != "" && width > 70 {
		extValue += " top=" + ext.top + " " + compactBytes(ext.topBytes)
	}
	uvDrawKV(buf, ctx, 0, extY, "EXT", extValue)
	return uvRenderBuffer(buf)
}

func (m Model) timelineBuckets(width int) ([]int, []int, []int) {
	reqs := make([]int, width)
	errs := make([]int, width)
	toks := make([]int64, width)
	if m.window <= 0 || m.now.IsZero() {
		return reqs, errs, make([]int, width)
	}
	start := m.now.Add(-m.window)
	span := m.now.Sub(start)
	if span <= 0 {
		return reqs, errs, make([]int, width)
	}
	for _, r := range m.requests {
		if r.StartedAt.Before(start) || r.StartedAt.After(m.now) {
			continue
		}
		idx := int(r.StartedAt.Sub(start) * time.Duration(width) / span)
		if idx < 0 {
			idx = 0
		}
		if idx >= width {
			idx = width - 1
		}
		reqs[idx]++
		if r.Error != "" || r.Status >= 400 {
			errs[idx]++
		}
		if r.OutputTokens != nil {
			toks[idx] += *r.OutputTokens
		} else if r.OutputTokensEstimated != nil {
			toks[idx] += *r.OutputTokensEstimated
		}
	}
	tokVals := make([]int, width)
	maxTok := int64(0)
	for _, v := range toks {
		if v > maxTok {
			maxTok = v
		}
	}
	if maxTok > 0 {
		for i, v := range toks {
			tokVals[i] = int(float64(v) / float64(maxTok) * 8)
			if v > 0 && tokVals[i] == 0 {
				tokVals[i] = 1
			}
		}
	}
	return reqs, errs, tokVals
}

// uvTimelineView renders the request/error/token activity graph as colored
// ultraviolet cell rows, in the style of htop's history meters.
func (m Model) uvTimelineView() string {
	graphWidth := 24
	if m.width > 0 {
		graphWidth = m.width / 3
		if graphWidth < 12 {
			graphWidth = 12
		}
		if graphWidth > 40 {
			graphWidth = 40
		}
	}
	label := "[" + windowLabel(m.window) + "]"
	width := 6 + graphWidth + 2 + len(label)
	buf := uv.NewWindow(width, 3, nil)
	ctx := screen.NewContext(buf)
	reqs, errs, toks := m.timelineBuckets(graphWidth)
	series := []struct {
		name  string
		vals  []int
		style uv.Style
	}{
		{"REQ", reqs, uvInfoStyle},
		{"ERR", errs, uvBadStyle},
		{"TOK", toks, uvGoodStyle},
	}
	for y, s := range series {
		uvDrawText(buf, ctx, 0, y, s.name, uvLabelStyle)
		glyphs := []rune(sparkline(s.vals))
		for i, g := range glyphs {
			style := s.style
			if g == '·' {
				style = uvDimStyle
			}
			cell := uv.Cell{Content: string(g), Width: 1, Style: style}
			buf.SetCell(6+i, y, &cell)
		}
		if y == 0 {
			uvDrawText(buf, ctx, 6+graphWidth+1, y, label, uvDimStyle)
		}
	}
	return uvRenderBuffer(buf)
}

type externalSummaryStat struct {
	flows, endpoints, active, flagged int
	out, in                           int64
	top                               string
	topBytes                          int64
}

func (m Model) externalSummary() externalSummaryStat {
	var s externalSummaryStat
	s.flows = len(m.flows)
	endpoints := make(map[string]bool)
	byTarget := make(map[string]int64)
	for _, f := range m.flows {
		if !f.LastSeen.IsZero() && m.now.Sub(f.LastSeen) <= time.Minute {
			s.active++
		}
		if flowHasIssue(f) {
			s.flagged++
		}
		s.out += f.BytesOut
		s.in += f.BytesIn
		target := f.Host
		if target == "" {
			target = f.RemoteAddr
		}
		if target != "" {
			endpoints[target] = true
			byTarget[target] += f.BytesOut + f.BytesIn
		}
	}
	s.endpoints = len(endpoints)
	for target, n := range byTarget {
		if n > s.topBytes || (n == s.topBytes && (s.top == "" || target < s.top)) {
			s.top = target
			s.topBytes = n
		}
	}
	return s
}

func joinBlocks(parts ...string) string {
	nonEmpty := parts[:0]
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	return strings.Join(nonEmpty, "\n")
}

func combineColumns(left, right string, gap int) string {
	ls := strings.Split(left, "\n")
	rs := strings.Split(right, "\n")
	n := len(ls)
	if len(rs) > n {
		n = len(rs)
	}
	leftWidth := 0
	for _, l := range ls {
		if w := lipgloss.Width(l); w > leftWidth {
			leftWidth = w
		}
	}
	var b strings.Builder
	for i := 0; i < n; i++ {
		l, r := "", ""
		if i < len(ls) {
			l = ls[i]
		}
		if i < len(rs) {
			r = rs[i]
		}
		b.WriteString(l)
		pad := leftWidth - lipgloss.Width(l)
		if pad < 0 {
			pad = 0
		}
		b.WriteString(strings.Repeat(" ", pad))
		b.WriteString(strings.Repeat(" ", gap))
		b.WriteString(r)
		if i < n-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func latencyBuckets(vals []float64) [4]int {
	var out [4]int
	for _, v := range vals {
		switch {
		case v < 200:
			out[0]++
		case v < 500:
			out[1]++
		case v < 1000:
			out[2]++
		default:
			out[3]++
		}
	}
	return out
}

func (m Model) uvLatencyPanel(width int) string {
	if width < 20 {
		width = 20
	}
	buf := uv.NewWindow(width, 2, nil)
	ctx := screen.NewContext(buf)
	var ttftVals, totalVals []float64
	for _, r := range m.requests {
		if r.TTFTMS != nil {
			ttftVals = append(ttftVals, *r.TTFTMS)
		}
		if r.TotalMS != nil {
			totalVals = append(totalVals, *r.TotalMS)
		}
	}
	labels := []string{"<200", "<500", "<1s", "1s+"}
	drawRow := func(y int, name string, vals []float64) {
		x := uvDrawText(buf, ctx, 0, y, "LAT "+name, uvLabelStyle)
		counts := latencyBuckets(vals)
		maxCount := 0
		for _, c := range counts {
			if c > maxCount {
				maxCount = c
			}
		}
		for i, label := range labels {
			if x+12 > width {
				break
			}
			x = uvDrawText(buf, ctx, x, y, " "+label+" ", uvValueStyle)
			x = uvDrawText(buf, ctx, x, y, strconv.Itoa(counts[i]), uvValueStyle)
			x = uvDrawText(buf, ctx, x, y, " ", uvValueStyle)
			frac := 0.0
			if maxCount > 0 {
				frac = float64(counts[i]) / float64(maxCount)
			}
			style := uvInfoStyle
			if name == "TOTAL" && i == 3 {
				style = uvWarnStyle
			}
			x = uvDrawBar(buf, x, y, 3, frac, style, uvDimStyle)
			x += 1
		}
	}
	drawRow(0, "TTFT", ttftVals)
	drawRow(1, "TOTAL", totalVals)
	return uvRenderBuffer(buf)
}

func (m Model) uvTopPanel(width int) string {
	if width < 20 {
		width = 20
	}
	buf := uv.NewWindow(width, 2, nil)
	ctx := screen.NewContext(buf)
	type group struct {
		key    string
		count  int
		errors int
	}
	counts := make(map[string]*group)
	for _, r := range m.requests {
		prov := r.Provider
		if prov == "" {
			prov = "-"
		}
		model := r.Model
		if model == "" {
			model = "-"
		}
		key := prov + "/" + model
		g := counts[key]
		if g == nil {
			g = &group{key: key}
			counts[key] = g
		}
		g.count++
		if r.Error != "" || r.Status >= 400 {
			g.errors++
		}
	}
	rows := make([]group, 0, len(counts))
	for _, g := range counts {
		rows = append(rows, *g)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].count != rows[j].count {
			return rows[i].count > rows[j].count
		}
		return rows[i].key < rows[j].key
	})
	if len(rows) == 0 {
		uvDrawKV(buf, ctx, 0, 0, "TOP", "-")
		return uvRenderBuffer(buf)
	}
	maxCount := rows[0].count
	for y := 0; y < 2 && y < len(rows); y++ {
		g := rows[y]
		x := uvDrawText(buf, ctx, 0, y, "TOP", uvLabelStyle)
		x = uvDrawText(buf, ctx, x, y, " "+g.key, uvValueStyle)
		x = uvDrawText(buf, ctx, x, y, fmt.Sprintf(" n=%d e=%d ", g.count, g.errors), uvLabelStyle)
		if x+6 < width {
			frac := 0.0
			if maxCount > 0 {
				frac = float64(g.count) / float64(maxCount)
			}
			style := uvInfoStyle
			if g.errors > 0 {
				style = uvBadStyle
			}
			uvDrawBar(buf, x, y, 6, frac, style, uvDimStyle)
		}
	}
	return uvRenderBuffer(buf)
}

type probeHealthEntry struct {
	name   string
	state  string
	last   time.Time
	warns  int
	errors int
}

func (m Model) probeHealthEntries() []probeHealthEntry {
	source := m.probeOps
	if source == nil {
		source = m.ops
	}
	ops := append([]live.OpEvent(nil), source...)
	sort.SliceStable(ops, func(i, j int) bool { return ops[i].Time.After(ops[j].Time) })
	states := make(map[string]string)
	last := make(map[string]time.Time)
	for _, op := range ops {
		if op.Probe == "" || op.Probe == "watch" {
			continue
		}
		if op.Time.After(last[op.Probe]) {
			last[op.Probe] = op.Time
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
	warns := make(map[string]int)
	errs := make(map[string]int)
	for _, op := range m.ops {
		if op.Probe == "" || op.Probe == "watch" {
			continue
		}
		if op.Time.After(last[op.Probe]) {
			last[op.Probe] = op.Time
		}
		switch strings.ToLower(op.Level) {
		case "warn", "warning":
			warns[op.Probe]++
		case "error", "fatal":
			errs[op.Probe]++
		}
		if _, seen := states[op.Probe]; !seen {
			if _, ok := last[op.Probe]; ok {
				states[op.Probe] = "seen"
			}
		}
	}
	entries := make([]probeHealthEntry, 0, len(states))
	for name, state := range states {
		entries = append(entries, probeHealthEntry{
			name:   name,
			state:  state,
			last:   last[name],
			warns:  warns[name],
			errors: errs[name],
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].errors != entries[j].errors {
			return entries[i].errors > entries[j].errors
		}
		if entries[i].warns != entries[j].warns {
			return entries[i].warns > entries[j].warns
		}
		if !entries[i].last.Equal(entries[j].last) {
			return entries[i].last.After(entries[j].last)
		}
		return entries[i].name < entries[j].name
	})
	if len(entries) > 4 {
		entries = entries[:4]
	}
	return entries
}

func ageLabel(now, at time.Time) string {
	if at.IsZero() {
		return "-"
	}
	d := now.Sub(at)
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return fmt.Sprintf("%dh", int(d/time.Hour))
}

func (m Model) uvProbePanel(width int) string {
	if width < 20 {
		width = 20
	}
	buf := uv.NewWindow(width, 2, nil)
	ctx := screen.NewContext(buf)
	entries := m.probeHealthEntries()
	if len(entries) == 0 {
		uvDrawKV(buf, ctx, 0, 0, "PROBES", "-")
		return uvRenderBuffer(buf)
	}
	x, y := 0, 0
	for idx, e := range entries {
		age := ageLabel(m.now, e.last)
		text := fmt.Sprintf("%s=%s(%s,w%d,e%d)", e.name, e.state, age, e.warns, e.errors)
		needed := lipgloss.Width(text) + 2
		if idx == 0 {
			x = uvDrawText(buf, ctx, 0, 0, "PROBES", uvLabelStyle)
		} else if x+needed > width {
			y++
			if y >= 2 {
				break
			}
			x = uvDrawText(buf, ctx, 0, y, "PROBES", uvLabelStyle)
		}
		x = uvDrawText(buf, ctx, x, y, "  ", uvValueStyle)
		style := uvGoodStyle
		if e.errors > 0 {
			style = uvBadStyle
		} else if e.warns > 0 || e.state == "down" {
			style = uvWarnStyle
		}
		x = uvDrawText(buf, ctx, x, y, text, style)
	}
	return uvRenderBuffer(buf)
}

func (m Model) uvErrorsPanel(width int) string {
	if width < 20 {
		width = 20
	}
	buf := uv.NewWindow(width, 2, nil)
	ctx := screen.NewContext(buf)
	var failed []metrics.Record
	for _, r := range m.requests {
		if r.Error != "" || r.Status >= 400 {
			failed = append(failed, r)
		}
	}
	sort.SliceStable(failed, func(i, j int) bool { return failed[i].StartedAt.After(failed[j].StartedAt) })
	if len(failed) == 0 {
		uvDrawKV(buf, ctx, 0, 0, "ERRORS", "-")
		return uvRenderBuffer(buf)
	}
	for y := 0; y < 2 && y < len(failed); y++ {
		r := failed[y]
		pname := r.PName
		if pname == "" {
			pname = "-"
		}
		model := r.Model
		if model == "" {
			model = "-"
		}
		ts := "-"
		if !r.StartedAt.IsZero() {
			ts = r.StartedAt.Local().Format("15:04:05")
		}
		text := fmt.Sprintf("%s %s/%s status=%d %s", ts, pname, model, r.Status, r.Error)
		x := uvDrawText(buf, ctx, 0, y, "ERRORS", uvLabelStyle)
		uvDrawText(buf, ctx, x, y, " "+text, uvBadStyle)
	}
	return uvRenderBuffer(buf)
}

func (m Model) uvActivePanel(width int) string {
	if width < 20 {
		width = 20
	}
	buf := uv.NewWindow(width, 2, nil)
	ctx := screen.NewContext(buf)
	var pending []metrics.Record
	for _, r := range m.requests {
		if !r.Finished {
			pending = append(pending, r)
		}
	}
	sort.SliceStable(pending, func(i, j int) bool { return pending[i].StartedAt.After(pending[j].StartedAt) })
	x := uvDrawKV(buf, ctx, 0, 0, "ACTIVE", strconv.Itoa(len(pending)))
	if len(pending) == 0 {
		return uvRenderBuffer(buf)
	}
	maxShow := 2
	if len(pending) < maxShow {
		maxShow = len(pending)
	}
	for i := 0; i < maxShow; i++ {
		r := pending[i]
		pname := r.PName
		if pname == "" {
			pname = "-"
		}
		model := r.Model
		if model == "" {
			model = "-"
		}
		ts := "-"
		if !r.StartedAt.IsZero() {
			ts = r.StartedAt.Local().Format("15:04:05")
		}
		text := fmt.Sprintf("%s %s/%s", ts, pname, model)
		if i == 0 {
			x = uvDrawText(buf, ctx, x, 0, "  "+text, uvWarnStyle)
		} else {
			uvDrawText(buf, ctx, 8, 1, text, uvWarnStyle)
		}
	}
	return uvRenderBuffer(buf)
}

func (m Model) uvDashboardView() string {
	width := m.width
	if width <= 0 {
		width = 120
	}
	if width >= 110 {
		gap := 2
		colW := (width - gap) / 2
		if colW < 20 {
			colW = 20
		}
		left := joinBlocks(m.uvLatencyPanel(colW), m.uvActivePanel(colW), m.uvErrorsPanel(colW))
		right := joinBlocks(m.uvTopPanel(colW), m.uvProbePanel(colW))
		return combineColumns(left, right, gap)
	}
	colW := (width - 2) / 2
	if colW < 20 {
		colW = 20
	}
	return joinBlocks(
		m.uvLatencyPanel(width),
		m.uvTopPanel(width),
		m.uvProbePanel(width),
		combineColumns(m.uvActivePanel(colW), m.uvErrorsPanel(colW), 2),
	)
}
