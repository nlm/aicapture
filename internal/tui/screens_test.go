package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

func TestHomeShowsEveryRunningAgent(t *testing.T) {
	c := open(t, fixture(), Options{}, 120, 36)
	c.shows("4 agents 109 requests 2 errors", "codex can't be decoded: see Health",
		"claude 2 streaming 61 1.15s", "crush idle 42 0.61s 112 1.7M (62%) 20.6k 2.4%", "opencode 1 waiting 6", "codex active - - - - - - 1.3 MiB traffic only",
		"Where it connects", "github.com git code hosting 2 5.6 MiB", "telemetry.example.net claude telemetry", "15:04:09 claude-opus-5-6 1.10s live")
	c.hides("aider", "gemini")
	c.press("down", "down", "down").shows("codex enter opens the full page", "api.openai.com codex inference 1")
}

func TestAgentPageLeadsToItsRequestsAndTrafficAndBack(t *testing.T) {
	c := open(t, fixture(), Options{}, 120, 36)
	c.press("enter").shows("Agents > claude 4 processes decoded", "61 1 error", "94% cached", "p50 1.15s p95 1.30s", "claude-opus-5-6 60 1.15s", "claude-haiku-5-5 1 0.50s")
	c.press("r").shows("filter: agent:claude", "529 overloaded").hides("crush", "429")
	c.press("esc").shows("Agents > claude")
	c.press("t").shows("filter: agent:claude", "registry.npmjs.org").hides("codex", "opencode")
	c.press("esc", "esc").shows("4 agents").hides("filter:")
}

func TestFilterAndWindowStayOnEveryScreen(t *testing.T) {
	c := open(t, fixture(), Options{}, 120, 36)
	c.press("/").typeText("githux").press("backspace").typeText("b.com").shows("/github.com", "enter keeps it").press("enter", "w")
	c.shows("2 agents", "filter: github.com", "1h live").hides("crush", "opencode")
	for _, key := range []string{"2", "3", "4", "tab"} {
		c.press(key).shows("filter: github.com", "1h live")
	}
	c.press("3").shows("claude 2", "codex 1", "github.com git code hosting").hides("npmjs", "crush")
	c.press("/").typeText("zzz").shows("no connection matches").press("esc").shows("filter: github.com")
	c.press("c").shows("filter: none", "crush")
	c.press("2", "/").typeText("529 claude").press("enter").shows("529 overloaded", "1-1 of 1")
	c.press("esc").shows("filter: none")
	c.press("/").typeText("q").shows("/q").press("esc")
}

func TestTrafficPerMinuteIsTheLastMinute(t *testing.T) {
	now := fixtureNow
	s := live.New(live.Options{Now: func() time.Time { return now }})
	f := live.Flow{FlowID: "f", Agent: "claude", RemoteAddr: "192.0.2.1:443", FirstSeen: now.Add(-2 * time.Hour), LastSeen: now.Add(-2 * time.Hour), BytesOut: 500 << 20}
	s.UpsertFlow(f)
	f.LastSeen, f.BytesIn = now.Add(-10*time.Minute), 20<<20
	s.UpsertFlow(f)
	f.LastSeen, f.BytesIn = now.Add(-30*time.Second), 23<<20
	s.UpsertFlow(f)
	c := open(t, s, Options{}, 120, 36)
	c.shows("claude ended 0 - - - - - 3.0 MiB", "192.0.2.1 claude other 1 23.0 MiB")
	c.press("3").shows("1 connection 23.0 MiB in 15m", "claude 1 0 B 23.0 MiB 30s ago")
	c.press("w", "w").shows("1 connection 523.0 MiB in 24h")
}

