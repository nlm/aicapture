package flowspy

import (
	"encoding/binary"
	"net/netip"
	"strings"
	"testing"
)

func encodeTestDNSName(name string) []byte {
	name = strings.TrimSuffix(name, ".")
	var out []byte
	if name != "" {
		for _, label := range strings.Split(name, ".") {
			out = append(out, byte(len(label)))
			out = append(out, label...)
		}
	}
	return append(out, 0)
}

func buildDNSQuery(name string) []byte {
	msg := make([]byte, 12)
	binary.BigEndian.PutUint16(msg[0:2], 0x7a3b)
	binary.BigEndian.PutUint16(msg[2:4], 0x0100)
	binary.BigEndian.PutUint16(msg[4:6], 1)
	msg = append(msg, encodeTestDNSName(name)...)
	msg = binary.BigEndian.AppendUint16(msg, 1)
	msg = binary.BigEndian.AppendUint16(msg, 1)
	return msg
}

func buildDNSAnswer(name string, addrs ...netip.Addr) []byte {
	msg := make([]byte, 12)
	binary.BigEndian.PutUint16(msg[0:2], 0x7a3b)
	binary.BigEndian.PutUint16(msg[2:4], 0x8180)
	binary.BigEndian.PutUint16(msg[4:6], 1)
	binary.BigEndian.PutUint16(msg[6:8], uint16(len(addrs)))
	msg = append(msg, encodeTestDNSName(name)...)
	qtype := uint16(1)
	if len(addrs) > 0 && addrs[0].Is6() {
		qtype = 28
	}
	msg = binary.BigEndian.AppendUint16(msg, qtype)
	msg = binary.BigEndian.AppendUint16(msg, 1)
	for _, addr := range addrs {
		msg = append(msg, 0xc0, 0x0c)
		if addr.Is4() {
			msg = binary.BigEndian.AppendUint16(msg, 1)
		} else {
			msg = binary.BigEndian.AppendUint16(msg, 28)
		}
		msg = binary.BigEndian.AppendUint16(msg, 1)
		msg = binary.BigEndian.AppendUint32(msg, 60)
		if addr.Is4() {
			b := addr.As4()
			msg = binary.BigEndian.AppendUint16(msg, 4)
			msg = append(msg, b[:]...)
		} else {
			b := addr.As16()
			msg = binary.BigEndian.AppendUint16(msg, 16)
			msg = append(msg, b[:]...)
		}
	}
	return msg
}

func buildClientHello(serverName string) []byte {
	sni := []byte(serverName)
	entry := []byte{0}
	entry = binary.BigEndian.AppendUint16(entry, uint16(len(sni)))
	entry = append(entry, sni...)
	nameList := binary.BigEndian.AppendUint16(nil, uint16(len(entry)))
	nameList = append(nameList, entry...)
	ext := binary.BigEndian.AppendUint16(nil, 0)
	ext = binary.BigEndian.AppendUint16(ext, uint16(len(nameList)))
	ext = append(ext, nameList...)
	exts := binary.BigEndian.AppendUint16(nil, uint16(len(ext)))
	exts = append(exts, ext...)

	body := []byte{0x03, 0x03}
	body = append(body, make([]byte, 32)...)
	body = append(body, 0)
	body = binary.BigEndian.AppendUint16(body, 2)
	body = append(body, 0x13, 0x01)
	body = append(body, 1, 0)
	body = append(body, exts...)

	hs := []byte{0x01}
	hs = append(hs, byte(len(body)>>16), byte(len(body)>>8), byte(len(body)))
	hs = append(hs, body...)

	rec := []byte{0x16, 0x03, 0x01}
	rec = binary.BigEndian.AppendUint16(rec, uint16(len(hs)))
	rec = append(rec, hs...)
	return rec
}

