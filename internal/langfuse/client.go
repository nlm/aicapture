package langfuse

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nlm/aicapture/internal/metrics"
)

type Config struct {
	Host           string
	PublicKey      string
	SecretKey      string
	BatchSize      int
	FlushInterval  time.Duration
	RequestTimeout time.Duration
	// RetryFor is how long to keep trying to deliver a batch. MaxRetries, if
	// set, is a further limit.
	RetryFor     time.Duration
	MaxRetries   int
	RetryBackoff time.Duration
	QueueSize    int
	Transport    http.RoundTripper
	// OnLoss is told how many records could not be delivered, and why.
	OnLoss func(records int, err error)
	// OnDelay is told once when an outage begins.
	OnDelay func(error)
}

const (
	maxBackoff = 30 * time.Second
	// closingBackoff applies once the program is about to end.
	closingBackoff = 500 * time.Millisecond
	maxRetryAfter  = 5 * time.Minute
	maxAnswer      = 4 << 20
)

type Client struct {
	cfg        Config
	endpoint   string
	httpClient *http.Client
	queue      chan metrics.Record
	done       chan struct{}
	ctx        context.Context
	cancel     context.CancelFunc

	closing chan struct{}
	delayed bool // an outage was reported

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
	if cfg.RetryFor <= 0 {
		cfg.RetryFor = 15 * time.Minute
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = 200 * time.Millisecond
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 10000 // some 10 MB
	}
	if cfg.OnLoss == nil {
		cfg.OnLoss = func(int, error) {}
	}
	if cfg.OnDelay == nil {
		cfg.OnDelay = func(error) {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{
		cfg:        cfg,
		endpoint:   cfg.Host + "/api/public/ingestion",
		httpClient: &http.Client{Timeout: cfg.RequestTimeout, Transport: cfg.Transport},
		queue:      make(chan metrics.Record, cfg.QueueSize),
		done:       make(chan struct{}),
		closing:    make(chan struct{}),
		ctx:        ctx,
		cancel:     cancel,
	}
	go c.run()
	return c, nil
}

// Enqueue never waits. It returns false, and reports the loss, if there is no
// room.
func (c *Client) Enqueue(r metrics.Record) bool {
	r.RequestPayload, r.ResponsePayload = nil, nil // never exported
	if err := c.enqueue(r); err != nil {
		c.cfg.OnLoss(1, err)
		return false
	}
	return true
}

func (c *Client) enqueue(r metrics.Record) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return errors.New("langfuse client closed")
	}
	select {
	case c.queue <- r:
		return nil
	default:
		return errors.New("langfuse queue full")
	}
}

// Close delivers what is left, for as long as ctx allows.
func (c *Client) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		close(c.queue)
		close(c.closing)
		c.mu.Unlock()
	})
	defer c.cancel()
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		c.cancel()
		<-c.done // only counts what is left
		return ctx.Err()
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

// delivery is the part of a batch that still has to be accepted.
type delivery struct {
	events  []IngestionEvent
	records map[string]string // event id to exchange id
	lost    map[string]bool   // records that were counted already
}

func newDelivery(batch []metrics.Record) delivery {
	d := delivery{records: map[string]string{}, lost: map[string]bool{}}
	for _, r := range batch {
		for _, ev := range Events(r) {
			d.events = append(d.events, ev)
			d.records[ev.ID] = r.ExchangeID
		}
	}
	return d
}

// lose returns how many more records are incomplete without the events.
func (d delivery) lose(events []IngestionEvent) int {
	before := len(d.lost)
	for _, ev := range events {
		d.lost[d.records[ev.ID]] = true
	}
	return len(d.lost) - before
}

func (c *Client) lost(records int, err error) {
	if records > 0 {
		c.cfg.OnLoss(records, err)
	}
}

