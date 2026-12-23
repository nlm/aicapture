package httpstream

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"iter"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

const (
	maxDecodedBody  = 64 << 20
	maxDecodedPiece = 8 << 20
	// maxZstdWindow is the most that HTTP allows (RFC 9659).
	maxZstdWindow     = 8 << 20
	maxActiveDecoders = 64
	decodeBufferSize  = 32 << 10
)

// activeDecoders counts the open decoders of the whole process, since each one
// can hold a window of several megabytes.
var activeDecoders atomic.Int64

// activeWebSocketDecoders is counted apart, because WebSockets keep theirs
// while they are idle.
var activeWebSocketDecoders atomic.Int64

const maxActiveWebSocketDecoders = 256

var (
	errDecodedTooLarge = errors.New("decompressed body is too large")
	errDecoderClosed   = errors.New("decoder closed")
)

// openDecoder starts reading a compressed stream. It may block on r for the
// stream's header. The returned function releases the decoder.
func openDecoder(encoding string) (func(r io.Reader) (io.Reader, func(), error), bool) {
	release := func() {}
	switch encoding {
	case "gzip", "x-gzip":
		return func(r io.Reader) (io.Reader, func(), error) {
			zr, err := newGzipReader(r)
			return zr, release, err
		}, true
	case "deflate":
		return func(r io.Reader) (io.Reader, func(), error) {
			zr, err := zlib.NewReader(r)
			return zr, release, err
		}, true
	case encodingWebSocket:
		return func(r io.Reader) (io.Reader, func(), error) {
			return flate.NewReader(r), release, nil
		}, true
	case "br":
		return func(r io.Reader) (io.Reader, func(), error) {
			return brotli.NewReader(r), release, nil
		}, true
	case "zstd":
		return func(r io.Reader) (io.Reader, func(), error) {
			// A concurrency of 1 keeps decoding on the calling goroutine.
			zr, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(maxZstdWindow))
			if err != nil {
				return nil, release, err
			}
			return zr, zr.Close, nil
		}, true
	}
	return nil, false
}

// gzipReader returns all of a gzip member before it looks for another one.
// gzip.Reader does the opposite, and would hold back the end of the body while
// it waits for data that doesn't come.
type gzipReader struct {
	src   *bufio.Reader
	zr    *gzip.Reader
	ended bool
}

func newGzipReader(r io.Reader) (*gzipReader, error) {
	src := bufio.NewReader(r)
	zr, err := gzip.NewReader(src)
	if err != nil {
		return nil, err
	}
	zr.Multistream(false)
	return &gzipReader{src: src, zr: zr}, nil
}

func (g *gzipReader) Read(p []byte) (int, error) {
	if g.ended {
		if err := g.zr.Reset(g.src); err != nil {
			return 0, err
		}
		g.zr.Multistream(false)
		g.ended = false
	}
	n, err := g.zr.Read(p)
	if errors.Is(err, io.EOF) {
		g.ended, err = true, nil
	}
	return n, err
}

func unsupportedEncoding(encoding string) error {
	return fmt.Errorf("unsupported content-encoding: %s", encoding)
}

// bodyDecoder decompresses a body piece by piece, returning at once whatever
// each piece decodes to. The decompressors only know how to pull from a
// reader, so they run in a coroutine that pauses when it runs out of input.
type bodyDecoder struct {
	limit int
	in    []byte
	out   []byte
	total int
	next  func() (error, bool)
	close func()
}

func newBodyDecoder(encoding string) (*bodyDecoder, error) {
	open, ok := openDecoder(encoding)
	if !ok {
		return nil, unsupportedEncoding(encoding)
	}
	active, most := &activeDecoders, int64(maxActiveDecoders)
	if encoding == encodingWebSocket {
		active, most = &activeWebSocketDecoders, maxActiveWebSocketDecoders
	}
	if active.Add(1) > most {
		active.Add(-1)
		return nil, errors.New("too many compressed bodies at once")
	}
	d := &bodyDecoder{limit: maxDecodedBody}
	next, stop := iter.Pull(func(yield func(error) bool) {
		if err := d.run(open, func() bool { return yield(nil) }); err != nil && !errors.Is(err, errDecoderClosed) {
			yield(err)
		}
	})
	d.next = next
	d.close = sync.OnceFunc(func() {
		stop()
		active.Add(-1)
	})
	return d, nil
}

type pausingReader struct {
	d     *bodyDecoder
	pause func() bool
}

func (r pausingReader) Read(p []byte) (int, error) {
	for len(r.d.in) == 0 {
		if !r.pause() {
			return 0, errDecoderClosed
		}
	}
	n := copy(p, r.d.in)
	r.d.in = r.d.in[n:]
	return n, nil
}

func (d *bodyDecoder) run(open func(io.Reader) (io.Reader, func(), error), pause func() bool) error {
	r, release, err := open(pausingReader{d, pause})
	if err != nil {
		return err
	}
	defer release()
	buf := make([]byte, decodeBufferSize)
	for {
		n, err := r.Read(buf)
		if room := min(d.limit-d.total, maxDecodedPiece-len(d.out)); n > room {
			n, err = room, errDecodedTooLarge
		}
		d.total += n
		d.out = append(d.out, buf[:n]...)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// feed returns what data decodes to. After an error the decoder is finished.
func (d *bodyDecoder) feed(data []byte) ([]byte, error) {
	d.in = data
	err, _ := d.next()
	out := d.out
	d.in, d.out = nil, nil
	if err != nil {
		return out, fmt.Errorf("decompress body: %w", err)
	}
	return out, nil
}

// bodyEncoding returns the encoding to undo for a body. Inference calls are
// always POST, so other exchanges are left as sizes only. The method is empty
// if the response was seen before its request.
func bodyEncoding(method, contentEncoding string) string {
	encoding := strings.ToLower(strings.TrimSpace(contentEncoding))
	if encoding != "" && encoding != "identity" && method != "" && method != "POST" {
		return encodingIgnored
	}
	return encoding
}

const encodingIgnored = "ignored"

// bodyStream turns the bytes of one body as sent into the bytes it holds.
type bodyStream struct {
	encoded  bool
	encoding string       // what to decode, or empty for sizes only
	dec      *bodyDecoder // opened by the first bytes of the body
	stopped  bool
}

func (b *bodyStream) start(encoding string) error {
	if encoding == "" || encoding == "identity" {
		return nil
	}
	b.encoded = true
	if encoding == encodingIgnored {
		return nil
	}
	if _, ok := openDecoder(encoding); !ok {
		return unsupportedEncoding(encoding)
	}
	b.encoding = encoding
	return nil
}

// decode sets the body fields of a chunk event. An error means that the rest
// of the body will be sizes only.
func (b *bodyStream) decode(wire []byte, ev *Event) error {
	if !b.encoded {
		ev.Data = wire
		return nil
	}
	ev.EncodedSize = len(wire)
	if b.encoding == "" || b.stopped {
		return nil
	}
	var err error
	if b.dec == nil {
		if b.dec, err = newBodyDecoder(b.encoding); err != nil {
			b.stop()
			return err
		}
	}
	ev.Data, err = b.dec.feed(wire)
	if err != nil {
		b.stop()
	}
	return err
}

// skip gives up on decoding after some of the body was lost: compressed data
// can't be read from the middle.
func (b *bodyStream) skip() { b.stop() }

// stop releases the decoder for good. Every started body must be stopped.
func (b *bodyStream) stop() {
	b.stopped = true
	if b.dec != nil {
		b.dec.close()
		b.dec = nil
	}
}
