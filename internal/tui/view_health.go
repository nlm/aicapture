package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nlm/aicapture/internal/live"
)

const (
	engineBundled = "aicapture probe"
	maxLogLines   = 500
)

// problem is something that limits what can be seen.
type problem struct {
	who   string
	text  string
	short string // for the home screen
}

// problems lists the most important first.
func (m Model) problems() (out []problem) {
	for _, e := range m.snap.engines {
		if e.State == "running" || e.State == "ok" || e.State == "disabled" {
			continue
		}
		switch {
		case e.Name == "inference":
			out = append(out, problem{"requests", "Not captured: " + e.Detail, "requests aren't captured: see Health"})
		case e.Name == "flow":
			out = append(out, problem{"traffic", "Not captured: " + e.Detail, "connections aren't captured: see Health"})
		case e.Name == "bundled":
			out = append(out, problem{engineBundled, "It can't run, so agents with their own TLS library can't be decoded: " + e.Detail, "the aicapture probe can't run: see Health"})
		case e.Name == "tls" && e.Detail != "":
			out = append(out, problem{"eCapture", "Programs that use the system's OpenSSL can't be decoded: " + e.Detail, "eCapture doesn't work: see Health"})
		}
	}
	running := func(name string) bool {
		return slices.ContainsFunc(m.snap.profiles, func(p live.ProfileStatus) bool { return p.Name == name && len(p.MatchedPIDs) > 0 })
	}
	for _, p := range m.snap.profiles {
		if p.Coverage == live.TrafficOnly && len(p.MatchedPIDs) > 0 && m.opts.Mode != "traffic" {
			out = append(out, problem{p.Name, "Requests, tokens and TTFT are unavailable. Connections and bytes are still shown.", p.Name + " can't be decoded: see Health"})
		}
	}
	stuck := map[string]int{}
	for _, f := range m.snap.flows {
		if f.Classification == live.ClassInference && !f.InferenceDecoded && f.BytesIn > 0 && f.LastSeen.Sub(f.FirstSeen) >= 30*time.Second && m.now.Sub(f.LastSeen) < 5*time.Minute {
			stuck[f.Agent]++
		}
	}
	for _, p := range m.snap.profiles {
		if n := stuck[p.Name]; n > 0 && p.Coverage == live.Decoded && running(p.Name) {
			out = append(out, problem{p.Name, count(n, "connection") + " to an inference API can't be read, probably because it was open before aicapture started. Restarting the agent helps.",
				p.Name + " is only partly decoded: see Health"})
		}
	}
	type loss struct {
		times int64
		last  time.Time
	}
	lost := map[string]*loss{}
	var missed, unwatched int64
	unknown := map[string]bool{}
	for _, op := range m.snap.ops {
		switch op.Code {
		case "unknown_endpoint":
			if !unknown[op.Agent+op.Message] {
				unknown[op.Agent+op.Message] = true
				out = append(out, problem{op.Agent, "Not all requests are recorded: " + op.Message + ".", "some requests of " + op.Agent + " aren't recorded: see Health"})
			}
		case "data_lost", "connection_unreadable":
			who := cmp.Or(op.Agent, unattributed)
			if lost[who] == nil {
				lost[who] = &loss{last: op.Time}
			}
			lost[who].times += max(1, op.Count)
		case "traffic_lost":
			missed += op.Count
		case "processes_unwatched":
			unwatched += op.Count
		}
	}
	names := make([]string, 0, len(lost))
	for name := range lost {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		l := lost[name]
		text := "Lost data once at " + formatClock(l.last) + "."
		if l.times > 1 {
			text = fmt.Sprintf("Lost data %s times, last at %s.", formatNumber(l.times), formatClock(l.last))
		}
		partial, all := 0, 0
		for _, r := range m.snap.requests {
			if cmp.Or(r.Agent, unattributed) == name && r.Finished {
				all++
				if incomplete(r) {
					partial++
				}
			}
		}
		switch {
		case partial == 1:
			text += fmt.Sprintf(" 1 of %s is incomplete and left out of averages.", count(all, "request"))
		case partial > 1:
			text += fmt.Sprintf(" %d of %s are incomplete and left out of averages.", partial, count(all, "request"))
		}
		out = append(out, problem{name, text, name + " lost data: see Health"})
	}
	if missed > 0 {
		out = append(out, problem{"traffic", formatNumber(missed) + " socket events were missed, so host names or connections can be missing.", "traffic events were missed: see Health"})
	}
	if unwatched > 0 {
		out = append(out, problem{"traffic", formatNumber(unwatched) + " processes aren't watched, because there are too many.", "some processes aren't watched: see Health"})
	}
	return out
}

