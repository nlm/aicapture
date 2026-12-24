package tui

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

var agentColumns = []column{
	{title: "Agent", width: 11, min: 10, sort: "agent"},
	{title: "Now", width: 12},
	{title: "Requests", width: 9, right: true, drop: 6, sort: "requests"},
	{title: "TTFT p50", short: "TTFT", width: 10, min: 7, right: true, drop: 2, sort: "ttft"},
	{title: "Tok/s", width: 7, right: true, drop: 4, sort: "speed"},
	{title: "Input (cached)", width: 16, right: true, drop: 7, sort: "input"},
	{title: "Output", width: 9, right: true, drop: 5, sort: "output"},
	{title: "Errors", short: "Err", width: 9, min: 7, right: true, drop: 3, sort: "errors"},
	{title: "Traffic/min", width: 13, right: true, drop: 1, sort: "traffic"},
	{width: 2},
	{title: "Coverage", width: 14},
}

func seconds(ms float64) line {
	return known(!math.IsNaN(ms), formatMS(ms))
}

func speed(tps float64) line {
	return known(!math.IsNaN(tps), strconv.FormatFloat(tps, 'f', 0, 64))
}

func coverageText(p live.ProfileStatus) line {
	switch p.Coverage {
	case live.Decoded:
		return in(inkBlue, "decoded")
	case live.TrafficOnly:
		return in(inkOrange, "traffic only")
	}
	return dim("no requests")
}

// doing says what the agent does right now.
func (m Model) doing(a agent) line {
	switch {
	case a.streaming > 0:
		return in(inkBlue, fmt.Sprintf("%d streaming", a.streaming))
	case a.waiting > 0:
		return txt(fmt.Sprintf("%d waiting", a.waiting))
	case a.unread > 0: // the log on the Health screen says why
		return in(inkOrange, "answering")
	case m.now.Sub(a.lastSeen) < 10*time.Second:
		return txt("active")
	case len(a.profile.MatchedPIDs) > 0:
		return dim("idle")
	}
	return dim("ended")
}

func (m Model) errorRate(a agent) line {
	rate := formatPercent(int64(a.errors), int64(a.finished))
	if a.errors*50 > a.finished {
		return in(inkRed, rate)
	}
	return known(a.finished > 0, rate)
}

func (m Model) agentRow(a agent) []line {
	requests := txt(formatNumber(int64(len(a.requests))))
	if len(a.requests) == 0 && a.trafficOnly() || m.opts.Mode == "traffic" {
		requests = dim(none)
	}
	return []line{
		{bold(a.name)}, m.doing(a), requests, seconds(a.ttft50), speed(a.tps50), a.usage.input(), a.usage.output(), m.errorRate(a),
		known(m.opts.Mode != "inference", formatBytes(a.lastMinute)), nil, coverageText(a.profile),
	}
}

func (m Model) drawAgents(f *frame) (scroll int) {
	if m.roomy() {
		var requests, failures int
		var u usage
		for _, a := range m.agents {
			requests += len(a.requests)
			failures += a.errors
			for _, r := range a.requests {
				u.add(r)
			}
		}
		right := in(inkOrange, m.warning())
		if m.filter != "" {
			right = m.filterText()
		}
		summary := join(txt(count(len(m.agents), "agent")), txt(count(requests, "request")), txt(count(failures, "error")))
		if u.anyIn || u.anyOut {
			summary = join(summary, txt(formatCount(u.in)+" in"), txt(formatCount(u.out)+" out"))
		}
		f.sides(summary, right)
		f.blank(1)
	}
	if len(m.agents) == 0 {
		m.drawNoAgents(f)
		return 0
	}
	t := table{cols: agentColumns, selected: m.cursors[screenAgents].index, scroll: m.cursors[screenAgents].scroll,
		sorted: cmp.Or(m.sorts[screenAgents].by, "requests"), onSort: onSort, onClick: onRow}
	for _, a := range m.agents {
		t.rows = append(t.rows, m.agentRow(a))
	}
	height := len(t.rows) + 1
	if f.left()-height < 16 {
		height = min(height, max(5, f.height/3))
	}
	scroll, _ = t.draw(f, height)

	a := m.agents[m.cursors[screenAgents].index]
	open := "enter opens"
	if m.wide() {
		open = "enter opens the full page"
	}
	if f.left() < 7 {
		return scroll
	}
	f.blank(1)
	if m.roomy() {
		f.blank(1)
	}
	f.heading(a.name, dim(open))
	f.click(f.width-len(open), f.width, press("enter"))

	dests := destinations(a.conns)
	lists := 1 + min(4, max(1, len(dests), len(a.requests)))
	spacing := 0
	if m.wide() {
		lists += 2
	}
	if m.roomy() {
		spacing = 1
	}
	bars := max(2, min(10, f.left()-2-spacing-lists))
	charts := []string{"ttft", "speed"}
	switch {
	case m.opts.Mode == "traffic":
		charts = []string{"traffic"}
	case m.opts.Mode != "inference" && m.wide():
		charts = append(charts, "traffic")
	}
	m.drawCharts(f, a, charts, bars+2, false)
	f.blank(spacing)
	m.drawLists(f, a, dests, false)
	return scroll
}

