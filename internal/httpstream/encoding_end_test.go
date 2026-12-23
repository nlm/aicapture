package httpstream

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"math/rand/v2"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// The end of a body must be there once all of it was sent, not when the
// decoder is sure that nothing follows.
func TestCompressedBodyIsCompleteAtItsEnd(t *testing.T) {
	words := []string{"lighthouse ", "keeper ", "storm ", "\n", "lamp ", "sea "}
	random := rand.New(rand.NewPCG(1, 2))
	text := func(size int) []byte {
		var b bytes.Buffer
		for b.Len() < size {
			b.WriteString(words[random.IntN(len(words))])
		}
		return b.Bytes()[:size]
	}
	for encoding, open := range map[string]func(io.Writer) io.WriteCloser{
		"gzip":    func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) },
		"deflate": func(w io.Writer) io.WriteCloser { return zlib.NewWriter(w) },
		"br":      func(w io.Writer) io.WriteCloser { return brotli.NewWriter(w) },
		"zstd": func(w io.Writer) io.WriteCloser {
			zw, err := zstd.NewWriter(w)
			if err != nil {
				t.Fatal(err)
			}
			return zw
		},
	} {
		for _, size := range []int{0, 5, 3000, 32 << 10, 100_000, 300_000} {
			for _, piece := range []int{1 << 30, 16384, 7} {
				body := text(size)
				parts := [][]byte{body}
				if encoding == "gzip" || encoding == "zstd" { // these can be put one after the other
					parts = [][]byte{body[:size/3], body[size/3:]}
				}
				var wire bytes.Buffer
				for _, part := range parts {
					w := open(&wire)
					w.Write(part)
					if err := w.Close(); err != nil {
						t.Fatal(err)
					}
				}
				d, err := newBodyDecoder(encoding)
				if err != nil {
					t.Fatal(err)
				}
				var got []byte
				for wire.Len() > 0 {
					out, err := d.feed(wire.Next(piece))
					if err != nil {
						t.Fatalf("%s, %d bytes in pieces of %d: %v", encoding, size, piece, err)
					}
					got = append(got, out...)
				}
				d.close()
				if !bytes.Equal(got, body) {
					t.Errorf("%s in pieces of %d: got %d of %d bytes", encoding, piece, len(got), size)
				}
			}
		}
	}
}
