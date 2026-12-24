package metrics

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nlm/aicapture/internal/httpstream"
)

const (
	maxRequestBody  = 1 << 20 // unless Options say otherwise
	maxResponseBody = 8 << 20
)

type Options struct {
	Providers          map[string]string
	EndpointPatterns   []string
	DetectAnyModelJSON bool
	CapturePayloads    bool
	MaxRequestBody     int // bytes kept of each request, 1 MiB if 0
}

const maxRetiredExchanges = 4096

type Extractor struct {
	// OnUnrecorded, if set, is told of requests that match no endpoint but
	// are answered like inference requests.
	OnUnrecorded func(host, path string)

	opt         Options
	states      map[string]*exchangeState
	retired     map[string]struct{}
	retiredRing []string
	retiredNext int
	roots       map[string]string // the session of each subagent
}

type exchangeState struct {
	connID   string
	streamID string
	protocol string

	startedAt time.Time
	host      string
	path      string
	method    string
	pid       int64
	pname     string
	caller    Caller

	candidate  bool
	ignored    bool
	recognized bool

	reqBuf     []byte
	reqBytes   int64
	reqDecoded int64 // body size after decompression

	requestSentAt time.Time
	model         string
	stream        bool
	provider      string
	endpoint      string

	status         int
	respHeadersAt  time.Time
	contentTypeSSE bool
	respBytes      int64
	respDecoded    int64 // body size after decompression
	respBuf        []byte
	respComplete   bool
	respEndAt      time.Time

	firstTokenAt time.Time
	lastTokenAt  time.Time
	gaps         []float64
	chunks       int
	runes        int
	hasReasoning bool

	usage      tokenUsage
	stopReason string

	sseError     string
	transportErr string
	bodyErrMsg   string
	captureErr   string

	lostBytes    int64
	reqLost      bool
	respLost     bool
	sentUnknown  bool // the request's end was only inferred
	firstUnknown bool // tokens may be missing before the first one seen
	lastUnknown  bool // tokens may be missing after the last one seen
	endUnknown   bool
}

// captureError describes everything that went wrong while observing.
func (st *exchangeState) captureError() string {
	if st.lostBytes == 0 {
		return st.captureErr
	}
	lost := fmt.Sprintf("%d bytes missing from capture", st.lostBytes)
	if st.captureErr == "" {
		return lost
	}
	return lost + "; " + st.captureErr
}

func NewExtractor(opt Options) *Extractor {
	return &Extractor{
		opt:     opt,
		states:  make(map[string]*exchangeState),
		retired: make(map[string]struct{}),
		roots:   make(map[string]string),
	}
}

func (x *Extractor) Handle(ev httpstream.Event) []Record {
	switch ev.Kind {
	case httpstream.EventRequestHeaders:
		return x.handleRequestHeaders(ev)
	case httpstream.EventRequestBodyChunk:
		return x.handleRequestBodyChunk(ev)
	case httpstream.EventRequestBodyComplete:
		return x.handleRequestBodyComplete(ev)
	case httpstream.EventResponseHeaders:
		return x.handleResponseHeaders(ev)
	case httpstream.EventResponseBodyChunk:
		return x.handleResponseBodyChunk(ev)
	case httpstream.EventSSE:
		return x.handleSSE(ev)
	case httpstream.EventResponseBodyComplete:
		return x.handleResponseBodyComplete(ev)
	case httpstream.EventDecodeError:
		return x.handleDecodeError(ev)
	case httpstream.EventDataLost:
		return x.handleDataLost(ev)
	case httpstream.EventError:
		return x.handleError(ev)
	default:
		return nil
	}
}

func (x *Extractor) getState(exchangeID string) *exchangeState {
	return x.states[exchangeID]
}

// Tracks reports whether the extractor still holds state for an exchange.
// State is dropped once an exchange is finalized or ignored.
func (x *Extractor) Tracks(exchangeID string) bool {
	return x.states[exchangeID] != nil
}

// Retired reports whether an exchange has ended and late events for it should
// be ignored. The retired set is bounded so it does not grow without limit.
func (x *Extractor) Retired(exchangeID string) bool {
	_, ok := x.retired[exchangeID]
	return ok
}

