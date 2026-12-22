package tui

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFormats(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{formatMS(1020), "1.02s"}, {formatMS(0.3), "<0.01s"}, {formatMS(0), "0.00s"}, {formatMS(12400), "12.4s"}, {formatMS(99960), "1m39s"},
		{formatMS(125000), "2m05s"}, {formatMS(3700_000), "1h01m"}, {formatMS(math.NaN()), "-"}, {formatMS(math.Inf(1)), "-"},
		{formatCount(888), "888"}, {formatCount(1400), "1.4k"}, {formatCount(128_204), "128k"}, {formatCount(999_960), "1.0M"},
		{formatCount(5_100_000), "5.1M"}, {formatCount(2_000_000_000), "2.0B"},
		{formatNumber(7), "7"}, {formatNumber(128204), "128,204"}, {formatNumber(1000000), "1,000,000"},
		{formatBytes(12), "12 B"}, {formatBytes(52429), "51 KiB"}, {formatBytes(3250586), "3.1 MiB"}, {formatBytes(3 << 30), "3.0 GiB"},
		{formatPercent(2, 41), "4.9%"}, {formatPercent(0, 3), "0%"}, {formatPercent(1, 5000), "<0.1%"}, {formatPercent(3, 3), "100%"}, {formatPercent(0, 0), "-"},
		{formatAgo(0), "now"}, {formatAgo(20 * time.Second), "20s ago"}, {formatAgo(6 * time.Minute), "6m ago"}, {formatAgo(3 * time.Hour), "3h ago"},
		{formatWindow(15 * time.Minute), "15m"}, {formatWindow(time.Hour), "1h"}, {formatWindow(24 * time.Hour), "24h"}, {formatWindow(48 * time.Hour), "2d"}, {formatWindow(90 * time.Second), "1m30s"},
		{count(1, "process"), "1 process"}, {count(4, "process"), "4 processes"}, {count(1234, "request"), "1,234 requests"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}

func TestTextFromOutsideCannotControlTheTerminal(t *testing.T) {
	got := clean("a\x1b[31mb\x1b]0;title\x07c\nd\te\u202ef\x00g\xffh")
	if strings.ContainsAny(got, "\x1b\x07\n\t\x00\u202e") || !strings.HasPrefix(got, "abc d e") {
		t.Fatalf("%q", got)
	}
}

func TestLineFit(t *testing.T) {
	l := line{sp("claude", inkBlue), sp(" opus", inkText)}
	for w := range 16 {
		for _, right := range []bool{false, true} {
			if got := l.fit(w, right); got.width() != w {
				t.Errorf("width %d: %q", w, got.plain())
			}
		}
	}
	if got := l.fit(8, false).plain(); got != "claude …" {
		t.Errorf("%q", got)
	}
	if got := txt("日本語テキスト").fit(6, false); got.width() != 6 {
		t.Errorf("%q", got.plain())
	}
	if got := l.fit(13, true).plain(); got != "  claude opus" {
		t.Errorf("%q", got)
	}
}

func TestLayoutDropsTheLeastImportantColumns(t *testing.T) {
	cols := []column{{width: 20, min: 10}, {width: 10, drop: 2}, {width: 10, drop: 1}, {width: 10}}
	for _, tc := range []struct {
		width   int
		visible []int
	}{{100, []int{0, 1, 2, 3}}, {50, []int{0, 1, 2, 3}}, {40, []int{0, 1, 2, 3}}, {39, []int{0, 2, 3}}, {29, []int{0, 3}}, {5, []int{0, 3}}} {
		visible, widths := layout(cols, tc.width)
		if !slices.Equal(visible, tc.visible) {
			t.Errorf("width %d: columns %v", tc.width, visible)
		}
		sum := 0
		for _, w := range widths {
			sum += w
		}
		if sum > tc.width || sum < tc.width-len(widths) && tc.width >= 20 {
			t.Errorf("width %d: widths %v", tc.width, widths)
		}
	}
}

func TestBarsScaleToTheHighestValue(t *testing.T) {
	got := bars([]float64{0, math.NaN(), 0.001, 1, 2}, 1, 2, inkBlue)
	if a, b := got[0].plain(), got[1].plain(); a != "    █" || b != "  ▁██" {
		t.Fatalf("\n%q\n%q", a, b)
	}
	if n, w := barCount(37); n != 37 || w != 1 {
		t.Errorf("%d bars, %d wide", n, w)
	}
	if n, w := barCount(58); n != 29 || w != 2 {
		t.Errorf("%d bars, %d wide", n, w)
	}
}

func TestWindowKeepsTheSelectionVisible(t *testing.T) {
	for _, tc := range []struct{ total, n, scroll, selected, want int }{
		{5, 10, 0, 4, 0}, {20, 5, 0, 7, 3}, {20, 5, 10, 7, 7}, {20, 5, 19, -1, 15}, {20, 5, 5, 6, 5}, {0, 5, 0, 0, 0},
	} {
		if got := window(tc.total, tc.n, tc.scroll, tc.selected); got != tc.want {
			t.Errorf("%+v: %d", tc, got)
		}
	}
}
