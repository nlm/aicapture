package httpstream

import (
	"bufio"
	"bytes"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type bodyMode int

const (
	bodyNone bodyMode = iota
	bodyLength
	bodyChunked
	bodyClose
)

type chunkedDecoder struct {
	buf       []byte
	remaining int64
	state     int
	done      bool
	err       error
}

func (d *chunkedDecoder) feed(data []byte) ([]byte, bool, error) {
	if d.err != nil {
		return nil, false, d.err
	}
	d.buf = append(d.buf, data...)
	var out []byte
	for {
		switch d.state {
		case 0:
			idx := bytes.Index(d.buf, []byte("\r\n"))
			if idx < 0 {
				return out, false, nil
			}
			line := string(d.buf[:idx])
			d.buf = d.buf[idx+2:]
			if semi := strings.IndexByte(line, ';'); semi >= 0 {
				line = line[:semi]
			}
			line = strings.TrimSpace(line)
			n, err := strconv.ParseUint(line, 16, 64)
			if err != nil {
				d.err = fmt.Errorf("bad chunk size %q", line)
				return out, false, d.err
			}
			if n == 0 {
				d.state = 3
				continue
			}
			d.remaining = int64(n)
			d.state = 1
		case 1:
			if len(d.buf) == 0 {
				return out, false, nil
			}
			take := d.remaining
			if int64(len(d.buf)) < take {
				take = int64(len(d.buf))
			}
			out = append(out, d.buf[:take]...)
			d.buf = d.buf[take:]
			d.remaining -= take
			if d.remaining == 0 {
				d.state = 2
			}
		case 2:
			if len(d.buf) < 2 {
				return out, false, nil
			}
			if d.buf[0] != '\r' || d.buf[1] != '\n' {
				d.err = fmt.Errorf("bad chunk terminator")
				return out, false, d.err
			}
			d.buf = d.buf[2:]
			d.state = 0
		case 3:
			idx := bytes.Index(d.buf, []byte("\r\n"))
			if idx < 0 {
				return out, false, nil
			}
			if idx == 0 {
				d.buf = d.buf[2:]
				d.done = true
				return out, true, nil
			}
			d.buf = d.buf[idx+2:]
		default:
			d.err = fmt.Errorf("bad chunk state")
			return out, false, d.err
		}
	}
}

func (d *chunkedDecoder) takeRest() []byte {
	rest := append([]byte(nil), d.buf...)
	d.buf = nil
	return rest
}

// skip accounts for lost bytes, if they were all inside the current chunk.
func (d *chunkedDecoder) skip(lost int64) bool {
	if d.state != 1 || len(d.buf) > 0 || lost > d.remaining {
		return false
	}
	d.remaining -= lost
	if d.remaining == 0 {
		d.state = 2
	}
	return true
}

// startsChunk reports whether data looks like the start of an HTTP chunk.
func startsChunk(data []byte) bool {
	line, rest, ok := bytes.Cut(data, []byte("\r\n"))
	digits, _, _ := bytes.Cut(line, []byte(";"))
	size, err := strconv.ParseUint(string(digits), 16, 31)
	if !ok || err != nil {
		return false
	}
	if size > 0 && len(rest) >= int(size)+2 {
		return bytes.HasPrefix(rest[size:], []byte("\r\n"))
	}
	return true
}

func startsRequest(data []byte) bool {
	return slices.ContainsFunc(http1Methods, func(m string) bool { return bytes.HasPrefix(data, []byte(m)) })
}

type h1Exchange struct {
	request   *RequestMeta
	startedAt time.Time
	damaged   bool // some of its bytes were lost
	// lossAfter means that requests may have been lost after this one, so the
	// response after its own may belong to one of those.
	lossAfter      bool
	id             string
	method         string
	reqMode        bodyMode
	reqRemaining   int64
	reqChunk       *chunkedDecoder
	respStarted    bool
	respHeaderDone bool
	respDone       bool
	respMode       bodyMode
	respRemaining  int64
	respChunk      *chunkedDecoder
	sse            *SSEParser
	reqBody        bodyStream
	respBody       bodyStream
}

// stop releases the exchange's decoders. The request body may still be
// arriving, but its content no longer matters once the response is over.
func (ex *h1Exchange) stop() {
	ex.reqBody.stop()
	ex.respBody.stop()
}

type http1Conn struct {
	connID    string
	probe     string
	sink      Sink
	seq       int
	reqBuf    []byte
	respBuf   []byte
	pending   []*h1Exchange
	reqActive *h1Exchange
	pid       int64
	pname     string
	closed    bool
	ws        *webSocket // set once the connection has become a WebSocket
	// After a loss that hides where the next message starts, a direction is
	// ignored until a chunk begins with something recognisable.
	reqLost  bool
	respLost bool
	// respAt is when response data last arrived, droppedAt when some last had
	// to be ignored. A request from before that may already have been answered.
	respAt    time.Time
	droppedAt time.Time
	// joinedLate means that the first gap is traffic from before the capture.
	joinedLate bool
}

func newHTTP1Conn(connID string, sink Sink) *http1Conn {
	return &http1Conn{connID: connID, sink: sink}
}

func (c *http1Conn) setProbe(probe string) { c.probe = probe }

func (c *http1Conn) newExchange(method string, at time.Time) *h1Exchange {
	c.seq++
	return &h1Exchange{id: fmt.Sprintf("%s#%d", c.connID, c.seq), method: method, startedAt: at}
}

// quiet reports whether nothing is in progress.
func (c *http1Conn) quiet() bool {
	if c.ws != nil {
		return c.ws.turn == nil
	}
	return len(c.pending) == 0 && c.reqActive == nil
}

func (c *http1Conn) sweepIdle(now time.Time, idle time.Duration) {
	if c.ws != nil && now.Sub(c.ws.lastActive) > idle {
		c.ws.fail(ErrIncomplete, now)
	}
}

// startWebSocket hands the rest of the connection to a WebSocket parser.
func (c *http1Conn) startWebSocket(ex *h1Exchange, h http.Header, at time.Time) {
	ex.respDone = true
	c.emit(ex, EventResponseBodyComplete, at, nil)
	c.popFirst()
	// Requests sent before the switch won't get an answer of their own.
	for len(c.pending) > 0 {
		early := c.pending[0]
		c.popFirst()
		early.respDone = true
		c.emit(early, EventError, at, func(ev *Event) { ev.Err = ErrIncomplete })
	}
	c.reqActive = nil
	if path, _, _ := strings.Cut(ex.request.Path, "?"); !strings.HasSuffix(path, "/responses") {
		c.closed = true // not the Responses API
		c.reqBuf, c.respBuf = nil, nil
		return
	}
	ws := newWebSocket(c, ex.request, h)
	c.ws = ws
	ws.lastActive = at
	reqBuf, respBuf := c.reqBuf, c.respBuf
	c.reqBuf, c.respBuf = nil, nil
	ws.feed("request", reqBuf, at)
	if !c.closed {
		ws.feed("response", respBuf, at)
	}
}

func (c *http1Conn) emit(ex *h1Exchange, kind EventKind, at time.Time, mod func(*Event)) {
	ev := Event{
		Time:         at,
		Probe:        c.probe,
		ExchangeID:   ex.id,
		ConnectionID: c.connID,
		StreamID:     "0",
		PID:          c.pid,
		PName:        c.pname,
		Kind:         kind,
	}
	if mod != nil {
		mod(&ev)
	}
	c.sink(ev)
}

func (c *http1Conn) feed(direction string, data []byte, at time.Time, pid int64, pname string) {
	if c.closed {
		return
	}
	c.pid = pid
	c.pname = pname
	if c.ws != nil {
		c.ws.feed(direction, data, at)
		return
	}
	switch direction {
	case "request":
		if c.reqLost && !c.resumeRequests(data, at) {
			return
		}
		c.reqBuf = append(c.reqBuf, data...)
		c.parseRequests(at)
	case "response":
		if c.respLost && !c.resumeResponses(data, at) {
			c.droppedAt = at
			return
		}
		c.respAt = at
		c.respBuf = append(c.respBuf, data...)
		c.parseResponses(at)
	}
}

func (c *http1Conn) gap(direction string, lost int64, at time.Time) {
	if c.closed {
		return
	}
	if c.ws != nil {
		c.ws.gap(direction, lost, at)
		return
	}
	if direction == "request" {
		c.requestGap(lost, at)
	} else {
		c.responseGap(lost, at)
	}
}

func (c *http1Conn) emitLost(ex *h1Exchange, direction string, lost int64, at time.Time) {
	ex.damaged = true
	c.emit(ex, EventDataLost, at, func(ev *Event) { ev.Lost, ev.Direction = lost, direction })
}

func (c *http1Conn) requestGap(lost int64, at time.Time) {
	if c.reqLost {
		return
	}
	ex := c.reqActive
	if ex == nil {
		// A request header is gone, so its response must not be matched with
		// another request.
		c.reqBuf = nil
		c.requestMissing()
		return
	}
	c.emitLost(ex, "request", lost, at)
	ex.reqBody.skip()
	switch {
	case ex.reqMode == bodyLength && lost <= ex.reqRemaining:
		ex.reqRemaining -= lost
		if ex.reqRemaining == 0 {
			c.finishRequest(at)
		}
	case ex.reqMode == bodyChunked && ex.reqChunk.skip(lost):
	default:
		c.requestMissing()
	}
}

// requestMissing notes that whole requests may have been lost.
func (c *http1Conn) requestMissing() {
	c.reqLost = true
	if len(c.pending) == 0 {
		c.dropResponses()
	} else {
		c.pending[len(c.pending)-1].lossAfter = true
	}
}

// leave is called for every exchange that stops being pending.
func (c *http1Conn) leave(ex *h1Exchange) {
	ex.stop()
	if ex.lossAfter {
		c.dropResponses()
	}
}

// dropResponses ignores response data until resumeResponses finds its place.
func (c *http1Conn) dropResponses() {
	if len(c.respBuf) > 0 {
		c.droppedAt = c.respAt
	}
	c.respBuf = nil
	c.respLost = true
}

func (c *http1Conn) finishRequest(at time.Time) {
	ex := c.reqActive
	c.reqActive = nil
	c.emit(ex, EventRequestBodyComplete, at, nil)
	c.maybeParseResponses(at)
}

func (c *http1Conn) resumeRequests(data []byte, at time.Time) bool {
	switch {
	case startsRequest(data):
		if c.reqActive != nil {
			c.finishRequest(at)
		}
	case c.reqActive != nil && c.reqActive.reqMode == bodyChunked && startsChunk(data):
		c.reqActive.reqChunk = &chunkedDecoder{}
	default:
		return false
	}
	c.reqLost = false
	return true
}

func (c *http1Conn) responseGap(lost int64, at time.Time) {
	if c.respLost {
		if i := c.awaiting(at); i >= 0 && !c.joinedLate {
			c.emitLost(c.pending[i], "response", lost, at)
		}
		c.joinedLate = false
		return
	}
	if len(c.pending) == 0 {
		c.dropResponses()
		return
	}
	ex := c.pending[0]
	c.emitLost(ex, "response", lost, at)
	ex.respBody.skip()
	if ex.sse != nil {
		ex.sse.skip()
	}
	switch {
	case !ex.respHeaderDone:
		c.dropResponses()
	case ex.respMode == bodyLength && lost <= ex.respRemaining:
		ex.respRemaining -= lost
		if ex.respRemaining == 0 {
			c.finishResponse(ex, at)
		}
	case ex.respMode == bodyChunked && ex.respChunk.skip(lost):
	case ex.respMode == bodyClose:
	default:
		c.respLost = true
	}
}

// failFraming ends an exchange whose response can't be followed any further,
// which also hides where the next response starts.
func (c *http1Conn) failFraming(ex *h1Exchange, err error, at time.Time) {
	if ex.damaged {
		err = ErrDataLost
	}
	ex.respDone = true
	c.popFirst()
	c.dropResponses()
	c.droppedAt = at
	c.emit(ex, EventError, at, func(ev *Event) { ev.Err = err })
}

// awaiting returns the latest pending exchange that data captured at the given
// time could be a new response to, or -1.
func (c *http1Conn) awaiting(at time.Time) int {
	match := -1
	for i, ex := range c.pending {
		if !ex.startedAt.After(at) && !ex.respHeaderDone {
			match = i
		}
	}
	return match
}

// resumeResponses finds the exchange that data belongs to. A new response
// answers the latest request sent before it, since clients wait for one
// response before sending the next request.
func (c *http1Conn) resumeResponses(data []byte, at time.Time) bool {
	match := c.awaiting(at)
	if bytes.HasPrefix(data, []byte("HTTP/1.")) {
		if match < 0 || !c.pending[match].startedAt.After(c.droppedAt) || c.reqActive == nil && len(c.reqBuf) > 0 {
			// With a request half read, this may well be the answer to it.
			return false
		}
		for range match {
			c.failFirst(ErrDataLost, at)
		}
	} else if match < 0 && len(c.pending) > 0 && c.pending[0].respMode == bodyChunked && startsChunk(data) {
		c.pending[0].respChunk = &chunkedDecoder{}
	} else {
		return false
	}
	c.respLost = false
	return true
}

func (c *http1Conn) failFirst(err error, at time.Time) {
	ex := c.pending[0]
	ex.respDone = true
	if ex == c.reqActive {
		c.reqActive = nil
	}
	c.popFirst()
	c.emit(ex, EventError, at, func(ev *Event) { ev.Err = err })
}

func (c *http1Conn) parseRequests(at time.Time) {
	for {
		if c.reqActive == nil {
			idx := bytes.Index(c.reqBuf, []byte("\r\n\r\n"))
			if idx < 0 {
				return
			}
			headerBytes := c.reqBuf[:idx+4]
			c.reqBuf = c.reqBuf[idx+4:]
			req, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(headerBytes)))
			if err != nil {
				ev := Event{Time: at, Probe: c.probe, ExchangeID: c.connID + "#0", ConnectionID: c.connID, StreamID: "0", PID: c.pid, PName: c.pname, Kind: EventError, Err: fmt.Errorf("bad request: %w", err)}
				c.sink(ev)
				return
			}
			ex := c.newExchange(req.Method, at)
			c.pending = append(c.pending, ex)
			meta := &RequestMeta{
				Protocol: "http/1.1",
				Method:   req.Method,
				Path:     requestPath(req),
				Host:     req.Host,
				Headers:  map[string][]string(req.Header),
			}
			ex.request = meta
			c.emit(ex, EventRequestHeaders, at, func(ev *Event) { ev.Request = meta })
			if err := ex.reqBody.start(bodyEncoding(ex.method, req.Header.Get("Content-Encoding"))); err != nil {
				c.emit(ex, EventDecodeError, at, func(ev *Event) { ev.Err = err })
			}
			c.maybeParseResponses(at)
			if c.closed || c.ws != nil {
				return
			}
			mode, length, ferr := framing(req.Header, false, false, hasChunked(req.TransferEncoding))
			if ferr != nil {
				c.emit(ex, EventError, at, func(ev *Event) { ev.Err = ferr })
				mode, length = bodyNone, 0
			}
			ex.reqMode = mode
			ex.reqRemaining = length
			if mode == bodyChunked {
				ex.reqChunk = &chunkedDecoder{}
			}
			if mode == bodyNone {
				c.emit(ex, EventRequestBodyComplete, at, nil)
				c.maybeParseResponses(at)
				if c.closed || c.ws != nil {
					return
				}
				continue
			}
			c.reqActive = ex
		}
		ex := c.reqActive
		switch ex.reqMode {
		case bodyLength:
			if len(c.reqBuf) == 0 {
				return
			}
			take := int64(len(c.reqBuf))
			if ex.reqRemaining < take {
				take = ex.reqRemaining
			}
			data := append([]byte(nil), c.reqBuf[:take]...)
			c.reqBuf = c.reqBuf[take:]
			ex.reqRemaining -= take
			c.emitBodyChunk(ex, &ex.reqBody, EventRequestBodyChunk, data, at)
			if ex.reqRemaining == 0 {
				c.emit(ex, EventRequestBodyComplete, at, nil)
				c.reqActive = nil
				c.maybeParseResponses(at)
				if c.closed || c.ws != nil {
					return
				}
				continue
			}
			return
		case bodyChunked:
			if len(c.reqBuf) == 0 {
				return
			}
			buf := c.reqBuf
			c.reqBuf = nil
			out, done, err := ex.reqChunk.feed(buf)
			if err != nil {
				c.emit(ex, EventError, at, func(ev *Event) { ev.Err = err })
				c.reqActive = nil
				return
			}
			if len(out) > 0 {
				data := append([]byte(nil), out...)
				c.emitBodyChunk(ex, &ex.reqBody, EventRequestBodyChunk, data, at)
			}
			if done {
				c.reqBuf = ex.reqChunk.takeRest()
				c.emit(ex, EventRequestBodyComplete, at, nil)
				c.reqActive = nil
				c.maybeParseResponses(at)
				if c.closed || c.ws != nil {
					return
				}
				continue
			}
			return
		default:
			c.reqActive = nil
		}
	}
}

