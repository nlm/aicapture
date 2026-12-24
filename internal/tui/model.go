// Package tui shows live what the agents on this machine do.
package tui

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/nlm/aicapture/internal/metrics"
)

type Options struct {
	Since           time.Duration // initial time window
	Now             func() time.Time
	Mode            string // all, inference or traffic
	CapturePayloads bool
	Recheck         func() // looks again for agents that can't be read
}

type screen int

const (
	screenAgents screen = iota
	screenRequests
	screenTraffic
	screenHealth
	screenCount // of those with a tab

	screenSessions = screenCount // opens from the page of an agent
	allScreens     = screenCount + 1
)

var screenNames = [screenCount]string{"Agents", "Requests", "Traffic", "Health"}

// place is where the user is. Esc returns to earlier ones.
type place struct {
	screen  screen
	agent   string // whose page is open
	request string // whose page is open
	filter  string
}

// cursor is a position in a list. It stays with its entry when others come
// and go. At the top it has no key, and stays there.
type cursor struct {
	key    string
	index  int
	scroll int
}

type sorting struct {
	by      string
	reverse bool
}

type Model struct {
	place
	back []place

	ds      DataSource
	opts    Options
	theme   *theme
	dark    bool
	noColor bool
	width   int
	height  int

	now     time.Time
	started time.Time
	window  time.Duration
	paused  bool
	help    bool
	notice  string
	noticed time.Time

	typing       bool
	filterBefore string

	cursors      [allScreens]cursor
	sorts        [allScreens]sorting
	errorsOnly   bool
	warningsOnly bool
	grouping     int
	unfolded     map[string]bool // that differ from how they start

	snap     snapshot
	view     view
	agents   []agent          // sorted
	requests []metrics.Record // sorted
	tree     []node           // visible
	sessions []sessionRow     // of the open agent

	detail detail
	drawn  *frame
}

type (
	tickMsg time.Time
	dataMsg snapshot
)

var windows = []time.Duration{15 * time.Minute, time.Hour, 24 * time.Hour}

const (
	minWidth  = 50
	minHeight = 12
)

func NewModel(ds DataSource, opts Options) Model {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	m := Model{ds: ds, opts: opts, dark: true, window: opts.Since, unfolded: map[string]bool{}}
	if m.window <= 0 {
		m.window = windows[0]
	}
	m.now = opts.Now()
	m.started = m.now
	m.theme = newTheme(m.dark, m.noColor)
	return m.update()
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(m.loadCmd(), tick(), tea.RequestBackgroundColor)
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m Model) loadCmd() tea.Cmd {
	ds := m.ds
	return func() tea.Msg { return dataMsg(load(ds)) }
}

func (m Model) View() tea.View {
	v := tea.NewView("")
	if m.width > 0 && m.height > 0 {
		v.SetContent(m.drawn.render(m.theme))
	}
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "aicapture"
	return v
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.BackgroundColorMsg:
		m.dark = msg.IsDark()
		m.theme = newTheme(m.dark, m.noColor)
	case tea.ColorProfileMsg:
		m.noColor = msg.Profile <= colorprofile.ASCII
		m.theme = newTheme(m.dark, m.noColor)
	case tickMsg:
		if m.paused {
			return m, tick()
		}
		m.now = m.opts.Now()
		if m.now.Sub(m.noticed) > 3*time.Second {
			m.notice = ""
		}
		return m.redraw(), tea.Batch(m.loadCmd(), tick())
	case dataMsg:
		if m.paused && m.snap.profiles != nil {
			return m, nil
		}
		m.snap = snapshot(msg)
	case tea.PasteMsg:
		if m.typing {
			m.filter += clean(msg.Content)
		}
	case tea.KeyPressMsg:
		m, cmd = m.keyPress(msg)
	case tea.MouseWheelMsg:
		switch msg.Button {
		case tea.MouseWheelUp:
			m = m.move(-3)
		case tea.MouseWheelDown:
			m = m.move(3)
		}
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return m, nil
		}
		for _, z := range slices.Backward(m.drawn.zones) {
			if z.y == msg.Y && msg.X >= z.x0 && msg.X < z.x1 {
				m, cmd = z.click(m)
				break
			}
		}
	default:
		return m, nil
	}
	return m.update(), cmd
}

