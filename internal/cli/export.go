package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nlm/aicapture/internal/eventsink"
	"github.com/nlm/aicapture/internal/jsonl"
	"github.com/nlm/aicapture/internal/jsonsink"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
	"github.com/nlm/aicapture/internal/trafficsink"
)

const (
	exportQueue      = 4096 // lines
	flowInterval     = time.Second
	flowRetention    = 2 * time.Minute
	maxLateEvents    = 1000
	lossReportPeriod = 10 * time.Second
)

// exporter writes requests, connections and events as JSON lines. It never
// makes the capture wait for a slow reader; what doesn't fit is counted.
type exporter struct {
	w      *jsonl.Writer
	events bool
	stderr io.Writer
	losses *lossReporter

	mu       sync.Mutex
	flows    map[string]*exportedFlow
	late     []eventsink.Event // that had no room yet
	untold   map[string]int    // losses that no event was written for yet
	stop     chan struct{}
	stopped  sync.WaitGroup
	once     sync.Once
	closeErr error
}

// exportedFlow remembers what was last written about a connection. Most
// packets only change its counters, and those can wait a moment.
type exportedFlow struct {
	written live.Flow
	at      time.Time
	touched time.Time
	waiting *live.Flow
}

func newExporter(out, stderr io.Writer, events bool) *exporter {
	e := &exporter{
		w:      jsonl.NewWriter(out, exportQueue),
		events: events,
		stderr: stderr,
		flows:  map[string]*exportedFlow{},
		untold: map[string]int{},
		stop:   make(chan struct{}),
	}
	e.losses = newLossReporter(stderr, "json export", func(n int, reason string) {
		e.mu.Lock()
		e.untold[reason] += n
		e.mu.Unlock()
	})
	e.stopped.Go(func() {
		ticker := time.NewTicker(flowInterval)
		defer ticker.Stop()
		for {
			select {
			case <-e.stop:
				return
			case now := <-ticker.C:
				e.tick(now)
			}
		}
	})
	return e
}

func (e *exporter) emitRequest(r metrics.Record) {
	r.RequestPayload, r.ResponsePayload = nil, nil // never exported, so don't hold on to them
	if !e.w.Enqueue(jsonsink.Line(r)) && e.w.Err() == nil {
		e.losses.add(1, "requests not written, because the output is too slow")
	}
}

