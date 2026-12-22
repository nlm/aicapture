package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

type DataSource interface {
	ListRequests(live.Query) []metrics.Record
	Aggregates(live.Query) []live.AggregateRow
	RecentOps(time.Time, int) []live.OpEvent
}

type probeOpsSource interface {
	LatestProbeOps() []live.OpEvent
}

type flowSource interface {
	ListFlows(live.Query) []live.Flow
}

type statusSource interface {
	ProfileStatuses() []live.ProfileStatus
	EngineStatuses() []live.EngineStatus
}

type Options struct {
	Since time.Duration
	Now   func() time.Time
	Mode  string
}

type tickMsg time.Time

type dataMsg struct {
	requests   []metrics.Record
	aggregates []live.AggregateRow
	ops        []live.OpEvent
	probeOps   []live.OpEvent
	flows      []live.Flow
	profiles   []live.ProfileStatus
	engines    []live.EngineStatus
}

type Model struct {
	ds         DataSource
	opts       Options
	mode       string
	view       ViewKind
	window     time.Duration
	selected   int
	showDetail bool
	help       bool
	width      int
	height     int

	filter      string
	filtering   bool
	filterInput string
	paused      bool
	sortField   int

	requests     []metrics.Record
	aggregates   []live.AggregateRow
	flows        []live.Flow
	ops          []live.OpEvent
	probeOps     []live.OpEvent
	profiles     []live.ProfileStatus
	engines      []live.EngineStatus
	sessionStart time.Time
	err          error
	now          time.Time
}

var windowPresets = []time.Duration{
	15 * time.Minute,
	time.Hour,
	24 * time.Hour,
}

var sortFields = []string{"ttft_p95", "total_p50", "tps_p50", "errors", "count"}

func normalizeMode(mode string) string {
	switch mode {
	case "inference", "traffic":
		return mode
	default:
		return "all"
	}
}

func (m Model) modeAllows(v ViewKind) bool {
	mode := m.mode
	if mode == "" {
		mode = "all"
	}
	switch v {
	case ViewInference, ViewRequests:
		return mode == "all" || mode == "inference"
	case ViewTraffic:
		return mode == "all" || mode == "traffic"
	default:
		return true
	}
}

func NewModel(ds DataSource, opts Options) Model {
	m := Model{ds: ds, opts: opts, mode: normalizeMode(opts.Mode), window: opts.Since}
	if m.window <= 0 {
		m.window = 15 * time.Minute
	}
	m.now = m.currentNow()
	m.sessionStart = m.now
	return m
}

func (m Model) currentNow() time.Time {
	if m.opts.Now != nil {
		return m.opts.Now()
	}
	return time.Now()
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(m.loadCmd(), tickCmd())
}

func tickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m Model) loadCmd() tea.Cmd {
	ds := m.ds
	now := m.now
	since := now.Add(-m.window)
	filter := m.filter
	return func() tea.Msg {
		if ds == nil {
			return dataMsg{}
		}
		reqs := ds.ListRequests(live.Query{Since: since, Filter: filter, Limit: 500})
		aggs := ds.Aggregates(live.Query{Since: since, OnlyFinished: true})
		ops := ds.RecentOps(now.Add(-24*time.Hour), 200)
		probeOps := ops
		if src, ok := ds.(probeOpsSource); ok {
			probeOps = src.LatestProbeOps()
			if probeOps == nil {
				probeOps = []live.OpEvent{}
			}
		}
		var flows []live.Flow
		if src, ok := ds.(flowSource); ok {
			flows = src.ListFlows(live.Query{Since: since, Filter: filter, Limit: 500})
		}
		var profiles []live.ProfileStatus
		var engines []live.EngineStatus
		if src, ok := ds.(statusSource); ok {
			profiles = src.ProfileStatuses()
			engines = src.EngineStatuses()
		}
		return dataMsg{
			requests: reqs, aggregates: aggs, ops: ops, probeOps: probeOps,
			flows: flows, profiles: profiles, engines: engines,
		}
	}
}

func (m Model) clampSelection() Model {
	if m.selected < 0 || m.selected >= m.itemCount() {
		m.selected = 0
	}
	return m
}

func (m Model) itemCount() int {
	switch m.view {
	case ViewInference:
		return len(m.sortedAggregates())
	case ViewRequests:
		return len(m.visibleRequests())
	case ViewTraffic:
		return len(m.visibleFlows())
	default:
		return 0
	}
}

