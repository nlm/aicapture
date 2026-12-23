package httpstream

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nlm/aicapture/internal/ecapture"
)

const h2ClientPreface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"

var http1Methods = []string{"GET ", "POST ", "PUT ", "HEAD ", "DELETE ", "PATCH ", "OPTIONS ", "CONNECT ", "TRACE "}

const (
	gapTimeout      = 2 * time.Second
	maxPendingBytes = 4 << 20
	// connRetention is how long an idle connection is remembered. HTTP/2 and
	// WebSocket connections can't be picked up again once forgotten.
	connRetention = time.Hour
)

type connParser interface {
	feed(direction string, data []byte, at time.Time, pid int64, pname string)
	// gap tells the parser that the next lost bytes of a direction will never
	// arrive, and that feed continues after them.
	gap(direction string, lost int64, at time.Time)
	close(at time.Time)
	// sweepIdle gives up on exchanges without recent activity, if the
	// connection can carry on without them.
	sweepIdle(now time.Time, idle time.Duration)
	// quiet reports whether no exchange is in progress.
	quiet() bool
	setProbe(probe string)
}

type pendingChunk struct {
	data  []byte
	at    time.Time
	pid   int64
	pname string
}

type deferredFeed struct {
	direction string
	data      []byte
	lost      int64 // set for a gap, which has no data
	at        time.Time
	pid       int64
	pname     string
}

type connState struct {
	parser       connParser
	probe        []byte
	probeName    string
	pending      map[string]map[uint64]pendingChunk
	next         map[string]uint64
	lastActivity time.Time
	pid          int64
	pname        string
	deferred     []deferredFeed
	hadData      bool
	pendingBytes map[string]int
	gapSince     map[string]time.Time
	joinedLate   bool      // the start of the connection was not captured
	droppedAt    time.Time // of the last response chunk ignored for that reason
}

type Reassembler struct {
	sink     Sink
	conns    map[string]*connState
	unparsed map[string]bool
}

func NewReassembler(sink Sink) *Reassembler {
	return &Reassembler{
		sink:     sink,
		conns:    make(map[string]*connState),
		unparsed: make(map[string]bool),
	}
}

func (r *Reassembler) Feed(rec ecapture.Record) {
	if rec.Kind != "stream_chunk" && rec.Kind != "stream_end" {
		return
	}
	if rec.ConnectionID == "" {
		return
	}
	if r.unparsed[rec.ConnectionID] {
		if rec.Kind == "stream_end" {
			delete(r.unparsed, rec.ConnectionID)
		}
		return
	}
	s, ok := r.conns[rec.ConnectionID]
	if !ok {
		s = &connState{
			pending: map[string]map[uint64]pendingChunk{
				"request":  {},
				"response": {},
			},
			next:         map[string]uint64{"request": 0, "response": 0},
			pendingBytes: map[string]int{},
			gapSince:     map[string]time.Time{},
		}
		r.conns[rec.ConnectionID] = s
	}
	s.pid = rec.PID
	s.pname = rec.PName
	s.probeName = rec.Probe
	if rec.Time.After(s.lastActivity) {
		s.lastActivity = rec.Time
	}
	switch rec.Kind {
	case "stream_chunk":
		dir := rec.Direction
		if dir != "request" && dir != "response" {
			return
		}
		s.hadData = true
		s.hold(dir, rec.Offset, pendingChunk{
			data:  bytes.Clone(rec.Data),
			at:    rec.Time,
			pid:   rec.PID,
			pname: rec.PName,
		})
		r.drain(rec.ConnectionID, s, dir)
		r.skipOldGaps(rec.ConnectionID, s, s.lastActivity)
	case "stream_end":
		r.drain(rec.ConnectionID, s, "request")
		if r.conns[rec.ConnectionID] != s {
			delete(r.unparsed, rec.ConnectionID)
			return
		}
		r.drain(rec.ConnectionID, s, "response")
		if r.conns[rec.ConnectionID] != s {
			delete(r.unparsed, rec.ConnectionID)
			return
		}
		r.closeConn(rec.ConnectionID, s, rec.Time)
		delete(r.conns, rec.ConnectionID)
		delete(r.unparsed, rec.ConnectionID)
	}
}