func (c *http1Conn) parseResponses(at time.Time) {
	for {
		if len(c.pending) == 0 {
			return
		}
		ex := c.pending[0]
		if !ex.respHeaderDone {
			idx := bytes.Index(c.respBuf, []byte("\r\n\r\n"))
			if idx < 0 {
				return
			}
			headerBytes := c.respBuf[:idx+4]
			c.respBuf = c.respBuf[idx+4:]
			resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(headerBytes)), &http.Request{Method: ex.method})
			if err != nil {
				c.failFraming(ex, fmt.Errorf("bad response: %w", err), at)
				return
			}
			if resp.StatusCode >= 100 && resp.StatusCode < 200 && resp.StatusCode != 101 {
				meta := &ResponseMeta{Status: resp.StatusCode, Headers: map[string][]string(resp.Header)}
				c.emit(ex, EventResponseHeaders, at, func(ev *Event) { ev.Response = meta })
				continue
			}
			ex.respStarted = true
			ex.respHeaderDone = true
			meta := &ResponseMeta{Status: resp.StatusCode, Headers: map[string][]string(resp.Header)}
			c.emit(ex, EventResponseHeaders, at, func(ev *Event) { ev.Response = meta })
			if resp.StatusCode == http.StatusSwitchingProtocols && strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
				c.startWebSocket(ex, resp.Header, at)
				return
			}
			if err := ex.respBody.start(bodyEncoding(ex.method, resp.Header.Get("Content-Encoding"))); err != nil {
				c.emit(ex, EventDecodeError, at, func(ev *Event) { ev.Err = err })
			}
			noBody := resp.StatusCode == 204 || resp.StatusCode == 304 || ex.method == "HEAD"
			mode, length, ferr := framing(resp.Header, true, noBody, hasChunked(resp.TransferEncoding))
			if ferr != nil {
				c.failFraming(ex, ferr, at)
				return
			}
			ex.respMode = mode
			ex.respRemaining = length
			if mode == bodyNone {
				c.emit(ex, EventResponseBodyComplete, at, nil)
				ex.respDone = true
				c.popFirst()
				continue
			}
			if mode == bodyChunked {
				ex.respChunk = &chunkedDecoder{}
			}
			if mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err == nil && mt == "text/event-stream" {
				ex.sse = NewSSEParser()
			}
		}
		switch ex.respMode {
		case bodyLength:
			if len(c.respBuf) == 0 {
				return
			}
			take := int64(len(c.respBuf))
			if ex.respRemaining < take {
				take = ex.respRemaining
			}
			data := append([]byte(nil), c.respBuf[:take]...)
			c.respBuf = c.respBuf[take:]
			ex.respRemaining -= take
			c.emitResponseChunk(ex, data, at)
			if ex.respRemaining == 0 {
				c.finishResponse(ex, at)
				continue
			}
			return
		case bodyChunked:
			if len(c.respBuf) == 0 {
				return
			}
			buf := c.respBuf
			c.respBuf = nil
			out, done, err := ex.respChunk.feed(buf)
			if err != nil {
				c.failFraming(ex, fmt.Errorf("%w: %v", ErrIncomplete, err), at)
				return
			}
			if len(out) > 0 {
				c.emitResponseChunk(ex, append([]byte(nil), out...), at)
			}
			if done {
				c.respBuf = ex.respChunk.takeRest()
				c.finishResponse(ex, at)
				continue
			}
			return
		case bodyClose:
			if len(c.respBuf) > 0 {
				data := append([]byte(nil), c.respBuf...)
				c.respBuf = nil
				c.emitResponseChunk(ex, data, at)
			}
			return
		default:
			return
		}
	}
}

