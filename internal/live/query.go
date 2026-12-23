package live

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nlm/aicapture/internal/metrics"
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
		f.Activity = slices.Clone(f.Activity)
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
