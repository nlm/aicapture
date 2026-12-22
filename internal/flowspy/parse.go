package flowspy

import (
	"encoding/binary"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// ParseDNSQuery extracts the lowercased question name from a DNS query
// (QR=0, QDCOUNT>=1). Both bare UDP messages and TCP length-prefixed messages
// are accepted.
func ParseDNSQuery(payload []byte) (string, bool) {
	msg, ok := dnsMessage(payload)
	if !ok || len(msg) < 12 {
		return "", false
	}
	flags := binary.BigEndian.Uint16(msg[2:4])
	if flags&0x8000 != 0 {
		return "", false
	}
	if binary.BigEndian.Uint16(msg[4:6]) == 0 {
		return "", false
	}
	name, next, ok := readDNSName(msg, 12)
	if !ok || next+4 > len(msg) {
		return "", false
	}
	name = normalizeDNSName(name)
	if name == "" {
		return "", false
	}
	return name, true
}

// ParseDNSAnswer extracts the lowercased question name and the A/AAAA answer
// addresses from a DNS response (QR=1). Both bare UDP messages and TCP
// length-prefixed messages are accepted.
func ParseDNSAnswer(payload []byte) (string, []netip.Addr, bool) {
	msg, ok := dnsMessage(payload)
	if !ok || len(msg) < 12 {
		return "", nil, false
	}
	flags := binary.BigEndian.Uint16(msg[2:4])
	if flags&0x8000 == 0 {
		return "", nil, false
	}
	qdcount := int(binary.BigEndian.Uint16(msg[4:6]))
	ancount := int(binary.BigEndian.Uint16(msg[6:8]))
	off := 12
	name := ""
	for i := 0; i < qdcount; i++ {
		n, next, ok := readDNSName(msg, off)
		if !ok || next+4 > len(msg) {
			return "", nil, false
		}
		if i == 0 {
			name = n
		}
		off = next + 4
	}
	var addrs []netip.Addr
	seen := make(map[netip.Addr]bool)
	for i := 0; i < ancount; i++ {
		next, rrname, ok := skipDNSName(msg, off)
		if !ok || next+10 > len(msg) {
			return "", nil, false
		}
		off = next
		if name == "" && i == 0 {
			name = rrname
		}
		rtype := binary.BigEndian.Uint16(msg[off : off+2])
		rdlen := int(binary.BigEndian.Uint16(msg[off+8 : off+10]))
		off += 10
		if off+rdlen > len(msg) {
			return "", nil, false
		}
		data := msg[off : off+rdlen]
		switch rtype {
		case 1: // A
			if rdlen == 4 {
				var b [4]byte
				copy(b[:], data)
				addr := netip.AddrFrom4(b)
				if !seen[addr] {
					seen[addr] = true
					addrs = append(addrs, addr)
				}
			}
		case 28: // AAAA
			if rdlen == 16 {
				var b [16]byte
				copy(b[:], data)
				addr := netip.AddrFrom16(b)
				if !seen[addr] {
					seen[addr] = true
					addrs = append(addrs, addr)
				}
			}
		}
		off += rdlen
	}
	name = normalizeDNSName(name)
	if name == "" {
		return "", nil, false
	}
	return name, addrs, true
}

func dnsMessage(payload []byte) ([]byte, bool) {
	if len(payload) < 12 {
		return nil, false
	}
	if len(payload) >= 14 && int(binary.BigEndian.Uint16(payload[:2])) == len(payload)-2 {
		return payload[2:], true
	}
	return payload, true
}

func normalizeDNSName(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, "."))
}

func readDNSName(msg []byte, off int) (string, int, bool) {
	var labels []string
	pos := off
	for {
		if pos >= len(msg) {
			return "", 0, false
		}
		l := int(msg[pos])
		if l == 0 {
			pos++
			break
		}
		if l&0xC0 != 0 || l > 63 {
			return "", 0, false
		}
		pos++
		if pos+l > len(msg) {
			return "", 0, false
		}
		labels = append(labels, string(msg[pos:pos+l]))
		pos += l
	}
	return strings.Join(labels, "."), pos, true
}

