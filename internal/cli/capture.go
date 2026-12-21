package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"aicapture/internal/config"
	"aicapture/internal/ecapture"
	"aicapture/internal/jsonsink"
	"aicapture/internal/langfuse"
	"aicapture/internal/metrics"
	"aicapture/internal/pipeline"
	"aicapture/internal/store"
)

const (
	captureShutdownTimeout = 5 * time.Second
	jsonQueueSize          = 256
)

type SupervisorRunner interface {
	Run(ctx context.Context, records chan<- ecapture.Record) error
}

type captureSink interface {
	Emit(metrics.Record)
	Done() <-chan struct{}
	Close(context.Context) error
}

type lineSink struct {
	out io.Writer
}

func newLineSink(out io.Writer) captureSink {
	return &lineSink{out: out}
}

func (s *lineSink) Emit(r metrics.Record) {
	fmt.Fprintln(s.out, FormatRequestLine(r))
}

func (s *lineSink) Done() <-chan struct{} { return nil }

func (s *lineSink) Close(context.Context) error { return nil }

type jsonSink struct {
	w    *jsonsink.Writer
	warn io.Writer
}

func newJSONSink(out, warn io.Writer) captureSink {
	return &jsonSink{w: jsonsink.NewWriter(out, jsonQueueSize), warn: warn}
}

func (s *jsonSink) Emit(r metrics.Record) {
	if !s.w.Enqueue(r) && s.w.Err() == nil && s.warn != nil {
		fmt.Fprintf(s.warn, "warning: json sink queue full; dropped request %s\n", r.ExchangeID)
	}
}

func (s *jsonSink) Done() <-chan struct{} { return s.w.Done() }

func (s *jsonSink) Close(ctx context.Context) error { return s.w.Close(ctx) }

type langfuseSink struct {
	client *langfuse.Client
}

func newLangfuseSink(settings config.LangfuseSettings, st *store.Store, stderr io.Writer) (captureSink, error) {
	return newLangfuseSinkWithConfig(settings, st, stderr, langfuse.Config{})
}

func newLangfuseSinkWithConfig(settings config.LangfuseSettings, st *store.Store, stderr io.Writer, cfg langfuse.Config) (captureSink, error) {
	onError := func(err error) {
		if stderr != nil {
			fmt.Fprintf(stderr, "langfuse export error: %v\n", err)
		}
		if st != nil {
			_ = st.AddOp(store.OpEvent{
				Time:    time.Now(),
				Level:   "error",
				Probe:   "langfuse",
				Code:    "langfuse_export_error",
				Message: err.Error(),
			})
		}
	}
	cfg.Host = settings.Host
	cfg.PublicKey = settings.PublicKey
	cfg.SecretKey = settings.SecretKey
	cfg.OnError = onError
	client, err := langfuse.New(cfg)
	if err != nil {
		return nil, err
	}
	return &langfuseSink{client: client}, nil
}

func (s *langfuseSink) Emit(r metrics.Record) {
	s.client.Enqueue(r)
}

func (s *langfuseSink) Done() <-chan struct{} { return nil }

func (s *langfuseSink) Close(ctx context.Context) error { return s.client.Close(ctx) }

type discardSink struct{}

func (discardSink) Emit(metrics.Record)         {}
func (discardSink) Done() <-chan struct{}       { return nil }
func (discardSink) Close(context.Context) error { return nil }

func runCaptureCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("capture", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	dbFlag := fs.String("db", "", "SQLite database path (sqlite sink only)")
	sinkFlag := fs.String("sink", "", "capture sink: sqlite, langfuse, or json")
	langfuseHost := fs.String("langfuse-host", "", "Langfuse host override (langfuse sink)")
	_ = fs.Bool("foreground", true, "run in foreground")
	verbose := fs.Bool("verbose", false, "print probe/ops diagnostics to stderr")
	fs.BoolVar(verbose, "v", false, "shorthand for --verbose")
	resetConnections := fs.Bool("reset-connections", false, "reset existing TLS connections of gotls binaries after probe startup")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, dbPath, err := resolveConfig(*configPath, *dbFlag)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
		return 1
	}
	if *sinkFlag != "" {
		cfg.Sink = *sinkFlag
	}
	if cfg.Sink == "" {
		cfg.Sink = config.SinkSQLite
	}
	if *verbose {
		cfg.Verbose = true
	}
	if *resetConnections {
		cfg.ResetConnections = true
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
		return 1
	}
	if cfg.Sink != config.SinkSQLite && *dbFlag != "" {
		fmt.Fprintf(stderr, "aicapture capture: --db is only valid with --sink sqlite\n")
		return 1
	}
	var lfSettings config.LangfuseSettings
	if cfg.Sink == config.SinkLangfuse {
		lfSettings, err = config.ResolveLangfuse(*langfuseHost, cfg, os.Getenv)
		if err != nil {
			fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
			return 1
		}
	}
	storePath := dbPath
	if cfg.Sink != config.SinkSQLite {
		storePath = ":memory:"
	}
	st, err := store.Open(storePath)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
		return 1
	}
	defer st.Close()

	var sink captureSink
	switch cfg.Sink {
	case config.SinkSQLite:
		sink = newLineSink(stdout)
	case config.SinkJSON:
		sink = newJSONSink(stdout, stderr)
		signal.Ignore(syscall.SIGPIPE)
	case config.SinkLangfuse:
		sink, err = newLangfuseSink(lfSettings, st, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
			return 1
		}
	default:
		fmt.Fprintf(stderr, "aicapture capture: unsupported sink %q\n", cfg.Sink)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runErr := runCapture(ctx, cfg, st, sink, stderr)
	closeCode := closeCaptureSink(sink, stderr)
	if runErr != nil {
		fmt.Fprintf(stderr, "aicapture capture: %v\n", runErr)
		fmt.Fprintln(stderr, "run 'aicapture doctor' to diagnose capability and probe failures")
		return 1
	}
	return closeCode
}

