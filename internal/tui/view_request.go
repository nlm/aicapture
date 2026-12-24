package tui

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/nlm/aicapture/internal/metrics"
)

// detail is the open request. Its messages are kept, because reading and
// wrapping them takes a while.
type detail struct {
	record metrics.Record
	found  bool
	raw    bool
	scroll int

	lines   []line
	madeFor detailKey
}

type detailKey struct {
	id                string
	request, response int
	width             int
	raw, evicted      bool
}

func (m Model) updateDetail() Model {
	if m.request == "" {
		m.detail = detail{raw: m.detail.raw}
		return m
	}
	if m.detail.record.ExchangeID != m.request {
		m.detail.found = false
	}
	if i := slices.IndexFunc(m.snap.requests, func(r metrics.Record) bool { return r.ExchangeID == m.request }); i >= 0 {
		m.detail.record, m.detail.found = m.snap.requests[i], true
	}
	if !m.detail.found {
		m.detail.lines = nil
		m.detail.madeFor = detailKey{}
		return m
	}
	r := m.detail.record
	key := detailKey{r.ExchangeID, len(r.RequestPayload), len(r.ResponsePayload), m.width, m.detail.raw, r.PayloadsEvicted}
	if key != m.detail.madeFor {
		m.detail.madeFor = key
		m.detail.lines = m.messageLines(r, m.width)
	}
	return m
}

func wrap(text string, width int) []string {
	return strings.Split(ansi.Wrap(text, max(10, width), ""), "\n")
}

// longText is text that keeps its line breaks.
func longText(text string, width, limit int) (out []line) {
	text = strings.TrimRight(strings.NewReplacer("\r\n", "\n", "\t", "    ").Replace(text), "\n ")
	for part := range strings.SplitSeq(text, "\n") {
		for _, l := range wrap(clean(part), width-2) {
			if len(out) == limit {
				return append(out, dim("  ... (v shows everything)"))
			}
			out = append(out, line{gap(2), sp(l, inkText)})
		}
	}
	return out
}

func (m Model) messageLines(r metrics.Record, width int) (out []line) {
	switch {
	case !m.opts.CapturePayloads:
		return []line{dim("Start aicapture tui with --capture-payloads to see messages and tool calls here."), dim("They stay in memory, and are never written or exported.")}
	case r.PayloadsEvicted:
		return []line{dim("The messages of this request were dropped to limit the memory used.")}
	case m.detail.raw:
		for _, part := range []struct {
			title string
			data  []byte
			cut   bool
		}{{"request", r.RequestPayload, r.RequestPayloadTruncated}, {"response", r.ResponsePayload, r.ResponsePayloadTruncated}} {
			title := line{{text: part.title, ink: inkBlue, bold: true}}
			if part.cut {
				title = append(title, sp(fmt.Sprintf("   only the first %s are kept", formatBytes(int64(len(part.data)))), inkOrange))
			}
			out = append(out, title)
			text := string(part.data)
			var pretty bytes.Buffer
			if json.Indent(&pretty, bytes.TrimSpace(part.data), "", "  ") == nil {
				text = pretty.String()
			}
			if strings.TrimSpace(text) == "" {
				text = "(empty)"
			}
			out = append(append(out, longText(text, width, math.MaxInt)...), nil)
		}
		return out
	}
	if len(r.RequestPayload) == 0 && len(r.ResponsePayload) == 0 {
		return []line{dim("No messages were captured.")}
	}
	messages, earlier, ok := readRequest(r.RequestPayload)
	switch {
	case !ok && r.RequestPayloadTruncated:
		out = append(out, dim("The request is too long to keep whole, so its messages aren't shown (--max-request-body raises the limit)."), nil)
	case !ok && len(r.RequestPayload) == 0:
		out = append(out, dim("The request's messages aren't shown, because its body couldn't be read."), nil)
	case !ok:
		out = append(out, dim("The request's messages aren't shown, because aicapture doesn't know their format (v shows it)."), nil)
	case earlier > 0:
		out = append(out, dim(fmt.Sprintf("%s before this (v shows them)", count(earlier, "message"))), nil)
	}
	for _, msg := range append(messages, readResponse(r.ResponsePayload)...) {
		title, limit := span{text: clean(msg.role), bold: true}, 200
		switch msg.role {
		case "user":
			title.ink = inkOrange
		case "assistant":
			title.ink = inkBlue
		case "thinking", "tool result":
			title.ink, limit = inkDim, 20
		}
		if msg.name != "" {
			title.text += ": " + clean(msg.name)
		}
		out = append(append(append(out, line{title}), longText(msg.text, width, limit)...), nil)
	}
	return out
}

