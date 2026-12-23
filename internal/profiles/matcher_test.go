package profiles

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nlm/aicapture/internal/config"
)

type fakeProc map[int64]ProcInfo

func (f fakeProc) Lookup(pid int64) (ProcInfo, bool) { p, ok := f[pid]; return p, ok }

func testSet(t *testing.T, profiles map[string]config.Profile) *Set {
	t.Helper()
	cfg := config.Defaults()
	cfg.Profiles = profiles
	lookup := fakeLookup{"crush": "/usr/bin/crush", "claude": "/opt/claude", "myagent": "/opt/myagent/bin/agent"}
	s, err := Resolve(cfg, nil, lookup.Lookup)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAttributeByExeAndDescendant(t *testing.T) {
	s := testSet(t, map[string]config.Profile{
		"crush":  {Executables: []string{"crush"}},
		"claude": {Executables: []string{"claude"}},
	})
	procs := fakeProc{
		10: {PID: 10, PPID: 1, Exe: "/opt/claude", Comm: "claude"},
		11: {PID: 11, PPID: 10, Exe: "/usr/bin/something", Comm: "something"},
	}
	m := NewMatcher(s, procs)
	if got := m.Attribute(11, "something"); got != "claude" {
		t.Fatalf("descendant agent = %q, want claude", got)
	}
}

func TestAttributeCgroupORSpecificity(t *testing.T) {
	s := testSet(t, map[string]config.Profile{
		"alpha": {Executables: []string{"/opt/*"}, Cgroup: ""},
		"beta":  {Executables: []string{"unrelated"}, Cgroup: "/user.slice/agent.scope"},
	})
	procs := fakeProc{20: {PID: 20, PPID: 1, Exe: "/opt/tool", Comm: "tool", Cgroup: "/user.slice/agent.scope"},
		21: {PID: 21, PPID: 1, Exe: "/opt/other", Comm: "other"}}
	m := NewMatcher(s, procs)
	if got := m.Attribute(20, "tool"); got != "beta" {
		t.Fatalf("deep cgroup match = %q, want beta", got)
	}
	if got := m.Attribute(21, "other"); got != "alpha" {
		t.Fatalf("glob match = %q, want alpha", got)
	}
}

func TestAttributeFallsBackToCommWhenProcMissing(t *testing.T) {
	s := testSet(t, map[string]config.Profile{"crush": {Executables: []string{"crush"}}})
	m := NewMatcher(s, fakeProc{})
	if got := m.Attribute(999, "crush"); got != "crush" {
		t.Fatalf("comm fallback = %q, want crush", got)
	}
	if got := m.Attribute(0, ""); got != "" {
		t.Fatalf("unknown = %q, want empty", got)
	}
}

type enumProcs struct {
	fakeProc
	list []ProcInfo
}

func (e enumProcs) List() []ProcInfo { return e.list }

func TestScopePIDsIncludesDescendants(t *testing.T) {
	s := testSet(t, map[string]config.Profile{"claude": {Executables: []string{"claude"}}})
	procs := enumProcs{
		fakeProc{
			10: {PID: 10, PPID: 1, Exe: "/opt/claude", Comm: "claude"},
			11: {PID: 11, PPID: 10, Exe: "/usr/bin/helper", Comm: "helper"},
			12: {PID: 12, PPID: 1, Exe: "/usr/bin/bash", Comm: "bash"},
		},
		[]ProcInfo{
			{PID: 10, PPID: 1, Exe: "/opt/claude", Comm: "claude"},
			{PID: 11, PPID: 10, Exe: "/usr/bin/helper", Comm: "helper"},
			{PID: 12, PPID: 1, Exe: "/usr/bin/bash", Comm: "bash"},
		},
	}
	m := NewMatcher(s, procs)
	got := m.ScopePIDs()
	if !equalInt64(got, []int64{10, 11}) {
		t.Fatalf("scope = %v, want [10 11]", got)
	}
	if !equalInts(m.MatchedPIDs("claude"), []int{10, 11}) {
		t.Fatalf("matched = %v", m.MatchedPIDs("claude"))
	}
}

func equalInt64(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestExecutablesFindsInstalledAndRunningPrograms(t *testing.T) {
	dir := t.TempDir()
	installed := filepath.Join(dir, "versions", "2.0")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "claude")
	if err := os.Symlink(installed, link); err != nil {
		t.Fatal(err)
	}
	set, err := Resolve(config.Config{Profiles: map[string]config.Profile{"claude": {Executables: []string{"claude"}}}}, nil, func(string) (string, error) { return link, nil })
	if err != nil {
		t.Fatal(err)
	}
	procs := listLookup{
		{PID: 10, Comm: "claude", Exe: "/old/versions/1.0"}, // still running after an update
		{PID: 11, PPID: 10, Comm: "git", Exe: "/usr/bin/git"},
		{PID: 12, Comm: "claude", Exe: "/old/versions/1.0"},
	}
	m := NewMatcher(set, procs)
	m.lookPath = func(string) (string, error) { return link, nil }
	got := m.Executables()
	want := []Executable{{Profile: "claude", Path: installed, Open: installed}, {Profile: "claude", Path: "/old/versions/1.0", Open: "/proc/10/exe"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

type listLookup []ProcInfo

func (l listLookup) List() []ProcInfo { return l }
func (l listLookup) Lookup(pid int64) (ProcInfo, bool) {
	for _, p := range l {
		if p.PID == pid {
			return p, true
		}
	}
	return ProcInfo{}, false
}

func TestChildProcess(t *testing.T) {
	m := NewMatcher(testSet(t, map[string]config.Profile{
		"claude": {Executables: []string{"claude"}},
		"boxed":  {Cgroup: "/agents"},
	}), fakeProc{
		10: {PID: 10, Comm: "claude", Exe: "/opt/versions/2.1"},
		11: {PID: 11, PPID: 10, Comm: "git", Exe: "/usr/bin/git"},
		12: {PID: 12, Comm: "node", Exe: "/usr/bin/node", Cgroup: "/agents/x"},
	})
	for _, tc := range []struct {
		pid                 int64
		comm, profile, want string
	}{
		{10, "HTTP Client", "claude", ""}, // the name of one of its threads
		{11, "git", "claude", "git"},
		{12, "node", "boxed", ""},
		{99, "curl", "claude", "curl"}, // already gone
	} {
		if got := m.ChildProcess(tc.pid, tc.comm, tc.profile); got != tc.want {
			t.Errorf("%d = %q, want %q", tc.pid, got, tc.want)
		}
	}
}
