package jsonl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func line(id string) Line {
	return func() ([]byte, error) { return []byte(`{"flow_id":"` + id + `"}`), nil }
}

func TestWriterWritesJSONLines(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf, 4)
	if !w.Enqueue(line("f1")) {
		t.Fatal("first enqueue failed")
	}
	if !w.Enqueue(line("f2")) {
		t.Fatal("second enqueue failed")
	}
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSuffix(buf.String(), "\n")
	lines := strings.Split(text, "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d: %q", len(lines), buf.String())
	}
	for i, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("line not JSON: %v: %q", err, line)
		}
		if obj["flow_id"] != "f"+string(rune('1'+i)) {
			t.Fatalf("flow_id = %v", obj["flow_id"])
		}
	}
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

func TestWriterEPIPE(t *testing.T) {
	w := NewWriter(errWriter{err: syscall.EPIPE}, 4)
	if !w.Enqueue(line("f1")) {
		t.Fatal("enqueue failed")
	}
	select {
	case <-w.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed after EPIPE")
	}
	if !errors.Is(w.Err(), syscall.EPIPE) {
		t.Fatalf("Err = %v, want EPIPE", w.Err())
	}
	if w.Enqueue(line("f2")) {
		t.Fatal("Enqueue should fail after terminal write error")
	}
	if err := w.Close(context.Background()); !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("Close = %v, want EPIPE", err)
	}
}

type blockingWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(p), nil
}

func TestWriterCloseTimeout(t *testing.T) {
	bw := &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	w := NewWriter(bw, 4)
	if !w.Enqueue(line("f1")) {
		t.Fatal("enqueue failed")
	}
	select {
	case <-bw.started:
	case <-time.After(time.Second):
		t.Fatal("worker did not start writing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err := w.Close(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v, want DeadlineExceeded", err)
	}
	close(bw.release)
	select {
	case <-w.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed after release")
	}
}

func TestWriterQueueFullNonBlocking(t *testing.T) {
	bw := &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	w := NewWriter(bw, 1)
	if !w.Enqueue(line("f1")) {
		t.Fatal("first enqueue failed")
	}
	select {
	case <-bw.started:
	case <-time.After(time.Second):
		t.Fatal("worker did not start writing")
	}
	if !w.Enqueue(line("f2")) {
		t.Fatal("second enqueue should fit queue")
	}
	done := make(chan bool, 1)
	go func() { done <- w.Enqueue(line("f3")) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("third enqueue should fail when queue is full")
		}
	case <-time.After(100 * time.Millisecond):
		close(bw.release)
		t.Fatal("Enqueue blocked on full queue")
	}
	close(bw.release)
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
