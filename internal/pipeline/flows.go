package pipeline

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"aicapture/internal/ecapture"
	"aicapture/internal/httpstream"
	"aicapture/internal/store"
)

const flowSaveInterval = 500 * time.Millisecond

type flowState struct {
	flow      store.ExternalFlow
	lastSaved time.Time
	dirty     bool
}

type flowTracker struct {
	st    *store.Store
	logf  func(string, ...any)
	flows map[string]*flowState
}

func newFlowTracker(st *store.Store, logf func(string, ...any)) *flowTracker {
	return &flowTracker{st: st, logf: logf, flows: make(map[string]*flowState)}
}

func hostPort(host string, port uint32) string {
	if host == "" {
		return ""
	}
	if port == 0 {
		return host
	}
	return net.JoinHostPort(host, strconv.FormatUint(uint64(port), 10))
}

func flowRecordBytes(rec ecapture.Record) int64 {
	if len(rec.Data) > 0 {
		return int64(len(rec.Data))
	}
	return int64(rec.Length)
}

func metadataHost(meta map[string]any) string {
	for _, key := range []string{"sni", "server_name", "servername", "host", "hostname"} {
		v, ok := meta[key]
		if !ok {
			continue
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func flowKey(probe, connID string) string {
	return probe + "|" + connID
}

func (t *flowTracker) save(st *flowState, now time.Time) {
	st.dirty = false
	st.lastSaved = now
	if t.st == nil {
		return
	}
	if err := t.st.SaveExternalFlow(st.flow); err != nil && t.logf != nil {
		t.logf("store save error: external flow: %v", err)
	}
}

func (t *flowTracker) maybeSave(st *flowState, at time.Time, force bool) {
	if !st.dirty {
		return
	}
	if force || st.lastSaved.IsZero() || at.Sub(st.lastSaved) >= flowSaveInterval {
		t.save(st, at)
	}
}

func (t *flowTracker) ObserveRecord(rec ecapture.Record) {
	connID := rec.ConnectionID
	if connID == "" {
		connID = hostPort(rec.SrcIP, rec.SrcPort) + ">" + hostPort(rec.DstIP, rec.DstPort)
	}
	key := flowKey(rec.Probe, connID)
	st := t.flows[key]
	if st == nil {
		st = &flowState{flow: store.ExternalFlow{
			FlowID:       key,
			Probe:        rec.Probe,
			ConnectionID: connID,
		}}
		t.flows[key] = st
	}
	f := &st.flow
	if f.FirstSeen.IsZero() || (!rec.Time.IsZero() && rec.Time.Before(f.FirstSeen)) {
		f.FirstSeen = rec.Time
	}
	if rec.Time.After(f.LastSeen) {
		f.LastSeen = rec.Time
	}
	if rec.PID != 0 {
		f.PID = rec.PID
	}
	if rec.PName != "" {
		f.PName = rec.PName
	}
	if f.Protocol == "" && rec.Proto != "" {
		f.Protocol = rec.Proto
	}
	src := hostPort(rec.SrcIP, rec.SrcPort)
	dst := hostPort(rec.DstIP, rec.DstPort)
	n := flowRecordBytes(rec)
	wasIn := f.BytesIn
	switch rec.Direction {
	case "request":
		if f.LocalAddr == "" {
			f.LocalAddr = src
		}
		if f.RemoteAddr == "" {
			f.RemoteAddr = dst
		}
		f.BytesOut += n
	case "response":
		if f.RemoteAddr == "" {
			f.RemoteAddr = src
		}
		if f.LocalAddr == "" {
			f.LocalAddr = dst
		}
		f.BytesIn += n
	default:
		if f.LocalAddr == "" {
			f.LocalAddr = src
		}
		if f.RemoteAddr == "" {
			f.RemoteAddr = dst
		}
	}
	if f.Host == "" {
		f.Host = metadataHost(rec.Metadata)
	}
	if rec.Kind == "stream_end" {
		f.Closed = true
	}
	st.dirty = true
	force := rec.Kind == "stream_end" || (rec.Direction == "response" && wasIn == 0)
	t.maybeSave(st, rec.Time, force)
}

func (t *flowTracker) ObserveEvent(ev httpstream.Event) {
	connID := ev.ConnectionID
	if connID == "" {
		return
	}
	key := flowKey(ev.Probe, connID)
	st := t.flows[key]
	if st == nil {
		st = &flowState{flow: store.ExternalFlow{
			FlowID:       key,
			Probe:        ev.Probe,
			ConnectionID: connID,
		}}
		t.flows[key] = st
	}
	f := &st.flow
	if f.FirstSeen.IsZero() {
		f.FirstSeen = ev.Time
	}
	if ev.Time.After(f.LastSeen) {
		f.LastSeen = ev.Time
	}
	if ev.PID != 0 {
		f.PID = ev.PID
	}
	if ev.PName != "" {
		f.PName = ev.PName
	}
	switch ev.Kind {
	case httpstream.EventRequestHeaders:
		if ev.Request != nil {
			f.Requests++
			if f.Host == "" && ev.Request.Host != "" {
				f.Host = ev.Request.Host
			}
			if f.Protocol == "" && ev.Request.Protocol != "" {
				f.Protocol = ev.Request.Protocol
			}
			st.dirty = true
		}
	case httpstream.EventResponseHeaders:
		if ev.Response != nil && ev.Response.Status >= 400 {
			f.Errors++
			st.dirty = true
		}
	case httpstream.EventError:
		f.Errors++
		if errors.Is(ev.Err, httpstream.ErrUnparsed) {
			f.Unparsed = true
		}
		st.dirty = true
	}
	if st.dirty {
		t.maybeSave(st, ev.Time, ev.Kind == httpstream.EventError || ev.Kind == httpstream.EventRequestHeaders)
	}
}

func (t *flowTracker) Flush(now time.Time) {
	for _, st := range t.flows {
		if st.dirty {
			t.save(st, now)
		}
	}
}

func (t *flowTracker) String() string {
	return fmt.Sprintf("flows=%d", len(t.flows))
}
