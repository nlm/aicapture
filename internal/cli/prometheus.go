package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/nlm/aicapture/internal/eventsink"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/profiles"
	"github.com/nlm/aicapture/internal/prom"
)

// Only programs on this machine can connect unless the user says otherwise.
const defaultPrometheusListen = "127.0.0.1:9478"

func runPrometheusCmd(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("prometheus", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	var profileFlag multiFlag
	fs.Var(&profileFlag, "profile", "profile to enable (repeatable or comma-separated)")
	mode := fs.String("mode", captureModeAll, "what to capture: all, inference, or traffic")
	listen := fs.String("listen", defaultPrometheusListen, "address to serve /metrics on; there is no password, so take care with others than 127.0.0.1")
	verbose := fs.Bool("verbose", false, "print probe/ops diagnostics to stderr")
	fs.BoolVar(verbose, "v", false, "shorthand for --verbose")
	resetConnections := fs.Bool("reset-connections", false, resetConnectionsUsage)
	maxRequestBody := maxRequestBodyFlag(fs)
	keepRoot := fs.Bool("keep-root", false, keepRootUsage)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "aicapture prometheus: %v\n", err)
		return 1
	}
	if *mode != captureModeInference && *mode != captureModeTraffic && *mode != captureModeAll {
		return fail(fmt.Errorf("invalid mode %q: must be all, inference, or traffic", *mode))
	}
	cfg, err := resolveConfig(*configPath)
	if err != nil {
		return fail(err)
	}
	cfg.Verbose = cfg.Verbose || *verbose
	cfg.ResetConnections = cfg.ResetConnections || *resetConnections
	cfg.MaxRequestBody = cmp.Or(*maxRequestBody, cfg.MaxRequestBody)
	cfg.KeepRoot = cfg.KeepRoot || *keepRoot
	cfg.CapturePayloads = false
	set, err := profiles.Resolve(cfg, profileFlag, profiles.DefaultLookup)
	if err != nil {
		return fail(err)
	}
	giveUpRoot(cfg, "prometheus", *mode, *configPath, args, stderr)
	matcher := profiles.NewMatcher(set, profiles.ProcFS{})
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stderr, "aicapture: serving http://%s/metrics\n", listener.Addr())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	out := promOutput{prom.New(version())}
	ops := opsWriter(cfg, stderr)
	err = servePrometheus(ctx, listener, out.m, func(ctx context.Context) error {
		capture := func(ctx context.Context, hooks captureHooks) error {
			hooks.OnUpdate = out.m.Request
			return runCapture(ctx, cfg, set, matcher, out.requests(), hooks, stderr)
		}
		coverage := newCoverageTracker(set, out.emitEvent)
		switch *mode {
		case captureModeTraffic:
			return runTraffic(ctx, set, matcher, out.traffic(), coverage.op, ops)
		case captureModeInference:
			return capture(ctx, coverage.hooks(nil))
		}
		return runAll(ctx, set, matcher, out, flowSourceFactory, ops, capture)
	})
	if err != nil {
		fail(err)
		fmt.Fprintln(stderr, "run 'aicapture doctor' to diagnose capability and probe failures")
		return 1
	}
	return 0
}

// servePrometheus captures and serves until ctx or one of the two ends.
func servePrometheus(ctx context.Context, listener net.Listener, m *prom.Metrics, capture func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.Handler())
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "aicapture: see /metrics") })
	server := &http.Server{Handler: mux, ReadTimeout: 5 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	var serveErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		if serveErr = server.Serve(listener); errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
		cancel()
	})
	captureErr := capture(ctx)
	server.Close()
	wg.Wait()
	return errors.Join(captureErr, serveErr)
}

// promOutput takes what is captured, like an exporter.
type promOutput struct{ m *prom.Metrics }

// requests discards them, because [captureHooks.OnUpdate] has told about them.
func (o promOutput) requests() captureSink        { return discardSink{} }
func (o promOutput) traffic() trafficSink         { return promTraffic{o.m, discardTrafficSink{}} }
func (o promOutput) emitEvent(ev eventsink.Event) { o.m.Event(ev) }

type promTraffic struct {
	m *prom.Metrics
	discardTrafficSink
}

func (s promTraffic) Emit(f live.Flow) { s.m.Flow(f) }
