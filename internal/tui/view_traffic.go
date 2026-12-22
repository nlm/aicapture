package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/live"
)

const trafficColumnCount = 7

// trafficClassLabel renders the audit classification label, distinguishing
// inference flows whose payload was correlated/decoded from those that were
// only recognized by provider host and remain undecoded.
func trafficClassLabel(f live.Flow) string {
	if f.Classification == live.ClassInference {
		if f.InferenceDecoded {
			return "inference"
		}
		return "inference (undecoded)"
	}
	return "other"
}

func trafficEndpoint(f live.Flow) string {
	if f.Host != "" {
		return f.Host
	}
	if f.RemoteAddr != "" {
		return f.RemoteAddr
	}
	return "-"
}

func trafficAgentName(f live.Flow) string {
	if f.Agent != "" {
		return f.Agent
	}
	if f.Comm != "" {
		return f.Comm
	}
	return "-"
}

func trafficIsNew(f live.Flow, sessionStart time.Time) bool {
	return !f.FirstSeen.IsZero() && f.FirstSeen.After(sessionStart)
}

// trafficColumnWidths allocates fixed cell widths for the traffic table. The
// comfortable layout keeps the full "inference (undecoded)" label and common
// byte pairs intact at 80 columns; wider terminals give spare room to byte
// counts, endpoints, and agent names with reasonable caps. Narrower widths
// shrink flexible columns back toward compact floors.
func trafficColumnWidths(width int) [trafficColumnCount]int {
	if width <= 0 {
		width = 120
	}
	const prefix, separators = 2, trafficColumnCount - 1
	usable := width - prefix - separators
	if usable < trafficColumnCount {
		usable = trafficColumnCount
	}
	// clock, agent, endpoint, proto, class, in/out, new
	comfort := [trafficColumnCount]int{8, 6, 17, 4, 21, 15, 3}
	sum := 0
	for _, w := range comfort {
		sum += w
	}
	if usable > sum {
		caps := [trafficColumnCount]int{8, 14, 48, 5, 21, 18, 3}
		growthOrder := [...]int{5, 2, 1, 4, 3}
		widths := comfort
		extra := usable - sum
		for _, idx := range growthOrder {
			if extra <= 0 {
				break
			}
			add := caps[idx] - widths[idx]
			if add > extra {
				add = extra
			}
			if add > 0 {
				widths[idx] += add
				extra -= add
			}
		}
		return widths
	}
	hard := [trafficColumnCount]int{8, 4, 6, 3, 8, 5, 3}
	shrinkOrder := [...]int{2, 1, 4, 5, 3}
	widths := comfort
	for sum > usable {
		progressed := false
		for _, idx := range shrinkOrder {
			for sum > usable && widths[idx] > hard[idx] {
				widths[idx]--
				sum--
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
	return widths
}

func trafficPadCell(s string, width int) string {
	s = truncateRequestCell(s, width)
	if w := lipgloss.Width(s); w < width {
		return s + strings.Repeat(" ", width-w)
	}
	return s
}

func joinTrafficCells(cells []string, widths [trafficColumnCount]int) string {
	var b strings.Builder
	for i, c := range cells {
		if i > 0 {
			b.WriteByte(' ')
		}
		if i < len(widths) {
			b.WriteString(trafficPadCell(c, widths[i]))
		} else {
			b.WriteString(c)
		}
	}
	return strings.TrimRight(b.String(), " ")
}

func trafficRowCells(f live.Flow, sessionStart time.Time) []string {
	newMark := "-"
	if trafficIsNew(f, sessionStart) {
		newMark = "new"
	}
	return []string{
		requestTime(f.LastSeen),
		trafficAgentName(f),
		trafficEndpoint(f),
		requestOrDash(f.Protocol),
		trafficClassLabel(f),
		formatBytes(f.BytesIn) + "/" + formatBytes(f.BytesOut),
		newMark,
	}
}

func trafficSeenLabel(t, now time.Time) string {
	if t.IsZero() {
		return "-"
	}
	ago := formatDuration(now.Sub(t))
	return fmt.Sprintf("%s (%s ago)", t.Local().Format("15:04:05"), ago)
}

func trafficProcessLine(f live.Flow) string {
	var parts []string
	switch {
	case f.PID != 0 && f.Comm != "":
		parts = append(parts, fmt.Sprintf("pid/comm=%d/%s", f.PID, f.Comm))
	case f.PID != 0:
		parts = append(parts, fmt.Sprintf("pid=%d", f.PID))
	case f.Comm != "":
		parts = append(parts, "comm="+f.Comm)
	}
	if f.Cgroup != "" {
		parts = append(parts, "cgroup="+f.Cgroup)
	}
	if len(parts) == 0 {
		return ""
	}
	return "Process: " + strings.Join(parts, " ") + "\n"
}

// trafficDetailView renders the flow detail pane for a single flow. It takes
// the current flow value and model clock so callers always display the latest
// upserted audit fields on the next render.
func (m Model) trafficDetailView(f live.Flow) string {
	now := m.now
	if now.IsZero() {
		now = m.currentNow()
	}
	host := requestOrDash(f.Host)
	source := requestOrDash(f.HostSource)
	dns := "-"
	if len(f.DNSNames) > 0 {
		dns = strings.Join(f.DNSNames, ", ")
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Flow: %s Agent: %s Protocol: %s\n",
		requestOrDash(f.FlowID), trafficAgentName(f), requestOrDash(f.Protocol)))
	b.WriteString(fmt.Sprintf("Local: %s Remote: %s Host: %s (%s)\n",
		requestOrDash(f.LocalAddr), requestOrDash(f.RemoteAddr), host, source))
	b.WriteString("DNS: " + dns + "\n")
	b.WriteString(trafficProcessLine(f))
	b.WriteString(fmt.Sprintf("first seen=%s last seen=%s\n",
		trafficSeenLabel(f.FirstSeen, now), trafficSeenLabel(f.LastSeen, now)))
	b.WriteString(fmt.Sprintf("bytes out=%s in=%s packets out=%s in=%s\n",
		formatBytes(f.BytesOut), formatBytes(f.BytesIn),
		formatCount(f.PacketsOut), formatCount(f.PacketsIn)))
	b.WriteString(fmt.Sprintf("classification=%s inference_decoded=%v\n",
		trafficClassLabel(f), f.InferenceDecoded))
	return b.String()
}

type trafficEndpointRow struct {
	name  string
	flows int
	bytes int64
}

type trafficAgentRow struct {
	name  string
	bytes int64
}

// trafficSummaryView renders the side audit summary: top endpoints by bytes,
// per-agent total bytes, and a visible warning when inference flows remain
// undecoded.
func (m Model) trafficSummaryView(flows []live.Flow, width int) string {
	if width <= 0 {
		width = 34
	}
	byEndpoint := make(map[string]*trafficEndpointRow)
	byAgent := make(map[string]*trafficAgentRow)
	undecoded := 0
	for _, f := range flows {
		if f.Classification == live.ClassInference && !f.InferenceDecoded {
			undecoded++
		}
		endpoint := trafficEndpoint(f)
		ep := byEndpoint[endpoint]
		if ep == nil {
			ep = &trafficEndpointRow{name: endpoint}
			byEndpoint[endpoint] = ep
		}
		ep.flows++
		ep.bytes += f.BytesOut + f.BytesIn

		agent := trafficAgentName(f)
		ag := byAgent[agent]
		if ag == nil {
			ag = &trafficAgentRow{name: agent}
			byAgent[agent] = ag
		}
		ag.bytes += f.BytesOut + f.BytesIn
	}
	endpoints := make([]trafficEndpointRow, 0, len(byEndpoint))
	for _, ep := range byEndpoint {
		endpoints = append(endpoints, *ep)
	}
	sort.Slice(endpoints, func(i, j int) bool {
		if endpoints[i].bytes != endpoints[j].bytes {
			return endpoints[i].bytes > endpoints[j].bytes
		}
		return endpoints[i].name < endpoints[j].name
	})
	if len(endpoints) > 5 {
		endpoints = endpoints[:5]
	}
	agents := make([]trafficAgentRow, 0, len(byAgent))
	for _, ag := range byAgent {
		agents = append(agents, *ag)
	}
	sort.Slice(agents, func(i, j int) bool {
		if agents[i].bytes != agents[j].bytes {
			return agents[i].bytes > agents[j].bytes
		}
		return agents[i].name < agents[j].name
	})
	if len(agents) > 6 {
		agents = agents[:6]
	}

	var b strings.Builder
	b.WriteString(headerStyle.Render("Traffic Summary") + "\n")
	if undecoded > 0 {
		b.WriteString(meterWarnStyle.Render("WARNING: undecoded") + "\n")
		b.WriteString(meterWarnStyle.Render(fmt.Sprintf("inference flows: %d", undecoded)) + "\n")
	} else {
		b.WriteString(dimStyle.Render("undecoded inference: 0") + "\n")
	}

	b.WriteString(headerStyle.Render("Top endpoints") + "\n")
	const flowsW, bytesW = 4, 9
	endpointW := width - flowsW - bytesW - 2
	if endpointW < 4 {
		endpointW = 4
	}
	if len(endpoints) == 0 {
		b.WriteString(dimStyle.Render("-") + "\n")
	} else {
		b.WriteString(fmt.Sprintf("%s %s %s\n",
			trafficPadCell("ENDPOINT", endpointW),
			trafficPadCell("FLOWS", flowsW),
			trafficPadCell("BYTES", bytesW)))
		for _, ep := range endpoints {
			b.WriteString(fmt.Sprintf("%s %s %s\n",
				trafficPadCell(ep.name, endpointW),
				trafficPadCell(formatCount(int64(ep.flows)), flowsW),
				trafficPadCell(formatBytes(ep.bytes), bytesW)))
		}
	}

	b.WriteString(headerStyle.Render("Agent bytes") + "\n")
	agentW := width - bytesW - 1
	if agentW < 4 {
		agentW = 4
	}
	if len(agents) == 0 {
		b.WriteString(dimStyle.Render("-") + "\n")
	} else {
		b.WriteString(fmt.Sprintf("%s %s\n",
			trafficPadCell("AGENT", agentW),
			trafficPadCell("BYTES", bytesW)))
		for _, ag := range agents {
			b.WriteString(fmt.Sprintf("%s %s\n",
				trafficPadCell(ag.name, agentW),
				trafficPadCell(formatBytes(ag.bytes), bytesW)))
		}
	}
	return b.String()
}

// viewTraffic renders the rebuilt traffic audit view: newest-first flow rows
// with shared compact formatting, selection, optional detail, and a side
// summary of top endpoints, per-agent bytes, and undecoded inference warnings.
func (m Model) viewTraffic() string {
	flows := m.visibleFlows()
	if len(flows) == 0 {
		return headerStyle.Render("Traffic") + "\n" +
			dimStyle.Render("no external traffic in window") + "\n"
	}
	selected := m.selected
	if selected < 0 || selected >= len(flows) {
		selected = 0
	}
	m.selected = selected

	baseWidth := m.width
	if baseWidth <= 0 {
		baseWidth = 120
	}
	const summaryWidth = 34
	sideBySide := baseWidth >= 120
	listWidth := baseWidth
	if sideBySide {
		listWidth = baseWidth - summaryWidth - 2
	}
	widths := trafficColumnWidths(listWidth)

	detail := ""
	detailReserve := 0
	if m.showDetail {
		detail = m.trafficDetailView(flows[selected])
		if w := baseWidth - 4; w > 0 {
			detail = clipDetailLines(detail, w)
		}
		detail = detailBoxStyle.Render(strings.TrimSuffix(detail, "\n"))
		detailReserve = lineCount(detail) + 1 // box plus separating blank line
	}

	budget := m.contentHeight()
	contentAvail := budget - 1 - detailReserve // title line
	if contentAvail < 2 {
		contentAvail = 2
	}

	summaryWidthArg := summaryWidth
	if !sideBySide {
		summaryWidthArg = baseWidth
	}
	summaryLines := splitRenderedLines(m.trafficSummaryView(flows, summaryWidthArg))
	if sideBySide {
		if len(summaryLines) > contentAvail {
			summaryLines = summaryLines[:contentAvail]
		}
	} else {
		summaryLimit := contentAvail / 2
		if summaryLimit < 3 {
			summaryLimit = 3
		}
		if summaryLimit > len(summaryLines) {
			summaryLimit = len(summaryLines)
		}
		if contentAvail-summaryLimit < 3 {
			summaryLimit = contentAvail - 3
			if summaryLimit < 0 {
				summaryLimit = 0
			}
		}
		summaryLines = summaryLines[:summaryLimit]
	}
	listAvail := contentAvail
	if !sideBySide {
		listAvail = contentAvail - len(summaryLines)
		if listAvail < 2 {
			listAvail = 2
		}
	}

	rowsAvail := listAvail - 1 // column header
	if rowsAvail < 1 {
		rowsAvail = 1
	}
	start, end := m.visibleRangeFor(len(flows), rowsAvail)
	rangeLine := start > 0 || end < len(flows)
	if rangeLine && rowsAvail > 1 {
		rowsAvail--
		start, end = m.visibleRangeFor(len(flows), rowsAvail)
	}
	if rangeLine && rowsAvail <= 1 {
		// Keep the row rather than the range indicator when only one row fits.
		rangeLine = false
	}

	var list strings.Builder
	if rangeLine {
		list.WriteString(dimStyle.Render(fmt.Sprintf("rows %d-%d of %d", start+1, end, len(flows))) + "\n")
	}
	header := []string{"Time", "Agent", "Endpoint", "Proto", "Class", "In/Out", "New"}
	list.WriteString("  " + headerStyle.Render(joinTrafficCells(header, widths)) + "\n")
	for i := start; i < end; i++ {
		f := flows[i]
		cells := joinTrafficCells(trafficRowCells(f, m.sessionStart), widths)
		if f.Classification == live.ClassInference && !f.InferenceDecoded {
			cells = meterWarnStyle.Render(cells)
		}
		prefix := "  "
		if i == selected {
			prefix = selectedStyle.Render("> ")
		}
		list.WriteString(prefix + cells + "\n")
	}

	summary := strings.Join(summaryLines, "\n")
	var out strings.Builder
	out.WriteString(headerStyle.Render("Traffic") + "\n")
	if sideBySide {
		combined := combineColumns(strings.TrimSuffix(list.String(), "\n"), summary, 2)
		out.WriteString(combined + "\n")
	} else {
		out.WriteString(list.String())
		if summary != "" {
			out.WriteString(summary + "\n")
		}
	}
	if m.showDetail && detail != "" {
		out.WriteString("\n")
		out.WriteString(detail)
	}
	lines := splitRenderedLines(out.String())
	for i := range lines {
		lines[i] = clipLineToWidth(lines[i], baseWidth)
	}
	return strings.Join(lines, "\n") + "\n"
}

func clipDetailLines(s string, width int) string {
	if width <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = truncateRequestCell(line, width)
	}
	return strings.Join(lines, "\n")
}