func (m Model) keyPress(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	key := msg.String()
	if key == "ctrl+c" {
		return m, tea.Quit
	}
	if m.typing {
		return m.typeFilter(key, msg.Text), nil
	}
	return m.key(key)
}

func (m Model) typeFilter(key, text string) Model {
	switch key {
	case "enter":
		m.typing = false
	case "esc":
		m.typing, m.filter = false, m.filterBefore
	case "backspace":
		if r := []rune(m.filter); len(r) > 0 {
			m.filter = string(r[:len(r)-1])
		}
	case "ctrl+u":
		m.filter = ""
	default:
		m.filter += clean(text)
	}
	return m
}

// key does what a key does while no text is being typed.
func (m Model) key(key string) (Model, tea.Cmd) {
	switch key {
	case "q", "f10":
		return m, tea.Quit
	case "?", "f1":
		m.help = !m.help
		return m, nil
	}
	if m.help {
		if key == "esc" || key == "enter" {
			m.help = false
		}
		return m, nil
	}
	switch key {
	case "esc":
		if n := len(m.back); n > 0 {
			m.place, m.back = m.back[n-1], m.back[:n-1]
		} else if m.filter != "" {
			m.filter = ""
		}
	case "1", "2", "3", "4":
		return m.show(screen(key[0] - '1')), nil
	case "tab", "f2":
		return m.show((m.screen + 1) % screenCount), nil
	case "shift+tab":
		return m.show((m.screen + screenCount - 1) % screenCount), nil
	case "/", "f4":
		if m.request == "" {
			m.typing, m.filterBefore = true, m.filter
		}
	case "c":
		m.filter = ""
	case "w", "f6":
		m.window = nextWindow(m.window)
	case "f7":
		return m.pause()
	case "f5":
		m.now = m.opts.Now()
		m.snap = load(m.ds)
	case "up", "k":
		return m.move(-1), nil
	case "down", "j":
		return m.move(1), nil
	case "pgup":
		return m.move(-max(1, m.height/2)), nil
	case "pgdown", "space":
		return m.move(max(1, m.height/2)), nil
	case "home":
		return m.move(-math.MaxInt32), nil
	case "end":
		return m.move(math.MaxInt32), nil
	case "f3":
		return m.screenKey("s")
	case "f8":
		return m.screenKey("enter")
	default:
		return m.screenKey(key)
	}
	return m, nil
}

