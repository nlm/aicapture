package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// shortcut is a key shown at the bottom of a screen, which can be clicked.
type shortcut struct{ key, text, press string }

var (
	keyEnter  = shortcut{"enter", "open", "enter"}
	keyEsc    = shortcut{"esc", "back", "esc"}
	keyFilter = shortcut{"/", "filter", "/"}
	keySort   = shortcut{"s", "sort", "s"}
	keyWindow = shortcut{"w", "window", "w"}
	keyPause  = shortcut{"p", "pause", "p"}
	keyHelp   = shortcut{"?", "help", "?"}
	keyQuit   = shortcut{"q", "quit", "q"}
)

func press(key string) func(Model) (Model, tea.Cmd) {
	return func(m Model) (Model, tea.Cmd) { return m.key(key) }
}

// roomy says whether there is space for blank lines and headings.
func (m Model) roomy() bool { return m.height >= 32 }

func (m Model) wide() bool { return m.width >= 100 }

// draw returns the whole screen, and how far its list is scrolled.
func (m Model) draw() (f *frame, scroll int) {
	f = newFrame(m.width, m.height)
	if m.width < minWidth || m.height < minHeight {
		f.add(txt("Too small for aicapture"), dim(fmt.Sprintf("needs %dx%d, is %dx%d", minWidth, minHeight, m.width, m.height)), dim("q quits"))
		return f, 0
	}
	m.drawTop(f)
	body := newFrame(m.width, m.height-len(f.rows)-2)
	if m.roomy() {
		body.height--
	}
	var keys []shortcut
	var note line
	switch why := m.unavailable(); {
	case m.help:
		m.drawHelp(body)
		keys = []shortcut{{"esc", "close", "esc"}, keyQuit}
	case why != "":
		body.blank(1)
		body.add(txt(why))
		keys = []shortcut{keyHelp, keyQuit}
	case m.request != "":
		scroll, note = m.drawRequest(body)
		keys = []shortcut{keyEsc, {"up/down", "scroll", ""}, {"n/p", "next/previous request", "n"}, {"v", "raw JSON", "v"}, keyHelp, keyQuit}
		if m.detail.raw {
			keys[3].text = "conversation"
		}
	case m.screen == screenSessions:
		scroll = m.drawSessions(body)
		keys = []shortcut{keyEsc, {"enter", "requests", "enter"}, keyFilter, keyWindow, keyPause, keyHelp, keyQuit}
	case m.screen == screenAgents && m.agent != "":
		m.drawAgent(body)
		keys = []shortcut{keyEsc, {"s", "sessions", "s"}, {"r", "requests", "r"}, {"t", "traffic", "t"}, keyWindow, keyHelp, keyQuit}
	case m.screen == screenAgents:
		scroll = m.drawAgents(body)
		keys = []shortcut{keyEnter, keyFilter, keySort, keyWindow, keyPause, keyHelp, keyQuit}
	case m.screen == screenRequests:
		scroll, note = m.drawRequests(body)
		keys = []shortcut{keyEnter, keyFilter, {"s", "sort column", "s"}, {"e", "errors only", "e"}, keyWindow, keyHelp, keyQuit}
		if m.errorsOnly {
			keys[3].text = "all requests"
		}
	case m.screen == screenTraffic:
		scroll = m.drawTraffic(body)
		keys = []shortcut{{"enter", "expand", "enter"}, {"g", "group by agent/destination/process", "g"}, keyFilter, keySort, keyHelp, keyQuit}
		if !m.wide() {
			keys[1].text = "group"
		}
	case m.screen == screenHealth:
		scroll = m.drawHealth(body)
		keys = []shortcut{{"/", "filter log", "/"}, {"l", "warnings only", "l"}, {"r", "check again", "r"}, keyHelp, keyQuit}
		if m.warningsOnly {
			keys[1].text = "whole log"
		}
	}
	if len(m.back) > 0 && m.request == "" && m.agent == "" {
		keys = append([]shortcut{keyEsc}, keys...)
	}
	f.below(body)
	f.blank(f.left() - 2)
	f.rule()
	if m.typing {
		f.sides(line{{text: "/", ink: inkBlue, bold: true}, sp(m.filter, inkText), {text: " ", reverse: true}}, dim("enter keeps it   esc cancels"))
		return f, scroll
	}
	m.drawKeys(f, keys, note)
	return f, scroll
}

