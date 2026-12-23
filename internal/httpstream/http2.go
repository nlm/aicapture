package httpstream

import (
	"encoding/binary"
	"fmt"
	"mime"
	"slices"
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
	h2FramePushPromise  = 0x5
	h2FrameContinuation = 0x9
	h2FrameHeaderSize   = 9
	h2MaxPlausibleFrame = 1 << 20
	h2MaxHeaderTable    = 1 << 20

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
	method       string
	openedAt     time.Time // when the request headers arrived
	reqHeaders   bool
	reqEnded     bool
	respHeaders  bool
	respEnded    bool
	errored      bool
	reqDamaged   bool // some of the request was lost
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
	reqLoss  h2Loss
	respLoss h2Loss
	lastID   uint32 // of the latest request
}

// h2Loss is what a direction has to watch for after losing data.
type h2Loss struct {
	seeking bool // ignore data until a chunk begins with a frame
	doubt   bool // a header block may be missing, so check later ones
	// owed lists the streams whose response headers may have been lost.
	owed map[uint32]bool
}

func (c *http2Conn) loss(direction string) *h2Loss {
	if direction == "request" {
		return &c.reqLoss
	}
	return &c.respLoss
}

func newHTTP2Conn(connID string, sink Sink) *http2Conn {
	return &http2Conn{
		connID:  connID,
		sink:    sink,
		reqDec:  newHeaderDecoder(),
		respDec: newHeaderDecoder(),
		streams: make(map[uint32]*h2Stream),
	}
}

// newHeaderDecoder starts with the default table size. The header blocks say
// when it changes. What the peer allowed is not checked, because its settings
// may have been missed.
func newHeaderDecoder() *hpack.Decoder {
	d := hpack.NewDecoder(4096, nil)
	d.SetAllowedMaxDynamicTableSize(h2MaxHeaderTable)
	return d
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
	if loss := c.loss(direction); loss.seeking {
		if !c.startsFrame(direction, data) {
			return
		}
		loss.seeking = false
		if direction == "response" {
			loss.owed = map[uint32]bool{}
			for id, st := range c.streams {
				if !st.errored && !st.respHeaders && !st.openedAt.After(at) {
					loss.owed[id] = true
				}
			}
		}
	}
	if direction == "request" {
		c.reqBuf = append(c.reqBuf, data...)
	} else {
		c.respBuf = append(c.respBuf, data...)
	}
	c.process(direction, at)
}

// startsFrame reports whether data looks like the start of a frame that fits
// this connection.
func (c *http2Conn) startsFrame(direction string, data []byte) bool {
	if len(data) < h2FrameHeaderSize {
		return false
	}
	length := int(data[0])<<16 | int(data[1])<<8 | int(data[2])
	typ, id := data[3], binary.BigEndian.Uint32(data[5:9])
	if length > h2MaxPlausibleFrame || typ >= h2FrameContinuation {
		return false
	}
	if id == 0 {
		return typ >= 0x4 && typ != h2FramePushPromise // SETTINGS, PING, GOAWAY, WINDOW_UPDATE
	}
	if _, known := c.streams[id]; known {
		return true
	}
	return direction == "request" && typ == h2FrameHeaders && id%2 == 1 && id < 1<<31
}

