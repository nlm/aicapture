package bundledtls

import (
	"fmt"
	"net/netip"
	"strconv"
	"time"

	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/httpstream"
)

// ProbeName identifies this package's records.
const ProbeName = "bundled"

const (
	eventData   = 1
	eventSent   = 2
	eventClosed = 3

	dirWrite = 0
	dirRead  = 1

	unsentTimeout = time.Second
	maxUnsent     = 64 << 20 // bytes held for all threads
	// sessionRetention is only for connections whose end was missed.
	sessionRetention = 2 * time.Hour
	// sessionMemory is long, because the kernel goes on counting when a
	// session's memory is used again.
	sessionMemory = 24 * time.Hour

	// An answer whose request was missed is told from other traffic by its
	// steady flow of data.
	unreadPieces = 5
	unreadAfter  = time.Second
	unreadPause  = 5 * time.Second  // starts the count again
	unreadEnd    = 15 * time.Second // of silence
)

type tuple struct {
	local, remote netip.AddrPort
}

// event is what the eBPF program reports.
type event struct {
	kind    uint8
	dir     uint8
	unsent  bool // the next eventSent of the same thread names the connection
	at      time.Time
	session uint64 // address of the library's state
	offset  uint64 // within the session's direction
	pid     uint32
	tid     uint32
	size    uint32
	tuple   tuple // zero if not known
	data    []byte
}

type connKey struct {
	pid   uint32
	tuple tuple
}

type connection struct {
	id      string
	key     connKey
	pname   string
	started bool // a request was seen from its first byte
	joined  bool // data was sent before that
	next    [2]uint64
	lastUse time.Time
	unread  unreadAnswer
}

// unreadAnswer is data that arrives before a request was seen.
type unreadAnswer struct {
	since, last time.Time
	pieces      int
	reported    bool
}

type sessionKey struct {
	pid     uint32
	dir     uint8
	session uint64
}

// session is one direction of a library's state. It can move to another
// connection, because freed memory gets used again.
type session struct {
	conn    *connection
	seen    uint64 // end of the last event
	start   uint64 // offset at which it joined the connection
	base    uint64 // the connection's offset at that point
	lastUse time.Time
}

type threadKey struct{ pid, tid uint32 }

// assembler turns events into the records of numbered byte streams that the
// rest of the program works with.
type assembler struct {
	pname    func(pid uint32) string
	emit     func(ecapture.Record)
	onJoin   func(*connection) // called for connections that began too early to be read
	onUnread func(c *connection, answering bool)
	run      string // tells the connections of different runs apart
	seq      int
	conns    map[connKey]*connection
	sessions map[sessionKey]*session
	unsent   map[threadKey][]event
	held     int // bytes in unsent
}

func newAssembler(pname func(uint32) string, emit func(ecapture.Record)) *assembler {
	return &assembler{
		pname:    pname,
		run:      strconv.FormatInt(time.Now().UnixMilli(), 36),
		emit:     emit,
		onJoin:   func(*connection) {},
		onUnread: func(*connection, bool) {},
		conns:    map[connKey]*connection{},
		sessions: map[sessionKey]*session{},
		unsent:   map[threadKey][]event{},
	}
}

func (a *assembler) handle(ev event) {
	thread := threadKey{ev.pid, ev.tid}
	switch ev.kind {
	case eventData:
		if ev.unsent {
			if a.held+len(ev.data) > maxUnsent {
				a.releaseAll()
			}
			a.unsent[thread] = append(a.unsent[thread], ev)
			a.held += len(ev.data)
			return
		}
		a.data(ev)
	case eventSent:
		a.release(thread, ev.tuple)
	case eventClosed:
		if c := a.conns[connKey{ev.pid, ev.tuple}]; c != nil {
			a.end(c, ev.at)
		}
	}
}

// release processes what a thread has encrypted. Without a tuple, it belongs
// to the connection that its session was last seen on, if any.
func (a *assembler) release(thread threadKey, t tuple) {
	held := a.unsent[thread]
	delete(a.unsent, thread)
	for _, ev := range held {
		a.held -= len(ev.data)
		ev.tuple = t
		a.data(ev)
	}
}

func (a *assembler) releaseAll() {
	for thread := range a.unsent {
		a.release(thread, tuple{})
	}
}

