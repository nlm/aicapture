package httpstream

import (
	"encoding/binary"
	"fmt"
	"mime"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http2/hpack"
)

const (
	h2FrameData         = 0x0
	h2FrameHeaders      = 0x1
	h2FrameRSTStream    = 0x3
	h2FrameContinuation = 0x9

	h2FlagEndStream  = 0x1
	h2FlagEndHeaders = 0x4
	h2FlagPadded     = 0x8
	h2FlagPriority   = 0x20
)

type h2HeaderAccum struct {
	streamID  uint32
	block     []byte
	endStream bool
}

type h2Stream struct {
	id           uint32
	reqHeaders   bool
	reqEnded     bool
	respHeaders  bool
	respEnded    bool
	errored      bool
	lastActivity time.Time
	sse          *SSEParser
	reqBody      bodyStream
	respBody     bodyStream
}

// stop releases the stream's decoders.
func (st *h2Stream) stop() {
	st.reqBody.stop()
	st.respBody.stop()
}

type http2Conn struct {
	connID   string
	probe    string
	sink     Sink
	reqBuf   []byte
	respBuf  []byte
	reqDec   *hpack.Decoder
	respDec  *hpack.Decoder
	streams  map[uint32]*h2Stream
	order    []uint32
	reqCont  *h2HeaderAccum
	respCont *h2HeaderAccum
	pid      int64
	pname    string
	closed   bool
}

func newHTTP2Conn(connID string, sink Sink) *http2Conn {
	return &http2Conn{
		connID:  connID,
		sink:    sink,
		reqDec:  hpack.NewDecoder(4096, nil),
		respDec: hpack.NewDecoder(4096, nil),
		streams: make(map[uint32]*h2Stream),
	}
}

func (c *http2Conn) setProbe(probe string) { c.probe = probe }

func (c *http2Conn) getStream(id uint32) *h2Stream {
	if st, ok := c.streams[id]; ok {
		return st
	}
	st := &h2Stream{id: id}
	c.streams[id] = st
	c.order = append(c.order, id)
	return st
}

func (c *http2Conn) emitStream(streamID uint32, kind EventKind, at time.Time, mod func(*Event)) {
	ev := Event{
		Time:         at,
		Probe:        c.probe,
		ExchangeID:   fmt.Sprintf("%s#%d", c.connID, streamID),
		ConnectionID: c.connID,
		StreamID:     strconv.FormatUint(uint64(streamID), 10),
		PID:          c.pid,
		PName:        c.pname,
		Kind:         kind,
	}
	if mod != nil {
		mod(&ev)
	}
	c.sink(ev)
}

// emitBodyChunk reports body bytes as sent and returns what they decode to.
func (c *http2Conn) emitBodyChunk(streamID uint32, body *bodyStream, kind EventKind, wire []byte, at time.Time) []byte {
	var data []byte
	var err error
	c.emitStream(streamID, kind, at, func(ev *Event) {
		err = body.decode(wire, ev)
		data = ev.Data
	})
	if err != nil {
		c.emitStream(streamID, EventDecodeError, at, func(ev *Event) { ev.Err = err })
	}
	return data
}

func (c *http2Conn) emitError(streamID uint32, err error, at time.Time) {
	c.emitStream(streamID, EventError, at, func(ev *Event) { ev.Err = err })
}

func (c *http2Conn) feed(direction string, data []byte, at time.Time, pid int64, pname string) {
	if c.closed {
		return
	}
	c.pid = pid
	c.pname = pname
	if direction == "request" {
		c.reqBuf = append(c.reqBuf, data...)
	} else {
		c.respBuf = append(c.respBuf, data...)
	}
	c.process(direction, at)
}

func (c *http2Conn) process(direction string, at time.Time) {
	var bufp *[]byte
	if direction == "request" {
		bufp = &c.reqBuf
	} else {
		bufp = &c.respBuf
	}
	for len(*bufp) >= 9 {
		b := *bufp
		length := int(b[0])<<16 | int(b[1])<<8 | int(b[2])
		if len(b) < 9+length {
			return
		}
		typ := b[3]
		flags := b[4]
		streamID := binary.BigEndian.Uint32(b[5:9]) & 0x7fffffff
		payload := b[9 : 9+length]
		*bufp = b[9+length:]
		if !c.handleFrame(direction, typ, flags, streamID, payload, at) {
			*bufp = nil
			return
		}
	}
}

