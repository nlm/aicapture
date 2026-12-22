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
		if strings.EqualFold(op.Code, "unparsed") {
			n++
		}
	}
	return n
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
	name := captureOrDash(p.Name)
	state := "disabled"
	if p.Enabled {
		state = "enabled"
	}
	execs := "-"
	if len(p.Executables) > 0 {
		execs = strings.Join(p.Executables, ",")
	}
	gotls := "-"
	if len(p.GoTLS) > 0 {
		gotls = strings.Join(p.GoTLS, ",")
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
func (m Model) viewCapture() string {
	width := m.width
	if width <= 0 {
		width = 120
	}
	var b strings.Builder
	b.WriteString(headerStyle.Render("Capture") + "\n")

	b.WriteString(headerStyle.Render("Profiles") + "\n")
	if len(m.profiles) == 0 {
		b.WriteString(dimStyle.Render("no profiles configured") + "\n")
	} else {
		for _, p := range m.profiles {
			b.WriteString("  " + captureClip(captureProfileLine(p), width-2) + "\n")
		}
	}

	b.WriteString(headerStyle.Render("Engines") + "\n")
	if len(m.engines) == 0 {
		b.WriteString(dimStyle.Render("no engine status reported") + "\n")
	} else {
		for _, e := range m.engines {
			b.WriteString("  " + captureEngineLine(e, width-2) + "\n")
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
	b.WriteString(summary + "\n")

	b.WriteString(headerStyle.Render("Ops (newest first)") + "\n")
	ops := captureSortedOps(m.ops)
	if len(ops) == 0 {
		b.WriteString(dimStyle.Render("no ops events yet") + "\n")
		return b.String()
	}
	selected := m.selected
	if selected < 0 || selected >= len(ops) {
		selected = 0
	}
	start, end := m.visibleRange(len(ops))
	if start > 0 || end < len(ops) {
		b.WriteString(dimStyle.Render(fmt.Sprintf("rows %d-%d of %d", start+1, end, len(ops))) + "\n")
	}
	b.WriteString("  " + headerStyle.Render("Time Level Probe Code Message") + "\n")
	for i := start; i < end; i++ {
		b.WriteString(captureOpLine(ops[i], i == selected, width) + "\n")
	}
	return b.String()
}
