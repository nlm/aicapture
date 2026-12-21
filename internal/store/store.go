package store

import (
	"database/sql"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"aicapture/internal/metrics"
)

type Store struct {
	db *sql.DB
}

type OpEvent struct {
	Time    time.Time
	Level   string
	Probe   string
	Code    string
	Message string
	Count   int64
}

type Query struct {
	Since        time.Time
	Provider     string
	Model        string
	Process      string
	Filter       string
	Limit        int
	OnlyFinished bool
}

type AggregateRow struct {
	Provider     string
	Model        string
	Stream       bool
	Count        int64
	Errors       int64
	TTFTP50      *float64
	TTFTP95      *float64
	TotalP50     *float64
	TotalP95     *float64
	TPSP50       *float64
	GapP50       *float64
	GapP95       *float64
	InputTokens  int64
	OutputTokens int64
}

type ExternalFlow struct {
	FlowID       string
	Probe        string
	ConnectionID string
	FirstSeen    time.Time
	LastSeen     time.Time
	PID          int64
	PName        string
	LocalAddr    string
	RemoteAddr   string
	Host         string
	Protocol     string
	BytesOut     int64
	BytesIn      int64
	Requests     int64
	Errors       int64
	Unparsed     bool
	Closed       bool
}

const schema = `
CREATE TABLE IF NOT EXISTS requests (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	exchange_id TEXT NOT NULL UNIQUE,
	connection_id TEXT NOT NULL DEFAULT '',
	stream_id TEXT NOT NULL DEFAULT '',
	protocol TEXT NOT NULL DEFAULT '',
	started_at INTEGER NOT NULL DEFAULT 0,
	finished INTEGER NOT NULL DEFAULT 0,
	provider TEXT NOT NULL DEFAULT '',
	host TEXT NOT NULL DEFAULT '',
	endpoint TEXT NOT NULL DEFAULT '',
	method TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	pid INTEGER NOT NULL DEFAULT 0,
	pname TEXT NOT NULL DEFAULT '',
	stream INTEGER NOT NULL DEFAULT 0,
	has_reasoning INTEGER NOT NULL DEFAULT 0,
	status INTEGER NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	request_bytes INTEGER NOT NULL DEFAULT 0,
	response_bytes INTEGER NOT NULL DEFAULT 0,
	request_sent_at INTEGER NOT NULL DEFAULT 0,
	response_headers_at INTEGER NOT NULL DEFAULT 0,
	first_token_at INTEGER NOT NULL DEFAULT 0,
	last_token_at INTEGER NOT NULL DEFAULT 0,
	end_at INTEGER NOT NULL DEFAULT 0,
	headers_ms REAL,
	ttft_ms REAL,
	generation_ms REAL,
	total_ms REAL,
	chunks INTEGER,
	input_tokens INTEGER,
	output_tokens INTEGER,
	output_tokens_estimated INTEGER,
	gap_p50_ms REAL,
	gap_p95_ms REAL,
	gap_max_ms REAL,
	output_tps REAL,
	stop_reason TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_requests_started ON requests(started_at);
CREATE INDEX IF NOT EXISTS idx_requests_group ON requests(provider, model, started_at);
CREATE TABLE IF NOT EXISTS ops_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	time INTEGER NOT NULL DEFAULT 0,
	level TEXT NOT NULL DEFAULT '',
	probe TEXT NOT NULL DEFAULT '',
	code TEXT NOT NULL DEFAULT '',
	message TEXT NOT NULL DEFAULT '',
	count INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_ops_time ON ops_events(time);
CREATE TABLE IF NOT EXISTS external_traffic (
	flow_id TEXT PRIMARY KEY,
	probe TEXT NOT NULL DEFAULT '',
	connection_id TEXT NOT NULL DEFAULT '',
	first_seen INTEGER NOT NULL DEFAULT 0,
	last_seen INTEGER NOT NULL DEFAULT 0,
	pid INTEGER NOT NULL DEFAULT 0,
	pname TEXT NOT NULL DEFAULT '',
	local_addr TEXT NOT NULL DEFAULT '',
	remote_addr TEXT NOT NULL DEFAULT '',
	host TEXT NOT NULL DEFAULT '',
	protocol TEXT NOT NULL DEFAULT '',
	bytes_out INTEGER NOT NULL DEFAULT 0,
	bytes_in INTEGER NOT NULL DEFAULT 0,
	requests INTEGER NOT NULL DEFAULT 0,
	errors INTEGER NOT NULL DEFAULT 0,
	unparsed INTEGER NOT NULL DEFAULT 0,
	closed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_external_traffic_last_seen ON external_traffic(last_seen);
`

