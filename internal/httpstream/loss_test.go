package httpstream

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2/hpack"
)

// wire plays both directions of one connection into a reassembler. Chunks
// passed to lose advance the stream offset but are never delivered.
type wire struct {
	r      *Reassembler
	events *[]Event
	now    time.Time
	off    map[string]uint64
}

func newWire() *wire {
	events, sink := collectEvents()
	return &wire{r: NewReassembler(sink), events: events, now: time.Unix(20000, 0), off: map[string]uint64{}}
}

func (w *wire) send(dir string, chunks ...string) {
	for _, c := range chunks {
		w.now = w.now.Add(10 * time.Millisecond)
		w.r.Feed(rec("c1", dir, w.off[dir], w.now, c))
		w.off[dir] += uint64(len(c))
	}
}

func (w *wire) lose(dir, chunk string) { w.off[dir] += uint64(len(chunk)) }

// settle lets the reassembler give up on anything still missing.
func (w *wire) settle() {
	w.now = w.now.Add(gapTimeout + time.Second)
	w.r.Sweep(w.now, time.Hour)
}

// outcome summarises an exchange: its response text, bytes lost, and how it
// ended.
func (w *wire) outcome(id string) string {
	text, lost, end := "", int64(0), "open"
	for _, ev := range *w.events {
		if ev.ExchangeID != id {
			continue
		}
		switch ev.Kind {
		case EventResponseBodyChunk:
			text += string(ev.Data)
		case EventDataLost:
			lost += ev.Lost
		case EventResponseBodyComplete:
			end = "complete"
		case EventError:
			end = "error"
			if errors.Is(ev.Err, ErrDataLost) {
				end = "lost"
			}
		}
	}
	return fmt.Sprintf("%q lost=%d %s", text, lost, end)
}

func (w *wire) sse() string {
	var out []string
	for _, ev := range *w.events {
		if ev.Kind == EventSSE {
			out = append(out, string(ev.SSE.Data))
		}
	}
	return strings.Join(out, " ")
}

func (w *wire) want(t *testing.T, id, want string) {
	t.Helper()
	if got := w.outcome(id); got != want {
		t.Fatalf("%s = %s, want %s\nevents: %v", id, got, want, kinds(*w.events))
	}
}

func (w *wire) gaps() (n int, broken bool) {
	for _, ev := range *w.events {
		if ev.Kind == EventGap {
			n++
			broken = broken || ev.Err != nil
		}
	}
	return n, broken
}

const h1Req = "POST /v1/messages HTTP/1.1\r\nHost: h\r\nContent-Length: 2\r\n\r\n{}"

func h1Resp(body string) (head, rest string) {
	return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", len(body)), body
}

func TestLateChunkIsNotTreatedAsLost(t *testing.T) {
	w := newWire()
	head, body := h1Resp("hello")
	w.send("request", h1Req)
	w.send("response", head)
	w.r.Feed(rec("c1", "response", uint64(len(head)+2), w.now.Add(100*time.Millisecond), body[2:]))
	w.r.Feed(rec("c1", "response", uint64(len(head)), w.now.Add(200*time.Millisecond), body[:2]))
	w.want(t, "c1#1", `"hello" lost=0 complete`)
}

func TestOverlappingChunkIsTrimmed(t *testing.T) {
	w := newWire()
	head, _ := h1Resp("hello")
	w.send("request", h1Req)
	w.send("response", head, "hel")
	w.r.Feed(rec("c1", "response", uint64(len(head)+1), w.now, "ello"))
	w.want(t, "c1#1", `"hello" lost=0 complete`)
}

func TestHTTP1ResumesAfterLossInsideBody(t *testing.T) {
	w := newWire()
	head, _ := h1Resp("aaabbbccc")
	w.send("request", h1Req)
	w.send("response", head, "aaa")
	w.lose("response", "bbb")
	w.send("response", "ccc")
	w.want(t, "c1#1", `"aaa" lost=0 open`)
	w.settle()
	w.want(t, "c1#1", `"aaaccc" lost=3 complete`)
	if n, broken := w.gaps(); n != 1 || broken {
		t.Fatalf("gaps = %d, broken = %v", n, broken)
	}
}

func TestLossIsNoticedWhileTrafficContinues(t *testing.T) {
	w := newWire()
	head, _ := h1Resp("aaabbbcccddd")
	w.send("request", h1Req)
	w.send("response", head, "aaa")
	w.lose("response", "bbb")
	w.send("response", "ccc")
	w.now = w.now.Add(gapTimeout)
	w.send("response", "ddd")
	w.want(t, "c1#1", `"aaacccddd" lost=3 complete`)
}