func TestAllRequestsCount(t *testing.T) {
	s := live.New(live.Options{Now: func() time.Time { return fixtureNow }})
	for i := range 1500 {
		s.Save(metrics.Record{ExchangeID: fmt.Sprint(i), Agent: "crush", StartedAt: fixtureNow.Add(-time.Duration(i) * 100 * time.Millisecond), Finished: true, Status: 200})
	}
	s.Save(metrics.Record{ExchangeID: "slow", Agent: "crush", StartedAt: fixtureNow.Add(-20 * time.Minute)}) // still running
	s.Save(metrics.Record{ExchangeID: "old", Agent: "crush", StartedAt: fixtureNow.Add(-20 * time.Minute), Finished: true})
	c := open(t, s, Options{}, 120, 36)
	c.shows("1,501 requests", "crush 1 waiting 1,501")
	c.press("2", "end").shows("1,500 finished", "1 live", "-1501 of 1,501", "waiting")
}

func TestRequestsSortAndErrors(t *testing.T) {
	c := open(t, fixture(), Options{}, 120, 36)
	c.press("2").shows("106 finished, newest first 3 live 2 errors 1 incomplete", "codex isn't listed")
	c.press("e").shows("showing errors only", "1-2 of 2").hides("streaming")
	c.press("e", "s").shows("by TTFT")
	first := strings.Fields(strings.Split(c.screen(), "\n")[5])
	if first[4] != "──━━━━━━━━━━━━━━━━━━━━━" && !strings.Contains(strings.Join(first, " "), "2.40s") {
		t.Errorf("the slowest isn't first: %v", first)
	}
	c.press("S")
	if l := strings.Split(c.screen(), "\n")[5]; !strings.Contains(l, "0.50s") {
		t.Errorf("the fastest isn't first: %s", l)
	}
	c.click("Status").shows("by Status")
	if l := strings.Split(c.screen(), "\n")[5]; !strings.Contains(l, "529") {
		t.Errorf("errors aren't first: %s", l)
	}
	c.click("Waiting").shows("by Total")
	c.click("Out").press("end").shows("by Out")
	if l := strings.Split(strings.TrimSpace(c.screen()), "\n"); !strings.Contains(l[len(l)-6], " - ") {
		t.Errorf("requests without tokens aren't last: %s", l[len(l)-6])
	}
}

func TestSelectionStaysWithItsRequest(t *testing.T) {
	s := fixture()
	c := open(t, s, Options{}, 120, 36)
	c.press("2")
	newer := func(id string) {
		s.Save(metrics.Record{ExchangeID: id, Agent: "claude", Model: "new", StartedAt: fixtureNow})
		c.send(dataMsg(load(s)))
	}
	newer("n1")
	if at := c.m.cursors[screenRequests].index; at != 0 {
		t.Errorf("not at the newest, but %d", at)
	}
	c.press("down", "down", "down")
	id := c.m.requests[3].ExchangeID
	newer("n2")
	if at := c.m.cursors[screenRequests].index; c.m.requests[at].ExchangeID != id || at != 4 {
		t.Errorf("selected %d instead of %s", at, id)
	}
}

func TestRequestPage(t *testing.T) {
	c := open(t, fixture(), Options{CapturePayloads: true}, 120, 40)
	c.press("2", "down", "down", "down", "enter")
	c.shows("Requests > 15:03:30 claude claude-opus-5-6 200", "12.4s total", "headers 0.39s first token 1.05s generating 11.3s at 69 tok/s", "gaps: p50 11ms p95 48ms max 610ms",
		"Input 128,204", "from cache 120,512 (94%)", "cache write 100", "new 7,592", "Output 780", "HTTP/2, streaming", "0.5 MiB sent, 41 KiB received", "Stopped tool_use",
		"2 messages before this", "user The retry test is flaky", "assistant The backoff uses the real clock", "tool call: Read file_path: internal/client/retry.go").hides("hello")
	c.press("n").shows("Requests > 15:03:16").press("p").shows("Requests > 15:03:30")
	c.press("v").shows("Raw data", `"content": "hello"`).press("v").shows("Conversation")
	c.press("esc").shows("newest first")

	c = open(t, fixture(), Options{}, 120, 40)
	c.press("2", "enter").shows("payload capture is off", "--capture-payloads", "so far")
}