const requestColumns = `exchange_id, connection_id, stream_id, protocol, started_at, finished,
	provider, host, endpoint, method, model, pid, pname, stream, has_reasoning, status, error,
	request_bytes, response_bytes, request_sent_at, response_headers_at, first_token_at,
	last_token_at, end_at, headers_ms, ttft_ms, generation_ms, total_ms, chunks, input_tokens,
	output_tokens, output_tokens_estimated, gap_p50_ms, gap_p95_ms, gap_max_ms, output_tps, stop_reason`

const upsertSQL = `INSERT INTO requests (
	exchange_id, connection_id, stream_id, protocol, started_at, finished,
	provider, host, endpoint, method, model, pid, pname, stream, has_reasoning, status, error,
	request_bytes, response_bytes, request_sent_at, response_headers_at, first_token_at,
	last_token_at, end_at, headers_ms, ttft_ms, generation_ms, total_ms, chunks, input_tokens,
	output_tokens, output_tokens_estimated, gap_p50_ms, gap_p95_ms, gap_max_ms, output_tps, stop_reason, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(exchange_id) DO UPDATE SET
	connection_id = excluded.connection_id,
	stream_id = excluded.stream_id,
	protocol = excluded.protocol,
	started_at = excluded.started_at,
	finished = excluded.finished,
	provider = excluded.provider,
	host = excluded.host,
	endpoint = excluded.endpoint,
	method = excluded.method,
	model = excluded.model,
	pid = excluded.pid,
	pname = excluded.pname,
	stream = excluded.stream,
	has_reasoning = excluded.has_reasoning,
	status = excluded.status,
	error = excluded.error,
	request_bytes = excluded.request_bytes,
	response_bytes = excluded.response_bytes,
	request_sent_at = excluded.request_sent_at,
	response_headers_at = excluded.response_headers_at,
	first_token_at = excluded.first_token_at,
	last_token_at = excluded.last_token_at,
	end_at = excluded.end_at,
	headers_ms = excluded.headers_ms,
	ttft_ms = excluded.ttft_ms,
	generation_ms = excluded.generation_ms,
	total_ms = excluded.total_ms,
	chunks = excluded.chunks,
	input_tokens = excluded.input_tokens,
	output_tokens = excluded.output_tokens,
	output_tokens_estimated = excluded.output_tokens_estimated,
	gap_p50_ms = excluded.gap_p50_ms,
	gap_p95_ms = excluded.gap_p95_ms,
	gap_max_ms = excluded.gap_max_ms,
	output_tps = excluded.output_tps,
	stop_reason = excluded.stop_reason`

func fixOwnership(path string, mode os.FileMode) {
	if mode != 0 {
		_ = os.Chmod(path, mode)
	}
	grp, err := user.LookupGroup("aicapture")
	if err != nil {
		return
	}
	gid, err := strconv.Atoi(grp.Gid)
	if err != nil {
		return
	}
	_ = os.Chown(path, -1, gid)
}

func fixDBFiles(path string) {
	fixOwnership(path, 0o640)
	fixOwnership(path+"-wal", 0o640)
	fixOwnership(path+"-shm", 0o640)
}

func Open(path string) (*Store, error) {
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			_, statErr := os.Stat(dir)
			created := os.IsNotExist(statErr)
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("create db dir: %w", err)
			}
			if created {
				fixOwnership(dir, 0o750)
			} else {
				fixOwnership(dir, 0)
			}
		}
	}
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		fixDBFiles(path)
	}
	return &Store{db: db}, nil
}

func OpenOrInitReadOnly(path string) (*Store, error) {
	if path != "" && path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			st, err := Open(path)
			if err != nil {
				return nil, err
			}
			if err := st.Close(); err != nil {
				return nil, err
			}
		}
	}
	return OpenReadOnly(path)
}

func OpenReadOnly(path string) (*Store, error) {
	dsn := "file:" + path + "?mode=ro&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err == nil {
		db.SetMaxOpenConns(1)
		if pingErr := db.Ping(); pingErr == nil {
			return &Store{db: db}, nil
		} else {
			err = pingErr
			_ = db.Close()
		}
	}
	if st, statErr := os.Stat(path + "-wal"); statErr != nil || st.Size() == 0 {
		immDSN := "file:" + path + "?mode=ro&immutable=1&_pragma=busy_timeout(5000)"
		if db2, err2 := sql.Open("sqlite", immDSN); err2 == nil {
			db2.SetMaxOpenConns(1)
			if pingErr := db2.Ping(); pingErr == nil {
				return &Store{db: db2}, nil
			}
			_ = db2.Close()
		}
	}
	return nil, fmt.Errorf("open read-only db %s: %w (ensure the db and -wal/-shm files are group-readable and the state directory is writable, or keep the writer running)", path, err)
}