func (m Model) warning() string {
	if p := m.problems(); len(p) > 0 {
		return p[0].short
	}
	return ""
}

type engineRow struct {
	name, covers string
	state        string
	bad          bool
	lost         int64
}

func (m Model) engineRows() []engineRow {
	lostBy := map[string]int64{} // by what reads the agent
	how := map[string]string{}
	var agents []string
	for _, p := range m.snap.profiles {
		how[p.Name] = p.How
		if len(p.MatchedPIDs) > 0 {
			agents = append(agents, p.Name)
		}
	}
	var missed int64
	for _, op := range m.snap.ops {
		switch op.Code {
		case "data_lost", "connection_unreadable":
			lostBy[how[op.Agent]] += max(1, op.Count)
		case "traffic_lost":
			missed += op.Count
		}
	}
	var out []engineRow
	bundled := -1
	var readable, unreadable []string
	for _, e := range m.snap.engines {
		row := engineRow{name: "eCapture " + e.Name, state: e.State, bad: e.State != "running" && e.State != "ok" && e.State != "disabled"}
		switch name, agent, _ := strings.Cut(e.Name, ":"); name {
		case "tls":
			row.covers, row.lost = "programs using the system OpenSSL", lostBy["eCapture, OpenSSL"]+lostBy[""]
		case "gnutls":
			row.covers = "programs using GnuTLS"
		case "gotls":
			row.name, row.covers, row.lost = "eCapture gotls", agent, lostBy["eCapture, Go TLS"]
		case "bundled":
			if bundled < 0 {
				bundled = len(out)
				row.name, row.lost = engineBundled, lostBy[engineBundled]
				out = append(out, row)
			}
			switch {
			case agent == "": // it can't run at all
				out[bundled].covers = e.Detail
			case row.bad:
				unreadable = append(unreadable, agent)
			default:
				readable = append(readable, agent)
				out[bundled].state, out[bundled].bad = e.State, false
			}
			continue
		case "flow":
			row.name, row.covers, row.lost = "traffic collector", "all "+count(len(agents), "running agent"), missed
			if len(agents) < 2 {
				row.covers = "all running agents"
			}
		case "inference":
			row.name = "request decoding"
		default:
			row.name = e.Name
		}
		if row.state == "ok" {
			row.state = "running"
		}
		if row.bad || e.State == "disabled" {
			row.covers = cmp.Or(e.Detail, row.covers)
		}
		out = append(out, row)
	}
	if bundled >= 0 && len(readable)+len(unreadable) > 0 {
		covers := strings.Join(readable, ", ")
		if len(unreadable) > 0 {
			covers = strings.TrimPrefix(covers+"; can't read "+strings.Join(unreadable, ", "), "; ")
		}
		out[bundled].covers = covers
	}
	return out
}

// log is what happened, newest first, without what isn't worth reading.
func (m Model) log() []live.OpEvent {
	words := parseFilter(m.filter)
	return slices.DeleteFunc(slices.Clone(m.snap.ops), func(op live.OpEvent) bool {
		return op.Code == "heartbeat" || op.Code == "answer_unread_end" || m.warningsOnly && op.Level != "warn" && op.Level != "error" ||
			!words.match(logSource(op), op.Level, logSource(op), op.Code, logText(op))
	})
}

func logSource(op live.OpEvent) string {
	if op.Agent != "" {
		return op.Agent
	}
	name, rest, _ := strings.Cut(op.Probe, ":")
	switch name {
	case "bundled":
		return cmp.Or(rest, "probe")
	case "gotls":
		return cmp.Or(rest[strings.LastIndexByte(rest, '/')+1:], name)
	case "flow":
		return "traffic"
	case "watch", "pipeline":
		return "capture"
	}
	return op.Probe
}

func logText(op live.OpEvent) string {
	switch op.Code {
	case "probe_started":
		return "probe attached: " + op.Message
	case "data_lost":
		if op.Bytes > 0 {
			return formatBytes(op.Bytes) + " missing from captured traffic"
		}
	case "unparsed":
		return fmt.Sprintf("not HTTP, ignored: %s (%d)", op.Message, op.Count)
	case "probe_skipped", "version_skipped", "probe_exited", "binary_changed", "probe_log":
		return strings.ReplaceAll(op.Code, "_", " ") + ": " + op.Message
	}
	return cmp.Or(op.Message, strings.ReplaceAll(op.Code, "_", " "))
}

