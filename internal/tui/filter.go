package tui

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nlm/aicapture/internal/metrics"
)

// filter holds words that must all match. agent:NAME, session:ID and
// subagent:ID match exactly.
type filter struct {
	name, session, subagent string
	words                   []string
}

const (
	agentPrefix    = "agent:"
	sessionPrefix  = "session:"
	subagentPrefix = "subagent:"
	noSession      = "none"
)

func parseFilter(text string) (f filter) {
	for word := range strings.FieldsSeq(strings.ToLower(text)) {
		if name, ok := strings.CutPrefix(word, agentPrefix); ok {
			f.name = name
		} else if id, ok := strings.CutPrefix(word, sessionPrefix); ok {
			f.session = id
		} else if id, ok := strings.CutPrefix(word, subagentPrefix); ok {
			f.subagent = id
		} else {
			f.words = append(f.words, word)
		}
	}
	return f
}

func (f filter) agent(name string) bool { return !f.oneSession() && f.match(name, name) }

// oneSession filters leave out what isn't known to belong to a session.
func (f filter) oneSession() bool { return f.session != "" || f.subagent != "" }

func (f filter) match(agent string, fields ...string) bool {
	if f.name != "" && !strings.EqualFold(agent, f.name) {
		return false
	}
	for _, word := range f.words {
		if !slices.ContainsFunc(fields, func(field string) bool { return strings.Contains(strings.ToLower(field), word) }) {
			return false
		}
	}
	return true
}

func (f filter) request(r metrics.Record) bool {
	if f.session != "" && !strings.EqualFold(cmp.Or(r.SessionID, noSession), f.session) || f.subagent != "" && !strings.EqualFold(r.SubagentID, f.subagent) {
		return false
	}
	if len(f.words) == 0 {
		return f.match(r.Agent)
	}
	status := ""
	if r.Status > 0 {
		status = strconv.Itoa(r.Status) + " " + http.StatusText(r.Status)
	}
	return f.match(r.Agent, r.Agent, r.Provider, r.Model, r.Host, r.Endpoint, r.PName, r.Error, r.CaptureError, r.StopReason, status)
}

func (f filter) connection(c connection) bool {
	if f.oneSession() {
		return false
	}
	if len(f.words) == 0 {
		return f.match(c.Agent)
	}
	fields := append([]string{c.Agent, c.by, c.Comm, c.host, c.RemoteAddr, c.Protocol, c.Destination, strings.ReplaceAll(c.Destination, "_", " ")}, c.DNSNames...)
	return f.match(c.Agent, fields...)
}
