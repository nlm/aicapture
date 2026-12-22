package tui

import (
	"fmt"
	"sort"
	"strings"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

func captureOrDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func captureClip(s string, width int) string {
	if width <= 0 {
		return s
	}
	return truncateRequestCell(s, width)
}

func captureSortedOps(ops []live.OpEvent) []live.OpEvent {
	out := append([]live.OpEvent(nil), ops...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out
}

func captureUnparsedOps(ops []live.OpEvent) int {
	n := 0
	for _, op := range ops {
		if !strings.EqualFold(op.Code, "unparsed") {
			continue
		}
		if op.Count > 0 {
			n += int(op.Count)
		} else {
			n++
		}
	}
	return n
}

// visibleCaptureOps returns the newest-first ops log filtered by the active
// filter across level, probe, code, and message.
func (m Model) visibleCaptureOps() []live.OpEvent {
	ops := captureSortedOps(m.ops)
	if m.filter == "" {
		return ops
	}
	needle := strings.ToLower(m.filter)
	out := make([]live.OpEvent, 0, len(ops))
	for _, op := range ops {
		hay := strings.ToLower(strings.Join([]string{op.Level, op.Probe, op.Code, op.Message}, " "))
		if strings.Contains(hay, needle) {
			out = append(out, op)
		}
	}
	return out
}

func captureUnattributedRequests(reqs []metrics.Record) int {
	n := 0
	for _, r := range reqs {
		if r.Agent == "" {
			n++
		}
	}
	return n
}

func captureProfileLine(p live.ProfileStatus) string {
	name := captureOrDash(requestSanitize(p.Name))
	state := "disabled"
	if p.Enabled {
		state = "enabled"
	}
	execs := "-"
	if len(p.Executables) > 0 {
		execs = requestSanitize(strings.Join(p.Executables, ","))
	}
	gotls := "-"
	if len(p.GoTLS) > 0 {
		gotls = requestSanitize(strings.Join(p.GoTLS, ","))
	}
	pids := "no matching processes"
	if len(p.MatchedPIDs) > 0 {
		parts := make([]string, 0, len(p.MatchedPIDs))
		for _, pid := range p.MatchedPIDs {
			parts = append(parts, fmt.Sprintf("%d", pid))
		}
		pids = strings.Join(parts, ",")
	}
	line := fmt.Sprintf("%s [%s] exec=%s gotls=%s pids=%s", name, state, execs, gotls, pids)
	if p.ProbeState != "" {
		line += " probe=" + p.ProbeState
	}
	if p.LastError != "" {
		line += " err=" + requestSanitize(p.LastError)
	}
	return line
}

func captureEngineStyle(state string) (string, func(...string) string) {
	s := strings.ToLower(strings.TrimSpace(state))
	label := state
	if label == "" {
		label = "unknown"
	}
	switch s {
	case "ok", "ready", "running", "up", "connected":
		return label, meterGoodStyle.Render
	case "error", "failed", "down", "dead":
		return label, meterBadStyle.Render
	case "warn", "warning", "degraded":
		return label, meterWarnStyle.Render
	case "disabled", "stopped", "off", "none":
		return label, dimStyle.Render
	default:
		return label, meterInfoStyle.Render
	}
}

func captureEngineLine(e live.EngineStatus, width int) string {
	name := captureOrDash(e.Name)
	label, style := captureEngineStyle(e.State)
	badge := "[" + label + "]"
	plain := badge + " " + name
	if e.Detail != "" {
		plain += " (" + requestSanitize(e.Detail) + ")"
	}
	if width > 0 {
		plain = truncateRequestCell(plain, width)
	}
	// Apply the state color after clipping so ANSI escapes are never cut.
	if strings.HasPrefix(plain, badge) {
		plain = style(badge) + plain[len(badge):]
	}
	return plain
}

func captureOpLevelStyle(level string) (string, func(...string) string) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "":
		return "info", levelInfoStyle.Render
	case "warn", "warning":
		return level, levelWarnStyle.Render
	case "error", "fatal":
		return level, levelErrorStyle.Render
	default:
		return level, levelInfoStyle.Render
	}
}

func captureOpLine(op live.OpEvent, selected bool, width int) string {
	ts := "-"
	if !op.Time.IsZero() {
		ts = op.Time.Local().Format("15:04:05")
	}
	level, levelStyle := captureOpLevelStyle(op.Level)
	probe := captureOrDash(op.Probe)
	code := captureOrDash(op.Code)
	msg := requestSanitize(op.Message)

	plain := fmt.Sprintf("%s %s %s %s %s", ts, level, probe, code, msg)
	avail := width - 2
	if width > 0 && avail > 0 {
		plain = truncateRequestCell(plain, avail)
	}
	// Re-apply level color to the level token after width clipping.
	levelStart := len(ts) + 1
	if levelStart < len(plain) {
		end := levelStart
		for end < len(plain) && plain[end] != ' ' {
			end++
		}
		if end > levelStart {
			plain = plain[:levelStart] + levelStyle(plain[levelStart:end]) + plain[end:]
		}
	}
	if selected {
		return selectedStyle.Render("> ") + plain
	}
	return "  " + plain
}

