//go:build linux

package flowspy

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBPFSourceRequiresBTF(t *testing.T) {
	_, err := newBPFSource(filepath.Join(t.TempDir(), "missing-btf"))
	if err == nil {
		t.Fatal("newBPFSource with missing BTF path succeeded")
	}
	if !strings.Contains(strings.ToUpper(err.Error()), "BTF") {
		t.Fatalf("error %q does not mention BTF", err)
	}
}

func TestBPFSourceIntegration(t *testing.T) {
	if os.Getenv("AICAPTURE_BPF_INTEGRATION") != "1" {
		t.Skip("set AICAPTURE_BPF_INTEGRATION=1 with root and BTF to run")
	}
	src, err := NewBPFSource()
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := src.SetScope([]int64{int64(os.Getpid())}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	if err := src.Run(ctx, func(SocketEvent) {}); err != nil {
		t.Fatalf("Run returned error on timeout: %v", err)
	}
}

func TestBPFSourceIntegrationCapturesTCPFlow(t *testing.T) {
	if os.Getenv("AICAPTURE_BPF_INTEGRATION") != "1" {
		t.Skip("set AICAPTURE_BPF_INTEGRATION=1 with root and BTF to run")
	}
	src, err := NewBPFSource()
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	pid := int64(os.Getpid())
	if err := src.SetScope([]int64{pid}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	events := make(chan SocketEvent, 256)
	done := make(chan error, 1)
	go func() {
		done <- src.Run(ctx, func(ev SocketEvent) {
			select {
			case events <- ev:
			default:
			}
		})
	}()

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 256)
		_, _ = conn.Read(buf)
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"))
	}()

	// Allow the source goroutine to attach its BPF programs before generating traffic.
	time.Sleep(150 * time.Millisecond)
	conn, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	payload := "GET / HTTP/1.1\r\nHost: integration.test\r\n\r\n"
	if _, err := conn.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(io.LimitReader(conn, 64))
	time.Sleep(100 * time.Millisecond)
	_ = conn.Close()
	<-serverDone

	var gotOpen, gotSend, gotRecv, gotClose, gotHost bool
	deadline := time.After(2 * time.Second)
	for !(gotOpen && gotSend && gotRecv && gotClose && gotHost) {
		select {
		case ev := <-events:
			if ev.PID != pid || ev.Protocol != "tcp" {
				continue
			}
			if ev.RemoteAddr.Port() != uint16(port) && ev.LocalAddr.Port() != uint16(port) {
				continue
			}
			switch ev.Kind {
			case EventOpen:
				gotOpen = true
			case EventSend:
				gotSend = true
				if strings.Contains(string(ev.Payload), "Host: integration.test") {
					gotHost = true
				}
			case EventRecv:
				gotRecv = true
			case EventClose:
				gotClose = true
			}
		case <-deadline:
			t.Fatalf("missing events: open=%v send=%v recv=%v close=%v host=%v", gotOpen, gotSend, gotRecv, gotClose, gotHost)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned error on cancellation: %v", err)
	}
}

func TestBPFSourceIntegrationCapturesWritevPayload(t *testing.T) {
	if os.Getenv("AICAPTURE_BPF_INTEGRATION") != "1" {
		t.Skip("set AICAPTURE_BPF_INTEGRATION=1 with root and BTF to run")
	}
	src, err := NewBPFSource()
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	pid := int64(os.Getpid())
	if err := src.SetScope([]int64{pid}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	events := make(chan SocketEvent, 256)
	done := make(chan error, 1)
	go func() {
		done <- src.Run(ctx, func(ev SocketEvent) {
			select {
			case events <- ev:
			default:
			}
		})
	}()

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 256)
		_, _ = conn.Read(buf)
	}()

	// Allow the source goroutine to attach its BPF programs before generating traffic.
	time.Sleep(150 * time.Millisecond)
	conn, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	// net.Buffers writes through writev with two iovecs, exercising ITER_IOVEC
	// and the kernel-side iovec array read. The first segment carries the full
	// host header so a successful payload copy proves that array was read.
	bufs := net.Buffers{
		[]byte("GET / HTTP/1.1\r\nHost: writev.test\r\n\r\n"),
		[]byte("second-segment"),
	}
	if _, err := bufs.WriteTo(conn); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	_ = conn.Close()
	<-serverDone

	var gotSend, gotHost bool
	deadline := time.After(2 * time.Second)
	for !(gotSend && gotHost) {
		select {
		case ev := <-events:
			if ev.PID != pid || ev.Protocol != "tcp" {
				continue
			}
			if ev.RemoteAddr.Port() != uint16(port) {
				continue
			}
			if ev.Kind == EventSend {
				gotSend = true
				if strings.Contains(string(ev.Payload), "Host: writev.test") {
					gotHost = true
				}
			}
		case <-deadline:
			t.Fatalf("missing writev payload: send=%v host=%v", gotSend, gotHost)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned error on cancellation: %v", err)
	}
}

func TestParseProcAddr(t *testing.T) {
	tests := []struct {
		in   string
		want string
		ok   bool
	}{
		{"0100007F:0035", "127.0.0.1:53", true},
		{"00000000000000000000000001000000:01BB", "[::1]:443", true},
		{"0100007F", "", false},
		{"zzzz:0035", "", false},
	}
	for _, tc := range tests {
		got, ok := parseProcAddr(tc.in)
		if ok != tc.ok {
			t.Errorf("parseProcAddr(%q) ok=%v, want %v", tc.in, ok, tc.ok)
			continue
		}
		if ok && got.String() != tc.want {
			t.Errorf("parseProcAddr(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestParseSocketInode(t *testing.T) {
	if inode, ok := parseSocketInode("socket:[12345]"); !ok || inode != 12345 {
		t.Fatalf("parseSocketInode = %d, %v", inode, ok)
	}
	if _, ok := parseSocketInode("pipe:[12345]"); ok {
		t.Fatal("parseSocketInode accepted a pipe inode")
	}
}

// A child that connects right away used to be missed, or at least the first
// bytes with the host name.
func TestBPFSourceIntegrationSeesChildrenAtOnce(t *testing.T) {
	if os.Getenv("AICAPTURE_BPF_INTEGRATION") != "1" {
		t.Skip("set AICAPTURE_BPF_INTEGRATION=1 with root and BTF to run")
	}
	src, err := NewBPFSource()
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := src.SetScope([]int64{int64(os.Getpid())}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	seen := make(chan int64, 16)
	go src.Run(ctx, func(ev SocketEvent) {
		if ev.Kind == EventSend && string(ev.Payload) == "hello\n" {
			seen <- ev.PID
		}
	})
	go func() {
		for ctx.Err() == nil {
			select {
			case <-src.(ExecNotifier).Execs():
			case <-ctx.Done():
			}
		}
	}()
	time.Sleep(150 * time.Millisecond)
	cmd := exec.CommandContext(ctx, "bash", "-c", fmt.Sprintf("echo hello > /dev/tcp/127.0.0.1/%d", ln.Addr().(*net.TCPAddr).Port))
	if err := cmd.Run(); err != nil {
		t.Skipf("needs bash: %v", err)
	}
	select {
	case pid := <-seen:
		if pid != int64(cmd.Process.Pid) {
			t.Fatalf("pid %d, want %d", pid, cmd.Process.Pid)
		}
	case <-ctx.Done():
		t.Fatal("not seen")
	}
}

func TestBPFSourceIntegrationScopeAndLosses(t *testing.T) {
	if os.Getenv("AICAPTURE_BPF_INTEGRATION") != "1" {
		t.Skip("set AICAPTURE_BPF_INTEGRATION=1 with root and BTF to run")
	}
	opened, err := NewBPFSource()
	if err != nil {
		t.Fatal(err)
	}
	src := opened.(*bpfSource)
	defer src.Close()
	if err := src.SetScope([]int64{int64(os.Getpid())}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	block := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- src.Run(ctx, func(SocketEvent) { <-block }) }()
	time.Sleep(200 * time.Millisecond)

	// Finished children don't stay in the list.
	for range 20 {
		if err := exec.CommandContext(ctx, "true").Run(); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	count := 0
	var pid uint32
	var one uint8
	for iter := src.objs.ScopePids.Iterate(); iter.Next(&pid, &one); {
		count++
	}
	if count != 1 {
		t.Errorf("%d processes in scope", count)
	}

	// Nobody reads, so the buffer fills up.
	conn, err := net.Dial("udp4", "127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for range 5000 {
		conn.Write([]byte("x"))
	}
	if events, _ := src.Lost(); events == 0 {
		t.Error("no losses counted")
	}

	// More processes than fit are not an error.
	pids := make([]int64, 40000)
	for i := range pids {
		pids[i] = int64(i + 1)
	}
	if err := src.SetScope(pids); err != nil {
		t.Errorf("full list: %v", err)
	}
	if _, processes := src.Lost(); processes == 0 {
		t.Error("unwatched processes not counted")
	}
	close(block)
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}
