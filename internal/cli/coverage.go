package cli

import (
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/nlm/aicapture/internal/bundledtls"
	"github.com/nlm/aicapture/internal/eventsink"
	"github.com/nlm/aicapture/internal/flowspy"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/profiles"
)

// unreadableAfter is how long an agent has to talk to an inference API
// without a single readable request before we say that it can't be read.
const unreadableAfter = 30 * time.Second

const connectionsOnly = "connections only"

// coverageTracker tells how much can be seen of each agent, and what is
// missing.
type coverageTracker struct {
	set  *profiles.Set
	emit func(eventsink.Event)

	mu    sync.Mutex
	state map[string]agentCoverage
}

// agentCoverage is what the TUI shows.
type agentCoverage struct {
	state string // eventsink.Decoded or eventsink.TrafficOnly
	how   string
	why   string // for decoded agents, where the program is
}

func newCoverageTracker(set *profiles.Set, emit func(eventsink.Event)) *coverageTracker {
	return &coverageTracker{set: set, emit: emit, state: map[string]agentCoverage{}}
}

// hooks tell the tracker what a capture sees, and collector, if there is one,
// which connections are for inference.
func (c *coverageTracker) hooks(collector *flowspy.Collector) captureHooks {
	return captureHooks{
		OnOps: c.op,
		OnInference: func(pid int64, remote netip.AddrPort, agent, host string) {
			if collector != nil {
				collector.MarkInference(pid, remote, agent, host)
			}
			c.inference(agent)
		},
	}
}

func (c *coverageTracker) op(ev live.OpEvent) {
	switch ev.Code {
	case "data_lost", "connection_unreadable", "traffic_lost", "processes_unwatched", "unknown_endpoint", "answer_unread":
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
			c.change(name, probeCoverage(ev, coverage), ev.Probe+": "+ev.Message, ev.Time)
		}
	}
}

// inference notes that a request was read.
func (c *coverageTracker) inference(agent string) {
	c.change(agent, agentCoverage{state: eventsink.Decoded, how: "eCapture, OpenSSL"}, "a request was read", time.Now())
}

func (c *coverageTracker) flow(f live.Flow) {
	if f.Classification != live.ClassInference || f.InferenceDecoded || f.BytesIn == 0 || f.LastSeen.Sub(f.FirstSeen) < unreadableAfter {
		return
	}
	c.mu.Lock()
	known := c.state[f.Agent].state != ""
	c.mu.Unlock()
	if !known {
		why := "uses an inference API, but its requests can't be read"
		c.change(f.Agent, agentCoverage{state: eventsink.TrafficOnly, how: connectionsOnly, why: why}, why, f.LastSeen)
	}
}

// probeCoverage describes what a probe can or can't do.
func probeCoverage(ev live.OpEvent, state string) agentCoverage {
	kind, path, _ := strings.Cut(ev.Probe, ":")
	if state == eventsink.TrafficOnly {
		why := ev.Message
		if _, reason, ok := strings.Cut(why, "traffic only: "); ok {
			why = reason
		}
		return agentCoverage{state: state, how: connectionsOnly, why: why}
	}
	if kind == bundledtls.ProbeName {
		return agentCoverage{state: state, how: "aicapture probe", why: ev.Message}
	}
	return agentCoverage{state: state, how: "eCapture, Go TLS", why: path}
}

func (c *coverageTracker) of(agent string) agentCoverage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state[agent]
}

func (c *coverageTracker) change(agent string, coverage agentCoverage, detail string, at time.Time) {
	c.mu.Lock()
	same := agent == "" || c.state[agent].state == coverage.state
	if !same {
		c.state[agent] = coverage
	}
	c.mu.Unlock()
	if !same {
		c.emit(eventsink.Event{Time: at, Type: eventsink.TypeCoverage, Agent: agent, Coverage: coverage.state, Detail: detail})
	}
}
