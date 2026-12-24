package profiles

import (
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/config"
)

type procTable map[int64]ProcInfo

func (p procTable) Lookup(pid int64) (ProcInfo, bool) {
	info, ok := p[pid]
	return info, ok
}

// Requests of a process can arrive after it has ended.
func TestProcessesThatEndedKeepTheirAgent(t *testing.T) {
	set, err := Resolve(config.Config{Profiles: map[string]config.Profile{"mine": {Executables: []string{"/opt/mine"}}}}, nil, func(string) (string, error) { return "", nil })
	if err != nil {
		t.Fatal(err)
	}
	procs := procTable{10: {PID: 10, PPID: 1, Comm: "node", Exe: "/opt/mine"}, 11: {PID: 11, PPID: 10, Comm: "git", Exe: "/usr/bin/git"}, 12: {PID: 12, PPID: 1, Comm: "other", Exe: "/bin/other"}}
	m := NewMatcher(set, procs)
	now := time.Unix(1000, 0)
	m.now = func() time.Time { return now }
	expect := func(when string, pid int64, want string) {
		t.Helper()
		if got := m.Attribute(pid, "x"); got != want {
			t.Errorf("%s: process %d belongs to %q, want %q", when, pid, got, want)
		}
	}
	for pid, want := range map[int64]string{10: "mine", 11: "mine", 12: ""} {
		expect("running", pid, want)
	}
	procs[10] = ProcInfo{PID: 10, PPID: 1, Comm: "node"} // a zombie
	expect("zombie", 10, "mine")
	clear(procs)
	for pid, want := range map[int64]string{10: "mine", 11: "mine", 12: "", 13: ""} {
		expect("ended", pid, want)
	}
	procs[11] = ProcInfo{PID: 11, PPID: 1, Comm: "other", Exe: "/bin/other"}
	expect("another process with the same id", 11, "")
	delete(procs, 11)
	expect("that ended too", 11, "")
	now = now.Add(2 * time.Minute)
	expect("long ago", 10, "")

	for pid := range int64(3 * maxRemembered) {
		procs[100] = ProcInfo{PID: 100, PPID: 1, Exe: "/opt/mine"}
		procs[1000+pid] = procs[100]
		m.Attribute(1000+pid, "")
		clear(procs)
	}
	if n := len(m.ended.agents); n > maxRemembered {
		t.Errorf("remembers %d processes, want at most %d", n, maxRemembered)
	}
}
