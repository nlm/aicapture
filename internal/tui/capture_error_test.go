package tui

import (
	"strings"
	"testing"

	"aicapture/internal/metrics"
)

func TestCaptureErrorIsShownButNotAsAnAPIError(t *testing.T) {
	r := metrics.Record{Finished: true, Status: 200, CaptureError: "1200 bytes missing"}
	if requestHasError(r) {
		t.Fatal("a capture problem was counted as an API error")
	}
	cells := requestRowCells(r)
	if mark := cells[len(cells)-1]; mark != "?" {
		t.Fatalf("mark = %q, want ?", mark)
	}
	if view := requestDetailView(r); !strings.Contains(view, "capture: 1200 bytes missing") || strings.Contains(view, "error:") {
		t.Fatalf("detail = %s", view)
	}
}

func TestRequestDetailShowsCachedTokens(t *testing.T) {
	view := requestDetailView(metrics.Record{InputTokens: new(int64(92004)), CacheReadTokens: new(int64(90000)), CacheWriteTokens: new(int64(2000)), OutputTokens: new(int64(9))})
	if !strings.Contains(view, "cache_read=90k cache_write=2k") {
		t.Fatalf("detail = %s", view)
	}
}

// A compressed body is larger than its size on the wire, so the wire size
// can't be used as the total.
func TestTruncatedCompressedPayloadHasNoBogusTotal(t *testing.T) {
	lines := strings.Join(payloadDetailLines([]byte("abcdef"), 3, true, true, false, 80), "\n")
	if !strings.Contains(lines, "(truncated: showing the first 6 bytes)") {
		t.Fatalf("lines = %s", lines)
	}
}