// emitBodyChunk reports body bytes as sent and returns what they decode to.
func (c *http1Conn) emitBodyChunk(ex *h1Exchange, body *bodyStream, kind EventKind, wire []byte, at time.Time) []byte {
	var data []byte
	var err error
	c.emit(ex, kind, at, func(ev *Event) {
		err = body.decode(wire, ev)
		data = ev.Data
	})
	if err != nil {
		c.emit(ex, EventDecodeError, at, func(ev *Event) { ev.Err = err })
	}
	return data
}

func (c *http1Conn) emitResponseChunk(ex *h1Exchange, data []byte, at time.Time) {
	data = c.emitBodyChunk(ex, &ex.respBody, EventResponseBodyChunk, data, at)
	if ex.sse == nil {
		return
	}
	for _, s := range ex.sse.Feed(data) {
		ev := s
		c.emit(ex, EventSSE, at, func(e *Event) { e.SSE = &ev })
	}
}

func (c *http1Conn) finishResponse(ex *h1Exchange, at time.Time) {
	ex.respDone = true
	if ex == c.reqActive && c.reqLost {
		// The end of the request was lost, but a full response implies it.
		c.reqActive = nil
		c.emit(ex, EventRequestBodyComplete, at, nil)
	}
	c.emit(ex, EventResponseBodyComplete, at, nil)
	c.popFirst()
}

