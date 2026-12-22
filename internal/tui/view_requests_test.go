package tui

import (
	"math"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/metrics"
)

func TestRequestsViewDetailAndFormatting(t *testing.T) {
	ttft, total, gap := 240.5, 1500.0, 12.0129
	chunks := 40
	in, outTok := int64(120), int64(80)
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	m.requests = []metrics.Record{{
		ExchangeID: "e1", Agent: "crush", Provider: "anthropic", Model: "claude", PName: "crush", PID: 42,
		Endpoint: "/v1/messages", Stream: true, Status: 200, Finished: true,
		StartedAt: time.Now().Add(-time.Second), TTFTMS: &ttft, TotalMS: &total, GapP50MS: &gap,
		Chunks: &chunks, InputTokens: &in, OutputTokens: &outTok,
	}}
	out := m.viewRequests()
	if !strings.Contains(out, "crush") || !strings.Contains(out, "claude") || !strings.Contains(out, "240.5ms") {
		t.Fatalf("requests view:\n%s", out)
	}
	m.view = ViewRequests
	m = m.openDetail()
	if !m.detailOpen {
		t.Fatal("openDetail did not open")
	}
	out = m.viewRequestDetail()
	for _, want := range []string{"/v1/messages", "12.01ms", "1.5s", "80"} {
		if !strings.Contains(out, want) {
			t.Fatalf("detail missing %q:\n%s", want, out)
		}
	}
}

func TestRequestsViewEmptyFilterAndOrder(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	out := m.viewRequests()
	if !strings.Contains(out, "no requests in window") {
		t.Fatalf("empty requests view missing placeholder:\n%s", out)
	}
	now := time.Now()
	m.requests = []metrics.Record{
		{Agent: "older-agent", Provider: "p", Model: "old", StartedAt: now.Add(-2 * time.Minute)},
		{Agent: "crush", Provider: "anthropic", Model: "claude", StartedAt: now.Add(-time.Minute)},
	}
	out = m.viewRequests()
	if strings.Index(out, "claude") > strings.Index(out, "old") {
		t.Fatalf("requests not newest first:\n%s", out)
	}
	if !strings.Contains(out, "older-agent") {
		t.Fatalf("requests missing second row:\n%s", out)
	}
	m.filter = "CLAUDE"
	out = m.viewRequests()
	if strings.Contains(out, "older-agent") || !strings.Contains(out, "crush") {
		t.Fatalf("case-insensitive filter failed:\n%s", out)
	}
	m.filter = "does-not-match"
	out = m.viewRequests()
	if !strings.Contains(out, "no requests in window") {
		t.Fatalf("filtered-empty requests view missing placeholder:\n%s", out)
	}
	if m.itemCount() != 0 {
		t.Fatalf("itemCount = %d, want 0", m.itemCount())
	}
	m.view = ViewRequests
	m = key(t, m, "enter")
	if m.detailOpen {
		t.Fatal("enter with no matching requests must not open detail")
	}
	if out := m.viewRequests(); !strings.Contains(out, "no requests in window") {
		t.Fatalf("empty detail view missing placeholder:\n%s", out)
	}
}

func TestRequestsViewNarrowTruncation(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 80, 30
	m.requests = []metrics.Record{{
		Agent: "verylongagentname", Provider: "verylongprovider", Model: "verylongmodelname",
		PName: "verylongcomm", PID: 123456, Endpoint: "/a/very/long/endpoint/path",
		Stream: true, Finished: true, Status: 200, Error: "a very long error message that must not overflow",
		StartedAt: time.Now(),
	}}
	out := m.viewRequests()
	if strings.Contains(out, "verylongagentname") || strings.Contains(out, "verylongmodelname") {
		t.Fatalf("long cells were not truncated:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if w := lipgloss.Width(line); w > 80 {
			t.Fatalf("line width %d exceeds 80: %q", w, line)
		}
	}
}

