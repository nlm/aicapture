package store

import (
	"testing"
	"time"
)

func TestExternalFlowRoundtripAndPrune(t *testing.T) {
	s := openTemp(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	f := ExternalFlow{
		FlowID: "tls|c1", Probe: "tls", ConnectionID: "c1",
		FirstSeen: now.Add(-time.Minute), LastSeen: now,
		PID: 42, PName: "crush", LocalAddr: "10.0.0.2:55555", RemoteAddr: "203.0.113.9:443",
		Host: "api.example.com", Protocol: "http/2", BytesOut: 120, BytesIn: 340,
		Requests: 2, Errors: 1, Unparsed: true, Closed: true,
	}
	if err := s.SaveExternalFlow(f); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListExternalFlows(now.Add(-time.Hour), 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("flows = %+v err=%v", got, err)
	}
	g := got[0]
	if g.FlowID != f.FlowID || g.Probe != "tls" || g.PName != "crush" || g.Host != f.Host ||
		g.BytesOut != 120 || g.BytesIn != 340 || g.Requests != 2 || g.Errors != 1 ||
		!g.Unparsed || !g.Closed || !g.LastSeen.Equal(now) {
		t.Fatalf("flow mismatch: %+v", g)
	}
	if empty, err := s.ListExternalFlows(now.Add(time.Second), 10); err != nil || len(empty) != 0 {
		t.Fatalf("future since = %+v err=%v", empty, err)
	}
	old := f
	old.FlowID = "tls|old"
	old.FirstSeen = now.Add(-72 * time.Hour)
	old.LastSeen = now.Add(-48 * time.Hour)
	if err := s.SaveExternalFlow(old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prune(now, 1); err != nil {
		t.Fatal(err)
	}
	left, err := s.ListExternalFlows(time.Time{}, 10)
	if err != nil || len(left) != 1 || left[0].FlowID != f.FlowID {
		t.Fatalf("after prune = %+v err=%v", left, err)
	}
}
