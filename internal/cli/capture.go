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
	"strconv"
	"strings"
	"syscall"
	"time"

	"aicapture/internal/config"
	"aicapture/internal/connreset"
	"aicapture/internal/ecapture"
	"aicapture/internal/jsonsink"
	"aicapture/internal/langfuse"
	"aicapture/internal/live"
	"aicapture/internal/metrics"
	"aicapture/internal/pipeline"
	"aicapture/internal/probes"
	"aicapture/internal/profiles"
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

// procFS reads host-namespace process metadata from /proc.
type procFS struct{}

func (procFS) Lookup(pid int64) (profiles.ProcInfo, bool) {
	if pid <= 0 {
		return profiles.ProcInfo{}, false
	}
	base := fmt.Sprintf("/proc/%d", pid)
	raw, err := os.ReadFile(base + "/stat")
	if err != nil {
		return profiles.ProcInfo{}, false
	}
	line := string(raw)
	left := strings.IndexByte(line, '(')
	right := strings.LastIndexByte(line, ')')
	if left < 0 || right < left {
		return profiles.ProcInfo{}, false
	}
	comm := line[left+1 : right]
	rest := strings.Fields(line[right+1:])
	if len(rest) < 2 {
		return profiles.ProcInfo{}, false
	}
	ppid, err := strconv.ParseInt(rest[1], 10, 64)
	if err != nil {
		ppid = 0
	}
	info := profiles.ProcInfo{PID: pid, PPID: ppid, Comm: comm}
	if exe, err := os.Readlink(base + "/exe"); err == nil {
		info.Exe = strings.TrimSuffix(exe, " (deleted)")
	}
	if cg, err := os.ReadFile(base + "/cgroup"); err == nil {
		info.Cgroup = parseCgroupPath(string(cg))
	}
	return info, true
}

func parseCgroupPath(text string) string {
	var fallback string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if len(parts) < 3 {
			continue
		}
		path := strings.TrimSpace(parts[2])
		if path == "" {
			continue
		}
		if parts[0] == "0" && parts[1] == "" {
			return path
		}
		if fallback == "" {
			fallback = path
		}
	}
	return fallback
}

func runCaptureCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("capture", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	var profileFlag multiFlag
	fs.Var(&profileFlag, "profile", "profile to enable (repeatable or comma-separated)")
	sinkFlag := fs.String("sink", "", "capture sink: json or langfuse")
	langfuseHost := fs.String("langfuse-host", "", "Langfuse host override (langfuse sink)")
	_ = fs.Bool("foreground", true, "run in foreground")
	verbose := fs.Bool("verbose", false, "print probe/ops diagnostics to stderr")
	fs.BoolVar(verbose, "v", false, "shorthand for --verbose")
	resetConnections := fs.Bool("reset-connections", false, "reset existing TLS connections of gotls binaries after probe startup")
	if err := fs.Parse(args); err != nil {
		return 2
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
	var lfSettings config.LangfuseSettings
	if cfg.Sink == config.SinkLangfuse {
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
	matcher := profiles.NewMatcher(set, procFS{})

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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runErr := runCapture(ctx, cfg, set, matcher, sink, captureHooks{}, stderr)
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
	return runCaptureLoop(ctx, cfg, set, matcher, sup, sink, hooks, stderr)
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
