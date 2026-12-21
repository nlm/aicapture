package httpstream

import (
	"errors"
	"time"
)

type EventKind int

const (
	EventRequestHeaders EventKind = iota + 1
	EventRequestBodyChunk
	EventRequestBodyComplete
	EventResponseHeaders
	EventResponseBodyChunk
	EventResponseBodyComplete
	EventSSE
	EventError
)

type SSEEvent struct {
	Event string
	ID    string
	Data  []byte
}

type RequestMeta struct {
	Protocol string
	Method   string
	Path     string
	Host     string
	Headers  map[string][]string
}

type ResponseMeta struct {
	Status  int
	Headers map[string][]string
}

type Event struct {
	Time         time.Time
	Probe        string
	ExchangeID   string
	ConnectionID string
	StreamID     string
	PID          int64
	PName        string
	Kind         EventKind
	Request      *RequestMeta
	Response     *ResponseMeta
	SSE          *SSEEvent
	Data         []byte
	Err          error
}

type Sink func(Event)

var (
	ErrIncomplete = errors.New("incomplete")
	ErrUnparsed   = errors.New("unparsed")
)
