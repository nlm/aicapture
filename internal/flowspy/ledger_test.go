//go:build linux

package flowspy

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestLedgerTellsOnlyWhatIsNew(t *testing.T) {
	key := bpfFlowKey{Pid: 7, Protocol: 6, Family: 2, Sport: 1000, Dport: 443, Daddr: [16]uint8{203, 0, 113, 7}}
	event := func(kind EventKind, born, out, in uint64) bpfEvent {
		return bpfEvent{Kind: uint32(kind), Pid: key.Pid, Protocol: key.Protocol, Family: key.Family, Sport: key.Sport, Dport: key.Dport,
			Daddr: key.Daddr, Flow: totals(born, out, in)}
	}
	l := ledger{}
	var got []string
	emit := func(ev SocketEvent) {
		name := map[EventKind]string{EventOpen: "open", EventSend: "send", EventRecv: "recv", EventClose: "close"}[ev.Kind]
		got = append(got, fmt.Sprintf("%s %d/%d%s", name, ev.Bytes, ev.Packets, ev.Payload))
	}
	now := time.Now()
	for _, step := range []struct {
		what string
		do   func()
		want []string
	}{
		{"start", func() { l.handle(event(EventOpen, 1, 0, 0), nil, emit) }, []string{"open 0/0"}},
		{"first bytes", func() { l.handle(event(EventSend, 1, 10, 0), []byte(" hi"), emit) }, []string{"send 10/1 hi"}},
		{"after missed events", func() { l.handle(event(EventRecv, 1, 40, 50), nil, emit) }, []string{"send 30/3", "recv 50/5"}},
		{"look at the map", func() { l.sweep(map[bpfFlowKey]bpfFlow{key: totals(1, 60, 50)}, now, emit) }, []string{"send 20/2"}},
		{"late event", func() { l.handle(event(EventSend, 1, 50, 50), nil, emit) }, nil},
		{"gone from the map first", func() { l.sweep(nil, now, emit) }, nil},
		{"end", func() { l.handle(event(EventClose, 1, 70, 50), nil, emit) }, []string{"send 10/1", "close 0/0"}},
		{"same addresses again", func() { l.handle(event(EventSend, 2, 10, 0), nil, emit) }, []string{"open 0/0", "send 10/1"}},
		{"late from the one before", func() { l.handle(event(EventSend, 1, 90, 0), nil, emit) }, nil},
		{"end only in the map", func() {
			f := totals(2, 30, 0)
			f.Flags = flowClosed
			l.sweep(map[bpfFlowKey]bpfFlow{key: f}, now, emit)
		}, []string{"send 20/2", "close 0/0"}},
		{"end of an unknown one", func() { l.handle(event(EventClose, 0, 0, 0), nil, emit) }, []string{"close 0/0"}},
	} {
		got = nil
		step.do()
		if !slices.Equal(got, step.want) {
			t.Errorf("%s: %q, want %q", step.what, got, step.want)
		}
	}
	l.handle(event(EventOpen, 3, 0, 0), nil, emit)
	l.sweep(nil, now, emit)
	l.sweep(nil, now.Add(flowRetention+time.Second), emit)
	if len(l) != 0 {
		t.Errorf("%d entries kept", len(l))
	}
}

func totals(born, out, in uint64) bpfFlow {
	return bpfFlow{Born: born, BytesOut: out, PacketsOut: out / 10, BytesIn: in, PacketsIn: in / 10}
}
