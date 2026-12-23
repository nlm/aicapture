package live

import (
	"sort"
	"sync"
	"time"

	"github.com/nlm/aicapture/internal/metrics"
)

// Classification values used by Flow.Classification.
type Classification = string

const (
	ClassInference Classification = "inference"
	ClassOther     Classification = "other"
)

const (
	defaultMaxAge                = 24 * time.Hour
	defaultMaxRequests           = 5000
	defaultMaxFlows              = 5000
	defaultMaxOps                = 2000
	defaultMaxPayloadBytes int64 = 64 << 20
)

type OpEvent struct {
	Time    time.Time
	Level   string
	Probe   string
	Code    string
	Message string
	Count   int64
	Agent   string // if the event is about one agent
	Bytes   int64  // that were lost
}

type Flow struct {
	FlowID           string
	Agent            string
	PID              int64
	Comm             string
	Cgroup           string
	Protocol         string
	LocalAddr        string
	RemoteAddr       string
	Host             string
	HostSource       string
	DNSNames         []string
	FirstSeen        time.Time
	LastSeen         time.Time
	BytesOut         int64
	BytesIn          int64
	PacketsOut       int64
	PacketsIn        int64
	Classification   string
	InferenceDecoded bool
	// ChildProcess names the process if it is one that the agent started.
	ChildProcess string
	// Destination is what kind of service the host is.
	Destination string
	// Activity says when the bytes were transferred, oldest first. The store
	// fills it in.
	Activity []Transfer
}

// Transfer is what a connection transferred in the time from At until the
// next one.
type Transfer struct {
	At      time.Time
	Out, In int64
}

// activitySteps are how exactly times are kept, depending on their age.
var activitySteps = []struct{ upTo, step time.Duration }{
	{2 * time.Minute, 5 * time.Second},
	{65 * time.Minute, 30 * time.Second},
	{1<<63 - 1, 15 * time.Minute},
}

func activityStep(age time.Duration) time.Duration {
	for _, s := range activitySteps {
		if age <= s.upTo {
			return s.step
		}
	}
	return 0
}

// addActivity adds what is new in f to the history of old.
func addActivity(old, f Flow) []Transfer {
	history := old.Activity
	d := Transfer{At: f.LastSeen, Out: max(0, f.BytesOut-old.BytesOut), In: max(0, f.BytesIn-old.BytesIn)}
	if d.Out == 0 && d.In == 0 {
		return history
	}
	if n := len(history); n > 0 {
		last := &history[n-1]
		if d.At.Before(last.At.Add(activitySteps[0].step)) {
			last.Out += d.Out
			last.In += d.In
			return history
		}
	}
	history = append(history, d)
	if len(history)%32 != 0 {
		return history
	}
	kept := history[:1]
	for _, t := range history[1:] {
		last := &kept[len(kept)-1]
		if t.At.Sub(last.At) < activityStep(d.At.Sub(last.At)) {
			last.Out += t.Out
			last.In += t.In
			continue
		}
		kept = append(kept, t)
	}
	return kept
}

type ProfileStatus struct {
	Name        string
	Enabled     bool
	Executables []string
	GoTLS       []string
	MatchedPIDs []int
	Installed   bool
	// Coverage is Decoded, TrafficOnly, or empty if that isn't known yet.
	Coverage string
	How      string // what reads the agent's traffic
	Why      string // the reason for the coverage
}

const (
	Decoded     = "decoded"
	TrafficOnly = "traffic_only"
)

type EngineStatus struct {
	Name   string
	State  string
	Detail string
}

type Query struct {
	Since          time.Time
	Agent          string
	Provider       string
	Model          string
	Process        string
	Filter         string
	Host           string
	IP             string
	Classification string
	Limit          int
	OnlyFinished   bool
}

type Options struct {
	MaxAge          time.Duration
	MaxRequests     int
	MaxFlows        int
	MaxOps          int
	MaxPayloadBytes int64
	Now             func() time.Time
}

type Store struct {
	mu           sync.Mutex
	opt          Options
	requests     map[string]metrics.Record
	flows        map[string]Flow
	ops          []OpEvent
	profiles     []ProfileStatus
	engines      []EngineStatus
	payloadBytes int64
}

func New(opt Options) *Store {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.MaxAge <= 0 {
		opt.MaxAge = defaultMaxAge
	}
	if opt.MaxRequests <= 0 {
		opt.MaxRequests = defaultMaxRequests
	}
	if opt.MaxFlows <= 0 {
		opt.MaxFlows = defaultMaxFlows
	}
	if opt.MaxOps <= 0 {
		opt.MaxOps = defaultMaxOps
	}
	if opt.MaxPayloadBytes <= 0 {
		opt.MaxPayloadBytes = defaultMaxPayloadBytes
	}
	return &Store{
		opt:      opt,
		requests: make(map[string]metrics.Record),
		flows:    make(map[string]Flow),
	}
}

func (s *Store) now() time.Time {
	if s.opt.Now == nil {
		return time.Now()
	}
	return s.opt.Now()
}

func (s *Store) Save(r metrics.Record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.RequestPayload != nil {
		r.RequestPayload = append([]byte(nil), r.RequestPayload...)
	}
	if r.ResponsePayload != nil {
		r.ResponsePayload = append([]byte(nil), r.ResponsePayload...)
	}
	if old, ok := s.requests[r.ExchangeID]; ok {
		s.payloadBytes -= recordPayloadSize(old)
	}
	s.requests[r.ExchangeID] = r
	s.payloadBytes += recordPayloadSize(r)
	s.pruneRequestsLocked(s.now())
	s.prunePayloadsLocked()
}

