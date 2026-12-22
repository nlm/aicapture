package tui

import (
	"math"
	"testing"
	"time"
)

func TestFormatDuration(t *testing.T) {
	cases := map[time.Duration]string{
		0:                      "0s",
		850 * time.Microsecond: "850µs",
		// 12.012921ms rounds to two decimal places in the displayed unit.
		12*time.Millisecond + 12921*time.Nanosecond: "12.01ms",
		2*time.Second + 512*time.Millisecond:        "2.51s",
		62 * time.Second:                            "1m2s",
		time.Hour + 2*time.Minute + 3*time.Second:   "1h2m3s",
	}
	for in, want := range cases {
		if got := formatDuration(in); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", in, got, want)
		}
	}
	if got := formatDuration(-time.Second); got != "0s" {
		t.Errorf("negative = %q, want 0s", got)
	}
}

func TestFormatUnits(t *testing.T) {
	if got := formatBytes(2048); got != "2KiB" {
		t.Errorf("bytes = %q", got)
	}
	if got := formatBytes(12698); got != "12.4KiB" {
		t.Errorf("bytes = %q", got)
	}
	if got := formatBytes(512); got != "512B" {
		t.Errorf("bytes = %q", got)
	}
	if got := formatCount(998); got != "998" {
		t.Errorf("count = %q", got)
	}
	if got := formatCount(1250); got != "1.25k" {
		t.Errorf("count = %q", got)
	}
	if got := formatCount(1_200_000); got != "1.2M" {
		t.Errorf("count = %q", got)
	}
	if got := formatRate(182.34); got != "182.3 tok/s" {
		t.Errorf("rate = %q", got)
	}
	if got := formatPercent(0.0042); got != "0.4%" {
		t.Errorf("pct = %q", got)
	}
	if got := formatPercent(0.0004); got != "<0.1%" {
		t.Errorf("pct = %q", got)
	}
	if got := formatPercent(0); got != "0%" {
		t.Errorf("pct = %q", got)
	}
	if got := formatRate(math.NaN()); got != "-" {
		t.Errorf("NaN rate = %q", got)
	}
	if got := formatPercent(math.NaN()); got != "-" {
		t.Errorf("NaN pct = %q", got)
	}
}

func TestFormatEdgeCases(t *testing.T) {
	if got := formatDuration(1234 * time.Nanosecond); got != "1.23µs" {
		t.Errorf("tiny duration = %q, want 1.23µs", got)
	}
	if got := formatRate(math.Inf(1)); got != "-" {
		t.Errorf("Inf rate = %q, want -", got)
	}
	if got := formatPercent(math.Inf(-1)); got != "-" {
		t.Errorf("Inf pct = %q, want -", got)
	}
	if got := formatRate(0); got != "0 tok/s" {
		t.Errorf("zero rate = %q, want 0 tok/s", got)
	}
	if got := formatPercent(1); got != "100%" {
		t.Errorf("full pct = %q, want 100%%", got)
	}
}
