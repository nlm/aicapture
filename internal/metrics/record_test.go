package metrics

import "testing"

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