// screenKey handles the keys that mean something on one screen only.
func (m Model) screenKey(key string) (Model, tea.Cmd) {
	if m.unavailable() != "" {
		return m, nil
	}
	switch {
	case m.request != "":
		switch key {
		case "n":
			return m.nextRequest(1), nil
		case "p":
			return m.nextRequest(-1), nil
		case "v":
			m.detail.raw = !m.detail.raw
			m.detail.scroll = 0
		}
		return m, nil
	case key == "p":
		return m.pause()
	case m.screen == screenSessions:
		if i := m.cursors[screenSessions].index; key == "enter" && i < len(m.sessions) {
			return m.openSession(m.sessions[i]), nil
		}
	case m.screen == screenAgents:
		name := m.agent
		if name == "" {
			name = m.cursors[screenAgents].key
		}
		switch key {
		case "enter":
			if m.agent == "" && name != "" {
				return m.open(place{screen: screenAgents, agent: name, filter: m.filter}), nil
			}
		case "r":
			return m.openFor(screenRequests, name), nil
		case "t":
			return m.openFor(screenTraffic, name), nil
		case "s", "S":
			if m.agent == "" {
				return m.nextSort(key), nil
			}
			m.cursors[screenSessions] = cursor{}
			return m.open(place{screen: screenSessions, agent: m.agent, filter: m.filter}), nil
		}
	case m.screen == screenRequests:
		switch key {
		case "enter":
			if i := m.cursors[screenRequests].index; i < len(m.requests) {
				return m.openRequest(m.requests[i].ExchangeID), nil
			}
		case "s", "S":
			return m.nextSort(key), nil
		case "e":
			m.errorsOnly = !m.errorsOnly
			m.cursors[screenRequests] = cursor{}
		}
	case m.screen == screenTraffic:
		c := m.cursors[screenTraffic]
		switch key {
		case "enter":
			return m.fold(c.key, !m.isOpen(c.key)), nil
		case "right", "l":
			return m.fold(c.key, true), nil
		case "left", "h":
			return m.fold(c.key, false), nil
		case "g":
			m.grouping = (m.grouping + 1) % len(groupings)
			m.cursors[screenTraffic] = cursor{}
		case "s", "S":
			return m.nextSort(key), nil
		}
	case m.screen == screenHealth:
		switch key {
		case "l":
			m.warningsOnly = !m.warningsOnly
			m.cursors[screenHealth] = cursor{}
		case "r":
			if m.opts.Recheck != nil {
				m.opts.Recheck()
				m.notice, m.noticed = "checking again", m.opts.Now()
			}
			return m, m.loadCmd()
		}
	}
	return m, nil
}

func (m Model) pause() (Model, tea.Cmd) {
	m.paused = !m.paused
	if m.paused {
		return m, nil
	}
	m.now = m.opts.Now()
	return m, m.loadCmd()
}

// show switches to another screen, and keeps the filter.
func (m Model) show(s screen) Model {
	m.place, m.back = place{screen: s, filter: m.filter}, nil
	return m
}

func (m Model) open(p place) Model {
	m.back = append(slices.Clip(m.back), m.place)
	m.place = p
	return m
}

// openFor opens a screen for one agent.
func (m Model) openFor(s screen, agent string) Model {
	if agent == "" {
		return m
	}
	words := append([]string{agentPrefix + agent}, parseFilter(m.filter).words...)
	m.cursors[s] = cursor{}
	return m.open(place{screen: s, filter: strings.Join(words, " ")})
}

func (m Model) openRequest(id string) Model {
	if id == "" {
		return m
	}
	m.detail.scroll = 0
	return m.open(place{screen: m.screen, agent: m.agent, request: id, filter: m.filter})
}

func (m Model) nextRequest(step int) Model {
	list := m.requests
	if a, ok := m.view.agent(m.agent); ok {
		list = a.requests
	}
	i := slices.IndexFunc(list, func(r metrics.Record) bool { return r.ExchangeID == m.request })
	if i += step; i < 0 || i >= len(list) || i == step-1 {
		return m
	}
	m.request = list[i].ExchangeID
	m.detail.scroll = 0
	if m.screen == screenRequests {
		m.cursors[screenRequests].key = m.request
	}
	return m
}

func (m Model) nextSort(key string) Model {
	s := &m.sorts[m.screen]
	if key == "S" {
		s.reverse = !s.reverse
		return m
	}
	orders := sortOrders[m.screen]
	*s = sorting{by: orders[(slices.Index(orders, cmp.Or(s.by, orders[0]))+1)%len(orders)]}
	return m
}

// sortBy is what a click on a column title does.
func (m Model) sortBy(by string) (Model, tea.Cmd) {
	s := &m.sorts[m.screen]
	if cmp.Or(s.by, sortOrders[m.screen][0]) == by {
		s.reverse = !s.reverse
	} else {
		*s = sorting{by: by}
	}
	return m, nil
}

func onSort(m Model, by string) (Model, tea.Cmd) { return m.sortBy(by) }

// onRow selects an entry, or opens it if it was selected already.
func onRow(m Model, i int) (Model, tea.Cmd) {
	c := &m.cursors[m.screen]
	if c.index == i {
		return m.screenKey("enter")
	}
	c.index, c.key = i, m.keyAt(i)
	return m, nil
}

