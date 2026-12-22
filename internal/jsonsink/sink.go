package jsonsink

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"

	"aicapture/internal/metrics"
)

const (
	Schema           = "aicapture.request.v1"
	defaultQueueSize = 256
)

type recordJSON struct {
	Schema                string   `json:"schema"`
	ExchangeID            string   `json:"exchange_id"`
	ConnectionID          string   `json:"connection_id"`
	StreamID              string   `json:"stream_id"`
	Protocol              string   `json:"protocol"`
	StartedAt             *string  `json:"started_at"`
	Finished              bool     `json:"finished"`
	Provider              string   `json:"provider"`
	Host                  string   `json:"host"`
	Endpoint              string   `json:"endpoint"`
	Method                string   `json:"method"`
	Model                 string   `json:"model"`
	PID                   int64    `json:"pid"`
	Process               string   `json:"process"`
	Agent                 string   `json:"agent"`
	Stream                bool     `json:"stream"`
	HasReasoning          bool     `json:"has_reasoning"`
	Status                int      `json:"status"`
	Error                 string   `json:"error"`
	CaptureError          string   `json:"capture_error"`
	RequestBytes          int64    `json:"request_bytes"`
	ResponseBytes         int64    `json:"response_bytes"`
	RequestSentAt         *string  `json:"request_sent_at"`
	ResponseHeadersAt     *string  `json:"response_headers_at"`
	FirstTokenAt          *string  `json:"first_token_at"`
	LastTokenAt           *string  `json:"last_token_at"`
	EndAt                 *string  `json:"end_at"`
	HeadersMS             *float64 `json:"headers_ms"`
	TTFTMS                *float64 `json:"ttft_ms"`
	GenerationMS          *float64 `json:"generation_ms"`
	TotalMS               *float64 `json:"total_ms"`
	Chunks                *int     `json:"chunks"`
	InputTokens           *int64   `json:"input_tokens"`
	CacheReadTokens       *int64   `json:"cache_read_tokens"`
	CacheWriteTokens      *int64   `json:"cache_write_tokens"`
	OutputTokens          *int64   `json:"output_tokens"`
	OutputTokensEstimated *int64   `json:"output_tokens_estimated"`
	GapP50MS              *float64 `json:"gap_p50_ms"`
	GapP95MS              *float64 `json:"gap_p95_ms"`
	GapMaxMS              *float64 `json:"gap_max_ms"`
	OutputTPS             *float64 `json:"output_tps"`
	StopReason            string   `json:"stop_reason"`
}

func timestamp(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339Nano)
	return &s
}

func Encode(r metrics.Record) ([]byte, error) {
	return json.Marshal(recordJSON{
		Schema:                Schema,
		ExchangeID:            r.ExchangeID,
		ConnectionID:          r.ConnectionID,
		StreamID:              r.StreamID,
		Protocol:              r.Protocol,
		StartedAt:             timestamp(r.StartedAt),
		Finished:              r.Finished,
		Provider:              r.Provider,
		Host:                  r.Host,
		Endpoint:              r.Endpoint,
		Method:                r.Method,
		Model:                 r.Model,
		PID:                   r.PID,
		Process:               r.PName,
		Agent:                 r.Agent,
		Stream:                r.Stream,
		HasReasoning:          r.HasReasoning,
		Status:                r.Status,
		Error:                 r.Error,
		CaptureError:          r.CaptureError,
		RequestBytes:          r.RequestBytes,
		ResponseBytes:         r.ResponseBytes,
		RequestSentAt:         timestamp(r.RequestSentAt),
		ResponseHeadersAt:     timestamp(r.ResponseHeadersAt),
		FirstTokenAt:          timestamp(r.FirstTokenAt),
		LastTokenAt:           timestamp(r.LastTokenAt),
		EndAt:                 timestamp(r.EndAt),
		HeadersMS:             r.HeadersMS,
		TTFTMS:                r.TTFTMS,
		GenerationMS:          r.GenerationMS,
		TotalMS:               r.TotalMS,
		Chunks:                r.Chunks,
		InputTokens:           r.InputTokens,
		CacheReadTokens:       r.CacheReadTokens,
		CacheWriteTokens:      r.CacheWriteTokens,
		OutputTokens:          r.OutputTokens,
		OutputTokensEstimated: r.OutputTokensEstimated,
		GapP50MS:              r.GapP50MS,
		GapP95MS:              r.GapP95MS,
		GapMaxMS:              r.GapMaxMS,
		OutputTPS:             r.OutputTPS,
		StopReason:            r.StopReason,
	})
}

type Writer struct {
	out       io.Writer
	queue     chan metrics.Record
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
		queue:    make(chan metrics.Record, queueSize),
		done:     make(chan struct{}),
		finished: make(chan struct{}),
	}
	go w.run()
	return w
}

func (w *Writer) Enqueue(r metrics.Record) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed || w.failed {
		return false
	}
	select {
	case w.queue <- r:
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
	for r := range w.queue {
		if w.Err() != nil {
			continue
		}
		data, err := Encode(r)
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
