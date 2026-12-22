//go:build linux

package flowspy

//go:generate go run github.com/cilium/ebpf/cmd/bpf2go -go-package flowspy -tags linux -target bpfel -type event bpf bpf/trace.bpf.c

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/ringbuf"
	"github.com/cilium/ebpf/rlimit"
	"golang.org/x/sys/unix"
)

const (
	defaultBTFPath = "/sys/kernel/btf/vmlinux"

	bpfEventWake    = 5
	payloadCap      = 1024
	seedRescanEvery = 2 * time.Second
)

// BPFStatus reports the load/run state of a BPFSource.
type BPFStatus struct {
	Loaded bool
	Error  string
}

// bpfSource is an in-process CO-RE eBPF Source. Only processes listed in the
// kernel PID map populated by SetScope are observed.
type bpfSource struct {
	mu        sync.Mutex
	objs      *bpfObjects
	links     []link.Link
	reader    *ringbuf.Reader
	closed    bool
	running   bool
	scope     map[int64]struct{}
	refreshCh chan struct{}
	wakeCh    chan struct{}
	execCh    chan int64
	unwatched int64               // processes that didn't fit in the scope
	unlisted  map[uint32]struct{} // in the kernel's scope, but not in the last SetScope
	stopCh    chan struct{}
	status    BPFStatus

	seeded map[seedKey]seededSocket
}

// NewBPFSource loads the embedded CO-RE object and returns a process-scoped
// socket event Source.
func NewBPFSource() (Source, error) {
	return newBPFSource(defaultBTFPath)
}

// newBPFSource checks the kernel BTF path and loads the embedded BPF object.
func newBPFSource(btfPath string) (Source, error) {
	if err := checkKernelBTF(btfPath); err != nil {
		return nil, err
	}
	if err := rlimit.RemoveMemlock(); err != nil {
		return nil, fmt.Errorf("flow collector requires raising the memlock limit (root or CAP_BPF): %w", err)
	}
	objs := new(bpfObjects)
	if err := loadBpfObjects(objs, nil); err != nil {
		return nil, fmt.Errorf("flow collector BPF load failed (requires root or CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN, kernel BTF at %s): %w", btfPath, err)
	}
	return &bpfSource{
		objs:      objs,
		scope:     make(map[int64]struct{}),
		refreshCh: make(chan struct{}, 1),
		wakeCh:    make(chan struct{}, 1),
		execCh:    make(chan int64, 256),
		stopCh:    make(chan struct{}),
		status:    BPFStatus{Loaded: true},
		seeded:    make(map[seedKey]seededSocket),
	}, nil
}

func checkKernelBTF(btfPath string) error {
	f, err := os.Open(btfPath)
	if err != nil {
		return fmt.Errorf("flow collector requires kernel BTF at %s: %w", btfPath, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("flow collector requires readable kernel BTF at %s: %w", btfPath, err)
	}
	if fi.Size() == 0 {
		return fmt.Errorf("flow collector requires non-empty kernel BTF at %s", btfPath)
	}
	var head [4]byte
	if _, err := f.Read(head[:]); err != nil {
		return fmt.Errorf("flow collector requires readable kernel BTF at %s: %w", btfPath, err)
	}
	return nil
}

// Status returns the source load/run status.
func (s *bpfSource) Status() BPFStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *bpfSource) setError(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	s.status.Error = err.Error()
	s.mu.Unlock()
}