// skipDNSName skips an RR name, tolerating compression pointers. It returns
// the name only when it was fully encoded without compression pointers.
func skipDNSName(msg []byte, off int) (int, string, bool) {
	var labels []string
	pos := off
	for {
		if pos >= len(msg) {
			return 0, "", false
		}
		l := int(msg[pos])
		switch {
		case l == 0:
			return pos + 1, strings.Join(labels, "."), true
		case l&0xC0 == 0xC0:
			if pos+1 >= len(msg) {
				return 0, "", false
			}
			return pos + 2, "", true
		case l&0xC0 != 0 || l > 63:
			return 0, "", false
		default:
			pos++
			if pos+l > len(msg) {
				return 0, "", false
			}
			labels = append(labels, string(msg[pos:pos+l]))
			pos += l
		}
	}
}

// ParseTLSSNI extracts the lowercase server_name host from a TLS ClientHello.
// It accepts a TLS record stream (including a ClientHello split across
// records) or a bare handshake message, and skips non-ClientHello handshake
// messages that precede it. Bounded/truncated captures are tolerated: when a
// record length exceeds the available bytes, the available handshake bytes are
// parsed so an early SNI is still recovered. Truncation before the SNI still
// fails.
func ParseTLSSNI(payload []byte) (string, bool) {
	if len(payload) == 0 {
		return "", false
	}
	var handshake []byte
	switch payload[0] {
	case 0x16:
		for off := 0; off < len(payload); {
			if off+5 > len(payload) {
				break
			}
			typ := payload[off]
			length := int(binary.BigEndian.Uint16(payload[off+3 : off+5]))
			off += 5
			end := off + length
			truncated := end > len(payload)
			if truncated {
				end = len(payload)
			}
			if typ == 0x16 {
				handshake = append(handshake, payload[off:end]...)
			}
			if truncated {
				break
			}
			off += length
		}
	case 0x01:
		handshake = payload
	default:
		return "", false
	}
	if len(handshake) == 0 {
		return "", false
	}
	for off := 0; off+4 <= len(handshake); {
		typ := handshake[off]
		hlen := int(handshake[off+1])<<16 | int(handshake[off+2])<<8 | int(handshake[off+3])
		off += 4
		end := off + hlen
		truncated := end > len(handshake)
		if truncated {
			end = len(handshake)
		}
		msg := handshake[off:end]
		if typ == 0x01 {
			return parseClientHelloSNI(msg)
		}
		if truncated {
			return "", false
		}
		off += hlen
	}
	return "", false
}

func parseClientHelloSNI(msg []byte) (string, bool) {
	// legacy_version (2) + random (32)
	off := 2 + 32
	if off >= len(msg) {
		return "", false
	}
	// session_id
	sidLen := int(msg[off])
	off++
	if off+sidLen > len(msg) {
		return "", false
	}
	off += sidLen
	// cipher_suites
	if off+2 > len(msg) {
		return "", false
	}
	csLen := int(binary.BigEndian.Uint16(msg[off : off+2]))
	off += 2
	if off+csLen > len(msg) {
		return "", false
	}
	off += csLen
	// compression_methods
	if off >= len(msg) {
		return "", false
	}
	cmLen := int(msg[off])
	off++
	if off+cmLen > len(msg) {
		return "", false
	}
	off += cmLen
	// extensions
	if off+2 > len(msg) {
		return "", false
	}
	extLen := int(binary.BigEndian.Uint16(msg[off : off+2]))
	off += 2
	end := off + extLen
	if end > len(msg) {
		end = len(msg)
	}
	for off+4 <= end {
		etype := binary.BigEndian.Uint16(msg[off : off+2])
		elen := int(binary.BigEndian.Uint16(msg[off+2 : off+4]))
		off += 4
		extEnd := off + elen
		if extEnd > end {
			if etype == 0 {
				return parseSNIExtension(msg[off:end])
			}
			return "", false
		}
		if etype == 0 {
			return parseSNIExtension(msg[off:extEnd])
		}
		off = extEnd
	}
	return "", false
}

