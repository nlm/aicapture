package trafficsink

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nlm/aicapture/internal/live"
)

func TestEncodeTrafficSchema(t *testing.T) {
	f := live.Flow{FlowID: "f1", Agent: "crush", PID: 42, Comm: "crush", Protocol: "tcp",
		LocalAddr: "10.0.0.2:5000", RemoteAddr: "140.82.112.25:443", Host: "api.anthropic.com",
		HostSource: "sni", DNSNames: nil, FirstSeen: time.Unix(100, 0), LastSeen: time.Unix(101, 0),
		BytesOut: 10, BytesIn: 20, PacketsOut: 1, PacketsIn: 2, Classification: live.ClassInference, InferenceDecoded: true}
	b, err := Encode(f)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["schema"] != Schema || doc["agent"] != "crush" || doc["host_source"] != "sni" ||
		doc["classification"] != "inference" || doc["inference_decoded"] != true ||
		doc["first_seen_ms"].(float64) != 100000 {
		t.Fatalf("unexpected doc: %s", b)
	}
	if _, ok := doc["dns_names"].([]any); !ok {
		t.Fatalf("dns_names must be an array: %s", b)
	}
}

var allJSONKeys = []string{
	"schema", "flow_id", "agent", "pid", "comm", "cgroup", "protocol",
	"local_addr", "remote_addr", "host", "host_source", "dns_names",
	"first_seen_ms", "last_seen_ms", "bytes_out", "bytes_in",
	"packets_out", "packets_in", "classification", "inference_decoded",
	"child_process", "destination",
}

func TestEncodeAllFieldsAndZeroValues(t *testing.T) {
	f := live.Flow{
		FlowID: "f2", Agent: "claude", PID: 7, Comm: "claude", Cgroup: "/user.slice",
		Protocol: "udp", LocalAddr: "10.0.0.2:53000", RemoteAddr: "1.1.1.1:443",
		Host: "cloudflare.example", HostSource: "dns", DNSNames: []string{"cloudflare.example"},
		FirstSeen: time.UnixMilli(1700000000123), LastSeen: time.UnixMilli(1700000001456),
		BytesOut: 100, BytesIn: 200, PacketsOut: 3, PacketsIn: 4,
		Classification: live.ClassOther, InferenceDecoded: false,
	}
	b, err := Encode(f)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "\n") {
		t.Fatalf("Encode returned newline: %q", b)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc) != len(allJSONKeys) {
		t.Fatalf("key count = %d, want %d: %s", len(doc), len(allJSONKeys), b)
	}
	for _, key := range allJSONKeys {
		if _, ok := doc[key]; !ok {
			t.Fatalf("missing key %q in %s", key, b)
		}
	}
	if doc["flow_id"] != "f2" || doc["pid"] != float64(7) || doc["cgroup"] != "/user.slice" ||
		doc["first_seen_ms"] != float64(1700000000123) || doc["last_seen_ms"] != float64(1700000001456) ||
		doc["bytes_out"] != float64(100) || doc["packets_in"] != float64(4) ||
		doc["classification"] != "other" || doc["inference_decoded"] != false {
		t.Fatalf("unexpected doc: %s", b)
	}
	names, ok := doc["dns_names"].([]any)
	if !ok || len(names) != 1 || names[0] != "cloudflare.example" {
		t.Fatalf("dns_names = %v, want [cloudflare.example]", doc["dns_names"])
	}

	zero, err := Encode(live.Flow{})
	if err != nil {
		t.Fatal(err)
	}
	var zdoc map[string]any
	if err := json.Unmarshal(zero, &zdoc); err != nil {
		t.Fatal(err)
	}
	if zdoc["first_seen_ms"] != float64(0) || zdoc["last_seen_ms"] != float64(0) {
		t.Fatalf("zero timestamps = %v %v, want 0 0", zdoc["first_seen_ms"], zdoc["last_seen_ms"])
	}
	if znames, ok := zdoc["dns_names"].([]any); !ok || len(znames) != 0 {
		t.Fatalf("zero dns_names = %v, want []", zdoc["dns_names"])
	}
}
