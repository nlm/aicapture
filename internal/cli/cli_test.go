package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

func TestRunReportJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(metrics.Record{
		ExchangeID: "e1", StartedAt: time.Now().Add(-time.Hour), Finished: true,
		Provider: "openai", Model: "gpt-4o-mini", Stream: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := Run([]string{"report", "--db", path, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("json: %v\n%s", err, stdout.String())
	}
	if _, ok := doc["groups"]; !ok {
		t.Fatalf("missing groups: %s", stdout.String())
	}
}

func TestRunUnknownSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"bogus"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit=%d, want 2", code)
	}
	if !strings.Contains(strings.ToLower(stderr.String()), "usage") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}
