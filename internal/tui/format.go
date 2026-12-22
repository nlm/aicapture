package tui

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// trimFixed formats v with at most decimals fractional digits, trimming
// trailing zeros and a trailing decimal point.
func trimFixed(v float64, decimals int) string {
	scale := math.Pow10(decimals)
	r := math.Round(v*scale) / scale
	if r == 0 {
		r = 0 // normalize negative zero
	}
	s := strconv.FormatFloat(r, 'f', decimals, 64)
	if strings.ContainsRune(s, '.') {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	return s
}

func formatDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	switch {
	case d < time.Millisecond:
		d = d.Round(10 * time.Nanosecond)
	case d < time.Second:
		d = d.Round(10 * time.Microsecond)
	default:
		d = d.Round(10 * time.Millisecond)
	}
	if d <= 0 {
		return "0s"
	}
	return d.String()
}

func formatBytes(n int64) string {
	v := float64(n)
	sign := ""
	if v < 0 {
		sign = "-"
		v = -v
	}
	units := []string{"B", "KiB", "MiB", "GiB"}
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return sign + trimFixed(v, 1) + units[i]
}

func formatCount(n int64) string {
	v := float64(n)
	sign := ""
	if v < 0 {
		sign = "-"
		v = -v
	}
	units := []string{"", "k", "M", "B"}
	i := 0
	for v >= 1000 && i < len(units)-1 {
		v /= 1000
		i++
	}
	return sign + trimFixed(v, 2) + units[i]
}

func formatRate(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "-"
	}
	return trimFixed(v, 1) + " tok/s"
}

func formatPercent(frac float64) string {
	if math.IsNaN(frac) || math.IsInf(frac, 0) {
		return "-"
	}
	if frac == 0 {
		return "0%"
	}
	if math.Abs(frac) < 0.001 {
		return "<0.1%"
	}
	return trimFixed(frac*100, 1) + "%"
}