// ClearRetired forgets a retired exchange ID so a reused connection/stream ID
// can start a fresh exchange.
func (x *Extractor) ClearRetired(exchangeID string) {
	if _, ok := x.retired[exchangeID]; !ok {
		return
	}
	delete(x.retired, exchangeID)
	for i, id := range x.retiredRing {
		if id == exchangeID {
			x.retiredRing[i] = ""
		}
	}
}

func (x *Extractor) retire(exchangeID string) {
	if _, ok := x.retired[exchangeID]; ok {
		return
	}
	if len(x.retiredRing) < maxRetiredExchanges {
		x.retiredRing = append(x.retiredRing, exchangeID)
	} else {
		old := x.retiredRing[x.retiredNext]
		if old != "" {
			delete(x.retired, old)
		}
		x.retiredRing[x.retiredNext] = exchangeID
		x.retiredNext = (x.retiredNext + 1) % maxRetiredExchanges
	}
	x.retired[exchangeID] = struct{}{}
}

func (x *Extractor) deleteState(exchangeID string) {
	delete(x.states, exchangeID)
	x.retire(exchangeID)
}

func (x *Extractor) ensureState(ev httpstream.Event) *exchangeState {
	if st := x.states[ev.ExchangeID]; st != nil {
		return st
	}
	if x.Retired(ev.ExchangeID) {
		return nil
	}
	st := &exchangeState{
		connID:    ev.ConnectionID,
		streamID:  ev.StreamID,
		startedAt: ev.Time,
		pid:       ev.PID,
		pname:     ev.PName,
	}
	x.states[ev.ExchangeID] = st
	return st
}

func (x *Extractor) handleRequestHeaders(ev httpstream.Event) []Record {
	if ev.Request == nil {
		return nil
	}
	x.ClearRetired(ev.ExchangeID)
	st := x.ensureState(ev)
	if st == nil {
		return nil
	}
	st.connID = ev.ConnectionID
	st.streamID = ev.StreamID
	st.protocol = ev.Request.Protocol
	st.startedAt = ev.Time
	st.host = ev.Request.Host
	st.path = ev.Request.Path
	st.method = ev.Request.Method
	st.pid = ev.PID
	st.pname = ev.PName
	st.caller = x.callerFromHeaders(ev.Request.Headers)
	st.candidate = strings.EqualFold(st.method, "POST") && endpointMatchesHost(ev.Request.Host, ev.Request.Path, x.opt.EndpointPatterns)
	st.provider = providerFor(ev.Request.Host, x.opt.Providers)
	st.endpoint = stripQuery(ev.Request.Path)
	st.model, st.stream = geminiPath(st.endpoint)
	return nil
}

func (x *Extractor) handleRequestBodyChunk(ev httpstream.Event) []Record {
	st := x.getState(ev.ExchangeID)
	if st == nil || st.ignored || st.recognized {
		return nil
	}
	st.reqBytes += int64(ev.WireSize())
	st.reqDecoded += int64(len(ev.Data))
	// A small limit is only about what is kept: the model is still looked for.
	if limit := max(x.opt.MaxRequestBody, maxRequestBody); len(st.reqBuf) < limit {
		room := limit - len(st.reqBuf)
		data := ev.Data
		if len(data) > room {
			data = data[:room]
		}
		st.reqBuf = append(st.reqBuf, data...)
	}
	return nil
}

func (x *Extractor) handleRequestBodyComplete(ev httpstream.Event) []Record {
	st := x.getState(ev.ExchangeID)
	if st == nil || st.ignored {
		return nil
	}
	if st.recognized {
		return nil
	}
	if st.reqLost && !st.respHeadersAt.IsZero() {
		st.sentUnknown = true
	} else {
		st.requestSentAt = ev.Time
	}
	x.applyRequestJSON(st)
	detect := x.opt.DetectAnyModelJSON && strings.EqualFold(st.method, "POST") && st.model != ""
	if !st.candidate && !detect {
		st.ignored = true
		st.reqBuf, st.respBuf = nil, nil
		if x.OnUnrecorded == nil || st.respComplete || !strings.EqualFold(st.method, "POST") || !st.respHeadersAt.IsZero() && !st.contentTypeSSE {
			x.deleteState(ev.ExchangeID)
		}
		return nil // otherwise the answer tells more
	}
	st.recognized = true
	records := []Record{x.pending(ev.ExchangeID, st)}
	if st.respComplete {
		records = append(records, x.finalize(ev.ExchangeID, st, st.respEndAt))
		x.deleteState(ev.ExchangeID)
	}
	return records
}

