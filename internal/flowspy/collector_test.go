package flowspy

import (
	"context"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nlm/aicapture/internal/live"
)

func TestCollectorFlowLifecycleAndLoopbackDNS(t *testing.T) {
	now := time.Unix(1000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(pid int64, comm string) string { return "crush" },
		ProvidersFor: func(agent string) (map[string]string, []string) {
			return map[string]string{"api.anthropic.com": "anthropic"}, []string{"/v1/messages"}
		},
		Now: func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	local := netip.MustParseAddrPort("10.0.0.2:50000")
	remote := netip.MustParseAddrPort("160.79.104.10:443")
	// Loopback DNS resolves the remote IP, must not emit a flow.
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "udp",
		LocalAddr: local, RemoteAddr: netip.MustParseAddrPort("127.0.0.53:53"),
		Payload: buildDNSAnswer("api.anthropic.com", remote.Addr())})
	if len(flows) != 0 {
		t.Fatalf("loopback DNS emitted flow: %+v", flows)
	}
	// External flow gets host from DNS mapping and inference classification.
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote, Bytes: 100})
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now.Add(time.Second), PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote, Bytes: 50})
	c.HandleEvent(SocketEvent{Kind: EventRecv, Time: now.Add(2 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote, Bytes: 300})
	if len(flows) == 0 {
		t.Fatal("no flow emitted")
	}
	last := flows[len(flows)-1]
	if last.Agent != "crush" || last.Host != "api.anthropic.com" || last.HostSource != "dns" ||
		last.Classification != live.ClassInference || last.InferenceDecoded ||
		last.BytesOut != 150 || last.BytesIn != 300 || !last.FirstSeen.Equal(now) {
		t.Fatalf("flow = %+v", last)
	}
	c.MarkInference(7, remote, "crush", "")
	last = flows[len(flows)-1]
	if !last.InferenceDecoded {
		t.Fatalf("MarkInference did not re-emit decoded flow: %+v", last)
	}
	c.HandleEvent(SocketEvent{Kind: EventClose, Time: now.Add(3 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote})
}

func TestCollectorLateDNSAnswerUpdatesFlow(t *testing.T) {
	now := time.Unix(1500, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "crush" },
		ProvidersFor: func(string) (map[string]string, []string) {
			return map[string]string{"api.anthropic.com": "anthropic"}, nil
		},
		Now: func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	local := netip.MustParseAddrPort("10.0.0.2:50001")
	remote := netip.MustParseAddrPort("160.79.104.10:443")
	c.HandleEvent(SocketEvent{Kind: EventOpen, Time: now, PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote})
	if len(flows) != 1 || flows[0].Host != "" {
		t.Fatalf("open flow = %+v", flows)
	}
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now.Add(time.Second), PID: 7, Comm: "crush", Protocol: "udp",
		LocalAddr: local, RemoteAddr: netip.MustParseAddrPort("127.0.0.11:53"),
		Payload: buildDNSAnswer("api.anthropic.com", remote.Addr())})
	last := flows[len(flows)-1]
	if last.Host != "api.anthropic.com" || last.HostSource != "dns" || last.Classification != live.ClassInference {
		t.Fatalf("late DNS update = %+v", last)
	}
}

func TestCollectorSNIPriorityAndUnprofiledDrop(t *testing.T) {
	now := time.Unix(2000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(pid int64, comm string) string {
			if comm == "claude" {
				return "claude"
			}
			return ""
		},
		Now: func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	rem := netip.MustParseAddrPort("1.2.3.4:443")
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 1, Comm: "other", Protocol: "tcp",
		LocalAddr: netip.MustParseAddrPort("10.0.0.2:1"), RemoteAddr: rem, Payload: buildClientHello("x.test")})
	if len(flows) != 0 {
		t.Fatal("unprofiled process must be dropped")
	}
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 2, Comm: "claude", Protocol: "tcp",
		LocalAddr: netip.MustParseAddrPort("10.0.0.2:2"), RemoteAddr: rem, Payload: buildClientHello("api.openai.com"), Bytes: 5})
	if len(flows) != 1 || flows[0].Host != "api.openai.com" || flows[0].HostSource != "sni" {
		t.Fatalf("flows = %+v", flows)
	}
}

