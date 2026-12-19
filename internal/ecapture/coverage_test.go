package ecapture

import (
	"strings"
	"testing"
)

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
