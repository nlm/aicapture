package httpstream

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	wsUpgrade  = "GET /v1/responses HTTP/1.1\r\nHost: h\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"
	wsAccepted = "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n%s\r\n"
	wsCreate   = `{"type":"response.create","model":"m","input":[]}`
	wsDelta    = `{"type":"response.output_text.delta","delta":"hi"}`
	wsDone     = `{"type":"response.completed","response":{}}`
)

func wsFrame(first byte, masked bool, payload string) string {
	out := []byte{first}
	var maskBit byte
	if masked {
		maskBit = 0x80
	}
	switch n := len(payload); {
	case n < 126:
		out = append(out, maskBit|byte(n))
	case n < 1<<16:
		out = binary.BigEndian.AppendUint16(append(out, maskBit|126), uint16(n))
	default:
		out = binary.BigEndian.AppendUint64(append(out, maskBit|127), uint64(n))
	}
	body := []byte(payload)
	if masked {
		mask := []byte{1, 2, 3, 4}
		out = append(out, mask...)
		for i := range body {
			body[i] ^= mask[i%4]
		}
	}
	return string(append(out, body...))
}

func toServer(s string) string { return wsFrame(0x81, true, s) }
func toClient(s string) string { return wsFrame(0x81, false, s) }

func wsOpen(w *wire, extension string) {
	w.send("request", wsUpgrade)
	w.send("response", fmt.Sprintf(wsAccepted, extension))
}

// turns lists what each POST exchange looked like.
func (w *wire) turns() string {
	text := map[string]string{}
	var order []string
	for _, ev := range *w.events {
		switch ev.Kind {
		case EventRequestHeaders:
			if ev.Request.Method == "POST" {
				order = append(order, ev.ExchangeID)
				text[ev.ExchangeID] = ev.Request.Path
			}
		case EventRequestBodyComplete:
			text[ev.ExchangeID] += " sent"
		case EventResponseHeaders:
			text[ev.ExchangeID] += fmt.Sprintf(" %d", ev.Response.Status)
		case EventSSE:
			text[ev.ExchangeID] += " event"
		case EventResponseBodyComplete:
			text[ev.ExchangeID] += " complete"
		case EventDataLost:
			text[ev.ExchangeID] += " loss"
		case EventError:
			text[ev.ExchangeID] += " error"
		}
	}
	var out []string
	for _, id := range order {
		out = append(out, text[id])
	}
	return strings.Join(out, "; ")
}

func (w *wire) wantTurns(t *testing.T, want string) {
	t.Helper()
	if got := w.turns(); got != want {
		t.Fatalf("turns = %q\nwant    %q", got, want)
	}
}

const wsTurn = "/v1/responses sent 200 event event complete"

func TestWebSocketTurnsAreSeparateExchanges(t *testing.T) {
	w := newWire()
	wsOpen(w, "")
	for range 2 {
		w.send("request", toServer(wsCreate))
		w.send("response", toClient(wsDelta), wsFrame(0x89, false, "ping"), toClient(wsDone))
	}
	w.wantTurns(t, wsTurn+"; "+wsTurn)
	if got := w.sse(); got != strings.Repeat(wsDelta+" "+wsDone+" ", 2)[:2*(len(wsDelta)+len(wsDone)+2)-1] {
		t.Fatalf("events = %s", got)
	}
}

func TestWebSocketFramesSplitAnywhere(t *testing.T) {
	w := newWire()
	wsOpen(w, "")
	big := strings.Replace(wsCreate, "[]", `"`+strings.Repeat("x", 70000)+`"`, 1)
	request := wsFrame(0x01, true, big[:300]) + wsFrame(0x00, true, big[300:1000]) + wsFrame(0x80, true, big[1000:])
	for i := 0; i < len(request); i += 997 {
		w.send("request", request[i:min(i+997, len(request))])
	}
	for _, b := range []byte(toClient(wsDelta) + toClient(wsDone)) {
		w.send("response", string([]byte{b}))
	}
	w.wantTurns(t, wsTurn)
	if body, _ := bodyText(*w.events, EventRequestBodyChunk); body != big {
		t.Fatalf("request body has %d bytes, want %d", len(body), len(big))
	}
}

