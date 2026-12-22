package cli

import (
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"aicapture/internal/bundledtls"
	"aicapture/internal/config"
	"aicapture/internal/live"
	"aicapture/internal/probes"
	"aicapture/internal/profiles"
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

// profileStatuses builds live profile statuses from the enabled profiles in
// set, with probe state defaulting to "configured".
func profileStatuses(set *profiles.Set, matcher *profiles.Matcher) []live.ProfileStatus {
	return profileStatusesWithOps(set, matcher, nil)
}

// profileStatusesWithOps builds live profile statuses and derives each
// profile's probe state and last error from the latest matching probe ops.
func profileStatusesWithOps(set *profiles.Set, matcher *profiles.Matcher, ops []live.OpEvent) []live.ProfileStatus {
	if set == nil {
		return nil
	}
	names := set.Names()
	out := make([]live.ProfileStatus, 0, len(names))
	var matchedByProfile map[string][]int
	if matcher != nil {
		matchedByProfile = matcher.MatchedPIDsByProfile()
	}
	for _, name := range names {
		resolved, ok := set.Get(name)
		if !ok {
			continue
		}
		prof := resolved.Profile
		var matched []int
		if matcher != nil {
			matched = matchedByProfile[name]
		}
		state, lastErr := profileProbeState(name, prof, ops)
		out = append(out, live.ProfileStatus{
			Name:        name,
			Enabled:     true,
			Executables: append([]string(nil), prof.Executables...),
			GoTLS:       append([]string(nil), prof.GoTLS...),
			MatchedPIDs: matched,
			ProbeState:  state,
			LastError:   lastErr,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func profileProbeState(name string, prof config.Profile, ops []live.OpEvent) (string, string) {
	state := "configured"
	lastErr := ""
	var latest time.Time
	haveLatest := false
	for _, op := range ops {
		if op.Probe != bundledtls.StatusName(name) && !probeMatchesProfile(op.Probe, prof) {
			continue
		}
		next := ""
		switch op.Code {
		case "probe_started":
			next = "running"
		case "probe_skipped", "probe_exited":
			next = "down"
		case "binary_changed":
			next = "restarted"
		default:
			continue
		}
		if haveLatest && !op.Time.After(latest) {
			continue
		}
		latest = op.Time
		haveLatest = true
		state = next
		if op.Code == "probe_skipped" || op.Code == "probe_exited" {
			lastErr = op.Message
		} else {
			lastErr = ""
		}
	}
	return state, lastErr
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