func TestLossIsNoticedWhenConnectionEnds(t *testing.T) {
	w := newWire()
	head, _ := h1Resp("aaabbbccc")
	w.send("request", h1Req)
	w.send("response", head, "aaa")
	w.lose("response", "bbb")
	w.send("response", "ccc")
	w.r.Feed(endRec("c1", "response", w.now))
	w.want(t, "c1#1", `"aaaccc" lost=3 complete`)
}

func TestLossAcrossHTTP1MessagesOnlyAffectsThoseMessages(t *testing.T) {
	for name, lost := range map[string]int{"response header": 0, "end of response": 1} {
		t.Run(name, func(t *testing.T) {
			w := newWire()
			head, body := h1Resp("one")
			w.send("request", h1Req)
			for i, c := range []string{head, body} {
				if i == lost {
					w.lose("response", c)
				} else {
					w.send("response", c)
				}
			}
			for _, text := range []string{"two", "three"} {
				w.send("request", h1Req)
				head, body := h1Resp(text)
				w.send("response", head, body)
			}
			w.settle()
			if lost == 0 {
				w.want(t, "c1#1", fmt.Sprintf(`"" lost=%d lost`, len(head)))
			} else {
				w.want(t, "c1#1", `"" lost=3 complete`)
			}
			w.want(t, "c1#2", `"two" lost=0 complete`)
			w.want(t, "c1#3", `"three" lost=0 complete`)
		})
	}
}

func TestLostHTTP1RequestDoesNotShiftLaterResponses(t *testing.T) {
	w := newWire()
	w.send("request", h1Req)
	head, body := h1Resp("one")
	w.send("response", head, body)
	w.lose("request", h1Req)
	head, body = h1Resp("two")
	w.send("response", head, body)
	w.send("request", h1Req)
	w.settle()
	head, body = h1Resp("three")
	w.send("response", head, body)
	w.want(t, "c1#1", `"one" lost=0 complete`)
	w.want(t, "c1#2", `"three" lost=0 complete`)
}

func h1Chunk(s string) string { return fmt.Sprintf("%x\r\n%s\r\n", len(s), s) }

func TestHTTP1ChunkedStreamResumesAfterLosingWholeChunks(t *testing.T) {
	w := newWire()
	w.send("request", h1Req)
	w.send("response", "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n", h1Chunk("data: one\n\n"))
	w.lose("response", h1Chunk("data: two\n\n"))
	w.send("response", h1Chunk("data: three\n\n"), "0\r\n\r\n")
	w.settle()
	if got := w.sse(); got != "one three" {
		t.Fatalf("SSE = %q", got)
	}
	if got := w.outcome("c1#1"); !strings.HasSuffix(got, "lost=16 complete") {
		t.Fatalf("outcome = %s", got)
	}
}