func (c *http2Conn) gap(direction string, lost int64, at time.Time) {
	loss := c.loss(direction)
	if c.closed {
		return
	}
	bufp, cont := &c.respBuf, c.respCont
	if direction == "request" {
		bufp, cont = &c.reqBuf, c.reqCont
	}
	if cont != nil {
		c.breakConn(direction, lost, at)
		return
	}
	if b := *bufp; len(b) >= h2FrameHeaderSize {
		typ, flags, id := b[3], b[4], binary.BigEndian.Uint32(b[5:9])&0x7fffffff
		missing := int64(b[0])<<16 | int64(b[1])<<8 | int64(b[2])
		missing -= int64(len(b) - h2FrameHeaderSize)
		switch {
		case typ == h2FrameHeaders || typ == h2FramePushPromise:
			c.breakConn(direction, lost, at)
			return
		case lost > missing:
		case typ == h2FrameData && flags&h2FlagPadded == 0:
			// Deliver what came before the hole, then carry on with the rest
			// of the frame as a shorter one.
			if !c.handleFrame(direction, typ, flags&^h2FlagEndStream, id, b[h2FrameHeaderSize:], at) {
				*bufp = nil
				return
			}
			c.markLost(id, direction, lost, at)
			rest := missing - lost
			*bufp = []byte{byte(rest >> 16), byte(rest >> 8), byte(rest), typ, flags, b[5], b[6], b[7], b[8]}
			c.process(direction, at)
			return
		case typ != h2FrameData:
			*bufp = append(b, make([]byte, lost)...)
			c.process(direction, at)
			return
		}
	}
	*bufp = nil
	loss.seeking, loss.doubt = true, true
	for _, id := range c.unfinished(direction) {
		if c.streams[id].openedAt.After(at) {
			continue
		}
		c.markLost(id, direction, lost, at)
	}
}