func (c *http2Conn) handleFrame(direction string, typ, flags byte, streamID uint32, payload []byte, at time.Time) bool {
	var cont **h2HeaderAccum
	if direction == "request" {
		cont = &c.reqCont
	} else {
		cont = &c.respCont
	}
	if *cont != nil {
		if typ != h2FrameContinuation || streamID != (*cont).streamID {
			c.emitError((*cont).streamID, fmt.Errorf("http/2 malformed header continuation"), at)
			*cont = nil
			return false
		}
		(*cont).block = append((*cont).block, payload...)
		if flags&h2FlagEndHeaders != 0 {
			acc := *cont
			*cont = nil
			return c.finishHeaders(direction, acc.streamID, acc.block, acc.endStream, at)
		}
		return true
	}

	switch typ {
	case h2FrameHeaders:
		if streamID == 0 {
			c.emitError(0, fmt.Errorf("http/2 HEADERS on stream 0"), at)
			return false
		}
		data := payload
		padLen := 0
		if flags&h2FlagPadded != 0 {
			if len(data) < 1 {
				c.emitError(streamID, fmt.Errorf("http/2 malformed padded HEADERS"), at)
				return false
			}
			padLen = int(data[0])
			data = data[1:]
		}
		if flags&h2FlagPriority != 0 {
			if len(data) < 5 {
				c.emitError(streamID, fmt.Errorf("http/2 malformed priority HEADERS"), at)
				return false
			}
			data = data[5:]
		}
		if padLen > len(data) {
			c.emitError(streamID, fmt.Errorf("http/2 padding exceeds HEADERS payload"), at)
			return false
		}
		block := data[:len(data)-padLen]
		endStream := flags&h2FlagEndStream != 0
		if flags&h2FlagEndHeaders != 0 {
			return c.finishHeaders(direction, streamID, block, endStream, at)
		}
		*cont = &h2HeaderAccum{streamID: streamID, block: append([]byte(nil), block...), endStream: endStream}
		return true
	case h2FrameContinuation:
		if streamID != 0 {
			c.emitError(streamID, fmt.Errorf("http/2 unexpected CONTINUATION"), at)
		}
		return true
	case h2FrameData:
		if streamID == 0 {
			return true
		}
		data := payload
		padLen := 0
		if flags&h2FlagPadded != 0 {
			if len(data) < 1 {
				c.emitError(streamID, fmt.Errorf("http/2 malformed padded DATA"), at)
				return false
			}
			padLen = int(data[0])
			data = data[1:]
		}
		if padLen > len(data) {
			c.emitError(streamID, fmt.Errorf("http/2 padding exceeds DATA payload"), at)
			return false
		}
		data = data[:len(data)-padLen]
		st := c.getStream(streamID)
		st.lastActivity = at
		if !st.errored {
			if len(data) > 0 {
				cp := append([]byte(nil), data...)
				if direction == "request" {
					c.emitBodyChunk(streamID, &st.reqBody, EventRequestBodyChunk, cp, at)
				} else {
					cp = c.emitBodyChunk(streamID, &st.respBody, EventResponseBodyChunk, cp, at)
					if st.sse != nil {
						for _, s := range st.sse.Feed(cp) {
							ev := s
							c.emitStream(streamID, EventSSE, at, func(e *Event) { e.SSE = &ev })
						}
					}
				}
			}
			if flags&h2FlagEndStream != 0 {
				if direction == "request" {
					st.reqEnded = true
					st.reqBody.stop()
					c.emitStream(streamID, EventRequestBodyComplete, at, nil)
				} else {
					st.respEnded = true
					st.stop()
					c.emitStream(streamID, EventResponseBodyComplete, at, nil)
				}
			}
		}
		return true
	case h2FrameRSTStream:
		if len(payload) < 4 {
			c.emitError(streamID, fmt.Errorf("http/2 malformed RST_STREAM"), at)
			return false
		}
		code := binary.BigEndian.Uint32(payload[:4])
		st := c.getStream(streamID)
		st.lastActivity = at
		st.errored = true
		st.reqEnded = true
		st.respEnded = true
		st.stop()
		c.emitError(streamID, fmt.Errorf("http/2 rst_stream code %d", code), at)
		return true
	default:
		return true
	}
}

