package pipeline

import (
	"testing"
	"time"

	"aicapture/internal/ecapture"
)

func TestPipelineCapturesExternalFlows(t *testing.T) {
	st := newTestStore(t)
	p := NewPipeline(st, pipelineOptions())
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	req := "GET /v1/ping HTTP/1.1\r\nHost: telemetry.example.com\r\nContent-Length: 0\r\n\r\n"
	resp := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
	stream := rawRecord(t0, "c9", "request", 0, []byte(req)) +
		rawRecord(t0.Add(50*time.Millisecond), "c9", "response", 0, []byte(resp))
	feedStream(t, p, stream)
	flows, err := st.ListExternalFlows(t0.Add(-time.Hour), 10)
	if err != nil || len(flows) != 1 {
		t.Fatalf("flows = %+v err=%v", flows, err)
	}
	f := flows[0]
	if f.Host != "telemetry.example.com" || f.PName != "crush" || f.PID != 42 ||
		f.RemoteAddr != "1.2.3.4:443" || f.LocalAddr != "10.0.0.2:55555" ||
		f.Requests != 1 || f.BytesOut <= 0 || f.BytesIn <= 0 {
		t.Fatalf("unexpected flow: %+v", f)
	}
}

func TestPipelineFlowProbeAndUnparsedFlag(t *testing.T) {
	st := newTestStore(t)
	p := NewPipeline(st, pipelineOptions())
	t0 := time.Date(2026, 12, 20, 12, 1, 0, 0, time.UTC)
	rec := ecapture.Record{
		Time: t0, Probe: "gotls:/usr/bin/crush", Proto: "tls", Direction: "request",
		SrcIP: "10.0.0.2", SrcPort: 55555, DstIP: "198.51.100.7", DstPort: 8443,
		PID: 99, PName: "crush", ConnectionID: "u9", Kind: "stream_chunk",
		Length: 4, Data: []byte{0x00, 0x01, 0x02, 0x03},
	}
	p.HandleRecord(rec)
	flows, err := st.ListExternalFlows(time.Time{}, 10)
	if err != nil || len(flows) != 1 {
		t.Fatalf("flows = %+v err=%v", flows, err)
	}
	f := flows[0]
	if f.Probe != "gotls:/usr/bin/crush" || !f.Unparsed || f.Errors == 0 ||
		f.RemoteAddr != "198.51.100.7:8443" || f.BytesOut != 4 {
		t.Fatalf("unexpected unparsed flow: %+v", f)
	}
}