func TestCollectorTickEmitIntervalAndIdleClose(t *testing.T) {
	now := time.Unix(3000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute:    func(int64, string) string { return "crush" },
		Now:          func() time.Time { return now },
		EmitInterval: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}, func(f live.Flow) { flows = append(flows, f) })
	local := netip.MustParseAddrPort("10.0.0.2:50002")
	remote := netip.MustParseAddrPort("1.2.3.4:443")
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote, Bytes: 10})
	emitted := len(flows)
	c.Tick(now.Add(10 * time.Second))
	if len(flows) != emitted {
		t.Fatalf("re-emitted before interval: %d -> %d", emitted, len(flows))
	}
	c.Tick(now.Add(31 * time.Second))
	if len(flows) != emitted+1 {
		t.Fatalf("expected periodic emit: %d -> %d", emitted, len(flows))
	}
	c.Tick(now.Add(92 * time.Second)) // idle > 60s since last event at t0+0s after update at +31s
	final := len(flows)
	if final <= emitted+1 {
		t.Fatal("expected final emit on close")
	}
	c.Tick(now.Add(200 * time.Second))
	if len(flows) != final {
		t.Fatal("flow was not removed after idle close")
	}
}

func TestCollectorDuplicateOverlappingEvents(t *testing.T) {
	now := time.Unix(4000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "crush" },
		Now:       func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	local := netip.MustParseAddrPort("10.0.0.2:50010")
	remote := netip.MustParseAddrPort("1.2.3.4:443")
	// Open arrives after send/recv with an earlier timestamp; duplicate
	// send/recv and close still accumulate exactly once per event.
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now.Add(time.Second), PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote, Bytes: 10})
	c.HandleEvent(SocketEvent{Kind: EventRecv, Time: now.Add(2 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote, Bytes: 40})
	c.HandleEvent(SocketEvent{Kind: EventOpen, Time: now, PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote})
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now.Add(time.Second), PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote, Bytes: 10})
	c.HandleEvent(SocketEvent{Kind: EventRecv, Time: now.Add(2 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote, Bytes: 40})
	c.HandleEvent(SocketEvent{Kind: EventClose, Time: now.Add(3 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote})
	c.HandleEvent(SocketEvent{Kind: EventClose, Time: now.Add(4 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote})
	if len(flows) == 0 {
		t.Fatal("no flow emitted")
	}
	ids := map[string]bool{}
	prevFirst := time.Time{}
	for i, f := range flows {
		ids[f.FlowID] = true
		if i == 0 {
			prevFirst = f.FirstSeen
		} else if f.FirstSeen.After(prevFirst) {
			t.Fatalf("first_seen moved forward: %v -> %v", prevFirst, f.FirstSeen)
		} else {
			prevFirst = f.FirstSeen
		}
	}
	if len(ids) != 1 {
		t.Fatalf("duplicate flow rows: %v", ids)
	}
	last := flows[len(flows)-1]
	if last.BytesOut != 20 || last.PacketsOut != 2 || last.BytesIn != 80 || last.PacketsIn != 2 {
		t.Fatalf("counters = %+v", last)
	}
	if !last.FirstSeen.Equal(now) || !last.LastSeen.Equal(now.Add(3*time.Second)) {
		t.Fatalf("times = first %v last %v", last.FirstSeen, last.LastSeen)
	}
}

func TestCollectorLateEventAfterCloseAccumulates(t *testing.T) {
	now := time.Unix(4500, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "crush" },
		Now:       func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	local := netip.MustParseAddrPort("10.0.0.2:50011")
	remote := netip.MustParseAddrPort("1.2.3.4:443")
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now.Add(time.Second), PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote, Bytes: 10})
	c.HandleEvent(SocketEvent{Kind: EventClose, Time: now.Add(2 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote})
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now.Add(3 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote, Bytes: 5})
	c.HandleEvent(SocketEvent{Kind: EventRecv, Time: now.Add(4 * time.Second), PID: 7, Comm: "crush", Protocol: "tcp", LocalAddr: local, RemoteAddr: remote, Bytes: 7})
	last := flows[len(flows)-1]
	if last.BytesOut != 15 || last.BytesIn != 7 || !last.FirstSeen.Equal(now.Add(time.Second)) {
		t.Fatalf("late events after close not accumulated: %+v", last)
	}
	c.Tick(now.Add(100 * time.Second))
}

