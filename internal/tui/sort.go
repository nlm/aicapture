package tui

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nlm/aicapture/internal/metrics"
)

// sortOrders are what the s key goes through. The first is the default.
var sortOrders = [screenCount][]string{
	screenAgents:   {"requests", "ttft", "speed", "input", "output", "errors", "traffic", "agent"},
	screenRequests: {"time", "ttft", "total", "speed", "input", "output", "status", "agent", "model"},
	screenTraffic:  {"bytes", "conns", "sent", "received", "seen", "name"},
	screenHealth:   {""},
}

// order sorts by a number, highest first. Entries without one come last.
func order[T any](list []T, reverse bool, of func(T) float64) {
	slices.SortStableFunc(list, func(a, b T) int {
		x, y := of(a), of(b)
		switch {
		case math.IsNaN(x) || math.IsNaN(y):
			return cmp.Compare(y, x) // NaN is the lowest
		case reverse:
			return cmp.Compare(x, y)
		}
		return cmp.Compare(y, x)
	})
}

func orderText[T any](list []T, reverse bool, of func(T) string) {
	slices.SortStableFunc(list, func(a, b T) int {
		c := strings.Compare(of(a), of(b))
		if reverse {
			return -c
		}
		return c
	})
}

func sortAgents(list []agent, s sorting) []agent {
	order(list, false, func(a agent) float64 { return float64(a.transferred) })
	by := cmp.Or(s.by, sortOrders[screenAgents][0])
	if by == "agent" {
		orderText(list, s.reverse, func(a agent) string { return a.name })
		return list
	}
	order(list, s.reverse, func(a agent) float64 {
		switch by {
		case "ttft":
			return a.ttft50
		case "speed":
			return a.tps50
		case "input":
			return float64(a.usage.in)
		case "output":
			return float64(a.usage.out)
		case "errors":
			return float64(a.errors) / float64(a.finished)
		case "traffic":
			return float64(a.lastMinute)
		}
		return float64(len(a.requests))
	})
	return list
}

// sortRequests expects the newest first.
func sortRequests(list []metrics.Record, s sorting, now time.Time) []metrics.Record {
	switch by := cmp.Or(s.by, sortOrders[screenRequests][0]); by {
	case "time":
		if s.reverse {
			slices.Reverse(list)
		}
	case "agent":
		orderText(list, s.reverse, func(r metrics.Record) string { return r.Agent })
	case "model":
		orderText(list, s.reverse, func(r metrics.Record) string { return r.Model })
	default:
		order(list, s.reverse, func(r metrics.Record) float64 {
			switch by {
			case "ttft":
				return value(r.TTFTMS)
			case "total":
				return totalMS(r, now)
			case "speed":
				return value(r.OutputTPS)
			case "status":
				return float64(r.Status)
			case "input":
				if r.InputTokens != nil {
					return float64(*r.InputTokens)
				}
			case "output":
				if n, _ := outputTokens(r); n >= 0 {
					return float64(n)
				}
			}
			return math.NaN()
		})
	}
	return list
}

// totalMS is how long a request took, or has been running.
func totalMS(r metrics.Record, now time.Time) float64 {
	if !r.Finished {
		start := r.RequestSentAt
		if start.IsZero() {
			start = r.StartedAt
		}
		return max(0, now.Sub(start).Seconds()*1000)
	}
	return value(r.TotalMS)
}