func (m Model) drawNoAgents(f *frame) {
	if m.filter != "" {
		f.add(txt("No agent matches this filter."), dim("c clears it"))
		return
	}
	f.add(txt("No agent is running."))
	names := ""
	for _, p := range m.snap.profiles {
		if p.Enabled {
			if names != "" {
				names += ", "
			}
			names += p.Name
		}
	}
	if names != "" {
		f.add(dim("Start one of these, and it shows up here: " + names))
	}
}

func (m Model) drawCharts(f *frame, a agent, which []string, height int, more bool) {
	space := 3
	if m.wide() {
		space = 4
	}
	since := "-" + formatWindow(m.window)
	var parts []*frame
	for i, name := range which {
		width := (f.width - space*(len(which)-1)) / len(which)
		if i == len(which)-1 {
			width = f.width - (width+space)*(len(which)-1)
		}
		n, _ := barCount(width)
		switch name {
		case "ttft":
			now := line{bold(formatMS(a.ttft50))}
			if more && !math.IsNaN(a.ttft50) {
				now = line{bold("p50 " + formatMS(a.ttft50) + "   p95 " + formatMS(a.ttft95))}
			}
			title := "Time to first token"
			if len(title)+now.width()+2 > width {
				title = "TTFT"
			}
			parts = append(parts, chart(title, now, a.speedHistory(m.now, m.window, n, func(r metrics.Record) *float64 { return r.TTFTMS }), inkBlue, since, width, height))
		case "speed":
			now := line{bold(speed(a.tps50).plain())}
			if more && !math.IsNaN(a.tps50) {
				now = line{bold("p50 " + speed(a.tps50).plain())}
			}
			parts = append(parts, chart("Output tokens/s", now, a.speedHistory(m.now, m.window, n, func(r metrics.Record) *float64 { return r.OutputTPS }), inkBlue, since, width, height))
		case "traffic":
			mib := float64(a.lastMinute) / (1 << 20)
			now := strconv.FormatFloat(mib, 'f', 1, 64)
			if mib > 0 && mib < 0.05 {
				now = "<0.1"
			}
			parts = append(parts, chart("Traffic, MiB/min", line{bold(now)}, a.trafficHistory(m.now, m.window, n), inkGray, since, width, height))
		}
	}
	f.beside(space, parts...)
}

// drawLists shows where an agent connects, and its latest requests. If page
// is set, they lead to the other screens.
func (m Model) drawLists(f *frame, a agent, dests []destination, page bool) {
	where := func(f *frame) {
		if m.wide() {
			var right line
			if page {
				right = dim("t opens Traffic")
			}
			f.heading("Where it connects", right)
			if page {
				f.click(f.width-len("t opens Traffic"), f.width, press("t"))
			}
		}
		t := table{selected: -1, cols: []column{
			{title: "Destination", width: 26, min: 14}, {title: "By", width: 8}, {title: "What", width: 14}, {title: "Conns", width: 6, right: true, drop: 1}, {title: "Bytes", width: 10, right: true},
		}}
		for _, d := range dests {
			t.rows = append(t.rows, []line{txt(d.host), txt(d.by), labelText(d.label), txt(formatNumber(int64(len(d.conns)))), txt(formatBytes(d.out + d.in))})
		}
		t.draw(f, f.left())
		if len(dests) == 0 {
			f.add(dim("no connections seen"))
		}
	}
	latest := func(f *frame) {
		if m.wide() {
			var right line
			if page {
				right = dim("r opens Requests")
			}
			f.heading("Latest requests", right)
			if page {
				f.click(f.width-len("r opens Requests"), f.width, press("r"))
			}
		}
		t := table{selected: -1, cols: []column{{title: "Time", width: 9}, {title: "Model", width: 18, min: 10}}}
		if page {
			t.cols = append(t.cols, column{title: "Total", width: 7, right: true}, column{width: 1}, column{title: "Status", width: 13})
		} else {
			t.cols = append(t.cols, column{title: "TTFT", width: 7, right: true}, column{title: "Total", width: 8, right: true})
		}
		for _, r := range a.requests[:min(len(a.requests), f.left())] {
			row := []line{txt(formatClock(r.StartedAt)), txt(cmp.Or(r.Model, none))}
			total := in(inkBlue, "live")
			if r.Finished {
				ms := value(r.TotalMS)
				total = known(!math.IsNaN(ms), formatTotal(ms))
			}
			if page {
				row = append(row, total, nil, statusText(r))
			} else {
				row = append(row, seconds(value(r.TTFTMS)), total)
			}
			t.rows = append(t.rows, row)
		}
		t.onClick = func(m Model, i int) (Model, tea.Cmd) { return m.openRequest(a.requests[i].ExchangeID), nil }
		t.draw(f, f.left())
		if len(t.rows) == 0 {
			f.add(dim("none seen"))
		}
	}
	switch {
	case m.wide() && m.opts.Mode != "traffic" && m.opts.Mode != "inference":
		left := newFrame((f.width-4)*3/5, f.left())
		right := newFrame(f.width-4-left.width, f.left())
		where(left)
		latest(right)
		f.beside(4, left, right)
	case m.opts.Mode == "inference":
		g := newFrame(f.width, f.left())
		latest(g)
		f.below(g)
	default:
		g := newFrame(f.width, f.left())
		where(g)
		f.below(g)
	}
}

