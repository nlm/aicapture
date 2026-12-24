package cli

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/eventsink"
	"github.com/nlm/aicapture/internal/flowspy"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/privdrop"
	"github.com/nlm/aicapture/internal/profiles"
	"github.com/nlm/aicapture/internal/tui"
)

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: aicapture <tui|capture|prometheus|doctor|version> [flags]")
}

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "capture":
		return runCaptureCmd(args[1:], stdout, stderr)
	case "prometheus":
		return runPrometheusCmd(args[1:], stderr)
	case "doctor":
		return runDoctorCmd(args[1:], stdout, stderr)
	case "tui":
		return runTUICmd(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, "aicapture", version())
		return 0
	default:
		usage(stderr)
		return 2
	}
}

// version is the release, or for other builds the commit, if Go knows it.
func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}

func execRun(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

type multiFlag []string

func (m *multiFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*m = append(*m, part)
		}
	}
	return nil
}

func (m *multiFlag) String() string {
	if m == nil {
		return ""
	}
	return strings.Join(*m, ",")
}

func resolveConfig(flagConfig string) (config.Config, error) {
	isRoot := os.Geteuid() == 0
	paths := config.ResolvePaths(flagConfig, os.Getenv, isRoot)
	cfg, err := config.LoadCore(paths.Config)
	if err != nil {
		return config.Config{}, err
	}
	return cfg, nil
}

func ParseSince(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if strings.HasSuffix(s, "d") {
		n, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(n * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q: %w", s, err)
	}
	return d, nil
}

func formatOpsLine(at time.Time, level, probe, code, message string) string {
	line := fmt.Sprintf("%s %-5s %s %s", at.Format("15:04:05"), level, probe, code)
	if message != "" {
		line += " " + message
	}
	return printable(line)
}

func listInterfaceNames() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(ifaces))
	for _, iface := range ifaces {
		names = append(names, iface.Name)
	}
	return names
}

func readKernelRelease() string {
	if data, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		if release := strings.TrimSpace(string(data)); release != "" {
			return release
		}
	}
	if out, err := execRun("uname", "-r"); err == nil {
		if release := strings.TrimSpace(string(out)); release != "" {
			return release
		}
	}
	return ""
}

func runDoctorCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	langfuseHost := fs.String("langfuse-host", "", "Langfuse host override (langfuse sink)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := resolveConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture doctor: %v\n", err)
		return 1
	}
	capEff := uint64(0)
	if data, err := os.ReadFile("/proc/self/status"); err == nil {
		capEff = ParseCapEff(string(data))
	}
	env := DoctorEnv{
		UID:           os.Geteuid(),
		CapEff:        capEff,
		NeedsSysAdmin: privdrop.NeedsSysAdmin(),
		Stat:          os.Stat,
		LookPath:      exec.LookPath,
		Interfaces:    listInterfaceNames(),
		Getenv:        os.Getenv,
		LangfuseHost:  *langfuseHost,
		KernelRelease: readKernelRelease(),
		CheckEcap: func() CheckResult {
			return CheckEcapture(cfg.EcapBin, execRun)
		},
	}
	var results []CheckResult
	set, err := profiles.Resolve(cfg, nil, profiles.DefaultLookup)
	if err != nil {
		results = append(results, CheckResult{Name: "profiles", Required: true, OK: false, Detail: err.Error()})
	} else {
		results = RunChecks(cfg, set, env)
		if cfg.Probes.Bundled {
			results = append(results, checkCoverage(set, defaultCoverageEnv())...)
		}
	}
	FormatChecks(results, stdout)
	for _, r := range results {
		if r.Required && !r.OK {
			return 1
		}
	}
	return 0
}

func prepareTUI(configPath string, selected []string) (config.Config, *profiles.Set, *profiles.Matcher, error) {
	cfg, err := resolveConfig(configPath)
	if err != nil {
		return config.Config{}, nil, nil, err
	}
	if err := cfg.ValidateCore(); err != nil {
		return config.Config{}, nil, nil, err
	}
	set, err := profiles.Resolve(cfg, selected, profiles.DefaultLookup)
	if err != nil {
		return config.Config{}, nil, nil, err
	}
	return cfg, set, profiles.NewMatcher(set, profiles.ProcFS{}), nil
}

const (
	tuiModeAll       = "all"
	tuiModeInference = "inference"
	tuiModeTraffic   = "traffic"
)

type tuiTrafficSink struct {
	store *live.Store
}

func (s tuiTrafficSink) Emit(f live.Flow) {
	if s.store != nil {
		s.store.UpsertFlow(f)
	}
}

func (tuiTrafficSink) Done() <-chan struct{} { return nil }

func (tuiTrafficSink) Close(context.Context) error { return nil }

type tuiArgs struct {
	configPath       string
	profiles         multiFlag
	mode             string
	since            time.Duration
	resetConnections bool
	capturePayloads  bool
	maxRequestBody   config.Size // 0 if not given
	keepRoot         bool
}

