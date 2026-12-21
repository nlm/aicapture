package pipeline

import (
	"errors"
	"sort"
	"time"

	"aicapture/internal/ecapture"
	"aicapture/internal/httpstream"
	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

const idleTimeout = 2 * time.Minute

type Options struct {
	Metrics    metrics.Options
	Attribute  func(pid int64, pname string) string
	MetricsFor func(agent string) metrics.Options
	OnUpdate   func(metrics.Record)
	OnRecord   func(metrics.Record)
	OnOps      func(live.OpEvent)
	Logf       func(format string, args ...any)
}

type Pipeline struct {
	opts          Options
	reassembler   *httpstream.Reassembler
	extractors    map[string]*metrics.Extractor
	exchangeAgent map[string]string
	unparsed      map[string]int64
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
	}
	p.reassembler = httpstream.NewReassembler(p.handleEvent)
	return p
}

func (p *Pipeline) HandleRecord(rec ecapture.Record) {
	p.reassembler.Feed(rec)
}

func (p *Pipeline) handleEvent(ev httpstream.Event) {
	if ev.Err != nil && errors.Is(ev.Err, httpstream.ErrUnparsed) {
		p.unparsed[ev.Err.Error()]++
		return
	}
	if ev.Kind == httpstream.EventRequestHeaders {
		for _, x := range p.extractors {
			x.ClearRetired(ev.ExchangeID)
		}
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
	}
	if finished || ev.Kind == httpstream.EventError || !extractor.Tracks(ev.ExchangeID) {
		delete(p.exchangeAgent, ev.ExchangeID)
	}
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
	p.extractors[agent] = x
	return x
}

func zeroOptions(opt metrics.Options) bool {
	return len(opt.Providers) == 0 && len(opt.EndpointPatterns) == 0 && !opt.DetectAnyModelJSON
}

func (p *Pipeline) Sweep(now time.Time) {
	p.reassembler.Sweep(now, idleTimeout)
}

func (p *Pipeline) FlushOps(now time.Time) {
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
}