func buildLargeClientHello(serverName string, paddingLen int) []byte {
	sni := []byte(serverName)
	entry := []byte{0}
	entry = binary.BigEndian.AppendUint16(entry, uint16(len(sni)))
	entry = append(entry, sni...)
	nameList := binary.BigEndian.AppendUint16(nil, uint16(len(entry)))
	nameList = append(nameList, entry...)
	sniExt := binary.BigEndian.AppendUint16(nil, 0)
	sniExt = binary.BigEndian.AppendUint16(sniExt, uint16(len(nameList)))
	sniExt = append(sniExt, nameList...)
	padExt := binary.BigEndian.AppendUint16(nil, 0x0015)
	padExt = binary.BigEndian.AppendUint16(padExt, uint16(paddingLen))
	padExt = append(padExt, make([]byte, paddingLen)...)
	exts := binary.BigEndian.AppendUint16(nil, uint16(len(sniExt)+len(padExt)))
	exts = append(exts, sniExt...)
	exts = append(exts, padExt...)

	body := []byte{0x03, 0x03}
	body = append(body, make([]byte, 32)...)
	body = append(body, 0)
	body = binary.BigEndian.AppendUint16(body, 2)
	body = append(body, 0x13, 0x01)
	body = append(body, 1, 0)
	body = append(body, exts...)

	hs := []byte{0x01}
	hs = append(hs, byte(len(body)>>16), byte(len(body)>>8), byte(len(body)))
	hs = append(hs, body...)

	rec := []byte{0x16, 0x03, 0x01}
	rec = binary.BigEndian.AppendUint16(rec, uint16(len(hs)))
	rec = append(rec, hs...)
	return rec
}

func TestParseDNSQueryAndAnswer(t *testing.T) {
	q := buildDNSQuery("api.anthropic.com")
	name, ok := ParseDNSQuery(q)
	if !ok || name != "api.anthropic.com" {
		t.Fatalf("query = %q %v", name, ok)
	}
	a := buildDNSAnswer("api.anthropic.com", netip.MustParseAddr("160.79.104.10"))
	name, addrs, ok := ParseDNSAnswer(a)
	if !ok || name != "api.anthropic.com" || len(addrs) != 1 || addrs[0].String() != "160.79.104.10" {
		t.Fatalf("answer = %q %v %v", name, addrs, ok)
	}
}

func TestParseTLSSNIAndHTTPHost(t *testing.T) {
	ch := buildClientHello("api.openai.com")
	if sni, ok := ParseTLSSNI(ch); !ok || sni != "api.openai.com" {
		t.Fatalf("sni = %q %v", sni, ok)
	}
	req := []byte("GET / HTTP/1.1\r\nHost: Example.COM:8080\r\nUser-Agent: x\r\n\r\n")
	if h, ok := ParseHTTPHost(req); !ok || h != "example.com" {
		t.Fatalf("host = %q %v", h, ok)
	}
}

func TestMatchesInferenceHost(t *testing.T) {
	providers := map[string]string{"api.anthropic.com": "anthropic"}
	patterns := []string{"/v1/messages", "*.example.com/v1/*/completions", "api.custom.local"}
	if !MatchesInferenceHost("api.anthropic.com:443", providers, patterns) {
		t.Fatal("provider host")
	}
	if !MatchesInferenceHost("x.example.com", providers, patterns) {
		t.Fatal("glob host without path")
	}
	if !MatchesInferenceHost("api.custom.local", providers, patterns) {
		t.Fatal("host pattern")
	}
	if MatchesInferenceHost("evil.test", providers, patterns) {
		t.Fatal("unrelated host")
	}
}

