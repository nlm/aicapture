package tui

import (
	"math"
	"strings"
)

var blocks = []rune(" ▁▂▃▄▅▆▇█")

// bars draws one column per value, NaN being unknown.
func bars(values []float64, barWidth, height int, c ink) []line {
	top := 0.0
	for _, v := range values {
		if !math.IsNaN(v) {
			top = max(top, v)
		}
	}
	out := make([]line, height)
	for y := range height {
		var b strings.Builder
		for _, v := range values {
			level := 0
			if v > 0 && top > 0 {
				level = max(1, int(math.Round(v/top*float64(height*8))))
			}
			part := max(0, min(8, level-(height-1-y)*8))
			b.WriteString(strings.Repeat(string(blocks[part]), barWidth))
		}
		out[y] = line{{text: b.String(), ink: c}}
	}
	return out
}

// barCount is how many bars fit next to each other, and how wide they are.
func barCount(width int) (n, barWidth int) {
	barWidth = max(1, (width+15)/30)
	return max(1, width/barWidth), barWidth
}

// chart draws values over the time window, height rows in all.
func chart(title string, now line, values []float64, c ink, since string, width, height int) *frame {
	f := newFrame(width, height)
	f.sides(dim(title), now)
	_, barWidth := barCount(width)
	n := max(1, height-2)
	known := false
	for _, v := range values {
		known = known || v > 0
	}
	if known {
		f.add(bars(values, barWidth, n, c)...)
	} else {
		f.blank((n - 1) / 2)
		f.add(dim("nothing yet"))
		f.blank(height - 1 - len(f.rows))
	}
	f.sides(dim(since), dim("now"))
	return f
}
