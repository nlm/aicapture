package httpstream

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	maxWebSocketMessage = 16 << 20
	encodingWebSocket   = "permessage-deflate"

	wsContinuation = 0x0
	wsText         = 0x1
	wsBinary       = 0x2
)

var (
	errWebSocketFrame = errors.New("malformed websocket frame")
	deflateTail       = []byte{0x00, 0x00, 0xff, 0xff}
)

// wsReader takes one direction of a WebSocket connection apart.
type wsReader struct {
	head       []byte // of a frame that has not fully arrived
	inFrame    bool
	remaining  uint64
	masked     bool
	mask       [4]byte
	maskAt     int
	control    bool // the current frame is not part of a message
	final      bool
	compressed bool
	message    []byte
	wire       int
	startedAt  time.Time
	damaged    bool         // part of the message is missing or too long to keep
	deflate    bool         // compression was agreed on
	dec        *bodyDecoder // from the first compressed message on
}

type wsMessage struct {
	data      []byte
	wire      int
	startedAt time.Time
}

// feed calls emit for every message that data completes.
func (r *wsReader) feed(data []byte, at time.Time, emit func(wsMessage)) error {
	for len(data) > 0 || r.inFrame && r.remaining == 0 {
		if !r.inFrame {
			r.head = append(r.head, data[0])
			data = data[1:]
			if err := r.parseHead(at); err != nil {
				return err
			}
			continue
		}
		n := int(min(uint64(len(data)), r.remaining))
		if n > 0 {
			if err := r.payload(data[:n]); err != nil {
				return err
			}
			data = data[n:]
			r.remaining -= uint64(n)
		}
		if r.remaining > 0 {
			return nil
		}
		if err := r.endFrame(emit); err != nil {
			return err
		}
	}
	return nil
}

func (r *wsReader) parseHead(at time.Time) error {
	h := r.head
	if len(h) < 2 {
		return nil
	}
	size, extended := uint64(h[1]&0x7f), 0
	switch size {
	case 126:
		extended = 2
	case 127:
		extended = 8
	}
	r.masked = h[1]&0x80 != 0
	need := 2 + extended
	if r.masked {
		need += 4
	}
	if len(h) < need {
		return nil
	}
	switch extended {
	case 2:
		size = uint64(binary.BigEndian.Uint16(h[2:]))
	case 8:
		size = binary.BigEndian.Uint64(h[2:])
	}
	if r.masked {
		r.mask, r.maskAt = [4]byte(h[need-4:]), 0
	}
	opcode := h[0] & 0x0f
	r.control = opcode >= 0x8
	r.final = h[0]&0x80 != 0
	if h[0]&0x30 != 0 || opcode > wsBinary && opcode < 0x8 || r.control && size > 125 {
		return errWebSocketFrame
	}
	if opcode == wsText || opcode == wsBinary {
		r.compressed = h[0]&0x40 != 0
		r.message, r.wire, r.startedAt, r.damaged = nil, 0, at, false
		if r.compressed && !r.deflate {
			return errWebSocketFrame
		}
		if r.compressed && r.dec == nil {
			var err error
			if r.dec, err = newBodyDecoder(encodingWebSocket); err != nil {
				return err
			}
		}
		if r.dec != nil {
			r.dec.total = 0 // the limit is for each message
		}
	}
	r.head = r.head[:0]
	r.inFrame, r.remaining = true, size
	return nil
}

func (r *wsReader) payload(data []byte) error {
	if r.control {
		return nil
	}
	r.wire += len(data)
	if r.masked {
		data = slices.Clone(data)
		for i := range data {
			data[i] ^= r.mask[(r.maskAt+i)%4]
		}
		r.maskAt += len(data)
	}
	return r.keep(data)
}

func (r *wsReader) keep(data []byte) error {
	if r.compressed {
		var err error
		if data, err = r.dec.feed(data); err != nil {
			return err
		}
	}
	if r.damaged || len(r.message)+len(data) > maxWebSocketMessage {
		r.damaged, r.message = true, nil
		return nil
	}
	r.message = append(r.message, data...)
	return nil
}

func (r *wsReader) endFrame(emit func(wsMessage)) error {
	r.inFrame = false
	if r.control || !r.final {
		return nil
	}
	if r.compressed {
		if err := r.keep(deflateTail); err != nil {
			return err
		}
	}
	if !r.damaged {
		emit(wsMessage{data: r.message, wire: r.wire, startedAt: r.startedAt})
	}
	r.message = nil
	return nil
}

