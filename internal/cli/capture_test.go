package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aicapture/internal/config"
	"aicapture/internal/ecapture"
	"aicapture/internal/metrics"
	"aicapture/internal/store"
)

type supervisorFn func(ctx context.Context, records chan<- ecapture.Record) error

func (f supervisorFn) Run(ctx context.Context, records chan<- ecapture.Record) error {
	return f(ctx, records)
}

func TestFormatRequestLine(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	r := metrics.Record{
		StartedAt: t0, Provider: "openai", Model: "gpt-4o-mini", Stream: true, Status: 200,
		PName: "crush", PID: 42, TTFTMS: ptrF(300), TotalMS: ptrF(511),
		OutputTokens: int64Ptr(3), OutputTPS: ptrF(30),
	}
	line := FormatRequestLine(r)
	for _, want := range []string{"openai/gpt-4o-mini", "stream", "200", "ttft=300ms", "tok=3", "tok/s", "total=511ms", "crush[42]"} {
		if !strings.Contains(line, want) {
			t.Fatalf("line %q missing %q", line, want)
		}
	}
	r.Error = "http 429: rate limit"
	if line := FormatRequestLine(r); !strings.Contains(line, "error=") {
		t.Fatalf("error line missing error=: %q", line)
	}
}

func int64Ptr(v int64) *int64 { return &v }

func TestFormatOpsLine(t *testing.T) {
	at := time.Date(2026, 12, 19, 10, 2, 3, 0, time.UTC)
	line := formatOpsLine(at, "warn", "tls", "probe_log", "missing_connection_start")
	for _, want := range []string{"10:02:03", "warn", "tls", "probe_log", "missing_connection_start"} {
		if !strings.Contains(line, want) {
			t.Fatalf("line %q missing %q", line, want)
		}
	}
}

func exchangeRecords(t0 time.Time) (ecapture.Record, ecapture.Record) {
	reqBody := `{"model":"gpt-4o-mini","stream":true}`
	req := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: api.openai.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(reqBody), reqBody)
	sseData := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"
	done := "data: [DONE]\n\n"
	chunk := func(s string) string { return fmt.Sprintf("%x\r\n%s\r\n", len(s), s) }
	resp := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n" + chunk(sseData) + chunk(done) + "0\r\n\r\n"
	reqRec := ecapture.Record{
		Time: t0, ConnectionID: "c1", Direction: "request", Kind: "stream_chunk",
		Offset: 0, Length: uint32(len(req)), Data: []byte(req), PID: 42, PName: "crush",
	}
	respRec := ecapture.Record{
		Time: t0.Add(500 * time.Millisecond), ConnectionID: "c1", Direction: "response", Kind: "stream_chunk",
		Offset: 0, Length: uint32(len(resp)), Data: []byte(resp), PID: 42, PName: "crush",
	}
	return reqRec, respRec
}

func TestRunCaptureLoopWritesRows(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t0 := time.Now().Add(-time.Second)
	reqRec, respRec := exchangeRecords(t0)
	ctx, cancel := context.WithCancel(context.Background())
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		cancel()
		<-runCtx.Done()
		return nil
	})
	var out bytes.Buffer
	if err := runCaptureLoop(ctx, config.Defaults(), st, fake, newLineSink(&out), io.Discard); err != nil {
		t.Fatalf("runCaptureLoop = %v", err)
	}
	rows, err := st.ListRequests(store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !rows[0].Finished {
		t.Fatalf("rows = %+v", rows)
	}
	if !strings.Contains(out.String(), "api.openai.com/gpt-4o-mini") || !strings.Contains(out.String(), "ttft=") {
		t.Fatalf("out = %q", out.String())
	}

	st2, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	fatal := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		return errors.New("boom")
	})
	var out2 bytes.Buffer
	err = runCaptureLoop(context.Background(), config.Defaults(), st2, fatal, newLineSink(&out2), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected propagated error, got %v", err)
	}
}

func TestCaptureCommandFailsWithDoctorHint(t *testing.T) {
	bin := writeFakeEcapture(t, "ecapture", "case \"$*\" in *--help*) echo '--text-raw --text-source pcapng'; exit 0;; esac\nexit 1\n")
	cfgPath := writeCLIConfig(t, "ecapture_bin = \""+bin+"\"\n")
	dbPath := filepath.Join(t.TempDir(), "capture.db")
	var stdout, stderr bytes.Buffer
	code := Run([]string{"capture", "--config", cfgPath, "--db", dbPath}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("capture exit=%d stderr=%q", code, stderr.String())
	}
	for _, want := range []string{"exited during startup", "aicapture doctor"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("capture stderr missing %q: %q", want, stderr.String())
		}
	}
}

