package tui

import (
	"math"
	"sort"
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
	Since           time.Duration
	Now             func() time.Time
	Mode            string
	CapturePayloads bool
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
	ds           DataSource
	opts         Options
	mode         string
	view         ViewKind
	window       time.Duration
	selected     int
	selectedKey  string
	showDetail   bool
	detailOpen   bool
	detailRecord metrics.Record
	detailScroll int

	detailCacheValid   bool
	detailCacheLines   []string
	detailCacheRecord  metrics.Record
	detailCacheWidth   int
	detailCacheCapture bool
	help               bool
	width              int
	height             int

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
	return func() tea.Msg {
		if ds == nil {
			return dataMsg{}
		}
		// Filtering is applied solely by the per-view helpers so every live
		// layer matches the same fields (including Host/Endpoint/Method/Error).
		reqs := ds.ListRequests(live.Query{Since: since, Limit: 500})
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
			flows = src.ListFlows(live.Query{Since: since, Limit: 500})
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

// selectionKeyAt returns a stable key for the selected row in views that
// support selection by identity (Requests by ExchangeID, Traffic by FlowID).
func (m Model) selectionKeyAt(idx int) string {
	switch m.view {
	case ViewRequests:
		reqs := m.visibleRequests()
		if idx >= 0 && idx < len(reqs) && reqs[idx].ExchangeID != "" {
			return "req:" + reqs[idx].ExchangeID
		}
	case ViewTraffic:
		flows := m.visibleFlows()
		if idx >= 0 && idx < len(flows) && flows[idx].FlowID != "" {
			return "flow:" + flows[idx].FlowID
		}
	}
	return ""
}

func (m Model) selectionKeyIndex(key string) (int, bool) {
	if key == "" {
		return 0, false
	}
	switch m.view {
	case ViewRequests:
		for i, r := range m.visibleRequests() {
			if r.ExchangeID != "" && "req:"+r.ExchangeID == key {
				return i, true
			}
		}
	case ViewTraffic:
		for i, f := range m.visibleFlows() {
			if f.FlowID != "" && "flow:"+f.FlowID == key {
				return i, true
			}
		}
	}
	return 0, false
}

// syncSelectionKey records the stable key of the current selection after a
// cursor movement.
func (m Model) syncSelectionKey() Model {
	m.selectedKey = m.selectionKeyAt(m.selected)
	return m
}

// clampSelection keeps the selection on the same record when newer data is
// inserted at the top (or the list is re-sorted), falling back to a valid
// clamped index when the keyed record disappears.
func (m Model) clampSelection() Model {
	count := m.itemCount()
	if count <= 0 {
		m.selected = 0
		m.selectedKey = ""
		return m
	}
	if idx, ok := m.selectionKeyIndex(m.selectedKey); ok {
		m.selected = idx
		return m
	}
	if m.selected < 0 || m.selected >= count {
		m.selected = 0
	}
	m.selectedKey = m.selectionKeyAt(m.selected)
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
	case ViewCapture:
		return len(m.visibleCaptureOps())
	default:
		return 0
	}
}

type agentSummary struct {
	Name               string
	Matched            bool
	Active             int
	ReqPerMin          int
	TokPerSec          float64
	TTFTP50            *float64
	ErrorPct           float64
	TrafficBytesPerMin int64
}

func finiteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// recordGenerationSeconds returns the generation time of a record in seconds,
// preferring the recorded generation duration and falling back to total minus
// TTFT when both are present.
func recordGenerationSeconds(r metrics.Record) float64 {
	if r.GenerationMS != nil && finiteFloat(*r.GenerationMS) && *r.GenerationMS > 0 {
		return *r.GenerationMS / 1000
	}
	if r.TotalMS != nil && r.TTFTMS != nil &&
		finiteFloat(*r.TotalMS) && finiteFloat(*r.TTFTMS) && *r.TotalMS > *r.TTFTMS {
		return (*r.TotalMS - *r.TTFTMS) / 1000
	}
	return 0
}

// agentSummaries aggregates inference and traffic activity per agent profile
// or observed agent name for the Overview view. Profiles with no traffic are
// included so idle configured agents remain visible.
func (m Model) agentSummaries(now time.Time) []agentSummary {
	if now.IsZero() {
		now = m.currentNow()
	}
	type agentAcc struct {
		name       string
		matched    bool
		active     int
		reqLastMin int
		finished   int
		errors     int
		ttfts      []float64
		outTokens  float64
		genSeconds float64
		traffic    int64
	}
	byName := make(map[string]*agentAcc)
	get := func(name string) *agentAcc {
		if name == "" {
			name = "unattributed"
		}
		a := byName[name]
		if a == nil {
			a = &agentAcc{name: name}
			byName[name] = a
		}
		return a
	}
	for _, p := range m.profiles {
		if p.Name == "" {
			continue
		}
		a := get(p.Name)
		if p.Enabled && len(p.MatchedPIDs) > 0 {
			a.matched = true
		}
	}
	oneMinuteAgo := now.Add(-time.Minute)
	for _, r := range m.requests {
		a := get(r.Agent)
		if !r.Finished {
			a.active++
		} else {
			a.finished++
			if r.Error != "" {
				a.errors++
			}
			if !r.StartedAt.IsZero() && !r.StartedAt.Before(oneMinuteAgo) && !r.StartedAt.After(now) {
				a.reqLastMin++
			}
		}
		if r.TTFTMS != nil && finiteFloat(*r.TTFTMS) {
			a.ttfts = append(a.ttfts, *r.TTFTMS)
		}
		if r.Stream {
			if gen := recordGenerationSeconds(r); gen > 0 {
				var tokens int64
				if r.OutputTokens != nil {
					tokens = *r.OutputTokens
				} else if r.OutputTokensEstimated != nil {
					tokens = *r.OutputTokensEstimated
				}
				if tokens > 0 {
					a.outTokens += float64(tokens)
				}
				a.genSeconds += gen
			}
		}
	}
	for _, f := range m.flows {
		a := get(f.Agent)
		if !f.LastSeen.IsZero() && !f.LastSeen.Before(oneMinuteAgo) && !f.LastSeen.After(now) {
			a.traffic += f.BytesOut + f.BytesIn
		}
	}
	out := make([]agentSummary, 0, len(byName))
	for _, a := range byName {
		s := agentSummary{
			Name:               a.name,
			Matched:            a.matched,
			Active:             a.active,
			ReqPerMin:          a.reqLastMin,
			TrafficBytesPerMin: a.traffic,
		}
		if a.genSeconds > 0 {
			s.TokPerSec = a.outTokens / a.genSeconds
		}
		if len(a.ttfts) > 0 {
			p50 := metrics.Percentile(a.ttfts, 50)
			s.TTFTP50 = &p50
		}
		if a.finished > 0 {
			s.ErrorPct = float64(a.errors) / float64(a.finished)
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Active != out[j].Active {
			return out[i].Active > out[j].Active
		}
		if out[i].ReqPerMin != out[j].ReqPerMin {
			return out[i].ReqPerMin > out[j].ReqPerMin
		}
		if out[i].TokPerSec != out[j].TokPerSec {
			return out[i].TokPerSec > out[j].TokPerSec
		}
		return out[i].Name < out[j].Name
	})
	return out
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
	m.selectedKey = ""
	m.showDetail = false
	m.detailOpen = false
	m.detailRecord = metrics.Record{}
	m.detailScroll = 0
	m.clearDetailCache()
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
		if m.detailOpen {
			m = m.clampDetailScroll()
		}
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
		if m.detailOpen {
			m = m.refreshDetailRecord()
			m = m.clampDetailScroll()
		}
		return m, nil
	case tea.KeyMsg:
		if m.tooSmall() {
			switch msg.String() {
			case "q", "ctrl+c", "f10":
				return m, tea.Quit
			default:
				return m, nil
			}
		}
		if m.filtering {
			if msg.Type == tea.KeyCtrlC {
				return m, tea.Quit
			}
			return m.handleFilterKey(msg)
		}
		if m.help {
			switch msg.String() {
			case "esc":
				m.help = false
				return m, nil
			case "enter", "f8":
				return m, nil
			}
		}
		if m.detailOpen {
			return m.handleDetailKey(msg)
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
				m.selectedKey = ""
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
			m = m.syncSelectionKey()
		case "down", "j":
			if m.selected+1 < m.itemCount() {
				m.selected++
			}
			m = m.syncSelectionKey()
		case "pgup":
			m.selected -= 10
			if m.selected < 0 {
				m.selected = 0
			}
			m = m.syncSelectionKey()
		case "pgdown":
			m.selected += 10
			if max := m.itemCount() - 1; m.selected > max {
				m.selected = max
			}
			if m.selected < 0 {
				m.selected = 0
			}
			m = m.syncSelectionKey()
		case "enter", "f8":
			if m.view == ViewRequests {
				if m.itemCount() > 0 {
					return m.openDetail(), nil
				}
			} else if m.view == ViewTraffic && (m.showDetail || m.itemCount() > 0) {
				m.showDetail = !m.showDetail
			}
		case "/", "f4":
			m.filtering = true
			m.filterInput = m.filter
		case "w", "f6":
			m.window = nextWindow(m.window)
			m.selected = 0
			m.selectedKey = ""
			m.now = m.currentNow()
			m = m.clampSelection()
			return m, m.loadCmd()
		case "s", "f3":
			if m.view == ViewInference {
				m.sortField = (m.sortField + 1) % len(sortFields)
				m.selected = 0
				m.selectedKey = ""
			}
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
		m.selectedKey = ""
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
