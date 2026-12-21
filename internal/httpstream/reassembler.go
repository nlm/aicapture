package httpstream

import (
	"fmt"
	"strings"
	"time"

	"aicapture/internal/ecapture"
)

const h2ClientPreface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"

var http1Methods = []string{"GET ", "POST ", "PUT ", "HEAD ", "DELETE ", "PATCH ", "OPTIONS ", "CONNECT ", "TRACE "}

type connParser interface {
	feed(direction string, data []byte, at time.Time, pid int64, pname string)
	close(at time.Time)
	setProbe(probe string)
}

type idleSweeper interface {
	sweepIdle(now time.Time, idle time.Duration)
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
			next: map[string]uint64{"request": 0, "response": 0},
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
		if rec.Offset < s.next[dir] {
			return
		}
		if _, exists := s.pending[dir][rec.Offset]; exists {
			return
		}
		s.pending[dir][rec.Offset] = pendingChunk{
			data:  append([]byte(nil), rec.Data...),
			at:    rec.Time,
			pid:   rec.PID,
			pname: rec.PName,
		}
		r.drain(rec.ConnectionID, s, dir)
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
			return
		}
		delete(s.pending[dir], s.next[dir])
		s.next[dir] += uint64(len(ch.data))
		if !r.deliver(connID, s, dir, ch.data, ch.at, ch.pid, ch.pname) {
			return
		}
	}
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
			s.parser = newHTTP1Conn(connID, r.sink)
			s.parser.setProbe(s.probeName)
			payload := append([]byte(nil), s.probe...)
			s.probe = nil
			s.parser.feed("request", payload, at, pid, pname)
		}
		deferred := s.deferred
		s.deferred = nil
		for _, d := range deferred {
			s.parser.feed(d.direction, d.data, d.at, d.pid, d.pname)
		}
		return true
	}
	s.parser.feed(dir, data, at, pid, pname)
	return true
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
		if now.Sub(s.lastActivity) > idle {
			r.closeConn(connID, s, now)
			delete(r.conns, connID)
			continue
		}
		if sw, ok := s.parser.(idleSweeper); ok {
			sw.sweepIdle(now, idle)
		}
	}
}

func (r *Reassembler) Close() {
	now := time.Now()
	for connID, s := range r.conns {
		r.closeConn(connID, s, now)
		delete(r.conns, connID)
	}
}
