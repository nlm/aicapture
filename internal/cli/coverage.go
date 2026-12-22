package cli

import (
	"sync"
	"time"

	"aicapture/internal/bundledtls"
	"aicapture/internal/eventsink"
	"aicapture/internal/live"
	"aicapture/internal/profiles"
)

// unreadableAfter is how long an agent has to talk to an inference API
// without a single readable request before we say that it can't be read.
const unreadableAfter = 30 * time.Second

// coverageTracker tells how much can be seen of each agent, and what is
// missing.
type coverageTracker struct {
	set  *profiles.Set
	emit func(eventsink.Event)

	mu    sync.Mutex
	state map[string]string
}

func newCoverageTracker(set *profiles.Set, emit func(eventsink.Event)) *coverageTracker {
	return &coverageTracker{set: set, emit: emit, state: map[string]string{}}
}

func (c *coverageTracker) op(ev live.OpEvent) {
	switch ev.Code {
	case "data_lost", "connection_unreadable", "traffic_lost", "processes_unwatched":
		c.emit(eventsink.Event{Time: ev.Time, Type: eventsink.TypeDataLoss, Agent: ev.Agent, Source: eventsink.SourceCapture,
			Code: ev.Code, Count: ev.Count, Bytes: ev.Bytes, Detail: ev.Message})
	case "probe_started":
		c.probe(ev, eventsink.Decoded)
	case "probe_skipped", "probe_exited":
		c.probe(ev, eventsink.TrafficOnly)
	}
}

func (c *coverageTracker) probe(ev live.OpEvent, coverage string) {
	for _, name := range c.set.Names() {
		resolved, ok := c.set.Get(name)
		if ok && (ev.Probe == bundledtls.StatusName(name) || probeMatchesProfile(ev.Probe, resolved.Profile)) {
			c.change(name, coverage, ev.Probe+": "+ev.Message, ev.Time)
		}
	}
}

// inference notes that a request was read.
func (c *coverageTracker) inference(agent string) {
	c.change(agent, eventsink.Decoded, "a request was read", time.Now())
}

func (c *coverageTracker) flow(f live.Flow) {
	if f.Classification != live.ClassInference || f.InferenceDecoded || f.BytesIn == 0 || f.LastSeen.Sub(f.FirstSeen) < unreadableAfter {
		return
	}
	c.mu.Lock()
	known := c.state[f.Agent] != ""
	c.mu.Unlock()
	if !known {
		c.change(f.Agent, eventsink.TrafficOnly, "uses an inference API, but its requests can't be read", f.LastSeen)
	}
}

func (c *coverageTracker) change(agent, coverage, detail string, at time.Time) {
	c.mu.Lock()
	same := agent == "" || c.state[agent] == coverage
	if !same {
		c.state[agent] = coverage
	}
	c.mu.Unlock()
	if !same {
		c.emit(eventsink.Event{Time: at, Type: eventsink.TypeCoverage, Agent: agent, Coverage: coverage, Detail: detail})
	}
}