// timing draws how long the parts of a request took.
func (m Model) timing(f *frame, r metrics.Record) {
	total := totalMS(r, m.now)
	first, headers := value(r.TTFTMS), value(r.HeadersMS)
	right := dim("unknown")
	if !math.IsNaN(total) {
		right = dim(formatMS(total) + " total")
		if !r.Finished {
			right = in(inkBlue, formatMS(total)+" so far")
		}
	}
	f.heading("Timing", right)
	if math.IsNaN(total) || total <= 0 {
		f.add(join(phase(headers, inkDim, "headers"), phase(first, inkOrange, "first token")))
		return
	}
	type segment struct {
		ms   float64
		ink  ink
		fill string // tells them apart without colors
	}
	parts := []segment{}
	labels := []line{}
	done := 0.0
	if !math.IsNaN(headers) {
		parts = append(parts, segment{headers, inkWait, "░"})
		labels = append(labels, phase(headers, inkDim, "headers"))
		done = headers
	}
	rest := segment{0, inkBlue, "█"}
	what := "receiving "
	if !math.IsNaN(first) {
		parts = append(parts, segment{first - done, inkOrange, "▒"})
		labels = append(labels, phase(first, inkOrange, "first token"))
		done, what = first, "generating "
	} else if !r.Finished {
		what, rest = "waiting ", segment{0, inkWait, "░"}
	}
	rest.ms = max(0, total-done)
	parts = append(parts, rest)
	last := in(rest.ink, what+formatMS(rest.ms))
	if tps := value(r.OutputTPS); !math.IsNaN(tps) {
		last = in(rest.ink, what+formatMS(rest.ms)+" at "+speed(tps).plain()+" tok/s")
	}
	labels = append(labels, last)

	var bar line
	left := f.width
	for i, p := range parts {
		w := max(1, int(math.Round(p.ms/total*float64(f.width))))
		if i == len(parts)-1 {
			w = left
		}
		w = min(w, left-(len(parts)-1-i))
		fill := "█"
		if m.noColor {
			fill = p.fill
		}
		bar = append(bar, span{text: strings.Repeat(fill, max(0, w)), ink: p.ink})
		left -= w
	}
	f.add(bar)
	var gaps line
	if r.GapP50MS != nil && r.GapP95MS != nil && r.GapMaxMS != nil {
		ms := func(p *float64) string {
			if *p >= 1000 {
				return formatMS(*p)
			}
			return strconv.FormatFloat(*p, 'f', 0, 64) + "ms"
		}
		gaps = dim("gaps: p50 " + ms(r.GapP50MS) + "  p95 " + ms(r.GapP95MS) + "  max " + ms(r.GapMaxMS))
	}
	if all := join(labels...); all.width()+gaps.width()+2 > f.width {
		f.add(all)
		if gaps != nil {
			f.add(gaps)
		}
	} else {
		f.sides(all, gaps)
	}
}

func phase(ms float64, c ink, name string) line {
	if math.IsNaN(ms) {
		return nil
	}
	return in(c, name+" "+formatMS(ms))
}

func field(name string, v line) line {
	return append(line{sp(fmt.Sprintf("%-14s", name), inkDim)}, v...)
}

