package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nlm/aicapture/internal/metrics"
)

// sessionRow is a session of an agent, or one of its subagents. The requests
// of a session include those of its subagents.
type sessionRow struct {
	agent
	metrics.Caller
	id    string // of the subagent, or the session
	depth int
	start time.Time
}

func (r sessionRow) key() string { return r.SessionID + "\x00" + r.SubagentID }

// sessions returns the ones used last first, each followed by its subagents
// in the order they started. Requests that name no session come last.
func (a agent) sessions() []sessionRow {
	rows := map[string]*sessionRow{}
	children := map[string][]*sessionRow{} // by the key of what started them
	var top []*sessionRow
	add := func(c metrics.Caller, r metrics.Record) {
		row := &sessionRow{Caller: c, id: cmp.Or(c.SubagentID, c.SessionID)}
		if known := rows[row.key()]; known != nil {
			row = known
		} else {
			rows[row.key()] = row
			if c.SubagentID == "" {
				top = append(top, row)
			}
		}
		row.requests = append(row.requests, r)
		row.start = r.StartedAt // the oldest comes last
		row.SubagentType = cmp.Or(row.SubagentType, c.SubagentType)
	}
	for _, r := range a.requests {
		add(metrics.Caller{SessionID: r.SessionID}, r)
		if r.SubagentID != "" {
			add(r.Caller, r)
		}
	}
	var subagents []*sessionRow
	for _, row := range rows {
		row.summarize()
		if row.SubagentID != "" {
			subagents = append(subagents, row)
		}
	}
	slices.SortFunc(subagents, func(a, b *sessionRow) int { return cmp.Or(a.start.Compare(b.start), strings.Compare(a.id, b.id)) })
	for _, row := range subagents {
		parent := row.SessionID + "\x00" + row.ParentID
		if rows[parent] == nil {
			parent = row.SessionID + "\x00" // it did nothing in the time window
		}
		children[parent] = append(children[parent], row)
	}
	slices.SortStableFunc(top, func(a, b *sessionRow) int {
		if (a.id == "") != (b.id == "") {
			return strings.Compare(b.id, a.id)
		}
		return b.requests[0].StartedAt.Compare(a.requests[0].StartedAt)
	})
	var out []sessionRow
	listed := map[*sessionRow]bool{}
	var list func(row *sessionRow, depth int)
	list = func(row *sessionRow, depth int) {
		if listed[row] {
			return
		}
		listed[row] = true
		row.depth = depth
		out = append(out, *row)
		for _, child := range children[row.key()] {
			list(child, depth+1)
		}
	}
	for _, row := range top {
		list(row, 0)
		for _, sub := range subagents { // whose parents form a circle
			if sub.SessionID == row.SessionID {
				list(sub, 1)
			}
		}
	}
	return out
}

// sessionCount is empty if the agent names no sessions.
func (a agent) sessionCount() string {
	sessions, subagents := map[string]bool{}, map[string]bool{}
	for _, r := range a.requests {
		if r.SessionID != "" {
			sessions[r.SessionID] = true
		}
		if r.SubagentID != "" {
			subagents[r.SessionID+"\x00"+r.SubagentID] = true
		}
	}
	switch {
	case len(sessions) == 0:
		return ""
	case len(subagents) == 0:
		return count(len(sessions), "session")
	}
	return count(len(sessions), "session") + ", " + count(len(subagents), "subagent")
}

var sessionColumns = []column{
	{title: "Session", width: 46, min: 18},
	{title: "Now", width: 13, min: 12},
	{title: "Started", width: 9, drop: 5},
	{title: "Requests", width: 9, right: true},
	{title: "TTFT p50", short: "TTFT", width: 9, min: 7, right: true, drop: 3},
	{title: "Tok/s", width: 7, right: true, drop: 4},
	{title: "Input (cached)", width: 16, right: true, drop: 6},
	{title: "Output", width: 8, right: true, drop: 1},
	{title: "Errors", short: "Err", width: 8, min: 6, right: true, drop: 2},
}

func subagentName(c metrics.Caller) string {
	return strings.TrimSpace(c.SubagentType + " " + c.SubagentID)
}

func (m Model) sessionName(r sessionRow) line {
	switch {
	case r.depth > 0:
		return line{sp(strings.Repeat("  ", min(r.depth, 5)-1)+"└ ", inkDim), sp(subagentName(r.Caller), inkText)}
	case r.id == "":
		return dim("no session named")
	}
	return line{bold(r.id)}
}

func (m Model) sessionNow(r sessionRow) line {
	switch {
	case r.streaming > 0:
		return in(inkBlue, fmt.Sprintf("%d streaming", r.streaming))
	case r.waiting > 0:
		return txt(fmt.Sprintf("%d waiting", r.waiting))
	}
	last := r.requests[0].StartedAt
	for _, q := range r.requests {
		if q.EndAt.After(last) {
			last = q.EndAt
		}
	}
	return dim(formatAgo(m.now.Sub(last)))
}

func (m Model) drawSessions(f *frame) (scroll int) {
	a, _ := m.view.agent(m.agent)
	m.crumbs(f, m.agent, join(line{bold("Sessions")}, txt(a.sessionCount()), m.shownFilter()))
	if m.roomy() {
		f.blank(1)
	}
	if a.sessionCount() == "" {
		if len(a.requests) == 0 {
			f.add(dim("no requests seen in the last " + formatWindow(m.window)))
		} else {
			f.add(dim(m.agent + " doesn't name its sessions in its requests."))
		}
		return 0
	}
	c := m.cursors[screenSessions]
	t := table{cols: sessionColumns, selected: c.index, scroll: c.scroll, onClick: onRow}
	for _, r := range m.sessions {
		t.rows = append(t.rows, []line{m.sessionName(r), m.sessionNow(r), txt(formatClock(r.start)), txt(formatNumber(int64(len(r.requests)))),
			seconds(r.ttft50), speed(r.tps50), r.usage.input(), r.usage.output(), m.errorRate(r.agent)})
	}
	note := 0
	if m.roomy() {
		note = 2
	}
	scroll, _ = t.draw(f, f.left()-note)
	if note > 0 {
		f.blank(1)
		f.add(dim("The numbers of a session include its subagents."))
	}
	return scroll
}

// openSession opens the requests of a session or subagent.
func (m Model) openSession(r sessionRow) Model {
	words := []string{agentPrefix + m.agent, sessionPrefix + cmp.Or(r.SessionID, noSession)}
	if r.SubagentID != "" {
		words = append(words, subagentPrefix+r.SubagentID)
	}
	m.cursors[screenRequests] = cursor{}
	return m.open(place{screen: screenRequests, filter: strings.Join(append(words, parseFilter(m.filter).words...), " ")})
}