func (s *Store) Close() error {
	return s.db.Close()
}

func encodeTime(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func decodeTime(ns int64) time.Time {
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func (s *Store) Save(r metrics.Record) error {
	_, err := s.db.Exec(upsertSQL,
		r.ExchangeID,
		r.ConnectionID,
		r.StreamID,
		r.Protocol,
		encodeTime(r.StartedAt),
		boolInt(r.Finished),
		r.Provider,
		r.Host,
		r.Endpoint,
		r.Method,
		r.Model,
		r.PID,
		r.PName,
		boolInt(r.Stream),
		boolInt(r.HasReasoning),
		r.Status,
		r.Error,
		r.RequestBytes,
		r.ResponseBytes,
		encodeTime(r.RequestSentAt),
		encodeTime(r.ResponseHeadersAt),
		encodeTime(r.FirstTokenAt),
		encodeTime(r.LastTokenAt),
		encodeTime(r.EndAt),
		nullableFloat(r.HeadersMS),
		nullableFloat(r.TTFTMS),
		nullableFloat(r.GenerationMS),
		nullableFloat(r.TotalMS),
		nullableInt(r.Chunks),
		nullableInt64(r.InputTokens),
		nullableInt64(r.OutputTokens),
		nullableInt64(r.OutputTokensEstimated),
		nullableFloat(r.GapP50MS),
		nullableFloat(r.GapP95MS),
		nullableFloat(r.GapMaxMS),
		nullableFloat(r.OutputTPS),
		r.StopReason,
		time.Now().UnixNano(),
	)
	if err != nil {
		return fmt.Errorf("save request %s: %w", r.ExchangeID, err)
	}
	return nil
}

func nullFloatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}

func nullIntPtr(n sql.NullInt64) *int {
	if !n.Valid {
		return nil
	}
	v := int(n.Int64)
	return &v
}

func nullInt64Ptr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func scanRequest(scanner interface{ Scan(...any) error }) (metrics.Record, error) {
	var r metrics.Record
	var startedAt, finished, stream, hasReasoning int64
	var reqSentAt, respHeadersAt, firstTokenAt, lastTokenAt, endAt int64
	var headersMS, ttftMS, genMS, totalMS sql.NullFloat64
	var chunks, inputTokens, outputTokens, outputEst sql.NullInt64
	var gapP50, gapP95, gapMax, outputTPS sql.NullFloat64
	err := scanner.Scan(
		&r.ExchangeID, &r.ConnectionID, &r.StreamID, &r.Protocol, &startedAt, &finished,
		&r.Provider, &r.Host, &r.Endpoint, &r.Method, &r.Model, &r.PID, &r.PName,
		&stream, &hasReasoning, &r.Status, &r.Error,
		&r.RequestBytes, &r.ResponseBytes, &reqSentAt, &respHeadersAt, &firstTokenAt,
		&lastTokenAt, &endAt, &headersMS, &ttftMS, &genMS, &totalMS, &chunks,
		&inputTokens, &outputTokens, &outputEst, &gapP50, &gapP95, &gapMax, &outputTPS, &r.StopReason,
	)
	if err != nil {
		return metrics.Record{}, err
	}
	r.StartedAt = decodeTime(startedAt)
	r.Finished = finished != 0
	r.Stream = stream != 0
	r.HasReasoning = hasReasoning != 0
	r.RequestSentAt = decodeTime(reqSentAt)
	r.ResponseHeadersAt = decodeTime(respHeadersAt)
	r.FirstTokenAt = decodeTime(firstTokenAt)
	r.LastTokenAt = decodeTime(lastTokenAt)
	r.EndAt = decodeTime(endAt)
	r.HeadersMS = nullFloatPtr(headersMS)
	r.TTFTMS = nullFloatPtr(ttftMS)
	r.GenerationMS = nullFloatPtr(genMS)
	r.TotalMS = nullFloatPtr(totalMS)
	r.Chunks = nullIntPtr(chunks)
	r.InputTokens = nullInt64Ptr(inputTokens)
	r.OutputTokens = nullInt64Ptr(outputTokens)
	r.OutputTokensEstimated = nullInt64Ptr(outputEst)
	r.GapP50MS = nullFloatPtr(gapP50)
	r.GapP95MS = nullFloatPtr(gapP95)
	r.GapMaxMS = nullFloatPtr(gapMax)
	r.OutputTPS = nullFloatPtr(outputTPS)
	return r, nil
}

func (s *Store) ListRequests(q Query) ([]metrics.Record, error) {
	var where []string
	var args []any
	if !q.Since.IsZero() {
		where = append(where, "started_at >= ?")
		args = append(args, encodeTime(q.Since))
	}
	if q.OnlyFinished {
		where = append(where, "finished = 1")
	}
	if q.Provider != "" {
		where = append(where, "LOWER(provider) = LOWER(?)")
		args = append(args, q.Provider)
	}
	if q.Model != "" {
		where = append(where, "LOWER(model) = LOWER(?)")
		args = append(args, q.Model)
	}
	if q.Process != "" {
		where = append(where, "LOWER(pname) LIKE ?")
		args = append(args, "%"+strings.ToLower(q.Process)+"%")
	}
	if q.Filter != "" {
		pat := "%" + strings.ToLower(q.Filter) + "%"
		where = append(where, "(LOWER(provider) LIKE ? OR LOWER(model) LIKE ? OR LOWER(pname) LIKE ?)")
		args = append(args, pat, pat, pat)
	}
	query := "SELECT " + requestColumns + " FROM requests"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY started_at DESC, id DESC"
	if q.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, q.Limit)
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []metrics.Record
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) SaveExternalFlow(f ExternalFlow) error {
	_, err := s.db.Exec(`INSERT INTO external_traffic (
		flow_id, probe, connection_id, first_seen, last_seen, pid, pname, local_addr, remote_addr,
		host, protocol, bytes_out, bytes_in, requests, errors, unparsed, closed
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(flow_id) DO UPDATE SET
		probe = excluded.probe,
		connection_id = excluded.connection_id,
		first_seen = excluded.first_seen,
		last_seen = excluded.last_seen,
		pid = excluded.pid,
		pname = excluded.pname,
		local_addr = excluded.local_addr,
		remote_addr = excluded.remote_addr,
		host = excluded.host,
		protocol = excluded.protocol,
		bytes_out = excluded.bytes_out,
		bytes_in = excluded.bytes_in,
		requests = excluded.requests,
		errors = excluded.errors,
		unparsed = excluded.unparsed,
		closed = excluded.closed`,
		f.FlowID, f.Probe, f.ConnectionID, encodeTime(f.FirstSeen), encodeTime(f.LastSeen),
		f.PID, f.PName, f.LocalAddr, f.RemoteAddr, f.Host, f.Protocol,
		f.BytesOut, f.BytesIn, f.Requests, f.Errors, boolInt(f.Unparsed), boolInt(f.Closed),
	)
	if err != nil {
		return fmt.Errorf("save external flow %s: %w", f.FlowID, err)
	}
	return nil
}

