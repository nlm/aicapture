package metrics

import (
	"math"
	"sort"
	"time"
)

type Record struct {
	ExchangeID   string
	ConnectionID string
	StreamID     string
	Protocol     string

	StartedAt time.Time
	Finished  bool

	Provider string
	Host     string
	Endpoint string
	Method   string
	Model    string
	PID      int64
	PName    string
	Agent    string
	Caller

	Stream       bool
	HasReasoning bool
	Status       int
	Error        string
	// CaptureError says why aicapture could not read the whole exchange. It is
	// not an API failure.
	CaptureError string

	RequestBytes  int64
	ResponseBytes int64

	RequestSentAt     time.Time
	ResponseHeadersAt time.Time
	FirstTokenAt      time.Time
	LastTokenAt       time.Time
	EndAt             time.Time

	HeadersMS    *float64
	TTFTMS       *float64
	GenerationMS *float64
	TotalMS      *float64

	Chunks *int
	// InputTokens is the full prompt size for every provider, including the
	// tokens counted in CacheReadTokens and CacheWriteTokens.
	InputTokens           *int64
	CacheReadTokens       *int64
	CacheWriteTokens      *int64
	OutputTokens          *int64
	OutputTokensEstimated *int64

	GapP50MS  *float64
	GapP95MS  *float64
	GapMaxMS  *float64
	OutputTPS *float64

	StopReason string

	RequestPayload           []byte
	ResponsePayload          []byte
	RequestPayloadTruncated  bool
	ResponsePayloadTruncated bool
	PayloadsEvicted          bool
}

func Percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	vals := append([]float64(nil), sorted...)
	sort.Float64s(vals)
	idx := int(math.Ceil(p/100*float64(len(vals)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(vals) {
		idx = len(vals) - 1
	}
	return vals[idx]
}

func int64Val(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case jsonNumber:
		v, err := n.Int64()
		return v, err == nil
	default:
		return 0, false
	}
}

type jsonNumber interface {
	Int64() (int64, error)
}
