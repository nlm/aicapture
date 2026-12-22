package tui

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// node is a visible row of the traffic tree.
type node struct {
	key      string
	level    int
	group    bool // can be opened
	open     bool
	label    string
	note     string
	by       string
	what     line
	conns    int
	out, in  int64
	lastSeen time.Time
}

// groupings are what the g key goes through.
var groupings = []struct{ title, short string }{
	{"Agent and destination", "Agent"},
	{"Destination and agent", "Destination"},
	{"Process and destination", "Process"},
}

var trafficColumns = []column{
	{width: 42, min: 26, sort: "name"},
	{title: "By", width: 10, min: 9, drop: 3},
	{title: "What", width: 24, min: 13},
	{title: "Conns", width: 7, right: true, drop: 4, sort: "conns"},
	{title: "Sent", width: 11, min: 10, right: true, sort: "sent"},
	{title: "Received", width: 11, min: 10, right: true, sort: "received"},
	{title: "Last seen", short: "Seen", width: 11, min: 9, right: true, drop: 1, sort: "seen"},
}

// processName says which program of which agent it is.
func processName(d destination) string {
	if d.by == d.agent {
		return d.agent
	}
	return d.agent + " > " + d.by
}

func (m Model) buildTree() []node {
	type group struct {
		node
		parts []destination
	}
	var groups []*group
	trafficOnly := map[string]bool{}
	for _, a := range m.view.agents {
		trafficOnly[a.name] = a.trafficOnly()
	}
	for _, d := range destinations(m.view.conns) {
		name := [...]string{d.agent, d.host, processName(d)}[m.grouping]
		i := slices.IndexFunc(groups, func(g *group) bool { return g.label == name })
		if i < 0 {
			i = len(groups)
			groups = append(groups, &group{node: node{key: name, group: true, label: name}})
			if m.grouping == 1 {
				groups[i].what = d.what(trafficOnly[d.agent], !m.wide())
			}
		}
		g := groups[i]
		g.parts = append(g.parts, d)
		g.conns += len(d.conns)
		g.out += d.out
		g.in += d.in
		if d.lastSeen.After(g.lastSeen) {
			g.lastSeen = d.lastSeen
		}
	}
	nodes := make([]node, len(groups))
	parts := map[string][]destination{}
	for i, g := range groups {
		nodes[i] = g.node
		parts[g.key] = g.parts
	}
	var out []node
	s := m.sorts[screenTraffic]
	for _, top := range sortNodes(nodes, s) {
		top.open = !m.unfolded[top.key]
		out = append(out, top)
		if !top.open {
			continue
		}
		var inner []node
		conns := map[string][]connection{}
		for _, d := range parts[top.key] {
			n := node{key: top.key + "\x00" + destinationKey(d.conns[0]), level: 1, group: true, label: d.host, by: d.by, what: d.what(trafficOnly[d.agent], !m.wide()),
				conns: len(d.conns), out: d.out, in: d.in, lastSeen: d.lastSeen}
			if m.grouping == 1 {
				n.label, n.what = d.agent, nil
			}
			inner = append(inner, n)
			conns[n.key] = d.conns
		}
		for _, n := range sortNodes(inner, s) {
			n.open = m.unfolded[n.key]
			out = append(out, n)
			if !n.open {
				continue
			}
			var leaves []node
			for _, c := range conns[n.key] {
				leaf := node{key: n.key + "\x00" + c.FlowID, level: 2, label: c.RemoteAddr, note: fmt.Sprintf("  pid %d", c.PID), by: c.by, conns: -1, out: c.out, in: c.in, lastSeen: c.LastSeen}
				if c.Protocol != "" && c.Protocol != "tcp" {
					leaf.note = "  " + c.Protocol + leaf.note
				}
				leaves = append(leaves, leaf)
			}
			slices.SortStableFunc(leaves, func(a, b node) int { return b.lastSeen.Compare(a.lastSeen) })
			out = append(out, sortNodes(leaves, s)...)
		}
	}
	return out
}

func sortNodes(list []node, s sorting) []node {
	switch s.by {
	case "", "bytes":
		if len(list) == 0 || list[0].level < 2 || s.reverse {
			order(list, s.reverse, func(n node) float64 { return float64(n.out + n.in) })
		}
	case "name":
		orderText(list, s.reverse, func(n node) string { return n.label })
	default:
		order(list, s.reverse, func(n node) float64 {
			switch s.by {
			case "conns":
				return float64(n.conns)
			case "sent":
				return float64(n.out)
			case "received":
				return float64(n.in)
			}
			return float64(n.lastSeen.UnixMilli())
		})
	}
	return list
}