func TestCollectorUnprofiledDNSAndLoopbackDrops(t *testing.T) {
	now := time.Unix(5000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(pid int64, comm string) string {
			if comm == "crush" {
				return "crush"
			}
			return ""
		},
		Now: func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	remoteIP := netip.MustParseAddr("160.79.104.10")
	local := netip.MustParseAddrPort("10.0.0.2:50020")
	// Unprofiled process resolving an IP must not create a DNS entry.
	c.HandleEvent(SocketEvent{Kind: EventRecv, Time: now, PID: 1, Comm: "other", Protocol: "udp",
		LocalAddr: local, RemoteAddr: netip.MustParseAddrPort("127.0.0.53:53"),
		Payload: buildDNSAnswer("api.anthropic.com", remoteIP)})
	// Loopback non-DNS and malformed DNS never emit flows.
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: netip.MustParseAddrPort("127.0.0.1:8080"), Payload: buildClientHello("x.test")})
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "udp",
		LocalAddr: local, RemoteAddr: netip.MustParseAddrPort("127.0.0.53:53"), Payload: []byte{1, 2, 3}})
	if len(flows) != 0 {
		t.Fatalf("loopback emitted flows: %+v", flows)
	}
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: netip.MustParseAddrPort("160.79.104.10:443"), Bytes: 1})
	if len(flows) == 0 || flows[len(flows)-1].Host != "" || len(flows[len(flows)-1].DNSNames) != 0 {
		t.Fatalf("unprofiled DNS leaked into mapping: %+v", flows)
	}
}

func TestCollectorDNSUpdateKeepsSNIAndClonesNames(t *testing.T) {
	now := time.Unix(6000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "claude" },
		Now:       func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	local := netip.MustParseAddrPort("10.0.0.2:50030")
	remote := netip.MustParseAddrPort("1.2.3.4:443")
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 2, Comm: "claude", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote, Payload: buildClientHello("api.openai.com"), Bytes: 5})
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 2, Comm: "claude", Protocol: "udp",
		LocalAddr: local, RemoteAddr: netip.MustParseAddrPort("127.0.0.53:53"),
		Payload: buildDNSAnswer("api.anthropic.com", remote.Addr())})
	last := flows[len(flows)-1]
	if last.Host != "api.openai.com" || last.HostSource != "sni" ||
		len(last.DNSNames) != 1 || last.DNSNames[0] != "api.anthropic.com" {
		t.Fatalf("SNI priority over DNS = %+v", last)
	}
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now.Add(time.Second), PID: 2, Comm: "claude", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote, Bytes: 6})
	last.DNSNames[0] = "mutated"
	if flows[len(flows)-1].DNSNames[0] != "api.anthropic.com" {
		t.Fatal("emitted DNSNames not cloned")
	}
}

func TestCollectorDNSMapTTLExpires(t *testing.T) {
	now := time.Unix(7000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "crush" },
		Now:       func() time.Time { return now },
		DNSMapTTL: 10 * time.Second,
	}, func(f live.Flow) { flows = append(flows, f) })
	remote := netip.MustParseAddrPort("1.2.3.4:443")
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "udp",
		LocalAddr: netip.MustParseAddrPort("10.0.0.2:50040"), RemoteAddr: netip.MustParseAddrPort("127.0.0.53:53"),
		Payload: buildDNSAnswer("api.anthropic.com", remote.Addr())})
	now = now.Add(11 * time.Second)
	c.Tick(now)
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: netip.MustParseAddrPort("10.0.0.2:50041"), RemoteAddr: remote, Bytes: 1})
	if last := flows[len(flows)-1]; last.Host != "" || len(last.DNSNames) != 0 {
		t.Fatalf("expired DNS mapping used: %+v", last)
	}
}