// skip accounts for lost bytes. It fails if they hid where the next frame
// starts, or if compression makes everything after them unreadable.
func (r *wsReader) skip(lost int64) bool {
	if !r.inFrame || r.dec != nil || uint64(lost) > r.remaining {
		return false
	}
	r.remaining -= uint64(lost)
	r.maskAt += int(lost)
	r.damaged = r.damaged || !r.control
	return true
}

func (r *wsReader) close() {
	if r.dec != nil {
		r.dec.close()
	}
}

// webSocket follows the OpenAI Responses API over a WebSocket. Each
// response.create message and the events that answer it are reported like an
// HTTP request with a streamed response.
type webSocket struct {
	conn       *http1Conn
	upgrade    *RequestMeta
	req, resp  wsReader
	turn       *h1Exchange
	responded  bool
	lastActive time.Time
}

func newWebSocket(c *http1Conn, upgrade *RequestMeta, h http.Header) *webSocket {
	w := &webSocket{conn: c, upgrade: upgrade}
	w.req.deflate = strings.Contains(strings.Join(h.Values("Sec-WebSocket-Extensions"), ","), encodingWebSocket)
	w.resp.deflate = w.req.deflate
	return w
}

func (w *webSocket) close() {
	w.req.close()
	w.resp.close()
}

func (w *webSocket) feed(direction string, data []byte, at time.Time) {
	w.lastActive = at
	reader, handle := &w.req, w.handleRequest
	if direction == "response" {
		reader, handle = &w.resp, w.handleEvent
	}
	if err := reader.feed(data, at, func(m wsMessage) { handle(m, at) }); err != nil {
		w.conn.breakWebSocket(direction, err, at)
	}
}

func (w *webSocket) gap(direction string, lost int64, at time.Time) {
	reader := &w.req
	if direction == "response" {
		reader = &w.resp
	}
	if w.turn != nil {
		w.conn.emitLost(w.turn, direction, lost, at)
	}
	if !reader.skip(lost) {
		w.conn.breakWebSocket(direction, ErrDataLost, at)
	}
}

func (w *webSocket) handleRequest(m wsMessage, at time.Time) {
	var head struct {
		Type     string `json:"type"`
		Generate *bool  `json:"generate"`
	}
	if json.Unmarshal(m.data, &head) != nil || head.Type != "response.create" {
		return
	}
	w.fail(ErrIncomplete, at)
	if head.Generate != nil && !*head.Generate {
		return // only prepares the server, without any inference
	}
	c := w.conn
	w.turn, w.responded = c.newExchange("POST", m.startedAt), false
	meta := *w.upgrade
	meta.Method = "POST"
	c.emit(w.turn, EventRequestHeaders, m.startedAt, func(ev *Event) { ev.Request = &meta })
	c.emit(w.turn, EventRequestBodyChunk, at, func(ev *Event) { ev.Data, ev.EncodedSize = m.data, m.wire })
	c.emit(w.turn, EventRequestBodyComplete, at, nil)
}

func (w *webSocket) handleEvent(m wsMessage, at time.Time) {
	var head struct {
		Type   string `json:"type"`
		Status int    `json:"status"`
	}
	if w.turn == nil || json.Unmarshal(m.data, &head) != nil {
		return
	}
	c := w.conn
	if !w.responded {
		w.responded = true
		status := http.StatusOK
		if head.Type == "error" && head.Status >= 400 {
			status = head.Status
		}
		c.emit(w.turn, EventResponseHeaders, at, func(ev *Event) {
			ev.Response = &ResponseMeta{Status: status, Headers: map[string][]string{"Content-Type": {"text/event-stream"}}}
		})
	}
	c.emit(w.turn, EventResponseBodyChunk, at, func(ev *Event) { ev.Data, ev.EncodedSize = m.data, m.wire })
	c.emit(w.turn, EventSSE, at, func(ev *Event) { ev.SSE = &SSEEvent{Event: head.Type, Data: m.data} })
	switch head.Type {
	case "response.completed", "response.failed", "response.incomplete", "error":
		c.emit(w.turn, EventResponseBodyComplete, at, nil)
		w.turn = nil
	}
}

// fail ends the current turn, if any, without its answer.
func (w *webSocket) fail(err error, at time.Time) {
	if w.turn == nil {
		return
	}
	if w.turn.damaged {
		err = ErrDataLost
	}
	w.conn.emit(w.turn, EventError, at, func(ev *Event) { ev.Err = err })
	w.turn = nil
}

func (c *http1Conn) breakWebSocket(direction string, err error, at time.Time) {
	c.closed = true
	c.ws.fail(err, at)
	c.ws.close()
	c.sink(Event{Time: at, Probe: c.probe, ConnectionID: c.connID, PID: c.pid, PName: c.pname, Kind: EventGap, Direction: direction, Err: err})
}