func (m Model) drawKeys(f *frame, keys []shortcut, note line) {
	var l line
	type area struct {
		x0, x1 int
		press  string
	}
	var areas []area
	for _, k := range keys {
		x := l.width()
		w := len(k.key) + 1 + len(k.text)
		if x+w > f.width-note.width() {
			break
		}
		l = append(l, span{text: k.key, ink: inkBlue, bold: true}, sp(" "+k.text, inkDim), gap(3))
		if k.press != "" {
			areas = append(areas, area{x, x + w, k.press})
		}
	}
	f.sides(l, note)
	for _, a := range areas {
		f.click(a.x0, a.x1, press(a.press))
	}
}

func (m Model) drawTop(f *frame) {
	l := line{{text: "aicapture  ", ink: inkBlue, bold: true}}
	var starts [screenCount + 1]int
	for s, name := range screenNames {
		starts[s] = l.width()
		if screen(s) == m.screen || screen(s) == screenAgents && m.screen == screenSessions {
			l = append(l, span{text: " " + name + " ", ink: inkBlue, bold: true, reverse: true})
		} else {
			l = append(l, sp(" "+name+" ", inkText))
		}
	}
	starts[screenCount] = l.width()

	state := sp("live", inkDim)
	if m.paused {
		state = sp("paused", inkOrange)
	}
	right := line{sp(formatWindow(m.window), inkDim), gap(3), state, gap(3), sp(formatClock(m.now), inkDim)}
	if !m.roomy() && m.filter != "" && l.width()+2 < f.width {
		// The summary line that usually shows it isn't there.
		right = append(line{sp("filter: "+m.filter, inkOrange), gap(3)}, right[:3]...)
		right = right.fit(min(right.width(), f.width-l.width()-2), false)
	} else if l.width()+right.width()+2 > f.width {
		right = right[:3]
	}
	f.sides(l, right)
	for s := range screenCount {
		f.click(starts[s], starts[s+1], func(m Model) (Model, tea.Cmd) { return m.show(s), nil })
	}
	if m.roomy() {
		f.blank(1)
	}
}

func (m Model) filterText() line {
	if m.filter == "" {
		return dim("filter: none")
	}
	return in(inkOrange, "filter: "+m.filter)
}

func join(parts ...line) line {
	var out line
	for _, p := range parts {
		if len(p) == 0 {
			continue
		}
		if len(out) > 0 {
			out = append(out, gap(3))
		}
		out = append(out, p...)
	}
	return out
}

// crumbs shows the way to the current page.
func (m Model) crumbs(f *frame, from string, rest line) {
	head := line{sp(from, inkBlue), sp(" > ", inkDim)}
	f.sides(append(head, rest...), dim("esc back"))
	f.click(0, len(from), press("esc"))
	f.click(f.width-len("esc back"), f.width, press("esc"))
}

func (m Model) drawHelp(f *frame) {
	keys := newFrame(min(f.width, 62), f.height)
	keys.heading("Keys", nil)
	for _, k := range [][2]string{
		{"1 2 3 4, tab", "switch screens"},
		{"up down, j k, pgup pgdn", "move"},
		{"enter", "open, or expand"},
		{"esc", "go back, then clear the filter"},
		{"/", "filter: words that must all match"},
		{"", "agent:NAME shows one agent only,"},
		{"", "session:ID and subagent:ID too"},
		{"c", "clear the filter"},
		{"s, S", "sort by the next column, reverse"},
		{"w", "time window: 15m, 1h, 24h"},
		{"p, F7", "pause the display, not the capture"},
		{"r, t, s", "agent: requests, traffic, sessions"},
		{"e", "requests: errors only"},
		{"n, p, v", "request: next, previous, raw JSON"},
		{"g", "traffic: group differently"},
		{"l, r", "health: warnings only, check again"},
		{"q, ctrl+c", "quit"},
		{"mouse", "click tabs, rows and titles; scroll"},
		{"", "hold shift to select text"},
	} {
		keys.add(line{sp(k[0]+strings.Repeat(" ", max(1, 25-len(k[0]))), inkBlue), sp(k[1], inkText)})
	}
	words := newFrame(f.width-keys.width-4, f.height)
	if words.width >= 30 {
		words.heading("Words", nil)
		for _, w := range [][2]string{
			{"decoded", "requests can be read"},
			{"traffic only", "just connections and bytes"},
			{"incomplete", "part of it was missed"},
			{"TTFT", "time to first token"},
			{"p50, p95", "half, or 95%, are faster"},
			{"cached", "input read from a cache"},
			{"~", "estimated"},
		} {
			words.add(line{sp(fmt.Sprintf("%-14s", w[0]), inkBlue), sp(w[1], inkText)})
		}
		f.beside(4, keys, words)
		return
	}
	f.below(keys)
}