func parseTUIArgs(args []string, stderr io.Writer) (tuiArgs, int) {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	var profileFlag multiFlag
	fs.Var(&profileFlag, "profile", "profile to enable (repeatable or comma-separated)")
	modeFlag := fs.String("mode", tuiModeAll, "tui mode: all, inference, or traffic")
	sinceStr := fs.String("since", "15m", "initial time window")
	resetConnections := fs.Bool("reset-connections", false, resetConnectionsUsage)
	capturePayloads := fs.Bool("capture-payloads", false, "capture request/response payloads in memory for the request detail view")
	maxRequestBody := maxRequestBodyFlag(fs)
	keepRoot := fs.Bool("keep-root", false, keepRootUsage)
	if err := fs.Parse(args); err != nil {
		return tuiArgs{}, 2
	}
	mode := *modeFlag
	if mode != tuiModeAll && mode != tuiModeInference && mode != tuiModeTraffic {
		fmt.Fprintf(stderr, "aicapture tui: invalid mode %q: must be all, inference, or traffic\n", mode)
		return tuiArgs{}, 1
	}
	since, err := ParseSince(*sinceStr)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return tuiArgs{}, 2
	}
	return tuiArgs{
		configPath:       *configPath,
		profiles:         profileFlag,
		mode:             mode,
		since:            since,
		resetConnections: *resetConnections,
		capturePayloads:  *capturePayloads,
		maxRequestBody:   *maxRequestBody,
		keepRoot:         *keepRoot,
	}, 0
}

func applyTUIOverrides(cfg *config.Config, args tuiArgs) {
	cfg.MaxRequestBody = cmp.Or(args.maxRequestBody, cfg.MaxRequestBody)
	cfg.KeepRoot = cfg.KeepRoot || args.keepRoot
	if args.resetConnections {
		cfg.ResetConnections = true
	}
	if args.capturePayloads {
		cfg.CapturePayloads = true
	}
}

func tuiModelOptions(cfg config.Config, since time.Duration, mode string) tui.Options {
	return tui.Options{Since: since, Mode: mode, CapturePayloads: cfg.CapturePayloads}
}

func runTUICmd(args []string, stdout, stderr io.Writer) int {
	parsed, code := parseTUIArgs(args, stderr)
	if code != 0 {
		return code
	}
	cfg, set, matcher, err := prepareTUI(parsed.configPath, parsed.profiles)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 1
	}
	applyTUIOverrides(&cfg, parsed)
	rootWarning := giveUpRoot(cfg, "tui", parsed.configPath, args, stderr)
	mode := parsed.mode
	since := parsed.since
	liveStore := live.New(live.Options{MaxAge: 24 * time.Hour})
	status := newStatusState(liveStore)
	coverage := newCoverageTracker(set, func(eventsink.Event) {}) // for display only
	coverageOf := coverage.of
	if mode == tuiModeTraffic {
		coverageOf = func(string) agentCoverage {
			return agentCoverage{state: live.TrafficOnly, how: connectionsOnly, why: "traffic mode"}
		}
	}
	onOps := func(ev live.OpEvent) {
		liveStore.AddOp(ev)
		coverage.op(ev)
	}
	if rootWarning != "" {
		onOps(live.OpEvent{Time: time.Now(), Level: "warn", Probe: "watch", Code: "root_kept", Message: rootWarning})
	}
	recheck := make(chan struct{}, 1)
	flowEnabled := mode != tuiModeInference
	captureEnabled := mode != tuiModeTraffic

	var collector *flowspy.Collector
	if flowEnabled {
		collector = newTrafficCollector(set, matcher, flowTee{tuiTrafficSink{store: liveStore}, coverage}, onOps, io.Discard)
	} else {
		status.SetFlow("disabled", "disabled by mode")
	}
	if !captureEnabled {
		status.SetProbes(nil)
		status.SetExtra("inference", "disabled", "disabled by mode")
	}

	hooks := captureHooks{
		OnUpdate: liveStore.Save,
		OnOps:    onOps,
		Recheck:  recheck,
		OnStatus: status.SetProbes,
		OnInference: func(pid int64, remote netip.AddrPort, agent, host string) {
			if collector != nil {
				collector.MarkInference(pid, remote, agent, host)
			}
			coverage.inference(agent)
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	publishProfiles := func() {
		liveStore.SetProfileStatuses(profileStatuses(set, matcher, coverageOf))
	}
	publishProfiles()
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				publishProfiles()
			}
		}
	}()
	if captureEnabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runCapture(ctx, cfg, set, matcher, discardSink{}, hooks, io.Discard); err != nil {
				liveStore.AddOp(live.OpEvent{Time: time.Now(), Level: "error", Probe: "watch", Code: "capture_error", Message: err.Error()})
				status.SetExtra("inference", "error", err.Error())
			}
		}()
	}
	if flowEnabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			src, err := flowSourceFactory()
			if err != nil {
				emitFlowOp(hooks.OnOps, io.Discard, "error", "collector_error", err.Error(), 0)
				status.SetFlow("error", err.Error())
				return
			}
			emitFlowOp(hooks.OnOps, io.Discard, "info", "collector_started", "flow collector started", 0)
			status.SetFlow("ok", "flow collector started")
			if err := runFlowSource(ctx, src, collector, matcher, hooks.OnOps, io.Discard); err != nil {
				if ctx.Err() == nil {
					status.SetFlow("error", err.Error())
				}
				return
			}
			if ctx.Err() == nil {
				status.SetFlow("stopped", "flow collector stopped")
			}
		}()
	}
	defer func() {
		cancel()
		wg.Wait()
	}()
	opts := tuiModelOptions(cfg, since, mode)
	opts.Recheck = func() {
		select {
		case recheck <- struct{}{}:
		default: // already asked for
		}
	}
	if _, err := tea.NewProgram(tui.NewModel(liveStore, opts)).Run(); err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 1
	}
	return 0
}
