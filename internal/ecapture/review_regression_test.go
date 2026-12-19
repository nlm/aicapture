package ecapture

import (
	"io"
	"strings"
	"testing"
)

func TestParserTruncatedHeaderDoesNotEatNextRecord(t *testing.T) {
	trunc := "[log_type=event capture_format=text module=tls] [2026-12-19T10:00:01Z] http/1.1 request 10.0.0.2:1 -> 1.2.3.4:443 pid=1 pname=\"x\" connection=\"trunc\" kind=stream_chunk offset=0 length=5 encoding=hex metadata={}\n"
	next := strings.Replace(sampleRecord, `connection="c1"`, `connection="c4"`, 1)
	p := NewParser(strings.NewReader(sampleRecord + trunc + next))
	first, err := p.Next()
	if err != nil {
		t.Fatal(err)
	}
	if first.ConnectionID != "c1" {
		t.Fatalf("first connection = %q", first.ConnectionID)
	}
	second, err := p.Next()
	if err != nil {
		t.Fatalf("valid record after truncated header lost: %v (skipped=%d)", err, p.Skipped())
	}
	if second.ConnectionID != "c4" {
		t.Fatalf("second connection = %q, want c4", second.ConnectionID)
	}
	if p.Skipped() < 1 {
		t.Fatalf("skipped = %d, want >= 1", p.Skipped())
	}
	if _, err := p.Next(); err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
}
