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

func TestParseHeaderRejectsMalformedRecords(t *testing.T) {
	valid := "[2026-12-19T10:00:00Z] http/2 response 1.2.3.4:443 -> 10.0.0.2:55555 pid=7 pname=\"crush\" connection=\"c2\" kind=stream_end offset=12 end=true length=0 encoding=hex stream=3 metadata={}"
	cases := map[string]string{
		"no bracket":          "plain text",
		"missing close":       "[2026-12-19T10:00:00Z http/2 response",
		"bad timestamp":       strings.Replace(valid, "2026-12-19T10:00:00Z", "not-time", 1),
		"missing kind":        strings.Replace(valid, " kind=stream_end", " kindx=stream_end", 1),
		"bad metadata":        strings.Replace(valid, "metadata={}", "metadata={notjson}", 1),
		"too few fields":      "[2026-12-19T10:00:00Z] http/2 response 1.2.3.4:443 -> 10.0.0.2:55555 kind=stream_end metadata={}",
		"bad source hostport": strings.Replace(valid, "1.2.3.4:443", "badhost", 1),
		"bad arrow":           strings.Replace(valid, " -> ", " => ", 1),
		"bad dest port":       strings.Replace(valid, "10.0.0.2:55555", "10.0.0.2:notaport", 1),
		"bare token":          strings.Replace(valid, "end=true", "end", 1),
		"bad pid":             strings.Replace(valid, "pid=7", "pid=abc", 1),
		"bad pname quote":     strings.Replace(valid, `pname="crush"`, `pname="crush`, 1),
		"bad connection":      strings.Replace(valid, `connection="c2"`, "connection=c2", 1),
		"bad offset":          strings.Replace(valid, "offset=12", "offset=x", 1),
		"bad end":             strings.Replace(valid, "end=true", "end=maybe", 1),
		"bad length":          strings.Replace(valid, "length=0", "length=-1", 1),
		"bad encoding":        strings.Replace(valid, "encoding=hex", "encoding=base64", 1),
		"missing connection":  strings.Replace(valid, `connection="c2" `, "", 1),
		"missing offset":      strings.Replace(valid, "offset=12 ", "", 1),
		"missing length":      strings.Replace(valid, "length=0 ", "", 1),
		"missing encoding":    strings.Replace(valid, "encoding=hex ", "", 1),
	}
	for name, line := range cases {
		if rec, ok := parseHeader(line); ok {
			t.Fatalf("%s unexpectedly parsed: %+v", name, rec)
		}
	}
	if rec, ok := parseHeader(valid); !ok || rec.StreamID != "3" || !rec.End {
		t.Fatalf("valid header failed: %+v, %v", rec, ok)
	}
}

func TestStripConsolePrefixAndSplitHostPort(t *testing.T) {
	if got := stripConsolePrefix("plain"); got != "plain" {
		t.Fatalf("plain = %q", got)
	}
	noClose := "[log_type=event module=tls"
	if got := stripConsolePrefix(noClose); got != noClose {
		t.Fatalf("noClose = %q", got)
	}
	if host, port, err := splitHostPort("127.0.0.1:443"); err != nil || host != "127.0.0.1" || port != 443 {
		t.Fatalf("splitHostPort valid = %q, %d, %v", host, port, err)
	}
	if _, _, err := splitHostPort("127.0.0.1:notaport"); err == nil {
		t.Fatal("splitHostPort bad port should fail")
	}
	if _, _, err := splitHostPort("missing-port"); err == nil {
		t.Fatal("splitHostPort missing port should fail")
	}
}

func TestParserNormalizesCaptureDirections(t *testing.T) {
	cases := map[string]string{
		"client_to_server": "request",
		"server_to_client": "response",
		"request":          "request",
		"response":         "response",
		"other":            "other",
	}
	for in, want := range cases {
		if got := normalizeDirection(in); got != want {
			t.Fatalf("normalizeDirection(%q) = %q, want %q", in, got, want)
		}
	}
	line := `[log_type=event capture_format=text module=tls] [2026-12-19T13:47:54.902921565Z] tls client_to_server 10.0.0.2:34338 -> 51.159.86.116:443 pid=3566663 pname="python3" connection="c1" kind=stream_chunk offset=0 end=false length=5 encoding=hex metadata={"tls":{"server_name":"api.scaleway.ai"}}` + "\n68656c6c6f\n\n"
	p := NewParser(strings.NewReader(line))
	rec, err := p.Next()
	if err != nil {
		t.Fatal(err)
	}
	if rec.Direction != "request" || rec.Proto != "tls" || string(rec.Data) != "hello" || rec.Metadata["tls"] == nil {
		t.Fatalf("record = %+v", rec)
	}
}
