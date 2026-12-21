package flowspy

import (
	"context"
	"net/netip"
	"time"
)

// EventKind identifies a socket lifecycle or data event delivered by a Source.
type EventKind uint8

const (
	EventOpen EventKind = iota + 1
	EventSend
	EventRecv
	EventClose
)

// SocketEvent is a single process-scoped socket observation. Payload is a
// bounded copy of client bytes used only transiently for host extraction.
type SocketEvent struct {
	Kind       EventKind
	Time       time.Time
	PID        int64
	Comm       string
	Protocol   string
	LocalAddr  netip.AddrPort
	RemoteAddr netip.AddrPort
	Bytes      int64
	Payload    []byte
}

// Source produces process-scoped socket events for the collector.
type Source interface {
	Run(ctx context.Context, emit func(SocketEvent)) error
	SetScope(pids []int64) error
	Close() error
}
