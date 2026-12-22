package tui

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/metrics"
)

const (
	payloadDisabledMsg = "(payload capture disabled; start aicapture tui with --capture-payloads or set capture_payloads = true)"
	payloadEvictedMsg  = "(payload evicted from live memory)"
	payloadEmptyMsg    = "(empty)"
)

func requestDetailTimestamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04:05.000")
}

func stripEscapeSequences(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != 0x1b {
			b.WriteByte(s[i])
			i++
			continue
		}
		i++
		if i >= len(s) {
			break
		}
		switch s[i] {
		case '[':
			i++
			for i < len(s) {
				c := s[i]
				i++
				if c >= 0x40 && c <= 0x7e {
					break
				}
			}
		case ']':
			i++
			for i < len(s) {
				if s[i] == 0x07 {
					i++
					break
				}
				if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
					i += 2
					break
				}
				i++
			}
		default:
			i++
		}
	}
	return b.String()
}

func sanitizeText(s string, multiline bool) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = stripEscapeSequences(s)
	if multiline {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.ReplaceAll(s, "\r", "\n")
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case multiline && r == '\n':
			b.WriteRune(r)
		case multiline && r == '\t':
			b.WriteString("    ")
		case !multiline && (r == '\n' || r == '\r' || r == '\t'):
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sanitizeMetadata(s string) string {
	return sanitizeText(s, false)
}

func sanitizePayload(data []byte) string {
	return sanitizeText(string(data), true)
}

func wrapDetailText(text string, width int) []string {
	if width <= 0 {
		return strings.Split(text, "\n")
	}
	var out []string
	for _, raw := range strings.Split(text, "\n") {
		if raw == "" {
			out = append(out, "")
			continue
		}
		var b strings.Builder
		b.Grow(len(raw))
		curWidth := 0
		for _, r := range raw {
			rw := 1
			if r < 0x20 || r >= 0x7f {
				rw = lipgloss.Width(string(r))
			}
			if curWidth > 0 && curWidth+rw > width {
				out = append(out, b.String())
				b.Reset()
				curWidth = 0
			}
			b.WriteRune(r)
			curWidth += rw
		}
		out = append(out, b.String())
	}
	return out
}

func payloadDetailLines(data []byte, total int64, truncated, capture, evicted bool, width int) []string {
	if !capture {
		return wrapDetailText(payloadDisabledMsg, width)
	}
	if evicted {
		return wrapDetailText(payloadEvictedMsg, width)
	}
	if len(data) == 0 && !truncated {
		return wrapDetailText(payloadEmptyMsg, width)
	}
	var out []string
	if truncated {
		note := fmt.Sprintf("(truncated: showing %d of %d bytes)", len(data), total)
		if total <= int64(len(data)) {
			note = fmt.Sprintf("(truncated: showing the first %d bytes)", len(data))
		}
		out = append(out, wrapDetailText(note, width)...)
	}
	text := strings.TrimRight(sanitizePayload(data), "\n")
	if text == "" {
		out = append(out, payloadEmptyMsg)
		return out
	}
	out = append(out, wrapDetailText(text, width)...)
	return out
}

func requestDetailLines(r metrics.Record, capturePayloads bool, width int) []string {
	meta := strings.TrimRight(requestDetailView(r), "\n")
	out := wrapDetailText(meta, width)
	out = append(out, "", "Request payload:")
	out = append(out, payloadDetailLines(r.RequestPayload, r.RequestBytes, r.RequestPayloadTruncated, capturePayloads, r.PayloadsEvicted, width)...)
	out = append(out, "", "Response payload:")
	out = append(out, payloadDetailLines(r.ResponsePayload, r.ResponseBytes, r.ResponsePayloadTruncated, capturePayloads, r.PayloadsEvicted, width)...)
	return out
}

func (m Model) detailWrapWidth() int {
	w := m.width
	if w <= 0 {
		w = 120
	}
	if w < 10 {
		w = 10
	}
	return w
}

func (m Model) detailBodyHeight() int {
	h := m.contentHeight() - 2
	if h < 1 {
		h = 1
	}
	return h
}

func sameDetailPayload(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	return &a[0] == &b[0]
}

func sameDetailRecord(a, b metrics.Record) bool {
	if !sameDetailPayload(a.RequestPayload, b.RequestPayload) ||
		!sameDetailPayload(a.ResponsePayload, b.ResponsePayload) {
		return false
	}
	a.RequestPayload = nil
	a.ResponsePayload = nil
	b.RequestPayload = nil
	b.ResponsePayload = nil
	return reflect.DeepEqual(a, b)
}

func (m *Model) clearDetailCache() {
	m.detailCacheValid = false
	m.detailCacheLines = nil
	m.detailCacheRecord = metrics.Record{}
	m.detailCacheWidth = 0
	m.detailCacheCapture = false
}

func (m *Model) ensureDetailCache() {
	width := m.detailWrapWidth()
	if m.detailCacheValid &&
		m.detailCacheWidth == width &&
		m.detailCacheCapture == m.opts.CapturePayloads &&
		sameDetailRecord(m.detailCacheRecord, m.detailRecord) {
		return
	}
	lines := requestDetailLines(m.detailRecord, m.opts.CapturePayloads, width)
	if len(lines) == 0 {
		lines = []string{"no request selected"}
	}
	m.detailCacheLines = lines
	m.detailCacheRecord = m.detailRecord
	m.detailCacheWidth = width
	m.detailCacheCapture = m.opts.CapturePayloads
	m.detailCacheValid = true
}

func (m Model) detailLines() []string {
	cache := m
	cache.ensureDetailCache()
	return cache.detailCacheLines
}

func (m Model) detailMaxScroll() int {
	cache := m
	cache.ensureDetailCache()
	max := len(cache.detailCacheLines) - cache.detailBodyHeight()
	if max < 0 {
		return 0
	}
	return max
}

func (m Model) clampDetailScroll() Model {
	m.ensureDetailCache()
	if m.detailScroll < 0 {
		m.detailScroll = 0
	}
	if max := len(m.detailCacheLines) - m.detailBodyHeight(); m.detailScroll > max {
		if max < 0 {
			max = 0
		}
		m.detailScroll = max
	}
	return m
}

func (m Model) openDetail() Model {
	reqs := m.visibleRequests()
	if len(reqs) == 0 {
		return m
	}
	idx := m.selected
	if idx < 0 || idx >= len(reqs) {
		idx = 0
	}
	m.detailRecord = reqs[idx]
	m.detailOpen = true
	m.detailScroll = 0
	m.clearDetailCache()
	return m.clampDetailScroll()
}

func (m Model) closeDetail() Model {
	m.detailOpen = false
	m.detailScroll = 0
	m.clearDetailCache()
	return m
}

func (m Model) refreshDetailRecord() Model {
	if m.detailRecord.ExchangeID == "" {
		return m
	}
	for _, r := range m.requests {
		if r.ExchangeID == m.detailRecord.ExchangeID {
			if !sameDetailRecord(m.detailRecord, r) {
				m.detailRecord = r
				m.detailCacheValid = false
			}
			return m
		}
	}
	return m
}

func (m Model) handleDetailKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	page := m.detailBodyHeight()
	switch msg.String() {
	case "q", "ctrl+c", "f10":
		return m, tea.Quit
	case "esc", "enter", "f8":
		return m.closeDetail(), nil
	case "up", "k":
		m.detailScroll--
	case "down", "j":
		m.detailScroll++
	case "pgup":
		m.detailScroll -= page
	case "pgdown":
		m.detailScroll += page
	case "home":
		m.detailScroll = 0
	case "end":
		m.detailScroll = m.detailMaxScroll()
	default:
		return m, nil
	}
	m = m.clampDetailScroll()
	return m, nil
}

func (m Model) viewRequestDetail() string {
	cache := m
	cache.ensureDetailCache()
	lines := cache.detailCacheLines
	bodyHeight := m.detailBodyHeight()
	scroll := m.detailScroll
	if max := len(lines) - bodyHeight; scroll > max {
		scroll = max
	}
	if scroll < 0 {
		scroll = 0
	}
	start := scroll
	if start > len(lines) {
		start = len(lines)
	}
	end := start + bodyHeight
	if end > len(lines) {
		end = len(lines)
	}
	title := "Request " + requestOrDash(m.detailRecord.ExchangeID)
	status := fmt.Sprintf("lines %d-%d of %d  ↑/↓ PgUp/PgDn Home/End scroll  Enter/Esc close", start+1, end, len(lines))
	if len(lines) == 0 {
		status = "lines 0-0 of 0  Enter/Esc close"
	}
	if m.width > 0 {
		title = truncateRequestCell(title, m.width)
		status = truncateRequestCell(status, m.width)
	}
	parts := []string{headerStyle.Render(title), dimStyle.Render(status)}
	parts = append(parts, lines[start:end]...)
	return strings.Join(parts, "\n")
}
