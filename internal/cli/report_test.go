package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"aicapture/internal/store"
)

func ptrF(v float64) *float64 { return &v }

func TestParseSince(t *testing.T) {
	cases := map[string]time.Duration{
		"24h": 24 * time.Hour,
		"7d":  7 * 24 * time.Hour,
		"90m": 90 * time.Minute,
	}
	for in, want := range cases {
		got, err := ParseSince(in)
		if err != nil || got != want {
			t.Fatalf("ParseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := ParseSince("x"); err == nil {
		t.Fatal("ParseSince(x) should fail")
	}
	if _, err := ParseSince(""); err == nil {
		t.Fatal("ParseSince(\"\") should fail")
	}
}

func TestFormatReport(t *testing.T) {
	groups := []store.AggregateRow{
		{
			Provider: "openai", Model: "gpt-4o-mini", Stream: true, Count: 2,
			TTFTP50: ptrF(310), TTFTP95: ptrF(680), TotalP50: ptrF(500), TotalP95: ptrF(700),
			TPSP50: ptrF(30), GapP50: ptrF(20), GapP95: ptrF(80), InputTokens: 20, OutputTokens: 6,
		},
		{
			Provider: "anthropic", Model: "claude-sonnet", Stream: false, Count: 1,
			TotalP50: ptrF(400), TotalP95: ptrF(400), InputTokens: 12, OutputTokens: 7,
		},
	}
	var buf bytes.Buffer
	if err := FormatReport(groups, nil, ReportOptions{Since: 24 * time.Hour}, &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	header := "provider model stream count err% ttft_p50 ttft_p95 total_p50 total_p95 tps_p50 gap_p50 gap_p95 input_tok output_tok"
	if !strings.Contains(out, header) {
		t.Fatalf("missing header:\n%s", out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("want header+sep+2 rows, got %d lines:\n%s", len(lines), out)
	}
	if !strings.Contains(out, "gpt-4o-mini") || !strings.Contains(out, "claude-sonnet") || !strings.Contains(out, "310ms") || !strings.Contains(out, "680ms") {
		t.Fatalf("missing row content:\n%s", out)
	}
	var nonstream string
	for _, line := range lines {
		if strings.Contains(line, "claude-sonnet") {
			nonstream = line
		}
	}
	fields := strings.Fields(nonstream)
	if len(fields) < 7 || fields[5] != "-" || fields[6] != "-" {
		t.Fatalf("non-stream nil TTFT should render '-': %q", nonstream)
	}

	ops := []store.OpEvent{{Time: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC), Level: "warn", Probe: "pipeline", Code: "unparsed", Message: "unparsed: transport", Count: 1}}
	buf.Reset()
	if err := FormatReport(groups, ops, ReportOptions{Since: 24 * time.Hour, IncludeOps: true}, &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "unparsed") || !strings.Contains(buf.String(), "pipeline") {
		t.Fatalf("ops lines missing:\n%s", buf.String())
	}
}

func TestReportJSON(t *testing.T) {
	groups := []store.AggregateRow{{Provider: "openai", Model: "gpt-4o-mini", Stream: true, Count: 1, TTFTP50: ptrF(300)}}
	out, err := ReportJSON(groups, nil, ReportOptions{Since: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["since_ms"]; !ok {
		t.Fatalf("missing since_ms: %s", out)
	}
	if _, ok := doc["groups"]; !ok {
		t.Fatalf("missing groups: %s", out)
	}
	if _, ok := doc["ops"]; ok {
		t.Fatalf("ops should be absent when IncludeOps false: %s", out)
	}
	out, err = ReportJSON(groups, []store.OpEvent{{Time: time.Now(), Level: "info", Probe: "watch", Code: "heartbeat"}}, ReportOptions{Since: 24 * time.Hour, IncludeOps: true})
	if err != nil {
		t.Fatal(err)
	}
	doc = nil
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	ops, ok := doc["ops"].([]any)
	if !ok || len(ops) != 1 {
		t.Fatalf("ops should be present with IncludeOps true: %s", out)
	}
}
