package tui

import (
	"strings"
	"testing"
	"time"

	"aicapture/internal/live"
	"aicapture/internal/metrics"
)

func TestCaptureViewProfilesEnginesAndOps(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	m.profiles = []live.ProfileStatus{{Name: "crush", Enabled: true, Executables: []string{"crush"},
		GoTLS: []string{"/usr/bin/crush"}, MatchedPIDs: []int{10, 11}, ProbeState: "running"}}
	m.engines = []live.EngineStatus{{Name: "flow", State: "error", Detail: "flow collector requires kernel BTF"}}
	m.ops = []live.OpEvent{{Time: time.Now(), Level: "warn", Probe: "tls", Code: "probe_skipped", Message: "missing symbols"}}
	out := m.viewCapture()
	for _, want := range []string{"crush", "/usr/bin/crush", "flow", "error", "missing symbols"} {
		if !strings.Contains(out, want) {
			t.Fatalf("capture view missing %q:\n%s", want, out)
		}
	}
}

func TestCaptureViewEmptyPlaceholders(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	out := m.viewCapture()
	for _, want := range []string{"no profiles configured", "no engine status reported", "no ops events yet"} {
		if !strings.Contains(out, want) {
			t.Fatalf("empty capture view missing %q:\n%s", want, out)
		}
	}
}

func TestCaptureViewSummaryProbesAndSelection(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewModel(&fakeSource{}, Options{Now: func() time.Time { return now }})
	m.width, m.height = 120, 40
	m.profiles = []live.ProfileStatus{{
		Name: "claude", Enabled: false, Executables: []string{"claude", "/opt/claude/*"},
		ProbeState: "down", LastError: "binary missing",
	}}
	m.engines = []live.EngineStatus{
		{Name: "tls", State: "ok"},
		{Name: "gotls:/usr/bin/crush", State: "ok", Detail: "attached"},
		{Name: "gnutls", State: "disabled"},
		{Name: "flow", State: "ok"},
	}
	m.requests = []metrics.Record{
		{ExchangeID: "a", Agent: "crush"},
		{ExchangeID: "b", Agent: ""},
		{ExchangeID: "c", Agent: ""},
	}
	m.probeOps = []live.OpEvent{{Time: now.Add(-time.Second), Level: "info", Probe: "tls", Code: "probe_started"}}
	m.ops = []live.OpEvent{
		{Time: now.Add(-5 * time.Second), Level: "info", Probe: "tls", Code: "old_event", Message: "older"},
		{Time: now.Add(-time.Second), Level: "error", Probe: "flow", Code: "unparsed", Message: "newer", Count: 3},
		{Time: now.Add(-3 * time.Second), Level: "warn", Probe: "pipeline", Code: "unparsed", Message: "middle"},
	}
	m.selected = 1
	out := m.viewCapture()
	for _, want := range []string{
		"claude", "disabled", "/opt/claude/*", "no matching processes",
		"down", "binary missing", "tls", "gotls:/usr/bin/crush", "gnutls",
		"unparsed: 2", "unattributed: 2", "tls=ok", "> ",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("capture view missing %q:\n%s", want, out)
		}
	}
	newer := strings.Index(out, "newer")
	older := strings.Index(out, "older")
	if newer < 0 || older < 0 || newer > older {
		t.Fatalf("ops are not newest first:\n%s", out)
	}
	if lines := strings.Split(out, "\n"); len(lines) < 2 {
		t.Fatalf("capture output too short")
	}
}