func (s *bpfSource) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// SetScope replaces the kernel PID map with pids. Only in-scope processes
// generate socket events.
func (s *bpfSource) SetScope(pids []int64) error {
	desired := make(map[uint32]struct{}, len(pids))
	for _, pid := range pids {
		if pid > 0 && pid <= math.MaxUint32 {
			desired[uint32(pid)] = struct{}{}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.objs == nil {
		return errors.New("flowspy: source closed")
	}

	existing := make(map[uint32]struct{})
	iter := s.objs.ScopePids.Iterate()
	var key uint32
	var val uint8
	for iter.Next(&key, &val) {
		existing[key] = struct{}{}
	}
	// The kernel removes finished processes meanwhile, which can cut this short.
	// What was missed is only added again, or removed the next time.
	if err := iter.Err(); err != nil && !errors.Is(err, ebpf.ErrIterationAborted) {
		return fmt.Errorf("flowspy: iterate scope pid map: %w", err)
	}
	unlisted := make(map[uint32]struct{})
	for k := range existing {
		if _, ok := desired[k]; ok {
			continue
		}
		// The kernel adds the children of agents by itself, maybe after pids
		// was put together. If so, they are in the next one.
		if _, again := s.unlisted[k]; !again && processExists(k) {
			unlisted[k] = struct{}{}
			continue
		}
		if err := s.objs.ScopePids.Delete(&k); err != nil && !errors.Is(err, ebpf.ErrKeyNotExist) {
			return fmt.Errorf("flowspy: remove pid %d from scope: %w", k, err)
		}
	}
	for k := range desired {
		if _, ok := existing[k]; ok {
			continue
		}
		k := k
		if err := s.addScopeLocked(k); err != nil {
			return err
		}
	}

	nextScope := make(map[int64]struct{}, len(desired))
	for k := range desired {
		nextScope[int64(k)] = struct{}{}
	}
	s.scope, s.unlisted = nextScope, unlisted
	select {
	case s.refreshCh <- struct{}{}:
	default:
	}
	return nil
}

// Wake reports scope-affecting wake events from the kernel (exec/exit).
func (s *bpfSource) Wake() <-chan struct{} {
	return s.wakeCh
}

// Execs reports the programs that were started outside the scope.
func (s *bpfSource) Execs() <-chan int64 { return s.execCh }

// AddScope adds a process until the next SetScope confirms or removes it.
func (s *bpfSource) AddScope(pid int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.objs == nil {
		return errors.New("flowspy: source closed")
	}
	if err := s.addScopeLocked(uint32(pid)); err != nil {
		return err
	}
	s.scope[pid] = struct{}{}
	return nil
}

// addScopeLocked counts processes that there is no room for. Watching the
// others goes on.
func (s *bpfSource) addScopeLocked(pid uint32) error {
	one := uint8(1)
	err := s.objs.ScopePids.Update(&pid, &one, ebpf.UpdateAny)
	if errors.Is(err, unix.E2BIG) {
		s.unwatched++
		return nil
	}
	if err != nil {
		return fmt.Errorf("flowspy: add pid %d to scope: %w", pid, err)
	}
	return nil
}

func processExists(pid uint32) bool {
	_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	return err == nil
}

// Lost returns the socket events, and the processes, missed so far.
func (s *bpfSource) Lost() (events, processes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.objs == nil {
		return 0, 0
	}
	var n [2]uint64
	for i := range n {
		if err := s.objs.Lost.Lookup(uint32(i), &n[i]); err != nil {
			return 0, 0
		}
	}
	return int64(n[0]), int64(n[1]) + s.unwatched
}

func (s *bpfSource) readExecs(reader *ringbuf.Reader) {
	for {
		rec, err := reader.Read()
		if err != nil {
			return // closed; SetScope still finds new agents
		}
		if len(rec.RawSample) < 8 {
			continue
		}
		select {
		case s.execCh <- int64(binary.NativeEndian.Uint64(rec.RawSample)):
		default:
		}
	}
}

func (s *bpfSource) notifyWake() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *bpfSource) scopeSnapshot() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	pids := make([]int64, 0, len(s.scope))
	for pid := range s.scope {
		pids = append(pids, pid)
	}
	return pids
}

