package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

var fixtureNow = time.Date(2026, 12, 22, 15, 4, 12, 0, time.Local)

func clock(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04:05", "2026-12-22 "+s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func finished(id, agent, model, at string, ttft, total float64, in, cached, out int64) metrics.Record {
	start := clock(at)
	return metrics.Record{ExchangeID: id, Agent: agent, Model: model, Provider: "p", Host: "api.example.com", Endpoint: "/v1/messages", Protocol: "h2", PName: agent, PID: 48213,
		StartedAt: start, RequestSentAt: start, FirstTokenAt: start.Add(time.Duration(ttft * 1e9)), Finished: true, Stream: true, Status: 200,
		HeadersMS: new(ttft * 370), TTFTMS: new(ttft * 1000), GenerationMS: new((total - ttft) * 1000), TotalMS: new(total * 1000), OutputTPS: new(float64(out) / (total - ttft)),
		InputTokens: new(in), CacheReadTokens: new(cached), CacheWriteTokens: new(int64(100)), OutputTokens: new(out), GapP50MS: new(11.0), GapP95MS: new(48.0), GapMaxMS: new(610.0),
		RequestBytes: 512 << 10, ResponseBytes: 41 << 10, StopReason: "tool_use"}
}

func refused(id, agent, model, at string, status int, total float64) metrics.Record {
	start := clock(at)
	return metrics.Record{ExchangeID: id, Agent: agent, Model: model, StartedAt: start, RequestSentAt: start, Finished: true, Status: status, Error: "refused", TotalMS: new(total * 1000)}
}

func flow(id, agent, child, host, addr, label string, first, last string, out, in int64) live.Flow {
	f := live.Flow{FlowID: id, Agent: agent, PID: 48377, Comm: agent, ChildProcess: child, Protocol: "tcp", Host: host, RemoteAddr: addr, Destination: label, Classification: live.ClassOther,
		FirstSeen: clock(first), LastSeen: clock(last), BytesOut: out, BytesIn: in}
	if label == "inference" {
		f.Classification = live.ClassInference
		f.InferenceDecoded = agent != "codex"
	}
	return f
}

const (
	anthropicRequest = `{"model":"claude-opus-5-6","system":"You are...","messages":[
		{"role":"user","content":"hello"},{"role":"assistant","content":[{"type":"text","text":"Hi!"}]},
		{"role":"user","content":[{"type":"text","text":"The retry test is flaky on CI. Can you find out why?"}]}]}`
	anthropicStream = `event: message_start
data: {"type":"message_start","message":{"role":"assistant","content":[]}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"The backoff uses the real clock, so the test races the timer.\n"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"I'll check how the client is built before changing it."}}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","name":"Read","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"file_path\": \"internal/cli"}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"ent/retry.go\"}"}}

data: {"type":"message_stop"}
`
)

