package langfuse

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"aicapture/internal/metrics"
)

const (
	TraceName        = "aicapture inference"
	DefaultModelName = "inference"
)

type IngestionEvent struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Body      any    `json:"body"`
}

type TraceBody struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Timestamp string         `json:"timestamp"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

type GenerationBody struct {
	ID                  string         `json:"id"`
	TraceID             string         `json:"traceId"`
	Name                string         `json:"name"`
	StartTime           string         `json:"startTime"`
	CompletionStartTime string         `json:"completionStartTime,omitempty"`
	EndTime             string         `json:"endTime,omitempty"`
	Model               string         `json:"model,omitempty"`
	Level               string         `json:"level"`
	StatusMessage       string         `json:"statusMessage,omitempty"`
	Usage               *Usage         `json:"usage,omitempty"`
	Metadata            map[string]any `json:"metadata"`
}

type Usage struct {
	Input  *int64 `json:"input,omitempty"`
	Output *int64 `json:"output,omitempty"`
	Unit   string `json:"unit"`
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func TraceID(exchangeID string) string {
	sum := sha256.Sum256([]byte("aicapture:trace:" + exchangeID))
	return hex.EncodeToString(sum[:16])
}

func eventID(kind, exchangeID string) string {
	sum := sha256.Sum256([]byte("aicapture:event:" + kind + ":" + exchangeID))
	b := sum[:16]
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func metadata(r metrics.Record) map[string]any {
	m := map[string]any{
		"exchange_id":    r.ExchangeID,
		"provider":       r.Provider,
		"host":           r.Host,
		"endpoint":       r.Endpoint,
		"method":         r.Method,
		"protocol":       r.Protocol,
		"process":        r.PName,
		"agent":          r.Agent,
		"pid":            r.PID,
		"stream":         r.Stream,
		"has_reasoning":  r.HasReasoning,
		"status":         r.Status,
		"stop_reason":    r.StopReason,
		"request_bytes":  r.RequestBytes,
		"response_bytes": r.ResponseBytes,
	}
	if r.HeadersMS != nil {
		m["headers_ms"] = *r.HeadersMS
	}
	if r.TTFTMS != nil {
		m["ttft_ms"] = *r.TTFTMS
	}
	if r.GenerationMS != nil {
		m["generation_ms"] = *r.GenerationMS
	}
	if r.TotalMS != nil {
		m["total_ms"] = *r.TotalMS
	}
	if r.Chunks != nil {
		m["chunks"] = *r.Chunks
	}
	if r.InputTokens != nil {
		m["input_tokens"] = *r.InputTokens
	}
	if r.OutputTokens != nil {
		m["output_tokens"] = *r.OutputTokens
	}
	if r.OutputTokensEstimated != nil {
		m["output_tokens_estimated"] = *r.OutputTokensEstimated
	}
	if r.GapP50MS != nil {
		m["gap_p50_ms"] = *r.GapP50MS
	}
	if r.GapP95MS != nil {
		m["gap_p95_ms"] = *r.GapP95MS
	}
	if r.GapMaxMS != nil {
		m["gap_max_ms"] = *r.GapMaxMS
	}
	if r.OutputTPS != nil {
		m["output_tps"] = *r.OutputTPS
	}
	return m
}

func Events(r metrics.Record) []IngestionEvent {
	start := r.RequestSentAt
	if start.IsZero() {
		start = r.StartedAt
	}
	startStr := formatTime(start)
	traceID := TraceID(r.ExchangeID)

	trace := IngestionEvent{
		ID:        eventID("trace", r.ExchangeID),
		Type:      "trace-create",
		Timestamp: startStr,
		Body: TraceBody{
			ID:        traceID,
			Name:      TraceName,
			Timestamp: startStr,
			Metadata:  map[string]any{"agent": r.Agent},
		},
	}

	eventTime := start
	if !r.EndAt.IsZero() {
		eventTime = r.EndAt
	}
	gen := GenerationBody{
		ID:            eventID("generation", r.ExchangeID),
		TraceID:       traceID,
		Name:          r.Model,
		StartTime:     startStr,
		Model:         r.Model,
		Level:         "DEFAULT",
		StatusMessage: r.Error,
		Metadata:      metadata(r),
	}
	if gen.Name == "" {
		gen.Name = DefaultModelName
	}
	if r.Stream && !r.FirstTokenAt.IsZero() {
		gen.CompletionStartTime = formatTime(r.FirstTokenAt)
	}
	if !r.EndAt.IsZero() {
		gen.EndTime = formatTime(r.EndAt)
	}
	if r.Status >= 400 || r.Error != "" {
		gen.Level = "ERROR"
	}
	if r.InputTokens != nil || r.OutputTokens != nil {
		gen.Usage = &Usage{Input: r.InputTokens, Output: r.OutputTokens, Unit: "TOKENS"}
	}

	return []IngestionEvent{
		trace,
		{
			ID:        gen.ID,
			Type:      "generation-create",
			Timestamp: formatTime(eventTime),
			Body:      gen,
		},
	}
}
