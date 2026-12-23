package tui

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nlm/aicapture/internal/metrics"
)

// filter holds words that must all match. agent:NAME matches exactly.
type filter struct {
	name  string
	words []string
}

const agentPrefix = "agent:"

func parseFilter(text string) (f filter) {
	for word := range strings.FieldsSeq(strings.ToLower(text)) {
		if name, ok := strings.CutPrefix(word, agentPrefix); ok {
			f.name = name
		} else {
			f.words = append(f.words, word)
		}
	}
	return f
}

func (f filter) agent(name string) bool { return f.match(name, name) }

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
	if len(f.words) == 0 {
		return f.match(c.Agent)
	}
	fields := append([]string{c.Agent, c.by, c.Comm, c.host, c.RemoteAddr, c.Protocol, c.Destination, strings.ReplaceAll(c.Destination, "_", " ")}, c.DNSNames...)
	return f.match(c.Agent, fields...)
}