// fixture is close to what the mockups show.
func fixture() *live.Store {
	s := live.New(live.Options{Now: func() time.Time { return fixtureNow }})
	start := fixtureNow.Add(-14 * time.Minute)
	for i := range 58 {
		at := start.Add(time.Duration(i) * 14 * time.Second).Format("15:04:05")
		ttft := 1.0 + float64(i%7)/20
		if i == 24 {
			ttft = 2.4
		}
		r := finished(fmt.Sprintf("c%d", i), "claude", "claude-opus-5-6", at, ttft, 12.4, 128204, 120512, int64(700+i%5*40))
		r.RequestPayload, r.ResponsePayload = []byte(anthropicRequest), []byte(anthropicStream)
		s.Save(r)
	}
	for i := range 40 {
		s.Save(finished(fmt.Sprintf("q%d", i), "crush", "qwen3-coder", start.Add(time.Duration(i)*20*time.Second).Format("15:04:05"), 0.61, 5.2, 42000, 26000, 514))
	}
	s.Save(refused("q-429", "crush", "qwen3-coder", "15:02:57", 429, 0.21))
	s.Save(refused("c-529", "claude", "claude-opus-5-6", "15:01:33", 529, 1.9))
	lost := finished("q-lost", "crush", "qwen3-coder", "14:58:31", 0.6, 3.7, 0, 0, 0)
	lost.CaptureError, lost.TotalMS, lost.OutputTPS, lost.InputTokens, lost.CacheReadTokens, lost.OutputTokens = "12288 bytes missing from capture", nil, nil, nil, nil, nil
	s.Save(lost)
	for id, r := range map[string]metrics.Record{
		"live1": {Agent: "claude", Model: "claude-opus-5-6", StartedAt: clock("15:04:09"), FirstTokenAt: clock("15:04:10"), TTFTMS: new(1100.0)},
		"live2": {Agent: "claude", Model: "claude-haiku-5-5", StartedAt: clock("15:04:05"), FirstTokenAt: clock("15:04:06"), TTFTMS: new(500.0)},
		"live3": {Agent: "opencode", Model: "glm-5.2", StartedAt: clock("15:03:58")},
	} {
		r.ExchangeID, r.RequestSentAt = id, r.StartedAt
		s.Save(r)
	}
	for i := range 5 {
		s.Save(finished(fmt.Sprintf("o%d", i), "opencode", "glm-5.2", start.Add(time.Duration(i)*2*time.Minute).Format("15:04:05"), 1.31, 9.8, 51000, 36000, 543))
	}

	const mib = 1 << 20
	for _, f := range []live.Flow{
		flow("a1", "claude", "", "api.anthropic.com", "160.79.104.10:443", "inference", "14:49:20", "15:04:11", 36*mib, 3*mib/2),
		flow("g1", "claude", "git-remote-http", "github.com", "140.82.121.4:443", "code_hosting", "15:02:00", "15:03:00", 52000, 3*mib),
		flow("g2", "claude", "git", "github.com", "140.82.121.3:443", "code_hosting", "14:57:00", "14:58:00", 52000, 5*mib/2),
		flow("n1", "claude", "npm", "registry.npmjs.org", "104.16.1.34:443", "packages", "15:00:01", "15:00:12", 100000, 4*mib),
		flow("t1", "claude", "", "telemetry.example.net", "34.1.1.1:443", "telemetry", "14:52:00", "15:03:52", 200000, 900),
		flow("x1", "codex", "", "api.openai.com", "172.64.1.1:443", "inference", "14:49:30", "15:04:10", 14*mib, 3*mib),
		flow("x2", "codex", "git", "github.com", "140.82.121.4:443", "code_hosting", "14:55:00", "14:55:12", 100000, mib/2),
		flow("o1", "opencode", "", "api.z.ai", "8.8.4.4:443", "inference", "14:49:40", "15:04:09", 5*mib, mib),
		flow("q1", "crush", "", "api.scaleway.ai", "51.15.1.1:443", "inference", "14:49:40", "15:03:22", 2*mib, mib),
	} {
		// The bytes come in steps over the connection's lifetime.
		out, in, first, last := f.BytesOut, f.BytesIn, f.FirstSeen, f.LastSeen
		for i := range int64(40) {
			f.BytesOut, f.BytesIn = out*(i+1)/40, in*(i+1)/40
			f.LastSeen = first.Add(last.Sub(first) * time.Duration(i+1) / 40)
			s.UpsertFlow(f)
		}
	}
	for _, op := range []live.OpEvent{
		{Time: clock("14:49:02"), Level: "info", Probe: "flow", Code: "collector_started", Message: "flow collector started"},
		{Time: clock("14:49:02"), Level: "info", Probe: "bundled:claude", Code: "probe_started", Message: "/usr/bin/claude"},
		{Time: clock("14:49:03"), Level: "info", Probe: "gotls:/usr/bin/crush", Code: "probe_started", Message: "/usr/bin/crush"},
		{Time: clock("14:58:31"), Level: "warn", Probe: "pipeline", Code: "data_lost", Message: "12288 bytes missing from captured traffic", Count: 1, Bytes: 12288, Agent: "crush"},
		{Time: clock("15:02:11"), Level: "warn", Probe: "bundled:codex", Code: "probe_skipped", Message: "no safe place to attach"},
		{Time: clock("15:04:10"), Level: "info", Probe: "watch", Code: "heartbeat"},
	} {
		s.AddOp(op)
	}
	s.SetProfileStatuses([]live.ProfileStatus{
		{Name: "aider", Enabled: true},
		{Name: "claude", Enabled: true, Installed: true, MatchedPIDs: []int{1, 2, 3, 4}, Coverage: live.Decoded, How: "aicapture probe", Why: "/usr/bin/claude"},
		{Name: "codex", Enabled: true, Installed: true, MatchedPIDs: []int{5}, Coverage: live.TrafficOnly, How: "connections only", Why: "no safe place to attach"},
		{Name: "crush", Enabled: true, Installed: true, MatchedPIDs: []int{6, 7}, Coverage: live.Decoded, How: "eCapture, Go TLS", Why: "/usr/bin/crush"},
		{Name: "gemini", Enabled: true},
		{Name: "opencode", Enabled: true, Installed: true, MatchedPIDs: []int{8}, Coverage: live.Decoded, How: "aicapture probe", Why: "/usr/bin/opencode"},
	})
	s.SetEngineStatuses([]live.EngineStatus{
		{Name: "tls", State: "running"}, {Name: "gotls:/usr/bin/crush", State: "running"},
		{Name: "bundled:claude", State: "running"}, {Name: "bundled:codex", State: "skipped", Detail: "traffic only"}, {Name: "bundled:opencode", State: "running"},
		{Name: "flow", State: "ok"},
	})
	return s
}

