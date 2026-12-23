package cli

import (
	"context"
	"debug/buildinfo"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/nlm/aicapture/internal/bundledtls"
	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/probes"
	"github.com/nlm/aicapture/internal/profiles"
)

type statusRunner interface {
	SupervisorRunner
	Statuses() []probes.Status
}

// bundledRunner runs the probes for bundled TLS libraries next to eCapture.
// Their failure is reported, but doesn't stop the capture.
type bundledRunner struct {
	main    statusRunner
	bundled statusRunner
	emitOps func(live.OpEvent)

	mu     sync.Mutex
	failed string
}

func withBundledTLS(ctx context.Context, main statusRunner, cfg config.Config, matcher *profiles.Matcher, emitOps func(live.OpEvent), recheck <-chan struct{}) SupervisorRunner {
	programs := func() []bundledtls.Program {
		var out []bundledtls.Program
		for _, e := range matcher.Executables() {
			out = append(out, bundledtls.Program{Agent: e.Profile, Path: e.Path, Open: e.Open})
		}
		return out
	}
	engine := bundledtls.NewEngine(programs, func(ev probes.OpsEvent) {
		agent := ""
		if ev.PID > 0 {
			agent = matcher.Attribute(ev.PID, "")
		}
		emitOps(live.OpEvent{Time: ev.Time, Level: ev.Level, Probe: ev.Probe, Code: ev.Code, Message: ev.Message, Count: ev.Count, Agent: agent})
	})
	engine.Recheck = recheck
	engine.OnAttach = func(p bundledtls.Program, targets []bundledtls.Target) {
		// HTTP/2 and WebSocket connections can only be read from their start.
		// The other libraries' agents use HTTP/1, which needs no reset.
		if cfg.ResetConnections && targets[0].Library == bundledtls.AWSLC {
			go resetGoConnections(ctx, p.Path, emitOps)
		}
	}
	return &bundledRunner{main: main, bundled: engine, emitOps: emitOps}
}

func (r *bundledRunner) Run(ctx context.Context, records chan<- ecapture.Record) error {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() {
		if err := r.bundled.Run(ctx, records); err != nil {
			r.mu.Lock()
			r.failed = err.Error()
			r.mu.Unlock()
			r.emitOps(live.OpEvent{Time: time.Now(), Level: "warn", Probe: bundledtls.ProbeName, Code: "probe_skipped", Message: err.Error()})
		}
	})
	return r.main.Run(ctx, records)
}

func (r *bundledRunner) Statuses() []probes.Status {
	out := append(r.main.Statuses(), r.bundled.Statuses()...)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed != "" {
		out = append(out, probes.Status{Name: bundledtls.ProbeName, Module: bundledtls.ProbeName, Skipped: true, LastError: r.failed})
	}
	return out
}

type coverageEnv struct {
	lookPath func(string) (string, error)
	isGo     func(path string) bool
	locate   func(path string) ([]bundledtls.Target, error)
}

func defaultCoverageEnv() coverageEnv {
	return coverageEnv{
		lookPath: exec.LookPath,
		isGo: func(path string) bool {
			_, err := buildinfo.ReadFile(path)
			return err == nil
		},
		locate: bundledtls.Locate,
	}
}

// checkCoverage tells how much can be seen of each installed agent.
func checkCoverage(set *profiles.Set, env coverageEnv) []CheckResult {
	var results []CheckResult
	for _, name := range set.Names() {
		resolved, _ := set.Get(name)
		for _, exe := range resolved.Profile.Executables {
			if strings.ContainsAny(exe, "*?[") {
				continue
			}
			path, err := env.lookPath(exe)
			if err != nil {
				continue // reported with the profile
			}
			res := CheckResult{Name: "coverage:" + name, OK: true}
			targets, err := env.locate(path)
			switch {
			case err == nil:
				res.Detail = "decoded (bundled " + string(targets[0].Library) + ")"
			case !errors.Is(err, bundledtls.ErrNoLibrary):
				res.OK, res.Detail = false, "traffic only: "+err.Error()
			case env.isGo(path):
				res.Detail = "decoded (Go TLS)"
			default:
				res.Detail = "decoded if it uses the system's OpenSSL"
			}
			results = append(results, res)
		}
	}
	return results
}
