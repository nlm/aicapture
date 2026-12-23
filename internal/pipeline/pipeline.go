package pipeline

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/httpstream"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

const idleTimeout = 2 * time.Minute

type Options struct {
	Metrics     metrics.Options
	Attribute   func(pid int64, pname string) string
	MetricsFor  func(agent string) metrics.Options
	OnUpdate    func(metrics.Record)
	OnRecord    func(metrics.Record)
	OnInference func(pid int64, remote netip.AddrPort, agent, host string)
	OnOps       func(live.OpEvent)
	Logf        func(format string, args ...any)
}

type connTuple struct {
	local  netip.AddrPort
	remote netip.AddrPort
}

type loss struct{ gaps, bytes int64 }

type endpoint struct{ agent, url string }

const maxUnknownEndpoints = 100

type Pipeline struct {
	opts          Options
	reassembler   *httpstream.Reassembler
	extractors    map[string]*metrics.Extractor
	exchangeAgent map[string]string
	unparsed      map[string]int64
	losses        map[string]loss    // by agent
	unknown       map[endpoint]int64 // not reported yet
	connTuples    map[string]connTuple
	seenInference map[string]bool
}

func NewPipeline(opts Options) *Pipeline {
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.OnOps == nil {
		opts.OnOps = func(live.OpEvent) {}
	}
	p := &Pipeline{
		opts:          opts,
		extractors:    make(map[string]*metrics.Extractor),
		exchangeAgent: make(map[string]string),
		unparsed:      make(map[string]int64),
		losses:        make(map[string]loss),
		unknown:       make(map[endpoint]int64),
		connTuples:    make(map[string]connTuple),
		seenInference: make(map[string]bool),
	}
	p.reassembler = httpstream.NewReassembler(p.handleEvent)
	return p
}

func (p *Pipeline) HandleRecord(rec ecapture.Record) {
	p.trackConnection(rec)
	p.reassembler.Feed(rec)
	if rec.Kind == "stream_end" && rec.ConnectionID != "" {
		delete(p.connTuples, rec.Probe+"|"+rec.ConnectionID)
		delete(p.connTuples, rec.ConnectionID)
	}
}

func (p *Pipeline) trackConnection(rec ecapture.Record) {
	if rec.ConnectionID == "" {
		return
	}
	src, srcOK := parseAddrPort(rec.SrcIP, rec.SrcPort)
	dst, dstOK := parseAddrPort(rec.DstIP, rec.DstPort)
	if !srcOK && !dstOK {
		return
	}
	var tuple connTuple
	if rec.Direction == "request" {
		// Request records are oriented client -> server.
		tuple.local, tuple.remote = src, dst
	} else {
		// Response records are oriented server -> client; fall back to the
		// destination as local when a request record was not seen first.
		tuple.local, tuple.remote = dst, src
	}
	p.connTuples[rec.Probe+"|"+rec.ConnectionID] = tuple
	p.connTuples[rec.ConnectionID] = tuple
}