func tokenFrame(r metrics.Record, width int) *frame {
	f := newFrame(width, 8)
	f.heading("Tokens", nil)
	number := func(p *int64) line {
		if p == nil {
			return dim(none)
		}
		return txt(formatNumber(*p))
	}
	f.add(field("Input", number(r.InputTokens)))
	if r.InputTokens != nil && (r.CacheReadTokens != nil || r.CacheWriteTokens != nil) {
		var read, written int64
		if r.CacheReadTokens != nil {
			read = *r.CacheReadTokens
		}
		if r.CacheWriteTokens != nil {
			written = *r.CacheWriteTokens
		}
		var u usage
		u.add(r)
		f.add(field("  from cache", in(inkBlue, formatNumber(read)+u.cachedShare("  (", ")"))))
		f.add(field("  cache write", txt(formatNumber(written))))
		f.add(field("  new", txt(formatNumber(max(0, *r.InputTokens-read-written)))))
	}
	n, estimated := outputTokens(r)
	f.add(field("Output", known(n >= 0, tilde(estimated)+formatNumber(n))))
	return f
}

func requestFrame(r metrics.Record, width int) *frame {
	f := newFrame(width, 11)
	f.heading("Request", nil)
	f.add(field("Endpoint", txt(cmp.Or(r.Host, "unknown host")+r.Endpoint)))
	protocol := map[string]string{"h2": "HTTP/2", "http/1.1": "HTTP/1.1"}[r.Protocol]
	protocol = cmp.Or(protocol, r.Protocol, "unknown")
	if r.Stream {
		protocol += ", streaming"
	}
	f.add(field("Protocol", txt(protocol)))
	f.add(field("Process", txt(fmt.Sprintf("%s, pid %d", cmp.Or(r.PName, "unknown"), r.PID))))
	if r.SessionID != "" {
		f.add(field("Session", txt(r.SessionID)))
	}
	if r.SubagentID != "" {
		f.add(field("Subagent", txt(subagentName(r.Caller))))
	}
	size := formatBytes(r.RequestBytes) + " sent"
	if r.Finished {
		size += ", " + formatBytes(r.ResponseBytes) + " received"
	}
	f.add(field("Size", txt(size)))
	if r.StopReason != "" {
		f.add(field("Stopped", txt(r.StopReason)))
	}
	if r.Error != "" && !incomplete(r) {
		f.add(field("Error", in(inkRed, r.Error)))
	}
	if r.CaptureError != "" {
		f.add(field("Missed", in(inkOrange, r.CaptureError)))
	}
	return f
}

func (m Model) drawRequest(f *frame) (scroll int, note line) {
	r := m.detail.record
	from := "Requests"
	if m.screen == screenAgents {
		from = "Agents"
	}
	if !m.detail.found {
		m.crumbs(f, from, dim("this request is gone"))
		return 0, nil
	}
	m.crumbs(f, from, join(line{bold(formatClock(r.StartedAt))}, line{bold(cmp.Or(r.Agent, unattributed))}, line{bold(cmp.Or(r.Model, "unknown model"))}, statusText(r)))
	page := newFrame(f.width, len(m.detail.lines)+40)
	space := 0
	if m.roomy() {
		space = 1
	}
	page.blank(space)
	m.timing(page, r)
	page.blank(1)
	if f.width >= 90 {
		half := (f.width - 4) / 2
		page.beside(4, tokenFrame(r, half), requestFrame(r, f.width-4-half))
	} else {
		page.below(tokenFrame(r, f.width))
		page.blank(space)
		page.below(requestFrame(r, f.width))
	}
	page.blank(1)
	title, right := "Conversation", dim("payload capture is off")
	if m.detail.raw {
		title = "Raw data"
	}
	if m.opts.CapturePayloads {
		right = dim("payload capture is on, in memory only")
	}
	page.heading(title, right)
	page.add(m.detail.lines...)

	n := f.left()
	scroll = max(0, min(m.detail.scroll, len(page.rows)-n))
	for _, row := range page.rows[scroll:min(len(page.rows), scroll+n)] {
		f.add(row.line)
	}
	if len(page.rows) > n {
		note = dim(fmt.Sprintf("lines %d-%d of %d", scroll+1, min(len(page.rows), scroll+n), len(page.rows)))
	}
	return scroll, note
}
