package metrics

import (
	"cmp"
	"encoding/json"
	"strings"
)

// Caller says which part of an agent made a request, as far as the agent
// tells its API.
type Caller struct {
	SessionID    string // the conversation with the user
	SubagentID   string // empty if the session itself asked
	ParentID     string // the subagent that started this one, if one did
	SubagentType string // what the agent calls this kind of subagent
}

// maxParents limits how many subagents are remembered to find the session of
// those that they start.
const maxParents = 10000

// identifier accepts what can be an id or a name, as it is shown and exported.
func identifier(s string) string {
	if len(s) > 128 || strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.:@$/", r))
	}) {
		return ""
	}
	return s
}

// callerFromHeaders reads the few headers that name sessions. All others are
// ignored.
func (x *Extractor) callerFromHeaders(h map[string][]string) Caller {
	get := func(name string) string { return identifier(headerValue(h, name)) }
	if session := get("X-Claude-Code-Session-Id"); session != "" {
		c := Caller{SessionID: session, SubagentID: get("X-Claude-Code-Agent-Id")}
		if c.SubagentID != "" {
			c.ParentID, c.SubagentType = get("X-Claude-Code-Parent-Agent-Id"), get("X-Claude-Code-Agent-Type")
		}
		return c
	}
	if thread := get("Thread-Id"); thread != "" {
		return x.subagent(thread, get("X-Codex-Parent-Thread-Id"), get("Session-Id"), get("X-Openai-Subagent"))
	}
	self := cmp.Or(get("X-Opencode-Session-Id"), get("X-Session-Affinity"), get("X-Session-Id"))
	return x.subagent(self, cmp.Or(get("X-Opencode-Parent-Session-Id"), get("X-Parent-Session-Id")), "", "")
}

// callerFromBody is for Codex. Over a WebSocket, the headers are only sent
// once, but every request has this.
func (x *Extractor) callerFromBody(clientMetadata any) (Caller, bool) {
	fields, _ := clientMetadata.(map[string]any)
	get := func(name string) string {
		s, _ := fields[name].(string)
		return identifier(s)
	}
	thread := get("thread_id")
	if thread == "" {
		return Caller{}, false
	}
	return x.subagent(thread, get("x-codex-parent-thread-id"), get("session_id"), get("x-openai-subagent")), true
}

// subagent is for agents whose subagents have sessions of their own. The
// session that they all belong to can be empty if the agent doesn't tell.
func (x *Extractor) subagent(self, parent, session, kind string) Caller {
	if self == "" || parent == self {
		parent = ""
	}
	if session == "" || session == self {
		session = self
		if parent != "" {
			session = cmp.Or(x.roots[parent], parent)
		}
	}
	if session == self {
		return Caller{SessionID: self}
	}
	if len(x.roots) >= maxParents {
		clear(x.roots)
	}
	x.roots[self] = session
	if parent == session {
		parent = ""
	}
	return Caller{SessionID: session, SubagentID: self, ParentID: parent, SubagentType: kind}
}

// jsonObject returns nil if body isn't a whole one.
func jsonObject(body []byte) map[string]any {
	var obj map[string]any
	if len(body) == 0 || json.Unmarshal(body, &obj) != nil {
		return nil
	}
	return obj
}