func (c *http1Conn) popFirst() {
	if len(c.pending) > 0 {
		c.leave(c.pending[0])
		c.pending = c.pending[1:]
	}
}

func (c *http1Conn) maybeParseResponses(at time.Time) {
	if len(c.respBuf) > 0 && len(c.pending) > 0 {
		c.parseResponses(at)
	}
}

func (c *http1Conn) close(at time.Time) {
	if c.closed {
		return
	}
	c.closed = true
	if c.ws != nil {
		c.ws.fail(ErrIncomplete, at)
		c.ws.close()
		return
	}
	c.maybeParseResponses(at)
	if c.reqActive != nil {
		ex := c.reqActive
		c.reqActive = nil
		err := fmt.Errorf("%w: request body", ErrIncomplete)
		if ex.damaged {
			err = ErrDataLost
		}
		c.emit(ex, EventError, at, func(ev *Event) { ev.Err = err })
		ex.respDone = true
		c.removeExchange(ex)
	}
	for len(c.pending) > 0 {
		ex := c.pending[0]
		c.popFirst()
		if ex.respDone {
			continue
		}
		if ex.respStarted && ex.respHeaderDone && ex.respMode == bodyClose {
			ex.respDone = true
			c.emit(ex, EventResponseBodyComplete, at, nil)
			continue
		}
		ex.respDone = true
		err := ErrIncomplete
		if ex.damaged || c.respLost {
			err = ErrDataLost
		}
		c.emit(ex, EventError, at, func(ev *Event) { ev.Err = err })
	}
}