func TestSSEEventCutByLossIsDropped(t *testing.T) {
	w := newWire()
	body := "data: one\n\ndata: two\n\ndata: three\n\n"
	w.send("request", h1Req)
	w.send("response", fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: %d\r\n\r\n", len(body)), body[:18])
	w.lose("response", body[18:20])
	w.send("response", body[20:])
	w.settle()
	if got := w.sse(); got != "one three" {
		t.Fatalf("SSE = %q", got)
	}
}

func TestLossInCompressedBodyIsReportedOnce(t *testing.T) {
	w := newWire()
	parts := encodeParts(t, "gzip", "aaa", "bbb", "ccc")
	size := 0
	for _, p := range parts {
		size += len(p)
	}
	w.send("request", h1Req)
	w.send("response", fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n", size), string(parts[0]))
	w.lose("response", string(parts[1]))
	w.send("response", string(parts[2]), string(parts[3]))
	w.settle()
	w.want(t, "c1#1", fmt.Sprintf(`"aaa" lost=%d complete`, len(parts[1])))
	if hasKind(*w.events, EventDecodeError) {
		t.Fatal("loss was also reported as a decoding failure")
	}
}

func h2Start(t *testing.T, w *wire, streams ...uint32) {
	t.Helper()
	w.send("request", h2ClientPreface)
	for _, id := range streams {
		h2Open(t, w, id)
	}
}

func h2Open(t *testing.T, w *wire, id uint32) {
	t.Helper()
	w.send("request", string(h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, id, encodeH2(t, ":method", "POST", ":scheme", "https", ":authority", "h", ":path", "/v1/messages"))))
	w.send("response", string(h2Frame(h2HeadersFrame, tfEndHeaders, id, encodeH2(t, ":status", "200"))))
}

func h2Data(id uint32, s string) string { return string(h2Frame(h2DataFrame, 0, id, []byte(s))) }
func h2Last(id uint32, s string) string {
	return string(h2Frame(h2DataFrame, tfEndStream, id, []byte(s)))
}

func TestHTTP2ResumesAfterLossInsideFrame(t *testing.T) {
	w := newWire()
	h2Start(t, w, 1)
	frame := h2Last(1, "aaabbbccc")
	w.send("response", frame[:12])
	w.lose("response", frame[12:15])
	w.send("response", frame[15:])
	w.settle()
	w.want(t, "c1#1", `"aaaccc" lost=3 complete`)
}

func TestHTTP2ResumesAfterLossAtEndOfFrame(t *testing.T) {
	w := newWire()
	h2Start(t, w, 1)
	frame := h2Data(1, "aaabbb")
	w.send("response", frame[:12])
	w.lose("response", frame[12:])
	w.send("response", h2Last(1, "ccc"))
	w.settle()
	w.want(t, "c1#1", `"aaaccc" lost=3 complete`)
}

func TestHTTP2ResumesAfterLosingWholeFrames(t *testing.T) {
	w := newWire()
	h2Start(t, w, 1)
	w.send("response", h2Data(1, "aaa"))
	w.lose("response", h2Data(1, "bbb"))
	w.send("response", h2Last(1, "ccc"))
	h2Open(t, w, 3)
	w.send("response", h2Last(3, "next"))
	w.settle()
	w.want(t, "c1#1", `"aaaccc" lost=12 complete`)
	w.want(t, "c1#3", `"next" lost=0 complete`)
}

func TestHTTP2LossOnlyMarksStreamsStillReceiving(t *testing.T) {
	w := newWire()
	h2Start(t, w, 1, 3)
	w.send("response", h2Last(1, "done"), h2Data(3, "aaa"))
	w.lose("response", h2Data(3, "bbb"))
	w.send("response", h2Last(3, "ccc"))
	w.settle()
	w.want(t, "c1#1", `"done" lost=0 complete`)
	w.want(t, "c1#3", `"aaaccc" lost=12 complete`)
}

// HTTP/2 header compression depends on every earlier header, so a cut header
// block makes the rest of the connection unreadable.
func TestHTTP2LossInsideHeadersBreaksConnection(t *testing.T) {
	w := newWire()
	h2Start(t, w, 1)
	head := string(h2Frame(h2HeadersFrame, tfEndHeaders, 3, encodeH2(t, ":status", "200")))
	w.send("response", h2Data(1, "aaa"), head[:9])
	w.lose("response", head[9:])
	w.send("response", h2Last(1, "bbb"))
	w.settle()
	w.want(t, "c1#1", `"aaa" lost=1 lost`)
	if _, broken := w.gaps(); !broken {
		t.Fatal("the broken connection was not reported")
	}
	before := len(*w.events)
	w.send("response", h2Last(1, "more"))
	if len(*w.events) != before {
		t.Fatalf("a broken connection still produced events: %v", kinds((*w.events)[before:]))
	}
}

func TestHTTP2ImplausibleHeadersAfterLossBreakConnection(t *testing.T) {
	w := newWire()
	h2Start(t, w, 1)
	w.lose("request", string(h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 3, []byte{0x82})))
	w.send("request", string(h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 5, encodeH2(t, ":method", "POST", ":method", "POST"))))
	w.settle()
	if _, broken := w.gaps(); !broken {
		t.Fatal("headers decoded with a damaged table were trusted")
	}
}

func TestHTTP2RequestWithLostEndCompletesWithItsResponse(t *testing.T) {
	w := newWire()
	w.send("request", h2ClientPreface, string(h2Frame(h2HeadersFrame, tfEndHeaders, 1, encodeH2(t, ":method", "POST", ":scheme", "https", ":authority", "h", ":path", "/v1/messages"))), h2Data(1, "{"))
	w.lose("request", h2Last(1, "}"))
	w.send("request", string(h2Frame(0x6, 0, 0, make([]byte, 8))))
	w.settle()
	w.send("response", string(h2Frame(h2HeadersFrame, tfEndHeaders, 1, encodeH2(t, ":status", "200"))), h2Last(1, "ok"))
	if !hasKind(*w.events, EventRequestBodyComplete) {
		t.Fatalf("the request never completed: %v", kinds(*w.events))
	}
	w.want(t, "c1#1", `"ok" lost=10 complete`)
}

func TestConnectionJoinedMidwayIsPickedUpAtNextRequest(t *testing.T) {
	w := newWire()
	w.lose("request", "unseen earlier traffic")
	w.lose("response", "unseen earlier traffic")
	w.send("request", h1Req)
	head, body := h1Resp("hello")
	w.send("response", head, body)
	w.settle()
	w.want(t, "c1#1", `"hello" lost=0 complete`)
}

