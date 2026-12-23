package flowspy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/nlm/aicapture/internal/destinations"
	"github.com/nlm/aicapture/internal/live"
)

const (
	defaultIdleTimeout  = 60 * time.Second
	defaultEmitInterval = 30 * time.Second
	defaultDNSMapTTL    = 10 * time.Minute
	lossInterval        = 10 * time.Second
	// wakeInterval limits how often processes that start and end cause a look
	// at all processes. The kernel already watches new children by itself.
	wakeInterval = 250 * time.Millisecond
)

// CollectorConfig configures a Collector. Zero durations take the defaults
// 60s (IdleTimeout), 30s (EmitInterval), and 10m (DNSMapTTL).
type CollectorConfig struct {
	Attribute    func(pid int64, comm string) string
	ProvidersFor func(agent string) (map[string]string, []string)
	CgroupFor    func(pid int64) string
	// ChildProcess names a process that the agent started, and returns "" for
	// the agent itself.
	ChildProcess func(pid int64, comm, agent string) string
	// Destination labels a host that isn't known for inference.
	Destination func(host string) string
	// OnLoss is told of payloads with host names, and of processes, missed
	// since the last call.
	OnLoss       func(events, processes int64)
	Now          func() time.Time
	IdleTimeout  time.Duration
	EmitInterval time.Duration
	DNSMapTTL    time.Duration
}

type flowKey struct {
	agent    string
	pid      int64
	protocol string
	local    netip.AddrPort
	remote   netip.AddrPort
}

type dnsKey struct {
	agent string
	ip    netip.Addr
}

type dnsEntry struct {
	name   string
	expiry time.Time
}

type inferenceKey struct {
	pid    int64
	remote netip.AddrPort
}

type inferenceMark struct{ agent, host string }

type flowState struct {
	flow live.Flow
}

type closedEntry struct {
	state *flowState
	at    time.Time
}

// Collector aggregates scoped socket events into live audit flows, resolves
// host names from payloads and loopback DNS answers, and correlates inference
// requests with active flows.
type Collector struct {
	cfg    CollectorConfig
	onFlow func(live.Flow)

	mu        sync.Mutex
	flows     map[flowKey]*flowState
	closed    map[flowKey]*closedEntry
	dns       map[dnsKey]dnsEntry
	inference map[inferenceKey]inferenceMark
	emitted   map[flowKey]time.Time
}

// NewCollector builds a Collector and applies configuration defaults.
func NewCollector(cfg CollectorConfig, onFlow func(live.Flow)) *Collector {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Attribute == nil {
		cfg.Attribute = func(int64, string) string { return "" }
	}
	if cfg.ChildProcess == nil {
		cfg.ChildProcess = func(int64, string, string) string { return "" }
	}
	if cfg.Destination == nil {
		cfg.Destination = destinations.New(nil).Label
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = defaultIdleTimeout
	}
	if cfg.EmitInterval <= 0 {
		cfg.EmitInterval = defaultEmitInterval
	}
	if cfg.DNSMapTTL <= 0 {
		cfg.DNSMapTTL = defaultDNSMapTTL
	}
	return &Collector{
		cfg:       cfg,
		onFlow:    onFlow,
		flows:     make(map[flowKey]*flowState),
		closed:    make(map[flowKey]*closedEntry),
		dns:       make(map[dnsKey]dnsEntry),
		inference: make(map[inferenceKey]inferenceMark),
		emitted:   make(map[flowKey]time.Time),
	}
}

func cloneFlow(f live.Flow) live.Flow {
	if f.DNSNames != nil {
		f.DNSNames = append([]string{}, f.DNSNames...)
	}
	return f
}

func (c *Collector) emitAll(flows []live.Flow) {
	if c.onFlow == nil {
		return
	}
	for _, f := range flows {
		c.onFlow(f)
	}
}

