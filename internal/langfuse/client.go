package langfuse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"aicapture/internal/metrics"
)

type Config struct {
	Host           string
	PublicKey      string
	SecretKey      string
	BatchSize      int
	FlushInterval  time.Duration
	RequestTimeout time.Duration
	MaxRetries     int
	RetryBackoff   time.Duration
	QueueSize      int
	OnError        func(error)
}

type Client struct {
	cfg        Config
	endpoint   string
	httpClient *http.Client
	queue      chan metrics.Record
	done       chan struct{}
	ctx        context.Context
	cancel     context.CancelFunc

	mu        sync.RWMutex
	closed    bool
	closeOnce sync.Once
}

func New(cfg Config) (*Client, error) {
	cfg.Host = strings.TrimRight(strings.TrimSpace(cfg.Host), "/")
	if cfg.Host == "" {
		return nil, errors.New("langfuse host is required")
	}
	u, err := url.Parse(cfg.Host)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid langfuse host %q", cfg.Host)
	}
	if strings.TrimSpace(cfg.PublicKey) == "" {
		return nil, errors.New("langfuse public key is required")
	}
	if strings.TrimSpace(cfg.SecretKey) == "" {
		return nil, errors.New("langfuse secret key is required")
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 50
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 2 * time.Second
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 10 * time.Second
	}
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = 3
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = 200 * time.Millisecond
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 256
	}
	if cfg.OnError == nil {
		cfg.OnError = func(error) {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{
		cfg:        cfg,
		endpoint:   cfg.Host + "/api/public/ingestion",
		httpClient: &http.Client{Timeout: cfg.RequestTimeout},
		queue:      make(chan metrics.Record, cfg.QueueSize),
		done:       make(chan struct{}),
		ctx:        ctx,
		cancel:     cancel,
	}
	go c.run()
	return c, nil
}

func (c *Client) Enqueue(r metrics.Record) bool {
	c.mu.RLock()
	if c.closed {
		c.mu.RUnlock()
		c.reportError(errors.New("langfuse client closed"))
		return false
	}
	select {
	case c.queue <- r:
		c.mu.RUnlock()
		return true
	default:
		c.mu.RUnlock()
		c.reportError(errors.New("langfuse queue full"))
		return false
	}
}

func (c *Client) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		close(c.queue)
		c.mu.Unlock()
	})
	select {
	case <-c.done:
		c.cancel()
		return nil
	case <-ctx.Done():
		c.cancel()
		return ctx.Err()
	}
}

func (c *Client) reportError(err error) {
	if c.cfg.OnError != nil {
		c.cfg.OnError(err)
	}
}

func (c *Client) run() {
	defer close(c.done)
	var batch []metrics.Record
	var timer *time.Timer
	var timerC <-chan time.Time

	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerC = nil
		}
	}
	flush := func() {
		if len(batch) > 0 {
			c.send(batch)
			batch = nil
		}
		stopTimer()
	}

	for {
		select {
		case r, ok := <-c.queue:
			if !ok {
				flush()
				return
			}
			batch = append(batch, r)
			if len(batch) == 1 {
				timer = time.NewTimer(c.cfg.FlushInterval)
				timerC = timer.C
			}
			if len(batch) >= c.cfg.BatchSize {
				flush()
			}
		case <-timerC:
			flush()
		}
	}
}

func (c *Client) send(batch []metrics.Record) {
	events := make([]IngestionEvent, 0, len(batch)*2)
	for _, r := range batch {
		events = append(events, Events(r)...)
	}
	payload, err := json.Marshal(struct {
		Batch []IngestionEvent `json:"batch"`
	}{Batch: events})
	if err != nil {
		c.reportError(fmt.Errorf("langfuse export: %w", err))
		return
	}
	var lastErr error
	for attempt := 0; attempt <= c.cfg.MaxRetries; attempt++ {
		if attempt > 0 {
			backoff := c.cfg.RetryBackoff
			for i := 1; i < attempt; i++ {
				backoff *= 2
				if backoff >= 2*time.Second {
					backoff = 2 * time.Second
					break
				}
			}
			if backoff > 2*time.Second {
				backoff = 2 * time.Second
			}
			if !sleepContext(c.ctx, backoff) {
				return
			}
		}
		if err := c.post(payload); err == nil {
			return
		} else {
			lastErr = err
		}
		if c.ctx.Err() != nil {
			return
		}
	}
	if lastErr != nil {
		c.reportError(fmt.Errorf("langfuse export: %w", lastErr))
	}
}

func (c *Client) post(payload []byte) error {
	req, err := http.NewRequestWithContext(c.ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.cfg.PublicKey, c.cfg.SecretKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
