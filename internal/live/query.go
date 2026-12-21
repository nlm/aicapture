package live

import (
	"sort"
	"strings"
	"time"

	"aicapture/internal/metrics"
)

func (s *Store) ListRequests(q Query) []metrics.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneRequestsLocked(s.now())
	out := make([]metrics.Record, 0, len(s.requests))
	for _, r := range s.requests {
		if !matchRequest(r, q) {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.After(out[j].StartedAt)
		}
		return out[i].ExchangeID > out[j].ExchangeID
	})
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out
}

func matchRequest(r metrics.Record, q Query) bool {
	if !q.Since.IsZero() && r.StartedAt.Before(q.Since) {
		return false
	}
	if q.OnlyFinished && !r.Finished {
		return false
	}
	if q.Agent != "" && !strings.EqualFold(r.Agent, q.Agent) {
		return false
	}
	if q.Provider != "" && !strings.EqualFold(r.Provider, q.Provider) {
		return false
	}
	if q.Model != "" && !strings.EqualFold(r.Model, q.Model) {
		return false
	}
	if q.Process != "" && !containsFold(r.PName, q.Process) {
		return false
	}
	if q.Filter != "" {
		if !containsFold(r.Agent, q.Filter) &&
			!containsFold(r.Provider, q.Filter) &&
			!containsFold(r.Model, q.Filter) &&
			!containsFold(r.PName, q.Filter) {
			return false
		}
	}
	return true
}

func (s *Store) Aggregates(q Query) []AggregateRow {
	q.OnlyFinished = true
	rows := s.ListRequests(q)
	type groupKey struct {
		agent    string
		provider string
		model    string
		stream   bool
	}
	type accum struct {
		row    AggregateRow
		ttft   []float64
		total  []float64
		tps    []float64
		gapP50 []float64
		gapP95 []float64
	}
	groups := make(map[groupKey]*accum)
	for _, r := range rows {
		key := groupKey{agent: r.Agent, provider: r.Provider, model: r.Model, stream: r.Stream}
		a, ok := groups[key]
		if !ok {
			a = &accum{row: AggregateRow{
				Agent:    r.Agent,
				Provider: r.Provider,
				Model:    r.Model,
				Stream:   r.Stream,
			}}
			groups[key] = a
		}
		a.row.Count++
		if r.Error != "" {
			a.row.Errors++
		}
		if r.TTFTMS != nil {
			a.ttft = append(a.ttft, *r.TTFTMS)
		}
		if r.TotalMS != nil {
			a.total = append(a.total, *r.TotalMS)
		}
		if r.OutputTPS != nil {
			a.tps = append(a.tps, *r.OutputTPS)
		}
		if r.GapP50MS != nil {
			a.gapP50 = append(a.gapP50, *r.GapP50MS)
		}
		if r.GapP95MS != nil {
			a.gapP95 = append(a.gapP95, *r.GapP95MS)
		}
		if r.InputTokens != nil {
			a.row.InputTokens += *r.InputTokens
		}
		if r.OutputTokens != nil {
			a.row.OutputTokens += *r.OutputTokens
		}
	}
	out := make([]AggregateRow, 0, len(groups))
	for _, a := range groups {
		row := a.row
		row.TTFTP50 = percentilePtr(a.ttft, 50)
		row.TTFTP95 = percentilePtr(a.ttft, 95)
		row.TotalP50 = percentilePtr(a.total, 50)
		row.TotalP95 = percentilePtr(a.total, 95)
		row.TPSP50 = percentilePtr(a.tps, 50)
		row.GapP50 = percentilePtr(a.gapP50, 50)
		row.GapP95 = percentilePtr(a.gapP95, 95)
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Agent != out[j].Agent {
			return out[i].Agent < out[j].Agent
		}
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return !out[i].Stream && out[j].Stream
	})
	return out
}

func percentilePtr(vals []float64, p float64) *float64 {
	if len(vals) == 0 {
		return nil
	}
	v := metrics.Percentile(vals, p)
	return &v
}

func (s *Store) RecentOps(since time.Time, limit int) []OpEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneOpsLocked(s.now())
	type indexed struct {
		ev  OpEvent
		idx int
	}
	items := make([]indexed, 0, len(s.ops))
	for i, ev := range s.ops {
		if !since.IsZero() && ev.Time.Before(since) {
			continue
		}
		items = append(items, indexed{ev: ev, idx: i})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].ev.Time.Equal(items[j].ev.Time) {
			return items[i].ev.Time.After(items[j].ev.Time)
		}
		return items[i].idx > items[j].idx
	})
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	if len(items) == 0 {
		return nil
	}
	out := make([]OpEvent, len(items))
	for i, it := range items {
		out[i] = it.ev
	}
	return out
}

func (s *Store) LatestProbeOps() []OpEvent {
	ops := s.RecentOps(time.Time{}, 0)
	var out []OpEvent
	for _, ev := range ops {
		if ev.Probe == "" || ev.Probe == "watch" {
			continue
		}
		switch ev.Code {
		case "probe_started", "probe_skipped", "probe_exited", "binary_changed":
		default:
			continue
		}
		out = append(out, ev)
		if len(out) >= 200 {
			break
		}
	}
	return out
}

func (s *Store) ListFlows(q Query) []Flow {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneFlowsLocked(s.now())
	out := make([]Flow, 0, len(s.flows))
	for _, f := range s.flows {
		if !matchFlow(f, q) {
			continue
		}
		f.DNSNames = append([]string(nil), f.DNSNames...)
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].LastSeen.After(out[j].LastSeen)
		}
		return out[i].FlowID < out[j].FlowID
	})
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out
}

func matchFlow(f Flow, q Query) bool {
	if !q.Since.IsZero() && f.LastSeen.Before(q.Since) {
		return false
	}
	if q.Agent != "" && !strings.EqualFold(f.Agent, q.Agent) {
		return false
	}
	if q.Classification != "" && !strings.EqualFold(f.Classification, q.Classification) {
		return false
	}
	if q.Host != "" {
		matched := containsFold(f.Host, q.Host) ||
			containsFold(f.RemoteAddr, q.Host) ||
			containsFold(f.LocalAddr, q.Host) ||
			containsFold(f.HostSource, q.Host)
		if !matched {
			for _, name := range f.DNSNames {
				if containsFold(name, q.Host) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	if q.IP != "" && !containsFold(f.RemoteAddr, q.IP) && !containsFold(f.LocalAddr, q.IP) {
		return false
	}
	if q.Filter != "" {
		matched := containsFold(f.Agent, q.Filter) ||
			containsFold(f.Comm, q.Filter) ||
			containsFold(f.Cgroup, q.Filter) ||
			containsFold(f.Protocol, q.Filter) ||
			containsFold(f.LocalAddr, q.Filter) ||
			containsFold(f.RemoteAddr, q.Filter) ||
			containsFold(f.Host, q.Filter) ||
			containsFold(f.HostSource, q.Filter) ||
			containsFold(f.Classification, q.Filter)
		if !matched {
			for _, name := range f.DNSNames {
				if containsFold(name, q.Filter) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func containsFold(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}
