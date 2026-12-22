package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/live"
)

func TestTrafficViewAuditStates(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }, Since: 15 * time.Minute})
	m.sessionStart = now.Add(-2 * time.Minute)
	m.width, m.height = 120, 40
	m.flows = []live.Flow{
		{FlowID: "f1", Agent: "crush", Comm: "crush", PID: 7, Protocol: "tcp", RemoteAddr: "160.79.104.10:443",
			Host: "api.anthropic.com", HostSource: "sni", DNSNames: []string{"api.anthropic.com"},
			FirstSeen: now.Add(-time.Minute), LastSeen: now.Add(-time.Second), BytesOut: 100, BytesIn: 2048,
			Classification: live.ClassInference, InferenceDecoded: true},
		{FlowID: "f2", Agent: "claude", Comm: "claude", Protocol: "udp", RemoteAddr: "8.8.8.8:443",
			FirstSeen: now.Add(-time.Minute), LastSeen: now.Add(-time.Second), BytesOut: 50, BytesIn: 60,
			Classification: live.ClassInference, InferenceDecoded: false},
	}
	out := m.viewTraffic()
	for _, want := range []string{"crush", "api.anthropic.com", "2KiB", "inference (undecoded)", "new"} {
		if !strings.Contains(out, want) {
			t.Fatalf("traffic view missing %q:\n%s", want, out)
		}
	}
	m.selected = 1
	m.showDetail = true
	out = m.viewTraffic()
	for _, want := range []string{"8.8.8.8:443", "udp", "claude"} {
		if !strings.Contains(out, want) {
			t.Fatalf("traffic detail missing %q:\n%s", want, out)
		}
	}
	m.flows[1].Host = "updated.test"
	m.flows[1].InferenceDecoded = true
	out = m.viewTraffic()
	if !strings.Contains(out, "updated.test") {
		t.Fatalf("detail did not reflect updated flow:\n%s", out)
	}
}

func TestTrafficViewEmptyAndFilteredPlaceholder(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	if out := m.viewTraffic(); !strings.Contains(out, "no external traffic in window") {
		t.Fatalf("empty traffic view missing placeholder:\n%s", out)
	}
	m.showDetail = true
	if out := m.viewTraffic(); !strings.Contains(out, "no external traffic in window") {
		t.Fatalf("empty detail traffic view missing placeholder:\n%s", out)
	}
	m.flows = []live.Flow{{FlowID: "f1", Agent: "crush", Host: "api.anthropic.com"}}
	m.filter = "does-not-match"
	if out := m.viewTraffic(); !strings.Contains(out, "no external traffic in window") {
		t.Fatalf("filtered-empty traffic view missing placeholder:\n%s", out)
	}
	if m.itemCount() != 0 {
		t.Fatalf("itemCount = %d, want 0", m.itemCount())
	}
}

func TestTrafficViewSummaryDetailAndClamping(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }, Since: 15 * time.Minute})
	m.sessionStart = now
	m.width, m.height = 120, 40
	m.flows = []live.Flow{
		{FlowID: "old", Agent: "crush", Comm: "node", PID: 99, Cgroup: "slice/crush",
			Protocol: "tcp", LocalAddr: "10.0.0.2:1234", RemoteAddr: "1.1.1.1:443",
			Host: "old.example", HostSource: "http_host", DNSNames: []string{"old.example", "alias.example"},
			FirstSeen: now.Add(-time.Minute), LastSeen: now.Add(-time.Second),
			BytesOut: 10, BytesIn: 100, PacketsOut: 2, PacketsIn: 3, Classification: live.ClassOther},
		{FlowID: "undecoded", Agent: "claude", Protocol: "tcp", RemoteAddr: "2.2.2.2:443",
			Host: "api.x", FirstSeen: now.Add(-time.Minute), LastSeen: now.Add(-5 * time.Second),
			BytesIn: 2048, Classification: live.ClassInference, InferenceDecoded: false},
	}
	m.showDetail = true
	m.selected = 99 // out of range: must clamp coherently to the first row
	out := m.viewTraffic()
	for _, want := range []string{
		"old.example", "alias.example", "http_host", "10.0.0.2:1234", "1.1.1.1:443",
		"pid/comm=99/node", "slice/crush", "1m0s ago", "1s ago", "packets out=2 in=3",
		"classification=other", "WARNING: undecoded", "inference flows: 1", "> ",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("traffic view missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "110B") || !strings.Contains(out, "2KiB") {
		t.Fatalf("traffic summary missing formatted bytes:\n%s", out)
	}
	if strings.Contains(out, "new") {
		t.Fatalf("unexpected new marker for pre-session flows:\n%s", out)
	}
}

func TestTrafficViewNarrowFitsWidth(t *testing.T) {
	now := time.Now()
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }})
	m.width, m.height = 80, 30
	m.flows = []live.Flow{{
		FlowID: "f1", Agent: "verylongagentname", Protocol: "tcp",
		RemoteAddr: "203.0.113.9:443", Host: "verylongendpoint.example.com",
		BytesOut: 100, BytesIn: 2048, Classification: live.ClassInference, InferenceDecoded: false,
		FirstSeen: now.Add(-time.Second), LastSeen: now,
	}}
	out := m.viewTraffic()
	for _, line := range strings.Split(out, "\n") {
		if w := lipgloss.Width(line); w > 80 {
			t.Fatalf("line width %d exceeds 80: %q", w, line)
		}
	}
}

func TestTrafficViewShowsFullClassAndBytesAtCommonWidths(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for _, width := range []int{100, 120, 160} {
		m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }, Since: 15 * time.Minute})
		m.sessionStart = now.Add(-2 * time.Minute)
		m.width, m.height = width, 40
		m.flows = []live.Flow{{
			FlowID: "f1", Agent: "crush", Comm: "crush", PID: 7, Protocol: "tcp",
			RemoteAddr: "160.79.104.10:443", Host: "api.anthropic.com", HostSource: "sni",
			FirstSeen: now.Add(-time.Minute), LastSeen: now.Add(-time.Second),
			BytesIn: 12698, BytesOut: 1229,
			Classification: live.ClassInference, InferenceDecoded: false,
		}}
		out := m.viewTraffic()
		for _, want := range []string{"inference (undecoded)", "12.4KiB/1.2KiB"} {
			if !strings.Contains(out, want) {
				t.Fatalf("width %d traffic view missing intact %q:\n%s", width, want, out)
			}
		}
		for _, line := range strings.Split(out, "\n") {
			if w := lipgloss.Width(line); w > width {
				t.Fatalf("width %d line width %d exceeds terminal: %q", width, w, line)
			}
		}
	}
}
