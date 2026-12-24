package profiles

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nlm/aicapture/internal/config"
)

// ProcInfo is the subset of process metadata needed for attribution.
type ProcInfo struct {
	PID    int64
	PPID   int64
	Comm   string
	Exe    string
	Cgroup string
}

// ProcLookup looks up process metadata by PID.
type ProcLookup interface {
	Lookup(pid int64) (ProcInfo, bool)
}

type matcherRule struct {
	name    string
	profile config.Profile
}

// Matcher attributes processes to enabled profiles.
type Matcher struct {
	set    *Set
	lookup ProcLookup
	rules  []matcherRule

	lookPath func(string) (string, error)
	now      func() time.Time
	ended    memory
}

const (
	maxRemembered = 8192
	rememberFor   = time.Minute
)

// memory is about processes that have ended, because what they sent can
// arrive later.
type memory struct {
	mu     sync.Mutex
	agents map[int64]seenAgent
}

type seenAgent struct {
	profile string
	at      time.Time // when the process was last seen
}

func (m *memory) remember(pid int64, profile string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if profile == "" {
		delete(m.agents, pid)
		return
	}
	if m.agents == nil || len(m.agents) >= maxRemembered {
		m.agents = map[int64]seenAgent{} // those that still run come back at once
	}
	m.agents[pid] = seenAgent{profile, now}
}

func (m *memory) recall(pid int64, now time.Time) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if known := m.agents[pid]; now.Sub(known.at) < rememberFor {
		return known.profile
	}
	return ""
}

// ProcInfo returns process metadata for pid from the matcher's lookup.
func (m *Matcher) ProcInfo(pid int64) (ProcInfo, bool) {
	if m == nil || m.lookup == nil || pid <= 0 {
		return ProcInfo{}, false
	}
	return m.lookup.Lookup(pid)
}

// NewMatcher builds a matcher over the enabled profiles in set.
func NewMatcher(set *Set, lookup ProcLookup) *Matcher {
	m := &Matcher{set: set, lookup: lookup, lookPath: DefaultLookup, now: time.Now}
	if set == nil {
		return m
	}
	for _, name := range set.Names() {
		if r, ok := set.Get(name); ok {
			m.rules = append(m.rules, matcherRule{name: name, profile: r.Profile})
		}
	}
	return m
}

const (
	rankBaseGlob  = 1
	rankBaseExact = 2
	rankPathGlob  = 3
	rankPathExact = 4
)

type matchCandidate struct {
	name        string
	cgroupDepth int
	execRank    int
	matched     bool
}

func betterCandidate(a, b matchCandidate) bool {
	if a.cgroupDepth != b.cgroupDepth {
		return a.cgroupDepth > b.cgroupDepth
	}
	if a.execRank != b.execRank {
		return a.execRank > b.execRank
	}
	return a.name < b.name
}

// Attribute returns the profile name matching pid or one of its ancestors, or
// "" when the process is unattributed.
func (m *Matcher) Attribute(pid int64, pname string) string {
	if m == nil || len(m.rules) == 0 {
		return ""
	}
	chain := m.processChain(pid, pname)
	profile := m.match(chain)
	if m.lookup == nil {
		return profile
	}
	if chain[0].Exe != "" {
		m.ended.remember(pid, profile, m.now())
	} else if profile == "" {
		return m.ended.recall(pid, m.now())
	}
	return profile
}

func (m *Matcher) match(chain []ProcInfo) string {
	var best matchCandidate
	for _, rule := range m.rules {
		cand := matchCandidate{name: rule.name}
		for _, proc := range chain {
			if depth, ok := matchCgroup(rule.profile.Cgroup, proc.Cgroup); ok {
				if !cand.matched || depth > cand.cgroupDepth {
					cand.cgroupDepth = depth
				}
				cand.matched = true
			}
			for _, pattern := range rule.profile.Executables {
				if rank, ok := matchExecutable(pattern, proc); ok {
					if rank > cand.execRank {
						cand.execRank = rank
					}
					cand.matched = true
				}
			}
		}
		if cand.matched && (!best.matched || betterCandidate(cand, best)) {
			best = cand
		}
	}
	if !best.matched {
		return ""
	}
	return best.name
}

// ChildProcess returns the name of a process that belongs to a profile only
// because the agent started it, and "" for the agent itself.
func (m *Matcher) ChildProcess(pid int64, comm, profile string) string {
	info := ProcInfo{PID: pid, Comm: comm}
	if m == nil {
		return ""
	}
	if m.lookup != nil {
		if found, ok := m.lookup.Lookup(pid); ok {
			info = found // comm can be the name of a thread
		}
	}
	for _, rule := range m.rules {
		if rule.name != profile {
			continue
		}
		if len(rule.profile.Executables) == 0 {
			return "" // only a cgroup, so nothing tells the agent apart
		}
		for _, pattern := range rule.profile.Executables {
			if _, ok := matchExecutable(pattern, info); ok {
				return ""
			}
		}
	}
	return info.Comm
}

func (m *Matcher) processChain(pid int64, pname string) []ProcInfo {
	synthetic := ProcInfo{PID: pid, Comm: pname}
	if m.lookup == nil {
		return []ProcInfo{synthetic}
	}
	chain := make([]ProcInfo, 0, 4)
	visited := make(map[int64]bool)
	cur := pid
	for hops := 0; hops < 64; hops++ {
		if cur <= 0 || visited[cur] {
			break
		}
		visited[cur] = true
		info, ok := m.lookup.Lookup(cur)
		if !ok {
			if hops == 0 {
				chain = append(chain, synthetic)
			}
			break
		}
		chain = append(chain, info)
		if info.PPID <= 0 || info.PPID == info.PID {
			break
		}
		cur = info.PPID
	}
	if len(chain) == 0 {
		chain = append(chain, synthetic)
	}
	return chain
}