func nextWindow(cur time.Duration) time.Duration {
	for i, w := range windowPresets {
		if cur == w {
			return windowPresets[(i+1)%len(windowPresets)]
		}
	}
	for _, w := range windowPresets {
		if cur < w {
			return w
		}
	}
	return windowPresets[0]
}

func windowLabel(d time.Duration) string {
	switch d {
	case 15 * time.Minute:
		return "15m"
	case time.Hour:
		return "1h"
	case 24 * time.Hour:
		return "24h"
	}
	return d.String()
}

func (m Model) switchView(v ViewKind) (tea.Model, tea.Cmd) {
	hadFilter := m.filter != ""
	m.view = v
	m.selected = 0
	m.showDetail = false
	m.filter = ""
	m.filterInput = ""
	if hadFilter {
		return m, m.loadCmd()
	}
	return m, nil
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil
	case tickMsg:
		m.now = time.Time(msg)
		if m.now.IsZero() {
			m.now = m.currentNow()
		}
		if m.paused {
			return m, nil
		}
		return m, tea.Batch(m.loadCmd(), tickCmd())
	case dataMsg:
		m.requests = msg.requests
		m.aggregates = msg.aggregates
		m.ops = msg.ops
		m.probeOps = msg.probeOps
		m.flows = msg.flows
		m.profiles = msg.profiles
		m.engines = msg.engines
		m.err = nil
		m = m.clampSelection()
		return m, nil
	case tea.KeyMsg:
		if m.filtering {
			if msg.Type == tea.KeyCtrlC {
				return m, tea.Quit
			}
			return m.handleFilterKey(msg)
		}
		switch msg.String() {
		case "q", "ctrl+c", "f10":
			return m, tea.Quit
		case "?", "f1":
			m.help = !m.help
		case "esc":
			m.help = false
		case "c":
			if m.filter != "" {
				m.filter = ""
				m.selected = 0
				return m, m.loadCmd()
			}
		case "1":
			return m.switchView(ViewOverview)
		case "2":
			return m.switchView(ViewInference)
		case "3":
			return m.switchView(ViewRequests)
		case "4":
			return m.switchView(ViewTraffic)
		case "5":
			return m.switchView(ViewCapture)
		case "tab", "f2":
			return m.switchView(nextView(m.view))
		case "shift+tab":
			return m.switchView(prevView(m.view))
		case "up", "k":
			if m.selected > 0 {
				m.selected--
			}
		case "down", "j":
			if m.selected+1 < m.itemCount() {
				m.selected++
			}
		case "pgup":
			m.selected -= 10
			if m.selected < 0 {
				m.selected = 0
			}
		case "pgdown":
			m.selected += 10
			if max := m.itemCount() - 1; m.selected > max {
				m.selected = max
			}
			if m.selected < 0 {
				m.selected = 0
			}
		case "enter", "f8":
			if (m.view == ViewRequests || m.view == ViewTraffic) && (m.showDetail || m.itemCount() > 0) {
				m.showDetail = !m.showDetail
			}
		case "/", "f4":
			m.filtering = true
			m.filterInput = m.filter
		case "w", "f6":
			m.window = nextWindow(m.window)
			m.selected = 0
			m.now = m.currentNow()
			m = m.clampSelection()
			return m, m.loadCmd()
		case "s", "f3":
			m.sortField = (m.sortField + 1) % len(sortFields)
			m = m.clampSelection()
		case "p", "f7":
			m.paused = !m.paused
			if m.paused {
				return m, nil
			}
			m.now = m.currentNow()
			return m, tea.Batch(m.loadCmd(), tickCmd())
		case "r", "f5":
			m.now = m.currentNow()
			return m, m.loadCmd()
		}
	}
	return m, nil
}

func (m Model) handleFilterKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEnter:
		m.filter = m.filterInput
		m.filtering = false
		m.selected = 0
		return m, m.loadCmd()
	case tea.KeyEsc:
		m.filterInput = m.filter
		m.filtering = false
		return m, nil
	case tea.KeyBackspace:
		runes := []rune(m.filterInput)
		if len(runes) > 0 {
			m.filterInput = string(runes[:len(runes)-1])
		}
	case tea.KeyRunes:
		m.filterInput += string(msg.Runes)
	case tea.KeySpace:
		m.filterInput += " "
	}
	return m, nil
}
