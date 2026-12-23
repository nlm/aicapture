package langfuse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/metrics"
)

func TestNewValidatesConfig(t *testing.T) {
	bad := []Config{
		{PublicKey: "pk", SecretKey: "sk"},
		{Host: "ftp://example.com", PublicKey: "pk", SecretKey: "sk"},
		{Host: "http://", PublicKey: "pk", SecretKey: "sk"},
		{Host: "https://example.com", SecretKey: "sk"},
		{Host: "https://example.com", PublicKey: "pk"},
	}
	for _, cfg := range bad {
		if c, err := New(cfg); err == nil {
			_ = c.Close(context.Background())
			t.Fatalf("New(%+v) succeeded, want error", cfg)
		}
	}
}

func TestClientSendsBatchWithAuthAndRetriesIdempotently(t *testing.T) {
	var mu sync.Mutex
	var bodies [][]byte
	var paths []string
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		pub, sec, ok := r.BasicAuth()
		if !ok || pub != "pk" || sec != "sk" || r.Method != http.MethodPost {
			t.Errorf("bad auth/method: %v %v %v", ok, pub, sec)
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, body)
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if attempts < 3 {
			http.Error(w, "retry", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
	}))
	defer srv.Close()
	var onErr []error
	c, err := New(Config{
		Host: srv.URL, PublicKey: "pk", SecretKey: "sk",
		BatchSize: 1, FlushInterval: time.Hour, MaxRetries: 3,
		RetryBackoff: time.Millisecond, QueueSize: 4,
		OnLoss: func(_ int, err error) { onErr = append(onErr, err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Enqueue(metrics.Record{ExchangeID: "e1", StartedAt: time.Now(), Finished: true}) {
		t.Fatal("enqueue failed")
	}
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if attempts != 3 || len(bodies) == 0 {
		t.Fatalf("attempts=%d bodies=%d", attempts, len(bodies))
	}
	for _, body := range bodies {
		if !bytes.Equal(body, bodies[0]) {
			t.Fatalf("retry payload changed:\n%s\n%s", body, bodies[0])
		}
	}
	for _, path := range paths {
		if path != "/api/public/ingestion" {
			t.Fatalf("path = %q", path)
		}
	}
	var payload struct {
		Batch []IngestionEvent `json:"batch"`
	}
	if err := json.Unmarshal(bodies[0], &payload); err != nil || len(payload.Batch) != 2 {
		t.Fatalf("payload = %s err=%v", bodies[0], err)
	}
	if len(onErr) != 0 {
		t.Fatalf("unexpected OnLoss: %v", onErr)
	}
}

func TestClientBatchesBySizeAndDrainsOnClose(t *testing.T) {
	batches := make(chan int, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Batch []IngestionEvent `json:"batch"`
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("decode: %v", err)
		}
		batches <- len(payload.Batch)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c, err := New(Config{
		Host: srv.URL, PublicKey: "pk", SecretKey: "sk",
		BatchSize: 2, FlushInterval: time.Hour, QueueSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"e1", "e2", "e3"} {
		if !c.Enqueue(metrics.Record{ExchangeID: id, StartedAt: time.Now(), Finished: true}) {
			t.Fatalf("enqueue %s failed", id)
		}
	}
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := <-batches; got != 4 {
		t.Fatalf("first batch events = %d, want 4", got)
	}
	if got := <-batches; got != 2 {
		t.Fatalf("second batch events = %d, want 2", got)
	}
}

func TestClientFlushesPartialBatchOnInterval(t *testing.T) {
	done := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		done <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c, err := New(Config{
		Host: srv.URL, PublicKey: "pk", SecretKey: "sk",
		BatchSize: 50, FlushInterval: 20 * time.Millisecond, QueueSize: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Enqueue(metrics.Record{ExchangeID: "e1", StartedAt: time.Now(), Finished: true}) {
		t.Fatal("enqueue failed")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("partial batch was not flushed on interval")
	}
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClientReportsFailureAfterRetries(t *testing.T) {
	var attempts int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		mu.Unlock()
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer srv.Close()
	errCh := make(chan error, 2)
	c, err := New(Config{
		Host: srv.URL, PublicKey: "pk", SecretKey: "sk",
		BatchSize: 1, FlushInterval: time.Hour, MaxRetries: 2,
		RetryBackoff: time.Millisecond, QueueSize: 4,
		OnLoss: func(_ int, err error) { errCh <- err },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Enqueue(metrics.Record{ExchangeID: "e1", StartedAt: time.Now(), Finished: true}) {
		t.Fatal("enqueue failed")
	}
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errCh:
		if !strings.Contains(err.Error(), "langfuse export") {
			t.Fatalf("OnLoss = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("OnLoss not called")
	}
	mu.Lock()
	defer mu.Unlock()
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

func TestClientQueueFullNonBlocking(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	errCh := make(chan error, 4)
	c, err := New(Config{
		Host: srv.URL, PublicKey: "pk", SecretKey: "sk",
		BatchSize: 1, FlushInterval: time.Hour, QueueSize: 1,
		OnLoss: func(_ int, err error) { errCh <- err },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Enqueue(metrics.Record{ExchangeID: "e1", StartedAt: time.Now(), Finished: true}) {
		t.Fatal("first enqueue failed")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("worker did not start request")
	}
	if !c.Enqueue(metrics.Record{ExchangeID: "e2", StartedAt: time.Now(), Finished: true}) {
		close(release)
		t.Fatal("second enqueue should fill queue")
	}
	done := make(chan bool, 1)
	go func() {
		done <- c.Enqueue(metrics.Record{ExchangeID: "e3", StartedAt: time.Now(), Finished: true})
	}()
	select {
	case ok := <-done:
		if ok {
			close(release)
			t.Fatal("third enqueue should fail on full queue")
		}
	case <-time.After(100 * time.Millisecond):
		close(release)
		t.Fatal("Enqueue blocked on full queue")
	}
	select {
	case err := <-errCh:
		if !strings.Contains(err.Error(), "queue full") {
			close(release)
			t.Fatalf("OnLoss = %v, want queue full", err)
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("OnLoss not called for full queue")
	}
	close(release)
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClientCloseTimeoutCancelsBlockedRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c, err := New(Config{
		Host: srv.URL, PublicKey: "pk", SecretKey: "sk",
		BatchSize: 1, FlushInterval: time.Hour, RequestTimeout: 5 * time.Second,
		QueueSize: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Enqueue(metrics.Record{ExchangeID: "e1", StartedAt: time.Now(), Finished: true}) {
		t.Fatal("enqueue failed")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("worker did not start request")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err = c.Close(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		close(release)
		t.Fatalf("Close = %v, want DeadlineExceeded", err)
	}
	close(release)
}
