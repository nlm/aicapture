package metrics

import (
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/httpstream"
)

type headers map[string]string

// ask runs one request through x, and returns who made it.
func ask(t *testing.T, x *Extractor, id string, h headers, body string) Caller {
	t.Helper()
	at := time.Unix(1700000000, 0)
	start := reqHeaders(at, "POST", "/v1/responses", "api.example.com")
	for k, v := range h {
		start.Request.Headers[k] = []string{v}
	}
	var got []Record
	for _, ev := range []httpstream.Event{start, reqBody(at, body), reqBodyComplete(at), respHeaders(at, 200, "application/json"), respBodyComplete(at)} {
		ev.ExchangeID = id
		got = append(got, x.Handle(ev)...)
	}
	if len(got) != 2 {
		t.Fatalf("got %d records, want the running and the finished one", len(got))
	}
	if got[0].Caller != got[1].Caller {
		t.Errorf("the caller changed from %+v to %+v", got[0].Caller, got[1].Caller)
	}
	return got[1].Caller
}

func TestCallerOfEachAgent(t *testing.T) {
	const body = `{"model":"m"}`
	for name, c := range map[string]struct {
		headers headers
		body    string
		want    Caller
	}{
		"nothing known": {nil, body, Caller{}},
		"claude":        {headers{"X-Claude-Code-Session-Id": "s1"}, body, Caller{SessionID: "s1"}},
		"claude subagent": {headers{"X-Claude-Code-Session-Id": "s1", "X-Claude-Code-Agent-Id": "a1", "X-Claude-Code-Agent-Type": "Explore"}, body,
			Caller{SessionID: "s1", SubagentID: "a1", SubagentType: "Explore"}},
		"claude nested subagent": {headers{"x-claude-code-session-id": "s1", "x-claude-code-agent-id": "a2", "x-claude-code-parent-agent-id": "a1"}, body,
			Caller{SessionID: "s1", SubagentID: "a2", ParentID: "a1"}},
		"codex": {headers{"session-id": "t1", "thread-id": "t1"}, body, Caller{SessionID: "t1"}},
		"codex subagent, http": {headers{"session-id": "t1", "thread-id": "t2", "x-codex-parent-thread-id": "t1", "x-openai-subagent": "collab_spawn"}, body,
			Caller{SessionID: "t1", SubagentID: "t2", SubagentType: "collab_spawn"}},
		// The headers of a WebSocket are from when it was opened.
		"codex subagent, websocket": {headers{"session-id": "t1", "thread-id": "t1"},
			`{"model":"m","client_metadata":{"session_id":"t1","thread_id":"t3","x-codex-parent-thread-id":"t2","x-openai-subagent":"review"}}`,
			Caller{SessionID: "t1", SubagentID: "t3", ParentID: "t2", SubagentType: "review"}},
		"codex compacting the main thread": {headers{"session-id": "t1", "thread-id": "t1", "x-openai-subagent": "compact"}, body, Caller{SessionID: "t1"}},
		"opencode":                         {headers{"x-opencode-session-id": "ses_1", "x-session-affinity": "other"}, body, Caller{SessionID: "ses_1"}},
		"opencode subagent": {headers{"x-opencode-session-id": "ses_2", "x-opencode-parent-session-id": "ses_1"}, body,
			Caller{SessionID: "ses_1", SubagentID: "ses_2"}},
		"older opencode":  {headers{"x-session-affinity": "ses_2", "x-parent-session-id": "ses_1"}, body, Caller{SessionID: "ses_1", SubagentID: "ses_2"}},
		"crush":           {headers{"x-session-id": "9f3c", "x-session-affinity": "9f3c"}, body, Caller{SessionID: "9f3c"}},
		"not an id":       {headers{"x-session-id": "a b\x1b[2J"}, body, Caller{}},
		"too long for id": {headers{"x-session-id": strings.Repeat("a", 200)}, body, Caller{}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ask(t, NewExtractor(baseOptions()), "e1", c.headers, c.body); got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// OpenCode only names the direct parent, which can be a subagent itself.
func TestNestedSubagentsBelongToTheFirstSession(t *testing.T) {
	x := NewExtractor(baseOptions())
	const body = `{"model":"m"}`
	ask(t, x, "e1", headers{"x-opencode-session-id": "ses_2", "x-opencode-parent-session-id": "ses_1"}, body)
	got := ask(t, x, "e2", headers{"x-opencode-session-id": "ses_3", "x-opencode-parent-session-id": "ses_2"}, body)
	if want := (Caller{SessionID: "ses_1", SubagentID: "ses_3", ParentID: "ses_2"}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	for i := range 3 * maxParents {
		x.subagent("child"+strings.Repeat("x", i%50)+string(rune('0'+i%10)), "p", "", "")
	}
	if len(x.roots) > maxParents {
		t.Errorf("remembers %d subagents, want at most %d", len(x.roots), maxParents)
	}
}