// Close detaches programs and closes maps/ring buffer. It is idempotent.
func (s *bpfSource) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.stopCh)
	reader := s.reader
	s.reader = nil
	links := s.links
	s.links = nil
	objs := s.objs
	s.objs = nil
	s.mu.Unlock()

	var firstErr error
	if reader != nil {
		if err := reader.Close(); err != nil && !errors.Is(err, ringbuf.ErrClosed) && firstErr == nil {
			firstErr = err
		}
	}
	for _, l := range links {
		if l == nil {
			continue
		}
		if err := l.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if objs != nil {
		if err := objs.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

type bpfAttach struct {
	name    string
	prog    *ebpf.Program
	tpGroup string
	tpEvent string
}

func attachBPFPrograms(objs *bpfObjects) ([]link.Link, error) {
	attaches := []bpfAttach{
		{name: "tcp_connect", prog: objs.OnTcpConnect},
		{name: "tcp_sendmsg entry", prog: objs.OnTcpSendmsgEntry},
		{name: "tcp_sendmsg exit", prog: objs.OnTcpSendmsgExit},
		{name: "udp_sendmsg entry", prog: objs.OnUdpSendmsgEntry},
		{name: "udp_sendmsg exit", prog: objs.OnUdpSendmsgExit},
		{name: "udpv6_sendmsg entry", prog: objs.OnUdpv6SendmsgEntry},
		{name: "udpv6_sendmsg exit", prog: objs.OnUdpv6SendmsgExit},
		{name: "sock_recvmsg entry", prog: objs.OnSockRecvmsgEntry},
		{name: "sock_recvmsg exit", prog: objs.OnSockRecvmsgExit},
		{name: "__sock_release", prog: objs.OnSockRelease},
		{name: "sched_process_exec", prog: objs.OnSchedProcessExec, tpGroup: "sched", tpEvent: "sched_process_exec"},
		{name: "sched_process_free", prog: objs.OnSchedProcessFree},
		{name: "sched_process_exit", prog: objs.OnSchedProcessExit, tpGroup: "sched", tpEvent: "sched_process_exit"},
	}
	var links []link.Link
	for _, a := range attaches {
		if a.prog == nil {
			continue
		}
		var (
			l   link.Link
			err error
		)
		switch a.prog.Type() {
		case ebpf.Tracing:
			l, err = link.AttachTracing(link.TracingOptions{Program: a.prog})
		case ebpf.TracePoint:
			l, err = link.Tracepoint(a.tpGroup, a.tpEvent, a.prog, nil)
		default:
			err = fmt.Errorf("unsupported program type %s", a.prog.Type())
		}
		if err != nil {
			for _, prev := range links {
				_ = prev.Close()
			}
			return nil, fmt.Errorf("flow collector BPF attach to %s failed: %w", a.name, err)
		}
		links = append(links, l)
	}
	return links, nil
}

// Run attaches the programs, seeds already-open sockets for scoped PIDs, and
// emits decoded socket events until the context is canceled or Close is called.
func (s *bpfSource) Run(ctx context.Context, emit func(SocketEvent)) error {
	if emit == nil {
		emit = func(SocketEvent) {}
	}

	s.mu.Lock()
	if s.closed || s.objs == nil {
		s.mu.Unlock()
		return errors.New("flowspy: source closed")
	}
	if s.running {
		s.mu.Unlock()
		return errors.New("flowspy: source already running")
	}
	s.running = true
	reader, err := ringbuf.NewReader(s.objs.Events)
	if err != nil {
		s.running = false
		s.mu.Unlock()
		s.setError(err)
		return fmt.Errorf("flow collector open ring buffer: %w", err)
	}
	execReader, err := ringbuf.NewReader(s.objs.Execs)
	if err != nil {
		_ = reader.Close()
		s.running = false
		s.mu.Unlock()
		s.setError(err)
		return fmt.Errorf("flow collector open exec buffer: %w", err)
	}
	links, err := attachBPFPrograms(s.objs)
	if err != nil {
		_ = reader.Close()
		_ = execReader.Close()
		s.running = false
		s.mu.Unlock()
		s.setError(err)
		return err
	}
	s.reader = reader
	s.links = links
	s.seeded = make(map[seedKey]seededSocket)
	s.mu.Unlock()

	go s.readExecs(execReader)
	defer execReader.Close()
	runDone := make(chan struct{})
	defer func() {
		close(runDone)
		s.mu.Lock()
		rd := s.reader
		s.reader = nil
		lns := s.links
		s.links = nil
		s.running = false
		s.mu.Unlock()
		if rd != nil {
			_ = rd.Close()
		}
		for _, l := range lns {
			if l != nil {
				_ = l.Close()
			}
		}
	}()

	events := make(chan []byte, 256)
	readErr := make(chan error, 1)
	go func() {
		for {
			rec, err := reader.Read()
			if err != nil {
				select {
				case readErr <- err:
				case <-runDone:
				}
				return
			}
			raw := make([]byte, len(rec.RawSample))
			copy(raw, rec.RawSample)
			select {
			case events <- raw:
			case <-runDone:
				return
			}
		}
	}()

	s.seedSockets(emit, true)

	ticker := time.NewTicker(seedRescanEvery)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.stopCh:
			return nil
		case <-s.refreshCh:
			s.seedSockets(emit, true)
		case <-ticker.C:
			s.seedSockets(emit, false)
		case raw := <-events:
			ev, wake, ok := decodeBPFEvent(raw)
			if !ok {
				continue
			}
			if wake {
				s.notifyWake()
				s.seedSockets(emit, true)
				continue
			}
			emit(ev)
		case err := <-readErr:
			if err == nil {
				continue
			}
			if ctx.Err() != nil || s.isClosed() || errors.Is(err, ringbuf.ErrClosed) || errors.Is(err, os.ErrClosed) {
				return nil
			}
			s.setError(err)
			return fmt.Errorf("flow collector ring buffer read: %w", err)
		}
	}
}

