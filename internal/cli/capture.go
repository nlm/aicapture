package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"aicapture/internal/config"
	"aicapture/internal/connreset"
	"aicapture/internal/ecapture"
	"aicapture/internal/flowspy"
	"aicapture/internal/jsonsink"
	"aicapture/internal/langfuse"
	"aicapture/internal/live"
	"aicapture/internal/metrics"
	"aicapture/internal/pipeline"
	"aicapture/internal/probes"
	"aicapture/internal/profiles"
	"aicapture/internal/trafficsink"
)

const (
	captureShutdownTimeout = 5 * time.Second
	jsonQueueSize          = 256

	captureModeInference = "inference"
	captureModeTraffic   = "traffic"
)

// flowSourceFactory constructs the flow collector source. Tests replace it
// with a fake source.
var flowSourceFactory = flowspy.NewBPFSource

type SupervisorRunner interface {
	Run(ctx context.Context, records chan<- ecapture.Record) error
}

type captureSink interface {
	Emit(metrics.Record)
	Done() <-chan struct{}
	Close(context.Context) error
}

type captureHooks struct {
	OnUpdate    func(metrics.Record)
	OnOps       func(live.OpEvent)
	OnInference func(pid int64, remote netip.AddrPort, agent string)
	OnStatus    func([]probes.Status)
}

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

func newLangfuseSink(settings config.LangfuseSettings, stderr io.Writer) (captureSink, error) {
	return newLangfuseSinkWithConfig(settings, stderr, langfuse.Config{})
}

