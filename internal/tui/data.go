package tui

import (
	"cmp"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

// DataSource is what the screens are drawn from. *live.Store is one.
type DataSource interface {
	ListRequests(live.Query) []metrics.Record
	ListFlows(live.Query) []live.Flow
	RecentOps(since time.Time, limit int) []live.OpEvent
	ProfileStatuses() []live.ProfileStatus
	EngineStatuses() []live.EngineStatus
}

type snapshot struct {
	requests []metrics.Record
	flows    []live.Flow
	ops      []live.OpEvent
	profiles []live.ProfileStatus
	engines  []live.EngineStatus
}

func load(ds DataSource) snapshot {
	if ds == nil {
		return snapshot{}
	}
	return snapshot{
		requests: ds.ListRequests(live.Query{}),
		flows:    ds.ListFlows(live.Query{}),
		ops:      ds.RecentOps(time.Time{}, 0),
		profiles: ds.ProfileStatuses(),
		engines:  ds.EngineStatuses(),
	}
}

const unattributed = "unattributed"

// connection is a flow with what it did in the time window.
type connection struct {
	live.Flow
	out, in int64
	by      string // program that connected
	host    string
}

// agent is everything about one agent in the time window.
type agent struct {
	name     string
	profile  live.ProfileStatus
	requests []metrics.Record // newest first
	conns    []connection

	streaming, waiting           int
	unread                       int // answers in progress that can't be read
	finished, errors, incomplete int
	ttft50, ttft95, tps50        float64
	usage                        usage
	lastMinute                   int64
	transferred                  int64
	lastSeen                     time.Time
}

func (a agent) trafficOnly() bool { return a.profile.Coverage == live.TrafficOnly }

// usage adds up tokens.
type usage struct {
	in, out           int64
	cached, cacheable int64 // of the requests that say how much was cached
	anyIn, anyOut     bool
	estimated         bool
}

func (u *usage) add(r metrics.Record) {
	if r.InputTokens != nil {
		u.anyIn = true
		u.in += *r.InputTokens
		if r.CacheReadTokens != nil {
			u.cached += *r.CacheReadTokens
			u.cacheable += *r.InputTokens
		}
	}
	if n, estimated := outputTokens(r); n >= 0 {
		u.anyOut = true
		u.out += n
		u.estimated = u.estimated || estimated
	}
}

func (u usage) input() line {
	if !u.anyIn {
		return dim(none)
	}
	return txt(formatCount(u.in) + u.cachedShare(" (", ")"))
}

func (u usage) cachedShare(before, after string) string {
	if u.cacheable == 0 {
		return ""
	}
	return before + strconv.Itoa(int(math.Round(float64(u.cached)/float64(u.cacheable)*100))) + "%" + after
}

func (u usage) output() line {
	return known(u.anyOut, tilde(u.estimated)+formatCount(u.out))
}

func tilde(estimated bool) string {
	if estimated {
		return "~"
	}
	return ""
}

func outputTokens(r metrics.Record) (n int64, estimated bool) {
	switch {
	case r.OutputTokens != nil:
		return *r.OutputTokens, false
	case r.OutputTokensEstimated != nil:
		return *r.OutputTokensEstimated, true
	}
	return -1, false
}

func failed(r metrics.Record) bool {
	return r.Finished && (r.Error != "" || r.Status >= 400) && !incomplete(r)
}

// incomplete requests could not be observed from start to end.
func incomplete(r metrics.Record) bool {
	return r.Finished && r.CaptureError != "" && r.Status < 400
}

func value(p *float64) float64 {
	if p == nil || math.IsInf(*p, 0) {
		return math.NaN()
	}
	return *p
}

// measured is a value for averages, which incomplete requests don't have.
func measured(r metrics.Record, p *float64) float64 {
	if incomplete(r) {
		return math.NaN()
	}
	return value(p)
}

func percentile(values []float64, p float64) float64 {
	values = slices.DeleteFunc(slices.Clone(values), math.IsNaN)
	if len(values) == 0 {
		return math.NaN()
	}
	return metrics.Percentile(values, p)
}

// view is what the screens show of a snapshot: the part that is in the time
// window and matches the filter.
type view struct {
	agents   []agent
	requests []metrics.Record
	conns    []connection
	known    map[string]time.Time // when an agent's program first used a host
}

func (v view) agent(name string) (agent, bool) {
	i := slices.IndexFunc(v.agents, func(a agent) bool { return a.name == name })
	if i < 0 {
		return agent{}, false
	}
	return v.agents[i], true
}

func derive(s snapshot, now time.Time, span time.Duration, f filter) view {
	since := now.Add(-span)
	v := view{known: map[string]time.Time{}}
	agents := map[string]*agent{}
	get := func(name string) *agent {
		name = cmp.Or(name, unattributed)
		if agents[name] == nil {
			agents[name] = &agent{name: name}
		}
		return agents[name]
	}
	for _, p := range s.profiles {
		if p.Enabled && (len(p.MatchedPIDs) > 0 && f.agent(p.Name)) {
			get(p.Name)
		}
	}
	for _, r := range s.requests {
		r.Agent = cmp.Or(r.Agent, unattributed)
		if r.Finished && r.StartedAt.Before(since) || !f.request(r) {
			continue
		}
		v.requests = append(v.requests, r)
		a := get(r.Agent)
		a.requests = append(a.requests, r)
	}
	for _, flow := range s.flows {
		c := connection{Flow: flow, by: cmp.Or(programName(flow.ChildProcess), flow.Agent), host: flow.Host}
		c.Agent = cmp.Or(flow.Agent, unattributed)
		if c.host == "" {
			c.host = addressHost(flow.RemoteAddr)
		}
		key := destinationKey(c)
		if first, ok := v.known[key]; !ok || flow.FirstSeen.Before(first) {
			v.known[key] = flow.FirstSeen
		}
		if flow.LastSeen.Before(since) || !f.connection(c) {
			continue
		}
		a := get(c.Agent)
		for _, t := range flow.Activity {
			if !t.At.Before(since) {
				c.out += t.Out
				c.in += t.In
			}
			if t.At.After(now.Add(-time.Minute)) {
				a.lastMinute += t.Out + t.In
			}
		}
		v.conns = append(v.conns, c)
		a.conns = append(a.conns, c)
	}
	for _, p := range s.profiles {
		if a := agents[p.Name]; a != nil {
			a.profile = p
		}
	}
	for _, op := range slices.Backward(s.ops) { // the oldest first
		if a := agents[op.Agent]; a != nil {
			switch op.Code {
			case "answer_unread":
				a.unread++
			case "answer_unread_end":
				a.unread = max(0, a.unread-1) // the begin may be gone
			}
		}
	}
	for _, a := range agents {
		a.summarize()
		v.agents = append(v.agents, *a)
	}
	slices.SortFunc(v.agents, func(a, b agent) int { return strings.Compare(a.name, b.name) })
	return v
}

func (a *agent) summarize() {
	var ttft, tps []float64
	for _, r := range a.requests {
		switch {
		case !r.Finished && !r.FirstTokenAt.IsZero():
			a.streaming++
		case !r.Finished:
			a.waiting++
		default:
			a.finished++
			if failed(r) {
				a.errors++
			}
			if incomplete(r) {
				a.incomplete++
			}
		}
		ttft = append(ttft, measured(r, r.TTFTMS))
		tps = append(tps, measured(r, r.OutputTPS))
		a.usage.add(r)
	}
	a.ttft50, a.ttft95, a.tps50 = percentile(ttft, 50), percentile(ttft, 95), percentile(tps, 50)
	for _, c := range a.conns {
		a.transferred += c.out + c.in
		if c.LastSeen.After(a.lastSeen) {
			a.lastSeen = c.LastSeen
		}
	}
}

// history is one value per bar of a chart.
func history(now time.Time, span time.Duration, bars int, collect func(add func(time.Time, float64)), sum func([]float64) float64) []float64 {
	buckets := make([][]float64, bars)
	start := now.Add(-span)
	collect(func(at time.Time, v float64) {
		if at.Before(start) || at.After(now) || math.IsNaN(v) {
			return
		}
		i := min(bars-1, int(float64(at.Sub(start))/float64(span)*float64(bars)))
		buckets[i] = append(buckets[i], v)
	})
	out := make([]float64, bars)
	for i, b := range buckets {
		out[i] = sum(b)
	}
	return out
}

func median(values []float64) float64 { return percentile(values, 50) }

func (a agent) speedHistory(now time.Time, span time.Duration, bars int, of func(metrics.Record) *float64) []float64 {
	return history(now, span, bars, func(add func(time.Time, float64)) {
		for _, r := range a.requests {
			add(r.StartedAt, measured(r, of(r)))
		}
	}, median)
}

// trafficHistory is in bytes per minute.
func (a agent) trafficHistory(now time.Time, span time.Duration, bars int) []float64 {
	minutes := span.Minutes() / float64(bars)
	return history(now, span, bars, func(add func(time.Time, float64)) {
		for _, c := range a.conns {
			for _, t := range c.Activity {
				add(t.At, float64(t.Out+t.In))
			}
		}
	}, func(values []float64) (total float64) {
		for _, v := range values {
			total += v
		}
		return total / minutes
	})
}

func addressHost(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// programName turns git's helpers, such as git-remote-http, into git.
func programName(comm string) string {
	if strings.HasPrefix(comm, "git-remote") {
		return "git"
	}
	return comm
}

func destinationKey(c connection) string { return c.Agent + "\x00" + c.by + "\x00" + c.host }

// destination groups the connections of one program to one host.
type destination struct {
	agent, by, host string
	label           string
	decoded         bool
	conns           []connection
	out, in         int64
	lastSeen        time.Time
}

// destinations returns the busiest first.
func destinations(conns []connection) []destination {
	groups := map[string]*destination{}
	for _, c := range conns {
		key := destinationKey(c)
		d := groups[key]
		if d == nil {
			d = &destination{agent: c.Agent, by: c.by, host: c.host}
			groups[key] = d
		}
		d.conns = append(d.conns, c)
		d.out += c.out
		d.in += c.in
		d.decoded = d.decoded || c.InferenceDecoded
		if d.label == "" || c.Destination == "inference" {
			d.label = c.Destination
		}
		if c.LastSeen.After(d.lastSeen) {
			d.lastSeen = c.LastSeen
		}
	}
	var out []destination
	for _, d := range groups {
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b destination) int {
		return cmp.Or(cmp.Compare(b.out+b.in, a.out+a.in), strings.Compare(a.host, b.host), strings.Compare(a.by, b.by), strings.Compare(a.agent, b.agent))
	})
	return out
}

// what names the kind of destination.
func (d destination) what(trafficOnly, short bool) line {
	if d.label == "inference" && trafficOnly && !d.decoded {
		if short {
			return in(inkOrange, "not decoded")
		}
		return in(inkOrange, "inference, not decoded")
	}
	return labelText(d.label)
}

func labelText(label string) line {
	text := strings.ReplaceAll(label, "_", " ")
	switch label {
	case "inference":
		return in(inkBlue, text)
	case "telemetry":
		return in(inkOrange, text)
	case "", "other":
		return dim("other")
	}
	return txt(text)
}
