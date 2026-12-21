package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"aicapture/internal/config"
	"aicapture/internal/live"
	"aicapture/internal/profiles"
	"aicapture/internal/tui"
)

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: aicapture <capture|doctor|tui|version> [flags]")
}

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "capture":
		return runCaptureCmd(args[1:], stdout, stderr)
	case "doctor":
		return runDoctorCmd(args[1:], stdout, stderr)
	case "tui":
		return runTUICmd(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, "aicapture dev")
		return 0
	default:
		usage(stderr)
		return 2
	}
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
	return line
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
		UID:          os.Geteuid(),
		CapEff:       capEff,
		Stat:         os.Stat,
		LookPath:     exec.LookPath,
		Interfaces:   listInterfaceNames(),
		Getenv:       os.Getenv,
		LangfuseHost: *langfuseHost,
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
	return cfg, set, profiles.NewMatcher(set, procFS{}), nil
}

func runTUICmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	var profileFlag multiFlag
	fs.Var(&profileFlag, "profile", "profile to enable (repeatable or comma-separated)")
	sinceStr := fs.String("since", "15m", "initial time window")
	resetConnections := fs.Bool("reset-connections", false, "reset existing TLS connections of gotls binaries after probe startup")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	since, err := ParseSince(*sinceStr)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 2
	}
	cfg, set, matcher, err := prepareTUI(*configPath, profileFlag)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 1
	}
	if *resetConnections {
		cfg.ResetConnections = true
	}
	liveStore := live.New(live.Options{MaxAge: 24 * time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	hooks := captureHooks{
		OnUpdate: liveStore.Save,
		OnOps:    func(ev live.OpEvent) { liveStore.AddOp(ev) },
	}
	go func() {
		defer close(done)
		if err := runCapture(ctx, cfg, set, matcher, discardSink{}, hooks, io.Discard); err != nil {
			liveStore.AddOp(live.OpEvent{Time: time.Now(), Level: "error", Probe: "watch", Code: "capture_error", Message: err.Error()})
		}
	}()
	defer func() {
		cancel()
		<-done
	}()
	model := tui.NewModel(tui.NewLiveSource(liveStore), tui.Options{Since: since})
	if _, err := tea.NewProgram(model, tea.WithAltScreen()).Run(); err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 1
	}
	return 0
}