func (m Model) move(by int) Model {
	if m.help {
		return m
	}
	if m.request != "" {
		m.detail.scroll = max(0, m.detail.scroll+by) // drawing it limits this
		return m
	}
	if m.agent != "" && m.screen != screenSessions {
		return m
	}
	c := &m.cursors[m.screen]
	c.index = max(0, min(c.index+by, m.length()-1))
	c.key = m.keyAt(c.index)
	return m
}

func (m Model) length() int {
	switch m.screen {
	case screenAgents:
		return len(m.agents)
	case screenRequests:
		return len(m.requests)
	case screenTraffic:
		return len(m.tree)
	case screenSessions:
		return len(m.sessions)
	}
	return math.MaxInt32 // drawing it limits this
}

// keyAt identifies a list entry, unless the cursor should not follow it.
func (m Model) keyAt(i int) string {
	switch {
	case i < 0 || i >= m.length():
		return ""
	case m.screen == screenAgents:
		return m.agents[i].name
	case m.screen == screenRequests && i > 0:
		return m.requests[i].ExchangeID
	case m.screen == screenTraffic:
		return m.tree[i].key
	case m.screen == screenSessions:
		return m.sessions[i].key()
	}
	return ""
}

func (m Model) isOpen(key string) bool {
	i := slices.IndexFunc(m.tree, func(n node) bool { return n.key == key })
	return i >= 0 && m.tree[i].open
}

func (m Model) fold(key string, open bool) Model {
	i := slices.IndexFunc(m.tree, func(n node) bool { return n.key == key })
	if i < 0 || !m.tree[i].group || m.tree[i].open == open {
		return m
	}
	m.unfolded = maps.Clone(m.unfolded)
	if m.unfolded[key] {
		delete(m.unfolded, key)
	} else {
		m.unfolded[key] = true
	}
	return m
}

func nextWindow(w time.Duration) time.Duration {
	for _, next := range windows {
		if next > w {
			return next
		}
	}
	return windows[0]
}

// update works out what to show after something changed.
func (m Model) update() Model {
	m.view = derive(m.snap, m.now, m.window, parseFilter(m.filter))
	m.agents = sortAgents(slices.Clone(m.view.agents), m.sorts[screenAgents])
	m.requests = sortRequests(m.listedRequests(), m.sorts[screenRequests], m.now)
	m.tree = m.buildTree()
	m.sessions = nil
	if m.screen == screenSessions {
		a, _ := m.view.agent(m.agent)
		m.sessions = a.sessions()
	}
	return m.redraw()
}

func (m Model) redraw() Model {
	for s := range allScreens {
		if s == screenSessions && m.screen != s {
			continue // its list is empty, but it can be opened again
		}
		at := m
		at.screen = s
		c := &m.cursors[s]
		n := at.length()
		c.index = max(0, min(c.index, n-1))
		if c.key != "" {
			for i := range n {
				if at.keyAt(i) == c.key {
					c.index = i
					break
				}
			}
		} else if s == screenRequests {
			c.index = 0
		}
		c.key = at.keyAt(c.index)
	}
	m = m.updateDetail()
	var scroll int
	m.drawn, scroll = m.draw()
	switch {
	case m.request != "":
		m.detail.scroll = scroll
	case m.agent == "" || m.screen == screenSessions:
		m.cursors[m.screen].scroll = scroll
		if m.screen == screenHealth {
			m.cursors[m.screen].index = scroll
		}
	}
	return m
}

func (m Model) unavailable() string {
	switch {
	case m.opts.Mode == "traffic" && (m.screen == screenRequests || m.screen == screenSessions):
		return "Requests aren't read in traffic mode. Start aicapture tui with --mode all to see them."
	case m.opts.Mode == "inference" && m.screen == screenTraffic:
		return "Connections aren't watched in inference mode. Start aicapture tui with --mode all to see them."
	}
	return ""
}
