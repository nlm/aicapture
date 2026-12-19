package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

type ReportOptions struct {
	Since      time.Duration
	Provider   string
	Model      string
	IncludeOps bool
	JSON       bool
}

func ParseSince(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if strings.HasSuffix(s, "d") {
		n, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(n * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q: %w", s, err)
	}
	return d, nil
}

func fmtMS(p *float64) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatFloat(*p, 'f', -1, 64) + "ms"
}

func fmtNum(p *float64) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatFloat(*p, 'f', -1, 64)
}

func FormatReport(groups []store.AggregateRow, ops []store.OpEvent, opt ReportOptions, w io.Writer) error {
	var b strings.Builder
	header := "provider model stream count err% ttft_p50 ttft_p95 total_p50 total_p95 tps_p50 gap_p50 gap_p95 input_tok output_tok"
	b.WriteString(header + "\n")
	b.WriteString(strings.Repeat("-", len(header)) + "\n")
	for _, g := range groups {
		stream := "nonstream"
		if g.Stream {
			stream = "stream"
		}
		errPct := 0.0
		if g.Count > 0 {
			errPct = float64(g.Errors) / float64(g.Count) * 100
		}
		fields := []string{
			g.Provider,
			g.Model,
			stream,
			strconv.FormatInt(g.Count, 10),
			strconv.FormatFloat(errPct, 'f', 1, 64),
			fmtMS(g.TTFTP50),
			fmtMS(g.TTFTP95),
			fmtMS(g.TotalP50),
			fmtMS(g.TotalP95),
			fmtNum(g.TPSP50),
			fmtMS(g.GapP50),
			fmtMS(g.GapP95),
			strconv.FormatInt(g.InputTokens, 10),
			strconv.FormatInt(g.OutputTokens, 10),
		}
		b.WriteString(strings.Join(fields, " ") + "\n")
	}
	if opt.IncludeOps {
		b.WriteString("\nops:\n")
		b.WriteString("time level probe code count message\n")
		for _, op := range ops {
			fields := []string{
				op.Time.Format(time.RFC3339),
				op.Level,
				op.Probe,
				op.Code,
				strconv.FormatInt(op.Count, 10),
				op.Message,
			}
			b.WriteString(strings.Join(fields, " ") + "\n")
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

type reportGroupJSON struct {
	Provider     string   `json:"provider"`
	Model        string   `json:"model"`
	Stream       bool     `json:"stream"`
	Count        int64    `json:"count"`
	Errors       int64    `json:"errors"`
	ErrorRate    float64  `json:"error_rate"`
	TTFTP50      *float64 `json:"ttft_p50_ms"`
	TTFTP95      *float64 `json:"ttft_p95_ms"`
	TotalP50     *float64 `json:"total_p50_ms"`
	TotalP95     *float64 `json:"total_p95_ms"`
	TPSP50       *float64 `json:"tps_p50"`
	GapP50       *float64 `json:"gap_p50_ms"`
	GapP95       *float64 `json:"gap_p95_ms"`
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
}

type reportOpJSON struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Probe   string `json:"probe"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Count   int64  `json:"count"`
}

func ReportJSON(groups []store.AggregateRow, ops []store.OpEvent, opt ReportOptions) ([]byte, error) {
	doc := struct {
		SinceMS int64             `json:"since_ms"`
		Groups  []reportGroupJSON `json:"groups"`
		Ops     *[]reportOpJSON   `json:"ops,omitempty"`
	}{
		SinceMS: opt.Since.Milliseconds(),
		Groups:  make([]reportGroupJSON, 0, len(groups)),
	}
	for _, g := range groups {
		errRate := 0.0
		if g.Count > 0 {
			errRate = float64(g.Errors) / float64(g.Count)
		}
		doc.Groups = append(doc.Groups, reportGroupJSON{
			Provider:     g.Provider,
			Model:        g.Model,
			Stream:       g.Stream,
			Count:        g.Count,
			Errors:       g.Errors,
			ErrorRate:    errRate,
			TTFTP50:      g.TTFTP50,
			TTFTP95:      g.TTFTP95,
			TotalP50:     g.TotalP50,
			TotalP95:     g.TotalP95,
			TPSP50:       g.TPSP50,
			GapP50:       g.GapP50,
			GapP95:       g.GapP95,
			InputTokens:  g.InputTokens,
			OutputTokens: g.OutputTokens,
		})
	}
	if opt.IncludeOps {
		arr := make([]reportOpJSON, 0, len(ops))
		for _, op := range ops {
			arr = append(arr, reportOpJSON{
				Time:    op.Time.Format(time.RFC3339Nano),
				Level:   op.Level,
				Probe:   op.Probe,
				Code:    op.Code,
				Message: op.Message,
				Count:   op.Count,
			})
		}
		doc.Ops = &arr
	}
	return json.Marshal(doc)
}

func FormatRequestLine(r metrics.Record) string {
	ts := r.StartedAt.Local().Format("15:04:05")
	if r.StartedAt.IsZero() {
		ts = "-"
	}
	stream := "nonstream"
	if r.Stream {
		stream = "stream"
	}
	tok := "-"
	if r.OutputTokens != nil {
		tok = strconv.FormatInt(*r.OutputTokens, 10)
	} else if r.OutputTokensEstimated != nil {
		tok = strconv.FormatInt(*r.OutputTokensEstimated, 10)
	}
	tps := "-"
	if r.OutputTPS != nil {
		tps = strconv.FormatFloat(*r.OutputTPS, 'f', -1, 64) + " tok/s"
	}
	provider := r.Provider
	if provider == "" {
		provider = "-"
	}
	model := r.Model
	if model == "" {
		model = "-"
	}
	pname := r.PName
	if pname == "" {
		pname = "-"
	}
	reasoning := ""
	if r.HasReasoning {
		reasoning = " has_reasoning"
	}
	errPart := ""
	if r.Error != "" {
		errPart = fmt.Sprintf(" error=%q", r.Error)
	}
	return fmt.Sprintf("%s %s/%s %s %d ttft=%s tok=%s %s total=%s %s[%d]%s%s",
		ts, provider, model, stream, r.Status, fmtMS(r.TTFTMS), tok, tps, fmtMS(r.TotalMS), pname, r.PID, reasoning, errPart)
}