func parseSNIExtension(data []byte) (string, bool) {
	if len(data) < 2 {
		return "", false
	}
	listLen := int(binary.BigEndian.Uint16(data[:2]))
	if listLen == 0 {
		return "", false
	}
	end := 2 + listLen
	if end > len(data) {
		end = len(data)
	}
	p := 2
	for p+3 <= end {
		nameType := data[p]
		nameLen := int(binary.BigEndian.Uint16(data[p+1 : p+3]))
		p += 3
		if p+nameLen > end {
			return "", false
		}
		if nameType == 0 && nameLen > 0 {
			return strings.ToLower(string(data[p : p+nameLen])), true
		}
		p += nameLen
	}
	return "", false
}

// ParseHTTPHost extracts the lowercased Host header (port stripped) from a
// plaintext HTTP request payload.
func ParseHTTPHost(payload []byte) (string, bool) {
	if len(payload) == 0 {
		return "", false
	}
	lineEnd, next := nextHTTPLine(payload, 0)
	if lineEnd <= 0 {
		return "", false
	}
	fields := strings.Fields(string(payload[:lineEnd]))
	if len(fields) != 3 || !strings.HasPrefix(fields[2], "HTTP/") {
		return "", false
	}
	for next < len(payload) {
		end, after := nextHTTPLine(payload, next)
		if end < 0 {
			break
		}
		if end == next {
			return "", false
		}
		line := string(payload[next:end])
		next = after
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(line[:colon]), "Host") {
			continue
		}
		value := strings.TrimSpace(line[colon+1:])
		if value == "" {
			return "", false
		}
		host := strings.ToLower(stripHostPort(value))
		if host == "" {
			return "", false
		}
		return host, true
	}
	return "", false
}

func nextHTTPLine(payload []byte, off int) (end, next int) {
	for i := off; i < len(payload); i++ {
		if payload[i] == '\n' {
			end = i
			if i > off && payload[i-1] == '\r' {
				end = i - 1
			}
			return end, i + 1
		}
	}
	return -1, len(payload)
}

// MatchesInferenceHost reports whether host matches a provider host key
// (case-insensitive) or the host part of an endpoint pattern using the same
// glob rules as metrics endpoint matching. Path-only patterns are ignored and
// must not be matched without a request path.
func MatchesInferenceHost(host string, providerHosts map[string]string, patterns []string) bool {
	h := strings.ToLower(stripHostPort(strings.TrimSpace(host)))
	if h == "" {
		return false
	}
	for key := range providerHosts {
		if strings.EqualFold(stripHostPort(strings.TrimSpace(key)), h) {
			return true
		}
	}
	for _, pat := range patterns {
		pat = strings.TrimSpace(pat)
		if pat == "" || strings.HasPrefix(pat, "/") {
			continue
		}
		pat = strings.ToLower(pat)
		pat = strings.TrimPrefix(strings.TrimPrefix(pat, "https://"), "http://")
		if idx := strings.IndexByte(pat, '/'); idx >= 0 {
			pat = pat[:idx]
		}
		phost := stripHostPort(pat)
		if phost == "" {
			continue
		}
		if globMatch(phost, h) {
			return true
		}
	}
	return false
}

func stripHostPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	if strings.Count(host, ":") == 1 {
		if idx := strings.LastIndexByte(host, ':'); idx > 0 {
			if _, err := strconv.Atoi(host[idx+1:]); err == nil {
				return host[:idx]
			}
		}
	}
	return host
}

// globMatch matches '*' (any non-'/') and '?' (one non-'/') using the same
// semantics as metrics.globMatch.
func globMatch(pattern, s string) bool {
	pi, si := 0, 0
	star, match := -1, 0
	for si < len(s) {
		if pi < len(pattern) && (pattern[pi] == s[si] || (pattern[pi] == '?' && s[si] != '/')) {
			pi++
			si++
			continue
		}
		if pi < len(pattern) && pattern[pi] == '*' {
			star = pi
			match = si
			pi++
			continue
		}
		if star >= 0 {
			if s[match] == '/' {
				return false
			}
			pi = star + 1
			match++
			si = match
			continue
		}
		return false
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}