func (m Model) nodeRow(n node) []line {
	mark := "  "
	if n.group {
		mark = "+ "
		if n.open {
			mark = "- "
		}
	}
	ago := formatAgo(m.now.Sub(n.lastSeen))
	conns := ""
	if n.conns >= 0 {
		conns = formatNumber(int64(n.conns))
	}
	cells := []string{conns, formatBytes(n.out), formatBytes(n.in), ago}
	style := func(s string) line { return txt(s) }
	switch n.level {
	case 0:
		style = func(s string) line { return line{bold(s)} }
	case 2:
		style = dim
	}
	name := append(line{gap(n.level * 2), {text: mark, ink: inkBlue, bold: true}}, style(n.label+n.note)...)
	row := []line{name, style(n.by), n.what}
	for _, c := range cells {
		row = append(row, style(c))
	}
	return row
}

func (m Model) drawTraffic(f *frame) (scroll int) {
	var total int64
	for _, c := range m.view.conns {
		total += c.out + c.in
	}
	if m.roomy() {
		f.sides(join(txt(count(len(m.view.conns), "connection")), txt(formatBytes(total)+" in "+formatWindow(m.window))), m.filterText())
		f.blank(1)
	}
	cols := slices.Clone(trafficColumns)
	cols[0].title, cols[0].short = groupings[m.grouping].title, groupings[m.grouping].short
	t := table{cols: cols, selected: m.cursors[screenTraffic].index, scroll: m.cursors[screenTraffic].scroll, sorted: m.sorts[screenTraffic].by, onSort: onSort, onClick: onRow}
	for _, n := range m.tree {
		t.rows = append(t.rows, m.nodeRow(n))
	}
	if len(m.tree) == 0 {
		t.draw(f, 1)
		if m.filter != "" {
			f.add(dim("no connection matches this filter; c clears it"))
		} else {
			f.add(dim("no connections seen in the last " + formatWindow(m.window)))
		}
		return 0
	}
	panels := 0
	if m.roomy() {
		panels = 8
	}
	height := min(len(t.rows)+1, f.left()-panels)
	scroll, _ = t.draw(f, height)
	if panels == 0 {
		return scroll
	}
	f.blank(1)
	if !m.wide() {
		g := newFrame(f.width, f.left())
		m.drawKinds(g)
		f.below(g)
		return scroll
	}
	left := newFrame((f.width-4)/2, f.left())
	right := newFrame(f.width-4-left.width, f.left())
	m.drawKinds(left)
	m.drawNew(right)
	f.beside(4, left, right)
	return scroll
}

func (m Model) drawKinds(f *frame) {
	f.heading("By kind of destination", nil)
	sums := map[string]int64{}
	for _, c := range m.view.conns {
		sums[cmp.Or(c.Destination, "other")] += c.out + c.in
	}
	type kind struct {
		name  string
		bytes int64
	}
	var kinds []kind
	for name, n := range sums {
		kinds = append(kinds, kind{name, n})
	}
	slices.SortFunc(kinds, func(a, b kind) int {
		return cmp.Or(cmp.Compare(b.bytes, a.bytes), strings.Compare(a.name, b.name))
	})
	width := f.width - 18 - 11
	for _, k := range kinds {
		c := inkGray
		switch k.name {
		case "inference":
			c = inkBlue
		case "telemetry":
			c = inkOrange
		}
		w := 0
		if k.bytes > 0 {
			w = max(1, int(math.Round(float64(k.bytes)/float64(kinds[0].bytes)*float64(width))))
		}
		bar := line{{text: strings.Repeat("▇", max(0, w)), ink: c}}
		name := strings.ReplaceAll(k.name, "_", " ")
		f.add(append(append(txt(name).fit(18, false), bar.fit(width, false)...), txt(formatBytes(k.bytes)).fit(11, true)...))
	}
}

// drawNew lists destinations that weren't used before. What an agent was
// connected to when aicapture started doesn't count as new.
func (m Model) drawNew(f *frame) {
	f.heading("New in the last "+longWindow(m.window), nil)
	var fresh []destination
	first := func(d destination) time.Time { return m.view.known[destinationKey(d.conns[0])] }
	for _, d := range destinations(m.view.conns) {
		if at := first(d); at.After(m.now.Add(-m.window)) && at.After(m.started.Add(30*time.Second)) {
			fresh = append(fresh, d)
		}
	}
	slices.SortStableFunc(fresh, func(a, b destination) int { return first(b).Compare(first(a)) })
	for _, d := range fresh {
		f.sides(line{sp(d.host, inkText), gap(3), sp(processName(d), inkDim)}, dim("first seen "+first(d).Local().Format("15:04")))
		f.click(0, f.width, func(m Model) (Model, tea.Cmd) {
			m.filter = d.host
			return m, nil
		})
	}
	if len(fresh) == 0 {
		f.add(dim("nothing new"))
	}
}

func longWindow(d time.Duration) string {
	switch {
	case d == time.Hour:
		return "hour"
	case d > time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%d hours", d/time.Hour)
	case d > time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return formatWindow(d)
}