func (m Model) drawAgent(f *frame) {
	a, ok := m.view.agent(m.agent)
	if !ok {
		a = agent{name: m.agent, ttft50: math.NaN(), ttft95: math.NaN(), tps50: math.NaN()}
		for _, p := range m.snap.profiles {
			if p.Name == m.agent {
				a.profile = p
			}
		}
	}
	running := "not running"
	if n := len(a.profile.MatchedPIDs); n > 0 {
		running = count(n, "process")
	}
	m.crumbs(f, "Agents", join(line{bold(a.name)}, dim(running), coverageText(a.profile), txt(a.sessionCount()), m.shownFilter()))
	if m.roomy() {
		f.blank(1)
	}
	stat := func(title string, l line) *frame {
		s := newFrame(f.width/4, 2)
		s.add(dim(title), l)
		return s
	}
	failures := dim("")
	if a.errors > 0 {
		failures = in(inkRed, count(a.errors, "error"))
	}
	requests, traffic := bold(formatNumber(int64(len(a.requests)))), line{bold(formatBytes(a.lastMinute)), sp("/min", inkDim)}
	if m.opts.Mode == "traffic" || a.trafficOnly() && len(a.requests) == 0 {
		requests = sp("not decoded", inkOrange)
	}
	if m.opts.Mode == "inference" {
		traffic = dim("not watched")
	}
	input, output := dim(none), dim(none)
	if a.usage.anyIn {
		input = line{bold(formatCount(a.usage.in)), sp(a.usage.cachedShare("  ", " cached"), inkDim)}
	}
	if a.usage.anyOut {
		output = line{bold(a.usage.output().plain())}
	}
	f.beside(0, stat("Requests", append(line{requests, gap(2)}, failures...)), stat("Input", input), stat("Output", output), stat("Traffic", traffic))
	if m.roomy() {
		f.blank(1)
	}

	models := byModel(a.requests)
	dests := destinations(a.conns)
	modelRows := min(len(models), 4)
	if !m.roomy() {
		modelRows = min(modelRows, 2)
	}
	below := 1 + min(4, max(1, len(dests), len(a.requests)))
	if modelRows > 0 {
		below += modelRows + 1
	}
	if m.roomy() {
		below += 4
	}
	if m.wide() {
		below += 2
	}
	charts := []string{"ttft", "speed"}
	if m.opts.Mode == "traffic" || a.trafficOnly() && len(a.requests) == 0 {
		charts = []string{"traffic"}
	}
	m.drawCharts(f, a, charts, 2+max(2, min(10, f.left()-2-below)), true)
	if modelRows > 0 {
		if m.roomy() {
			f.blank(1)
			f.heading("Models", nil)
		}
		t := table{selected: -1, cols: []column{
			{title: "Model", width: 24, min: 14}, {title: "Requests", width: 10, min: 9, right: true}, {title: "TTFT p50", width: 11, min: 9, right: true},
			{title: "Tok/s", width: 9, min: 7, right: true}, {title: "Input", width: 10, min: 8, right: true}, {title: "Output", width: 10, min: 8, right: true, drop: 1}, {title: "Errors", width: 9, min: 7, right: true, drop: 2},
		}}
		for _, g := range models {
			failures := txt(formatNumber(int64(g.errors)))
			if g.errors > 0 {
				failures = in(inkRed, failures.plain())
			}
			t.rows = append(t.rows, []line{txt(cmp.Or(g.name, none)), txt(formatNumber(int64(len(g.requests)))), seconds(g.ttft50), speed(g.tps50), known(g.usage.anyIn, formatCount(g.usage.in)), g.usage.output(), failures})
		}
		t.draw(f, modelRows+1)
	}
	if m.roomy() {
		f.blank(1)
	}
	m.drawLists(f, a, dests, true)
}

func (m Model) shownFilter() line {
	if m.filter == "" || !m.roomy() {
		return nil
	}
	return m.filterText()
}

// byModel returns the most used model first. It reuses agent for its sums.
func byModel(requests []metrics.Record) []agent {
	var out []agent
	for _, r := range requests {
		i := slices.IndexFunc(out, func(g agent) bool { return g.name == r.Model })
		if i < 0 {
			i = len(out)
			out = append(out, agent{name: r.Model})
		}
		out[i].requests = append(out[i].requests, r)
	}
	for i := range out {
		out[i].summarize()
	}
	slices.SortStableFunc(out, func(a, b agent) int { return cmp.Compare(len(b.requests), len(a.requests)) })
	return out
}
