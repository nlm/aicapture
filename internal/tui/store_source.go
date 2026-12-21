package tui

import (
	"time"

	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

type storeSource struct {
	st *store.Store
}

func NewStoreSource(st *store.Store) DataSource {
	return &storeSource{st: st}
}

func (s *storeSource) ListRequests(q store.Query) ([]metrics.Record, error) {
	return s.st.ListRequests(q)
}

func (s *storeSource) Aggregates(q store.Query) ([]store.AggregateRow, error) {
	return s.st.Aggregates(q)
}

func (s *storeSource) RecentOps(since time.Time, limit int) ([]store.OpEvent, error) {
	return s.st.RecentOps(since, limit)
}

func (s *storeSource) LatestProbeOps() ([]store.OpEvent, error) {
	return s.st.LatestProbeOps()
}

func (s *storeSource) ListExternalFlows(since time.Time, limit int) ([]store.ExternalFlow, error) {
	return s.st.ListExternalFlows(since, limit)
}
