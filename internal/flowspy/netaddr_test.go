//go:build linux

package flowspy

import "testing"

func TestAddrFromBPFUnmapsIPv4Mapped(t *testing.T) {
	var b [16]uint8
	b[10], b[11] = 0xff, 0xff
	b[12], b[13], b[14], b[15] = 1, 2, 3, 4
	addr, ok := addrFromBPF(10, b)
	if !ok || addr.String() != "1.2.3.4" || !addr.Is4() {
		t.Fatalf("addrFromBPF mapped = %v %v", addr, ok)
	}
	addr, ok = addrFromBPF(2, b)
	if !ok || addr.String() != "0.0.0.0" {
		t.Fatalf("addrFromBPF v4 = %v %v", addr, ok)
	}
}

func TestParseProcAddrUnmapsIPv4Mapped(t *testing.T) {
	// /proc/net/tcp6 shows ::ffff:1.2.3.4:443 with each 32-bit word in
	// host byte order, i.e. reversed within each 4-byte group.
	ap, ok := parseProcAddr("0000000000000000FFFF000004030201:01BB")
	if !ok || ap.String() != "1.2.3.4:443" || !ap.Addr().Is4() {
		t.Fatalf("parseProcAddr mapped = %v %v", ap, ok)
	}
}