func closeCaptureSink(sink captureSink, stderr io.Writer) int {
	closeCtx, cancel := context.WithTimeout(context.Background(), captureShutdownTimeout)
	defer cancel()
	err := sink.Close(closeCtx)
	if err == nil {
		return 0
	}
	if errors.Is(err, syscall.EPIPE) {
		return 0
	}
	if stderr != nil {
		fmt.Fprintf(stderr, "aicapture capture: close sink: %v\n", err)
	}
	return 1
}

func runCaptureLoop(ctx context.Context, cfg config.Config, st *store.Store, sup SupervisorRunner, sink captureSink, stderr io.Writer) error {
	if sink == nil {
		sink = discardSink{}
	}
	if stderr == nil {
		stderr = io.Discard
	}
	opts := pipeline.Options{
		Metrics: metrics.Options{
			Providers:          cfg.Providers,
			EndpointPatterns:   cfg.EndpointPatterns,
			DetectAnyModelJSON: cfg.DetectAnyModelJSON,
		},
		OnRecord: func(r metrics.Record) {
			sink.Emit(r)
		},
		OnOps: func(ev store.OpEvent) {
			if err := st.AddOp(ev); err != nil {
				fmt.Fprintf(stderr, "store op error: %v\n", err)
			}
			if cfg.Verbose {
				fmt.Fprintln(stderr, formatOpsLine(ev.Time, ev.Level, ev.Probe, ev.Code, ev.Message))
			}
		},
		Logf: func(format string, args ...any) {
			fmt.Fprintf(stderr, format+"\n", args...)
		},
	}
	p := pipeline.NewPipeline(st, opts)
	records := make(chan ecapture.Record, 1024)
	errCh := make(chan error, 1)
	go func() {
		errCh <- sup.Run(ctx, records)
	}()

	sweepTicker := time.NewTicker(30 * time.Second)
	defer sweepTicker.Stop()
	opsTicker := time.NewTicker(60 * time.Second)
	defer opsTicker.Stop()
	heartbeatTicker := time.NewTicker(10 * time.Second)
	defer heartbeatTicker.Stop()
	pruneTicker := time.NewTicker(time.Hour)
	defer pruneTicker.Stop()

	drainAndClose := func() {
		for {
			select {
			case rec := <-records:
				p.HandleRecord(rec)
			default:
				p.Close()
				return
			}
		}
	}

	for {
		select {
		case <-ctx.Done():
			drainAndClose()
			return nil
		case err := <-errCh:
			drainAndClose()
			if err != nil {
				return err
			}
			return nil
		case <-sink.Done():
			drainAndClose()
			return nil
		case rec := <-records:
			p.HandleRecord(rec)
		case now := <-sweepTicker.C:
			p.Sweep(now)
		case now := <-opsTicker.C:
			p.FlushOps(now)
		case now := <-heartbeatTicker.C:
			_ = st.AddOp(store.OpEvent{Time: now, Level: "info", Probe: "watch", Code: "heartbeat"})
			if cfg.Verbose {
				fmt.Fprintln(stderr, formatOpsLine(now, "info", "watch", "heartbeat", ""))
			}
		case now := <-pruneTicker.C:
			if cfg.RetentionDays > 0 {
				if _, err := st.Prune(now, cfg.RetentionDays); err != nil {
					fmt.Fprintf(stderr, "prune error: %v\n", err)
				}
			}
		}
	}
}