func TestCaptureSinkValidation(t *testing.T) {
	t.Setenv("AICAPTURE_DB", "")
	t.Setenv("LANGFUSE_HOST", "")
	t.Setenv("LANGFUSE_PUBLIC_KEY", "")
	t.Setenv("LANGFUSE_SECRET_KEY", "")

	var stdout, stderr bytes.Buffer
	if code := Run([]string{"capture", "--sink", "bogus"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "sink") {
		t.Fatalf("bogus sink exit=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"watch"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage:") || !strings.Contains(stderr.String(), "capture") || strings.Contains(stderr.String(), "watch") {
		t.Fatalf("watch command exit=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	noDB := filepath.Join(t.TempDir(), "json-should-not-exist.db")
	if code := Run([]string{"capture", "--sink", "json", "--db", noDB}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "--db") {
		t.Fatalf("json --db exit=%d stderr=%q", code, stderr.String())
	}
	if _, err := os.Stat(noDB); !os.IsNotExist(err) {
		t.Fatalf("json sink created DB file: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	noDB2 := filepath.Join(t.TempDir(), "langfuse-should-not-exist.db")
	cfgPath := writeCLIConfig(t, "sink = \"langfuse\"\ndb_path = \""+noDB2+"\"\n")
	code := Run([]string{"capture", "--config", cfgPath}, &stdout, &stderr)
	if code != 1 || (!strings.Contains(stderr.String(), "langfuse host") && !strings.Contains(stderr.String(), "LANGFUSE_PUBLIC_KEY")) {
		t.Fatalf("langfuse missing config exit=%d stderr=%q", code, stderr.String())
	}
	if _, err := os.Stat(noDB2); !os.IsNotExist(err) {
		t.Fatalf("langfuse sink created DB file: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	cfgSQLite := writeCLIConfig(t, "sink = \"sqlite\"\n")
	noDB3 := filepath.Join(t.TempDir(), "override-should-not-exist.db")
	if code := Run([]string{"capture", "--config", cfgSQLite, "--sink", "json", "--db", noDB3}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "--db") {
		t.Fatalf("sink override exit=%d stderr=%q", code, stderr.String())
	}
}

func TestCaptureLoopJSONSink(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t0 := time.Now().Add(-time.Second)
	reqRec, respRec := exchangeRecords(t0)
	ctx, cancel := context.WithCancel(context.Background())
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		cancel()
		<-runCtx.Done()
		return nil
	})
	var stdout, stderr bytes.Buffer
	sink := newJSONSink(&stdout, &stderr)
	if err := runCaptureLoop(ctx, config.Defaults(), st, fake, sink, &stderr); err != nil {
		t.Fatalf("runCaptureLoop = %v", err)
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("stdout lines = %d: %q (stderr=%q)", len(lines), stdout.String(), stderr.String())
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &obj); err != nil {
		t.Fatalf("stdout line not JSON: %v: %q", err, lines[0])
	}
	if obj["schema"] != "aicapture.request.v1" {
		t.Fatalf("schema = %v", obj["schema"])
	}
	if strings.TrimSpace(stderr.String()) != "" {
		t.Fatalf("unexpected stderr diagnostics: %q", stderr.String())
	}
}

func TestCaptureLoopLangfuseSink(t *testing.T) {
	batchCh := make(chan []string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Batch []struct {
				Type string `json:"type"`
			} `json:"batch"`
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("langfuse payload: %v", err)
		}
		types := make([]string, 0, len(payload.Batch))
		for _, ev := range payload.Batch {
			types = append(types, ev.Type)
		}
		batchCh <- types
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t0 := time.Now().Add(-time.Second)
	reqRec, respRec := exchangeRecords(t0)
	ctx, cancel := context.WithCancel(context.Background())
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		cancel()
		<-runCtx.Done()
		return nil
	})
	var stdout, stderr bytes.Buffer
	sink, err := newLangfuseSink(config.LangfuseSettings{Host: srv.URL, PublicKey: "pk", SecretKey: "sk"}, st, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if err := runCaptureLoop(ctx, config.Defaults(), st, fake, sink, &stderr); err != nil {
		t.Fatalf("runCaptureLoop = %v", err)
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case types := <-batchCh:
		if len(types) != 2 || types[0] != "trace-create" || types[1] != "generation-create" {
			t.Fatalf("batch types = %v", types)
		}
	case <-time.After(time.Second):
		t.Fatal("langfuse batch not received")
	}
	if strings.TrimSpace(stderr.String()) != "" {
		t.Fatalf("unexpected stderr diagnostics: %q", stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "" {
		t.Fatalf("langfuse sink wrote stdout: %q", stdout.String())
	}
}

func TestDoctorLangfuseHostFlag(t *testing.T) {
	t.Setenv("LANGFUSE_HOST", "https://env-host.example")
	t.Setenv("LANGFUSE_PUBLIC_KEY", "pk-secret")
	t.Setenv("LANGFUSE_SECRET_KEY", "sk-secret")
	bin := writeFakeEcapture(t, "ecapture", "case \"$*\" in *--help*) echo '--text-raw --text-source pcapng'; exit 0;; esac\nexit 0\n")
	cfgPath := writeCLIConfig(t, "sink = \"langfuse\"\necapture_bin = \""+bin+"\"\n")
	var stdout, stderr bytes.Buffer
	code := Run([]string{"doctor", "--config", cfgPath, "--langfuse-host", "https://flag-host.example"}, &stdout, &stderr)
	out := stdout.String()
	if code != 0 {
		t.Fatalf("doctor exit=%d stdout=%q stderr=%q", code, out, stderr.String())
	}
	if !strings.Contains(out, "OK langfuse:") || !strings.Contains(out, "https://flag-host.example") {
		t.Fatalf("doctor output missing langfuse flag host:\n%s", out)
	}
	for _, secret := range []string{"pk-secret", "sk-secret"} {
		if strings.Contains(out, secret) || strings.Contains(stderr.String(), secret) {
			t.Fatalf("doctor output leaked key %q:\n%s\n%s", secret, out, stderr.String())
		}
	}
}