func decodeBPFEvent(raw []byte) (SocketEvent, bool, bool) {
	var ev SocketEvent
	var rawEv bpfEvent
	size := binary.Size(rawEv)
	if size <= 0 || len(raw) < size {
		return ev, false, false
	}
	if err := binary.Read(bytes.NewReader(raw[:size]), binary.NativeEndian, &rawEv); err != nil {
		return ev, false, false
	}
	if rawEv.Kind == bpfEventWake {
		return ev, true, true
	}

	var kind EventKind
	switch rawEv.Kind {
	case uint32(EventOpen):
		kind = EventOpen
	case uint32(EventSend):
		kind = EventSend
	case uint32(EventRecv):
		kind = EventRecv
	case uint32(EventClose):
		kind = EventClose
	default:
		return ev, false, false
	}

	proto := protocolFromNumber(rawEv.Protocol)
	if proto == "" {
		return ev, false, false
	}
	localAddr, ok := addrFromBPF(rawEv.Family, rawEv.Saddr)
	if !ok {
		return ev, false, false
	}
	remoteAddr, ok := addrFromBPF(rawEv.Family, rawEv.Daddr)
	if !ok {
		return ev, false, false
	}

	now := time.Now()
	evTime := now
	if rawEv.KtimeNs != 0 {
		if mono := monotonicNowNS(); mono > 0 {
			delta := int64(rawEv.KtimeNs) - mono
			if delta > -int64(time.Hour) && delta <= int64(time.Minute) {
				evTime = now.Add(time.Duration(delta))
			}
		}
	}

	payloadLen := rawEv.PayloadLen
	if payloadLen > payloadCap {
		payloadLen = payloadCap
	}
	if payloadLen > uint32(len(rawEv.Payload)) {
		payloadLen = uint32(len(rawEv.Payload))
	}
	var payload []byte
	if payloadLen > 0 {
		payload = append([]byte(nil), rawEv.Payload[:payloadLen]...)
	}

	ev = SocketEvent{
		Kind:       kind,
		Time:       evTime,
		PID:        int64(rawEv.Pid),
		Comm:       strings.TrimRight(string(rawEv.Comm[:]), "\x00"),
		Protocol:   proto,
		LocalAddr:  netip.AddrPortFrom(localAddr, rawEv.Sport),
		RemoteAddr: netip.AddrPortFrom(remoteAddr, rawEv.Dport),
		Bytes:      int64(rawEv.Bytes),
		Payload:    payload,
	}
	return ev, false, true
}

func protocolFromNumber(p uint32) string {
	switch p {
	case 6:
		return "tcp"
	case 17:
		return "udp"
	default:
		return ""
	}
}

func addrFromBPF(family uint32, b [16]uint8) (netip.Addr, bool) {
	switch family {
	case 2:
		return netip.AddrFrom4([4]byte{b[0], b[1], b[2], b[3]}), true
	case 10:
		return netip.AddrFrom16([16]byte(b)).Unmap(), true
	default:
		return netip.Addr{}, false
	}
}

func monotonicNowNS() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return 0
	}
	return ts.Sec*1_000_000_000 + ts.Nsec
}

// ---- /proc socket seeding ----

type seedKey struct {
	pid      int64
	inode    uint64
	protocol string
	local    netip.AddrPort
	remote   netip.AddrPort
}

type seededSocket struct {
	pid      int64
	comm     string
	protocol string
	local    netip.AddrPort
	remote   netip.AddrPort
}

type procNetEntry struct {
	inode    uint64
	protocol string
	local    netip.AddrPort
	remote   netip.AddrPort
}