func TestRequestPageScrollsInASmallTerminal(t *testing.T) {
	c := open(t, fixture(), Options{CapturePayloads: true}, 80, 24)
	c.press("2", "down", "down", "down", "enter").hides("retry.go").press("end").shows("retry.go")
	scroll := c.m.detail.scroll
	c.press("down", "up")
	if c.m.detail.scroll != scroll-1 {
		t.Errorf("scrolled past the end: %d, %d", scroll, c.m.detail.scroll)
	}
	c.press("home").shows("Timing")
}

func TestTrafficTree(t *testing.T) {
	c := open(t, fixture(), Options{}, 120, 40)
	c.press("3").shows("9 connections", "- claude 5", "+ github.com git code hosting 2", "api.openai.com codex inference, not decoded", "By kind of destination", "inference",
		"New in the last 15 minutes", "registry.npmjs.org claude > npm first seen 15:00").hides("140.82.121.4", "api.anthropic.com claude first seen")
	c.press("down", "down", "enter").shows("- github.com", "140.82.121.4:443 pid 48377", "140.82.121.3:443")
	c.press("enter").hides("140.82.121.4")
	c.press("up", "up", "left").shows("+ claude").hides("npmjs.org npm").press("right").shows("npmjs.org npm")
	c.press("g").shows("Destination and agent", "- github.com code hosting 3", "claude git", "codex git")
	c.press("g").shows("Process and destination", "- claude > git 2", "- codex > git 1")
	c.press("g").shows("Agent and destination")
}

func TestHealth(t *testing.T) {
	checked := 0
	c := open(t, fixture(), Options{Recheck: func() { checked++ }}, 120, 45)
	c.press("4").shows("3 of 4 running agents are fully decoded", "capturing since 14:49", "claude 4 processes decoded aicapture probe /usr/bin/claude", "codex 1 process traffic only connections only no safe place",
		"aider not installed", "codex Requests, tokens and TTFT are unavailable.", "crush Lost data once at 14:58:31. 1 of 42 requests is incomplete and left out of averages.",
		"eCapture gotls running /usr/bin/crush 1 time", "aicapture probe running claude, opencode; can't read codex none", "traffic collector running all 4 running agents none",
		"15:02:11 warn codex probe skipped", "14:58:31 warn crush 12 KiB missing", "flow collector started").hides("heartbeat")
	c.press("l").shows("warnings only", "12 KiB missing").hides("flow collector started")
	c.press("r").shows("checking again")
	c.send(tickMsg(fixtureNow))
	c.shows("checking again") // long enough to be read
	if checked != 1 {
		t.Errorf("checked %d times", checked)
	}
	c.press("/").typeText("codex").press("enter").shows("probe skipped").hides("12 KiB")
}

func TestHealthNamesConnectionsThatCannotBeRead(t *testing.T) {
	s := fixture()
	f := flow("late", "claude", "", "api.anthropic.com", "192.0.2.9:443", "inference", "14:50:00", "15:04:00", 100, 100)
	f.InferenceDecoded = false
	s.UpsertFlow(f)
	open(t, s, Options{}, 120, 45).press("4").shows("claude 1 connection to an inference API can't be read")
}

func TestHealthShowsWhatFailed(t *testing.T) {
	s := fixture()
	s.SetEngineStatuses([]live.EngineStatus{{Name: "inference", State: "error", Detail: "not root"}, {Name: "bundled", State: "skipped", Detail: "old kernel"}, {Name: "flow", State: "error", Detail: "no tracing"}})
	open(t, s, Options{}, 120, 50).shows("requests aren't captured: see Health").press("4").shows(
		"requests Not captured: not root", "traffic Not captured: no tracing", "aicapture probe It can't run", "request decoding error not root", "aicapture probe skipped old kernel")
}

func TestModesSayWhatIsMissing(t *testing.T) {
	c := open(t, fixture(), Options{Mode: "traffic"}, 120, 36)
	c.shows("Traffic, MiB/min").hides("Time to first token").press("2").shows("Requests aren't read in traffic mode")
	c = open(t, fixture(), Options{Mode: "inference"}, 120, 36)
	c.shows("Time to first token").hides("Where it connects").press("3").shows("Connections aren't watched in inference mode")
}