// pending describes a request that is still running.
func (x *Extractor) pending(exchangeID string, st *exchangeState) Record {
	rec := Record{
		ExchangeID:        exchangeID,
		ConnectionID:      st.connID,
		StreamID:          st.streamID,
		Protocol:          st.protocol,
		StartedAt:         st.startedAt,
		Provider:          st.provider,
		Host:              st.host,
		Endpoint:          st.endpoint,
		Method:            st.method,
		Model:             st.model,
		PID:               st.pid,
		PName:             st.pname,
		Caller:            st.caller,
		Stream:            st.stream,
		Status:            st.status,
		RequestBytes:      st.reqBytes,
		RequestSentAt:     st.requestSentAt,
		ResponseHeadersAt: st.respHeadersAt,
		FirstTokenAt:      st.firstTokenAt,
	}
	if !st.requestSentAt.IsZero() && !st.sentUnknown {
		if !st.respHeadersAt.IsZero() {
			rec.HeadersMS = new(milliseconds(st.respHeadersAt.Sub(st.requestSentAt)))
		}
		if !st.firstTokenAt.IsZero() && !st.firstUnknown {
			rec.TTFTMS = new(milliseconds(st.firstTokenAt.Sub(st.requestSentAt)))
		}
	}
	if x.opt.CapturePayloads {
		x.keepRequest(&rec, st)
	}
	return rec
}

func (x *Extractor) keepRequest(rec *Record, st *exchangeState) {
	body := st.reqBuf[:min(len(st.reqBuf), cmp.Or(x.opt.MaxRequestBody, maxRequestBody))]
	rec.RequestPayload = bytes.Clone(body)
	rec.RequestPayloadTruncated = st.reqDecoded > int64(len(body))
}

func milliseconds(d time.Duration) float64 { return d.Seconds() * 1000 }

func (x *Extractor) applyRequestJSON(st *exchangeState) {
	obj := jsonObject(st.reqBuf)
	if s, ok := obj["model"].(string); ok {
		st.model = s
	}
	if b, ok := obj["stream"].(bool); ok {
		st.stream = st.stream || b
	}
	if c, ok := x.callerFromBody(obj["client_metadata"]); ok {
		st.caller = c
	}
}

func (x *Extractor) handleResponseHeaders(ev httpstream.Event) []Record {
	if ev.Response == nil {
		return nil
	}
	if ev.Response.Status >= 100 && ev.Response.Status < 200 && ev.Response.Status != 101 {
		return nil
	}
	st := x.ensureState(ev)
	if st == nil {
		return nil
	}
	st.status = ev.Response.Status
	st.respHeadersAt = ev.Time
	ct := headerValue(ev.Response.Headers, "Content-Type")
	if mt, _, err := mime.ParseMediaType(ct); err == nil && mt == "text/event-stream" {
		st.contentTypeSSE = true
	}
	st.stream = st.stream || st.contentTypeSSE
	if st.ignored && !st.contentTypeSSE {
		x.deleteState(ev.ExchangeID)
	}
	return nil
}

func (x *Extractor) handleResponseBodyChunk(ev httpstream.Event) []Record {
	st := x.getState(ev.ExchangeID)
	if st == nil || st.ignored {
		return nil
	}
	st.respBytes += int64(ev.WireSize())
	st.respDecoded += int64(len(ev.Data))
	if len(st.respBuf) < maxResponseBody {
		room := maxResponseBody - len(st.respBuf)
		data := ev.Data
		if len(data) > room {
			data = data[:room]
		}
		st.respBuf = append(st.respBuf, data...)
	}
	return nil
}

