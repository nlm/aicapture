package cli

import (
	"cmp"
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

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/connreset"
	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/eventsink"
	"github.com/nlm/aicapture/internal/flowspy"
	"github.com/nlm/aicapture/internal/langfuse"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
	"github.com/nlm/aicapture/internal/pipeline"
	"github.com/nlm/aicapture/internal/probes"
	"github.com/nlm/aicapture/internal/profiles"
)

const (
	captureShutdownTimeout = 5 * time.Second

	captureModeInference = "inference"
	captureModeTraffic   = "traffic"
	captureModeAll       = "all"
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
	OnInference func(pid int64, remote netip.AddrPort, agent, host string)
	OnStatus    func([]probes.Status)
	Recheck     <-chan struct{} // look again at programs that can't be read
}

type langfuseSink struct {
	client *langfuse.Client
	losses *lossReporter
}

func newLangfuseSink(settings config.LangfuseSettings, stderr io.Writer) (captureSink, error) {
	return newLangfuseSinkWithConfig(settings, stderr, langfuse.Config{})
}

func newLangfuseSinkWithConfig(settings config.LangfuseSettings, stderr io.Writer, cfg langfuse.Config) (captureSink, error) {
	losses := newLossReporter(stderr, "langfuse export", func(int, string) {})
	cfg.Host = settings.Host
	cfg.PublicKey = settings.PublicKey
	cfg.SecretKey = settings.SecretKey
	cfg.OnLoss = func(n int, err error) { losses.add(n, "lost: "+err.Error()) }
	cfg.OnDelay = func(err error) { fmt.Fprintf(stderr, "langfuse export delayed: %s\n", printable(err.Error())) }
	client, err := langfuse.New(cfg)
	if err != nil {
		return nil, err
	}
	return &langfuseSink{client: client, losses: losses}, nil
}

func (s *langfuseSink) Emit(r metrics.Record) {
	s.client.Enqueue(r)
}

func (s *langfuseSink) Done() <-chan struct{} { return nil }

func (s *langfuseSink) Close(ctx context.Context) error {
	defer s.losses.close()
	return s.client.Close(ctx)
}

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

func newJSONSink(out, warn io.Writer) captureSink {
	return newExporter(out, warn, false).requests()
}

func newTrafficSink(out, warn io.Writer) trafficSink {
	return newExporter(out, warn, false).traffic()
}

type discardTrafficSink struct{}

func (discardTrafficSink) Emit(live.Flow)              {}
func (discardTrafficSink) Done() <-chan struct{}       { return nil }
func (discardTrafficSink) Close(context.Context) error { return nil }

// maxRequestBodyFlag returns 0 if the flag isn't used.
func maxRequestBodyFlag(fs *flag.FlagSet) *config.Size {
	size := new(config.Size)
	fs.Func("max-request-body", "how much to read of each request body, such as 512KiB or 4MiB, up to 64MiB (default "+config.Defaults().MaxRequestBody.String()+")",
		func(s string) error { return size.UnmarshalText([]byte(s)) })
	return size
}

func runCaptureCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("capture", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	var profileFlag multiFlag
	fs.Var(&profileFlag, "profile", "profile to enable (repeatable or comma-separated)")
	modeFlag := fs.String("mode", captureModeInference, "capture mode: inference, traffic, or all (both in one stream)")
	sinkFlag := fs.String("sink", "", "capture sink: json or langfuse")
	langfuseHost := fs.String("langfuse-host", "", "Langfuse host override (langfuse sink)")
	_ = fs.Bool("foreground", true, "run in foreground")
	verbose := fs.Bool("verbose", false, "print probe/ops diagnostics to stderr")
	fs.BoolVar(verbose, "v", false, "shorthand for --verbose")
	resetConnections := fs.Bool("reset-connections", false, resetConnectionsUsage)
	maxRequestBody := maxRequestBodyFlag(fs)
	keepRoot := fs.Bool("keep-root", false, keepRootUsage)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	mode := *modeFlag
	if mode != captureModeInference && mode != captureModeTraffic && mode != captureModeAll {
		fmt.Fprintf(stderr, "aicapture capture: invalid mode %q: must be inference, traffic, or all\n", mode)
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
	cfg.MaxRequestBody = cmp.Or(*maxRequestBody, cfg.MaxRequestBody)
	cfg.KeepRoot = cfg.KeepRoot || *keepRoot
	if err := cfg.ValidateSink(); err != nil {
		fmt.Fprintf(stderr, "aicapture capture: %v\n", err)
		return 1
	}
	if mode != captureModeInference && cfg.Sink == config.SinkLangfuse {
		fmt.Fprintf(stderr, "aicapture capture: sink langfuse is inference-only; %s mode requires --sink json\n", mode)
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
	giveUpRoot(cfg, "capture", mode, *configPath, args, stderr)
	matcher := profiles.NewMatcher(set, profiles.ProcFS{})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if mode == captureModeTraffic {
		sink := newTrafficSink(stdout, stderr)
		signal.Ignore(syscall.SIGPIPE)
		runErr := runTraffic(ctx, set, matcher, sink, nil, opsWriter(cfg, stderr))
		closeCode := closeCaptureSink(sink, stderr)
		if runErr != nil {
			fmt.Fprintf(stderr, "aicapture capture: %v\n", runErr)
			fmt.Fprintln(stderr, "run 'aicapture doctor' to diagnose capability and probe failures")
			return 1
		}
		return closeCode
	}

	if mode == captureModeAll {
		signal.Ignore(syscall.SIGPIPE)
		e := newExporter(stdout, stderr, true)
		runErr := runAll(ctx, set, matcher, e, flowSourceFactory, opsWriter(cfg, stderr), func(ctx context.Context, hooks captureHooks) error {
			return runCapture(ctx, cfg, set, matcher, e.requests(), hooks, stderr)
		})
		closeCode := closeCaptureSink(e.requests(), stderr)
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

func opsWriter(cfg config.Config, stderr io.Writer) io.Writer {
	if cfg.Verbose {
		return stderr
	}
	return io.Discard
}

// output is where requests, traffic and events go.
type output interface {
	requests() captureSink
	traffic() trafficSink
	emitEvent(eventsink.Event)
}

// runAll captures requests and traffic together, so that connections can be
// marked as readable. If one of them fails, both end.
func runAll(ctx context.Context, set *profiles.Set, matcher *profiles.Matcher, out output, openFlows func() (flowspy.Source, error), stderr io.Writer, capture func(context.Context, captureHooks) error) error {
	coverage := newCoverageTracker(set, out.emitEvent)
	collector := newTrafficCollector(set, matcher, flowTee{out.traffic(), coverage}, coverage.op, stderr)
	src, err := openFlows()
	if err != nil {
		return err
	}
	emitFlowOp(nil, stderr, "info", "collector_started", "flow collector started", 0)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var flowErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		if flowErr = runFlowSource(ctx, src, collector, matcher, nil, stderr); flowErr != nil {
			cancel()
		}
	})
	captureErr := capture(ctx, coverage.hooks(collector))
	cancel()
	wg.Wait()
	return errors.Join(captureErr, flowErr)
}

// flowTee shows the exported connections to the coverage tracker.
type flowTee struct {
	trafficSink
	coverage *coverageTracker
}

func (t flowTee) Emit(f live.Flow) {
	t.trafficSink.Emit(f)
	t.coverage.flow(f)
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

func newTrafficCollector(set *profiles.Set, matcher *profiles.Matcher, sink trafficSink, onOps func(live.OpEvent), stderr io.Writer) *flowspy.Collector {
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
		CgroupFor:    cgroupFor,
		ChildProcess: matcher.ChildProcess,
		OnLoss: func(events, processes int64) {
			if events > 0 {
				emitFlowOp(onOps, stderr, "warn", "traffic_lost", fmt.Sprintf("%d socket events missed, so host names or connections can be missing", events), events)
			}
			if processes > 0 {
				emitFlowOp(onOps, stderr, "warn", "processes_unwatched", fmt.Sprintf("%d processes not watched, because there are too many", processes), processes)
			}
		},
	}
	if set != nil {
		cfg.Destination = set.DestinationLabel
	}
	return flowspy.NewCollector(cfg, func(f live.Flow) {
		if sink != nil {
			sink.Emit(f)
		}
	})
}

func emitFlowOp(onOps func(live.OpEvent), stderr io.Writer, level, code, message string, count int64) {
	ev := live.OpEvent{Time: time.Now(), Level: level, Probe: "flow", Code: code, Message: message, Count: count}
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
		emitFlowOp(onOps, stderr, "error", "collector_error", err.Error(), 0)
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
	collector := newTrafficCollector(set, matcher, sink, onOps, stderr)
	src, err := flowSourceFactory()
	if err != nil {
		emitFlowOp(onOps, stderr, "error", "collector_error", err.Error(), 0)
		return err
	}
	emitFlowOp(onOps, stderr, "info", "collector_started", "flow collector started", 0)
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
		runner = withBundledTLS(ctx, sup, cfg, matcher, emitOps, hooks.Recheck)
	}
	return runCaptureLoop(ctx, cfg, set, matcher, runner, sink, hooks, stderr)
}

const (
	resetConnectionsDelay = time.Second
	resetConnectionsUsage = "after startup, close the port-443 connections of Codex and of Go agents such as Crush that were already running, so that they reconnect and can be read; aborts requests in progress"
)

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
			MaxRequestBody:     int(cfg.MaxRequestBody),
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
			MaxRequestBody:     int(cfg.MaxRequestBody),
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
	matcher.ScopePIDs() // remembers the agents, which can end before their requests arrive
	go func() {
		errCh <- sup.Run(ctx, records)
	}()

	sweepTicker := time.NewTicker(30 * time.Second)
	defer sweepTicker.Stop()
	opsTicker := time.NewTicker(60 * time.Second)
	defer opsTicker.Stop()
	heartbeatTicker := time.NewTicker(10 * time.Second)
	defer heartbeatTicker.Stop()

	statusSource, ok := sup.(interface{ Statuses() []probes.Status })
	var statusTick <-chan time.Time
	if ok && hooks.OnStatus != nil {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		statusTick = ticker.C
	}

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
			matcher.ScopePIDs()
			emitOps(live.OpEvent{Time: now, Level: "info", Probe: "watch", Code: "heartbeat"})
		case <-statusTick:
			hooks.OnStatus(statusSource.Statuses())
		}
	}
}
