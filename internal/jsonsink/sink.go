package jsonsink

import (
	"encoding/json"
	"time"

	"github.com/nlm/aicapture/internal/jsonl"
	"github.com/nlm/aicapture/internal/metrics"
)

const Schema = "aicapture.request.v1"

type recordJSON struct {
	Schema                string   `json:"schema"`
	ExchangeID            string   `json:"exchange_id"`
	ConnectionID          string   `json:"connection_id"`
	StreamID              string   `json:"stream_id"`
	Protocol              string   `json:"protocol"`
	StartedAt             *string  `json:"started_at"`
	Finished              bool     `json:"finished"`
	Provider              string   `json:"provider"`
	Host                  string   `json:"host"`
	Endpoint              string   `json:"endpoint"`
	Method                string   `json:"method"`
	Model                 string   `json:"model"`
	PID                   int64    `json:"pid"`
	Process               string   `json:"process"`
	Agent                 string   `json:"agent"`
	SessionID             string   `json:"session_id"`
	SubagentID            string   `json:"subagent_id"`
	ParentID              string   `json:"parent_subagent_id"`
	SubagentType          string   `json:"subagent_type"`
	Stream                bool     `json:"stream"`
	HasReasoning          bool     `json:"has_reasoning"`
	Status                int      `json:"status"`
	Error                 string   `json:"error"`
	CaptureError          string   `json:"capture_error"`
	RequestBytes          int64    `json:"request_bytes"`
	ResponseBytes         int64    `json:"response_bytes"`
	RequestSentAt         *string  `json:"request_sent_at"`
	ResponseHeadersAt     *string  `json:"response_headers_at"`
	FirstTokenAt          *string  `json:"first_token_at"`
	LastTokenAt           *string  `json:"last_token_at"`
	EndAt                 *string  `json:"end_at"`
	HeadersMS             *float64 `json:"headers_ms"`
	TTFTMS                *float64 `json:"ttft_ms"`
	GenerationMS          *float64 `json:"generation_ms"`
	TotalMS               *float64 `json:"total_ms"`
	Chunks                *int     `json:"chunks"`
	InputTokens           *int64   `json:"input_tokens"`
	CacheReadTokens       *int64   `json:"cache_read_tokens"`
	CacheWriteTokens      *int64   `json:"cache_write_tokens"`
	OutputTokens          *int64   `json:"output_tokens"`
	OutputTokensEstimated *int64   `json:"output_tokens_estimated"`
	GapP50MS              *float64 `json:"gap_p50_ms"`
	GapP95MS              *float64 `json:"gap_p95_ms"`
	GapMaxMS              *float64 `json:"gap_max_ms"`
	OutputTPS             *float64 `json:"output_tps"`
	StopReason            string   `json:"stop_reason"`
}

func timestamp(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339Nano)
	return &s
}

func Encode(r metrics.Record) ([]byte, error) {
	return json.Marshal(recordJSON{
		Schema:                Schema,
		ExchangeID:            r.ExchangeID,
		ConnectionID:          r.ConnectionID,
		StreamID:              r.StreamID,
		Protocol:              r.Protocol,
		StartedAt:             timestamp(r.StartedAt),
		Finished:              r.Finished,
		Provider:              r.Provider,
		Host:                  r.Host,
		Endpoint:              r.Endpoint,
		Method:                r.Method,
		Model:                 r.Model,
		PID:                   r.PID,
		Process:               r.PName,
		Agent:                 r.Agent,
		SessionID:             r.SessionID,
		SubagentID:            r.SubagentID,
		ParentID:              r.ParentID,
		SubagentType:          r.SubagentType,
		Stream:                r.Stream,
		HasReasoning:          r.HasReasoning,
		Status:                r.Status,
		Error:                 r.Error,
		CaptureError:          r.CaptureError,
		RequestBytes:          r.RequestBytes,
		ResponseBytes:         r.ResponseBytes,
		RequestSentAt:         timestamp(r.RequestSentAt),
		ResponseHeadersAt:     timestamp(r.ResponseHeadersAt),
		FirstTokenAt:          timestamp(r.FirstTokenAt),
		LastTokenAt:           timestamp(r.LastTokenAt),
		EndAt:                 timestamp(r.EndAt),
		HeadersMS:             r.HeadersMS,
		TTFTMS:                r.TTFTMS,
		GenerationMS:          r.GenerationMS,
		TotalMS:               r.TotalMS,
		Chunks:                r.Chunks,
		InputTokens:           r.InputTokens,
		CacheReadTokens:       r.CacheReadTokens,
		CacheWriteTokens:      r.CacheWriteTokens,
		OutputTokens:          r.OutputTokens,
		OutputTokensEstimated: r.OutputTokensEstimated,
		GapP50MS:              r.GapP50MS,
		GapP95MS:              r.GapP95MS,
		GapMaxMS:              r.GapMaxMS,
		OutputTPS:             r.OutputTPS,
		StopReason:            r.StopReason,
	})
}

// Line is for a [jsonl.Writer].
func Line(r metrics.Record) jsonl.Line {
	return func() ([]byte, error) { return Encode(r) }
}