func (a *assembler) data(ev event) {
	key := sessionKey{ev.pid, ev.dir, ev.session}
	s := a.sessions[key]
	if s == nil {
		s = &session{}
		a.sessions[key] = s
	}
	joined := s.seen
	// The kernel counts from zero again if it has forgotten the session. The
	// very first piece can be lost.
	restarted := ev.offset < s.start || ev.offset == 0 && s.seen > 0
	joined = min(joined, ev.offset)
	s.seen = ev.offset + uint64(ev.size)
	s.lastUse = ev.at
	conn := a.connectionFor(ev, s)
	if conn == nil {
		return
	}
	conn.lastUse = ev.at
	if conn != s.conn || restarted {
		s.conn, s.start, s.base = conn, joined, conn.next[ev.dir]
	}
	if !conn.started {
		if ev.dir != dirWrite {
			a.noteUnread(conn, ev.at)
			return
		}
		if !httpstream.StartsConnection(ev.data) {
			if !conn.joined {
				conn.joined = true
				a.onJoin(conn)
			}
			return
		}
		// Whatever came before belongs to requests that were missed.
		conn.started = true
		a.endUnread(conn)
		for k, other := range a.sessions {
			if other.conn == conn {
				other.start, other.base = other.seen, 0
				if k == key {
					other.start = ev.offset
				}
			}
		}
	}
	offset := s.base + ev.offset - s.start
	conn.next[ev.dir] = offset + uint64(ev.size)
	if len(ev.data) == 0 {
		return // the gap says it all
	}
	rec := ecapture.Record{
		Kind:         "stream_chunk",
		Time:         ev.at,
		Probe:        ProbeName,
		Direction:    "request",
		ConnectionID: conn.id,
		PID:          int64(ev.pid),
		PName:        conn.pname,
		Offset:       offset,
		Length:       uint32(len(ev.data)),
		Data:         ev.data,
	}
	src, dst := conn.key.tuple.local, conn.key.tuple.remote
	if ev.dir == dirRead {
		rec.Direction = "response"
		src, dst = dst, src
	}
	rec.SrcIP, rec.SrcPort = src.Addr().String(), uint32(src.Port())
	rec.DstIP, rec.DstPort = dst.Addr().String(), uint32(dst.Port())
	a.emit(rec)
}

// connectionFor returns the connection that an event belongs to: the one that
// it names, or else the one that the session, or its other direction, was
// last seen on.
func (a *assembler) connectionFor(ev event, s *session) *connection {
	if ev.tuple == (tuple{}) {
		other := a.sessions[sessionKey{ev.pid, 1 - ev.dir, ev.session}]
		if other != nil && other.conn != nil && (s.conn == nil || other.conn.lastUse.After(s.conn.lastUse)) {
			return other.conn
		}
		return s.conn
	}
	key := connKey{ev.pid, ev.tuple}
	c := a.conns[key]
	if c == nil {
		a.seq++
		c = &connection{id: fmt.Sprintf("%s-%s-%d-%d", ProbeName, a.run, ev.pid, a.seq), key: key, pname: a.pname(ev.pid)}
		a.conns[key] = c
	}
	return c
}

func (a *assembler) noteUnread(c *connection, at time.Time) {
	u := &c.unread
	if !u.reported && at.Sub(u.last) > unreadPause {
		*u = unreadAnswer{since: at}
	}
	u.last = at
	u.pieces++
	if !u.reported && u.pieces >= unreadPieces && at.Sub(u.since) >= unreadAfter {
		u.reported = true
		a.onUnread(c, true)
	}
}

func (a *assembler) endUnread(c *connection) {
	if c.unread.reported {
		a.onUnread(c, false)
	}
	c.unread = unreadAnswer{}
}

func (a *assembler) end(c *connection, at time.Time) {
	a.endUnread(c)
	delete(a.conns, c.key)
	for _, s := range a.sessions {
		if s.conn == c {
			s.conn = nil // how far it got matters to the next connection
		}
	}
	if c.started {
		a.emit(ecapture.Record{Kind: "stream_end", Time: at, Probe: ProbeName, ConnectionID: c.id, PID: int64(c.key.pid), PName: c.pname, End: true})
	}
}

// tick deals with events that did not come.
func (a *assembler) tick(now time.Time) {
	for thread, held := range a.unsent {
		if now.Sub(held[0].at) > unsentTimeout {
			a.release(thread, tuple{})
		}
	}
	for _, c := range a.conns {
		if c.unread.reported && now.Sub(c.unread.last) > unreadEnd {
			a.endUnread(c)
		}
		if now.Sub(c.lastUse) > sessionRetention {
			a.end(c, now)
		}
	}
	for k, s := range a.sessions {
		if now.Sub(s.lastUse) > sessionMemory {
			delete(a.sessions, k)
		}
	}
}
