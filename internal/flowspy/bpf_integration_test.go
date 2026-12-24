//go:build linux

package flowspy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cilium/ebpf"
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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

	ln, err := net.Listen("tcp4", ownAddress(t)+":0")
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

	waitAttached(t, src)
	conn, err := net.Dial("tcp4", ln.Addr().String())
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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

	ln, err := net.Listen("tcp4", ownAddress(t)+":0")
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

	waitAttached(t, src)
	conn, err := net.Dial("tcp4", ln.Addr().String())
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
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ln, err := net.Listen("tcp4", ownAddress(t)+":0")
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
	waitAttached(t, src)
	cmd := exec.CommandContext(ctx, "bash", "-c", fmt.Sprintf("echo hello > /dev/tcp/%s/%d", ownAddress(t), ln.Addr().(*net.TCPAddr).Port))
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

func TestBPFSourceIntegrationScope(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	block := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- src.Run(ctx, func(SocketEvent) { <-block }) }()
	waitAttached(t, src)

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

// waitAttached waits until the source sees everything, which some kernels need
// seconds for.
func waitAttached(t *testing.T, src Source) {
	t.Helper()
	s := src.(*bpfSource)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		attached := len(s.links) > 0
		s.mu.Unlock()
		if attached {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("not attached")
		}
	}
}

// ownAddress is one that connects to this machine, but isn't a loopback one.
func ownAddress(t *testing.T) string {
	t.Helper()
	conn, err := net.Dial("udp4", "192.0.2.1:9") // sends nothing
	if err != nil {
		t.Skipf("needs a network: %v", err)
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String()
}

// Programs can send faster than anyone can read about it.
func TestBPFSourceIntegrationCountsAllBytes(t *testing.T) {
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
	ln, err := net.Listen("tcp4", ownAddress(t)+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(io.Discard, conn)
			}()
		}
	}()
	port := uint16(ln.Addr().(*net.TCPAddr).Port)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	busy := make(chan struct{})
	const connections, writes, size = 3, 5000, 10
	var bytes, packets, local int64
	closed := 0
	done := make(chan error, 1)
	go func() {
		done <- src.Run(ctx, func(ev SocketEvent) {
			<-busy
			if ev.RemoteAddr.Addr().IsLoopback() && ev.Kind == EventSend {
				local++
			}
			if ev.RemoteAddr.Port() != port {
				return
			}
			switch ev.Kind {
			case EventSend:
				bytes += ev.Bytes
				packets += ev.Packets
			case EventClose:
				closed++ // twice if the first look at all sockets saw it too
			}
			if closed >= connections && packets >= connections*writes {
				cancel()
			}
		})
	}()
	waitAttached(t, src)
	noise, err := net.Dial("udp4", "127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	defer noise.Close()
	for range connections {
		conn, err := net.Dial("tcp4", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		for range writes {
			if _, err := conn.Write(make([]byte, size)); err != nil {
				t.Fatal(err)
			}
			noise.Write([]byte("x"))
		}
		conn.Close()
	}
	close(busy)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if closed < connections || bytes != connections*writes*size || packets != connections*writes {
		t.Errorf("%d connections closed after %d bytes in %d packets", closed, bytes, packets)
	}
	if lost, _ := src.(LossCounter).Lost(); lost != 0 {
		t.Errorf("%d events lost", lost)
	}
	if local != 0 {
		t.Errorf("%d events for traffic within the machine", local)
	}
}

// Connections that there is no room for must not push out others unnoticed.
func TestBPFSourceIntegrationTooManyConnections(t *testing.T) {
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
	flows := src.objs.FlowState
	keys := make([]bpfFlowKey, flows.MaxEntries())
	values := make([]bpfFlow, len(keys))
	for i := range keys {
		keys[i].Pid = uint32(i + 1)
		values[i] = bpfFlow{Born: 1, Last: uint64(monotonicNowNS())}
		if i%2 == 0 {
			values[i].Last -= uint64(time.Minute)
		}
	}
	if _, err := flows.BatchUpdate(keys, values, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- src.Run(ctx, func(SocketEvent) {}) }()
	waitAttached(t, src)
	server, err := net.ListenPacket("udp4", ownAddress(t)+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	conn, err := net.Dial("udp4", server.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if lost, _ := src.Lost(); lost == 0 {
		t.Error("loss not counted")
	}

	// Idle ones make room soon, because their totals were read.
	time.Sleep(2 * sweepEvery)
	before, _ := src.Lost()
	if _, err := conn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if lost, _ := src.Lost(); lost != before {
		t.Error("still no room")
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// Traffic can go on between reading the totals and removing them.
func TestBPFSourceIntegrationRemovesLatestTotals(t *testing.T) {
	if os.Getenv("AICAPTURE_BPF_INTEGRATION") != "1" {
		t.Skip("set AICAPTURE_BPF_INTEGRATION=1 with root and BTF to run")
	}
	opened, err := NewBPFSource()
	if err != nil {
		t.Fatal(err)
	}
	src := opened.(*bpfSource)
	defer src.Close()
	m := src.objs.FlowState
	key := bpfFlowKey{Pid: 1}
	flows := map[bpfFlowKey]bpfFlow{key: totals(1, 10, 0)}
	if err := m.Put(key, totals(1, 30, 0)); err != nil {
		t.Fatal(err)
	}
	removeFlow(m, key, flows)
	if got := flows[key].BytesOut; got != 30 {
		t.Errorf("%d bytes, want 30", got)
	}
	var left bpfFlow
	if err := m.Lookup(key, &left); !errors.Is(err, ebpf.ErrKeyNotExist) {
		t.Errorf("still there: %v", err)
	}
}