func TestCollectorMarkInferenceBeforeFlow(t *testing.T) {
	now := time.Unix(8000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "crush" },
		Now:       func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	local := netip.MustParseAddrPort("10.0.0.2:50050")
	remote := netip.MustParseAddrPort("1.2.3.4:443")
	c.MarkInference(7, remote, "crush", "")
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: local, RemoteAddr: remote, Bytes: 9})
	if len(flows) != 1 {
		t.Fatalf("flows = %+v", flows)
	}
	f := flows[0]
	if f.Classification != live.ClassInference || !f.InferenceDecoded || f.Agent != "crush" {
		t.Fatalf("prior mark not applied: %+v", f)
	}
}

type fakeSource struct {
	mu     sync.Mutex
	scopes [][]int64
	events []SocketEvent
	block  bool
}

func (f *fakeSource) Run(ctx context.Context, emit func(SocketEvent)) error {
	for _, ev := range f.events {
		emit(ev)
	}
	if f.block {
		<-ctx.Done()
	}
	return nil
}

func (f *fakeSource) SetScope(pids []int64) error {
	cp := append([]int64(nil), pids...)
	f.mu.Lock()
	f.scopes = append(f.scopes, cp)
	f.mu.Unlock()
	return nil
}

func (f *fakeSource) Close() error { return nil }

func (f *fakeSource) scopeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.scopes)
}

func TestCollectorRunProcessesEventsAndRefreshesScope(t *testing.T) {
	var mu sync.Mutex
	var flows []live.Flow
	start := time.Now()
	c := NewCollector(CollectorConfig{
		Attribute:    func(int64, string) string { return "crush" },
		Now:          time.Now,
		EmitInterval: 500 * time.Millisecond, IdleTimeout: time.Minute,
	}, func(f live.Flow) {
		mu.Lock()
		flows = append(flows, f)
		mu.Unlock()
	})
	local := netip.MustParseAddrPort("10.0.0.2:50060")
	remote := netip.MustParseAddrPort("1.2.3.4:443")
	src := &fakeSource{
		block: true,
		events: []SocketEvent{{Kind: EventSend, Time: start, PID: 7, Comm: "crush", Protocol: "tcp",
			LocalAddr: local, RemoteAddr: remote, Bytes: 10}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- c.Run(ctx, src, func() []int64 { return []int64{7} })
	}()
	deadline := time.After(3 * time.Second)
	for {
		mu.Lock()
		n := len(flows)
		mu.Unlock()
		if n >= 2 && src.scopeCount() >= 2 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("Run did not tick/refresh: flows=%d scopes=%d", n, src.scopeCount())
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestCollectorPopulatesCgroup(t *testing.T) {
	now := time.Unix(9000, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "crush" },
		CgroupFor: func(pid int64) string {
			if pid == 7 {
				return "/user.slice/agent.scope"
			}
			return ""
		},
		Now: func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr:  netip.MustParseAddrPort("10.0.0.2:50070"),
		RemoteAddr: netip.MustParseAddrPort("1.2.3.4:443"), Bytes: 1})
	if len(flows) != 1 || flows[0].Cgroup != "/user.slice/agent.scope" {
		t.Fatalf("flow cgroup = %+v", flows)
	}
}

func TestCollectorCorrelatesIPv4MappedAddresses(t *testing.T) {
	now := time.Unix(9100, 0)
	var flows []live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "crush" },
		Now:       func() time.Time { return now },
	}, func(f live.Flow) { flows = append(flows, f) })
	plainRemote := netip.MustParseAddrPort("1.2.3.4:443")
	mappedRemote := netip.MustParseAddrPort("[::ffff:1.2.3.4]:443")
	mappedLocal := netip.MustParseAddrPort("[::ffff:10.0.0.2]:50080")
	c.MarkInference(7, plainRemote, "crush", "")
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Comm: "crush", Protocol: "tcp",
		LocalAddr: mappedLocal, RemoteAddr: mappedRemote, Bytes: 9})
	if len(flows) != 1 {
		t.Fatalf("flows = %+v", flows)
	}
	f := flows[0]
	if f.RemoteAddr != "1.2.3.4:443" || f.LocalAddr != "10.0.0.2:50080" ||
		f.Classification != live.ClassInference || !f.InferenceDecoded {
		t.Fatalf("mapped flow = %+v", f)
	}
	if f.FlowID != "crush|7|tcp|10.0.0.2:50080>1.2.3.4:443" {
		t.Fatalf("mapped flow id = %q", f.FlowID)
	}
	// A mapped mark must also match a plain event.
	c.MarkInference(8, mappedRemote, "crush", "")
	c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 8, Comm: "crush", Protocol: "tcp",
		LocalAddr: netip.MustParseAddrPort("10.0.0.2:50081"), RemoteAddr: plainRemote, Bytes: 1})
	last := flows[len(flows)-1]
	if last.PID != 8 || last.Classification != live.ClassInference || !last.InferenceDecoded {
		t.Fatalf("plain event for mapped mark = %+v", last)
	}
}

