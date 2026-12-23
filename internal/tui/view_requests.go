package tui

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/nlm/aicapture/internal/metrics"
)

var requestColumns = []column{
	{title: "Time", width: 9, sort: "time"},
	{title: "Agent", width: 9, sort: "agent"},
	{title: "Model", width: 17, min: 12, sort: "model"},
	{title: "Status", width: 16, min: 15, sort: "status"},
	{title: "Waiting, then generating", short: "Duration", width: 28, min: 12, drop: 6, sort: "total"},
	{title: "TTFT", width: 7, right: true, drop: 1, sort: "ttft"},
	{title: "Total", width: 7, right: true, sort: "total"},
	{title: "Tok/s", width: 6, right: true, drop: 3, sort: "speed"},
	{title: "Input (cached)", width: 15, right: true, drop: 5, sort: "input"},
	{title: "Out", width: 6, right: true, drop: 2, sort: "output"},
}

var statusNames = map[int]string{
	400: "bad request", 401: "unauthorized", 403: "forbidden", 404: "not found", 408: "timeout", 413: "too large", 422: "rejected",
	429: "rate limit", 500: "server error", 502: "bad gateway", 503: "unavailable", 504: "timeout", 529: "overloaded",
}

func statusText(r metrics.Record) line {
	switch {
	case !r.Finished && !r.FirstTokenAt.IsZero():
		return in(inkBlue, "streaming")
	case !r.Finished:
		return txt("waiting")
	case incomplete(r):
		return in(inkOrange, "incomplete")
	case r.Status >= 400:
		return in(inkRed, strings.TrimSpace(strconv.Itoa(r.Status)+" "+statusNames[r.Status]))
	case r.Error == "incomplete":
		return in(inkRed, "cut off")
	case r.Error != "":
		return in(inkRed, r.Error)
	case r.Status == 0:
		return dim("done")
	}
	return dim(strconv.Itoa(r.Status))
}

func (m Model) listedRequests() []metrics.Record {
	if !m.errorsOnly {
		return slices.Clone(m.view.requests)
	}
	var out []metrics.Record
	for _, r := range m.view.requests {
		if failed(r) {
			out = append(out, r)
		}
	}
	return out
}

// phases splits a request's duration. Without a first token it is all waiting.
func (m Model) phases(r metrics.Record) (waiting, generating float64) {
	total := totalMS(r, m.now)
	first := value(r.TTFTMS)
	switch {
	case math.IsNaN(total) && math.IsNaN(first):
		return 0, 0
	case math.IsNaN(total):
		return first, max(0, value(r.GenerationMS))
	case math.IsNaN(first):
		return total, 0
	}
	first = min(first, total)
	return first, total - first
}

func (m Model) durationBar(r metrics.Record, longest float64, width int) line {
	waiting, generating := m.phases(r)
	if math.IsNaN(generating) {
		generating = 0
	}
	if waiting+generating <= 0 || longest <= 0 {
		return nil
	}
	cells := func(ms float64) int {
		if ms <= 0 {
			return 0
		}
		return max(1, int(math.Round(ms/longest*float64(width))))
	}
	c := inkBlue
	if incomplete(r) {
		c = inkOrange
	}
	w, g := cells(waiting), cells(generating)
	if w+g > width {
		g = max(0, width-w)
	}
	return line{{text: strings.Repeat("─", min(w, width)), ink: inkWait}, {text: strings.Repeat("━", g), ink: c, bold: true}}
}

func (m Model) requestRow(r metrics.Record, longest float64, barWidth int) []line {
	ms := totalMS(r, m.now)
	total := known(!math.IsNaN(ms), formatTotal(ms))
	if !r.Finished {
		total = dim(total.plain())
	}
	var u usage
	u.add(r)
	input := u.input()
	if u.anyIn {
		input = txt(formatTokens(u.in) + u.cachedShare(" (", ")"))
	}
	return []line{
		txt(formatClock(r.StartedAt)), txt(r.Agent), txt(cmp.Or(r.Model, none)), statusText(r), m.durationBar(r, longest, barWidth),
		seconds(value(r.TTFTMS)), total, speed(value(r.OutputTPS)), input, u.output(),
	}
}

func (m Model) drawRequests(f *frame) (scroll int, note line) {
	c := m.cursors[screenRequests]
	by := cmp.Or(m.sorts[screenRequests].by, "time")
	if m.roomy() {
		var running, finished, failures, partial int
		for _, r := range m.view.requests {
			switch {
			case !r.Finished:
				running++
				continue
			case failed(r):
				failures++
			case incomplete(r):
				partial++
			}
			finished++
		}
		how := map[bool]string{false: "newest first", true: "oldest first"}[m.sorts[screenRequests].reverse]
		if by != "time" {
			title := by
			for _, c := range requestColumns {
				if c.sort == by { // the last one, as the bar shows the total too
					title = c.title
				}
			}
			how = "by " + title
		}
		parts := []line{txt(fmt.Sprintf("%s finished, %s", formatNumber(int64(finished)), how))}
		if running > 0 {
			parts = append(parts, in(inkBlue, fmt.Sprintf("%d live", running)))
		}
		if failures > 0 {
			parts = append(parts, in(inkRed, count(failures, "error")))
		}
		if partial > 0 {
			parts = append(parts, in(inkOrange, fmt.Sprintf("%d incomplete", partial)))
		}
		if m.errorsOnly {
			parts = append(parts, in(inkOrange, "showing errors only"))
		}
		f.sides(join(parts...), m.filterText())
		f.blank(1)
	}
	missing := m.unlisted()
	height := f.left()
	if missing != "" {
		height = max(3, height-2)
	}
	// The bars are drawn to the scale of what is visible.
	visible, widths := layout(requestColumns, f.width)
	barWidth := 0
	if at := slices.Index(visible, 4); at >= 0 {
		barWidth = widths[at] - 2
	}
	from := window(len(m.requests), height-1, c.scroll, c.index)
	longest := 0.0
	for _, r := range m.requests[from:min(len(m.requests), from+height-1)] {
		waiting, generating := m.phases(r)
		if sum := waiting + generating; sum > longest {
			longest = sum
		}
	}
	t := table{cols: requestColumns, selected: c.index, scroll: c.scroll, sorted: by, onSort: onSort, onClick: onRow, rows: make([][]line, len(m.requests))}
	for i := from; i < min(len(m.requests), from+height-1); i++ {
		t.rows[i] = m.requestRow(m.requests[i], longest, barWidth)
	}
	from, to := t.draw(f, height)
	if len(m.requests) == 0 {
		switch {
		case m.errorsOnly:
			f.add(dim("no errors"))
		case m.filter != "":
			f.add(dim("no request matches this filter; c clears it"))
		default:
			f.add(dim("no requests seen in the last " + formatWindow(m.window)))
		}
	} else {
		note = dim(fmt.Sprintf("%d-%d of %s", from+1, to, formatNumber(int64(len(m.requests)))))
	}
	if missing != "" {
		f.blank(1)
		f.add(in(inkOrange, missing))
	}
	return from, note
}

// unlisted names the agents whose requests can't be shown.
func (m Model) unlisted() string {
	so := ", so aicapture sees connections but not requests."
	if !m.wide() {
		so = "."
	}
	var names []string
	for _, a := range m.view.agents {
		if a.trafficOnly() && len(a.requests) == 0 {
			names = append(names, a.name)
		}
	}
	slices.Sort(names)
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0] + " isn't listed: its traffic can't be decoded" + so
	}
	return strings.Join(names, ", ") + " aren't listed: their traffic can't be decoded" + so
}
