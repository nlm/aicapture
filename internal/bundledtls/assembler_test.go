package bundledtls

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/ecapture"
)

type feeder struct {
	a       *assembler
	at      time.Time
	records []ecapture.Record
	offsets map[string]uint64
}

func newFeeder() *feeder {
	f := &feeder{at: time.Unix(1000, 0), offsets: map[string]uint64{}}
	f.a = newAssembler(func(pid uint32) string { return fmt.Sprintf("agent%d", pid) }, func(r ecapture.Record) { f.records = append(f.records, r) })
	return f
}

func conn(port uint16) tuple {
	return tuple{local: netip.AddrPortFrom(netip.MustParseAddr("10.0.0.1"), port), remote: netip.MustParseAddrPort("1.2.3.4:443")}
}

func (f *feeder) data(kind string, session uint64, t tuple, text string) {
	f.at = f.at.Add(time.Millisecond)
	key := fmt.Sprint(kind[:1], session)
	ev := event{kind: eventData, at: f.at, session: session, offset: f.offsets[key], pid: 7, tid: 70, size: uint32(len(text)), data: []byte(text), tuple: t}
	switch kind {
	case "read":
		ev.dir = dirRead
	case "write, sent later":
		ev.unsent = true
	}
	f.offsets[key] += uint64(len(text))
	f.a.handle(ev)
}

func (f *feeder) lose(kind string, session uint64, text string) {
	f.offsets[fmt.Sprint(kind[:1], session)] += uint64(len(text))
}

func (f *feeder) socket(kind uint8, t tuple) {
	f.a.handle(event{kind: kind, at: f.at, pid: 7, tid: 70, tuple: t})
}