func TestRequestsViewExtremeMetricsEstimatedAndSelection(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 120, 40
	nan := math.NaN()
	inf := math.Inf(1)
	neg := -5.0
	huge := 1e18
	est := int64(37)
	m.requests = []metrics.Record{
		{
			Agent: "crush", Provider: "p", Model: "m", PName: "crush", PID: 1,
			Endpoint: "/v1/chat", Stream: true, Finished: false, Status: 0,
			StartedAt: time.Now(), HeadersMS: &nan, TTFTMS: &inf, GenerationMS: &neg, TotalMS: &huge,
			GapP50MS: &nan, GapP95MS: &neg, GapMaxMS: &inf, OutputTokensEstimated: &est,
		},
		{
			Agent: "claude", Provider: "p", Model: "m2", PName: "claude", PID: 2,
			Endpoint: "/v1/messages", Stream: false, Finished: true, Status: 500,
			StartedAt: time.Now().Add(-time.Minute), Error: "upstream exploded",
		},
	}
	out := m.viewRequests()
	if strings.Contains(out, "NaN") || strings.Contains(out, "Inf") {
		t.Fatalf("requests view exposed bad float:\n%s", out)
	}
	if !strings.Contains(out, "pending") || !strings.Contains(out, "!") {
		t.Fatalf("pending/error markers missing:\n%s", out)
	}
	m.view = ViewRequests
	m.selected = 99 // out of range: must clamp coherently to first row
	m = m.openDetail()
	out = m.viewRequestDetail()
	if !strings.Contains(out, "endpoint=/v1/chat") || !strings.Contains(out, "estimated") || !strings.Contains(out, "pending") {
		t.Fatalf("detail missing estimated/pending/identity fields:\n%s", out)
	}
	if strings.Contains(out, "NaN") || strings.Contains(out, "Inf") {
		t.Fatalf("detail exposed bad float:\n%s", out)
	}
	if !strings.Contains(m.viewRequests(), "> ") {
		t.Fatalf("clamped selection marker missing:\n%s", m.viewRequests())
	}
}

func TestRequestDetailOverlayShowsPayloadsAndScrolls(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	lines := make([]string, 0, 50)
	lines = append(lines, "PROMPT_START")
	for i := 0; i < 45; i++ {
		lines = append(lines, "prompt body line")
	}
	lines = append(lines, "PROMPT_END")
	req := metrics.Record{
		ExchangeID: "ex-42", ConnectionID: "conn-1", StreamID: "1", Protocol: "http/2",
		StartedAt: now.Add(-time.Minute), Finished: true, Provider: "anthropic", Model: "claude",
		Host: "api.anthropic.com", Method: "POST", Endpoint: "/v1/messages",
		PName: "claude", PID: 42, Agent: "claude", Status: 200,
		RequestPayload:  []byte(strings.Join(lines, "\n")),
		ResponsePayload: []byte("RESPONSE_BODY"),
	}
	ds := &fakeSource{requests: []metrics.Record{req}}
	m := NewModel(ds, Options{Since: 24 * time.Hour, Now: func() time.Time { return now }, CapturePayloads: true})
	m.width, m.height = 80, 24
	m = applyLoad(t, m, m.loadCmd())
	m = key(t, m, "3")
	m = key(t, m, "enter")
	if !m.detailOpen || m.showDetail {
		t.Fatalf("enter on Requests detailOpen=%v showDetail=%v", m.detailOpen, m.showDetail)
	}
	out := m.View()
	for _, want := range []string{"PROMPT_START", "api.anthropic.com", "POST", "http/2", "ex-42"} {
		if !strings.Contains(out, want) {
			t.Fatalf("overlay missing %q:\n%s", want, out)
		}
	}
	checkOverlayFrame(t, out, 80, 24)
	m = key(t, m, "end")
	out = m.View()
	if !strings.Contains(out, "PROMPT_END") || !strings.Contains(out, "RESPONSE_BODY") || !strings.Contains(out, "lines ") {
		t.Fatalf("end did not scroll to payload tail:\n%s", out)
	}
	checkOverlayFrame(t, out, 80, 24)
	m = key(t, m, "home")
	out = m.View()
	if !strings.Contains(out, "PROMPT_START") {
		t.Fatalf("home did not return to top:\n%s", out)
	}
	m.selected = 0
	m = key(t, m, "esc")
	if m.detailOpen || m.view != ViewRequests || m.selected != 0 {
		t.Fatalf("esc close state: open=%v view=%v selected=%d", m.detailOpen, m.view, m.selected)
	}
	m = key(t, m, "enter")
	m = key(t, m, "f8")
	if m.detailOpen {
		t.Fatal("f8 did not close overlay")
	}
	m = key(t, m, "enter")
	m = key(t, m, "enter")
	if m.detailOpen {
		t.Fatal("enter did not close overlay")
	}
}

