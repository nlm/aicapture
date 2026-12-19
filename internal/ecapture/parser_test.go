package ecapture

import (
	"io"
	"strings"
	"testing"
	"time"
)

const sampleRecord = "[log_type=event capture_format=text module=tls] [2026-12-19T10:00:00.123456789Z] http/1.1 request 10.0.0.2:55555 -> 1.2.3.4:443 pid=4242 pname=\"my \\\"agent\\\"\" connection=\"c1\" kind=stream_chunk offset=0 length=5 encoding=hex metadata={\"host\":\"api.openai.com\",\"n\":1}\n68656c6c6f\n\n"

func TestParserParsesStructuredRecord(t *testing.T) {
	p := NewParser(strings.NewReader(sampleRecord))
	rec, err := p.Next()
	if err != nil {
		t.Fatal(err)
	}
	wantTime := time.Date(2026, 12, 19, 10, 0, 0, 123456789, time.UTC)
	if !rec.Time.Equal(wantTime) {
		t.Fatalf("time = %v, want %v", rec.Time, wantTime)
	}
	if rec.Proto != "http/1.1" || rec.Direction != "request" || rec.SrcIP != "10.0.0.2" || rec.SrcPort != 55555 || rec.DstIP != "1.2.3.4" || rec.DstPort != 443 {
		t.Fatalf("bad endpoints/proto: %+v", rec)
	}
	if rec.PID != 4242 || rec.PName != `my "agent"` || rec.ConnectionID != "c1" || rec.Kind != "stream_chunk" || rec.Offset != 0 || rec.Length != 5 {
		t.Fatalf("bad fields: %+v", rec)
	}
	if string(rec.Data) != "hello" {
		t.Fatalf("data = %q", rec.Data)
	}
	if rec.Metadata["host"] != "api.openai.com" {
		t.Fatalf("metadata = %#v", rec.Metadata)
	}
	if _, err := p.Next(); err != io.EOF {
		t.Fatalf("second Next = %v, want EOF", err)
	}
}

func TestParserSkipsBadInputWithoutDesync(t *testing.T) {
	badHeader := "[2026-12-19T10:00:00Z] http/1.1 request 10.0.0.2:1 -> 1.2.3.4:443 pid=1 pname=\"x\" connection=\"c0\" kind=stream_chunk offset=0 length=2 encoding=hex\n"
	input := "[log_type=log module=tls] foo\n" +
		"\n" +
		"not a record at all\n" +
		badHeader + "zzzz\n\n" +
		sampleRecord
	p := NewParser(strings.NewReader(input))
	rec, err := p.Next()
	if err != nil {
		t.Fatalf("expected valid record after skips, got %v", err)
	}
	if rec.ConnectionID != "c1" {
		t.Fatalf("got wrong record %+v", rec)
	}
	if p.Skipped() < 3 {
		t.Fatalf("skipped = %d, want >= 3", p.Skipped())
	}
}

func TestParserEOF(t *testing.T) {
	p := NewParser(strings.NewReader(""))
	if _, err := p.Next(); err != io.EOF {
		t.Fatalf("empty: %v", err)
	}
	p = NewParser(strings.NewReader("[log_type=event capture_format=text module=tls] [2026-12-19T10:00:00Z] http/1.1 request 10.0.0.2:1 -> 1.2.3.4:443 pid=1 pname=\"x\" connection=\"c1\" kind=stream_chunk offset=0 length=3 encoding=hex"))
	if _, err := p.Next(); err != io.EOF {
		t.Fatalf("truncated: %v", err)
	}
}

func TestParserOptionalFields(t *testing.T) {
	line := "[2026-12-19T10:00:00Z] http/2 response 1.2.3.4:443 -> 10.0.0.2:55555 pid=7 pname=\"crush\" connection=\"c2\" kind=stream_end offset=12 end=true length=0 encoding=hex stream=3 metadata={}\n\n"
	p := NewParser(strings.NewReader(line))
	rec, err := p.Next()
	if err != nil {
		t.Fatal(err)
	}
	if !rec.End || rec.StreamID != "3" || rec.Length != 0 || len(rec.Data) != 0 {
		t.Fatalf("bad optional fields: %+v", rec)
	}
}