func (x *Extractor) handleSSE(ev httpstream.Event) []Record {
	if ev.SSE == nil {
		return nil
	}
	st := x.getState(ev.ExchangeID)
	if st == nil {
		return nil
	}
	if st.ignored {
		out := parseSSE(*ev.SSE)
		if out.Content && x.OnUnrecorded != nil {
			x.OnUnrecorded(st.host, st.endpoint)
		}
		if out.Content || out.Done {
			x.deleteState(ev.ExchangeID)
		}
		return nil
	}
	st.stream = true
	out := parseSSE(*ev.SSE)
	if out.Model != "" {
		st.model = out.Model
	}
	if st.model == "" {
		st.model = out.ModelHint
	}
	st.usage.merge(out.tokenUsage)
	if out.StopReason != "" {
		st.stopReason = out.StopReason
	}
	if out.Error != "" {
		st.sseError = out.Error
	}
	if out.Reasoning {
		st.hasReasoning = true
	}
	first := false
	if out.Content {
		first = st.firstTokenAt.IsZero()
		if first {
			st.firstTokenAt = ev.Time
			st.firstUnknown = st.respLost
		} else if !st.lastUnknown {
			gap := ev.Time.Sub(st.lastTokenAt).Seconds() * 1000
			st.gaps = append(st.gaps, gap)
		}
		st.lastTokenAt = ev.Time
		st.lastUnknown = false
		st.chunks++
		st.runes += out.Runes
	}
	if out.Done {
		st.respComplete = true
		st.respEndAt = ev.Time
		if !st.recognized {
			return nil
		}
		rec := x.finalize(ev.ExchangeID, st, ev.Time)
		x.deleteState(ev.ExchangeID)
		return []Record{rec}
	}
	if first && st.recognized {
		return []Record{x.pending(ev.ExchangeID, st)}
	}
	return nil
}

func (x *Extractor) handleResponseBodyComplete(ev httpstream.Event) []Record {
	st := x.getState(ev.ExchangeID)
	if st == nil {
		return nil
	}
	if st.ignored {
		x.deleteState(ev.ExchangeID)
		return nil
	}
	if !st.contentTypeSSE {
		parseResponseJSON(st)
	}
	st.respComplete = true
	st.respEndAt = ev.Time
	if !st.recognized {
		return nil
	}
	rec := x.finalize(ev.ExchangeID, st, ev.Time)
	x.deleteState(ev.ExchangeID)
	return []Record{rec}
}

func (x *Extractor) handleDecodeError(ev httpstream.Event) []Record {
	if st := x.getState(ev.ExchangeID); st != nil && st.captureErr == "" && ev.Err != nil {
		st.captureErr = ev.Err.Error()
	}
	return nil
}

func (x *Extractor) handleDataLost(ev httpstream.Event) []Record {
	st := x.getState(ev.ExchangeID)
	if st == nil {
		return nil
	}
	st.lostBytes += ev.Lost
	if ev.Direction == "request" {
		st.reqLost = true
	} else {
		st.respLost = true
		st.lastUnknown = true
	}
	return nil
}

func (x *Extractor) handleError(ev httpstream.Event) []Record {
	st := x.getState(ev.ExchangeID)
	if st == nil {
		x.retire(ev.ExchangeID)
		return nil
	}
	if st.ignored {
		x.deleteState(ev.ExchangeID)
		return nil
	}
	if !st.recognized {
		x.applyRequestJSON(st)
		detect := x.opt.DetectAnyModelJSON && strings.EqualFold(st.method, "POST") && st.model != ""
		if !st.candidate && !detect {
			x.deleteState(ev.ExchangeID)
			return nil
		}
		if st.requestSentAt.IsZero() {
			st.requestSentAt = st.startedAt
		}
		st.recognized = true
	}
	lost := errors.Is(ev.Err, httpstream.ErrDataLost)
	if lost || st.lostBytes > 0 && errors.Is(ev.Err, httpstream.ErrIncomplete) {
		st.endUnknown = true
		if st.lostBytes == 0 && st.captureErr == "" {
			st.captureErr = ev.Err.Error()
		}
	} else if st.transportErr == "" {
		if ev.Err != nil {
			st.transportErr = ev.Err.Error()
		} else {
			st.transportErr = "error"
		}
	}
	endAt := ev.Time
	if endAt.IsZero() {
		endAt = time.Now()
	}
	rec := x.finalize(ev.ExchangeID, st, endAt)
	x.deleteState(ev.ExchangeID)
	return []Record{rec}
}