func TestParseDNSQueryVariants(t *testing.T) {
	q := buildDNSQuery("API.Example.COM.")
	if name, ok := ParseDNSQuery(q); !ok || name != "api.example.com" {
		t.Fatalf("lowercased query = %q %v", name, ok)
	}
	if _, _, ok := ParseDNSAnswer(q); ok {
		t.Fatal("query accepted as answer")
	}
	a := buildDNSAnswer("api.example.com", netip.MustParseAddr("160.79.104.10"))
	if _, ok := ParseDNSQuery(a); ok {
		t.Fatal("answer accepted as query")
	}
	tcpQ := binary.BigEndian.AppendUint16(nil, uint16(len(q)))
	tcpQ = append(tcpQ, q...)
	if name, ok := ParseDNSQuery(tcpQ); !ok || name != "api.example.com" {
		t.Fatalf("tcp query = %q %v", name, ok)
	}
	tcpA := binary.BigEndian.AppendUint16(nil, uint16(len(a)))
	tcpA = append(tcpA, a...)
	if name, addrs, ok := ParseDNSAnswer(tcpA); !ok || name != "api.example.com" || len(addrs) != 1 {
		t.Fatalf("tcp answer = %q %v %v", name, addrs, ok)
	}
	for _, bad := range [][]byte{nil, {}, q[:5], q[:len(q)-1], a[:len(a)-2]} {
		if _, ok := ParseDNSQuery(bad); ok && len(bad) < 12 {
			t.Fatalf("truncated query accepted: %v", bad)
		}
	}
	if _, _, ok := ParseDNSAnswer(a[:len(a)-2]); ok {
		t.Fatal("truncated answer accepted")
	}
}

func TestParseDNSAnswerMulti(t *testing.T) {
	a1 := netip.MustParseAddr("1.1.1.1")
	a2 := netip.MustParseAddr("2606:4700:4700::1111")
	msg := buildDNSAnswer("DNS.Example.com", a1, a2, a1)
	name, addrs, ok := ParseDNSAnswer(msg)
	if !ok || name != "dns.example.com" || len(addrs) != 2 {
		t.Fatalf("multi answer = %q %v %v", name, addrs, ok)
	}
	if addrs[0] != a1 || addrs[1] != a2 {
		t.Fatalf("addrs = %v", addrs)
	}
}

func TestParseTLSSNIVariants(t *testing.T) {
	ch := buildClientHello("API.OpenAI.com")
	if sni, ok := ParseTLSSNI(ch); !ok || sni != "api.openai.com" {
		t.Fatalf("sni = %q %v", sni, ok)
	}
	// Raw handshake bytes without record header.
	hs := ch[5:]
	if sni, ok := ParseTLSSNI(hs); !ok || sni != "api.openai.com" {
		t.Fatalf("raw handshake sni = %q %v", sni, ok)
	}
	// Split the handshake bytes across two TLS records.
	mid := 5 + 10
	rec1 := append([]byte{0x16, 0x03, 0x01}, 0, 0)
	binary.BigEndian.PutUint16(rec1[3:5], uint16(mid-5))
	rec1 = append(rec1, ch[5:mid]...)
	rec2 := append([]byte{0x16, 0x03, 0x01}, 0, 0)
	binary.BigEndian.PutUint16(rec2[3:5], uint16(len(ch)-mid))
	rec2 = append(rec2, ch[mid:]...)
	split := append(rec1, rec2...)
	if sni, ok := ParseTLSSNI(split); !ok || sni != "api.openai.com" {
		t.Fatalf("split sni = %q %v", sni, ok)
	}
	// A preceding non-ClientHello handshake message is skipped.
	other := []byte{0x00, 0x00, 0x00, 0x00}
	multiHandshake := append(append([]byte{0x16, 0x03, 0x01}, 0, 0), other...)
	multiHandshake = append(multiHandshake, ch[5:]...)
	binary.BigEndian.PutUint16(multiHandshake[3:5], uint16(len(other)+len(ch)-5))
	if sni, ok := ParseTLSSNI(multiHandshake); !ok || sni != "api.openai.com" {
		t.Fatalf("multi handshake sni = %q %v", sni, ok)
	}
	for _, bad := range [][]byte{nil, {}, {0x17, 0x03, 0x03, 0, 1, 0}, ch[:10], ch[:40]} {
		if sni, ok := ParseTLSSNI(bad); ok {
			t.Fatalf("malformed accepted: %q from %v", sni, bad)
		}
	}
}

