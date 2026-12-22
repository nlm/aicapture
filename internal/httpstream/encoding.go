package httpstream

import (
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"iter"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

const (
	maxDecodedBody   = 64 << 20
	maxZstdWindow    = 32 << 20
	decodeBufferSize = 32 << 10
)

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
			zr, err := gzip.NewReader(r)
			return zr, release, err
		}, true
	case "deflate":
		return func(r io.Reader) (io.Reader, func(), error) {
			zr, err := zlib.NewReader(r)
			return zr, release, err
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

// bodyDecoder decompresses a body piece by piece, returning at once whatever
// each piece decodes to. The decompressors only know how to pull from a
// reader, so they run in a coroutine that pauses when it runs out of input.
type bodyDecoder struct {
	limit int
	in    []byte
	out   []byte
	total int
	next  func() (error, bool)
	stop  func()
}

func newBodyDecoder(encoding string) (*bodyDecoder, error) {
	open, ok := openDecoder(encoding)
	if !ok {
		return nil, fmt.Errorf("unsupported content-encoding: %s", encoding)
	}
	d := &bodyDecoder{limit: maxDecodedBody}
	d.next, d.stop = iter.Pull(func(yield func(error) bool) {
		if err := d.run(open, func() bool { return yield(nil) }); err != nil && !errors.Is(err, errDecoderClosed) {
			yield(err)
		}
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
		if room := d.limit - d.total; n > room {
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

func (d *bodyDecoder) close() { d.stop() }

// bodyStream turns the bytes of one body as sent into the bytes it holds.
type bodyStream struct {
	encoded bool
	dec     *bodyDecoder // nil once the body can't be decoded
}

func (b *bodyStream) start(encoding string) error {
	encoding = strings.ToLower(strings.TrimSpace(encoding))
	if encoding == "" || encoding == "identity" {
		return nil
	}
	b.encoded = true
	dec, err := newBodyDecoder(encoding)
	b.dec = dec
	return err
}

// decode sets the body fields of a chunk event. An error means that the rest
// of the body will be sizes only.
func (b *bodyStream) decode(wire []byte, ev *Event) error {
	if !b.encoded {
		ev.Data = wire
		return nil
	}
	ev.EncodedSize = len(wire)
	if b.dec == nil {
		return nil
	}
	var err error
	ev.Data, err = b.dec.feed(wire)
	if err != nil {
		b.stop()
	}
	return err
}

// stop releases the decoder. Every started body must be stopped.
func (b *bodyStream) stop() {
	if b.dec != nil {
		b.dec.close()
		b.dec = nil
	}
}
