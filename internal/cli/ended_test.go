package cli

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/profiles"
)

type runningProcs struct {
	mu    sync.Mutex
	procs []profiles.ProcInfo
}

func (r *runningProcs) List() []profiles.ProcInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.procs
}

func (r *runningProcs) Lookup(pid int64) (profiles.ProcInfo, bool) {
	for _, p := range r.List() {
		if p.PID == pid {
			return p, true
		}
	}
	return profiles.ProcInfo{}, false
}

func (r *runningProcs) end() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.procs = nil
}

// An agent that ran before the capture can end right after its only request.
func TestAgentsThatEndBeforeTheirRequestArrives(t *testing.T) {
	cfg, set, _ := testCaptureConfig(t)
	procs := &runningProcs{procs: []profiles.ProcInfo{{PID: 42, PPID: 1, Comm: "worker", Exe: "/usr/bin/crush"}}}
	request, response := exchangeRecords(time.Now())
	request.PName, response.PName = "worker", "worker" // the name of a thread
	ctx, cancel := context.WithCancel(t.Context())
	sink := &recordSink{}
	err := runCaptureLoop(ctx, cfg, set, profiles.NewMatcher(set, procs), supervisorFn(func(ctx context.Context, records chan<- ecapture.Record) error {
		procs.end()
		records <- request
		records <- response
		cancel()
		<-ctx.Done()
		return nil
	}), sink, captureHooks{}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(sink.records) != 1 || sink.records[0].Agent != "crush" {
		t.Errorf("got %+v, want one request of crush", sink.records)
	}
}