func TestWebSocketFirstMessageCanFollowTheHandshakeDirectly(t *testing.T) {
	w := newWire()
	w.send("request", wsUpgrade)
	w.send("response", fmt.Sprintf(wsAccepted, "")+toClient(`{"type":"session.created"}`))
	w.send("request", toServer(wsCreate))
	w.send("response", toClient(wsDelta)+toClient(wsDone))
	w.wantTurns(t, wsTurn)
}

// deflater compresses messages with a shared history, as permessage-deflate
// does by default.
func deflater(t *testing.T) func(string) string {
	var buf bytes.Buffer
	fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	return func(s string) string {
		buf.Reset()
		fw.Write([]byte(s))
		fw.Flush()
		return strings.TrimSuffix(buf.String(), "\x00\x00\xff\xff")
	}
}

func TestWebSocketCompression(t *testing.T) {
	before := activeWebSocketDecoders.Load()
	w := newWire()
	wsOpen(w, "Sec-WebSocket-Extensions: permessage-deflate\r\n")
	up, down := deflater(t), deflater(t)
	for range 3 {
		w.send("request", wsFrame(0xc1, true, up(wsCreate)))
		w.send("response", wsFrame(0xc1, false, down(wsDelta)), toClient(wsDone))
	}
	w.wantTurns(t, wsTurn+"; "+wsTurn+"; "+wsTurn)
	w.r.Close()
	if got := activeWebSocketDecoders.Load(); got != before {
		t.Fatalf("%d decoders still held", got-before)
	}
}

func TestWebSocketErrorEventGivesTheStatus(t *testing.T) {
	w := newWire()
	wsOpen(w, "")
	w.send("request", toServer(wsCreate))
	w.send("response", toClient(`{"type":"error","status":429,"error":{"message":"slow down"}}`))
	w.wantTurns(t, "/v1/responses sent 429 event complete")
}

func TestWebSocketIgnoresWhatIsNotAnAnswer(t *testing.T) {
	w := newWire()
	wsOpen(w, "")
	w.send("request", toServer(`{"type":"response.create","model":"m","generate":false}`))
	w.send("response", toClient(wsDone))
	w.send("request", toServer(`{"type":"other"}`), toServer("not json"))
	w.wantTurns(t, "")
	w.send("request", toServer(wsCreate))
	w.send("response", toClient(wsDelta), toClient(wsDone))
	w.wantTurns(t, wsTurn)
}

func TestWebSocketClosedMidTurn(t *testing.T) {
	w := newWire()
	wsOpen(w, "")
	w.send("request", toServer(wsCreate))
	w.send("response", toClient(wsDelta))
	w.r.Feed(endRec("c1", "response", w.now))
	w.wantTurns(t, "/v1/responses sent 200 event error")
}

func TestWebSocketLossInsideMessageDropsOnlyThatMessage(t *testing.T) {
	w := newWire()
	wsOpen(w, "")
	w.send("request", toServer(wsCreate))
	frame := toClient(wsDelta)
	w.send("response", frame[:10])
	w.lose("response", frame[10:20])
	w.send("response", frame[20:], toClient(wsDelta), toClient(wsDone))
	w.settle()
	w.wantTurns(t, "/v1/responses sent loss 200 event event complete")
}

func TestWebSocketLossOfFrameBoundaryBreaksConnection(t *testing.T) {
	w := newWire()
	wsOpen(w, "")
	w.send("request", toServer(wsCreate))
	w.send("response", toClient(wsDelta))
	w.lose("response", toClient(wsDelta))
	w.send("response", toClient(wsDone))
	w.settle()
	w.wantTurns(t, "/v1/responses sent 200 event loss error")
	if _, broken := w.gaps(); !broken {
		t.Fatal("the broken connection was not reported")
	}
}

