package langfuse

import (
	"encoding/json"
	"testing"

	"github.com/nlm/aicapture/internal/metrics"
)

// Langfuse prices every usage key separately, so a cached token counted in
// "input" as well would be billed twice.
func TestUsageDetailsAreExclusiveBuckets(t *testing.T) {
	r := metrics.Record{ExchangeID: "e", InputTokens: new(int64(100)), CacheReadTokens: new(int64(70)), CacheWriteTokens: new(int64(20)), OutputTokens: new(int64(5))}
	raw, err := json.Marshal(Events(r)[1].Body)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Usage        map[string]any
		UsageDetails map[string]int64
		Metadata     map[string]any
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"input": 10, "input_cache_read": 70, "input_cache_creation": 20, "output": 5}
	if len(got.UsageDetails) != len(want) {
		t.Fatalf("usageDetails = %v, want %v", got.UsageDetails, want)
	}
	for k, v := range want {
		if got.UsageDetails[k] != v {
			t.Fatalf("usageDetails = %v, want %v", got.UsageDetails, want)
		}
	}
	if got.Usage["input"] != 10.0 {
		t.Fatalf("usage.input = %v, want 10", got.Usage["input"])
	}
	if got.Metadata["input_tokens"] != 100.0 || got.Metadata["cache_read_tokens"] != 70.0 || got.Metadata["cache_write_tokens"] != 20.0 {
		t.Fatalf("metadata = %v", got.Metadata)
	}
}

func TestCaptureErrorIsAWarning(t *testing.T) {
	gen := Events(metrics.Record{ExchangeID: "e", Status: 200, CaptureError: "1200 bytes missing"})[1].Body.(GenerationBody)
	if gen.Level != "WARNING" || gen.StatusMessage != "capture: 1200 bytes missing" || gen.Metadata["capture_error"] != "1200 bytes missing" {
		t.Fatalf("generation = %+v", gen)
	}
}
