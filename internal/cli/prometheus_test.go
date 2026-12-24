package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/flowspy"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/profiles"
	"github.com/nlm/aicapture/internal/prom"
)

func TestPrometheusServesRequestsAndTraffic(t *testing.T) {
	cfg, set, _ := testCaptureConfig(t)
	matcher := profiles.NewMatcher(set, fakeProcLookup{procs: map[int64]profiles.ProcInfo{42: {PID: 42, Comm: "crush", Exe: "/usr/bin/crush"}}})
	flows := &fakeFlowSource{events: []flowspy.SocketEvent{{Kind: flowspy.EventSend, Time: time.Now(), PID: 42, Comm: "crush", Protocol: "tcp",
		LocalAddr: netip.MustParseAddrPort("10.0.0.2:55555"), RemoteAddr: netip.MustParseAddrPort("1.2.3.4:443"), Bytes: 9}}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, resp := exchangeRecords(time.Now())
	out := promOutput{prom.New("test")}
	done := make(chan error, 1)
	go func() {
		done <- servePrometheus(ctx, listener, out.m, func(ctx context.Context) error {
			return runAll(ctx, set, matcher, out, func() (flowspy.Source, error) { return flows, nil }, io.Discard, func(ctx context.Context, hooks captureHooks) error {
				hooks.OnOps(live.OpEvent{Probe: "gotls:/usr/bin/crush", Code: "probe_started"})
				hooks.OnUpdate = out.m.Request
				return runCaptureLoop(ctx, cfg, set, matcher, supervisorFn(func(ctx context.Context, records chan<- ecapture.Record) error {
					records <- req
					records <- resp
					<-ctx.Done()
					return nil
				}), out.requests(), hooks, io.Discard)
			})
		})
	}()
	wanted := []string{`aicapture_requests_total{agent="crush"`, `aicapture_agent_readable{agent="crush"} 1`, `aicapture_requests_in_progress{agent="crush"} 0`, `destination="inference",direction="sent"} 9`}
	var got string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		got = get(t, "http://"+listener.Addr().String()+"/metrics")
		missing := ""
		for _, w := range wanted {
			if !strings.Contains(got, w) {
				missing = w
			}
		}
		if missing == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s in\n%s", missing, got)
		}
	}
	if n := strings.Count(got, "aicapture_requests_total{"); n != 1 {
		t.Errorf("%d series of requests, want 1", n)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := http.Get("http://" + listener.Addr().String()); err == nil {
		t.Error("still serving after the end")
	}
}

func get(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestPrometheusEndsWithTheCapture(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	if err := servePrometheus(t.Context(), listener, prom.New("test"), func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Errorf("err = %v, want boom", err)
	}
	// Without its server, the capture would run for nothing.
	listener, _ = net.Listen("tcp", "127.0.0.1:0")
	listener.Close()
	if err := servePrometheus(t.Context(), listener, prom.New("test"), func(ctx context.Context) error { <-ctx.Done(); return nil }); err == nil {
		t.Error("no error without a server")
	}
}

func TestPrometheusCommandErrors(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	for want, args := range map[string][]string{
		"invalid mode":           {"--mode", "bogus"},
		"unknown profile":        {"--profile", "bogus"},
		"address already in use": {"--listen", taken.Addr().String()},
	} {
		var stderr bytes.Buffer
		args = append([]string{"prometheus", "--config", writeEmptyConfig(t)}, args...)
		if code := Run(args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%v: code %d, stderr %q", args, code, stderr.String())
		}
	}
}
