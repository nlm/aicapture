package tui

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

var (
	titleStyle  = lipgloss.NewStyle().Bold(true)
	failedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	slowStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
)

func (m Model) View() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render(m.statusBar()))
	b.WriteString("\n")
	switch m.tab {
	case 0:
		b.WriteString(m.viewLive())
	case 1:
		b.WriteString(m.viewAggregate())
	case 2:
		b.WriteString(m.viewOps())
	}
	if m.err != nil {
		b.WriteString("\nerror: " + m.err.Error())
	}
	if m.filtering {
		b.WriteString("\nfilter: " + m.filterInput + "_")
	}
	return b.String()
}

func (m Model) statusBar() string {
	tabName := []string{"Live", "Aggregate", "Ops"}[m.tab]
	filter := m.filter
	if filter == "" {
		filter = "-"
	}
	parts := []string{
		"aicapture",
		"watch: " + m.watchAge(),
		"probes: " + m.probeStatuses(),
		tabName,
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
	ops := append([]store.OpEvent(nil), source...)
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

func (m Model) viewLive() string {
	reqs := m.sortedRequests()
	if len(reqs) == 0 {
		return "no requests in window\n"
	}
	var b strings.Builder
	b.WriteString("Time Provider/Model Process Mode Status TTFT TPS Total\n")
	for i, r := range reqs {
		line := formatLiveRow(r)
		if i == m.selected {
			line = "> " + line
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
		b.WriteString(detailView(reqs[idx]))
	}
	return b.String()
}

func aggSortValue(r store.AggregateRow, field string) float64 {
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

func (m Model) sortedAggregates() []store.AggregateRow {
	rows := append([]store.AggregateRow(nil), m.aggregates...)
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
	b.WriteString(fmt.Sprintf("Aggregate (sorted by %s)\n", sortFields[m.sortField]))
	if len(m.aggregates) == 0 {
		b.WriteString("no requests in window\n")
		return b.String()
	}
	b.WriteString("Provider Model Stream Count Err% TTFT p50 TTFT p95 Total p50 Total p95 TPS p50\n")
	for i, g := range m.sortedAggregates() {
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
		if i == m.selected {
			line = "> " + line
		} else {
			line = "  " + line
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func (m Model) viewOps() string {
	var b strings.Builder
	b.WriteString("Ops\n")
	if len(m.ops) == 0 {
		b.WriteString("no ops events\n")
		return b.String()
	}
	ops := append([]store.OpEvent(nil), m.ops...)
	sort.SliceStable(ops, func(i, j int) bool { return ops[i].Time.After(ops[j].Time) })
	b.WriteString("Time Level Probe Code Message\n")
	for i, op := range ops {
		ts := "-"
		if !op.Time.IsZero() {
			ts = op.Time.Local().Format("15:04:05")
		}
		line := fmt.Sprintf("%s %s %s %s %s", ts, op.Level, op.Probe, op.Code, op.Message)
		if i == m.selected {
			line = "> " + line
		} else {
			line = "  " + line
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}