func (m Model) drawHealth(f *frame) (scroll int) {
	page := newFrame(f.width, 10_000)
	space := 0
	if m.roomy() {
		space = 1
	}
	running, decoded := 0, 0
	for _, p := range m.snap.profiles {
		if len(p.MatchedPIDs) > 0 {
			running++
			if p.Coverage == live.Decoded {
				decoded++
			}
		}
	}
	summary := fmt.Sprintf("%d of %s fully decoded", decoded, count(running, "running agent")+map[bool]string{true: " is", false: " are"}[running == 1])
	if running == 0 {
		summary = "No agent is running"
	}
	right := dim("capturing since " + m.started.Local().Format("15:04"))
	if m.filter != "" {
		right = m.filterText()
	}
	if m.notice != "" {
		right = in(inkBlue, m.notice)
	}
	page.sides(txt(summary), right)
	page.blank(space)

	page.heading("Agents", nil)
	t := table{selected: -1, cols: []column{{title: "Agent", width: 11}, {title: "Running", width: 14}, {title: "Coverage", width: 15, min: 13}, {title: "How", width: 26, min: 18, drop: 1}, {title: "Why", width: 50, min: 12}}}
	profiles := slices.Clone(m.snap.profiles)
	rank := func(p live.ProfileStatus) int {
		switch {
		case len(p.MatchedPIDs) > 0:
			return 0
		case p.Installed:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(profiles, func(a, b live.ProfileStatus) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a.Name, b.Name))
	})
	for _, p := range profiles {
		if !p.Enabled {
			continue
		}
		state := []line{txt(p.Name), txt(count(len(p.MatchedPIDs), "process")), coverageText(p), txt(cmp.Or(p.How, none)), dim(cmp.Or(p.Why, none))}
		if p.Coverage == live.TrafficOnly {
			state[4] = txt(p.Why)
		}
		switch rank(p) {
		case 1:
			state[1] = dim("not running")
		case 2:
			state[1] = dim("not installed")
			state[2], state[3], state[4] = dim(none), dim(none), dim(none)
		}
		if rank(p) == 1 && p.Coverage == "" {
			state[2] = dim(none)
		}
		t.rows = append(t.rows, state)
	}
	t.draw(page, len(t.rows)+1)
	page.blank(space)

	page.heading("Needs attention", nil)
	problems := m.problems()
	for _, p := range problems {
		who := max(8, len(p.who)+3)
		for i, l := range wrap(clean(p.text), f.width-who) {
			head := gap(who)
			if i == 0 {
				head = span{text: clean(p.who) + strings.Repeat(" ", max(1, who-len(p.who))), ink: inkOrange, bold: true}
			}
			page.add(line{head, sp(l, inkText)})
		}
	}
	if len(problems) == 0 {
		page.add(dim("nothing"))
	}
	page.blank(space)

	page.heading("Capture engines", nil)
	t = table{selected: -1, cols: []column{{title: "Engine", width: 26, min: 18}, {title: "State", width: 12, min: 10}, {title: "Covers", width: 40, min: 16}, {title: "Lost data", width: 12, min: 10}}}
	for _, e := range m.engineRows() {
		state := in(inkBlue, e.state)
		if e.bad {
			state = in(inkOrange, e.state)
		} else if e.state == "disabled" {
			state = dim("off")
		}
		lost := txt("none")
		if e.lost > 0 {
			lost = in(inkOrange, count(int(e.lost), "time"))
		} else if e.state != "running" {
			lost = dim(none)
		}
		t.rows = append(t.rows, []line{txt(e.name), state, txt(e.covers), lost})
	}
	t.draw(page, len(t.rows)+1)
	if len(t.rows) == 0 {
		page.add(dim("starting"))
	}
	page.blank(space)

	title := dim("")
	if m.warningsOnly {
		title = in(inkOrange, "warnings only")
	}
	page.heading("Log", title)
	t = table{selected: -1, cols: []column{{title: "Time", width: 10, min: 9}, {title: "Level", width: 7, min: 6}, {title: "Source", width: 11, min: 10}, {title: "Message", width: 88, min: 20}}}
	log := m.log()
	for _, op := range log[:min(len(log), maxLogLines)] {
		level := dim(op.Level)
		switch op.Level {
		case "warn":
			level = in(inkOrange, op.Level)
		case "error":
			level = in(inkRed, op.Level)
		}
		t.rows = append(t.rows, []line{txt(formatClock(op.Time)), level, txt(logSource(op)), txt(logText(op))})
	}
	t.draw(page, len(t.rows)+1)
	if len(t.rows) == 0 {
		page.add(dim("nothing"))
	}

	scroll = max(0, min(m.cursors[screenHealth].index, len(page.rows)-f.height))
	for _, r := range page.rows[scroll:min(len(page.rows), scroll+f.height)] {
		f.add(r.line)
	}
	return scroll
}