func matchCgroup(selector, cgroup string) (int, bool) {
	if selector == "" || cgroup == "" {
		return 0, false
	}
	if selector != "/" {
		selector = strings.TrimRight(selector, "/")
	}
	if selector == "" {
		return 0, false
	}
	if cgroup != selector && !strings.HasPrefix(cgroup, selector+"/") {
		return 0, false
	}
	depth := 0
	for _, part := range strings.Split(selector, "/") {
		if part != "" {
			depth++
		}
	}
	if depth == 0 {
		depth = 1
	}
	return depth, true
}

func matchExecutable(pattern string, proc ProcInfo) (int, bool) {
	if pattern == "" {
		return 0, false
	}
	glob := hasGlobMeta(pattern)
	if strings.Contains(pattern, "/") {
		if proc.Exe == "" {
			return 0, false
		}
		ok, err := filepath.Match(pattern, proc.Exe)
		if err != nil || !ok {
			return 0, false
		}
		if glob {
			return rankPathGlob, true
		}
		return rankPathExact, true
	}
	rank := rankBaseExact
	if glob {
		rank = rankBaseGlob
	}
	if proc.Exe != "" {
		base := filepath.Base(proc.Exe)
		if ok, err := filepath.Match(pattern, base); err == nil && ok {
			return rank, true
		}
	}
	if proc.Comm != "" {
		if ok, err := filepath.Match(pattern, proc.Comm); err == nil && ok {
			return rank, true
		}
	}
	return 0, false
}

// ProcEnumerator enumerates current processes for scope snapshots.
type ProcEnumerator interface {
	List() []ProcInfo
}

type scopedProc struct {
	pid     int64
	profile string
}

func (m *Matcher) scopedProcs() []scopedProc {
	if m == nil || len(m.rules) == 0 {
		return nil
	}
	enum, ok := m.lookup.(ProcEnumerator)
	if !ok {
		return nil
	}
	procs := enum.List()
	seen := make(map[int64]bool, len(procs))
	out := make([]scopedProc, 0, len(procs))
	for _, p := range procs {
		if p.PID <= 0 || seen[p.PID] {
			continue
		}
		name := m.Attribute(p.PID, p.Comm)
		if name == "" {
			continue
		}
		seen[p.PID] = true
		out = append(out, scopedProc{pid: p.PID, profile: name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].pid < out[j].pid })
	return out
}

// Executable is a program file that belongs to a profile. Open is where to
// read it, which for a running program works even if the file was replaced.
type Executable struct {
	Profile string
	Path    string
	Open    string
}

// Installed tells whether one of the profile's programs can be found. A
// profile without programs, only a cgroup, counts as installed.
func (m *Matcher) Installed(profile string) bool {
	if m == nil {
		return false
	}
	for _, rule := range m.rules {
		if rule.name == profile {
			return len(rule.profile.Executables) == 0 || slices.ContainsFunc(rule.profile.Executables, func(pattern string) bool {
				return len(resolveExecutableCandidates(pattern, m.lookPath)) > 0
			})
		}
	}
	return false
}

// Executables lists the installed and the running programs of all enabled
// profiles, without the other programs that they start.
func (m *Matcher) Executables() []Executable {
	if m == nil {
		return nil
	}
	var out []Executable
	seen := map[Executable]bool{}
	add := func(profile, path, open string) {
		if key := (Executable{Profile: profile, Path: path}); path != "" && !seen[key] {
			seen[key] = true
			out = append(out, Executable{Profile: profile, Path: path, Open: open})
		}
	}
	var procs []ProcInfo
	if enum, ok := m.lookup.(ProcEnumerator); ok {
		procs = enum.List()
	}
	for _, rule := range m.rules {
		for _, pattern := range rule.profile.Executables {
			for _, path := range resolveExecutableCandidates(pattern, m.lookPath) {
				if real, err := filepath.EvalSymlinks(path); err == nil {
					add(rule.name, real, real)
				}
			}
			for _, p := range procs {
				if _, ok := matchExecutable(pattern, p); ok {
					add(rule.name, p.Exe, fmt.Sprintf("/proc/%d/exe", p.PID))
				}
			}
		}
	}
	return out
}

// ScopePIDs returns sorted unique PIDs whose Attribute is non-empty.
func (m *Matcher) ScopePIDs() []int64 {
	scoped := m.scopedProcs()
	if len(scoped) == 0 {
		return nil
	}
	out := make([]int64, len(scoped))
	for i, sp := range scoped {
		out[i] = sp.pid
	}
	return out
}

// MatchedPIDsByProfile returns sorted PIDs attributed to each profile from a
// single process enumeration, so status ticks take one consistent snapshot.
func (m *Matcher) MatchedPIDsByProfile() map[string][]int {
	scoped := m.scopedProcs()
	if len(scoped) == 0 {
		return nil
	}
	out := make(map[string][]int)
	for _, sp := range scoped {
		out[sp.profile] = append(out[sp.profile], int(sp.pid))
	}
	return out
}

// MatchedPIDs returns sorted PIDs attributed to the named profile.
func (m *Matcher) MatchedPIDs(profile string) []int {
	if profile == "" {
		return nil
	}
	scoped := m.scopedProcs()
	var out []int
	for _, sp := range scoped {
		if sp.profile == profile {
			out = append(out, int(sp.pid))
		}
	}
	return out
}
