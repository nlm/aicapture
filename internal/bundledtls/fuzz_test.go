package bundledtls

import "testing"

// FuzzLocate searches crafted programs. Any user can name a program like an
// agent, and aicapture reads it as root.
func FuzzLocate(f *testing.F) {
	for _, pie := range []bool{false, true} {
		p := program{pie: pie}
		source := p.str("/ssl/ssl_lib.cc")
		helper := p.fn(source, []uint32{215, 226})
		p.fn(source, []uint32{66}, helper)
		p.fn(source, []uint32{66, 226})
		f.Add(p.strings, p.code)
	}
	f.Fuzz(func(t *testing.T, strings, code []byte) {
		p := program{strings: strings, code: code}
		targets, err := locate(p.segments())
		if (err == nil) != (len(targets) > 0) {
			t.Fatalf("%d targets, error %v", len(targets), err)
		}
		for _, target := range targets {
			for _, at := range []uint64{target.Read, target.Write} {
				if at < codeOffset || at >= codeOffset+uint64(len(code)) {
					t.Fatalf("offset %#x is outside the code", at)
				}
			}
		}
	})
}