func (x *Extractor) finalize(exchangeID string, st *exchangeState, endAt time.Time) Record {
	rec := Record{
		ExchangeID:        exchangeID,
		ConnectionID:      st.connID,
		StreamID:          st.streamID,
		Protocol:          st.protocol,
		StartedAt:         st.startedAt,
		Finished:          true,
		Provider:          st.provider,
		Host:              st.host,
		Endpoint:          st.endpoint,
		Method:            st.method,
		Model:             st.model,
		PID:               st.pid,
		PName:             st.pname,
		Caller:            st.caller,
		Stream:            st.stream,
		HasReasoning:      st.hasReasoning,
		Status:            st.status,
		RequestBytes:      st.reqBytes,
		ResponseBytes:     st.respBytes,
		RequestSentAt:     st.requestSentAt,
		ResponseHeadersAt: st.respHeadersAt,
		FirstTokenAt:      st.firstTokenAt,
		LastTokenAt:       st.lastTokenAt,
		EndAt:             endAt,
		StopReason:        st.stopReason,
	}
	if x.opt.CapturePayloads {
		x.keepRequest(&rec, st)
		rec.ResponsePayload = append([]byte(nil), st.respBuf...)
		rec.ResponsePayloadTruncated = st.respDecoded > int64(len(st.respBuf))
	}
	captureErr := st.captureError()
	baseStart := st.requestSentAt
	if baseStart.IsZero() {
		baseStart = st.startedAt
	}
	if !st.respHeadersAt.IsZero() && !baseStart.IsZero() && !st.sentUnknown {
		v := st.respHeadersAt.Sub(baseStart).Seconds() * 1000
		rec.HeadersMS = &v
	}
	if !st.requestSentAt.IsZero() && !endAt.IsZero() && !st.endUnknown {
		v := endAt.Sub(st.requestSentAt).Seconds() * 1000
		rec.TotalMS = &v
	}
	if st.stream {
		if !st.firstTokenAt.IsZero() && !st.requestSentAt.IsZero() && !st.firstUnknown {
			v := st.firstTokenAt.Sub(st.requestSentAt).Seconds() * 1000
			rec.TTFTMS = &v
		}
		if !st.firstTokenAt.IsZero() && !st.lastTokenAt.IsZero() && !st.firstUnknown && !st.lastUnknown {
			v := st.lastTokenAt.Sub(st.firstTokenAt).Seconds() * 1000
			rec.GenerationMS = &v
		}
		if !st.respLost && (captureErr == "" || st.chunks > 0) {
			rec.Chunks = new(st.chunks)
		}
		if len(st.gaps) > 0 {
			gaps := append([]float64(nil), st.gaps...)
			sort.Float64s(gaps)
			p50 := Percentile(gaps, 50)
			p95 := Percentile(gaps, 95)
			gapMax := gaps[len(gaps)-1]
			rec.GapP50MS = &p50
			rec.GapP95MS = &p95
			rec.GapMaxMS = &gapMax
		}
	}
	rec.InputTokens = st.usage.Input
	rec.CacheReadTokens = st.usage.CacheRead
	rec.CacheWriteTokens = st.usage.CacheWrite
	if st.usage.Output != nil {
		rec.OutputTokens = st.usage.Output
	} else if captureErr == "" {
		rec.OutputTokensEstimated = new(int64(st.runes / 4))
	}
	knownOutput := rec.OutputTokens != nil || rec.OutputTokensEstimated != nil
	if st.stream && knownOutput && rec.GenerationMS != nil && *rec.GenerationMS > 0 {
		var tokens int64
		if rec.OutputTokens != nil {
			tokens = *rec.OutputTokens
		} else if rec.OutputTokensEstimated != nil {
			tokens = *rec.OutputTokensEstimated
		}
		v := float64(tokens) / (*rec.GenerationMS / 1000.0)
		rec.OutputTPS = &v
	}
	rec.Error = computeError(st)
	rec.CaptureError = captureErr
	return rec
}

func computeError(st *exchangeState) string {
	if st.transportErr != "" {
		return st.transportErr
	}
	if st.sseError != "" {
		return st.sseError
	}
	if st.status >= 400 {
		if st.bodyErrMsg != "" {
			return fmt.Sprintf("http %d: %s", st.status, st.bodyErrMsg)
		}
		return fmt.Sprintf("http %d", st.status)
	}
	if st.bodyErrMsg != "" {
		return st.bodyErrMsg
	}
	return ""
}

func parseResponseJSON(st *exchangeState) {
	if len(st.respBuf) == 0 {
		return
	}
	if bytes.HasPrefix(bytes.TrimSpace(st.respBuf), []byte("[")) {
		// Gemini streams a JSON array of chunks unless asked for SSE.
		var chunks []map[string]any
		if json.Unmarshal(st.respBuf, &chunks) == nil {
			for _, obj := range chunks {
				parseResponseObject(st, obj)
			}
		}
		return
	}
	var obj map[string]any
	if json.Unmarshal(st.respBuf, &obj) == nil {
		parseResponseObject(st, obj)
	}
}