func TestParseTLSSNITruncatedLargeClientHello(t *testing.T) {
	ch := buildLargeClientHello("api.openai.com", 1400)
	if len(ch) <= payloadCap {
		t.Fatalf("test ClientHello too small: %d", len(ch))
	}
	if sni, ok := ParseTLSSNI(ch); !ok || sni != "api.openai.com" {
		t.Fatalf("full large sni = %q %v", sni, ok)
	}
	// BPF copies only the first 1024 bytes while the record header still
	// advertises the full ClientHello length.
	if sni, ok := ParseTLSSNI(ch[:payloadCap]); !ok || sni != "api.openai.com" {
		t.Fatalf("truncated record sni = %q %v", sni, ok)
	}
	// A bare handshake message truncated at the same bound.
	hs := ch[5:]
	if sni, ok := ParseTLSSNI(hs[:payloadCap]); !ok || sni != "api.openai.com" {
		t.Fatalf("truncated handshake sni = %q %v", sni, ok)
	}
	// Truncation before the SNI extension is still a parse failure.
	for _, cut := range []int{30, 50, 58} {
		if sni, ok := ParseTLSSNI(ch[:cut]); ok {
			t.Fatalf("truncated-before-SNI accepted at %d: %q", cut, sni)
		}
	}
}

func TestParseHTTPHostVariants(t *testing.T) {
	req := []byte("POST /v1/messages HTTP/1.1\nhost:   API.Example.com \nContent-Length: 2\n\n{}")
	if h, ok := ParseHTTPHost(req); !ok || h != "api.example.com" {
		t.Fatalf("host = %q %v", h, ok)
	}
	req6 := []byte("GET / HTTP/1.0\r\nHost: [::1]:8080\r\n\r\n")
	if h, ok := ParseHTTPHost(req6); !ok || h != "::1" {
		t.Fatalf("ipv6 host = %q %v", h, ok)
	}
	for _, bad := range [][]byte{
		nil,
		[]byte("hello\r\nHost: example.com\r\n\r\n"),
		[]byte("GET / HTTP/1.1\r\nUser-Agent: x\r\n\r\n"),
		[]byte("GET / HTTP/1.1\r\nHost: example.com"),
		[]byte("GET / HTTP/1.1\r\n"),
	} {
		if h, ok := ParseHTTPHost(bad); ok {
			t.Fatalf("malformed accepted: %q from %q", h, bad)
		}
	}
}

func TestMatchesInferenceHostVariants(t *testing.T) {
	providers := map[string]string{"API.Anthropic.com:443": "anthropic"}
	patterns := []string{
		"/v1/messages",
		"https://*.example.com/v1/*/completions",
		"api.custom.local:8443",
		"api.?.local",
		"",
	}
	if !MatchesInferenceHost("api.anthropic.com", providers, patterns) {
		t.Fatal("provider host case")
	}
	if !MatchesInferenceHost("A.EXAMPLE.COM:443", providers, patterns) {
		t.Fatal("https glob host")
	}
	if !MatchesInferenceHost("api.custom.local", providers, patterns) {
		t.Fatal("host with port pattern")
	}
	if !MatchesInferenceHost("api.x.local", providers, patterns) {
		t.Fatal("question mark glob")
	}
	if MatchesInferenceHost("api.xx.local", providers, patterns) {
		t.Fatal("question mark matched two chars")
	}
	if MatchesInferenceHost("api.example.com", providers, []string{"/v1/messages"}) {
		t.Fatal("path-only pattern matched")
	}
	if MatchesInferenceHost("", providers, patterns) {
		t.Fatal("empty host matched")
	}
	if MatchesInferenceHost("evil.test", providers, patterns) {
		t.Fatal("unrelated host matched")
	}
}
