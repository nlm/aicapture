//go:build linux && amd64

package bundledtls

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/asm"
	"github.com/cilium/ebpf/features"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/ringbuf"
	"github.com/cilium/ebpf/rlimit"
	"golang.org/x/sys/unix"
)

//go:generate go run github.com/cilium/ebpf/cmd/bpf2go -go-package bundledtls -tags linux -target amd64 -type header bpf bpf/tls.bpf.c

const tickInterval = 500 * time.Millisecond

type bpfAttacher struct {
	objs    bpfObjects
	sockets []link.Link
	reader  *ringbuf.Reader
}

var errOldKernel = errors.New("reading agents that contain their own TLS library needs Linux 5.17")

func openAttacher() (attacher, error) {
	if err := rlimit.RemoveMemlock(); err != nil {
		return nil, fmt.Errorf("raise the memlock limit (needs root or CAP_BPF): %w", err)
	}
	if errors.Is(features.HaveProgramHelper(ebpf.Kprobe, asm.FnLoop), ebpf.ErrNotSupported) {
		return nil, errOldKernel
	}
	a := &bpfAttacher{}
	if loadProbes(&a.objs, true) != nil {
		if err := loadProbes(&a.objs, false); err != nil {
			return nil, fmt.Errorf("load the TLS probes (needs root and kernel BTF): %w", err)
		}
	}
	for _, prog := range []*ebpf.Program{a.objs.OnTcpSendmsg, a.objs.OnTcpRecvmsg, a.objs.OnTcpClose} {
		l, err := link.AttachTracing(link.TracingOptions{Program: prog})
		if err != nil {
			a.close()
			return nil, fmt.Errorf("attach to socket calls: %w", err)
		}
		a.sockets = append(a.sockets, l)
	}
	reader, err := ringbuf.NewReader(a.objs.Events)
	if err != nil {
		a.close()
		return nil, fmt.Errorf("open the event buffer: %w", err)
	}
	a.reader = reader
	return a, nil
}

// loadProbes loads probes that can wait for memory that isn't loaded, which
// needs Linux 6.0, or else ones that miss such data.
func loadProbes(objs *bpfObjects, wait bool) error {
	spec, err := loadBpf()
	if err != nil {
		return err
	}
	if !wait {
		if err := spec.Variables["can_wait"].Set(uint8(0)); err != nil {
			return err
		}
		for _, prog := range spec.Programs {
			prog.Flags &^= unix.BPF_F_SLEEPABLE
		}
	}
	return spec.LoadAndAssign(objs, nil)
}

func (a *bpfAttacher) close() {
	closeLinks(a.sockets)
	if a.reader != nil {
		a.reader.Close()
	}
	a.objs.Close()
}

func closeLinks(links []link.Link) {
	for _, l := range links {
		l.Close()
	}
}

type probe struct {
	at       uint64 // file offset
	prog     *ebpf.Program
	onReturn bool
}

func (a *bpfAttacher) probes(t Target) []probe {
	o := &a.objs
	if t.Library == AWSLC {
		return []probe{{t.Write, o.OnAeadSeal, false}, {t.Read, o.OnAeadOpen, false}, {t.Read, o.OnAeadOpenReturn, true}}
	}
	return []probe{{t.Write, o.OnSslWrite, false}, {t.Write, o.OnSslWriteReturn, true}, {t.Read, o.OnSslRead, false}, {t.Read, o.OnSslReadReturn, true}}
}

func (a *bpfAttacher) attach(path string, targets []Target) (func(), error) {
	exe, err := link.OpenExecutable(path)
	if err != nil {
		return nil, err
	}
	var links []link.Link
	for _, t := range targets {
		for _, p := range a.probes(t) {
			opts := &link.UprobeOptions{Address: p.at}
			attach := exe.Uprobe
			if p.onReturn {
				attach = exe.Uretprobe
			}
			l, err := attach("tls", p.prog, opts)
			if err != nil {
				closeLinks(links)
				return nil, fmt.Errorf("attach to %s: %w", t.Library, err)
			}
			links = append(links, l)
		}
	}
	return func() { closeLinks(links) }, nil
}

func (a *bpfAttacher) run(ctx context.Context, handle func(event), tick func(time.Time)) error {
	defer context.AfterFunc(ctx, func() { a.reader.Close() })()
	var rec ringbuf.Record
	nextTick := time.Now().Add(tickInterval)
	for {
		a.reader.SetDeadline(nextTick)
		err := a.reader.ReadInto(&rec)
		switch {
		case ctx.Err() != nil || errors.Is(err, ringbuf.ErrClosed):
			return nil
		case err == nil:
			if ev, ok := decodeEvent(rec.RawSample); ok {
				handle(ev)
			}
		case !errors.Is(err, os.ErrDeadlineExceeded):
			return fmt.Errorf("read TLS events: %w", err)
		}
		if now := time.Now(); !now.Before(nextTick) {
			tick(now)
			nextTick = now.Add(tickInterval)
		}
	}
}

func decodeEvent(raw []byte) (event, bool) {
	var h bpfHeader
	size := binary.Size(h)
	if _, err := binary.Decode(raw, binary.NativeEndian, &h); err != nil || int(h.Len) > len(raw)-size {
		return event{}, false
	}
	ev := event{
		kind: h.Kind, dir: h.Dir, unsent: h.Unsent != 0, at: wallTime(h.KtimeNs),
		session: h.Session, offset: h.Offset, pid: h.Pid, tid: h.Tid, size: h.Size,
		data: bytes.Clone(raw[size:][:h.Len]),
	}
	if h.Tuple.Family != 0 {
		ev.tuple = tuple{
			local:  netip.AddrPortFrom(address(h.Tuple.Family, h.Tuple.Saddr), h.Tuple.Sport),
			remote: netip.AddrPortFrom(address(h.Tuple.Family, h.Tuple.Daddr), h.Tuple.Dport),
		}
	}
	return ev, true
}

func address(family uint16, b [16]byte) netip.Addr {
	if family == unix.AF_INET {
		return netip.AddrFrom4([4]byte(b[:4]))
	}
	return netip.AddrFrom16(b).Unmap()
}

// wallTime converts the kernel's monotonic clock.
func wallTime(ktime uint64) time.Time {
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts) != nil {
		return time.Now()
	}
	return time.Now().Add(-time.Duration(ts.Nano() - int64(ktime)))
}