func (s *Store) ListExternalFlows(since time.Time, limit int) ([]ExternalFlow, error) {
	query := `SELECT flow_id, probe, connection_id, first_seen, last_seen, pid, pname,
		local_addr, remote_addr, host, protocol, bytes_out, bytes_in, requests, errors, unparsed, closed
		FROM external_traffic`
	var args []any
	if !since.IsZero() {
		query += ` WHERE last_seen >= ?`
		args = append(args, encodeTime(since))
	}
	query += ` ORDER BY last_seen DESC, flow_id ASC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return []ExternalFlow{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []ExternalFlow
	for rows.Next() {
		var f ExternalFlow
		var firstSeen, lastSeen, unparsed, closed int64
		if err := rows.Scan(&f.FlowID, &f.Probe, &f.ConnectionID, &firstSeen, &lastSeen,
			&f.PID, &f.PName, &f.LocalAddr, &f.RemoteAddr, &f.Host, &f.Protocol,
			&f.BytesOut, &f.BytesIn, &f.Requests, &f.Errors, &unparsed, &closed); err != nil {
			return nil, err
		}
		f.FirstSeen = decodeTime(firstSeen)
		f.LastSeen = decodeTime(lastSeen)
		f.Unparsed = unparsed != 0
		f.Closed = closed != 0
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) AddOp(ev OpEvent) error {
	_, err := s.db.Exec(
		`INSERT INTO ops_events (time, level, probe, code, message, count) VALUES (?, ?, ?, ?, ?, ?)`,
		encodeTime(ev.Time), ev.Level, ev.Probe, ev.Code, ev.Message, ev.Count,
	)
	if err != nil {
		return fmt.Errorf("add op event: %w", err)
	}
	return nil
}

func (s *Store) RecentOps(since time.Time, limit int) ([]OpEvent, error) {
	query := `SELECT time, level, probe, code, message, count FROM ops_events`
	var args []any
	if !since.IsZero() {
		query += ` WHERE time >= ?`
		args = append(args, encodeTime(since))
	}
	query += ` ORDER BY time DESC, id DESC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpEvent
	for rows.Next() {
		var ev OpEvent
		var ns int64
		if err := rows.Scan(&ns, &ev.Level, &ev.Probe, &ev.Code, &ev.Message, &ev.Count); err != nil {
			return nil, err
		}
		ev.Time = decodeTime(ns)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) LatestProbeOps() ([]OpEvent, error) {
	query := `SELECT time, level, probe, code, message, count FROM ops_events
		WHERE probe != '' AND probe != 'watch'
		AND code IN ('probe_started', 'probe_skipped', 'probe_exited', 'binary_changed')
		ORDER BY time DESC, id DESC LIMIT 200`
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpEvent
	for rows.Next() {
		var ev OpEvent
		var ns int64
		if err := rows.Scan(&ns, &ev.Level, &ev.Probe, &ev.Code, &ev.Message, &ev.Count); err != nil {
			return nil, err
		}
		ev.Time = decodeTime(ns)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) Aggregates(q Query) ([]AggregateRow, error) {
	q.OnlyFinished = true
	rows, err := s.ListRequests(q)
	if err != nil {
		return nil, err
	}
	type groupKey struct {
		provider string
		model    string
		stream   bool
	}
	type accum struct {
		row    AggregateRow
		ttft   []float64
		total  []float64
		tps    []float64
		gapP50 []float64
		gapP95 []float64
	}
	groups := make(map[groupKey]*accum)
	for _, r := range rows {
		key := groupKey{provider: r.Provider, model: r.Model, stream: r.Stream}
		a, ok := groups[key]
		if !ok {
			a = &accum{row: AggregateRow{Provider: r.Provider, Model: r.Model, Stream: r.Stream}}
			groups[key] = a
		}
		a.row.Count++
		if r.Error != "" {
			a.row.Errors++
		}
		if r.TTFTMS != nil {
			a.ttft = append(a.ttft, *r.TTFTMS)
		}
		if r.TotalMS != nil {
			a.total = append(a.total, *r.TotalMS)
		}
		if r.OutputTPS != nil {
			a.tps = append(a.tps, *r.OutputTPS)
		}
		if r.GapP50MS != nil {
			a.gapP50 = append(a.gapP50, *r.GapP50MS)
		}
		if r.GapP95MS != nil {
			a.gapP95 = append(a.gapP95, *r.GapP95MS)
		}
		if r.InputTokens != nil {
			a.row.InputTokens += *r.InputTokens
		}
		if r.OutputTokens != nil {
			a.row.OutputTokens += *r.OutputTokens
		}
	}
	out := make([]AggregateRow, 0, len(groups))
	for _, a := range groups {
		row := a.row
		row.TTFTP50 = percentilePtr(a.ttft, 50)
		row.TTFTP95 = percentilePtr(a.ttft, 95)
		row.TotalP50 = percentilePtr(a.total, 50)
		row.TotalP95 = percentilePtr(a.total, 95)
		row.TPSP50 = percentilePtr(a.tps, 50)
		row.GapP50 = percentilePtr(a.gapP50, 50)
		row.GapP95 = percentilePtr(a.gapP95, 95)
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return !out[i].Stream && out[j].Stream
	})
	return out, nil
}

func percentilePtr(vals []float64, p float64) *float64 {
	if len(vals) == 0 {
		return nil
	}
	sorted := append([]float64(nil), vals...)
	sort.Float64s(sorted)
	v := metrics.Percentile(sorted, p)
	return &v
}

func (s *Store) Prune(now time.Time, retentionDays int) (int64, error) {
	cutoff := encodeTime(now.Add(-time.Duration(retentionDays) * 24 * time.Hour))
	res1, err := s.db.Exec(`DELETE FROM requests WHERE started_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	n1, _ := res1.RowsAffected()
	res2, err := s.db.Exec(`DELETE FROM ops_events WHERE time < ?`, cutoff)
	if err != nil {
		return n1, err
	}
	n2, _ := res2.RowsAffected()
	res3, err := s.db.Exec(`DELETE FROM external_traffic WHERE last_seen < ?`, cutoff)
	if err != nil {
		return n1 + n2, err
	}
	n3, _ := res3.RowsAffected()
	return n1 + n2 + n3, nil
}
