package metrics

import (
	"encoding/json"
	"testing"
)

func TestPercentileNearestRank(t *testing.T) {
	if got := Percentile(nil, 50); got != 0 {
		t.Fatalf("empty = %v", got)
	}
	vals := []float64{20, 80}
	if got := Percentile(vals, 50); got != 20 {
		t.Fatalf("p50 = %v", got)
	}
	if got := Percentile(vals, 95); got != 80 {
		t.Fatalf("p95 = %v", got)
	}
	if got := Percentile([]float64{5, 10, 15, 20}, 50); got != 10 {
		t.Fatalf("p50 four = %v", got)
	}
}

func TestInt64Val(t *testing.T) {
	cases := []struct {
		in   any
		want int64
		ok   bool
	}{
		{float64(3), 3, true},
		{int64(4), 4, true},
		{int(5), 5, true},
		{json.Number("12"), 12, true},
		{json.Number("bad"), 0, false},
		{"6", 0, false},
	}
	for _, tc := range cases {
		got, ok := int64Val(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("int64Val(%#v) = %d, %v; want %d, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
