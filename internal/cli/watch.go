package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"aicapture/internal/config"
	"aicapture/internal/ecapture"
	"aicapture/internal/metrics"
	"aicapture/internal/pipeline"
	"aicapture/internal/store"
)

type SupervisorRunner interface {
	Run(ctx context.Context, records chan<- ecapture.Record) error
}

func runWatch(ctx context.Context, cfg config.Config, st *store.Store, sup SupervisorRunner, out io.Writer) error {
	opts := pipeline.Options{
		Metrics: metrics.Options{
			Providers:          cfg.Providers,
			EndpointPatterns:   cfg.EndpointPatterns,
			DetectAnyModelJSON: cfg.DetectAnyModelJSON,
		},
		OnRecord: func(r metrics.Record) {
			fmt.Fprintln(out, FormatRequestLine(r))
		},
		OnOps: func(ev store.OpEvent) {
			if err := st.AddOp(ev); err != nil {
				fmt.Fprintf(out, "store op error: %v\n", err)
			}
		},
		Logf: func(format string, args ...any) {
			fmt.Fprintf(out, format+"\n", args...)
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
		case rec := <-records:
			p.HandleRecord(rec)
		case now := <-sweepTicker.C:
			p.Sweep(now)
		case now := <-opsTicker.C:
			p.FlushOps(now)
		case now := <-heartbeatTicker.C:
			_ = st.AddOp(store.OpEvent{Time: now, Level: "info", Probe: "watch", Code: "heartbeat"})
		case now := <-pruneTicker.C:
			if cfg.RetentionDays > 0 {
				if _, err := st.Prune(now, cfg.RetentionDays); err != nil {
					fmt.Fprintf(out, "prune error: %v\n", err)
				}
			}
		}
	}
}