func newLangfuseSinkWithConfig(settings config.LangfuseSettings, stderr io.Writer, cfg langfuse.Config) (captureSink, error) {
	onError := func(err error) {
		if stderr != nil {
			fmt.Fprintf(stderr, "langfuse export error: %v\n", err)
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

// trafficSink receives live flow updates.
type trafficSink interface {
	Emit(live.Flow)
	Done() <-chan struct{}
	Close(context.Context) error
}

type trafficWriterSink struct {
	w    *trafficsink.Writer
	warn io.Writer
}

func newTrafficSink(out, warn io.Writer) trafficSink {
	return &trafficWriterSink{w: trafficsink.NewWriter(out, jsonQueueSize), warn: warn}
}

func (s *trafficWriterSink) Emit(f live.Flow) {
	if !s.w.Enqueue(f) && s.w.Err() == nil && s.warn != nil {
		fmt.Fprintf(s.warn, "warning: traffic sink queue full; dropped flow %s\n", f.FlowID)
	}
}

func (s *trafficWriterSink) Done() <-chan struct{} { return s.w.Done() }

func (s *trafficWriterSink) Close(ctx context.Context) error { return s.w.Close(ctx) }

type discardTrafficSink struct{}

func (discardTrafficSink) Emit(live.Flow)              {}
func (discardTrafficSink) Done() <-chan struct{}       { return nil }
func (discardTrafficSink) Close(context.Context) error { return nil }

func runCaptureCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("capture", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	var profileFlag multiFlag
	fs.Var(&profileFlag, "profile", "profile to enable (repeatable or comma-separated)")
	modeFlag := fs.String("mode", captureModeInference, "capture mode: inference or traffic")
	sinkFlag := fs.String("sink", "", "capture sink: json or langfuse")
	langfuseHost := fs.String("langfuse-host", "", "Langfuse host override (langfuse sink)")
	_ = fs.Bool("foreground", true, "run in foreground")
	verbose := fs.Bool("verbose", false, "print probe/ops diagnostics to stderr")
	fs.BoolVar(verbose, "v", false, "shorthand for --verbose")
	resetConnections := fs.Bool("reset-connections", false, "reset existing TLS connections of gotls binaries after probe startup")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	mode := *modeFlag
	if mode != captureModeInference && mode != captureModeTraffic {
		fmt.Fprintf(stderr, "aicapture capture: invalid mode %q: must be inference or traffic\n", mode)
		return 1
	}
	cfg, err := resolveConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
		return 1
	}
	if *sinkFlag != "" {
		cfg.Sink = *sinkFlag
	}
	if cfg.Sink == "" {
		cfg.Sink = config.SinkJSON
	}
	if *verbose {
		cfg.Verbose = true
	}
	if *resetConnections {
		cfg.ResetConnections = true
	}
	if err := cfg.ValidateSink(); err != nil {
		fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
		return 1
	}
	if mode == captureModeTraffic && cfg.Sink == config.SinkLangfuse {
		fmt.Fprintln(stderr, "aicapture capture: sink langfuse is inference-only; traffic mode requires --sink json")
		return 1
	}
	var lfSettings config.LangfuseSettings
	if mode == captureModeInference && cfg.Sink == config.SinkLangfuse {
		lfSettings, err = config.ResolveLangfuse(*langfuseHost, cfg, os.Getenv)
		if err != nil {
			fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
			return 1
		}
	}
	set, err := profiles.Resolve(cfg, profileFlag, profiles.DefaultLookup)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
		return 1
	}
	matcher := profiles.NewMatcher(set, profiles.ProcFS{})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if mode == captureModeTraffic {
		sink := newTrafficSink(stdout, stderr)
		signal.Ignore(syscall.SIGPIPE)
		var opsStderr io.Writer = io.Discard
		if cfg.Verbose {
			opsStderr = stderr
		}
		runErr := runTraffic(ctx, set, matcher, sink, nil, opsStderr)
		closeCode := closeCaptureSink(sink, stderr)
		if runErr != nil {
			fmt.Fprintf(stderr, "aicapture capture: %v\n", runErr)
			fmt.Fprintln(stderr, "run 'aicapture doctor' to diagnose capability and probe failures")
			return 1
		}
		return closeCode
	}

	var sink captureSink
	switch cfg.Sink {
	case config.SinkJSON:
		sink = newJSONSink(stdout, stderr)
		signal.Ignore(syscall.SIGPIPE)
	case config.SinkLangfuse:
		sink, err = newLangfuseSink(lfSettings, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
			return 1
		}
	default:
		fmt.Fprintf(stderr, "aicapture capture: invalid sink %q: must be json or langfuse\n", cfg.Sink)
		return 1
	}

	runErr := runCapture(ctx, cfg, set, matcher, sink, captureHooks{}, stderr)
	closeCode := closeCaptureSink(sink, stderr)
	if runErr != nil {
		fmt.Fprintf(stderr, "aicapture capture: %v\n", runErr)
		fmt.Fprintln(stderr, "run 'aicapture doctor' to diagnose capability and probe failures")
		return 1
	}
	return closeCode
}

type sinkCloser interface {
	Close(context.Context) error
}

func closeCaptureSink(sink sinkCloser, stderr io.Writer) int {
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

func newTrafficCollector(set *profiles.Set, matcher *profiles.Matcher, sink trafficSink) *flowspy.Collector {
	var cgroupMu sync.Mutex
	cgroupCache := make(map[int64]string)
	cgroupFor := func(pid int64) string {
		cgroupMu.Lock()
		defer cgroupMu.Unlock()
		if cg, ok := cgroupCache[pid]; ok {
			return cg
		}
		cg := ""
		if matcher != nil {
			if info, ok := matcher.ProcInfo(pid); ok {
				cg = info.Cgroup
			}
		}
		cgroupCache[pid] = cg
		return cg
	}
	cfg := flowspy.CollectorConfig{
		Attribute: func(pid int64, comm string) string {
			if matcher == nil {
				return ""
			}
			return matcher.Attribute(pid, comm)
		},
		ProvidersFor: func(agent string) (map[string]string, []string) {
			if set == nil {
				return nil, nil
			}
			return set.EffectiveProviders(agent), set.EffectiveEndpoints(agent)
		},
		CgroupFor: cgroupFor,
	}
	return flowspy.NewCollector(cfg, func(f live.Flow) {
		if sink != nil {
			sink.Emit(f)
		}
	})
}

func emitFlowOp(onOps func(live.OpEvent), stderr io.Writer, level, code, message string) {
	ev := live.OpEvent{Time: time.Now(), Level: level, Probe: "flow", Code: code, Message: message}
	if onOps != nil {
		onOps(ev)
	}
	if stderr != nil {
		fmt.Fprintln(stderr, formatOpsLine(ev.Time, ev.Level, ev.Probe, ev.Code, ev.Message))
	}
}

func runFlowSource(ctx context.Context, src flowspy.Source, collector *flowspy.Collector, matcher *profiles.Matcher, onOps func(live.OpEvent), stderr io.Writer) error {
	if src == nil {
		return errors.New("flowspy: nil source")
	}
	defer src.Close()
	scope := func() []int64 {
		if matcher == nil {
			return nil
		}
		return matcher.ScopePIDs()
	}
	if err := collector.Run(ctx, src, scope); err != nil {
		emitFlowOp(onOps, stderr, "error", "collector_error", err.Error())
		return err
	}
	return nil
}

func runTraffic(ctx context.Context, set *profiles.Set, matcher *profiles.Matcher, sink trafficSink, onOps func(live.OpEvent), stderr io.Writer) error {
	if sink == nil {
		sink = discardTrafficSink{}
	}
	if stderr == nil {
		stderr = io.Discard
	}
	collector := newTrafficCollector(set, matcher, sink)
	src, err := flowSourceFactory()
	if err != nil {
		emitFlowOp(onOps, stderr, "error", "collector_error", err.Error())
		return err
	}
	emitFlowOp(onOps, stderr, "info", "collector_started", "flow collector started")
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if done := sink.Done(); done != nil {
		go func() {
			select {
			case <-done:
				cancel()
			case <-runCtx.Done():
			}
		}()
	}
	return runFlowSource(runCtx, src, collector, matcher, onOps, stderr)
}

func captureOpsEmitter(cfg config.Config, hooks captureHooks, stderr io.Writer) func(live.OpEvent) {
	return func(ev live.OpEvent) {
		if hooks.OnOps != nil {
			hooks.OnOps(ev)
		}
		if cfg.Verbose {
			fmt.Fprintln(stderr, formatOpsLine(ev.Time, ev.Level, ev.Probe, ev.Code, ev.Message))
		}
	}
}

func runCapture(ctx context.Context, cfg config.Config, set *profiles.Set, matcher *profiles.Matcher, sink captureSink, hooks captureHooks, stderr io.Writer) error {
	if sink == nil {
		sink = discardSink{}
	}
	if stderr == nil {
		stderr = io.Discard
	}
	emitOps := captureOpsEmitter(cfg, hooks, stderr)
	if cfg.Verbose {
		fmt.Fprintf(stderr, "aicapture: starting capture ecapture=%s interface=%s filter=%q tls=%v gnutls=%v gotls=%v\n",
			cfg.EcapBin, cfg.Interface, cfg.Filter, cfg.Probes.TLS, cfg.Probes.GnuTLS, set.GoTLSBinaries())
	}
	ecap := CheckEcapture(cfg.EcapBin, execRun)
	if !ecap.OK {
		fmt.Fprintf(stderr, "warning: %s\n", ecap.Detail)
		emitOps(live.OpEvent{
			Time:    time.Now(),
			Level:   "warn",
			Probe:   "watch",
			Code:    "ecapture_check",
			Message: ecap.Detail,
		})
	}

	sup := probes.NewSupervisor(cfg, set.GoTLSBinaries(), probes.Options{
		Ops: func(ev probes.OpsEvent) {
			emitOps(live.OpEvent{
				Time:    ev.Time,
				Level:   ev.Level,
				Probe:   ev.Probe,
				Code:    ev.Code,
				Message: ev.Message,
				Count:   ev.Count,
			})
			if cfg.ResetConnections && ev.Code == "probe_started" && strings.HasPrefix(ev.Probe, "gotls:") {
				path := strings.TrimPrefix(ev.Probe, "gotls:")
				go resetGoConnections(ctx, path, emitOps)
			}
		},
	})
	var runner SupervisorRunner = sup
	if cfg.Probes.Bundled {
		runner = withBundledTLS(ctx, sup, cfg, matcher, emitOps)
	}
	return runCaptureLoop(ctx, cfg, set, matcher, runner, sink, hooks, stderr)
}

const resetConnectionsDelay = time.Second

func resetGoConnections(ctx context.Context, path string, emitOps func(live.OpEvent)) {
	timer := time.NewTimer(resetConnectionsDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}
	res, err := connreset.Reset([]string{path}, connreset.DefaultOptions())
	now := time.Now()
	if err != nil {
		msg := fmt.Sprintf("path=%s: %v", path, err)
		emitOps(live.OpEvent{Time: now, Level: "warn", Probe: "connreset", Code: "connections_reset_error", Message: msg})
		return
	}
	msg := fmt.Sprintf("path=%s matched=%d killed=%d", path, len(res.Matched), len(res.Killed))
	level, code := "info", "connections_reset"
	if len(res.Killed) != len(res.Matched) || len(res.Errors) != 0 {
		level, code = "warn", "connections_reset_error"
	}
	if len(res.Errors) > 0 {
		msg += " errors=" + strings.Join(res.Errors, "; ")
	}
	emitOps(live.OpEvent{Time: now, Level: level, Probe: "connreset", Code: code, Message: msg})
}

func runCaptureLoop(ctx context.Context, cfg config.Config, set *profiles.Set, matcher *profiles.Matcher, sup SupervisorRunner, sink captureSink, hooks captureHooks, stderr io.Writer) error {
	if sink == nil {
		sink = discardSink{}
	}
	if stderr == nil {
		stderr = io.Discard
	}
	emitOps := captureOpsEmitter(cfg, hooks, stderr)
	metricsFor := func(agent string) metrics.Options {
		providers := cfg.Providers
		endpoints := cfg.EndpointPatterns
		if set != nil {
			providers = set.EffectiveProviders(agent)
			endpoints = set.EffectiveEndpoints(agent)
		}
		return metrics.Options{
			Providers:          providers,
			EndpointPatterns:   endpoints,
			DetectAnyModelJSON: cfg.DetectAnyModelJSON,
			CapturePayloads:    cfg.CapturePayloads,
		}
	}
	attribute := func(pid int64, pname string) string {
		if matcher == nil {
			return ""
		}
		return matcher.Attribute(pid, pname)
	}
	opts := pipeline.Options{
		Metrics: metrics.Options{
			Providers:          cfg.Providers,
			EndpointPatterns:   cfg.EndpointPatterns,
			DetectAnyModelJSON: cfg.DetectAnyModelJSON,
			CapturePayloads:    cfg.CapturePayloads,
		},
		Attribute:  attribute,
		MetricsFor: metricsFor,
		OnRecord: func(r metrics.Record) {
			sink.Emit(r)
		},
		OnUpdate: func(r metrics.Record) {
			if hooks.OnUpdate != nil {
				hooks.OnUpdate(r)
			}
		},
		OnInference: hooks.OnInference,
		OnOps:       emitOps,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(stderr, format+"\n", args...)
		},
	}
	p := pipeline.NewPipeline(opts)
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
			emitOps(live.OpEvent{Time: now, Level: "info", Probe: "watch", Code: "heartbeat"})
			if hooks.OnStatus != nil {
				if statusSource, ok := sup.(interface{ Statuses() []probes.Status }); ok {
					hooks.OnStatus(statusSource.Statuses())
				}
			}
		}
	}
}
