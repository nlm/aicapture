package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

func TestRunWatchWritesRows(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t0 := time.Now().Add(-time.Second)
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
	ctx, cancel := context.WithCancel(context.Background())
	fake := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		records <- reqRec
		records <- respRec
		cancel()
		<-runCtx.Done()
		return nil
	})
	var out bytes.Buffer
	if err := runWatch(ctx, config.Defaults(), st, fake, &out); err != nil {
		t.Fatalf("runWatch = %v", err)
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

	st2, err := store.Open(filepath.Join(t.TempDir(), "watch2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	fatal := supervisorFn(func(runCtx context.Context, records chan<- ecapture.Record) error {
		return errors.New("boom")
	})
	var out2 bytes.Buffer
	err = runWatch(context.Background(), config.Defaults(), st2, fatal, &out2)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected propagated error, got %v", err)
	}
}

func TestWatchCommandFailsWithDoctorHint(t *testing.T) {
	bin := writeFakeEcapture(t, "ecapture", "if [ \"$1\" = \"--help\" ]; then echo '--text-raw --text-source pcapng'; exit 0; fi\nexit 1\n")
	cfgPath := writeCLIConfig(t, "ecapture_bin = \""+bin+"\"\n")
	dbPath := filepath.Join(t.TempDir(), "watch.db")
	var stdout, stderr bytes.Buffer
	code := Run([]string{"watch", "--config", cfgPath, "--db", dbPath}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("watch exit=%d stderr=%q", code, stderr.String())
	}
	for _, want := range []string{"exited during startup", "aicapture doctor"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("watch stderr missing %q: %q", want, stderr.String())
		}
	}
}
