package langfuse

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nlm/aicapture/internal/metrics"
)

// fakeLangfuse answers each batch with what respond returns, without a
// network, so that tests can run on a fake clock.
type fakeLangfuse struct {
	mu      sync.Mutex
	batches [][]string // event ids
	at      []time.Time
	respond func(n int, ids []string) (status int, body string)
	header  http.Header
}

func (f *fakeLangfuse) RoundTrip(r *http.Request) (*http.Response, error) {
	var payload struct{ Batch []IngestionEvent }
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		return nil, err
	}
	var ids []string
	for _, ev := range payload.Batch {
		ids = append(ids, ev.ID)
	}
	f.mu.Lock()
	f.batches = append(f.batches, ids)
	f.at = append(f.at, time.Now())
	status, body := f.respond(len(f.batches), ids)
	f.mu.Unlock()
	return &http.Response{StatusCode: status, Header: f.header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, r.Context().Err()
}

type loss struct {
	n   int
	err string
}

type testClient struct {
	*Client
	losses []loss
	delays []error
}

func deliver(t *testing.T, f *fakeLangfuse, cfg Config, records int) *testClient {
	t.Helper()
	d := &testClient{}
	cfg.Host, cfg.PublicKey, cfg.SecretKey = "http://langfuse.test", "pk", "sk"
	cfg.Transport = f
	cfg.OnLoss = func(n int, err error) { d.losses = append(d.losses, loss{n, err.Error()}) }
	cfg.OnDelay = func(err error) { d.delays = append(d.delays, err) }
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.Client = c
	for i := range records {
		c.Enqueue(record(i))
	}
	return d
}

func record(i int) metrics.Record {
	return metrics.Record{ExchangeID: fmt.Sprint("e", i), StartedAt: time.Unix(int64(i), 0), Finished: true}
}

func rejection(id string, status int, message string) string {
	return fmt.Sprintf(`{"id":%q,"status":%d,"message":%q}`, id, status, message)
}

func TestRejectedEventsAreReportedAndTemporaryOnesRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLangfuse{}
		f.respond = func(n int, ids []string) (int, string) {
			if n > 1 {
				return 207, `{"successes":[],"errors":[]}`
			}
			// Both events of the first record are bad, one of the second is
			// only late.
			return 207, `{"successes":[],"errors":[` + strings.Join([]string{
				rejection(ids[0], 400, "bad trace"), rejection(ids[1], 400, "bad generation"), rejection(ids[3], 503, "busy"), rejection("unknown", 400, "?"),
			}, ",") + `]}`
		}
		d := deliver(t, f, Config{}, 3)
		time.Sleep(time.Minute)
		synctest.Wait()
		if err := d.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(f.batches) != 2 || !slices.Equal(f.batches[1], []string{f.batches[0][3]}) {
			t.Fatalf("batches = %v", f.batches)
		}
		if len(d.losses) != 1 || d.losses[0].n != 1 || !strings.Contains(d.losses[0].err, "bad trace") {
			t.Fatalf("losses = %+v", d.losses)
		}
	})
}

func TestOutageIsWaitedOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		f := &fakeLangfuse{}
		f.respond = func(int, []string) (int, string) {
			if time.Since(start) < 10*time.Minute {
				return 502, "down"
			}
			return 200, ""
		}
		d := deliver(t, f, Config{}, 1)
		time.Sleep(time.Minute)
		synctest.Wait()
		for i := range 1000 {
			d.Enqueue(record(100 + i))
		}
		time.Sleep(11 * time.Minute)
		synctest.Wait()
		if err := d.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(d.losses) != 0 || len(d.delays) != 1 {
			t.Fatalf("losses %v, delays %v", d.losses, d.delays)
		}
		if tries := len(f.batches); tries > 60 {
			t.Fatalf("%d requests during the outage", tries)
		}
	})
}

func TestLastingOutageGivesUpWithACount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLangfuse{respond: func(int, []string) (int, string) { return 502, "down" }}
		d := deliver(t, f, Config{}, 7)
		time.Sleep(20 * time.Minute)
		synctest.Wait()
		if len(d.losses) != 1 || d.losses[0].n != 7 || !strings.Contains(d.losses[0].err, "502") {
			t.Fatalf("losses = %+v", d.losses)
		}
		d.Close(t.Context())
	})
}

func TestPermanentErrorsAreNotRetried(t *testing.T) {
	for status, wantTries := range map[int]int{400: 1, 401: 1, 408: 2, 429: 2} {
		synctest.Test(t, func(t *testing.T) {
			f := &fakeLangfuse{header: http.Header{"Retry-After": {"20"}}}
			f.respond = func(n int, _ []string) (int, string) {
				if n > 1 {
					return 200, ""
				}
				return status, "no"
			}
			d := deliver(t, f, Config{}, 2)
			time.Sleep(time.Minute)
			synctest.Wait()
			d.Close(t.Context())
			if len(f.batches) != wantTries || (len(d.losses) == 0) != (wantTries == 2) {
				t.Fatalf("%d: tries %d, losses %v", status, len(f.batches), d.losses)
			}
			if wantTries == 2 && f.at[1].Sub(f.at[0]) < 20*time.Second {
				t.Fatalf("%d: retried after %v", status, f.at[1].Sub(f.at[0]))
			}
		})
	}
}

func TestTooLargeBatchesAreSplit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLangfuse{respond: func(_ int, ids []string) (int, string) {
			if len(ids) > 4 || slices.Contains(ids, Events(record(3))[0].ID) {
				return 413, "too large"
			}
			return 200, ""
		}}
		d := deliver(t, f, Config{}, 8)
		time.Sleep(time.Minute)
		synctest.Wait()
		d.Close(t.Context())
		if len(d.losses) != 1 || d.losses[0].n != 1 {
			t.Fatalf("losses = %+v", d.losses)
		}
	})
}

func TestShutdownDuringAnOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLangfuse{respond: func(int, []string) (int, string) { return 502, "down" }}
		d := deliver(t, f, Config{BatchSize: 5}, 12)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		tries := len(f.batches)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := d.Close(ctx); err == nil {
			t.Fatal("no error")
		}
		if len(f.batches) == tries {
			t.Error("did not try again before giving up")
		}
		total := 0
		for _, l := range d.losses {
			total += l.n
		}
		if total != 12 {
			t.Fatalf("losses = %+v, want 12 in all", d.losses)
		}
	})
}

// Connection numbers start again with every run, and Langfuse replaces what
// has the same id.
func TestIDsDifferBetweenRuns(t *testing.T) {
	a, b := record(1), record(1)
	b.StartedAt = b.StartedAt.Add(time.Hour)
	for i, ev := range Events(a) {
		if ev.ID == Events(b)[i].ID || ev.ID != Events(a)[i].ID {
			t.Fatalf("event %d: %s", i, ev.ID)
		}
	}
	if Events(a)[0].Body.(TraceBody).ID == Events(b)[0].Body.(TraceBody).ID {
		t.Fatal("same trace")
	}
}

func TestPayloadsAreNotHeld(t *testing.T) {
	c := &Client{queue: make(chan metrics.Record, 1)}
	r := record(1)
	r.RequestPayload, r.ResponsePayload = []byte("secret"), []byte("secret")
	c.Enqueue(r)
	if got := <-c.queue; got.RequestPayload != nil || got.ResponsePayload != nil {
		t.Fatal("payload queued")
	}
}
