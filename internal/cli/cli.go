package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"aicapture/internal/config"
	"aicapture/internal/probes"
	"aicapture/internal/store"
	"aicapture/internal/tui"
)

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: aicapture <watch|report|doctor|tui|version> [flags]")
}

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "watch":
		return runWatchCmd(args[1:], stdout, stderr)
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

func runWatchCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	dbFlag := fs.String("db", "", "SQLite database path")
	_ = fs.Bool("foreground", true, "run in foreground")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, dbPath, err := resolveConfig(*configPath, *dbFlag)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture watch: %v\n", err)
		return 1
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(stderr, "aicapture watch: %v\n", err)
		return 1
	}
	st, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture watch: %v\n", err)
		return 1
	}
	defer st.Close()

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
		},
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runWatch(ctx, cfg, st, sup, stdout); err != nil {
		fmt.Fprintf(stderr, "aicapture watch: %v\n", err)
		fmt.Fprintln(stderr, "run 'aicapture doctor' to diagnose capability and probe failures")
		return 1
	}
	return 0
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
	st, err := store.OpenReadOnly(dbPath)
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
		UID:        os.Geteuid(),
		CapEff:     capEff,
		Stat:       os.Stat,
		Interfaces: listInterfaceNames(),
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

func runTUICmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file path")
	dbFlag := fs.String("db", "", "SQLite database path")
	sinceStr := fs.String("since", "24h", "initial time window")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	since, err := ParseSince(*sinceStr)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 2
	}
	_, dbPath, err := resolveConfig(*configPath, *dbFlag)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 1
	}
	st, err := store.OpenReadOnly(dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 1
	}
	defer st.Close()
	model := tui.NewModel(tui.NewStoreSource(st), tui.Options{DBPath: dbPath, Since: since})
	if _, err := tea.NewProgram(model, tea.WithAltScreen()).Run(); err != nil {
		fmt.Fprintf(stderr, "aicapture tui: %v\n", err)
		return 1
	}
	return 0
}