func checkOverlayFrame(t *testing.T, out string, width, height int) {
	t.Helper()
	lines := strings.Split(out, "\n")
	if len(lines) > height {
		t.Fatalf("overlay height %d exceeds %d", len(lines), height)
	}
	for _, line := range lines {
		if w := lipgloss.Width(line); w > width {
			t.Fatalf("overlay line width %d exceeds %d: %q", w, width, line)
		}
	}
}

func TestRequestDetailOverlayPayloadStates(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		capture bool
		record  metrics.Record
		want    []string
		notWant []string
	}{
		{
			name: "disabled", capture: false,
			record: metrics.Record{ExchangeID: "e1", StartedAt: now.Add(-time.Minute), Finished: true, RequestPayload: []byte("SECRET_PAYLOAD")},
			want:   []string{"payload capture disabled"}, notWant: []string{"SECRET_PAYLOAD"},
		},
		{
			name: "truncated", capture: true,
			record: metrics.Record{ExchangeID: "e1", StartedAt: now.Add(-time.Minute), Finished: true, RequestPayload: []byte("abc"), RequestBytes: 100, RequestPayloadTruncated: true},
			want:   []string{"truncated: showing 3 of 100 bytes"},
		},
		{
			name: "evicted", capture: true,
			record: metrics.Record{ExchangeID: "e1", StartedAt: now.Add(-time.Minute), Finished: true, PayloadsEvicted: true},
			want:   []string{"payload evicted from live memory"},
		},
		{
			name: "empty", capture: true,
			record: metrics.Record{ExchangeID: "e1", StartedAt: now.Add(-time.Minute), Finished: true},
			want:   []string{"(empty)"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ds := &fakeSource{requests: []metrics.Record{tc.record}}
			m := NewModel(ds, Options{Since: 24 * time.Hour, Now: func() time.Time { return now }, CapturePayloads: tc.capture})
			m.width, m.height = 80, 24
			m = applyLoad(t, m, m.loadCmd())
			m = key(t, m, "3")
			m = key(t, m, "enter")
			out := m.View()
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Fatalf("overlay missing %q:\n%s", want, out)
				}
			}
			for _, bad := range tc.notWant {
				if strings.Contains(out, bad) {
					t.Fatalf("overlay contains %q:\n%s", bad, out)
				}
			}
		})
	}
}

func TestRequestDetailOverlaySanitizesAndWraps(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	payload := "\x1b[31mRED\x1b[0m\x01\x7f" + strings.Repeat("x", 300)
	ds := &fakeSource{requests: []metrics.Record{{
		ExchangeID: "e1", StartedAt: now.Add(-time.Minute), Finished: true, RequestPayload: []byte(payload),
	}}}
	m := NewModel(ds, Options{Since: 24 * time.Hour, Now: func() time.Time { return now }, CapturePayloads: true})
	m.width, m.height = 80, 24
	m = applyLoad(t, m, m.loadCmd())
	m = key(t, m, "3")
	m = key(t, m, "enter")
	out := m.View()
	if strings.ContainsAny(out, "\x1b\x01\x7f") {
		t.Fatalf("overlay leaked control bytes: %q", out)
	}
	if !strings.Contains(out, "RED") || !strings.Contains(out, "xxxx") {
		t.Fatalf("sanitized payload text missing:\n%s", out)
	}
	checkOverlayFrame(t, out, 80, 24)
	plain := strings.Join(requestDetailLines(m.detailRecord, true, 80), "\n")
	if strings.ContainsAny(plain, "\x1b\x01\x7f") {
		t.Fatalf("plain detail lines leaked control bytes: %q", plain)
	}
}