func (c *http2Conn) finishHeaders(direction string, streamID uint32, block []byte, endStream bool, at time.Time) bool {
	var dec **hpack.Decoder
	if direction == "request" {
		dec = &c.reqDec
	} else {
		dec = &c.respDec
	}
	fields, err := (*dec).DecodeFull(block)
	if err != nil {
		c.emitError(streamID, fmt.Errorf("http/2 hpack decode: %w", err), at)
		*dec = hpack.NewDecoder(4096, nil)
		return false
	}
	st := c.getStream(streamID)
	st.lastActivity = at
	if st.errored {
		return true
	}
	if direction == "request" {
		if !st.reqHeaders {
			st.reqHeaders = true
			method, path, host := "", "", ""
			headers := map[string][]string{}
			for _, f := range fields {
				switch f.Name {
				case ":method":
					method = f.Value
				case ":path":
					path = f.Value
				case ":authority":
					host = f.Value
				default:
					if strings.HasPrefix(f.Name, ":") {
						continue
					}
					headers[f.Name] = append(headers[f.Name], f.Value)
				}
			}
			if host == "" {
				if vals := headers["host"]; len(vals) > 0 {
					host = vals[0]
				}
			}
			meta := &RequestMeta{Protocol: "h2", Method: method, Path: path, Host: host, Headers: headers}
			c.emitStream(streamID, EventRequestHeaders, at, func(ev *Event) { ev.Request = meta })
			if err := st.reqBody.start(firstHeader(headers, "content-encoding")); err != nil {
				c.emitStream(streamID, EventDecodeError, at, func(ev *Event) { ev.Err = err })
			}
			if endStream {
				st.reqEnded = true
				c.emitStream(streamID, EventRequestBodyComplete, at, nil)
			}
		} else if endStream && !st.reqEnded {
			st.reqEnded = true
			c.emitStream(streamID, EventRequestBodyComplete, at, nil)
		}
		return true
	}
	status := 0
	headers := map[string][]string{}
	for _, f := range fields {
		if f.Name == ":status" {
			status, _ = strconv.Atoi(f.Value)
			continue
		}
		if strings.HasPrefix(f.Name, ":") {
			continue
		}
		headers[f.Name] = append(headers[f.Name], f.Value)
	}
	if status >= 100 && status < 200 && status != 101 {
		meta := &ResponseMeta{Status: status, Headers: headers}
		c.emitStream(streamID, EventResponseHeaders, at, func(ev *Event) { ev.Response = meta })
		return true
	}
	if !st.respHeaders {
		st.respHeaders = true
		meta := &ResponseMeta{Status: status, Headers: headers}
		c.emitStream(streamID, EventResponseHeaders, at, func(ev *Event) { ev.Response = meta })
		if err := st.respBody.start(firstHeader(headers, "content-encoding")); err != nil {
			c.emitStream(streamID, EventDecodeError, at, func(ev *Event) { ev.Err = err })
		}
		if mt, _, err := mime.ParseMediaType(firstHeader(headers, "content-type")); err == nil && mt == "text/event-stream" {
			st.sse = NewSSEParser()
		}
		if endStream {
			st.respEnded = true
			st.stop()
			c.emitStream(streamID, EventResponseBodyComplete, at, nil)
		}
	} else if endStream && !st.respEnded {
		st.respEnded = true
		st.stop()
		c.emitStream(streamID, EventResponseBodyComplete, at, nil)
	}
	return true
}

func firstHeader(h map[string][]string, name string) string {
	if vals := h[name]; len(vals) > 0 {
		return vals[0]
	}
	for k, vals := range h {
		if strings.EqualFold(k, name) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

func (c *http2Conn) close(at time.Time) {
	if c.closed {
		return
	}
	c.closed = true
	ids := append([]uint32(nil), c.order...)
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		st := c.streams[id]
		if st != nil {
			st.stop()
		}
		if st == nil || st.errored || st.respEnded {
			continue
		}
		st.errored = true
		c.emitStream(id, EventError, at, func(ev *Event) {
			ev.Err = fmt.Errorf("%w: stream %d", ErrIncomplete, id)
		})
	}
}

func (c *http2Conn) sweepIdle(now time.Time, idle time.Duration) {
	for id, st := range c.streams {
		if st == nil || st.errored || st.respEnded {
			continue
		}
		if st.lastActivity.IsZero() || now.Sub(st.lastActivity) <= idle {
			continue
		}
		st.errored = true
		st.stop()
		c.emitError(id, fmt.Errorf("%w: stream %d", ErrIncomplete, id), now)
		delete(c.streams, id)
	}
}