func (r *Reassembler) drain(connID string, s *connState, dir string) {
	for {
		if r.conns[connID] != s {
			return
		}
		ch, ok := s.pending[dir][s.next[dir]]
		if !ok {
			if len(s.pending[dir]) == 0 {
				delete(s.gapSince, dir)
			}
			return
		}
		delete(s.pending[dir], s.next[dir])
		s.pendingBytes[dir] -= len(ch.data)
		s.next[dir] += uint64(len(ch.data))
		if !r.deliver(connID, s, dir, ch.data, ch.at, ch.pid, ch.pname) {
			return
		}
	}
}

// hold keeps a chunk until the ones before it arrive, leaving out any part
// that was already delivered.
func (s *connState) hold(dir string, offset uint64, ch pendingChunk) {
	if done := s.next[dir]; offset < done {
		if offset+uint64(len(ch.data)) <= done {
			return
		}
		ch.data = ch.data[done-offset:]
		offset = done
	}
	if old, exists := s.pending[dir][offset]; len(ch.data) == 0 || exists && len(old.data) >= len(ch.data) {
		return
	} else if exists {
		s.pendingBytes[dir] -= len(old.data)
	}
	s.pending[dir][offset] = ch
	s.pendingBytes[dir] += len(ch.data)
}

var directions = []string{"request", "response"}

// skipOldGaps gives up on missing data once it is clearly not just late.
func (r *Reassembler) skipOldGaps(connID string, s *connState, now time.Time) {
	for _, dir := range directions {
		for r.conns[connID] == s && len(s.pending[dir]) > 0 {
			since, waiting := s.gapSince[dir]
			if !waiting {
				// The gap has been there since the first chunk after it.
				since = now
				for _, ch := range s.pending[dir] {
					if ch.at.Before(since) {
						since = ch.at
					}
				}
				s.gapSince[dir] = since
			}
			if now.Sub(since) < gapTimeout && s.pendingBytes[dir] <= maxPendingBytes {
				break
			}
			r.skipGap(connID, s, dir)
		}
	}
}

// skipGap moves a direction past its missing bytes and delivers what follows.
func (r *Reassembler) skipGap(connID string, s *connState, dir string) {
	offsets := slices.Sorted(maps.Keys(s.pending[dir]))
	first := s.pending[dir][offsets[0]]
	lost := int64(offsets[0] - s.next[dir])
	s.next[dir] = offsets[0]
	delete(s.gapSince, dir)
	switch {
	case s.parser != nil:
		r.sink(Event{Time: first.at, Probe: s.probeName, ConnectionID: connID, PID: s.pid, PName: s.pname, Kind: EventGap, Lost: lost, Direction: dir})
		s.parser.gap(dir, lost, first.at)
	case dir == "request":
		for _, d := range s.deferred {
			if d.direction == "response" {
				s.droppedAt = d.at
			}
		}
		s.probe, s.deferred, s.joinedLate = nil, nil, true
	case !s.joinedLate:
		s.deferred = append(s.deferred, deferredFeed{direction: dir, lost: lost, at: first.at})
	}
	r.drain(connID, s, dir)
	// Chunks that overlapped the one just delivered need trimming.
	for _, off := range offsets[1:] {
		if ch, ok := s.pending[dir][off]; ok && off < s.next[dir] {
			delete(s.pending[dir], off)
			s.pendingBytes[dir] -= len(ch.data)
			s.hold(dir, off, ch)
		}
	}
	r.drain(connID, s, dir)
}

