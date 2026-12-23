package httpstream

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2/hpack"
)

// h2Client is the sending side of a connection. Its header table persists.
type h2Client struct {
	t   *testing.T
	buf bytes.Buffer
	enc *hpack.Encoder
	c   *http2Conn
	id  uint32
}

func newH2Client(t *testing.T, sink Sink) *h2Client {
	h := &h2Client{t: t, c: newHTTP2Conn("c1", sink)}
	h.enc = hpack.NewEncoder(&h.buf)
	return h
}

func (h *h2Client) block(kv ...string) []byte {
	h.t.Helper()
	h.buf.Reset()
	for i := 0; i < len(kv); i += 2 {
		if err := h.enc.WriteField(hpack.HeaderField{Name: kv[i], Value: kv[i+1]}); err != nil {
			h.t.Fatal(err)
		}
	}
	return bytes.Clone(h.buf.Bytes())
}

func (h *h2Client) request(path string, more ...string) {
	h.t.Helper()
	h.id += 2
	kv := append([]string{":method", "POST", ":scheme", "https", ":path", path, ":authority", "api.example.com"}, more...)
	h.c.feed("request", h2Frame(h2HeadersFrame, tfEndHeaders|tfEndStream, h.id-1, h.block(kv...)), time.Unix(6000, 0), 1, "p")
}

func requestPaths(events []Event) string {
	var paths []string
	for _, ev := range events {
		if ev.Kind == EventRequestHeaders {
			paths = append(paths, ev.Request.Path)
		}
	}
	return strings.Join(paths, " ")
}

func TestHTTP2HeaderTableCanGrowAndShrink(t *testing.T) {
	events, sink := collectEvents()
	h := newH2Client(t, sink)
	h.request("/first")
	h.enc.SetMaxDynamicTableSizeLimit(64 << 10)
	h.enc.SetMaxDynamicTableSize(64 << 10)
	big := strings.Repeat("x", 6000) // only fits a table larger than the default
	h.request("/second", "x-big", big)
	h.request("/third", "x-big", big)
	h.enc.SetMaxDynamicTableSize(100)
	h.request("/fourth", "x-big", big)
	h.request("/fifth")
	if got, want := requestPaths(*events), "/first /second /third /fourth /fifth"; got != want {
		t.Fatalf("paths = %q, want %q", got, want)
	}
	for _, ev := range *events {
		if ev.Err != nil {
			t.Fatalf("error: %v", ev.Err)
		}
	}
}

// Every header block changes the table that later ones refer to, so nothing
// after a lost one can be trusted.
func TestHTTP2UnreadableHeadersEndTheConnection(t *testing.T) {
	for name, bad := range map[string][]byte{
		"bad block":       h2Frame(h2HeadersFrame, tfEndHeaders, 3, []byte{0x80}),
		"bad padding":     h2Frame(h2HeadersFrame, tfEndHeaders|tfPadded, 3, []byte{200, 1}),
		"no continuation": append(h2Frame(h2HeadersFrame, 0, 3, []byte{0x82}), h2Frame(h2DataFrame, 0, 3, nil)...),
	} {
		t.Run(name, func(t *testing.T) {
			events, sink := collectEvents()
			h := newH2Client(t, sink)
			h.request("/first", "x-one", "1")
			h.c.feed("request", bad, time.Unix(6001, 0), 1, "p")
			h.id += 2
			h.request("/later", "x-one", "1")
			if got := requestPaths(*events); got != "/first" {
				t.Fatalf("paths = %q, want only the first", got)
			}
			gaps := 0
			for _, ev := range *events {
				if ev.Kind == EventGap && ev.Err != nil {
					gaps++
				}
			}
			if gaps != 1 {
				t.Fatalf("connection reported unreadable %d times, want once", gaps)
			}
			if last := (*events)[len(*events)-1]; !errors.Is(last.Err, ErrDataLost) {
				t.Fatalf("last event: %+v", last)
			}
		})
	}
}
