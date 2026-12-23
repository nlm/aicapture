package ecapture

import (
	"bytes"
	"testing"
)

func FuzzParser(f *testing.F) {
	const header = `[2026-01-01T10:00:00Z] http client_to_server 10.0.0.1:1000 -> 10.0.0.2:443 pid=1 pname="a b" connection="c" kind=stream_chunk offset=0 end=false length=2 encoding=hex metadata={"a":{"b":1}}`
	f.Add([]byte(header + "\n6869\n"))
	f.Add([]byte("[log_type=1] " + header + "\n\nzz\n" + header + "\n6869\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		p := NewParser(bytes.NewReader(in))
		for {
			rec, err := p.Next()
			if err != nil {
				return
			}
			if len(rec.Data) != int(rec.Length) || rec.ConnectionID == "" {
				t.Fatalf("invalid record: %+v", rec)
			}
		}
	})
}