func normalizeAddrPort(ap netip.AddrPort) netip.AddrPort {
	if !ap.IsValid() {
		return ap
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

func (c *Collector) cgroupFor(ev SocketEvent) string {
	if ev.Cgroup != "" {
		return ev.Cgroup
	}
	if c.cfg.CgroupFor != nil {
		return c.cfg.CgroupFor(ev.PID)
	}
	return ""
}

func (c *Collector) emitLocked(key flowKey, fs *flowState, at time.Time, out *[]live.Flow) {
	c.emitted[key] = at
	*out = append(*out, cloneFlow(fs.flow))
}

// HandleEvent processes a single socket event.
func (c *Collector) HandleEvent(ev SocketEvent) {
	c.mu.Lock()
	var out []live.Flow
	c.handleEventLocked(ev, &out)
	c.mu.Unlock()
	c.emitAll(out)
}

func (c *Collector) handleEventLocked(ev SocketEvent, out *[]live.Flow) {
	agent := c.cfg.Attribute(ev.PID, ev.Comm)
	if agent == "" {
		// Unprofiled processes are dropped before any flow or DNS entry is
		// created.
		return
	}
	ev.LocalAddr = normalizeAddrPort(ev.LocalAddr)
	ev.RemoteAddr = normalizeAddrPort(ev.RemoteAddr)
	proto := strings.ToLower(strings.TrimSpace(ev.Protocol))
	now := c.cfg.Now()
	evTime := ev.Time
	if evTime.IsZero() {
		evTime = now
	}

	if ev.RemoteAddr.Addr().Unmap().IsLoopback() {
		if ev.RemoteAddr.Port() == 53 && (proto == "udp" || proto == "tcp") {
			c.handleDNSLocked(agent, ev, now, out)
		}
		return
	}
	if !ev.RemoteAddr.IsValid() {
		return
	}

	key := flowKey{
		agent:    agent,
		pid:      ev.PID,
		protocol: proto,
		local:    ev.LocalAddr,
		remote:   ev.RemoteAddr,
	}
	fs, active := c.flows[key]
	fromClosed := false
	if !active {
		if ce, ok := c.closed[key]; ok {
			fs = ce.state
			fromClosed = true
		} else {
			if ev.Kind == EventClose {
				// Nothing to close.
				return
			}
			first := evTime
			fs = &flowState{flow: live.Flow{
				FlowID:         fmt.Sprintf("%s|%d|%s|%s>%s", agent, ev.PID, proto, ev.LocalAddr.String(), ev.RemoteAddr.String()),
				Agent:          agent,
				PID:            ev.PID,
				Comm:           ev.Comm,
				Cgroup:         c.cgroupFor(ev),
				Protocol:       proto,
				LocalAddr:      ev.LocalAddr.String(),
				RemoteAddr:     ev.RemoteAddr.String(),
				FirstSeen:      first,
				LastSeen:       first,
				Classification: live.ClassOther,
				ChildProcess:   c.cfg.ChildProcess(ev.PID, ev.Comm, agent),
				Destination:    destinations.Other,
			}}
		}
	}
	if fromClosed && ev.Kind == EventClose {
		// Duplicate close for an already-closed flow.
		return
	}

	changed := false
	if fs.flow.Cgroup == "" {
		if cg := c.cgroupFor(ev); cg != "" {
			fs.flow.Cgroup = cg
			changed = true
		}
	}
	if fs.flow.Comm == "" && ev.Comm != "" {
		fs.flow.Comm = ev.Comm
		changed = true
	}
	if evTime.Before(fs.flow.FirstSeen) {
		fs.flow.FirstSeen = evTime
		changed = true
	}
	if evTime.After(fs.flow.LastSeen) {
		fs.flow.LastSeen = evTime
		changed = true
	}

	mark, marked := c.inference[inferenceKey{pid: ev.PID, remote: ev.RemoteAddr}]
	if marked && applyMark(fs, mark) {
		changed = true
	}

	if name, ok := c.dnsNameLocked(agent, key.remote.Addr().Unmap(), now); ok {
		if c.applyDNSNameLocked(fs, name) {
			changed = true
		}
	}
	if c.extractPayloadHostLocked(fs, ev.Payload) {
		changed = true
	}

	switch ev.Kind {
	case EventSend:
		fs.flow.BytesOut += ev.Bytes
		fs.flow.PacketsOut += packets(ev)
		changed = true
	case EventRecv:
		fs.flow.BytesIn += ev.Bytes
		fs.flow.PacketsIn += packets(ev)
		changed = true
	case EventOpen:
		// No byte or packet accounting.
	case EventClose:
		// Final state emitted below.
	}

	if c.refreshClassificationLocked(fs) {
		changed = true
	}

	if ev.Kind == EventClose {
		// Emit the final state and retire the flow.
		*out = append(*out, cloneFlow(fs.flow))
		delete(c.flows, key)
		delete(c.emitted, key)
		c.closed[key] = &closedEntry{state: fs, at: now}
		return
	}

	if fromClosed {
		ce := c.closed[key]
		ce.state = fs
		ce.at = laterTime(ce.at, evTime)
		if changed {
			*out = append(*out, cloneFlow(fs.flow))
		}
		return
	}

	if !active {
		c.flows[key] = fs
		changed = true // first event always emits
	}
	if changed {
		c.emitLocked(key, fs, now, out)
	}
}

func packets(ev SocketEvent) int64 {
	if ev.Packets == 0 && ev.Bytes > 0 {
		return 1
	}
	return ev.Packets
}

func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// applyMark notes that requests were read on a connection to the same address.
// Their host is used if nothing better is known, which is so for connections
// from before the capture.
func applyMark(fs *flowState, mark inferenceMark) bool {
	changed := false
	if mark.host != "" && fs.flow.Host != mark.host && (fs.flow.HostSource == "" || fs.flow.HostSource == "request") {
		fs.flow.Host, fs.flow.HostSource = mark.host, "request"
		changed = true
	}
	if !fs.flow.InferenceDecoded {
		fs.flow.InferenceDecoded = true
		changed = true
	}
	if fs.flow.Agent == "" && mark.agent != "" {
		fs.flow.Agent = mark.agent
		changed = true
	}
	return changed
}

func (c *Collector) dnsNameLocked(agent string, ip netip.Addr, now time.Time) (string, bool) {
	entry, ok := c.dns[dnsKey{agent: agent, ip: ip}]
	if !ok || !now.Before(entry.expiry) {
		return "", false
	}
	return entry.name, true
}

func (c *Collector) applyDNSNameLocked(fs *flowState, name string) bool {
	if name == "" {
		return false
	}
	changed := false
	if len(fs.flow.DNSNames) != 1 || fs.flow.DNSNames[0] != name {
		fs.flow.DNSNames = []string{name}
		changed = true
	}
	if fs.flow.HostSource != "sni" && fs.flow.HostSource != "http_host" {
		if fs.flow.Host != name || fs.flow.HostSource != "dns" {
			fs.flow.Host = name
			fs.flow.HostSource = "dns"
			changed = true
		}
	}
	return changed
}

func (c *Collector) extractPayloadHostLocked(fs *flowState, payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	if fs.flow.HostSource == "sni" || fs.flow.HostSource == "http_host" {
		return false
	}
	if sni, ok := ParseTLSSNI(payload); ok && sni != "" {
		if fs.flow.Host != sni || fs.flow.HostSource != "sni" {
			fs.flow.Host = sni
			fs.flow.HostSource = "sni"
			return true
		}
		return false
	}
	if host, ok := ParseHTTPHost(payload); ok && host != "" {
		if fs.flow.Host != host || fs.flow.HostSource != "http_host" {
			fs.flow.Host = host
			fs.flow.HostSource = "http_host"
			return true
		}
	}
	return false
}

func (c *Collector) refreshClassificationLocked(fs *flowState) bool {
	cls := c.classifyLocked(fs.flow.Agent, fs.flow.Host, fs.flow.InferenceDecoded)
	label := destinations.Inference
	if cls != live.ClassInference {
		label = c.cfg.Destination(fs.flow.Host)
	}
	if cls == fs.flow.Classification && label == fs.flow.Destination {
		return false
	}
	fs.flow.Classification, fs.flow.Destination = cls, label
	return true
}

func (c *Collector) classifyLocked(agent, host string, decoded bool) string {
	if decoded {
		return live.ClassInference
	}
	if host != "" && c.cfg.ProvidersFor != nil {
		providers, patterns := c.cfg.ProvidersFor(agent)
		if MatchesInferenceHost(host, providers, patterns) {
			return live.ClassInference
		}
	}
	return live.ClassOther
}

func (c *Collector) handleDNSLocked(agent string, ev SocketEvent, now time.Time, out *[]live.Flow) {
	name, addrs, ok := ParseDNSAnswer(ev.Payload)
	if !ok {
		// Queries do not alter the mapping cache.
		_, _ = ParseDNSQuery(ev.Payload)
		return
	}
	if len(addrs) == 0 {
		return
	}
	expiry := now.Add(c.cfg.DNSMapTTL)
	resolved := make(map[netip.Addr]string, len(addrs))
	for _, addr := range addrs {
		ip := addr.Unmap()
		if !ip.IsValid() {
			continue
		}
		c.dns[dnsKey{agent: agent, ip: ip}] = dnsEntry{name: name, expiry: expiry}
		resolved[ip] = name
	}
	if len(resolved) == 0 {
		return
	}
	for key, fs := range c.flows {
		if key.agent != agent {
			continue
		}
		name, ok := resolved[key.remote.Addr().Unmap()]
		if !ok {
			continue
		}
		changed := c.applyDNSNameLocked(fs, name)
		if c.refreshClassificationLocked(fs) {
			changed = true
		}
		if changed {
			c.emitLocked(key, fs, now, out)
		}
	}
}

// MarkInference records an inference stream for (pid, remote) and re-emits any
// active matching flow as decoded inference. host is where the request went.
func (c *Collector) MarkInference(pid int64, remote netip.AddrPort, agent, host string) {
	remote = normalizeAddrPort(remote)
	c.mu.Lock()
	markKey := inferenceKey{pid: pid, remote: remote}
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	mark := c.inference[markKey]
	mark = inferenceMark{agent: cmp.Or(agent, mark.agent), host: cmp.Or(strings.ToLower(host), mark.host)}
	c.inference[markKey] = mark
	now := c.cfg.Now()
	var out []live.Flow
	for key, fs := range c.flows {
		if key.pid != pid || key.remote != remote {
			continue
		}
		changed := applyMark(fs, mark)
		if c.refreshClassificationLocked(fs) {
			changed = true
		}
		if changed {
			c.emitLocked(key, fs, now, &out)
		}
	}
	c.mu.Unlock()
	c.emitAll(out)
}

// Tick emits periodic updates for active flows and retires idle flows after
// emitting their final state.
func (c *Collector) Tick(now time.Time) {
	c.mu.Lock()
	var out []live.Flow
	for key, entry := range c.dns {
		if !now.Before(entry.expiry) {
			delete(c.dns, key)
		}
	}
	for key, ce := range c.closed {
		if now.Sub(ce.at) >= c.cfg.IdleTimeout {
			delete(c.closed, key)
		}
	}
	for key, fs := range c.flows {
		if now.Sub(fs.flow.LastSeen) >= c.cfg.IdleTimeout {
			out = append(out, cloneFlow(fs.flow))
			delete(c.flows, key)
			delete(c.emitted, key)
			continue
		}
		last, ok := c.emitted[key]
		if !ok || now.Sub(last) >= c.cfg.EmitInterval {
			c.emitted[key] = now
			out = append(out, cloneFlow(fs.flow))
		}
	}
	c.mu.Unlock()
	c.emitAll(out)
}

// Run wires a Source into the collector. It refreshes the source scope and
// ticks the collector every second until the context is canceled or the source
// exits.
func (c *Collector) Run(ctx context.Context, src Source, scope func() []int64) error {
	if src == nil {
		return errors.New("flowspy: nil source")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	events := make(chan SocketEvent, 256)
	done := make(chan error, 1)
	go func() {
		err := src.Run(ctx, func(ev SocketEvent) {
			select {
			case events <- ev:
			case <-ctx.Done():
			}
		})
		close(events)
		done <- err
	}()

	applyScope := func() error {
		if scope == nil {
			return nil
		}
		return src.SetScope(scope())
	}
	if err := applyScope(); err != nil {
		return err
	}

	var wake <-chan struct{}
	if wn, ok := src.(WakeNotifier); ok {
		wake = wn.Wake()
	}
	var execs <-chan int64
	en, ok := src.(ExecNotifier)
	if ok {
		execs = en.Execs()
	}

	counter, _ := src.(LossCounter)
	var lostEvents, lostProcesses int64
	checkLosses := func() {
		if counter == nil || c.cfg.OnLoss == nil {
			return
		}
		events, processes := counter.Lost()
		if events > lostEvents || processes > lostProcesses {
			c.cfg.OnLoss(events-lostEvents, processes-lostProcesses)
			lostEvents, lostProcesses = events, processes
		}
	}
	defer checkLosses()

	allWakes := wake
	var rest <-chan time.Time

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	lossTicker := time.NewTicker(lossInterval)
	defer lossTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
			if err := applyScope(); err != nil {
				return err
			}
			wake, rest = nil, time.After(wakeInterval)
		case <-rest:
			wake, rest = allWakes, nil
		case pid := <-execs:
			if c.cfg.Attribute(pid, "") == "" {
				continue
			}
			if err := en.AddScope(pid); err != nil {
				return err
			}
		case ev, ok := <-events:
			if !ok {
				err := <-done
				if ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled)) {
					return nil
				}
				return err
			}
			c.HandleEvent(ev)
		case <-lossTicker.C:
			checkLosses()
		case <-ticker.C:
			if err := applyScope(); err != nil {
				return err
			}
			c.Tick(c.cfg.Now())
		}
	}
}