func TestPauseFreezesTheDisplay(t *testing.T) {
	s := fixture()
	c := open(t, s, Options{}, 120, 36)
	c.press("p").shows("paused")
	s.Save(metrics.Record{ExchangeID: "new", Agent: "newcomer", StartedAt: fixtureNow})
	if cmd := c.send(tickMsg(fixtureNow)); cmd == nil {
		t.Error("the clock stopped for good")
	}
	c.send(dataMsg(load(s)))
	c.hides("newcomer").press("p")
	c.send(dataMsg(load(s)))
	c.shows("newcomer", "live")
}

func TestMouse(t *testing.T) {
	c := open(t, fixture(), Options{}, 120, 36)
	c.click("crush").shows("crush enter opens the full page").click("crush").shows("Agents > crush").click("esc back").shows("4 agents")
	c.click("Requests ").shows("newest first").click("e errors only").shows("showing errors only").click("Traffic").click("+ github.com").click("+ github.com").shows("- github.com")
	c.click("Agents").click("15:03:12").shows("Agents > 15:03:12").press("esc").shows("4 agents")
	c.click("Requests ").press("e")
	c.send(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if c.m.cursors[screenRequests].index != 3 {
		t.Errorf("at %d", c.m.cursors[screenRequests].index)
	}
}

func TestSelectionIsVisibleWithoutColors(t *testing.T) {
	c := open(t, fixture(), Options{}, 120, 36)
	if !strings.Contains(c.m.View().Content, "38;2") {
		t.Fatal("no colors to begin with")
	}
	c.send(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
	for l := range strings.SplitSeq(c.m.View().Content, "\n") {
		if strings.Contains(l, "38;") || strings.Contains(l, "48;") {
			t.Fatalf("colors: %q", l)
		}
		if strings.HasPrefix(ansi.Strip(l), "claude     2") && !strings.Contains(l, "\x1b[1;7m") && !strings.Contains(l, "\x1b[7;1m") {
			t.Fatalf("not marked: %q", l)
		}
	}
	c.press("2", "down", "down", "down", "enter").shows("░▒")
}

func TestNothingRunning(t *testing.T) {
	s := live.New(live.Options{})
	s.SetProfileStatuses([]live.ProfileStatus{{Name: "claude", Enabled: true}, {Name: "codex", Enabled: true}})
	c := open(t, s, Options{}, 80, 24)
	c.shows("No agent is running.", "claude, codex")
	c.press("2").shows("no requests seen in the last 15m").press("3").shows("no connections seen").press("4").shows("No agent is running")
	open(t, nil, Options{}, 80, 24).press("enter", "s", "2", "enter", "3", "enter", "4", "r", "end")
}

func TestEveryScreenFitsEverySize(t *testing.T) {
	s := withSessions(fixture())
	s.Save(metrics.Record{ExchangeID: "evil", Agent: "x\x1b[2J\nname", Model: strings.Repeat("長い", 50), Error: "a\r\nb\tc", StartedAt: fixtureNow, Finished: true})
	for _, width := range []int{1, 20, 50, 63, 80, 99, 100, 120, 233} {
		for _, height := range []int{1, 5, 12, 17, 24, 31, 32, 50} {
			c := open(t, s, Options{CapturePayloads: true}, width, height)
			for _, keys := range []string{"", "enter", "r", "enter", "v", "esc esc esc 3", "enter down enter", "g", "g", "4", "end", "/", "esc", "esc esc 1 enter s", "down", "enter", "esc ?"} {
				c.press(strings.Fields(keys)...)
				lines := strings.Split(c.m.View().Content, "\n")
				if len(lines) > height {
					t.Fatalf("%dx%d after %q: %d lines", width, height, keys, len(lines))
				}
				for _, l := range lines {
					if w := ansi.StringWidth(l); w > width {
						t.Fatalf("%dx%d after %q: %d wide: %q", width, height, keys, w, ansi.Strip(l))
					}
				}
			}
		}
	}
}

func BenchmarkUpdate(b *testing.B) {
	s := live.New(live.Options{Now: func() time.Time { return fixtureNow }})
	for i := range 5000 {
		at := fixtureNow.Add(-time.Duration(i) * 100 * time.Millisecond)
		s.Save(metrics.Record{ExchangeID: fmt.Sprint(i), Agent: "claude", Model: "m", StartedAt: at, Finished: true, TTFTMS: new(float64(i)), TotalMS: new(9e3), OutputTPS: new(70.0)})
		s.UpsertFlow(live.Flow{FlowID: fmt.Sprint(i), Agent: "claude", Host: fmt.Sprint("h", i%50), FirstSeen: at, LastSeen: at, BytesIn: 100})
	}
	var m tea.Model = NewModel(s, Options{Now: func() time.Time { return fixtureNow }})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 160, Height: 50})
	for b.Loop() {
		m, _ = m.Update(dataMsg(load(s)))
		m.View()
	}
}