type fakeWakeSource struct {
	*fakeSource
	wake chan struct{}
}

func (f *fakeWakeSource) Wake() <-chan struct{} { return f.wake }

func TestCollectorRunWakeTriggersImmediateScopeRefresh(t *testing.T) {
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "crush" },
		Now:       time.Now,
	}, nil)
	base := &fakeSource{block: true}
	src := &fakeWakeSource{fakeSource: base, wake: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- c.Run(ctx, src, func() []int64 { return []int64{7} })
	}()
	waitForScopes := func(want int, limit time.Duration) {
		deadline := time.Now().Add(limit)
		for base.scopeCount() < want {
			if time.Now().After(deadline) {
				t.Fatalf("scope refreshes = %d, want %d", base.scopeCount(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitForScopes(1, time.Second)
	start := time.Now()
	src.wake <- struct{}{}
	waitForScopes(2, 750*time.Millisecond)
	if elapsed := time.Since(start); elapsed >= 900*time.Millisecond {
		t.Fatalf("wake refresh took %v, expected immediate refresh before 1s tick", elapsed)
	}
	// Many processes that start and end don't cause a look at all of them each.
	before := base.scopeCount()
	for start := time.Now(); time.Since(start) < 600*time.Millisecond; time.Sleep(5 * time.Millisecond) {
		select {
		case src.wake <- struct{}{}:
		default:
		}
	}
	if n := base.scopeCount() - before; n < 2 || n > 4 {
		t.Errorf("%d refreshes in 600ms", n)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestCollectorLabelsDestinationsAndChildren(t *testing.T) {
	var last live.Flow
	c := NewCollector(CollectorConfig{
		Attribute: func(int64, string) string { return "claude" },
		ProvidersFor: func(string) (map[string]string, []string) {
			return map[string]string{"api.anthropic.com": "anthropic"}, nil
		},
		ChildProcess: func(pid int64, comm, agent string) string {
			if pid == 2 && agent == "claude" {
				return comm
			}
			return ""
		},
	}, func(f live.Flow) { last = f })
	request := func(pid int64, port uint16, host string) SocketEvent {
		return SocketEvent{Kind: EventSend, PID: pid, Comm: "git", Protocol: "tcp",
			LocalAddr: netip.MustParseAddrPort("10.0.0.2:5000"), RemoteAddr: netip.AddrPortFrom(netip.MustParseAddr("203.0.113.9"), port),
			Payload: []byte("GET / HTTP/1.1\r\nHost: " + host + "\r\n\r\n")}
	}
	for i, tc := range []struct {
		pid               int64
		host, child, want string
	}{{2, "github.com", "git", "code_hosting"}, {1, "api.anthropic.com", "", "inference"}, {1, "example.com", "", "other"}} {
		c.HandleEvent(request(tc.pid, uint16(1000+i), tc.host))
		if last.ChildProcess != tc.child || last.Destination != tc.want {
			t.Errorf("%s: child %q destination %q", tc.host, last.ChildProcess, last.Destination)
		}
	}
	c.MarkInference(1, netip.MustParseAddrPort("203.0.113.9:1002"), "claude", "")
	if last.Destination != "inference" || !last.InferenceDecoded {
		t.Errorf("after decoding: %+v", last)
	}
}

type fakeExecSource struct {
	*fakeSource
	execs chan int64
	added chan int64
}

func (f *fakeExecSource) Execs() <-chan int64 { return f.execs }
func (f *fakeExecSource) AddScope(pid int64) error {
	f.added <- pid
	return nil
}

func TestCollectorAddsNewAgentsAtOnce(t *testing.T) {
	c := NewCollector(CollectorConfig{Attribute: func(pid int64, _ string) string {
		if pid == 7 {
			return "codex"
		}
		return ""
	}}, nil)
	src := &fakeExecSource{fakeSource: &fakeSource{block: true}, execs: make(chan int64), added: make(chan int64, 2)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- c.Run(ctx, src, nil) }()
	src.execs <- 6
	src.execs <- 7
	if pid := <-src.added; pid != 7 {
		t.Fatalf("added %d", pid)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type fakeLossSource struct {
	*fakeSource
	lost atomic.Int64
}

func (f *fakeLossSource) Lost() (int64, int64) { return f.lost.Load(), 1 }

func TestCollectorReportsLossesOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got [][2]int64
		c := NewCollector(CollectorConfig{OnLoss: func(events, processes int64) { got = append(got, [2]int64{events, processes}) }}, nil)
		src := &fakeLossSource{fakeSource: &fakeSource{block: true}}
		src.lost.Store(5)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- c.Run(ctx, src, nil) }()
		time.Sleep(3 * lossInterval)
		src.lost.Store(7) // just before the end
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if want := [][2]int64{{5, 1}, {2, 0}}; !slices.Equal(got, want) {
			t.Fatalf("got %v", got)
		}
	})
}

func TestCollectorNamesHostsAfterRequests(t *testing.T) {
	now := time.Unix(8000, 0)
	last := map[string]live.Flow{}
	c := NewCollector(CollectorConfig{Attribute: func(int64, string) string { return "claude" }, Now: func() time.Time { return now }}, func(f live.Flow) { last[f.LocalAddr] = f })
	remote := netip.MustParseAddrPort("1.2.3.4:443")
	send := func(local string, payload []byte) {
		c.HandleEvent(SocketEvent{Kind: EventSend, Time: now, PID: 7, Protocol: "tcp", LocalAddr: netip.MustParseAddrPort(local), RemoteAddr: remote, Bytes: 9, Payload: payload})
	}
	want := func(local, host, source string) {
		t.Helper()
		if f := last[local]; f.Host != host || f.HostSource != source {
			t.Fatalf("%s: host %q from %q, want %q from %q", local, f.Host, f.HostSource, host, source)
		}
	}
	send("10.0.0.2:1", nil)
	send("10.0.0.2:2", []byte("GET / HTTP/1.1\r\nHost: other.example\r\n\r\n"))
	c.MarkInference(7, remote, "claude", "API.example.com:443")
	want("10.0.0.2:1", "api.example.com", "request")
	want("10.0.0.2:2", "other.example", "http_host")
	c.MarkInference(7, remote, "claude", "")
	send("10.0.0.2:3", nil) // connected before, but noticed later
	want("10.0.0.2:3", "api.example.com", "request")
	send("10.0.0.2:3", []byte("GET / HTTP/1.1\r\nHost: better.example\r\n\r\n"))
	want("10.0.0.2:3", "better.example", "http_host")
}
