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
	// EventDecodeError reports that the rest of a body can't be decompressed.
	// The exchange carries on, with sizes and timings only.
	EventDecodeError
	// EventDataLost reports that some of an exchange's bytes were never
	// captured. Lost says how many; Direction says which side they were on.
	EventDataLost
	// EventGap reports bytes missing from a connection as a whole. Err is set
	// when the connection can't be read again until it reconnects.
	EventGap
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
	// EncodedSize is the size of a compressed body chunk as sent. Data then
	// holds what it decoded to, which may be nothing.
	EncodedSize int
	Lost        int64
	Direction   string
}

// WireSize is the number of body bytes sent for this event.
func (e Event) WireSize() int {
	if e.EncodedSize > 0 {
		return e.EncodedSize
	}
	return len(e.Data)
}

type Sink func(Event)

var (
	ErrIncomplete = errors.New("incomplete")
	ErrUnparsed   = errors.New("unparsed")
	ErrDataLost   = errors.New("data missing from capture")
)
