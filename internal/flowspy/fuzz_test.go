package flowspy

import "testing"

// FuzzPayload gives the parsers what any program may send or receive.
func FuzzPayload(f *testing.F) {
	f.Add([]byte("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n"))
	f.Add([]byte("\x00\x01\x81\x80\x00\x01\x00\x01\x00\x00\x00\x00\x01a\x00\x00\x01\x00\x01\xc0\x0c\x00\x01\x00\x01\x00\x00\x00\x3c\x00\x04\x7f\x00\x00\x01"))
	f.Add([]byte("\x16\x03\x01\x00\x3a\x01\x00\x00\x36\x03\x03" + "0123456789abcdef0123456789abcdef" + "\x00\x00\x02\x13\x01\x01\x00\x00\x0b\x00\x00\x00\x07\x00\x05\x00\x00\x02a."))
	f.Fuzz(func(t *testing.T, in []byte) {
		if name, ok := ParseDNSQuery(in); ok && name == "" {
			t.Error("DNS query without a name")
		}
		if _, addrs, ok := ParseDNSAnswer(in); ok {
			for _, a := range addrs {
				if !a.IsValid() {
					t.Error("invalid address in a DNS answer")
				}
			}
		}
		ParseTLSSNI(in)
		ParseHTTPHost(in)
	})
}
