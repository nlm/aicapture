package live

import (
	"testing"
	"time"
)

func sumSince(f Flow, since time.Time) (out, in int64) {
	for _, a := range f.Activity {
		if !a.At.Before(since) {
			out += a.Out
			in += a.In
		}
	}
	return out, in
}

func TestFlowActivityHoldsWhatWasAddedWhen(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s := New(Options{Now: func() time.Time { return now }})
	f := Flow{FlowID: "f", FirstSeen: now, LastSeen: now, BytesOut: 100, BytesIn: 1000}
	s.UpsertFlow(f)
	f.LastSeen, f.BytesOut = now.Add(3*time.Second), 150
	s.UpsertFlow(f)
	s.UpsertFlow(f) // nothing new
	f.LastSeen, f.BytesIn = now.Add(5*time.Minute), 1700
	s.UpsertFlow(f)

	got := s.ListFlows(Query{})[0]
	if len(got.Activity) != 2 {
		t.Fatalf("activity = %+v", got.Activity)
	}
	if out, in := sumSince(got, now); out != 150 || in != 1700 {
		t.Fatalf("total %d out, %d in", out, in)
	}
	if out, in := sumSince(got, now.Add(4*time.Minute)); out != 0 || in != 700 {
		t.Fatalf("last minute %d out, %d in", out, in)
	}
	got.Activity[0].Out = -1
	if s.ListFlows(Query{})[0].Activity[0].Out == -1 {
		t.Fatal("the caller can change the stored history")
	}
}

func TestFlowActivityStaysSmallAndComplete(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start
	s := New(Options{Now: func() time.Time { return now }})
	f := Flow{FlowID: "f", FirstSeen: start}
	for now.Before(start.Add(23 * time.Hour)) {
		now = now.Add(5 * time.Second)
		f.LastSeen = now
		f.BytesOut++
		s.UpsertFlow(f)
	}
	got := s.ListFlows(Query{})[0]
	if n := len(got.Activity); n > 300 {
		t.Fatalf("%d entries", n)
	}
	if out, _ := sumSince(got, start); out != f.BytesOut {
		t.Fatalf("%d of %d bytes", out, f.BytesOut)
	}
	if out, _ := sumSince(got, now.Add(-time.Minute)); out < 11 || out > 14 {
		t.Fatalf("last minute: %d", out)
	}
	if out, _ := sumSince(got, now.Add(-time.Hour)); out < 710 || out > 730 {
		t.Fatalf("last hour: %d", out)
	}
}
