// Package eventsink encodes what an export says about itself.
package eventsink

import (
	"encoding/json"
	"time"

	"github.com/nlm/aicapture/internal/jsonl"
)

const Schema = "aicapture.event.v1"

const (
	TypeCoverage = "coverage"  // how much of an agent can be seen changed
	TypeDataLoss = "data_loss" // something is missing from the export

	Decoded     = "decoded"      // requests are read
	TrafficOnly = "traffic_only" // only connections are seen

	SourceCapture = "capture" // missed while watching
	SourceExport  = "export"  // seen, but not written
)

type Event struct {
	Schema string    `json:"schema"`
	Time   time.Time `json:"time"`
	Type   string    `json:"type"`
	Agent  string    `json:"agent"` // empty if it can be any
	Detail string    `json:"detail"`

	Coverage string `json:"coverage,omitempty"`

	Source string `json:"source,omitempty"`
	Code   string `json:"code,omitempty"`
	Count  int64  `json:"count,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
}

// Line is for a [jsonl.Writer].
func Line(e Event) jsonl.Line {
	return func() ([]byte, error) {
		e.Schema, e.Time = Schema, e.Time.UTC()
		return json.Marshal(e)
	}
}
