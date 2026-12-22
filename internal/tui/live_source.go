package tui

import (
	"time"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

type liveSource struct {
	st *live.Store
}

func NewLiveSource(st *live.Store) DataSource {
	return &liveSource{st: st}
}

func (s *liveSource) ListRequests(q live.Query) []metrics.Record {
	return s.st.ListRequests(q)
}

func (s *liveSource) Aggregates(q live.Query) []live.AggregateRow {
	return s.st.Aggregates(q)
}

func (s *liveSource) RecentOps(since time.Time, limit int) []live.OpEvent {
	return s.st.RecentOps(since, limit)
}

func (s *liveSource) LatestProbeOps() []live.OpEvent {
	return s.st.LatestProbeOps()
}

func (s *liveSource) ListFlows(q live.Query) []live.Flow {
	return s.st.ListFlows(q)
}

func (s *liveSource) ProfileStatuses() []live.ProfileStatus {
	return s.st.ProfileStatuses()
}

func (s *liveSource) EngineStatuses() []live.EngineStatus {
	return s.st.EngineStatuses()
}
