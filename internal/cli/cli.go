package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"aicapture/internal/config"
	"aicapture/internal/connreset"
	"aicapture/internal/probes"
	"aicapture/internal/store"
	"aicapture/internal/tui"
)

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: aicapture <capture|report|doctor|tui|version> [flags]")
}

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "capture":
		return runCaptureCmd(args[1:], stdout, stderr)
	case "report":
		return runReportCmd(args[1:], stdout, stderr)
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

func resolveConfig(flagConfig, flagDB string) (config.Config, string, error) {
	isRoot := os.Geteuid() == 0
	paths := config.ResolvePaths(flagConfig, flagDB, os.Getenv, isRoot)
	cfg, err := config.Load(paths.Config)
	if err != nil {
		return config.Config{}, "", err
	}
	dbPath := paths.DB
	if flagDB == "" && os.Getenv("AICAPTURE_DB") == "" {
		if _, statErr := os.Stat(paths.Config); statErr == nil && cfg.DBPath != "" {
			dbPath = cfg.DBPath
		}
	}
	return cfg, dbPath, nil
}

func runCapture(ctx context.Context, cfg config.Config, st *store.Store, sink captureSink, stderr io.Writer) error {
	if sink == nil {
		sink = discardSink{}
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if cfg.Verbose {
		fmt.Fprintf(stderr, "aicapture: starting capture ecapture=%s interface=%s filter=%q tls=%v gotls=%v gnutls=%v\n",
			cfg.EcapBin, cfg.Interface, cfg.Filter, cfg.Probes.TLS, cfg.Probes.GoTLS, cfg.Probes.GnuTLS)
	}
	ecap := CheckEcapture(cfg.EcapBin, execRun)
	if !ecap.OK {
		fmt.Fprintf(stderr, "warning: %s\n", ecap.Detail)
		_ = st.AddOp(store.OpEvent{
			Time:    time.Now(),
			Level:   "warn",
			Probe:   "watch",
			Code:    "ecapture_check",
			Message: ecap.Detail,
		})
	}

	sup := probes.NewSupervisor(cfg, probes.Options{
		Ops: func(ev probes.OpsEvent) {
			_ = st.AddOp(store.OpEvent{
				Time:    ev.Time,
				Level:   ev.Level,
				Probe:   ev.Probe,
				Code:    ev.Code,
				Message: ev.Message,
				Count:   ev.Count,
			})
			if cfg.Verbose {
				fmt.Fprintln(stderr, formatOpsLine(ev.Time, ev.Level, ev.Probe, ev.Code, ev.Message))
			}
			if cfg.ResetConnections && ev.Code == "probe_started" && strings.HasPrefix(ev.Probe, "gotls:") {
				path := strings.TrimPrefix(ev.Probe, "gotls:")
				go resetGoConnections(ctx, path, cfg, st, stderr)
			}
		},
	})
	return runCaptureLoop(ctx, cfg, st, sup, sink, stderr)
}

const resetConnectionsDelay = time.Second

func resetGoConnections(ctx context.Context, path string, cfg config.Config, st *store.Store, out io.Writer) {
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
		_ = st.AddOp(store.OpEvent{Time: now, Level: "warn", Probe: "connreset", Code: "connections_reset_error", Message: msg})
		if cfg.Verbose {
			fmt.Fprintln(out, formatOpsLine(now, "warn", "connreset", "connections_reset_error", msg))
		}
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
	_ = st.AddOp(store.OpEvent{Time: now, Level: level, Probe: "connreset", Code: code, Message: msg})
	if cfg.Verbose {
		fmt.Fprintln(out, formatOpsLine(now, level, "connreset", code, msg))
	}
}

func formatOpsLine(at time.Time, level, probe, code, message string) string {
	line := fmt.Sprintf("%s %-5s %s %s", at.Format("15:04:05"), level, probe, code)
	if message != "" {
		line += " " + message
	}
	return line
}

func runReportCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	dbFlag := fs.String("db", "", "SQLite database path")
	sinceStr := fs.String("since", "24h", "time window (e.g. 24h, 7d)")
	provider := fs.String("provider", "", "filter by provider")
	model := fs.String("model", "", "filter by model")
	includeOps := fs.Bool("ops", false, "include ops events")
	jsonOut := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	since, err := ParseSince(*sinceStr)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture report: %v\n", err)
		return 2
	}
	_, dbPath, err := resolveConfig(*configPath, *dbFlag)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture report: %v\n", err)
		return 1
	}
	st, err := store.OpenOrInitReadOnly(dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture report: %v\n", err)
		return 1
	}
	defer st.Close()

	now := time.Now()
	groups, err := st.Aggregates(store.Query{
		Since:    now.Add(-since),
		Provider: *provider,
		Model:    *model,
	})
	if err != nil {
		fmt.Fprintf(stderr, "aicapture report: %v\n", err)
		return 1
	}
	var ops []store.OpEvent
	if *includeOps {
		ops, err = st.RecentOps(now.Add(-since), 200)
		if err != nil {
			fmt.Fprintf(stderr, "aicapture report: %v\n", err)
			return 1
		}
	}
	opt := ReportOptions{
		Since:      since,
		Provider:   *provider,
		Model:      *model,
		IncludeOps: *includeOps,
		JSON:       *jsonOut,
	}
	if opt.JSON {
		data, err := ReportJSON(groups, ops, opt)
		if err != nil {
			fmt.Fprintf(stderr, "aicapture report: %v\n", err)
			return 1
		}
		_, _ = stdout.Write(append(data, '\n'))
		return 0
	}
	if err := FormatReport(groups, ops, opt, stdout); err != nil {
		fmt.Fprintf(stderr, "aicapture report: %v\n", err)
		return 1
	}
	return 0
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
	dbFlag := fs.String("db", "", "SQLite database path")
	langfuseHost := fs.String("langfuse-host", "", "Langfuse host override (langfuse sink)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, dbPath, err := resolveConfig(*configPath, *dbFlag)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture doctor: %v\n", err)
		return 1
	}
	cfg.DBPath = dbPath
	capEff := uint64(0)
	if data, err := os.ReadFile("/proc/self/status"); err == nil {
		capEff = ParseCapEff(string(data))
	}
	env := DoctorEnv{
		UID:          os.Geteuid(),
		CapEff:       capEff,
		Stat:         os.Stat,
		Interfaces:   listInterfaceNames(),
		Getenv:       os.Getenv,
		LangfuseHost: *langfuseHost,
		CheckEcap: func() CheckResult {
			return CheckEcapture(cfg.EcapBin, execRun)
		},
	}
	results := RunChecks(cfg, env)
	FormatChecks(results, stdout)
	for _, r := range results {
		if r.Required && !r.OK {
			return 1
		}
	}
	return 0
}

