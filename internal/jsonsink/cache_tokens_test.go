package jsonsink

import (
	"encoding/json"
	"testing"

	"github.com/nlm/aicapture/internal/metrics"
)

func TestEncodeCacheTokens(t *testing.T) {
	raw, err := Encode(metrics.Record{CacheReadTokens: new(int64(70)), CacheWriteTokens: new(int64(20))})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["cache_read_tokens"] != 70.0 || got["cache_write_tokens"] != 20.0 {
		t.Fatalf("encoded = %s", raw)
	}
}
