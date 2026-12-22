package tui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const none = "-"

// known shows a missing value as a dash.
func known(ok bool, text string) line {
	if !ok {
		return dim(none)
	}
	return txt(text)
}

// formatMS formats milliseconds.
func formatMS(ms float64) string {
	if math.IsNaN(ms) || math.IsInf(ms, 0) {
		return none
	}
	return formatSeconds(ms / 1000)
}

// formatTotal is less exact, for what takes longer.
func formatTotal(ms float64) string {
	if s := ms / 1000; s >= 0.05 && s < 99.95 {
		return strconv.FormatFloat(s, 'f', 1, 64) + "s"
	}
	return formatMS(ms)
}

func formatSeconds(s float64) string {
	s = max(0, s)
	switch {
	case s > 0 && s < 0.00995:
		return "<0.01s"
	case s < 9.995:
		return strconv.FormatFloat(s, 'f', 2, 64) + "s"
	case s < 99.95:
		return strconv.FormatFloat(s, 'f', 1, 64) + "s"
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", int(s)/60, int(s)%60)
	}
	return fmt.Sprintf("%dh%02dm", int(s)/3600, int(s)/60%60)
}

func formatCount(n int64) string {
	v := float64(n)
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case v < 999_950:
		return shorten(v/1e3) + "k"
	case v < 999_950_000:
		return shorten(v/1e6) + "M"
	}
	return shorten(v/1e9) + "B"
}

// formatTokens is for a single request: 42k rather than 42.0k.
func formatTokens(n int64) string {
	if n >= 10_000 && n < 99_950 {
		return strconv.FormatFloat(float64(n)/1000, 'f', 0, 64) + "k"
	}
	return formatCount(n)
}

func shorten(v float64) string {
	if v >= 99.95 {
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
	return strconv.FormatFloat(v, 'f', 1, 64)
}

// formatNumber writes a number out in full.
func formatNumber(n int64) string {
	s := strconv.FormatInt(n, 10)
	var parts []string
	for len(s) > 3 {
		parts = append([]string{s[len(s)-3:]}, parts...)
		s = s[:len(s)-3]
	}
	return strings.Join(append([]string{s}, parts...), ",")
}

func formatBytes(n int64) string {
	const mib = 1 << 20
	v := float64(n)
	switch {
	case n < 1024:
		return strconv.FormatInt(n, 10) + " B"
	case v < 0.095*mib:
		return strconv.FormatFloat(v/1024, 'f', 0, 64) + " KiB"
	case v < 1023.95*mib:
		return strconv.FormatFloat(v/mib, 'f', 1, 64) + " MiB"
	}
	return strconv.FormatFloat(v/(1024*mib), 'f', 1, 64) + " GiB"
}

func formatPercent(part, whole int64) string {
	if whole <= 0 {
		return none
	}
	p := float64(part) / float64(whole) * 100
	switch {
	case part == 0:
		return "0%"
	case p < 0.1:
		return "<0.1%"
	case p >= 99.95:
		return "100%"
	}
	return strconv.FormatFloat(p, 'f', 1, 64) + "%"
}

func formatAgo(d time.Duration) string {
	switch {
	case d < 2*time.Second:
		return "now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh ago", int(d.Hours()))
}

func formatClock(t time.Time) string {
	if t.IsZero() {
		return none
	}
	return t.Local().Format("15:04:05")
}

func formatWindow(d time.Duration) string {
	switch {
	case d >= 24*time.Hour && d%(24*time.Hour) == 0 && d > 24*time.Hour:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d >= time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d >= time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return d.String()
}

// count adds an s to what, unless n is 1.
func count(n int, what string) string {
	if n != 1 {
		if strings.HasSuffix(what, "s") {
			what += "e"
		}
		what += "s"
	}
	return formatNumber(int64(n)) + " " + what
}
