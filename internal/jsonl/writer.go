// Package jsonl writes JSON lines without ever making the caller wait.
package jsonl

import (
	"context"
	"io"
	"sync"
)

const defaultQueueSize = 256

// Line produces one line, without the line break.
type Line func() ([]byte, error)

type Writer struct {
	out       io.Writer
	queue     chan Line
	done      chan struct{}
	finished  chan struct{}
	doneOnce  sync.Once
	closeOnce sync.Once

	mu     sync.RWMutex
	closed bool
	err    error
}

func NewWriter(out io.Writer, queueSize int) *Writer {
	if queueSize <= 0 {
		queueSize = defaultQueueSize
	}
	w := &Writer{
		out:      out,
		queue:    make(chan Line, queueSize),
		done:     make(chan struct{}),
		finished: make(chan struct{}),
	}
	go w.run()
	return w
}

// Enqueue returns false if the line can't be written, because the queue is
// full, the output failed, or the writer is closed.
func (w *Writer) Enqueue(line Line) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed || w.err != nil {
		return false
	}
	select {
	case w.queue <- line:
		return true
	default:
		return false
	}
}

// Pending returns how many lines are not written yet.
func (w *Writer) Pending() int { return len(w.queue) }

// Done is closed when writing has failed or everything is written.
func (w *Writer) Done() <-chan struct{} { return w.done }

func (w *Writer) Err() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.err
}

// Close writes what is queued, for as long as ctx allows.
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
	for line := range w.queue {
		if w.Err() != nil {
			continue
		}
		if err := w.write(line); err != nil {
			w.mu.Lock()
			w.err = err
			w.mu.Unlock()
			w.doneOnce.Do(func() { close(w.done) })
		}
	}
}

func (w *Writer) write(line Line) error {
	data, err := line()
	if err != nil {
		return err
	}
	data = append(data, '\n')
	n, err := w.out.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	return err
}
