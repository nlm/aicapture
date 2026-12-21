package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

type DataSource interface {
	ListRequests(store.Query) ([]metrics.Record, error)
	Aggregates(store.Query) ([]store.AggregateRow, error)
	RecentOps(time.Time, int) ([]store.OpEvent, error)
}

type probeOpsSource interface {
	LatestProbeOps() ([]store.OpEvent, error)
}

type flowSource interface {
	ListExternalFlows(time.Time, int) ([]store.ExternalFlow, error)
}

type Options struct {
	DBPath string
	Since  time.Duration
	Now    func() time.Time
}

type tickMsg time.Time

type dataMsg struct {
	requests   []metrics.Record
	aggregates []store.AggregateRow
	ops        []store.OpEvent
	probeOps   []store.OpEvent
	flows      []store.ExternalFlow
	err        error
}

type Model struct {
	ds         DataSource
	opts       Options
	tab        int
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

	requests   []metrics.Record
	aggregates []store.AggregateRow
	ops        []store.OpEvent
	probeOps   []store.OpEvent
	flows      []store.ExternalFlow
	err        error
	now        time.Time
}

var windowPresets = []time.Duration{
	15 * time.Minute,
	time.Hour,
	24 * time.Hour,
	7 * 24 * time.Hour,
}

var sortFields = []string{"ttft_p95", "total_p50", "tps_p50", "errors", "count"}

func NewModel(ds DataSource, opts Options) Model {
	m := Model{ds: ds, opts: opts, window: opts.Since}
	if m.window <= 0 {
		m.window = 24 * time.Hour
	}
	m.now = m.currentNow()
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
		reqs, reqErr := ds.ListRequests(store.Query{Since: since, Filter: filter, Limit: 500})
		aggs, aggErr := ds.Aggregates(store.Query{Since: since, Filter: filter})
		ops, opsErr := ds.RecentOps(now.Add(-24*time.Hour), 200)
		probeOps := ops
		var probeErr error
		if src, ok := ds.(probeOpsSource); ok {
			probeOps, probeErr = src.LatestProbeOps()
			if probeOps == nil {
				probeOps = []store.OpEvent{}
			}
		}
		var flows []store.ExternalFlow
		var flowErr error
		if src, ok := ds.(flowSource); ok {
			flows, flowErr = src.ListExternalFlows(since, 500)
		}
		var firstErr error
		for _, e := range []error{reqErr, aggErr, opsErr, probeErr, flowErr} {
			if firstErr == nil && e != nil {
				firstErr = e
			}
		}
		return dataMsg{requests: reqs, aggregates: aggs, ops: ops, probeOps: probeOps, flows: flows, err: firstErr}
	}
}

func (m Model) itemCount() int {
	switch m.tab {
	case 0:
		return len(m.requests)
	case 1:
		return len(m.aggregates)
	case 2:
		return len(m.ops)
	case 3:
		return len(m.filteredFlows())
	}
	return 0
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
	case 7 * 24 * time.Hour:
		return "7d"
	}
	return d.String()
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
		m.err = msg.err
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
			m.tab = 0
			m.selected = 0
			m.showDetail = false
		case "2":
			m.tab = 1
			m.selected = 0
			m.showDetail = false
		case "3":
			m.tab = 2
			m.selected = 0
			m.showDetail = false
		case "4":
			m.tab = 3
			m.selected = 0
			m.showDetail = false
		case "tab", "f2":
			m.tab = (m.tab + 1) % 4
			m.selected = 0
			m.showDetail = false
		case "up", "k":
			if m.selected > 0 {
				m.selected--
			}
		case "down", "j":
			if m.selected+1 < m.itemCount() {
				m.selected++
			}
		case "enter", "f8":
			if m.tab == 0 || m.tab == 3 {
				m.showDetail = !m.showDetail
			}
		case "/", "f4":
			m.filtering = true
			m.filterInput = m.filter
		case "w", "f6":
			m.window = nextWindow(m.window)
			m.selected = 0
			m.now = m.currentNow()
			return m, m.loadCmd()
		case "s", "f3":
			m.sortField = (m.sortField + 1) % len(sortFields)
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
