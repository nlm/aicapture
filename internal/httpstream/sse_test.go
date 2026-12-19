package httpstream

import "testing"

func TestSSEParserSplitLinesAndUTF8(t *testing.T) {
	p := NewSSEParser()
	if got := p.Feed([]byte("data: {\"x\":\"" + "\xe4\xb8")); len(got) != 0 {
		t.Fatalf("partial: %v", got)
	}
	got := p.Feed([]byte("\xad\"}\n\ndata: [DONE]\n\n"))
	if len(got) != 2 {
		t.Fatalf("want 2 events, got %v", got)
	}
	if got[0].Event != "message" || string(got[0].Data) != "{\"x\":\"中\"}" {
		t.Fatalf("event0: %+v", got[0])
	}
	if string(got[1].Data) != "[DONE]" {
		t.Fatalf("event1: %+v", got[1])
	}
}

func TestSSEMultilineDataIDAndCRLF(t *testing.T) {
	p := NewSSEParser()
	got := p.Feed([]byte("id: 7\r\nevent: error\r\ndata: line1\r\ndata: line2\r\n\r\n"))
	if len(got) != 1 || got[0].Event != "error" || got[0].ID != "7" || string(got[0].Data) != "line1\nline2" {
		t.Fatalf("%+v", got)
	}
}

func TestSSEParserIgnoresCommentsAndPingFields(t *testing.T) {
	p := NewSSEParser()
	if got := p.Feed([]byte(": keepalive\n\nretry: 1000\n\n")); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestSSEParserCRLFAcrossChunks(t *testing.T) {
	p := NewSSEParser()
	if got := p.Feed([]byte("data: a\r")); len(got) != 0 {
		t.Fatalf("partial: %+v", got)
	}
	got := p.Feed([]byte("\n\r\n"))
	if len(got) != 1 || string(got[0].Data) != "a" {
		t.Fatalf("%+v", got)
	}
}