func (s *bpfSource) seedSockets(emit func(SocketEvent), allowNew bool) {
	pids := s.scopeSnapshot()
	now := time.Now()
	present := make(map[seedKey]seededSocket)

	if len(pids) > 0 {
		comms := make(map[int64]string, len(pids))
		owners := make(map[uint64][]int64)
		for _, pid := range pids {
			comms[pid] = readProcComm(pid)
			fdDir := filepath.Join("/proc", strconv.FormatInt(pid, 10), "fd")
			entries, err := os.ReadDir(fdDir)
			if err != nil {
				continue
			}
			for _, ent := range entries {
				target, err := os.Readlink(filepath.Join(fdDir, ent.Name()))
				if err != nil {
					continue
				}
				inode, ok := parseSocketInode(target)
				if !ok {
					continue
				}
				owners[inode] = append(owners[inode], pid)
			}
		}
		if len(owners) > 0 {
			for _, table := range []struct {
				path  string
				proto string
			}{
				{"/proc/net/tcp", "tcp"},
				{"/proc/net/tcp6", "tcp"},
				{"/proc/net/udp", "udp"},
				{"/proc/net/udp6", "udp"},
			} {
				for _, e := range parseProcNet(table.path, table.proto) {
					entryPids := owners[e.inode]
					if len(entryPids) == 0 {
						continue
					}
					for _, pid := range entryPids {
						key := seedKey{
							pid:      pid,
							inode:    e.inode,
							protocol: e.protocol,
							local:    e.local,
							remote:   e.remote,
						}
						if _, exists := present[key]; exists {
							continue
						}
						present[key] = seededSocket{
							pid:      pid,
							comm:     comms[pid],
							protocol: e.protocol,
							local:    e.local,
							remote:   e.remote,
						}
					}
				}
			}
		}
	}

	next := make(map[seedKey]seededSocket)
	for key, old := range s.seeded {
		if _, ok := present[key]; ok {
			next[key] = old
			continue
		}
		emit(SocketEvent{
			Kind:       EventClose,
			Time:       now,
			PID:        old.pid,
			Comm:       old.comm,
			Protocol:   old.protocol,
			LocalAddr:  old.local,
			RemoteAddr: old.remote,
		})
	}
	if allowNew {
		for key, cur := range present {
			if _, ok := s.seeded[key]; ok {
				continue
			}
			emit(SocketEvent{
				Kind:       EventOpen,
				Time:       now,
				PID:        cur.pid,
				Comm:       cur.comm,
				Protocol:   cur.protocol,
				LocalAddr:  cur.local,
				RemoteAddr: cur.remote,
			})
			next[key] = cur
		}
	}
	s.seeded = next
}

func readProcComm(pid int64) string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.FormatInt(pid, 10), "comm"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func parseSocketInode(target string) (uint64, bool) {
	const prefix = "socket:["
	if !strings.HasPrefix(target, prefix) || !strings.HasSuffix(target, "]") {
		return 0, false
	}
	inode, err := strconv.ParseUint(target[len(prefix):len(target)-1], 10, 64)
	if err != nil || inode == 0 {
		return 0, false
	}
	return inode, true
}

func parseProcNet(path, proto string) []procNetEntry {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	out := make([]procNetEntry, 0, len(lines))
	for i, line := range lines {
		if i == 0 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		if fields[3] == "0A" { // TCP_LISTEN
			continue
		}
		local, ok := parseProcAddr(fields[1])
		if !ok {
			continue
		}
		remote, ok := parseProcAddr(fields[2])
		if !ok {
			continue
		}
		if remote.Port() == 0 || remote.Addr().IsUnspecified() {
			continue
		}
		inode, err := strconv.ParseUint(fields[9], 10, 64)
		if err != nil || inode == 0 {
			continue
		}
		out = append(out, procNetEntry{
			inode:    inode,
			protocol: proto,
			local:    local,
			remote:   remote,
		})
	}
	return out
}

func parseProcAddr(s string) (netip.AddrPort, bool) {
	addrHex, portHex, ok := strings.Cut(s, ":")
	if !ok {
		return netip.AddrPort{}, false
	}
	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	raw, err := hex.DecodeString(addrHex)
	if err != nil {
		return netip.AddrPort{}, false
	}
	switch len(raw) {
	case 4:
		var b [4]byte
		for i := 0; i < 4; i++ {
			b[i] = raw[3-i]
		}
		return netip.AddrPortFrom(netip.AddrFrom4(b), uint16(port)), true
	case 16:
		var b [16]byte
		copy(b[:], raw)
		for g := 0; g < 4; g++ {
			off := g * 4
			b[off], b[off+3] = b[off+3], b[off]
			b[off+1], b[off+2] = b[off+2], b[off+1]
		}
		return netip.AddrPortFrom(netip.AddrFrom16(b).Unmap(), uint16(port)), true
	default:
		return netip.AddrPort{}, false
	}
}