func (c *http1Conn) removeExchange(target *h1Exchange) {
	for i, ex := range c.pending {
		if ex == target {
			c.leave(ex)
			c.pending = append(c.pending[:i], c.pending[i+1:]...)
			return
		}
	}
}

func requestPath(req *http.Request) string {
	if req.URL != nil && req.URL.Path != "" {
		return req.URL.Path
	}
	uri := req.RequestURI
	if idx := strings.IndexByte(uri, '?'); idx >= 0 {
		uri = uri[:idx]
	}
	return uri
}

func hasChunked(te []string) bool {
	for _, t := range te {
		if strings.EqualFold(t, "chunked") {
			return true
		}
	}
	return false
}

func framing(h http.Header, isResponse, noBody, chunked bool) (bodyMode, int64, error) {
	if noBody {
		return bodyNone, 0, nil
	}
	if chunked {
		return bodyChunked, 0, nil
	}
	if te := strings.Join(h.Values("Transfer-Encoding"), ","); te != "" {
		for _, part := range strings.Split(te, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "chunked") {
				return bodyChunked, 0, nil
			}
		}
	}
	if cl := strings.TrimSpace(h.Get("Content-Length")); cl != "" {
		n, err := strconv.ParseInt(cl, 10, 64)
		if err != nil || n < 0 {
			return bodyNone, 0, fmt.Errorf("bad Content-Length %q", cl)
		}
		if n == 0 {
			return bodyNone, 0, nil
		}
		return bodyLength, n, nil
	}
	if isResponse {
		return bodyClose, 0, nil
	}
	return bodyNone, 0, nil
}