// viewCapture renders the capture health view: configured profiles with
// matching/probe state, engine status badges, summary counters for unparsed
// ops and unattributed requests, and the selectable newest-first ops log.
// Profile/engine rows are capped by the frame height budget so the ops log and
// footer always remain visible.
func (m Model) viewCapture() string {
	width := m.width
	if width <= 0 {
		width = 120
	}
	budget := m.contentHeight()
	lines := []string{headerStyle.Render("Capture")}

	profileBody := make([]string, 0, len(m.profiles))
	if len(m.profiles) == 0 {
		profileBody = append(profileBody, dimStyle.Render("no profiles configured"))
	} else {
		for _, p := range m.profiles {
			profileBody = append(profileBody, "  "+captureClip(captureProfileLine(p), width-2))
		}
	}
	engineBody := make([]string, 0, len(m.engines))
	if len(m.engines) == 0 {
		engineBody = append(engineBody, dimStyle.Render("no engine status reported"))
	} else {
		for _, e := range m.engines {
			engineBody = append(engineBody, "  "+captureEngineLine(e, width-2))
		}
	}

	unparsed := captureUnparsedOps(m.ops)
	unattributed := captureUnattributedRequests(m.requests)
	probes := m.probeStatuses()
	summary := fmt.Sprintf("Summary: unparsed: %d  unattributed: %d  probes: %s",
		unparsed, unattributed, probes)
	if width > 0 {
		summary = truncateRequestCell(summary, width)
	}
	ops := m.visibleCaptureOps()

	// Reserve rows for the summary and ops log before capping profiles/engines.
	coreFixed := 1 /*title*/ + 1 /*profiles header*/ + 1 /*engines header*/ + 1 /*summary*/ + 1 /*ops header*/
	opsReserve := len(ops)
	if opsReserve > 4 {
		opsReserve = 4
	}
	opsSlack := 0
	if len(ops) > 0 {
		opsSlack = 1 // possible rows range indicator
	}
	maxProfileEngine := budget - coreFixed - opsReserve - opsSlack
	if len(ops) == 0 {
		maxProfileEngine = budget - coreFixed - 1 /*ops placeholder*/
	}
	if maxProfileEngine < 2 {
		maxProfileEngine = 2
	}
	maxProfile := maxProfileEngine / 2
	if maxProfile < 1 {
		maxProfile = 1
	}
	maxEngine := maxProfileEngine - maxProfile
	if maxEngine < 1 {
		maxEngine = 1
	}

	capBody := func(body []string, max int) []string {
		if max < 1 {
			max = 1
		}
		if len(body) <= max {
			return body
		}
		if max == 1 {
			return body[:1]
		}
		more := len(body) - (max - 1)
		out := append([]string(nil), body[:max-1]...)
		out = append(out, dimStyle.Render(fmt.Sprintf("  ... +%d more", more)))
		return out
	}
	profileBody = capBody(profileBody, maxProfile)
	engineBody = capBody(engineBody, maxEngine)

	lines = append(lines, headerStyle.Render("Profiles"))
	lines = append(lines, profileBody...)
	lines = append(lines, headerStyle.Render("Engines"))
	lines = append(lines, engineBody...)
	lines = append(lines, summary)
	lines = append(lines, headerStyle.Render("Ops (newest first)"))
	if len(ops) == 0 {
		if len(m.ops) == 0 {
			lines = append(lines, dimStyle.Render("no ops events yet"))
		} else {
			lines = append(lines, dimStyle.Render("no ops match filter"))
		}
	} else {
		selected := m.selected
		if selected < 0 || selected >= len(ops) {
			selected = 0
		}
		avail := budget - (len(lines) + 1) // reserve column header
		if avail < 1 {
			avail = 1
		}
		start, end := m.visibleRangeFor(len(ops), avail)
		rangeLine := start > 0 || end < len(ops)
		// If a range line is needed, it consumes a row and we may need to
		// recompute the visible window.
		if rangeLine && avail > 1 {
			start, end = m.visibleRangeFor(len(ops), avail-1)
		}
		if rangeLine {
			lines = append(lines, dimStyle.Render(fmt.Sprintf("rows %d-%d of %d", start+1, end, len(ops))))
		}
		lines = append(lines, "  "+headerStyle.Render("Time Level Probe Code Message"))
		for i := start; i < end; i++ {
			lines = append(lines, captureOpLine(ops[i], i == selected, width))
		}
	}
	for i := range lines {
		lines[i] = clipLineToWidth(lines[i], width)
	}
	return strings.Join(lines, "\n") + "\n"
}
