package pipeline

import (
	"errors"
	"sort"
	"time"

	"aicapture/internal/ecapture"
	"aicapture/internal/httpstream"
	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

const idleTimeout = 2 * time.Minute

type Options struct {
	Metrics  metrics.Options
	OnRecord func(metrics.Record)
	OnOps    func(store.OpEvent)
	Logf     func(format string, args ...any)
}

type Pipeline struct {
	st          *store.Store
	opts        Options
	reassembler *httpstream.Reassembler
	extractor   *metrics.Extractor
	flows       *flowTracker
	unparsed    map[string]int64
}

func NewPipeline(st *store.Store, opts Options) *Pipeline {
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.OnOps == nil {
		opts.OnOps = func(store.OpEvent) {}
	}
	p := &Pipeline{
		st:        st,
		opts:      opts,
		extractor: metrics.NewExtractor(opts.Metrics),
		unparsed:  make(map[string]int64),
	}
	p.flows = newFlowTracker(st, opts.Logf)
	p.reassembler = httpstream.NewReassembler(p.handleEvent)
	return p
}

func (p *Pipeline) HandleRecord(rec ecapture.Record) {
	p.flows.ObserveRecord(rec)
	p.reassembler.Feed(rec)
}

func (p *Pipeline) handleEvent(ev httpstream.Event) {
	p.flows.ObserveEvent(ev)
	if ev.Err != nil && errors.Is(ev.Err, httpstream.ErrUnparsed) {
		p.unparsed[ev.Err.Error()]++
		return
	}
	for _, r := range p.extractor.Handle(ev) {
		if err := p.st.Save(r); err != nil {
			p.opts.Logf("store save error: %v", err)
			p.opts.OnOps(store.OpEvent{
				Time:    time.Now(),
				Level:   "error",
				Probe:   "pipeline",
				Code:    "store_save",
				Message: err.Error(),
			})
		}
		if r.Finished && p.opts.OnRecord != nil {
			p.opts.OnRecord(r)
		}
	}
}

func (p *Pipeline) Sweep(now time.Time) {
	p.reassembler.Sweep(now, idleTimeout)
	p.flows.Flush(now)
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
		p.opts.OnOps(store.OpEvent{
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
	p.flows.Flush(time.Now())
}
