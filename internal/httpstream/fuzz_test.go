package httpstream

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"golang.org/x/net/http2/hpack"

	"github.com/nlm/aicapture/internal/ecapture"
)

// fuzzPiece encodes a piece for FuzzReassembler: direction, how many bytes
// are lost before it, and its data.
func fuzzPiece(response bool, lost byte, data []byte) []byte {
	out := []byte{0, lost, 0, 0}
	if response {
		out[0] = 1
	}
	binary.BigEndian.PutUint16(out[2:], uint16(len(data)))
	return append(out, data...)
}

func fuzzHeaders(kv ...string) []byte {
	var buf bytes.Buffer
	enc := hpack.NewEncoder(&buf)
	for i := 0; i < len(kv); i += 2 {
		enc.WriteField(hpack.HeaderField{Name: kv[i], Value: kv[i+1]})
	}
	return buf.Bytes()
}

// FuzzReassembler feeds a connection with anything, holes included. Whatever
// happens, every exchange has to end, and nothing may be left behind.
func FuzzReassembler(f *testing.F) {
	const get = "POST /v1/messages HTTP/1.1\r\nHost: h\r\n"
	f.Add(bytes.Join([][]byte{
		fuzzPiece(false, 0, []byte(get+"Content-Length: 2\r\n\r\n{}")),
		fuzzPiece(true, 0, []byte("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\nb\r\ndata: {}\n\n\n\r\n0\r\n\r\n")),
	}, nil))
	f.Add(bytes.Join([][]byte{
		fuzzPiece(false, 0, []byte(get+"Content-Encoding: gzip\r\nContent-Length: 90\r\n\r\n\x1f\x8b\x08")),
		fuzzPiece(false, 9, []byte("rest")),
	}, nil))
	f.Add(bytes.Join([][]byte{
		fuzzPiece(false, 0, []byte("GET /v1/responses HTTP/1.1\r\nHost: h\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")),
		fuzzPiece(true, 0, []byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Extensions: permessage-deflate\r\n\r\n")),
		fuzzPiece(false, 0, []byte("\x81\x82\x01\x02\x03\x04zz")),
		fuzzPiece(true, 0, []byte("\x81\x02{}\xc1\x02\x00\x00")),
	}, nil))
	f.Add(bytes.Join([][]byte{
		fuzzPiece(false, 0, append([]byte(h2ClientPreface), h2Frame(0x4, 0, 0, nil)...)),
		fuzzPiece(false, 0, h2Frame(h2HeadersFrame, tfEndHeaders, 1, fuzzHeaders(":method", "POST", ":path", "/v1/messages", "content-encoding", "br"))),
		fuzzPiece(false, 0, h2Frame(h2DataFrame, tfEndStream, 1, []byte("\x0b\x00\x80{}\x03"))),
		fuzzPiece(true, 0, h2Frame(h2HeadersFrame, tfEndHeaders, 1, fuzzHeaders(":status", "200", "content-type", "text/event-stream"))),
		fuzzPiece(true, 3, h2Frame(h2DataFrame, tfEndStream, 1, []byte("data: {}\n\n"))),
	}, nil))
	f.Fuzz(func(t *testing.T, in []byte) {
		before := activeDecoders.Load()
		open := map[string]bool{}
		r := NewReassembler(func(ev Event) {
			switch ev.Kind {
			case EventRequestHeaders:
				open[ev.ExchangeID] = true
			case EventResponseBodyComplete, EventError:
				delete(open, ev.ExchangeID)
			}
		})
		at := time.Unix(6000, 0)
		var offset [2]uint64
		for len(in) >= 4 {
			dir := in[0] & 1
			offset[dir] += uint64(in[1])
			data := in[4:min(len(in), 4+int(binary.BigEndian.Uint16(in[2:])))]
			in = in[4+len(data):]
			at = at.Add(3 * time.Second) // holes are given up at once
			r.Feed(ecapture.Record{Kind: "stream_chunk", ConnectionID: "c", Time: at, Direction: directions[dir], Offset: offset[dir], Data: data, Length: uint32(len(data))})
			offset[dir] += uint64(len(data))
		}
		r.Close()
		if len(open) > 0 {
			t.Errorf("exchanges never ended: %v", open)
		}
		if got := activeDecoders.Load(); got != before {
			t.Errorf("%d decoders left open", got-before)
		}
	})
}

// FuzzSSE checks that it makes no difference how a stream is cut into pieces.
func FuzzSSE(f *testing.F) {
	f.Add([]byte("event: a\r\nid: 1\r\ndata: x\r\ndata: y\r\n\r\n:ping\n\ndata\n\n"), uint(3))
	f.Fuzz(func(t *testing.T, in []byte, cut uint) {
		whole := NewSSEParser().Feed(in)
		at := int(cut % uint(len(in)+1))
		p := NewSSEParser()
		parts := append(p.Feed(in[:at]), p.Feed(in[at:])...)
		if got, want := fmt.Sprintf("%q", parts), fmt.Sprintf("%q", whole); got != want {
			t.Fatalf("cut at %d: %s, want %s", at, got, want)
		}
	})
}
