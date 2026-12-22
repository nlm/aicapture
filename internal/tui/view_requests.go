package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"aicapture/internal/metrics"
)

const requestColumnCount = 9

// requestMillis formats a millisecond duration using the shared duration
// formatter, guarding nil, non-finite, negative, and overflowing values.
func requestMillis(p *float64) string {
	if p == nil {
		return "-"
	}
	return overviewMillis(*p)
}

func requestCount(p *int64) string {
	if p == nil || *p < 0 {
		return "-"
	}
	return formatCount(*p)
}

func requestChunks(p *int) string {
	if p == nil || *p < 0 {
		return "-"
	}
	return strconv.Itoa(*p)
}

func requestOrDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func requestSanitize(s string) string {
	return sanitizeMetadata(s)
}

func requestHasError(r metrics.Record) bool {
	return r.Error != "" || r.Status >= 400
}

func requestStatus(r metrics.Record) string {
	if !r.Finished {
		return "pending"
	}
	if r.Status != 0 {
		return strconv.Itoa(r.Status)
	}
	return "-"
}

func requestTokensCell(r metrics.Record) string {
	if r.InputTokens == nil && r.OutputTokens == nil && r.OutputTokensEstimated == nil {
		return "-"
	}
	in := requestCount(r.InputTokens)
	out := "-"
	estimated := false
	if r.OutputTokens != nil {
		out = requestCount(r.OutputTokens)
	} else if r.OutputTokensEstimated != nil {
		out = requestCount(r.OutputTokensEstimated)
		estimated = true
	}
	cell := in + "/" + out
	if estimated {
		cell += "~"
	}
	return cell
}

func requestTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("15:04:05")
}

// requestColumnWidths allocates fixed cell widths for the request table so
// that the full row (including the two-column selection prefix) fits within
// the terminal width. Wide terminals give spare width to the agent and
// provider/model columns; narrow terminals shrink cells down to a compact floor.
func requestColumnWidths(width int) [requestColumnCount]int {
	if width <= 0 {
		width = 120
	}
	const prefix, separators = 2, requestColumnCount - 1
	usable := width - prefix - separators
	if usable < requestColumnCount {
		usable = requestColumnCount
	}
	mins := [requestColumnCount]int{5, 3, 4, 1, 4, 4, 4, 4, 1}
	const fixedTotal = 8 + 1 + 7 + 8 + 8 + 10 + 3
	var widths [requestColumnCount]int
	if usable >= fixedTotal+8 {
		names := usable - fixedTotal
		agent := names / 3
		if agent < 4 {
			agent = 4
		}
		if agent > 16 {
			agent = 16
		}
		provider := names - agent
		if provider < 4 {
			provider = 4
			agent = names - provider
			if agent < 1 {
				agent = 1
			}
		}
		widths = [requestColumnCount]int{8, agent, provider, 1, 7, 8, 8, 10, 3}
	} else {
		widths = [requestColumnCount]int{8, 16, 30, 1, 7, 8, 8, 10, 3}
	}
	sum := 0
	for _, w := range widths {
		sum += w
	}
	for sum > usable {
		idx := -1
		for i := range widths {
			if widths[i] <= mins[i] {
				continue
			}
			if idx == -1 || widths[i] > widths[idx] {
				idx = i
			}
		}
		if idx == -1 {
			break
		}
		widths[idx]--
		sum--
	}
	return widths
}

func truncateRequestCell(s string, width int) string {
	if width <= 0 {
		return ""
	}
	s = requestSanitize(s)
	if lipgloss.Width(s) <= width {
		return s
	}
	if width == 1 {
		for _, r := range s {
			return string(r)
		}
		return ""
	}
	runes := []rune(s)
	for len(runes) > 0 && lipgloss.Width(string(runes))+1 > width {
		runes = runes[:len(runes)-1]
	}
	return string(runes) + "…"
}

func padRequestCell(s string, width int) string {
	s = truncateRequestCell(s, width)
	if w := lipgloss.Width(s); w < width {
		return s + strings.Repeat(" ", width-w)
	}
	return s
}

func joinRequestCells(cells []string, widths [requestColumnCount]int) string {
	var b strings.Builder
	for i, c := range cells {
		if i > 0 {
			b.WriteByte(' ')
		}
		if i < len(widths) {
			b.WriteString(padRequestCell(c, widths[i]))
		} else {
			b.WriteString(c)
		}
	}
	return strings.TrimRight(b.String(), " ")
}

func requestRowCells(r metrics.Record) []string {
	stream := "-"
	if r.Stream {
		stream = "S"
	}
	errMark := "-"
	if requestHasError(r) {
		errMark = "!"
	} else if r.CaptureError != "" {
		errMark = "?"
	}
	return []string{
		requestTime(r.StartedAt),
		requestOrDash(r.Agent),
		requestOrDash(r.Provider) + "/" + requestOrDash(r.Model),
		stream,
		requestStatus(r),
		requestMillis(r.TTFTMS),
		requestMillis(r.TotalMS),
		requestTokensCell(r),
		errMark,
	}
}