func parseResponseObject(st *exchangeState, obj map[string]any) {
	if body, ok := geminiBody(obj); ok {
		out := parseGemini(body)
		if st.model == "" {
			st.model = out.ModelHint
		}
		st.usage.merge(out.tokenUsage)
		st.runes += out.Runes
		st.hasReasoning = st.hasReasoning || out.Reasoning
		st.stopReason = cmp.Or(out.StopReason, st.stopReason)
		st.bodyErrMsg = cmp.Or(out.Error, st.bodyErrMsg)
		return
	}
	if st.model == "" {
		st.model, _ = obj["model"].(string)
	}
	st.usage.merge(parseUsage(obj["usage"]))
	st.bodyErrMsg = cmp.Or(errorMessage(obj["error"]), st.bodyErrMsg)
	if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
		if cm, ok := choices[0].(map[string]any); ok {
			if msg, ok := cm["message"].(map[string]any); ok {
				if s, ok := msg["content"].(string); ok {
					st.runes += utf8.RuneCountInString(s)
				}
			}
		}
	}
	if content, ok := obj["content"].([]any); ok {
		for _, block := range content {
			bm, ok := block.(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := bm["type"].(string); typ == "text" {
				if s, ok := bm["text"].(string); ok {
					st.runes += utf8.RuneCountInString(s)
				}
			}
		}
	}
}

func headerValue(h map[string][]string, name string) string {
	for k, vals := range h {
		if strings.EqualFold(k, name) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

func stripQuery(path string) string {
	if idx := strings.IndexByte(path, '?'); idx >= 0 {
		return path[:idx]
	}
	return path
}

func endpointMatches(path string, patterns []string) bool {
	return endpointMatchesHost("", path, patterns)
}

func endpointMatchesHost(host, path string, patterns []string) bool {
	p := stripQuery(path)
	h := hostWithoutPort(host)
	for _, pat := range patterns {
		if pat == "" {
			continue
		}
		if strings.HasPrefix(pat, "/") {
			if pathPatternMatch(pat, p) {
				return true
			}
			continue
		}
		pat = strings.TrimPrefix(strings.TrimPrefix(pat, "https://"), "http://")
		phost, ppath := pat, ""
		if idx := strings.IndexByte(pat, '/'); idx >= 0 {
			phost, ppath = pat[:idx], pat[idx:]
		}
		if h == "" || !globMatch(strings.ToLower(hostWithoutPort(phost)), strings.ToLower(h)) {
			continue
		}
		if ppath == "" || pathPatternMatch(ppath, p) {
			return true
		}
	}
	return false
}

func pathPatternMatch(pattern, p string) bool {
	if !strings.ContainsAny(pattern, "*?") {
		return strings.HasSuffix(p, pattern)
	}
	for i := 0; i < len(p); i++ {
		if p[i] == '/' && globMatch(pattern, p[i:]) {
			return true
		}
	}
	return false
}

func globMatch(pattern, s string) bool {
	pi, si := 0, 0
	star, match := -1, 0
	for si < len(s) {
		if pi < len(pattern) && (pattern[pi] == s[si] || (pattern[pi] == '?' && s[si] != '/')) {
			pi++
			si++
			continue
		}
		if pi < len(pattern) && pattern[pi] == '*' {
			star = pi
			match = si
			pi++
			continue
		}
		if star >= 0 {
			if s[match] == '/' {
				return false
			}
			pi = star + 1
			match++
			si = match
			continue
		}
		return false
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func hostWithoutPort(host string) string {
	hostname := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		hostname = h
	} else if strings.Count(host, ":") == 1 {
		if idx := strings.LastIndexByte(host, ':'); idx > 0 {
			if _, err := strconv.Atoi(host[idx+1:]); err == nil {
				hostname = host[:idx]
			}
		}
	}
	return hostname
}

func providerFor(host string, providers map[string]string) string {
	hostname := hostWithoutPort(host)
	if providers != nil {
		if p, ok := providers[hostname]; ok {
			return p
		}
		for k, v := range providers {
			if strings.EqualFold(k, hostname) {
				return v
			}
		}
	}
	return hostname
}