func parseAddrPort(ip string, port uint32) (netip.AddrPort, bool) {
	if ip == "" || port > 65535 {
		return netip.AddrPort{}, false
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(addr.Unmap(), uint16(port)), true
}

func (p *Pipeline) connTuple(probe, connID string) (connTuple, bool) {
	if connID == "" {
		return connTuple{}, false
	}
	if tuple, ok := p.connTuples[probe+"|"+connID]; ok {
		return tuple, true
	}
	tuple, ok := p.connTuples[connID]
	return tuple, ok
}

func (p *Pipeline) handleEvent(ev httpstream.Event) {
	if ev.Err != nil && errors.Is(ev.Err, httpstream.ErrUnparsed) {
		p.unparsed[ev.Err.Error()]++
		return
	}
	if ev.Kind == httpstream.EventGap {
		p.handleGap(ev)
		return
	}
	if ev.Kind == httpstream.EventRequestHeaders {
		for _, x := range p.extractors {
			x.ClearRetired(ev.ExchangeID)
		}
		delete(p.seenInference, ev.ExchangeID)
	} else if p.exchangeRetired(ev.ExchangeID) {
		delete(p.exchangeAgent, ev.ExchangeID)
		return
	}
	agent, ok := p.exchangeAgent[ev.ExchangeID]
	if !ok {
		if p.opts.Attribute != nil {
			agent = p.opts.Attribute(ev.PID, ev.PName)
		}
		p.exchangeAgent[ev.ExchangeID] = agent
	}
	extractor := p.extractorFor(agent)
	finished := false
	for _, r := range extractor.Handle(ev) {
		r.Agent = agent
		if p.opts.OnUpdate != nil {
			p.opts.OnUpdate(r)
		}
		if r.Finished {
			finished = true
			if p.opts.OnRecord != nil {
				p.opts.OnRecord(r)
			}
		}
		if p.opts.OnInference != nil && !p.seenInference[r.ExchangeID] {
			connID := r.ConnectionID
			if connID == "" {
				connID = ev.ConnectionID
			}
			if tuple, ok := p.connTuple(ev.Probe, connID); ok && tuple.remote.IsValid() {
				p.seenInference[r.ExchangeID] = true
				p.opts.OnInference(r.PID, tuple.remote, agent, r.Host)
			}
		}
		if r.Finished {
			delete(p.seenInference, r.ExchangeID)
		}
	}
	if finished || ev.Kind == httpstream.EventError || !extractor.Tracks(ev.ExchangeID) {
		delete(p.exchangeAgent, ev.ExchangeID)
	}
}

func (p *Pipeline) handleGap(ev httpstream.Event) {
	agent := ""
	if p.opts.Attribute != nil {
		agent = p.opts.Attribute(ev.PID, ev.PName)
	}
	if ev.Err != nil {
		p.opts.OnOps(live.OpEvent{
			Time:    ev.Time,
			Level:   "warn",
			Probe:   "pipeline",
			Code:    "connection_unreadable",
			Message: fmt.Sprintf("requests from %q on this connection are hidden until it reconnects: %v", ev.PName, ev.Err),
			Count:   1,
			Agent:   agent,
		})
		return
	}
	loss := p.losses[agent]
	loss.gaps++
	loss.bytes += ev.Lost
	p.losses[agent] = loss
}

func (p *Pipeline) exchangeRetired(exchangeID string) bool {
	for _, x := range p.extractors {
		if x.Retired(exchangeID) {
			return true
		}
	}
	return false
}

func (p *Pipeline) extractorFor(agent string) *metrics.Extractor {
	if x := p.extractors[agent]; x != nil {
		return x
	}
	opt := p.opts.Metrics
	if p.opts.MetricsFor != nil {
		got := p.opts.MetricsFor(agent)
		if agent != "" || !zeroOptions(got) {
			opt = got
		}
	}
	x := metrics.NewExtractor(opt)
	if agent != "" {
		x.OnUnrecorded = func(host, path string) { p.unrecorded(endpoint{agent, urlPattern(host, path)}) }
	}
	p.extractors[agent] = x
	return x
}

// unrecorded reports an endpoint at once when it is first seen, and counts
// further requests for the next summary.
func (p *Pipeline) unrecorded(e endpoint) {
	if _, known := p.unknown[e]; known {
		p.unknown[e]++
	} else if len(p.unknown) < maxUnknownEndpoints {
		p.unknown[e] = 0
		p.reportUnrecorded(e, 1, time.Now())
	}
}

func (p *Pipeline) reportUnrecorded(e endpoint, n int64, at time.Time) {
	p.opts.OnOps(live.OpEvent{
		Time:    at,
		Level:   "warn",
		Probe:   "pipeline",
		Code:    "unknown_endpoint",
		Message: e.url + " answers like an inference API, but matches none of the endpoint patterns",
		Count:   n,
		Agent:   e.agent,
	})
}

// urlPattern is a URL that also fits other requests, and is safe to show.
func urlPattern(host, path string) string {
	segments := strings.Split(path[:min(len(path), 200)], "/")
	for i, s := range segments {
		if len(s) >= 8 && strings.ContainsAny(s, "0123456789") {
			segments[i] = "*" // probably an id
		}
	}
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, host[:min(len(host), 253)]+strings.Join(segments, "/"))
}

func zeroOptions(opt metrics.Options) bool {
	return len(opt.Providers) == 0 && len(opt.EndpointPatterns) == 0 && !opt.DetectAnyModelJSON && !opt.CapturePayloads
}

func (p *Pipeline) Sweep(now time.Time) {
	p.reassembler.Sweep(now, idleTimeout)
}

func (p *Pipeline) FlushOps(now time.Time) {
	for _, agent := range slices.Sorted(maps.Keys(p.losses)) {
		loss := p.losses[agent]
		p.opts.OnOps(live.OpEvent{
			Time:    now,
			Level:   "warn",
			Probe:   "pipeline",
			Code:    "data_lost",
			Message: fmt.Sprintf("%d bytes missing from captured traffic", loss.bytes),
			Count:   loss.gaps,
			Agent:   agent,
			Bytes:   loss.bytes,
		})
	}
	clear(p.losses)
	for e, n := range p.unknown {
		if n > 0 {
			p.reportUnrecorded(e, n, now)
			p.unknown[e] = 0
		}
	}
	if len(p.unparsed) == 0 {
		return
	}
	keys := make([]string, 0, len(p.unparsed))
	for k := range p.unparsed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p.opts.OnOps(live.OpEvent{
			Time:    now,
			Level:   "warn",
			Probe:   "pipeline",
			Code:    "unparsed",
			Message: k,
			Count:   p.unparsed[k],
		})
	}
	p.unparsed = make(map[string]int64)
}

func (p *Pipeline) Close() {
	p.reassembler.Close()
	p.FlushOps(time.Now())
}