// want compares the records, written as connection number, direction, offset
// and data.
func (f *feeder) want(t *testing.T, want ...string) {
	t.Helper()
	ids := map[string]int{}
	var got []string
	for _, r := range f.records {
		if _, ok := ids[r.ConnectionID]; !ok {
			ids[r.ConnectionID] = len(ids) + 1
		}
		if r.Kind == "stream_end" {
			got = append(got, fmt.Sprintf("%d end", ids[r.ConnectionID]))
			continue
		}
		got = append(got, fmt.Sprintf("%d %s@%d %s", ids[r.ConnectionID], r.Direction, r.Offset, r.Data))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("records:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRecordsCarryProcessAndAddresses(t *testing.T) {
	f := newFeeder()
	f.data("write", 1, conn(5000), "GET / HTTP/1.1\r\n")
	f.data("read", 1, conn(5000), "HTTP/1.1 200")
	req, resp := f.records[0], f.records[1]
	if req.PID != 7 || req.PName != "agent7" || req.Probe != ProbeName || !req.Time.Equal(time.Unix(1000, int64(time.Millisecond))) {
		t.Fatalf("request = %+v", req)
	}
	if req.SrcIP != "10.0.0.1" || req.SrcPort != 5000 || req.DstIP != "1.2.3.4" || req.DstPort != 443 {
		t.Fatalf("request addresses = %+v", req)
	}
	if resp.SrcIP != "1.2.3.4" || resp.DstPort != 5000 {
		t.Fatalf("response addresses = %+v", resp)
	}
}

func TestSessionOnSeveralConnectionsInTurn(t *testing.T) {
	f := newFeeder()
	// The memory of a closed session is often used again for the next one.
	f.data("write", 1, conn(5000), "GET /a")
	f.data("read", 1, conn(5000), "one")
	f.data("write", 1, conn(5001), "GET /b")
	f.data("read", 1, tuple{}, "two")
	f.want(t, "1 request@0 GET /a", "1 response@0 one", "2 request@0 GET /b", "2 response@0 two")
}

// The kernel's offsets go on counting when memory is used again.
func TestSessionReusedAfterItsConnectionClosed(t *testing.T) {
	f := newFeeder()
	f.data("write", 1, conn(5000), "GET /a")
	f.data("read", 1, conn(5000), "one")
	f.socket(eventClosed, conn(5000))
	f.data("write", 1, conn(5001), "GET /b")
	f.data("read", 1, conn(5001), "two")
	f.want(t, "1 request@0 GET /a", "1 response@0 one", "1 end", "2 request@0 GET /b", "2 response@0 two")

	// What is lost at the start of the new one is still noticed.
	f.records = nil
	f.socket(eventClosed, conn(5001))
	f.data("write", 1, conn(5002), "GET /c")
	f.lose("read", 1, "HTTP")
	f.data("read", 1, conn(5002), "/1.1")
	f.want(t, "1 end", "2 request@0 GET /c", "2 response@4 /1.1")
}

// The kernel remembers a limited number of sessions, and counts from zero if
// it has forgotten one.
func TestSessionForgottenByTheKernel(t *testing.T) {
	f := newFeeder()
	f.data("write", 1, conn(5000), "GET /a")
	f.data("read", 1, conn(5000), "one")
	clear(f.offsets)
	f.data("write", 1, conn(5000), "GET /b")
	f.data("read", 1, conn(5000), "two")
	f.data("read", 1, conn(5000), "three")
	f.want(t, "1 request@0 GET /a", "1 response@0 one", "1 request@6 GET /b", "1 response@3 two", "1 response@6 three")
}

func TestSessionForgottenByTheKernelAndItsStartLost(t *testing.T) {
	f := newFeeder()
	f.data("write", 1, conn(5000), "GET /a")
	f.data("read", 1, conn(5000), "a long answer")
	f.socket(eventClosed, conn(5000))
	f.data("write", 1, conn(5001), "GET /b")
	f.data("read", 1, conn(5001), "another")
	for _, c := range []tuple{conn(5001), conn(5002)} { // the same connection, and a new one
		clear(f.offsets)
		f.data("write", 1, c, "GET /c")
		f.lose("read", 1, "x")
		f.data("read", 1, c, "yz")
	}
	for _, r := range f.records {
		if r.Offset > 100 {
			t.Errorf("%s at %d", r.Direction, r.Offset)
		}
	}
}

func TestSeparateKeysPerDirection(t *testing.T) {
	f := newFeeder()
	f.data("write, sent later", 1, tuple{}, "GET /a ")
	f.data("write, sent later", 1, tuple{}, "more")
	f.want(t)
	f.socket(eventSent, conn(5000))
	f.data("read", 2, conn(5000), "one")
	f.data("write, sent later", 3, tuple{}, "GET /b") // new key, same connection
	f.socket(eventSent, conn(5000))
	f.want(t, "1 request@0 GET /a ", "1 request@7 more", "1 response@0 one", "1 request@11 GET /b")
}

func TestUnsentDataFallsBackToTheKnownConnection(t *testing.T) {
	f := newFeeder()
	f.data("write, sent later", 1, tuple{}, "GET /a")
	f.socket(eventSent, conn(5000))
	f.data("write, sent later", 1, tuple{}, "tail")
	f.a.tick(f.at.Add(unsentTimeout / 2))
	f.want(t, "1 request@0 GET /a")
	f.a.tick(f.at.Add(2 * unsentTimeout))
	f.want(t, "1 request@0 GET /a", "1 request@6 tail")
}

func TestLostEventsLeaveAGap(t *testing.T) {
	f := newFeeder()
	f.data("write", 1, conn(5000), "GET /a")
	f.data("read", 1, conn(5000), "one")
	f.lose("read", 1, "two")
	f.data("read", 1, conn(5000), "three")
	f.want(t, "1 request@0 GET /a", "1 response@0 one", "1 response@6 three")
}

func TestConnectionJoinedMidwayStartsAtTheNextRequest(t *testing.T) {
	f := newFeeder()
	var joined []string
	f.a.onJoin = func(c *connection) { joined = append(joined, c.pname+" "+c.key.tuple.remote.String()) }
	f.data("write", 1, conn(5000), "rest of a body")
	f.data("write", 1, conn(5000), "more of it")
	f.data("read", 1, conn(5000), "answer to it")
	f.data("write", 1, conn(5000), "POST /a")
	f.data("read", 1, conn(5000), "one")
	f.want(t, "1 request@0 POST /a", "1 response@0 one")
	if len(joined) != 1 || joined[0] != "agent7 1.2.3.4:443" {
		t.Fatalf("reported %q", joined)
	}
}

func TestClosedConnectionEndsAndIsForgotten(t *testing.T) {
	f := newFeeder()
	f.data("write", 1, conn(5000), "GET /a")
	f.socket(eventClosed, conn(5000))
	f.socket(eventClosed, conn(6000)) // never carried anything
	f.data("write", 1, conn(5000), "GET /b")
	f.want(t, "1 request@0 GET /a", "1 end", "2 request@0 GET /b")
	f.socket(eventClosed, conn(5000))
	if len(f.a.conns) != 0 {
		t.Fatalf("kept %d connections", len(f.a.conns))
	}
}

func TestQuietConnectionsAreForgotten(t *testing.T) {
	f := newFeeder()
	f.data("write", 1, conn(5000), "GET /a")
	f.data("write", 2, tuple{}, "GET /never bound")
	f.a.tick(f.at.Add(sessionMemory + time.Minute))
	if len(f.a.conns)+len(f.a.sessions) != 0 {
		t.Fatalf("kept %d connections and %d sessions", len(f.a.conns), len(f.a.sessions))
	}
}

func TestUnsentDataIsBounded(t *testing.T) {
	f := newFeeder()
	f.data("write, sent later", 1, tuple{}, "GET /a")
	f.socket(eventSent, conn(5000))
	// A steady stream must not put off the timeout.
	for range 10 {
		f.data("write, sent later", 1, tuple{}, "x")
		f.at = f.at.Add(unsentTimeout / 5)
		f.a.tick(f.at)
	}
	if len(f.records) < 5 {
		t.Fatalf("only %d records", len(f.records))
	}
	big := strings.Repeat("x", 1<<20)
	for thread := range uint32(200) {
		f.a.handle(event{kind: eventData, unsent: true, at: f.at, pid: 8, tid: thread, session: uint64(thread), size: 1 << 20, data: []byte(big)})
	}
	for range 100 {
		f.a.handle(event{kind: eventData, unsent: true, at: f.at, pid: 9, tid: 1, session: 1, size: 1 << 20, data: []byte(big)})
	}
	held := 0
	for _, evs := range f.a.unsent {
		for _, ev := range evs {
			held += len(ev.data)
		}
	}
	if held > maxUnsent || held == 0 {
		t.Fatalf("holding %d bytes", held)
	}
}

func TestAnswerToMissedRequestIsNoticed(t *testing.T) {
	f := newFeeder()
	var seen []string
	f.a.onUnread = func(c *connection, answering bool) {
		seen = append(seen, fmt.Sprintf("%d %v", c.key.tuple.local.Port(), answering))
	}
	read := func(port uint16, pieces int, pause time.Duration) {
		for range pieces {
			f.at = f.at.Add(pause)
			f.data("read", uint64(port), conn(port), "piece")
		}
	}
	expect := func(want ...string) {
		t.Helper()
		if strings.Join(seen, ", ") != strings.Join(want, ", ") {
			t.Fatalf("got %q, want %q", seen, want)
		}
		seen = nil
	}
	read(1, 9, 10*time.Millisecond) // over at once
	read(2, 9, 20*time.Second)      // signs of life
	expect()
	read(3, 9, 300*time.Millisecond)
	expect("3 true")
	f.a.tick(f.at.Add(5 * time.Second))
	expect()
	f.data("write", 3, conn(3), "POST /next") // the next one can be read
	expect("3 false")
	read(3, 9, 300*time.Millisecond)
	expect()
	read(4, 9, 300*time.Millisecond)
	read(5, 9, 300*time.Millisecond)
	expect("4 true", "5 true")
	f.socket(eventClosed, conn(4))
	expect("4 false")
	f.a.tick(f.at.Add(time.Minute))
	expect("5 false")
}