func recordPayloadSize(r metrics.Record) int64 {
	return int64(len(r.RequestPayload) + len(r.ResponsePayload))
}

func (s *Store) prunePayloadsLocked() {
	if s.payloadBytes <= s.opt.MaxPayloadBytes {
		return
	}
	type entry struct {
		id string
		at time.Time
	}
	entries := make([]entry, 0, len(s.requests))
	for id, r := range s.requests {
		if recordPayloadSize(r) == 0 {
			continue
		}
		entries = append(entries, entry{id: id, at: r.StartedAt})
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].at.Equal(entries[j].at) {
			return entries[i].at.Before(entries[j].at)
		}
		return entries[i].id < entries[j].id
	})
	for _, e := range entries {
		if s.payloadBytes <= s.opt.MaxPayloadBytes {
			return
		}
		r, ok := s.requests[e.id]
		if !ok {
			continue
		}
		s.payloadBytes -= recordPayloadSize(r)
		r.RequestPayload = nil
		r.ResponsePayload = nil
		r.PayloadsEvicted = true
		s.requests[e.id] = r
	}
}

func (s *Store) UpsertFlow(f Flow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f.DNSNames = append([]string(nil), f.DNSNames...)
	f.Activity = addActivity(s.flows[f.FlowID], f)
	s.flows[f.FlowID] = f
	s.pruneFlowsLocked(s.now())
}

func (s *Store) AddOp(ev OpEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops = append(s.ops, ev)
	s.pruneOpsLocked(s.now())
}

func (s *Store) SetProfileStatuses(statuses []ProfileStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.profiles = copyProfileStatuses(statuses)
}

func (s *Store) ProfileStatuses() []ProfileStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyProfileStatuses(s.profiles)
}

func (s *Store) SetEngineStatuses(statuses []EngineStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.engines = append([]EngineStatus(nil), statuses...)
}

func (s *Store) EngineStatuses() []EngineStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]EngineStatus(nil), s.engines...)
}

func copyProfileStatuses(in []ProfileStatus) []ProfileStatus {
	if len(in) == 0 {
		return nil
	}
	out := make([]ProfileStatus, len(in))
	for i, st := range in {
		st.Executables = append([]string(nil), st.Executables...)
		st.GoTLS = append([]string(nil), st.GoTLS...)
		st.MatchedPIDs = append([]int(nil), st.MatchedPIDs...)
		out[i] = st
	}
	return out
}

func (s *Store) pruneRequestsLocked(now time.Time) {
	cutoff := now.Add(-s.opt.MaxAge)
	for id, r := range s.requests {
		if !r.StartedAt.IsZero() && r.StartedAt.Before(cutoff) {
			s.payloadBytes -= recordPayloadSize(r)
			delete(s.requests, id)
		}
	}
	if len(s.requests) <= s.opt.MaxRequests {
		return
	}
	type entry struct {
		id string
		at time.Time
	}
	entries := make([]entry, 0, len(s.requests))
	for id, r := range s.requests {
		entries = append(entries, entry{id: id, at: r.StartedAt})
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].at.Equal(entries[j].at) {
			return entries[i].at.Before(entries[j].at)
		}
		return entries[i].id < entries[j].id
	})
	for i := 0; i < len(entries)-s.opt.MaxRequests; i++ {
		if r, ok := s.requests[entries[i].id]; ok {
			s.payloadBytes -= recordPayloadSize(r)
		}
		delete(s.requests, entries[i].id)
	}
}

func (s *Store) pruneFlowsLocked(now time.Time) {
	cutoff := now.Add(-s.opt.MaxAge)
	for id, f := range s.flows {
		if !f.LastSeen.IsZero() && f.LastSeen.Before(cutoff) {
			delete(s.flows, id)
		}
	}
	if len(s.flows) <= s.opt.MaxFlows {
		return
	}
	type entry struct {
		id string
		at time.Time
	}
	entries := make([]entry, 0, len(s.flows))
	for id, f := range s.flows {
		entries = append(entries, entry{id: id, at: f.LastSeen})
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].at.Equal(entries[j].at) {
			return entries[i].at.Before(entries[j].at)
		}
		return entries[i].id < entries[j].id
	})
	for i := 0; i < len(entries)-s.opt.MaxFlows; i++ {
		delete(s.flows, entries[i].id)
	}
}

func (s *Store) pruneOpsLocked(now time.Time) {
	cutoff := now.Add(-s.opt.MaxAge)
	if len(s.ops) > 0 {
		kept := s.ops[:0]
		for _, ev := range s.ops {
			if !ev.Time.IsZero() && ev.Time.Before(cutoff) {
				continue
			}
			kept = append(kept, ev)
		}
		s.ops = kept
	}
	if len(s.ops) <= s.opt.MaxOps {
		return
	}
	idx := make([]int, len(s.ops))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(i, j int) bool {
		ai, aj := s.ops[idx[i]], s.ops[idx[j]]
		if !ai.Time.Equal(aj.Time) {
			return ai.Time.After(aj.Time)
		}
		return idx[i] > idx[j]
	})
	keep := idx[:s.opt.MaxOps]
	sort.Ints(keep)
	next := make([]OpEvent, len(keep))
	for i, k := range keep {
		next[i] = s.ops[k]
	}
	s.ops = next
}