func (e *exporter) emitEvent(ev eventsink.Event) {
	if !e.events {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.late = append(e.late, ev); len(e.late) > maxLateEvents {
		e.late = e.late[1:]
	}
	e.writeEvents(ev.Time)
}

func (e *exporter) emitFlow(f live.Flow) {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	known := e.flows[f.FlowID]
	if known == nil {
		known = &exportedFlow{}
		e.flows[f.FlowID] = known
	} else if !worthTelling(known.written, f) && now.Sub(known.at) < flowInterval {
		known.waiting, known.touched = &f, now
		return
	}
	known.touched = now
	e.writeFlow(known, f, now)
}

// writeFlow keeps the update for later if there is no room now.
func (e *exporter) writeFlow(known *exportedFlow, f live.Flow, now time.Time) bool {
	if !e.w.Enqueue(trafficsink.Line(f)) {
		known.waiting = &f
		return false
	}
	known.written, known.at, known.waiting = f, now, nil
	return true
}

// worthTelling reports whether more than the counters changed.
func worthTelling(a, b live.Flow) bool {
	return a.Host != b.Host || a.HostSource != b.HostSource || a.Classification != b.Classification ||
		a.InferenceDecoded != b.InferenceDecoded || a.Destination != b.Destination || a.ChildProcess != b.ChildProcess ||
		a.Comm != b.Comm || a.Cgroup != b.Cgroup || !slices.Equal(a.DNSNames, b.DNSNames)
}

func (e *exporter) tick(now time.Time) {
	lost := 0
	e.mu.Lock()
	for id, known := range e.flows {
		if known.waiting != nil && now.Sub(known.at) >= flowInterval {
			e.writeFlow(known, *known.waiting, now)
		}
		if now.Sub(known.touched) > flowRetention {
			if known.waiting != nil {
				lost++
			}
			delete(e.flows, id)
		}
	}
	e.writeEvents(now)
	e.mu.Unlock()
	e.loseFlows(lost)
}

func (e *exporter) loseFlows(n int) {
	if n > 0 && e.w.Err() == nil {
		e.losses.add(n, "final connection updates not written, because the output is too slow")
	}
}

func (e *exporter) writeEvents(now time.Time) {
	for len(e.late) > 0 && e.w.Enqueue(eventsink.Line(e.late[0])) {
		e.late = e.late[1:]
	}
	if !e.events || len(e.late) > 0 {
		return
	}
	for _, reason := range slices.Sorted(maps.Keys(e.untold)) {
		ev := eventsink.Event{Time: now, Type: eventsink.TypeDataLoss, Source: eventsink.SourceExport, Code: "output_slow", Count: int64(e.untold[reason]), Detail: reason}
		if e.w.Enqueue(eventsink.Line(ev)) {
			delete(e.untold, reason)
		}
	}
}

// close writes what is left, for as long as ctx allows.
func (e *exporter) close(ctx context.Context) error {
	e.once.Do(func() {
		close(e.stop)
		e.stopped.Wait()
		now := time.Now()
		lost := 0
		e.mu.Lock()
		for _, known := range e.flows {
			if known.waiting != nil && !e.writeFlow(known, *known.waiting, now) {
				lost++
			}
		}
		e.mu.Unlock()
		e.loseFlows(lost)
		e.losses.flush()
		e.mu.Lock()
		e.writeEvents(now)
		e.mu.Unlock()
		e.closeErr = e.w.Close(ctx)
		if n := e.w.Pending(); n > 0 && e.w.Err() == nil {
			e.losses.add(n, "lines not written before the end")
		}
		e.losses.close()
	})
	return e.closeErr
}

func (e *exporter) requests() captureSink { return requestExport{e} }
func (e *exporter) traffic() trafficSink  { return trafficExport{e} }

type requestExport struct{ e *exporter }

func (s requestExport) Emit(r metrics.Record)           { s.e.emitRequest(r) }
func (s requestExport) Done() <-chan struct{}           { return s.e.w.Done() }
func (s requestExport) Close(ctx context.Context) error { return s.e.close(ctx) }

type trafficExport struct{ e *exporter }

func (s trafficExport) Emit(f live.Flow)                { s.e.emitFlow(f) }
func (s trafficExport) Done() <-chan struct{}           { return s.e.w.Done() }
func (s trafficExport) Close(ctx context.Context) error { return s.e.close(ctx) }

// lossReporter says on stderr what was lost: the first loss at once, more of
// them in summaries, and the total at the end.
type lossReporter struct {
	out    io.Writer
	name   string
	onLoss func(n int, reason string)

	mu      sync.Mutex
	waiting map[string]int
	timer   *time.Timer // set while there was a report recently
	total   int
	reports int
}

func newLossReporter(out io.Writer, name string, onLoss func(int, string)) *lossReporter {
	return &lossReporter{out: out, name: name, onLoss: onLoss, waiting: map[string]int{}}
}

func (l *lossReporter) add(n int, reason string) {
	l.onLoss(n, reason)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total += n
	l.waiting[reason] += n
	if l.timer == nil {
		l.report()
		l.timer = time.AfterFunc(lossReportPeriod, l.again)
	}
}

func (l *lossReporter) again() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.timer == nil {
		return // closed
	}
	if len(l.waiting) == 0 {
		l.timer = nil
		return
	}
	l.report()
	l.timer = time.AfterFunc(lossReportPeriod, l.again)
}

func (l *lossReporter) report() {
	for _, reason := range slices.Sorted(maps.Keys(l.waiting)) {
		fmt.Fprintf(l.out, "%s error: %d %s\n", l.name, l.waiting[reason], printable(reason))
		l.reports++
	}
	clear(l.waiting)
}

func (l *lossReporter) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.report()
}

func (l *lossReporter) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	l.report()
	if l.reports > 1 {
		fmt.Fprintf(l.out, "%s error: %d lost in all\n", l.name, l.total)
	}
}

// printable keeps text from other programs from controlling the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