func tuiLiveMode(attach bool, dbFlag string) bool {
	return !attach && dbFlag == "" && os.Getenv("AICAPTURE_DB") == ""
}

func runTUICmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	dbFlag := fs.String("db", "", "SQLite database path (implies attach)")
	attach := fs.Bool("attach", false, "attach read-only to an existing SQLite database instead of live in-memory capture")
	sinceStr := fs.String("since", "24h", "initial time window")
	resetConnections := fs.Bool("reset-connections", false, "reset existing TLS connections of gotls binaries after probe startup")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	since, err := ParseSince(*sinceStr)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 2
	}
	cfg, dbPath, err := resolveConfig(*configPath, *dbFlag)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 1
	}
	live := tuiLiveMode(*attach, *dbFlag)
	var st *store.Store
	if live {
		if *resetConnections {
			cfg.ResetConnections = true
		}
		if err := cfg.Validate(); err != nil {
			fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
			return 1
		}
		st, err = store.Open(":memory:")
	} else {
		st, err = store.OpenOrInitReadOnly(dbPath)
	}
	if err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 1
	}
	defer st.Close()
	tuiDB := dbPath
	if live {
		tuiDB = ":memory:"
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		_ = st.AddOp(store.OpEvent{Time: time.Now(), Level: "info", Probe: "watch", Code: "heartbeat"})
		go func() {
			defer close(done)
			if err := runCapture(ctx, cfg, st, discardSink{}, io.Discard); err != nil {
				_ = st.AddOp(store.OpEvent{Time: time.Now(), Level: "error", Probe: "watch", Code: "capture_error", Message: err.Error()})
			}
		}()
		defer func() {
			cancel()
			<-done
		}()
	}
	model := tui.NewModel(tui.NewStoreSource(st), tui.Options{DBPath: tuiDB, Since: since})
	if _, err := tea.NewProgram(model, tea.WithAltScreen()).Run(); err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 1
	}
	return 0
}