func TestRequestDetailOverlaySanitizesMetadata(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	r := metrics.Record{
		ExchangeID: "ex\x1b]52;c;ZXZpbA==\x07",
		StartedAt:  now.Add(-time.Minute), Finished: true,
		Model:      "evil\x1b]52;c;ZXZpbA==\x07\x1b[31mRED",
		StopReason: "stop\x1b[0m\x07",
		Host:       "host\x1b[2J",
		Endpoint:   "/v1/chat\x1b[31m",
		PName:      "comm\x1b]0;title\x07",
		Error:      "bad\x1b[31mERR\x01\x7f",
	}
	lines := requestDetailLines(r, false, 1000)
	plain := strings.Join(lines, "\n")
	if strings.ContainsAny(plain, "\x1b\x07\x01\x7f") {
		t.Fatalf("detail metadata leaked control bytes: %q", plain)
	}
	for _, want := range []string{"evil", "RED", "stop", "host", "bad", "ERR"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("sanitized metadata missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "]52;c;") {
		t.Fatalf("OSC sequence content survived metadata sanitization: %q", plain)
	}
}

func TestRequestDetailOverlayCachesWrappedLines(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	payload := strings.Repeat("payload line abcdefghijklmnopqrstuvwxyz\n", 200)
	r := metrics.Record{
		ExchangeID: "e1", StartedAt: now.Add(-time.Minute), Finished: true,
		RequestPayload: []byte(payload),
	}
	ds := &fakeSource{requests: []metrics.Record{r}}
	m := NewModel(ds, Options{Since: 24 * time.Hour, Now: func() time.Time { return now }, CapturePayloads: true})
	m.width, m.height = 80, 24
	m = applyLoad(t, m, m.loadCmd())
	m = key(t, m, "3")
	m = key(t, m, "enter")
	if !m.detailCacheValid || len(m.detailCacheLines) == 0 {
		t.Fatal("detail cache was not populated on open")
	}
	cached := m.detailCacheLines
	m = key(t, m, "down")
	if len(m.detailCacheLines) != len(cached) || &m.detailCacheLines[0] != &cached[0] {
		t.Fatal("scrolling rebuilt wrapped detail lines")
	}
	ds.requests = []metrics.Record{r}
	m = applyLoad(t, m, m.loadCmd())
	if len(m.detailCacheLines) != len(cached) || &m.detailCacheLines[0] != &cached[0] {
		t.Fatal("unchanged live refresh rebuilt wrapped detail lines")
	}
	updated := r
	updated.ResponsePayload = []byte("NEW_RESPONSE")
	ds.requests = []metrics.Record{updated}
	m = applyLoad(t, m, m.loadCmd())
	if !strings.Contains(strings.Join(m.detailCacheLines, "\n"), "NEW_RESPONSE") {
		t.Fatal("updated record did not invalidate detail cache")
	}
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	m = mm.(Model)
	if m.detailCacheWidth != 60 {
		t.Fatalf("resize did not refresh cache width: got %d", m.detailCacheWidth)
	}
	for _, line := range m.detailCacheLines {
		if w := lipgloss.Width(line); w > 60 {
			t.Fatalf("resized cached line width %d exceeds 60: %q", w, line)
		}
	}
}