// unfinished lists the streams that may still have data in a direction.
func (c *http2Conn) unfinished(direction string) []uint32 {
	var ids []uint32
	for id, st := range c.streams {
		if !st.errored && (direction == "request" && !st.reqEnded || direction == "response" && !st.respEnded) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (c *http2Conn) markLost(id uint32, direction string, lost int64, at time.Time) {
	st := c.getStream(id)
	if direction == "request" {
		st.reqDamaged = true
		st.reqBody.skip()
	} else {
		st.respBody.skip()
		if st.sse != nil {
			st.sse.skip()
		}
	}
	c.emitStream(id, EventDataLost, at, func(ev *Event) { ev.Lost, ev.Direction = lost, direction })
}

// breakConn gives up on the connection: without every header block, later
// headers would decode to the wrong values.
func (c *http2Conn) breakConn(direction string, lost int64, at time.Time) {
	c.closed = true
	for _, id := range c.unfinished("response") {
		if lost > 0 {
			c.markLost(id, direction, lost, at)
		}
		st := c.streams[id]
		st.errored = true
		st.stop()
		c.emitError(id, ErrDataLost, at)
	}
	for _, st := range c.streams {
		st.stop()
	}
	c.streams, c.reqBuf, c.respBuf = nil, nil, nil
	c.sink(Event{Time: at, Probe: c.probe, ConnectionID: c.connID, PID: c.pid, PName: c.pname, Kind: EventGap, Direction: direction, Err: ErrDataLost})
}

// headersMissing reports whether a header block from before this one was lost.
// Clients number their streams consecutively, and every request gets response
// headers. A slow response can look like a lost one, but giving up on the
// connection is better than reporting wrong values.
func (c *http2Conn) headersMissing(direction string, id uint32) bool {
	loss := c.loss(direction)
	if !loss.doubt {
		return false
	}
	if direction == "request" {
		_, known := c.streams[id]
		return !known && c.lastID != 0 && id != c.lastID+2
	}
	for owed := range loss.owed {
		if owed < id {
			return true
		}
	}
	return false
}

// headersArrived clears the doubt once every header block is accounted for.
func (c *http2Conn) headersArrived(direction string, id uint32) {
	loss := c.loss(direction)
	if direction == "request" {
		if c.lastID != 0 && id == c.lastID+2 {
			loss.doubt = false
		}
		c.lastID = max(c.lastID, id)
		return
	}
	delete(loss.owed, id)
	if len(loss.owed) == 0 {
		loss.doubt = false
	}
}

// plausibleHeaders checks headers that were decoded after a possible loss of
// an earlier header block. A table that is out of step gives entries from the
// wrong place, which rarely form a valid set.
func plausibleHeaders(direction string, fields []hpack.HeaderField) bool {
	pseudo := map[string]string{}
	regular := false
	for _, f := range fields {
		if !strings.HasPrefix(f.Name, ":") {
			regular = true
			continue
		}
		if _, dup := pseudo[f.Name]; dup || regular {
			return false
		}
		pseudo[f.Name] = f.Value
	}
	if len(pseudo) == 0 {
		return true // trailers
	}
	if direction == "response" {
		status, err := strconv.Atoi(pseudo[":status"])
		return err == nil && len(pseudo) == 1 && status >= 100 && status < 600
	}
	return slices.Contains(http1Methods, pseudo[":method"]+" ") && strings.HasPrefix(pseudo[":path"], "/") && pseudo[":status"] == ""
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
			if !c.closed { // a header block was lost, or the frames are out of step
				c.breakConn(direction, 0, at)
			}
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
		if direction == "response" && c.respLoss.owed[streamID] {
			c.breakConn(direction, 0, at) // a body whose headers were lost
			return false
		}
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
					c.endDamagedRequest(st, at)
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
		delete(c.respLoss.owed, streamID)
		c.emitError(streamID, fmt.Errorf("http/2 rst_stream code %d", code), at)
		return true
	default:
		return true
	}
}

func (c *http2Conn) finishHeaders(direction string, streamID uint32, block []byte, endStream bool, at time.Time) bool {
	dec := c.respDec
	if direction == "request" {
		dec = c.reqDec
	}
	fields, err := dec.DecodeFull(block)
	if err != nil || c.headersMissing(direction, streamID) || c.loss(direction).doubt && !plausibleHeaders(direction, fields) {
		c.breakConn(direction, 0, at)
		return false
	}
	c.headersArrived(direction, streamID)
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
			st.method, st.openedAt = method, at
			meta := &RequestMeta{Protocol: "h2", Method: method, Path: path, Host: host, Headers: headers}
			c.emitStream(streamID, EventRequestHeaders, at, func(ev *Event) { ev.Request = meta })
			if err := st.reqBody.start(bodyEncoding(st.method, firstHeader(headers, "content-encoding"))); err != nil {
				c.emitStream(streamID, EventDecodeError, at, func(ev *Event) { ev.Err = err })
			}
			if endStream {
				st.reqEnded = true
				c.emitStream(streamID, EventRequestBodyComplete, at, nil)
			}
		} else if endStream && !st.reqEnded {
			st.reqEnded = true
			st.reqBody.stop()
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
		if err := st.respBody.start(bodyEncoding(st.method, firstHeader(headers, "content-encoding"))); err != nil {
			c.emitStream(streamID, EventDecodeError, at, func(ev *Event) { ev.Err = err })
		}
		if mt, _, err := mime.ParseMediaType(firstHeader(headers, "content-type")); err == nil && mt == "text/event-stream" {
			st.sse = NewSSEParser()
		}
		if endStream {
			st.respEnded = true
			st.stop()
			c.endDamagedRequest(st, at)
			c.emitStream(streamID, EventResponseBodyComplete, at, nil)
		}
	} else if endStream && !st.respEnded {
		st.respEnded = true
		st.stop()
		c.endDamagedRequest(st, at)
		c.emitStream(streamID, EventResponseBodyComplete, at, nil)
	}
	return true
}

// endDamagedRequest completes a request whose end was lost, which a full
// response implies.
func (c *http2Conn) endDamagedRequest(st *h2Stream, at time.Time) {
	if st.reqDamaged && !st.reqEnded {
		st.reqEnded = true
		c.emitStream(st.id, EventRequestBodyComplete, at, nil)
	}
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
		if st.lastActivity.IsZero() || now.Sub(st.lastActivity) <= idle {
			continue
		}
		if st.errored || st.respEnded {
			delete(c.streams, id)
			continue
		}
		st.errored = true
		st.stop()
		c.emitError(id, fmt.Errorf("%w: stream %d", ErrIncomplete, id), now)
		delete(c.streams, id)
	}
	c.order = slices.DeleteFunc(c.order, func(id uint32) bool {
		_, known := c.streams[id]
		return !known
	})
}

// quiet reports whether nothing is in progress.
func (c *http2Conn) quiet() bool { return len(c.unfinished("response")) == 0 }