func TestPendingDataIsBounded(t *testing.T) {
	w := newWire()
	total := maxPendingBytes + 3<<20
	w.send("request", h1Req)
	w.send("response", fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", total+3))
	w.lose("response", "bbb")
	for range total >> 20 {
		w.now = w.now.Add(-10 * time.Millisecond) // the clock alone must not trigger it
		w.send("response", strings.Repeat("x", 1<<20))
	}
	text, _ := bodyText(*w.events, EventResponseBodyChunk)
	if len(text) != total {
		t.Fatalf("delivered %d bytes, want %d", len(text), total)
	}
}

// Whatever is lost, the parsers must not crash, must give decoders back, and
// must never deliver text under the wrong exchange.
func TestRandomLossNeverMixesExchanges(t *testing.T) {
	before := activeDecoders.Load()
	finished := 0
	for seed := range uint64(3000) {

		rng := rand.New(rand.NewPCG(seed, 1))
		w := newWire()
		send := func(dir, data string) {
			for len(data) > 0 {
				n := min(len(data), 1+rng.IntN(60))
				if rng.IntN(12) == 0 {
					w.lose(dir, data[:n])
				} else {
					w.send(dir, data[:n])
				}
				data = data[n:]
			}
		}
		h2 := seed%2 == 0
		if h2 {
			w.send("request", h2ClientPreface)
		}
		reqEnc, respEnc := hpackEncoder(t), hpackEncoder(t)
		for i := range 6 {
			tag := fmt.Sprintf("<%d>", i)
			body := strings.Repeat(tag, 1+rng.IntN(40))
			encoding := "identity"
			if rng.IntN(3) == 0 {
				encoding = "gzip"
				body = string(bytes.Join(encodeParts(t, "gzip", body), nil))
			}
			if h2 {
				id := uint32(2*i + 1)
				send("request", string(h2Frame(h2HeadersFrame, tfEndHeaders, id, reqEnc(":method", "POST", ":scheme", "https", ":authority", "h", ":path", "/"+tag)))+h2Last(id, "{}"))
				send("response", string(h2Frame(h2HeadersFrame, tfEndHeaders, id, respEnc(":status", "200", "content-encoding", encoding, "x-id", tag)))+h2Data(id, body[:len(body)/2])+h2Last(id, body[len(body)/2:]))
			} else {
				send("request", fmt.Sprintf("POST /%s HTTP/1.1\r\nHost: h\r\nContent-Length: 2\r\n\r\n{}", tag))
				framing := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
				if rng.IntN(2) == 0 {
					framing = "Transfer-Encoding: chunked\r\n\r\n" + h1Chunk(body[:len(body)/2]) + h1Chunk(body[len(body)/2:]) + "0\r\n\r\n"
				}
				send("response", fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Encoding: %s\r\n%s", encoding, framing))
			}
			w.now = w.now.Add(time.Duration(rng.IntN(3000)) * time.Millisecond)
		}
		w.settle()
		w.r.Close()

		path, damaged := map[string]string{}, map[string]bool{}
		text := map[string]string{}
		for _, ev := range *w.events {
			switch ev.Kind {
			case EventRequestHeaders:
				path[ev.ExchangeID] = strings.TrimPrefix(ev.Request.Path, "/")
			case EventDataLost:
				damaged[ev.ExchangeID] = true
			case EventResponseBodyChunk:
				text[ev.ExchangeID] += string(ev.Data)
			case EventResponseBodyComplete:
				finished++
			}
		}
		for id, got := range text {
			if tag := path[id]; tag != "" && !damaged[id] && !strings.HasPrefix(strings.Repeat(tag, 40), got) {
				t.Fatalf("seed %d: %s (%s) got %q", seed, id, tag, got)
			}
		}
	}
	if got := activeDecoders.Load(); got != before {
		t.Fatalf("%d decoders were never released", got-before)
	}
	t.Logf("%d of %d exchanges finished", finished, 3000*6)
}

// hpackEncoder keeps its table between calls, like a real connection.
func hpackEncoder(t *testing.T) func(kv ...string) []byte {
	var buf bytes.Buffer
	enc := hpack.NewEncoder(&buf)
	return func(kv ...string) []byte {
		buf.Reset()
		for i := 0; i < len(kv); i += 2 {
			if err := enc.WriteField(hpack.HeaderField{Name: kv[i], Value: kv[i+1]}); err != nil {
				t.Fatal(err)
			}
		}
		return bytes.Clone(buf.Bytes())
	}
}

func TestHTTP2BodyAfterLostHeadersCutByAnotherLoss(t *testing.T) {
	w := newWire()
	w.send("request", h2ClientPreface, string(h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 1, encodeH2(t, ":method", "POST", ":path", "/"))))
	w.lose("response", string(h2Frame(h2HeadersFrame, tfEndHeaders, 1, encodeH2(t, ":status", "200"))))
	frame := h2Data(1, "aaabbbccc")
	w.send("response", frame[:12])
	w.lose("response", frame[12:15])
	w.send("response", frame[15:])
	w.settle()
	if _, broken := w.gaps(); !broken {
		t.Fatalf("events: %v", kinds(*w.events))
	}
}