func TestHelpOverlayKeepsRequestDetailWordingAtMinimumWidth(t *testing.T) {
	m := NewModel(&fakeSource{}, Options{})
	m.width, m.height = 80, 24
	m.help = true
	out := stripANSI(m.helpView())
	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "Enter / F8") {
			line = l
			break
		}
	}
	if line == "" {
		t.Fatalf("help missing Enter / F8 line:\n%s", out)
	}
	for _, want := range []string{"full-screen", "(Requests)", "inline", "pane", "(Traffic)"} {
		if !strings.Contains(line, want) {
			t.Fatalf("Enter / F8 help line missing %q: %q", want, line)
		}
	}
	if strings.Contains(line, "…") {
		t.Fatalf("Enter / F8 help line is clipped at 80 columns: %q", line)
	}
}

func TestHelpOverlayBlocksDetailOpenAndEscClosesHelpFirst(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	ds := &fakeSource{requests: []metrics.Record{{
		ExchangeID: "e1", StartedAt: now.Add(-time.Minute), Finished: true,
	}}}
	m := NewModel(ds, Options{Since: 24 * time.Hour, Now: func() time.Time { return now }})
	m.width, m.height = 80, 24
	m = applyLoad(t, m, m.loadCmd())
	m = key(t, m, "3")
	m = key(t, m, "?")
	if !m.help {
		t.Fatal("help did not open")
	}
	for _, k := range []string{"enter", "f8"} {
		m = key(t, m, k)
		if m.detailOpen || !m.help {
			t.Fatalf("%s while help open: help=%v detailOpen=%v", k, m.help, m.detailOpen)
		}
	}
	m = key(t, m, "esc")
	if m.help || m.detailOpen {
		t.Fatalf("esc with help open: help=%v detailOpen=%v", m.help, m.detailOpen)
	}

	m.detailRecord = m.requests[0]
	m.detailOpen = true
	m.help = true
	m = key(t, m, "esc")
	if m.help || !m.detailOpen {
		t.Fatalf("esc should close visible help before hidden detail: help=%v detailOpen=%v", m.help, m.detailOpen)
	}
	m = key(t, m, "esc")
	if m.detailOpen {
		t.Fatal("second esc did not close detail")
	}
}

func TestRequestDetailOverlayClampsScrollOnResizeAndShorterPayload(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	longPayload := strings.Repeat("long detail line\n", 80)
	r := metrics.Record{
		ExchangeID: "e1", StartedAt: now.Add(-time.Minute), Finished: true,
		RequestPayload: []byte(longPayload),
	}
	ds := &fakeSource{requests: []metrics.Record{r}}
	m := NewModel(ds, Options{Since: 24 * time.Hour, Now: func() time.Time { return now }, CapturePayloads: true})
	m.width, m.height = 80, 24
	m = applyLoad(t, m, m.loadCmd())
	m = key(t, m, "3")
	m = key(t, m, "enter")
	m = key(t, m, "end")
	if m.detailScroll == 0 {
		t.Fatal("end did not scroll long payload")
	}
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 200})
	m = mm.(Model)
	if m.detailScroll != 0 {
		t.Fatalf("resize to taller terminal did not clamp scroll: %d", m.detailScroll)
	}
	m = key(t, m, "esc")
	m.width, m.height = 80, 24
	m = key(t, m, "enter")
	m = key(t, m, "end")
	if m.detailScroll == 0 {
		t.Fatal("end did not scroll before shorter payload update")
	}
	short := r
	short.RequestPayload = []byte("SHORT_BODY")
	ds.requests = []metrics.Record{short}
	m = applyLoad(t, m, m.loadCmd())
	if m.detailScroll != 0 {
		t.Fatalf("shorter payload update did not clamp scroll: %d", m.detailScroll)
	}
	if !strings.Contains(strings.Join(m.detailCacheLines, "\n"), "SHORT_BODY") {
		t.Fatal("detail cache did not update to shorter payload")
	}
}