// A user who stops to think must not lose sight of the connection.
func TestIdleConnectionsStayReadable(t *testing.T) {
	const pause = 10 * time.Minute
	idle := func(w *wire) {
		for range 5 {
			w.now = w.now.Add(pause / 5)
			w.r.Sweep(w.now, 2*time.Minute)
		}
	}
	t.Run("websocket", func(t *testing.T) {
		w := newWire()
		wsOpen(w, "")
		for range 2 {
			w.send("request", toServer(wsCreate))
			w.send("response", toClient(wsDelta), toClient(wsDone))
			idle(w)
		}
		w.wantTurns(t, wsTurn+"; "+wsTurn)
	})
	t.Run("http2", func(t *testing.T) {
		w := newWire()
		h2Start(t, w, 1)
		w.send("response", h2Last(1, "one"))
		idle(w)
		h2Open(t, w, 3)
		w.send("response", h2Last(3, "two"))
		w.want(t, "c1#3", `"two" lost=0 complete`)
		h2 := w.r.conns["c1"].parser.(*http2Conn)
		if len(h2.streams) != 1 {
			t.Fatalf("%d streams kept, want only the latest", len(h2.streams))
		}
	})
	t.Run("forgotten in the end", func(t *testing.T) {
		w := newWire()
		wsOpen(w, "")
		w.now = w.now.Add(connRetention + time.Minute)
		w.r.Sweep(w.now, 2*time.Minute)
		if len(w.r.conns) != 0 {
			t.Fatal("connection kept forever")
		}
	})
}

func TestIdleWebSocketsLeaveDecodersForOthers(t *testing.T) {
	bodies, sockets := activeDecoders.Load(), activeWebSocketDecoders.Load()
	const n = maxActiveDecoders + 10
	wires := make([]*wire, n)
	for i := range wires {
		w := newWire()
		wires[i] = w
		wsOpen(w, "Sec-WebSocket-Extensions: permessage-deflate\r\n")
	}
	if got := activeWebSocketDecoders.Load(); got != sockets {
		t.Fatalf("%d decoders before any message", got-sockets)
	}
	for _, w := range wires {
		w.send("request", wsFrame(0xc1, true, deflater(t)(wsCreate)))
		w.send("response", toClient(wsDelta)+toClient(wsDone))
		w.wantTurns(t, wsTurn)
	}
	if got := activeDecoders.Load(); got != bodies {
		t.Fatalf("WebSockets took %d decoders from bodies", got-bodies)
	}
	if got := activeWebSocketDecoders.Load(); got != sockets+n {
		t.Fatalf("%d decoders for %d compressed directions", got-sockets, n)
	}
	for _, w := range wires {
		w.r.Close()
	}
	if got := activeWebSocketDecoders.Load(); got != sockets {
		t.Fatalf("%d decoders left", got-sockets)
	}
}

func TestOtherWebSocketsAreIgnored(t *testing.T) {
	w := newWire()
	w.send("request", strings.Replace(wsUpgrade, "/v1/responses", "/chat", 1))
	w.send("response", fmt.Sprintf(wsAccepted, ""))
	w.send("request", toServer(wsCreate))
	w.send("response", "not even a frame")
	w.wantTurns(t, "")
	if n, _ := w.gaps(); n != 0 {
		t.Fatalf("%d gaps", n)
	}
}

func TestUpgradeReleasesRequestsSentEarly(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte(`{"model":"m"}`))
	zw.Flush()
	post := fmt.Sprintf("POST /v1/responses HTTP/1.1\r\nHost: h\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n%s", gz.Len()+1, gz.String())
	for _, path := range []string{"/v1/responses", "/chat"} {
		// The answer can be captured before the request that it is for.
		before := activeDecoders.Load()
		w := newWire()
		w.send("request", "GET / HTTP/1.1\r\nHost: h\r\n\r\n")
		w.send("response", "HTTP/1.1 204 No Content\r\n\r\n", fmt.Sprintf(wsAccepted, ""))
		w.send("request", strings.Replace(wsUpgrade, "/v1/responses", path, 1)+post)
		w.send("request", post)
		w.r.Close()
		if got := activeDecoders.Load(); got != before {
			t.Errorf("%s: %d decoders kept when the answer came first", path, got-before)
		}
		if got := w.turns(); strings.Contains(got, "sent") {
			t.Errorf("%s: requests after the switch: %s", path, got)
		}
		before = activeDecoders.Load()
		w = newWire()
		w.send("request", strings.Replace(wsUpgrade, "/v1/responses", path, 1)+post)
		if got := activeDecoders.Load(); got != before+1 {
			t.Fatalf("%s: %d decoders open, want 1", path, got-before)
		}
		w.send("response", fmt.Sprintf(wsAccepted, ""))
		if got := activeDecoders.Load(); got != before {
			t.Errorf("%s: %d decoders kept after the upgrade", path, got-before)
		}
		w.r.Close()
	}
}
