package trafficsink

import (
	"encoding/json"
	"time"

	"github.com/nlm/aicapture/internal/jsonl"
	"github.com/nlm/aicapture/internal/live"
)

const Schema = "aicapture.traffic.v1"

type flowJSON struct {
	Schema           string   `json:"schema"`
	FlowID           string   `json:"flow_id"`
	Agent            string   `json:"agent"`
	PID              int64    `json:"pid"`
	Comm             string   `json:"comm"`
	Cgroup           string   `json:"cgroup"`
	Protocol         string   `json:"protocol"`
	LocalAddr        string   `json:"local_addr"`
	RemoteAddr       string   `json:"remote_addr"`
	Host             string   `json:"host"`
	HostSource       string   `json:"host_source"`
	DNSNames         []string `json:"dns_names"`
	FirstSeenMS      int64    `json:"first_seen_ms"`
	LastSeenMS       int64    `json:"last_seen_ms"`
	BytesOut         int64    `json:"bytes_out"`
	BytesIn          int64    `json:"bytes_in"`
	PacketsOut       int64    `json:"packets_out"`
	PacketsIn        int64    `json:"packets_in"`
	Classification   string   `json:"classification"`
	InferenceDecoded bool     `json:"inference_decoded"`
	ChildProcess     string   `json:"child_process"`
	Destination      string   `json:"destination"`
}

func unixMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func Encode(f live.Flow) ([]byte, error) {
	dnsNames := f.DNSNames
	if dnsNames == nil {
		dnsNames = []string{}
	}
	return json.Marshal(flowJSON{
		Schema:           Schema,
		FlowID:           f.FlowID,
		Agent:            f.Agent,
		PID:              f.PID,
		Comm:             f.Comm,
		Cgroup:           f.Cgroup,
		Protocol:         f.Protocol,
		LocalAddr:        f.LocalAddr,
		RemoteAddr:       f.RemoteAddr,
		Host:             f.Host,
		HostSource:       f.HostSource,
		DNSNames:         dnsNames,
		FirstSeenMS:      unixMillis(f.FirstSeen),
		LastSeenMS:       unixMillis(f.LastSeen),
		BytesOut:         f.BytesOut,
		BytesIn:          f.BytesIn,
		PacketsOut:       f.PacketsOut,
		PacketsIn:        f.PacketsIn,
		Classification:   f.Classification,
		InferenceDecoded: f.InferenceDecoded,
		ChildProcess:     f.ChildProcess,
		Destination:      f.Destination,
	})
}

// Line is for a [jsonl.Writer].
func Line(f live.Flow) jsonl.Line {
	return func() ([]byte, error) { return Encode(f) }
}
