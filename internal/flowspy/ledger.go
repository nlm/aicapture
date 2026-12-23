//go:build linux

package flowspy

import (
	"bytes"
	"net/netip"
	"time"
)

// flowRetention is how long idle connections are remembered.
const flowRetention = 10 * time.Minute

// crowdedRetention applies instead when the kernel's list gets full.
const crowdedRetention = 5 * time.Second

// goneRetention is for events that are still on the way when the kernel has
// already removed a connection.
const goneRetention = 10 * time.Second

// ledger holds what was already passed on of the kernel's running totals, to
// tell what is new. Totals can arrive late, or twice, but nothing gets lost
// when some of them don't arrive.
type ledger map[bpfFlowKey]*ledgerEntry

type ledgerEntry struct {
	flow bpfFlow
	gone time.Time // since when the kernel doesn't know it anymore
}

// news returns what flow adds to the totals known so far.
func (l ledger) news(key bpfFlowKey, flow bpfFlow) (added bpfFlow, isNew bool) {
	if flow.Born == 0 {
		return added, false // the kernel knew nothing about it
	}
	entry := l[key]
	switch {
	case entry == nil || flow.Born > entry.flow.Born:
		l[key] = &ledgerEntry{flow: flow}
		return flow, true
	case flow.Born < entry.flow.Born:
		return added, false // an earlier connection with the same addresses
	}
	entry.gone = time.Time{}
	known := &entry.flow
	take := func(known *uint64, now uint64) uint64 {
		before := *known
		*known = max(before, now)
		return *known - before
	}
	added.BytesOut = take(&known.BytesOut, flow.BytesOut)
	added.BytesIn = take(&known.BytesIn, flow.BytesIn)
	added.PacketsOut = take(&known.PacketsOut, flow.PacketsOut)
	added.PacketsIn = take(&known.PacketsIn, flow.PacketsIn)
	return added, false
}

// handle passes on what an event of the kernel tells.
func (l ledger) handle(ev bpfEvent, payload []byte, emit func(SocketEvent)) {
	key := bpfFlowKey{Pid: ev.Pid, Protocol: ev.Protocol, Family: ev.Family, Sport: ev.Sport, Dport: ev.Dport, Saddr: ev.Saddr, Daddr: ev.Daddr}
	l.tell(key, ev.Flow, EventKind(ev.Kind), wallTime(ev.KtimeNs), commString(ev.Comm), payload, emit)
}

// sweep passes on what the events didn't tell. It gets all flows that the
// kernel knows.
func (l ledger) sweep(flows map[bpfFlowKey]bpfFlow, now time.Time, emit func(SocketEvent)) {
	for key, flow := range flows {
		kind := EventKind(0)
		if flow.Flags&flowClosed != 0 {
			kind = EventClose
		}
		l.tell(key, flow, kind, wallTime(flow.Last), commString(flow.Comm), nil, emit)
	}
	for key, entry := range l {
		// An event about its end can still be on the way.
		if _, known := flows[key]; known {
			entry.gone = time.Time{}
		} else if entry.gone.IsZero() {
			entry.gone = now
		} else if now.Sub(entry.gone) > goneRetention {
			delete(l, key)
		}
	}
}

func (l ledger) tell(key bpfFlowKey, flow bpfFlow, kind EventKind, at time.Time, comm string, payload []byte, emit func(SocketEvent)) {
	proto := protocolFromNumber(key.Protocol)
	local, okLocal := addrFromBPF(key.Family, key.Saddr)
	remote, okRemote := addrFromBPF(key.Family, key.Daddr)
	if proto == "" || !okLocal || !okRemote {
		return
	}
	ev := SocketEvent{
		Time:       at,
		PID:        int64(key.Pid),
		Comm:       comm,
		Protocol:   proto,
		LocalAddr:  netip.AddrPortFrom(local, key.Sport),
		RemoteAddr: netip.AddrPortFrom(remote, key.Dport),
	}
	send := func(kind EventKind, size, packets uint64, payload []byte) {
		ev := ev
		ev.Kind, ev.Bytes, ev.Packets, ev.Payload = kind, int64(size), int64(packets), payload
		emit(ev)
	}
	added, isNew := l.news(key, flow)
	if isNew {
		send(EventOpen, 0, 0, nil)
	}
	var sent, received []byte
	if kind == EventRecv {
		received = payload
	} else {
		sent = payload
	}
	if added.PacketsOut > 0 || len(sent) > 0 {
		send(EventSend, added.BytesOut, added.PacketsOut, sent)
	}
	if added.PacketsIn > 0 || len(received) > 0 {
		send(EventRecv, added.BytesIn, added.PacketsIn, received)
	}
	if kind == EventClose {
		send(EventClose, 0, 0, nil)
		delete(l, key)
	}
}

func commString(comm [16]uint8) string {
	name, _, _ := bytes.Cut(comm[:], []byte{0})
	return string(name)
}