// tester drives a model like Bubble Tea does.
type tester struct {
	*testing.T
	m Model
}

func open(t *testing.T, ds DataSource, opts Options, width, height int) *tester {
	t.Helper()
	now := fixtureNow
	if opts.Now == nil {
		opts.Now = func() time.Time { return now }
	}
	m := NewModel(ds, opts)
	m.started = fixtureNow.Add(-15 * time.Minute)
	c := &tester{t, m}
	c.send(tea.WindowSizeMsg{Width: width, Height: height})
	c.send(dataMsg(load(ds)))
	return c
}

func (c *tester) send(msg tea.Msg) tea.Cmd {
	next, cmd := c.m.Update(msg)
	c.m = next.(Model)
	return cmd
}

var specialKeys = map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight,
	"backspace": tea.KeyBackspace, "home": tea.KeyHome, "end": tea.KeyEnd, "pgdown": tea.KeyPgDown, "pgup": tea.KeyPgUp, "space": tea.KeySpace, "f7": tea.KeyF7}

func (c *tester) press(keys ...string) *tester {
	c.Helper()
	for _, k := range keys {
		msg := tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
		if code, ok := specialKeys[k]; ok {
			msg = tea.KeyPressMsg{Code: code}
			if k == "space" {
				msg.Text = " "
			}
		}
		c.send(msg)
	}
	return c
}

func (c *tester) typeText(s string) *tester {
	for _, r := range s {
		c.press(string(r))
	}
	return c
}

// click hits the first place where the text shows.
func (c *tester) click(text string) *tester {
	c.Helper()
	for y, l := range strings.Split(c.screen(), "\n") {
		if before, _, ok := strings.Cut(l, text); ok {
			c.send(tea.MouseClickMsg{X: ansi.StringWidth(before), Y: y, Button: tea.MouseLeft})
			return c
		}
	}
	c.Fatalf("%q isn't on the screen:\n%s", text, c.screen())
	return c
}

func (c *tester) screen() string { return ansi.Strip(c.m.View().Content) }

func (c *tester) shows(want ...string) *tester {
	c.Helper()
	got := strings.Join(strings.Fields(c.screen()), " ")
	for _, w := range want {
		if !strings.Contains(got, w) {
			c.Errorf("%q isn't shown:\n%s", w, c.screen())
		}
	}
	return c
}

func (c *tester) hides(not ...string) *tester {
	c.Helper()
	got := strings.Join(strings.Fields(c.screen()), " ")
	for _, w := range not {
		if strings.Contains(got, w) {
			c.Errorf("%q is shown:\n%s", w, c.screen())
		}
	}
	return c
}