func (c *Client) send(batch []metrics.Record) {
	d := newDelivery(batch)
	deadline := time.Now().Add(c.cfg.RetryFor)
	backoff := c.cfg.RetryBackoff
	for attempt := 0; ; attempt++ {
		res := c.post(d.events)
		if res.err == nil && len(res.retry) == 0 {
			c.delayed = false
		}
		if len(res.rejected) > 0 {
			c.lost(d.lose(res.rejected), fmt.Errorf("rejected by langfuse: %w", res.reason))
		}
		if len(res.retry) == 0 {
			return
		}
		if res.tooLarge {
			if len(batch) == 1 {
				c.lost(1, res.err)
				return
			}
			c.send(batch[:len(batch)/2])
			c.send(batch[len(batch)/2:])
			return
		}
		d.events = res.retry
		wait := max(backoff, res.retryAfter)
		giveUp := c.ctx.Err() != nil || time.Now().Add(wait).After(deadline) || c.cfg.MaxRetries > 0 && attempt >= c.cfg.MaxRetries
		if !giveUp && !c.delayed {
			c.delayed = true
			c.cfg.OnDelay(fmt.Errorf("%w; retrying for up to %v", res.err, c.cfg.RetryFor))
		}
		if giveUp || !c.wait(wait) {
			c.lost(d.lose(d.events), res.err)
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// wait returns false if there is no time left. Closing cuts it short.
func (c *Client) wait(d time.Duration) bool {
	select {
	case <-c.closing:
		d = min(d, closingBackoff)
	default:
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-c.ctx.Done():
		return false
	case <-c.closingAfter(d):
		return true
	}
}

// closingAfter only applies to waits that are longer than those while closing.
func (c *Client) closingAfter(d time.Duration) <-chan struct{} {
	if d <= closingBackoff {
		return nil
	}
	return c.closing
}

// result says what became of the events of a request.
type result struct {
	retry      []IngestionEvent
	err        error // why to retry
	retryAfter time.Duration
	tooLarge   bool
	rejected   []IngestionEvent
	reason     error // for the first rejected one
}

func (c *Client) post(events []IngestionEvent) result {
	payload, err := json.Marshal(struct {
		Batch []IngestionEvent `json:"batch"`
	}{events})
	if err != nil {
		return result{rejected: events, reason: err}
	}
	req, err := http.NewRequestWithContext(c.ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return result{rejected: events, reason: err}
	}
	req.SetBasicAuth(c.cfg.PublicKey, c.cfg.SecretKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return result{retry: events, err: fmt.Errorf("langfuse export: %w", err)}
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	err = fmt.Errorf("langfuse export: status %d: %s", resp.StatusCode, bytes.TrimSpace(body[:min(len(body), 512)]))
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		if readErr != nil {
			// Sending an event again does no harm, it keeps its id.
			return result{retry: events, err: fmt.Errorf("langfuse export: read answer: %w", readErr)}
		}
		return partial(events, body)
	case code == http.StatusRequestEntityTooLarge:
		return result{retry: events, err: err, tooLarge: true}
	case temporary(code):
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return result{retry: events, err: err, retryAfter: min(time.Duration(max(seconds, 0))*time.Second, maxRetryAfter)}
	default:
		return result{rejected: events, reason: err}
	}
}

func temporary(status int) bool {
	return status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests
}

// partial reads which events of an accepted request were not accepted.
func partial(events []IngestionEvent, body []byte) result {
	var answer struct {
		Errors []struct {
			ID      string `json:"id"`
			Status  int    `json:"status"`
			Message string `json:"message"`
			Error   any    `json:"error"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return result{} // servers in between may answer without details
	}
	var res result
	for _, e := range answer.Errors {
		i := slices.IndexFunc(events, func(ev IngestionEvent) bool { return ev.ID == e.ID })
		if i < 0 {
			continue
		}
		err := fmt.Errorf("status %d: %s", e.Status, e.Message)
		if e.Error != nil {
			err = fmt.Errorf("%w: %.300v", err, e.Error)
		}
		if temporary(e.Status) {
			res.retry, res.err = append(res.retry, events[i]), cmp.Or(res.err, err)
		} else {
			res.rejected, res.reason = append(res.rejected, events[i]), cmp.Or(res.reason, err)
		}
	}
	return res
}
