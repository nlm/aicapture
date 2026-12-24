package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

const (
	sessionA = "4c1f7a52-0b5e-4c55-9d7e-1f2a3b4c5d6e"
	sessionB = "b81d90c3-7e44-4b0a-8f55-6a7b8c9d0e1f"
)

// withSessions adds an agent with two sessions. One has subagents, of which
// one has its own.
func withSessions(s *live.Store) *live.Store {
	add := func(n int, at string, c metrics.Caller) {
		for i := range n {
			r := finished(fmt.Sprint(at, i, c), "helper", "claude-opus-5-6", at, 1, 5, 1000, 500, 100)
			r.Caller = c
			s.Save(r)
		}
	}
	add(4, "14:52:00", metrics.Caller{SessionID: sessionA})
	add(3, "14:53:00", metrics.Caller{SessionID: sessionA, SubagentID: "a1111", SubagentType: "Explore"})
	add(2, "14:54:00", metrics.Caller{SessionID: sessionA, SubagentID: "a2222", ParentID: "a1111"})
	add(1, "14:55:00", metrics.Caller{SessionID: sessionA, SubagentID: "a3333", ParentID: "gone", SubagentType: "Plan"})
	add(1, "14:51:00", metrics.Caller{SessionID: sessionB})
	add(1, "14:50:00", metrics.Caller{})
	r := finished("live", "helper", "claude-haiku-5-5", "15:04:00", 1, 0, 0, 0, 0)
	r.Finished, r.Caller = false, metrics.Caller{SessionID: sessionA, SubagentID: "a1111", SubagentType: "Explore"}
	s.Save(r)
	return s
}

func (c *tester) openSessions() *tester {
	c.Helper()
	c.press("/").typeText("agent:helper")
	return c.press("enter", "enter", "s")
}

func TestSessionsShowTheirSubagents(t *testing.T) {
	c := open(t, withSessions(fixture()), Options{}, 140, 44).openSessions()
	rows := c.m.view.agents[0].sessions()
	var got []string
	for _, r := range rows {
		got = append(got, fmt.Sprint(strings.Repeat(">", r.depth), r.id, " ", len(r.requests)))
	}
	// A session counts what its subagents did. The latest activity is first.
	want := []string{sessionA + " 11", ">a1111 4", ">>a2222 2", ">a3333 1", sessionB + " 1", " 1"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	text := c.screen()
	for _, want := range []string{"2 sessions", "3 subagents", sessionA, "Explore a1111", "1 streaming", "no session named"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
}

func TestSessionLeadsToItsRequests(t *testing.T) {
	c := open(t, withSessions(fixture()), Options{}, 140, 44).openSessions()
	c.press("enter")
	if c.m.screen != screenRequests || len(c.m.requests) != 11 {
		t.Fatalf("screen %v with %d requests, want the 11 of the session", c.m.screen, len(c.m.requests))
	}
	c.press("esc", "down", "enter")
	if len(c.m.requests) != 4 {
		t.Errorf("%d requests, want the 4 of the subagent", len(c.m.requests))
	}
	c.press("enter")
	for _, want := range []string{sessionA, "Explore a1111"} {
		if text := c.screen(); !strings.Contains(text, want) {
			t.Errorf("the request's page has no %q:\n%s", want, text)
		}
	}
	c.press("esc", "esc")
	if c.m.cursors[screenSessions].index != 1 {
		t.Errorf("came back to row %d, want 1", c.m.cursors[screenSessions].index)
	}
	c.press("esc")
	if c.m.screen != screenAgents || c.m.agent != "helper" {
		t.Errorf("esc leads to %+v, want the agent's page", c.m.place)
	}
	c.press("tab")
	if c.m.screen != screenRequests {
		t.Errorf("tab leads to %v", c.m.screen)
	}
}

func TestSubagentsWithParentsInACircle(t *testing.T) {
	var a agent
	for _, c := range []metrics.Caller{{SessionID: "s", SubagentID: "x", ParentID: "y"}, {SessionID: "s", SubagentID: "y", ParentID: "x"}, {SessionID: "s", SubagentID: "z", ParentID: "z"}} {
		a.requests = append(a.requests, metrics.Record{Caller: c})
	}
	if rows := a.sessions(); len(rows) != 4 {
		t.Errorf("%d rows, want the session and its 3 subagents", len(rows))
	}
}

func TestAgentPageCountsSessions(t *testing.T) {
	c := open(t, withSessions(fixture()), Options{}, 140, 44)
	c.press("/").typeText("agent:helper")
	c.press("enter", "enter")
	if text := c.screen(); !strings.Contains(text, "2 sessions, 3 subagents") {
		t.Errorf("no sessions on the agent's page:\n%s", text)
	}
}

func TestAgentWithoutNamedSessions(t *testing.T) {
	c := open(t, fixture(), Options{}, 100, 40).press("enter", "s")
	if text := c.screen(); !strings.Contains(text, "doesn't name its sessions") {
		t.Errorf("no explanation:\n%s", text)
	}
}
