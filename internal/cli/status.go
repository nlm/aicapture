package cli

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/probes"
	"github.com/nlm/aicapture/internal/profiles"
)

func engineStatuses(statuses []probes.Status) []live.EngineStatus {
	out := make([]live.EngineStatus, 0, len(statuses))
	for _, st := range statuses {
		state := "stopped"
		switch {
		case st.Running:
			state = "running"
		case st.Skipped:
			state = "skipped"
		}
		out = append(out, live.EngineStatus{Name: st.Name, State: state, Detail: st.LastError})
	}
	return out
}

func mergeFlowStatus(inference []live.EngineStatus, flow live.EngineStatus) []live.EngineStatus {
	out := make([]live.EngineStatus, 0, len(inference)+1)
	replaced := false
	for _, st := range inference {
		if flow.Name != "" && st.Name == flow.Name {
			out = append(out, flow)
			replaced = true
			continue
		}
		out = append(out, st)
	}
	if !replaced {
		out = append(out, flow)
	}
	return out
}

// profileStatuses tells which agents run and what can be seen of them.
func profileStatuses(set *profiles.Set, matcher *profiles.Matcher, coverage func(string) agentCoverage) []live.ProfileStatus {
	if set == nil {
		return nil
	}
	var out []live.ProfileStatus
	matched := matcher.MatchedPIDsByProfile()
	for _, name := range set.Names() { // sorted
		resolved, ok := set.Get(name)
		if !ok {
			continue
		}
		c := coverage(name)
		out = append(out, live.ProfileStatus{
			Name:        name,
			Enabled:     true,
			Installed:   matcher.Installed(name),
			Executables: slices.Clone(resolved.Profile.Executables),
			GoTLS:       slices.Clone(resolved.Profile.GoTLS),
			MatchedPIDs: matched[name],
			Coverage:    c.state,
			How:         c.how,
			Why:         c.why,
		})
	}
	return out
}

func probeMatchesProfile(probe string, prof config.Profile) bool {
	if !strings.HasPrefix(probe, "gotls:") {
		return false
	}
	path := filepath.Clean(strings.TrimPrefix(probe, "gotls:"))
	base := filepath.Base(path)
	for _, raw := range prof.GoTLS {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if filepath.Clean(entry) == path {
			return true
		}
		if !strings.ContainsAny(entry, "*?[") {
			if filepath.Base(filepath.Clean(entry)) == base {
				return true
			}
			continue
		}
		if ok, err := filepath.Match(entry, path); err == nil && ok {
			return true
		}
		if ok, err := filepath.Match(entry, base); err == nil && ok {
			return true
		}
	}
	return false
}

// statusState is the single publisher of engine statuses for a TUI run. It
// combines inference probe statuses, optional extra statuses, and the flow
// engine status into one live store update stream.
type statusState struct {
	mu      sync.Mutex
	store   *live.Store
	probes  []live.EngineStatus
	flow    *live.EngineStatus
	extra   map[string]live.EngineStatus
	extraOp []string
}

func newStatusState(store *live.Store) *statusState {
	return &statusState{store: store, extra: make(map[string]live.EngineStatus)}
}

func (b *statusState) publishLocked() {
	if b == nil || b.store == nil {
		return
	}
	base := make([]live.EngineStatus, 0, len(b.probes)+len(b.extraOp))
	base = append(base, b.probes...)
	for _, name := range b.extraOp {
		base = append(base, b.extra[name])
	}
	if b.flow != nil {
		base = mergeFlowStatus(base, *b.flow)
	}
	b.store.SetEngineStatuses(base)
}

func (b *statusState) SetProbes(statuses []probes.Status) {
	converted := engineStatuses(statuses)
	b.mu.Lock()
	b.probes = converted
	b.publishLocked()
	b.mu.Unlock()
}

func (b *statusState) SetFlow(state, detail string) {
	b.mu.Lock()
	status := live.EngineStatus{Name: "flow", State: state, Detail: detail}
	b.flow = &status
	b.publishLocked()
	b.mu.Unlock()
}

func (b *statusState) SetExtra(name, state, detail string) {
	b.mu.Lock()
	if _, ok := b.extra[name]; !ok {
		b.extraOp = append(b.extraOp, name)
	}
	b.extra[name] = live.EngineStatus{Name: name, State: state, Detail: detail}
	b.publishLocked()
	b.mu.Unlock()
}