func (r *Reassembler) deliver(connID string, s *connState, dir string, data []byte, at time.Time, pid int64, pname string) bool {
	if s.parser == nil {
		if dir != "request" {
			s.deferred = append(s.deferred, deferredFeed{direction: dir, data: append([]byte(nil), data...), at: at, pid: pid, pname: pname})
			return true
		}
		s.probe = append(s.probe, data...)
		status := chooseParser(s.probe)
		switch status {
		case parseUndecided:
			return true
		case parseUnparsed:
			r.sink(Event{
				Time:         at,
				Probe:        s.probeName,
				ExchangeID:   connID + "#0",
				ConnectionID: connID,
				StreamID:     "0",
				PID:          pid,
				PName:        pname,
				Kind:         EventError,
				Err:          fmt.Errorf("%w: transport", ErrUnparsed),
			})
			r.unparsed[connID] = true
			delete(r.conns, connID)
			return false
		case parseH2:
			s.parser = newHTTP2Conn(connID, r.sink)
			s.parser.setProbe(s.probeName)
			payload := append([]byte(nil), s.probe[len(h2ClientPreface):]...)
			s.probe = nil
			if len(payload) > 0 {
				s.parser.feed("request", payload, at, pid, pname)
			}
		case parseH1:
			h1 := newHTTP1Conn(connID, r.sink)
			h1.respLost = s.joinedLate
			h1.joinedLate = s.joinedLate && s.next["response"] == 0
			h1.droppedAt = s.droppedAt
			s.parser = h1
			s.parser.setProbe(s.probeName)
			payload := append([]byte(nil), s.probe...)
			s.probe = nil
			s.parser.feed("request", payload, at, pid, pname)
		}
		deferred := s.deferred
		s.deferred = nil
		for _, d := range deferred {
			if d.lost > 0 {
				s.parser.gap(d.direction, d.lost, d.at)
				continue
			}
			s.parser.feed(d.direction, d.data, d.at, d.pid, d.pname)
		}
		return true
	}
	s.parser.feed(dir, data, at, pid, pname)
	return true
}

// StartsConnection reports whether data can be the first bytes that a client
// sends on a connection, or on HTTP/1 the first of any request.
func StartsConnection(data []byte) bool {
	return startsRequest(data) || bytes.HasPrefix(data, []byte(h2ClientPreface))
}

type parserKind int

const (
	parseUndecided parserKind = iota
	parseUnparsed
	parseH1
	parseH2
)

func chooseParser(probe []byte) parserKind {
	if len(probe) == 0 {
		return parseUndecided
	}
	p := string(probe)
	if strings.HasPrefix(h2ClientPreface, p) {
		if len(probe) < len(h2ClientPreface) {
			return parseUndecided
		}
	}
	if len(probe) >= len(h2ClientPreface) && strings.HasPrefix(p, h2ClientPreface) {
		return parseH2
	}
	for _, m := range http1Methods {
		if strings.HasPrefix(p, m) {
			return parseH1
		}
		if strings.HasPrefix(m, p) && len(probe) < len(m) {
			return parseUndecided
		}
	}
	return parseUnparsed
}

func (r *Reassembler) closeConn(connID string, s *connState, at time.Time) {
	for _, dir := range directions {
		for r.conns[connID] == s && len(s.pending[dir]) > 0 {
			r.skipGap(connID, s, dir)
		}
	}
	if r.conns[connID] != s {
		return // the rest turned out not to be HTTP
	}
	if s.parser != nil {
		s.parser.close(at)
		return
	}
	if s.hadData {
		r.sink(Event{
			Time:         at,
			Probe:        s.probeName,
			ExchangeID:   connID + "#0",
			ConnectionID: connID,
			StreamID:     "0",
			PID:          s.pid,
			PName:        s.pname,
			Kind:         EventError,
			Err:          fmt.Errorf("%w: no request headers", ErrIncomplete),
		})
	}
}

func (r *Reassembler) Sweep(now time.Time, idle time.Duration) {
	for connID, s := range r.conns {
		if s.parser != nil {
			s.parser.sweepIdle(now, idle)
		}
		if quietFor := now.Sub(s.lastActivity); quietFor > idle && (s.parser == nil || !s.parser.quiet() || quietFor > connRetention) {
			r.closeConn(connID, s, now)
			delete(r.conns, connID)
			continue
		}
		r.skipOldGaps(connID, s, now)
	}
}

func (r *Reassembler) Close() {
	now := time.Now()
	for connID, s := range r.conns {
		r.closeConn(connID, s, now)
		delete(r.conns, connID)
	}
}
