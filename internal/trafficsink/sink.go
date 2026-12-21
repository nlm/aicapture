package trafficsink

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"

	"aicapture/internal/live"
)

const (
	Schema           = "aicapture.traffic.v1"
	defaultQueueSize = 256
)

type flowJSON struct {
	Schema           string   `json:"schema"`
	FlowID           string   `json:"flow_id"`
	Agent            string   `json:"agent"`
	PID              int64    `json:"pid"`
	Comm             string   `json:"comm"`
	Cgroup           string   `json:"cgroup"`
	Protocol         string   `json:"protocol"`
	LocalAddr        string   `json:"local_addr"`
	RemoteAddr       string   `json:"remote_addr"`
	Host             string   `json:"host"`
	HostSource       string   `json:"host_source"`
	DNSNames         []string `json:"dns_names"`
	FirstSeenMS      int64    `json:"first_seen_ms"`
	LastSeenMS       int64    `json:"last_seen_ms"`
	BytesOut         int64    `json:"bytes_out"`
	BytesIn          int64    `json:"bytes_in"`
	PacketsOut       int64    `json:"packets_out"`
	PacketsIn        int64    `json:"packets_in"`
	Classification   string   `json:"classification"`
	InferenceDecoded bool     `json:"inference_decoded"`
}

func unixMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func Encode(f live.Flow) ([]byte, error) {
	dnsNames := f.DNSNames
	if dnsNames == nil {
		dnsNames = []string{}
	}
	return json.Marshal(flowJSON{
		Schema:           Schema,
		FlowID:           f.FlowID,
		Agent:            f.Agent,
		PID:              f.PID,
		Comm:             f.Comm,
		Cgroup:           f.Cgroup,
		Protocol:         f.Protocol,
		LocalAddr:        f.LocalAddr,
		RemoteAddr:       f.RemoteAddr,
		Host:             f.Host,
		HostSource:       f.HostSource,
		DNSNames:         dnsNames,
		FirstSeenMS:      unixMillis(f.FirstSeen),
		LastSeenMS:       unixMillis(f.LastSeen),
		BytesOut:         f.BytesOut,
		BytesIn:          f.BytesIn,
		PacketsOut:       f.PacketsOut,
		PacketsIn:        f.PacketsIn,
		Classification:   f.Classification,
		InferenceDecoded: f.InferenceDecoded,
	})
}

type Writer struct {
	out       io.Writer
	queue     chan live.Flow
	done      chan struct{}
	finished  chan struct{}
	doneOnce  sync.Once
	closeOnce sync.Once

	mu     sync.RWMutex
	closed bool
	failed bool
	err    error
}

func NewWriter(out io.Writer, queueSize int) *Writer {
	if queueSize <= 0 {
		queueSize = defaultQueueSize
	}
	w := &Writer{
		out:      out,
		queue:    make(chan live.Flow, queueSize),
		done:     make(chan struct{}),
		finished: make(chan struct{}),
	}
	go w.run()
	return w
}

func (w *Writer) Enqueue(f live.Flow) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed || w.failed {
		return false
	}
	select {
	case w.queue <- f:
		return true
	default:
		return false
	}
}

func (w *Writer) Done() <-chan struct{} { return w.done }

func (w *Writer) Err() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.err
}

func (w *Writer) Close(ctx context.Context) error {
	w.closeOnce.Do(func() {
		w.mu.Lock()
		w.closed = true
		close(w.queue)
		w.mu.Unlock()
	})
	select {
	case <-w.finished:
		return w.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Writer) run() {
	defer func() {
		w.doneOnce.Do(func() { close(w.done) })
		close(w.finished)
	}()
	for f := range w.queue {
		if w.Err() != nil {
			continue
		}
		data, err := Encode(f)
		if err == nil {
			line := append(data, '\n')
			var n int
			n, err = w.out.Write(line)
			if err == nil && n != len(line) {
				err = io.ErrShortWrite
			}
		}
		if err != nil {
			w.mu.Lock()
			if w.err == nil {
				w.err = err
				w.failed = true
			}
			w.mu.Unlock()
			w.doneOnce.Do(func() { close(w.done) })
		}
	}
}