func requestDetailView(r metrics.Record) string {
	stream := "nonstream"
	if r.Stream {
		stream = "stream"
	}
	field := func(s string) string {
		return requestOrDash(sanitizeMetadata(s))
	}
	pidComm := fmt.Sprintf("%d/%s", r.PID, field(r.PName))
	var b strings.Builder
	b.WriteString(fmt.Sprintf("agent=%s pid/comm=%s host=%s endpoint=%s provider/model=%s stream=%s status=%s\n",
		field(r.Agent), pidComm, field(r.Host), field(r.Endpoint),
		field(r.Provider)+"/"+field(r.Model), stream, requestStatus(r)))
	b.WriteString(fmt.Sprintf("method=%s protocol=%s reasoning=%v stop_reason=%s\n",
		field(r.Method), field(r.Protocol), r.HasReasoning, field(r.StopReason)))
	b.WriteString(fmt.Sprintf("exchange=%s connection=%s stream_id=%s\n",
		field(r.ExchangeID), field(r.ConnectionID), field(r.StreamID)))
	b.WriteString(fmt.Sprintf("waterfall headers=%s ttft=%s generation=%s total=%s\n",
		requestMillis(r.HeadersMS), requestMillis(r.TTFTMS),
		requestMillis(r.GenerationMS), requestMillis(r.TotalMS)))
	b.WriteString(fmt.Sprintf("gaps p50=%s p95=%s max=%s chunks=%s output_tps=%s\n",
		requestMillis(r.GapP50MS), requestMillis(r.GapP95MS), requestMillis(r.GapMaxMS),
		requestChunks(r.Chunks), requestRate(r.OutputTPS)))
	b.WriteString(fmt.Sprintf("bytes request=%s response=%s\n",
		formatBytes(r.RequestBytes), formatBytes(r.ResponseBytes)))
	b.WriteString(fmt.Sprintf("started=%s request_sent=%s response_headers=%s first_token=%s last_token=%s end=%s\n",
		requestDetailTimestamp(r.StartedAt), requestDetailTimestamp(r.RequestSentAt),
		requestDetailTimestamp(r.ResponseHeadersAt), requestDetailTimestamp(r.FirstTokenAt),
		requestDetailTimestamp(r.LastTokenAt), requestDetailTimestamp(r.EndAt)))
	inTok := requestCount(r.InputTokens)
	if r.OutputTokensEstimated != nil {
		est := requestCount(r.OutputTokensEstimated)
		if r.OutputTokens != nil {
			b.WriteString(fmt.Sprintf("tokens in=%s out=%s estimated=%s\n", inTok, requestCount(r.OutputTokens), est))
		} else {
			b.WriteString(fmt.Sprintf("tokens in=%s out=%s (estimated)\n", inTok, est))
		}
	} else {
		b.WriteString(fmt.Sprintf("tokens in=%s out=%s\n", inTok, requestCount(r.OutputTokens)))
	}
	if r.CacheReadTokens != nil || r.CacheWriteTokens != nil {
		b.WriteString(fmt.Sprintf("cached input cache_read=%s cache_write=%s\n", requestCount(r.CacheReadTokens), requestCount(r.CacheWriteTokens)))
	}
	if !r.Finished {
		b.WriteString("pending: request in flight\n")
	}
	if r.Error != "" {
		b.WriteString("error: " + sanitizeMetadata(r.Error) + "\n")
	} else if r.Status >= 400 {
		b.WriteString(fmt.Sprintf("error: status %d\n", r.Status))
	}
	if r.CaptureError != "" {
		b.WriteString("capture: " + sanitizeMetadata(r.CaptureError) + "\n")
	}
	return b.String()
}

func requestRate(p *float64) string {
	if p == nil {
		return "-"
	}
	return formatRate(*p)
}

// viewRequests renders the live request feed: newest-first rows with fixed
// column widths, selection, filtering, and compact shared formatting.
func (m Model) viewRequests() string {
	reqs := m.visibleRequests()
	var b strings.Builder
	b.WriteString(headerStyle.Render("Requests") + "\n")
	if len(reqs) == 0 {
		b.WriteString(dimStyle.Render("no requests in window") + "\n")
		return b.String()
	}
	if m.selected < 0 || m.selected >= len(reqs) {
		m.selected = 0
	}
	budget := m.contentHeight()
	fixed := 2 // title + column header
	avail := budget - fixed
	if avail < 1 {
		avail = 1
	}
	start, end := m.visibleRangeFor(len(reqs), avail)
	rangeLine := start > 0 || end < len(reqs)
	if rangeLine && avail > 1 {
		start, end = m.visibleRangeFor(len(reqs), avail-1)
	}
	if rangeLine {
		b.WriteString(dimStyle.Render(fmt.Sprintf("rows %d-%d of %d", start+1, end, len(reqs))) + "\n")
	}
	widths := requestColumnWidths(m.width)
	header := []string{"Time", "Agent", "Provider/Model", "S", "Status", "TTFT", "Total", "Tokens", "Err"}
	b.WriteString("  " + headerStyle.Render(joinRequestCells(header, widths)) + "\n")
	for i := start; i < end; i++ {
		r := reqs[i]
		line := joinRequestCells(requestRowCells(r), widths)
		if i == m.selected {
			line = selectedStyle.Render("> ") + line
		} else {
			line = "  " + line
		}
		if requestHasError(r) {
			line = failedStyle.Render(line)
		} else if isSlow(r) {
			line = slowStyle.Render(line)
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}
