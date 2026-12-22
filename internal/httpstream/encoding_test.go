package httpstream

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

type flushWriter interface {
	io.WriteCloser
	Flush() error
}

func newEncoder(t *testing.T, encoding string, w io.Writer) flushWriter {
	t.Helper()
	switch encoding {
	case "gzip":
		return gzip.NewWriter(w)
	case "deflate":
		return zlib.NewWriter(w)
	case "br":
		return brotli.NewWriter(w)
	case "zstd":
		enc, err := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1))
		if err != nil {
			t.Fatal(err)
		}
		return enc
	}
	t.Fatalf("no encoder for %q", encoding)
	return nil
}

// encodeParts compresses the parts as one stream, flushing after each, the way
// a server streams events. It returns the compressed bytes of each part.
func encodeParts(t *testing.T, encoding string, parts ...string) [][]byte {
	t.Helper()
	var buf bytes.Buffer
	enc := newEncoder(t, encoding, &buf)
	var out [][]byte
	for _, p := range parts {
		if _, err := io.WriteString(enc, p); err != nil {
			t.Fatal(err)
		}
		if err := enc.Flush(); err != nil {
			t.Fatal(err)
		}
		out = append(out, bytes.Clone(buf.Bytes()))
		buf.Reset()
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return append(out, bytes.Clone(buf.Bytes()))
}

func bodyText(events []Event, kind EventKind) (text string, wire int) {
	for _, ev := range events {
		if ev.Kind == kind {
			text += string(ev.Data)
			wire += ev.WireSize()
		}
	}
	return text, wire
}

var encodings = []string{"gzip", "deflate", "br", "zstd"}

// Each event must come out as soon as its bytes arrive, or TTFT and token
// timing would be wrong for compressed streams.
func TestCompressedSSEIsDecodedAsItArrives(t *testing.T) {
	events := []string{"data: one\n\n", "data: two\n\n", "data: three\n\n"}
	for _, encoding := range encodings {
		t.Run("http1 "+encoding, func(t *testing.T) {
			got, sink := collectEvents()
			c := newHTTP1Conn("c1", sink)
			t0 := time.Unix(5000, 0)
			c.feed("request", []byte("POST /v1/messages HTTP/1.1\r\nHost: h\r\n\r\n"), t0, 1, "p")
			c.feed("response", fmt.Appendf(nil, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Encoding: %s\r\nTransfer-Encoding: chunked\r\n\r\n", encoding), t0, 1, "p")
			for i, part := range encodeParts(t, encoding, events...) {
				if len(part) > 0 {
					c.feed("response", fmt.Appendf(nil, "%x\r\n%s\r\n", len(part), part), t0.Add(time.Duration(i+1)*time.Second), 1, "p")
				}
			}
			c.feed("response", []byte("0\r\n\r\n"), t0.Add(9*time.Second), 1, "p")
			checkTimedSSE(t, *got, t0)
		})
		t.Run("http2 "+encoding, func(t *testing.T) {
			got, sink := collectEvents()
			c := newHTTP2Conn("c1", sink)
			t0 := time.Unix(5000, 0)
			c.feed("request", h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 1, encodeH2(t, ":method", "POST", ":path", "/v1/messages")), t0, 1, "p")
			c.feed("response", h2Frame(h2HeadersFrame, tfEndHeaders, 1, encodeH2(t, ":status", "200", "content-type", "text/event-stream", "content-encoding", encoding)), t0, 1, "p")
			for i, part := range encodeParts(t, encoding, events...) {
				c.feed("response", h2Frame(h2DataFrame, 0, 1, part), t0.Add(time.Duration(i+1)*time.Second), 1, "p")
			}
			c.feed("response", h2Frame(h2DataFrame, tfEndStream, 1, nil), t0.Add(9*time.Second), 1, "p")
			checkTimedSSE(t, *got, t0)
		})
	}
}

func checkTimedSSE(t *testing.T, events []Event, t0 time.Time) {
	t.Helper()
	var got []string
	for _, ev := range events {
		switch ev.Kind {
		case EventSSE:
			got = append(got, fmt.Sprintf("%s@%d", ev.SSE.Data, int(ev.Time.Sub(t0).Seconds())))
		case EventError, EventDecodeError:
			t.Fatalf("unexpected error: %v", ev.Err)
		}
	}
	if want := "one@1 two@2 three@3"; strings.Join(got, " ") != want {
		t.Fatalf("SSE events = %v, want %s", got, want)
	}
	if !hasKind(events, EventResponseBodyComplete) {
		t.Fatal("response never completed")
	}
}

func TestCompressedBodyKeepsWireSize(t *testing.T) {
	body := strings.Repeat("hello ", 500)
	wire := bytes.Join(encodeParts(t, "gzip", body), nil)
	got, sink := collectEvents()
	c := newHTTP1Conn("c1", sink)
	t0 := time.Unix(5000, 0)
	c.feed("request", fmt.Appendf(nil, "POST /v1/messages HTTP/1.1\r\nHost: h\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n%s", len(wire), wire), t0, 1, "p")
	c.feed("response", fmt.Appendf(nil, "HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n%s", len(wire), wire), t0, 1, "p")
	for _, kind := range []EventKind{EventRequestBodyChunk, EventResponseBodyChunk} {
		if text, size := bodyText(*got, kind); text != body || size != len(wire) {
			t.Fatalf("kind %v: %d bytes decoded, wire size %d, want %d and %d", kind, len(text), size, len(body), len(wire))
		}
	}
}

func TestUndecodableBodyStillCompletes(t *testing.T) {
	for name, tc := range map[string]struct{ encoding, body string }{
		"unknown encoding": {"snappy", "whatever"},
		"corrupt gzip":     {"gzip", "this is not gzip data"},
	} {
		t.Run(name, func(t *testing.T) {
			got, sink := collectEvents()
			c := newHTTP1Conn("c1", sink)
			t0 := time.Unix(5000, 0)
			c.feed("request", []byte("POST /v1/messages HTTP/1.1\r\nHost: h\r\n\r\n"), t0, 1, "p")
			c.feed("response", fmt.Appendf(nil, "HTTP/1.1 200 OK\r\nContent-Encoding: %s\r\nContent-Length: %d\r\n\r\n%s", tc.encoding, len(tc.body), tc.body), t0, 1, "p")
			failures := 0
			for _, ev := range *got {
				if ev.Kind == EventError {
					t.Fatalf("reported as a transport error: %v", ev.Err)
				}
				if ev.Kind == EventDecodeError {
					failures++
				}
			}
			text, size := bodyText(*got, EventResponseBodyChunk)
			if failures != 1 || text != "" || size != len(tc.body) || !hasKind(*got, EventResponseBodyComplete) {
				t.Fatalf("failures=%d text=%q size=%d events=%v", failures, text, size, kinds(*got))
			}
		})
	}
}

func TestBodyDecoderStopsAtSizeLimit(t *testing.T) {
	bomb := bytes.Join(encodeParts(t, "gzip", strings.Repeat("a", 1<<20)), nil)
	d, err := newBodyDecoder("gzip")
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	d.limit = 1000
	if out, err := d.feed(bomb); !errors.Is(err, errDecodedTooLarge) || len(out) > 1000 {
		t.Fatalf("got %d bytes, err %v", len(out), err)
	}
}

func TestDecoderLimitsOutputPerPiece(t *testing.T) {
	bomb := bytes.Join(encodeParts(t, "gzip", strings.Repeat("a", maxDecodedPiece+1)), nil)
	d, err := newBodyDecoder("gzip")
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	if out, err := d.feed(bomb); !errors.Is(err, errDecodedTooLarge) || len(out) > maxDecodedPiece {
		t.Fatalf("got %d bytes, err %v", len(out), err)
	}
}

func TestActiveDecodersAreLimitedAndReleased(t *testing.T) {
	before := activeDecoders.Load()
	var open []*bodyDecoder
	for {
		d, err := newBodyDecoder("gzip")
		if err != nil {
			break
		}
		open = append(open, d)
		if len(open) > maxActiveDecoders {
			t.Fatal("no limit on active decoders")
		}
	}
	for _, d := range open {
		d.close()
		d.close() // closing twice must not free a second slot
	}
	if got := activeDecoders.Load(); got != before {
		t.Fatalf("active decoders = %d, want %d", got, before)
	}
}

func TestDecodersAreReleasedWhenConnectionsEnd(t *testing.T) {
	before := activeDecoders.Load()
	t0 := time.Unix(5000, 0)
	_, sink := collectEvents()
	h1 := newHTTP1Conn("c1", sink)
	h1.feed("request", []byte("POST / HTTP/1.1\r\nHost: h\r\nContent-Encoding: gzip\r\nContent-Length: 9\r\n\r\n\x1f"), t0, 1, "p")
	h2 := newHTTP2Conn("c2", sink)
	h2.feed("request", h2Frame(h2HeadersFrame, tfEndHeaders, 1, encodeH2(t, ":method", "POST", ":path", "/", "content-encoding", "zstd")), t0, 1, "p")
	h2.feed("request", h2Frame(h2DataFrame, 0, 1, []byte{0x28}), t0, 1, "p")
	if got := activeDecoders.Load(); got != before+2 {
		t.Fatalf("active decoders = %d, want %d", got, before+2)
	}
	h1.close(t0)
	h2.close(t0)
	if got := activeDecoders.Load(); got != before {
		t.Fatalf("active decoders after close = %d, want %d", got, before)
	}
}

// Inference calls are always POST. Capture is host-wide, so decoding every
// page and download would only cost memory.
func TestOnlyPOSTBodiesAreDecoded(t *testing.T) {
	before := activeDecoders.Load()
	t0 := time.Unix(5000, 0)
	got, sink := collectEvents()
	h1 := newHTTP1Conn("c1", sink)
	h1.feed("request", []byte("GET / HTTP/1.1\r\nHost: h\r\n\r\n"), t0, 1, "p")
	h1.feed("response", []byte("HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: 9\r\n\r\nabc"), t0, 1, "p")
	h2 := newHTTP2Conn("c2", sink)
	h2.feed("request", h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 1, encodeH2(t, ":method", "GET", ":path", "/")), t0, 1, "p")
	h2.feed("response", h2Frame(h2HeadersFrame, tfEndHeaders, 1, encodeH2(t, ":status", "200", "content-encoding", "br")), t0, 1, "p")
	if activeDecoders.Load() != before || hasKind(*got, EventDecodeError) {
		t.Fatalf("a GET response was decoded: %v", kinds(*got))
	}
}

func h2Post(t *testing.T, id uint32, flags byte) []byte {
	return h2Frame(h2HeadersFrame, tfEndHeaders|flags, id, encodeH2(t, ":method", "POST", ":path", "/", "content-encoding", "gzip"))
}

func TestHTTP2ReleasesDecodersHoweverTheStreamEnds(t *testing.T) {
	t0 := time.Unix(5000, 0)
	body := encodeParts(t, "gzip", "abc")[0]
	response := h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 1, encodeH2(t, ":status", "200"))
	for name, run := range map[string]func(c *http2Conn){
		"request trailers": func(c *http2Conn) {
			c.feed("request", h2Post(t, 1, 0), t0, 1, "p")
			c.feed("request", h2Frame(h2DataFrame, 0, 1, body), t0, 1, "p")
			c.feed("request", h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, 1, encodeH2(t, "x", "y")), t0, 1, "p")
		},
		"response seen before the request": func(c *http2Conn) {
			c.feed("response", response, t0, 1, "p")
			c.feed("request", h2Post(t, 1, 0), t0, 1, "p")
			c.feed("request", h2Frame(h2DataFrame, 0, 1, body), t0, 1, "p")
		},
		"broken connection": func(c *http2Conn) {
			c.feed("request", h2Post(t, 1, 0), t0, 1, "p")
			c.feed("request", h2Frame(h2DataFrame, 0, 1, body), t0, 1, "p")
			c.breakConn("response", 0, t0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			before := activeDecoders.Load()
			_, sink := collectEvents()
			run(newHTTP2Conn("c", sink))
			if got := activeDecoders.Load(); got != before {
				t.Fatalf("%d decoders still held", got-before)
			}
		})
	}
}

func TestHeadersAloneDoNotTakeADecoder(t *testing.T) {
	before := activeDecoders.Load()
	_, sink := collectEvents()
	c := newHTTP2Conn("c", sink)
	defer c.close(time.Unix(5000, 0))
	c.feed("request", h2Post(t, 1, 0), time.Unix(5000, 0), 1, "p")
	if got := activeDecoders.Load(); got != before {
		t.Fatalf("active decoders = %d, want %d", got, before)
	}
}