func TestAnswerInProgressAtTheStart(t *testing.T) {
	s := live.New(live.Options{Now: func() time.Time { return fixtureNow }})
	s.SetProfileStatuses([]live.ProfileStatus{{Name: "claude", Enabled: true, Installed: true, MatchedPIDs: []int{1}, Coverage: live.Decoded}})
	begin := live.OpEvent{Time: fixtureNow, Level: "info", Probe: "bundled", Code: "answer_unread", Agent: "claude", Message: "an answer isn't recorded"}
	end := begin
	end.Code = "answer_unread_end"
	s.AddOp(end) // its begin is too old to be kept
	s.AddOp(begin)
	s.AddOp(begin)
	s.AddOp(end)
	open(t, s, Options{}, 120, 36).shows("claude answering")
	s.AddOp(end)
	open(t, s, Options{}, 120, 36).shows("claude idle").press("4").shows("info claude an answer isn't recorded").hides("unread end")
}

func TestHealthNamesUnknownEndpoints(t *testing.T) {
	s := fixture()
	for range 2 {
		s.AddOp(live.OpEvent{Time: fixtureNow, Level: "warn", Probe: "pipeline", Code: "unknown_endpoint", Agent: "claude", Count: 1, Message: "api.example.com/v2/chat looks like inference"})
	}
	c := open(t, s, Options{}, 120, 45).press("4").shows("claude Not all requests are recorded: api.example.com/v2/chat looks like inference")
	if n := strings.Count(c.screen(), "Not all requests"); n != 1 {
		t.Errorf("listed %d times", n)
	}
}

func TestTooLongRequestNamesTheFlag(t *testing.T) {
	s := live.New(live.Options{Now: func() time.Time { return fixtureNow }})
	r := finished("long", "claude", "claude-opus-5-6", "15:03:00", 1, 2, 10, 0, 10)
	r.RequestPayload, r.RequestPayloadTruncated = []byte(anthropicRequest[:50]), true
	s.Save(r)
	open(t, s, Options{CapturePayloads: true}, 120, 45).press("2", "enter").shows("--max-request-body")
}

func TestUnreadableRequestSaysWhatIsMissing(t *testing.T) {
	for body, want := range map[string]string{
		"":              "The request's messages aren't shown, because its body couldn't be read.",
		`{"unknown":1}`: "The request's messages aren't shown, because aicapture doesn't know their format (v shows it).",
	} {
		s := live.New(live.Options{Now: func() time.Time { return fixtureNow }})
		r := finished("odd", "claude", "claude-opus-5-6", "15:03:00", 1, 2, 10, 0, 10)
		r.RequestPayload, r.ResponsePayload = []byte(body), []byte(anthropicStream)
		s.Save(r)
		open(t, s, Options{CapturePayloads: true}, 120, 45).press("2", "enter").shows(want, "I'll check how the client is built")
	}
}
