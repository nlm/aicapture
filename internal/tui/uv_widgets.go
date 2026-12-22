package tui

import (
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func (m Model) timelineBuckets(width int) ([]int, []int, []int) {
	reqs := make([]int, width)
	errs := make([]int, width)
	toks := make([]int64, width)
	if m.window <= 0 || m.now.IsZero() {
		return reqs, errs, make([]int, width)
	}
	start := m.now.Add(-m.window)
	span := m.now.Sub(start)
	if span <= 0 {
		return reqs, errs, make([]int, width)
	}
	for _, r := range m.requests {
		if r.StartedAt.Before(start) || r.StartedAt.After(m.now) {
			continue
		}
		idx := int(r.StartedAt.Sub(start) * time.Duration(width) / span)
		if idx < 0 {
			idx = 0
		}
		if idx >= width {
			idx = width - 1
		}
		reqs[idx]++
		if r.Error != "" || r.Status >= 400 {
			errs[idx]++
		}
		if r.OutputTokens != nil {
			toks[idx] += *r.OutputTokens
		} else if r.OutputTokensEstimated != nil {
			toks[idx] += *r.OutputTokensEstimated
		}
	}
	tokVals := make([]int, width)
	maxTok := int64(0)
	for _, v := range toks {
		if v > maxTok {
			maxTok = v
		}
	}
	if maxTok > 0 {
		for i, v := range toks {
			tokVals[i] = int(float64(v) / float64(maxTok) * 8)
			if v > 0 && tokVals[i] == 0 {
				tokVals[i] = 1
			}
		}
	}
	return reqs, errs, tokVals
}

func combineColumns(left, right string, gap int) string {
	ls := strings.Split(left, "\n")
	rs := strings.Split(right, "\n")
	n := len(ls)
	if len(rs) > n {
		n = len(rs)
	}
	leftWidth := 0
	for _, l := range ls {
		if w := lipgloss.Width(l); w > leftWidth {
			leftWidth = w
		}
	}
	var b strings.Builder
	for i := 0; i < n; i++ {
		l, r := "", ""
		if i < len(ls) {
			l = ls[i]
		}
		if i < len(rs) {
			r = rs[i]
		}
		b.WriteString(l)
		pad := leftWidth - lipgloss.Width(l)
		if pad < 0 {
			pad = 0
		}
		b.WriteString(strings.Repeat(" ", pad))
		b.WriteString(strings.Repeat(" ", gap))
		b.WriteString(r)
		if i < n-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}
