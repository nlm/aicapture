package pipeline

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/ecapture"
	"github.com/nlm/aicapture/internal/httpstream"
	"github.com/nlm/aicapture/internal/live"
	"github.com/nlm/aicapture/internal/metrics"
)

// Losing one chunk used to leave every later request on the connection
// unfinished.
func TestLostChunkOnlyAffectsItsOwnRequest(t *testing.T) {
	var done []metrics.Record
	var ops []live.OpEvent
	opts := pipelineOptions()
	opts.Attribute = func(_ int64, pname string) string { return pname }
	opts.OnRecord = func(r metrics.Record) { done = append(done, r) }
	opts.OnOps = func(e live.OpEvent) { ops = append(ops, e) }
	p := NewPipeline(opts)
	at := time.Unix(1000, 0)
	offsets := map[string]uint64{}
	send := func(dir, data string, drop int) {
		for i := 0; len(data) > 0; i++ {
			chunk := data[:min(60, len(data))]
			data = data[len(chunk):]
			at = at.Add(time.Millisecond)
			if i != drop {
				p.HandleRecord(ecapture.Record{Kind: "stream_chunk", Time: at, ConnectionID: "c", Direction: dir, Offset: offsets[dir], Data: []byte(chunk), PID: 1, PName: "crush"})
			}
			offsets[dir] += uint64(len(chunk))
		}
	}
	for i := range 3 {
		drop := -1
		if i == 0 {
			drop = 1
		}
		req := `{"model":"m"}`
		resp := `{"model":"m","choices":[{"message":{"content":"hello there"}}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`
		send("request", fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Length: %d\r\n\r\n%s", len(req), req), -1)
		send("response", fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(resp), resp), drop)
		at = at.Add(3 * time.Second)
	}
	p.Sweep(at)
	if len(done) != 3 {
		t.Fatalf("finished %d of 3 requests", len(done))
	}
	for i, r := range done {
		if lost := r.CaptureError != ""; lost != (i == 0) || r.Error != "" {
			t.Fatalf("request %d: Error %q CaptureError %q", i, r.Error, r.CaptureError)
		}
	}
	if len(ops) != 0 {
		t.Fatalf("ops before the rollup = %+v", ops)
	}
	p.Close()
	if len(ops) != 1 || ops[0].Code != "data_lost" || ops[0].Count != 1 || !strings.Contains(ops[0].Message, "60 bytes") || ops[0].Bytes != 60 || ops[0].Agent != "crush" {
		t.Fatalf("ops = %+v", ops)
	}
}

func TestUnreadableConnectionWarningQuotesProcessName(t *testing.T) {
	var ops []live.OpEvent
	opts := pipelineOptions()
	opts.OnOps = func(e live.OpEvent) { ops = append(ops, e) }
	NewPipeline(opts).handleEvent(httpstream.Event{Kind: httpstream.EventGap, Err: httpstream.ErrDataLost, PName: "a\x1b[2J"})
	if len(ops) != 1 || strings.Contains(ops[0].Message, "\x1b") {
		t.Fatalf("ops = %+v", ops)
	}
}
