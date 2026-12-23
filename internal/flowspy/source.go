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
	Cgroup     string
	Bytes      int64
	Packets    int64 // 0 stands for one, if there are bytes
	Payload    []byte
}

// Source produces process-scoped socket events for the collector.
type Source interface {
	Run(ctx context.Context, emit func(SocketEvent)) error
	SetScope(pids []int64) error
	Close() error
}

// WakeNotifier is optionally implemented by Sources that can signal when scope
// membership may have changed (for example exec/exit wake events), letting the
// Collector refresh process scope immediately instead of waiting for its tick.
type WakeNotifier interface {
	Wake() <-chan struct{}
}

// LossCounter is optionally implemented by Sources that can miss events.
type LossCounter interface {
	// Lost returns the events with a possible host name, or of connections that
	// there was no room for, and the processes, missed so far.
	Lost() (events, processes int64)
}

// ExecNotifier is optionally implemented by Sources that report every program
// start outside the scope, so that agents are seen from their first
// connection on.
type ExecNotifier interface {
	Execs() <-chan int64
	AddScope(pid int64) error
}
