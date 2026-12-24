package telemetry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hushkey-app/guard/internal/secrets"
	"github.com/hushkey-app/guard/internal/telemetry/model"

	_ "modernc.org/sqlite"
)

// The data types live in ./model so the generated client can import them from
// a wasm build; these aliases mean nothing else in guard had to change.
type Event = model.Event
type Filter = model.Filter
type Instance = model.Instance
type Summary = model.Summary
type Settings = model.Settings
type Facets = model.Facets
type MetricPoint = model.MetricPoint
type MetricSeries = model.MetricSeries
type HealthCheck = model.HealthCheck

type Store struct {
	// db is the *writer*, and it is one connection.
	//
	// SQLite has one write lock per database, so a second writer can only ever
	// wait for the first. Waiting in Go — where a caller queues on the pool —
	// is a wait that always ends; waiting in SQLite is `busy_timeout` and then
	// `database is locked (5)`, which is an error a caller has to handle and
	// none of them did. Every Exec and every Begin goes here.
	//
	// The DSN carries `_txlock=immediate`, which is the other half: a deferred
	// transaction that reads and then writes asks to upgrade a lock it did not
	// take, and SQLite refuses that **immediately** — the busy handler is not
	// even called, because retrying an upgrade is how two writers deadlock. So
	// a plain `BEGIN` is the one shape no timeout can rescue, and guard had
	// twenty of them.
	db *sql.DB
	// rdb is the reader, and it is a pool. WAL means readers never block the
	// writer and the writer never blocks them, so a slow query over the events
	// table costs a deploy's row update nothing.
	rdb        *sql.DB
	path       string
	writeCh    chan writeRequest
	stopWriter chan struct{}
	writerDone chan struct{}
	writeDelay time.Duration
	lifecycle  sync.RWMutex
	closing    bool
	lastPurge  atomic.Int64
	// analytics counts what the door and the two cardinality ceilings refused,
	// and remembers whether the door was mounted at all. In memory, because a
	// refused beacon is never written down anywhere else.
	analytics analyticsCounters
	topology  topologyCache
	// What is worth a look, for the few seconds it stays true.
	findings findingsCache
	// secrets seals the SSH passwords. One keeper for the store, because the
	// key belongs to the database file rather than to any row in it.
	secrets *secrets.Keeper
}

type writeRequest struct {
	events []Event
	done   chan error
}

type summaryCounts struct{ stored, logs, errors, spans, metrics int }

func (c *summaryCounts) add(other summaryCounts) {
	c.stored += other.stored
	c.logs += other.logs
	c.errors += other.errors
	c.spans += other.spans
	c.metrics += other.metrics
}

var memoryStoreID atomic.Uint64

func NewStore(capacity int) *Store {
	if capacity < 1 {
		capacity = 10_000
	}
	name := "guard-memory-" + strconv.FormatUint(memoryStoreID.Add(1), 10)
	memDSN := "file:" + name + "?mode=memory&cache=shared"
	store, err := open(memDSN, memDSN, "memory", Settings{RetentionHours: 24, MaxEvents: capacity}, true)
	if err != nil {
		panic(err)
	}
	return store
}

func Open(path string, defaults Settings) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		path = "guard.db"
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("database path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, fmt.Errorf("database directory: %w", err)
	}
	return open(writeDSN(abs), readDSN(abs), abs, defaults, false)
}

// The two DSNs differ in exactly two things: the writer begins its
// transactions IMMEDIATE, and the reader does not (so a read transaction still
// takes no write lock). `busy_timeout` is generous on both because the only
// contention left after the single writer connection is guard-vault, a second
// process on the same file, and the thing it would be waiting for is a restore
// or a retention sweep rather than a row update.
func writeDSN(abs string) string { return sqliteDSN(abs, "immediate") }
func readDSN(abs string) string  { return sqliteDSN(abs, "") }

func sqliteDSN(abs, txlock string) string {
	u := &url.URL{Scheme: "file", Path: abs}
	q := u.Query()
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(1)")
	if txlock != "" {
		q.Add("_txlock", txlock)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func open(writeDSN, readDSN, displayPath string, defaults Settings, memory bool) (*Store, error) {
	if defaults.RetentionHours < 1 {
		defaults.RetentionHours = 24
	}
	if defaults.MaxEvents < 1 {
		defaults.MaxEvents = 1_000_000
	}
	db, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	// One handle in memory: a `mode=memory` database lives in the pool that
	// opened it, and a second pool would be a second database.
	rdb := db
	if !memory {
		rdb, err = sql.Open("sqlite", readDSN)
		if err != nil {
			db.Close()
			return nil, fmt.Errorf("open sqlite for reading: %w", err)
		}
		rdb.SetMaxOpenConns(8)
		rdb.SetMaxIdleConns(4)
	}
	writeDelay := time.Duration(0)
	if !memory {
		writeDelay = 5 * time.Millisecond
	}
	store := &Store{db: db, rdb: rdb, path: displayPath, writeCh: make(chan writeRequest, 256), stopWriter: make(chan struct{}), writerDone: make(chan struct{}), writeDelay: writeDelay}
	// A memory store's secrets end with the process either way, so it never
	// writes a key file next to a database that does not exist on disk.
	if memory {
		store.secrets = secrets.Ephemeral()
	} else {
		store.secrets = secrets.Open(displayPath)
	}
	if err := store.migrate(defaults); err != nil {
		store.closeDBs()
		return nil, err
	}
	go store.writeLoop()
	return store, nil
}

func (s *Store) migrate(defaults Settings) error {
	const schema = `
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  signal TEXT NOT NULL,
  timestamp_ns INTEGER NOT NULL,
  received_at_ns INTEGER NOT NULL,
  service TEXT NOT NULL,
  instance TEXT NOT NULL DEFAULT '',
  scope TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  severity TEXT NOT NULL DEFAULT '',
  message TEXT NOT NULL DEFAULT '',
  trace_id TEXT NOT NULL DEFAULT '',
  span_id TEXT NOT NULL DEFAULT '',
  parent_span_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT '',
  duration_ms REAL NOT NULL DEFAULT 0,
  metric_value REAL,
  unit TEXT NOT NULL DEFAULT '',
  metric_type TEXT NOT NULL DEFAULT '',
  attributes_json TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_events_signal_time ON events(signal, timestamp_ns DESC);
CREATE INDEX IF NOT EXISTS idx_events_service_time ON events(service, timestamp_ns DESC);
CREATE INDEX IF NOT EXISTS idx_events_trace ON events(trace_id);
CREATE INDEX IF NOT EXISTS idx_events_metric_time ON events(name, timestamp_ns DESC) WHERE signal = 'metrics';
CREATE INDEX IF NOT EXISTS idx_events_time ON events(timestamp_ns DESC, id DESC);
CREATE TABLE IF NOT EXISTS settings (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  retention_hours INTEGER NOT NULL,
  max_events INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS metadata (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  started_at_ns INTEGER NOT NULL,
  total_received INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS event_totals (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  stored INTEGER NOT NULL DEFAULT 0,
  logs INTEGER NOT NULL DEFAULT 0,
  errors INTEGER NOT NULL DEFAULT 0,
  spans INTEGER NOT NULL DEFAULT 0,
  metrics INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS event_instances (
  service TEXT NOT NULL,
  instance TEXT NOT NULL,
  last_seen_ns INTEGER NOT NULL,
  logs INTEGER NOT NULL DEFAULT 0,
  errors INTEGER NOT NULL DEFAULT 0,
  spans INTEGER NOT NULL DEFAULT 0,
  metrics INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(service, instance)
);
CREATE INDEX IF NOT EXISTS idx_event_instances_seen ON event_instances(last_seen_ns DESC);`
	_, err := s.db.Exec(schema)
	if err != nil {
		return fmt.Errorf("migrate sqlite: %w", err)
	}
	// Saved views, and the generated columns their group-by clauses index
	// against. Separate because it has to inspect the table it is altering —
	// SQLite has no ADD COLUMN IF NOT EXISTS.
	if err := migrateViews(s.db); err != nil {
		return err
	}
	// The cluster: machines guard watches from the outside, rather than ones
	// that talk to it.
	if err := migrateCluster(s.db); err != nil {
		return err
	}
	// What those machines say about themselves, sampled over SSH.
	if err := migrateHostStats(s.db); err != nil {
		return err
	}
	// The cloud accounts: stored keys that unlock registries, instances and
	// object storage.
	if err := migrateProviders(s.db); err != nil {
		return err
	}
	// Where events go, and the rules that send them there.
	if err := migrateNotify(s.db); err != nil {
		return err
	}
	// Who may look at any of it, when guard has been given OAuth credentials:
	// the sessions it has issued and the sign-ins in flight.
	if err := migrateAuth(s.db); err != nil {
		return err
	}
	// And who those sessions may belong to: the members list is the allowlist.
	if err := migrateMembers(s.db); err != nil {
		return err
	}
	// The secrets an application is given at boot, and the keys that read them.
	// Guard owns this schema even though a second binary serves it — one
	// migration, in the process that has the dashboard people change things
	// from.
	if err := migrateVault(s.db); err != nil {
		return err
	}
	// Guard's own configuration. Read once at startup, before anything asks the
	// environment for anything — see internal/config.
	if err := migrateConfig(s.db); err != nil {
		return err
	}
	// The env files each machine keeps: paths, never contents.
	if err := migrateClusterEnv(s.db); err != nil {
		return err
	}
	// One row per machine per day, because the check history keeps only one day
	// and the status page asks for ninety.
	if err := migrateUptime(s.db); err != nil {
		return err
	}
	// HTTP services are watched independently of machines. This migration also
	// lifts every existing machine probe into a check so upgrades keep their
	// history and public status without leaving the old ownership in place.
	if err := migrateHealthChecks(s.db); err != nil {
		return err
	}
	// The deploys: groups over the cluster, versioned templates, and what each
	// machine is actually running.
	if err := migrateDeploy(s.db); err != nil {
		return err
	}
	// How full each container registry may get, and what the job that keeps it
	// there has removed.
	if err := migrateRetention(s.db); err != nil {
		return err
	}
	// What people did in a browser: the raw feed, the rollup that outlives it,
	// and the two tables somebody edits.
	if err := migrateAnalytics(s.db); err != nil {
		return err
	}
	// Asking guard in words: the sealed OpenAI key, what each month has cost, and
	// the keys that let somebody's own agent in over MCP.
	if err := migrateAssistant(s.db); err != nil {
		return err
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO settings(id, retention_hours, max_events) VALUES(1, ?, ?)`, defaults.RetentionHours, defaults.MaxEvents); err != nil {
		return fmt.Errorf("initialize settings: %w", err)
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO metadata(id, started_at_ns, total_received) VALUES(1, ?, 0)`, time.Now().UTC().UnixNano()); err != nil {
		return fmt.Errorf("initialize metadata: %w", err)
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO event_totals(id) VALUES(1)`); err != nil {
		return fmt.Errorf("initialize event totals: %w", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := rebuildSummaryStats(tx); err != nil {
		return fmt.Errorf("initialize summary statistics: %w", err)
	}
	return tx.Commit()
}

func (s *Store) Close() error {
	s.lifecycle.Lock()
	if s.closing {
		s.lifecycle.Unlock()
		return nil
	}
	s.closing = true
	close(s.stopWriter)
	s.lifecycle.Unlock()
	<-s.writerDone
	return s.closeDBs()
}

func (s *Store) closeDBs() error {
	err := s.db.Close()
	if s.rdb != nil && s.rdb != s.db {
		if readErr := s.rdb.Close(); err == nil {
			err = readErr
		}
	}
	return err
}

func (s *Store) Add(events ...Event) error {
	if len(events) == 0 {
		return nil
	}
	s.lifecycle.RLock()
	defer s.lifecycle.RUnlock()
	if s.closing {
		return errors.New("telemetry store is closed")
	}
	request := writeRequest{events: append([]Event(nil), events...), done: make(chan error, 1)}
	s.writeCh <- request
	return <-request.done
}

func (s *Store) writeLoop() {
	defer close(s.writerDone)
	const maxBatchEvents = 2_000
	for {
		var pending []writeRequest
		select {
		case request := <-s.writeCh:
			pending = append(pending, request)
		case <-s.stopWriter:
			return
		}
		total := len(pending[0].events)
		timer := time.NewTimer(s.writeDelay)
	collect:
		for total < maxBatchEvents {
			select {
			case request := <-s.writeCh:
				pending = append(pending, request)
				total += len(request.events)
			case <-timer.C:
				break collect
			case <-s.stopWriter:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				err := s.insertRequests(pending)
				for _, request := range pending {
					request.done <- err
				}
				return
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		err := s.insertRequests(pending)
		for _, request := range pending {
			request.done <- err
		}
	}
}

func (s *Store) insertRequests(requests []writeRequest) error {
	type instanceKey struct{ service, instance string }
	instances := make(map[instanceKey]summaryCounts)
	totals := summaryCounts{}
	now := time.Now().UTC()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO events(
signal,timestamp_ns,received_at_ns,service,instance,scope,name,severity,message,trace_id,span_id,parent_span_id,kind,duration_ms,metric_value,unit,metric_type,attributes_json
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	total := 0
	for _, request := range requests {
		for i := range request.events {
			e := request.events[i]
			if e.Timestamp.IsZero() {
				e.Timestamp = now
			}
			if e.Service == "" {
				e.Service = "unknown-service"
			}
			e.Message = stripANSI(e.Message)
			// A nil map marshals to the JSON scalar `null`, not to an object,
			// and every query that walks the attributes has to special-case it
			// from then on. An event with no attributes has an empty set of
			// them, so store that.
			attrs := []byte("{}")
			if len(e.Attributes) > 0 {
				var err error
				if attrs, err = json.Marshal(e.Attributes); err != nil {
					return fmt.Errorf("encode attributes: %w", err)
				}
			}
			var metricValue any
			if e.Value != nil {
				metricValue = *e.Value
			}
			if _, err := stmt.Exec(e.Signal, e.Timestamp.UTC().UnixNano(), now.UnixNano(), e.Service, e.Instance, e.Scope, e.Name,
				e.Severity, e.Message, e.TraceID, e.SpanID, e.ParentSpanID, e.Kind, e.DurationMS, metricValue, e.Unit, e.MetricType, string(attrs)); err != nil {
				return fmt.Errorf("insert telemetry: %w", err)
			}
			increment := summaryCounts{stored: 1}
			switch e.Signal {
			case "logs":
				increment.logs = 1
			case "traces":
				increment.spans = 1
			case "metrics":
				increment.metrics = 1
			}
			severity := strings.ToUpper(e.Severity)
			if strings.Contains(severity, "ERROR") || strings.Contains(severity, "FATAL") {
				increment.errors = 1
			}
			totals.add(increment)
			key := instanceKey{service: e.Service, instance: e.Instance}
			value := instances[key]
			value.add(increment)
			instances[key] = value
			total++
		}
	}
	if _, err := tx.Exec(`UPDATE event_totals SET stored=stored+?,logs=logs+?,errors=errors+?,spans=spans+?,metrics=metrics+? WHERE id=1`,
		totals.stored, totals.logs, totals.errors, totals.spans, totals.metrics); err != nil {
		return err
	}
	for key, value := range instances {
		if _, err := tx.Exec(`INSERT INTO event_instances(service,instance,last_seen_ns,logs,errors,spans,metrics)
VALUES(?,?,?,?,?,?,?) ON CONFLICT(service,instance) DO UPDATE SET
last_seen_ns=MAX(last_seen_ns,excluded.last_seen_ns),logs=logs+excluded.logs,errors=errors+excluded.errors,spans=spans+excluded.spans,metrics=metrics+excluded.metrics`,
			key.service, key.instance, now.UnixNano(), value.logs, value.errors, value.spans, value.metrics); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE metadata SET total_received = total_received + ? WHERE id = 1`, total); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Bound cleanup work during sustained ingestion without a goroutine per request.
	last := time.Unix(0, s.lastPurge.Load())
	if time.Since(last) >= time.Minute && s.lastPurge.CompareAndSwap(last.UnixNano(), now.UnixNano()) {
		_, _ = s.Purge()
	}
	return nil
}

func (s *Store) Query(f Filter) ([]Event, error) {
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 100
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	where, args, err := s.filterSQL(f)
	if err != nil {
		return nil, err
	}
	rows, err := s.rdb.Query(`SELECT id,signal,timestamp_ns,received_at_ns,service,instance,scope,name,severity,message,trace_id,span_id,parent_span_id,kind,duration_ms,metric_value,unit,metric_type,attributes_json
FROM events `+where+` ORDER BY timestamp_ns DESC, id DESC LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEvents(rows)
}

// filterSQL builds the WHERE clause for a Filter.
//
// A method rather than a function because of one field: Nodes names cluster
// machines, and which services run on a machine is a question only the store
// can answer — see clusterClause.
func (s *Store) filterSQL(f Filter) (string, []any, error) {
	where, args := columnFilterSQL(f)
	clause, clusterArgs, err := s.clusterClause(f.Nodes)
	if err != nil {
		return "", nil, err
	}
	if clause == "" {
		return where, args, nil
	}
	args = append(args, clusterArgs...)
	if where == "" {
		return "WHERE " + clause, args, nil
	}
	return where + " AND " + clause, args, nil
}

// clusterClause turns "nodes=1,3" into a predicate over the service and
// instance pairs those machines are known to run.
//
// Resolved at query time, not stored: the point of filtering by machine rather
// than by service is that the answer follows the cluster. Pin a new service to
// node 3 and every "node 3" filter includes it, without anyone editing a list.
func (s *Store) clusterClause(nodes string) (string, []any, error) {
	wanted := map[int64]bool{}
	for _, field := range strings.Split(nodes, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		id, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return "", nil, fmt.Errorf("nodes: %q is not a node id", field)
		}
		wanted[id] = true
	}
	if len(wanted) == 0 {
		return "", nil, nil
	}

	topology, err := s.ClusterTopology()
	if err != nil {
		return "", nil, err
	}
	var clauses []string
	var args []any
	for _, group := range topology.Groups {
		if group.Node == nil || !wanted[group.Node.ID] {
			continue
		}
		for _, instance := range group.Instances {
			clauses = append(clauses, "(service = ? AND instance = ?)")
			args = append(args, instance.Service, instance.Instance)
		}
	}
	if len(clauses) == 0 {
		// The machines are real but nothing has reported from them. Matching
		// everything would be the opposite of what was asked for.
		return "1 = 0", nil, nil
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args, nil
}

func columnFilterSQL(f Filter) (string, []any) {
	var clauses []string
	var args []any
	add := func(clause string, value any) { clauses = append(clauses, clause); args = append(args, value) }
	if f.Signal != "" {
		add("signal = ?", f.Signal)
	}
	if f.Service != "" {
		add("service = ?", f.Service)
	}
	if f.Severity != "" {
		add("UPPER(severity) = UPPER(?)", f.Severity)
	}
	if f.Name != "" {
		add("name = ?", f.Name)
	}
	if !f.From.IsZero() {
		add("timestamp_ns >= ?", f.From.UTC().UnixNano())
	}
	if !f.To.IsZero() {
		add("timestamp_ns <= ?", f.To.UTC().UnixNano())
	}
	// The join the session id was indexed for. The ids stay here: the caller
	// names a path and the subquery turns it into the sessions that saw it, so
	// the link off a row on /analytics is a path and a window rather than a
	// URL full of hex.
	//
	// analytics_seen is what can name a session, so the walk reaches exactly
	// as far back as that table is kept — which is days, against the hours the
	// spans themselves get, so in practice it is the spans that run out first.
	if path := strings.TrimSpace(f.RUMPath); path != "" {
		column, indexed := attributeColumn(rumSessionAttribute)
		if !indexed {
			// Cannot happen while rum.session_id is in indexedAttributes. If
			// it ever leaves, nothing is the honest answer — a filter that
			// silently matched every span would be worse than an empty table.
			return "WHERE 1 = 0", nil
		}
		add(column+" IN (SELECT session FROM analytics_seen WHERE path = ?)", path)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + strings.ToLower(q) + "%"
		clauses = append(clauses, `(LOWER(message) LIKE ? OR LOWER(name) LIKE ? OR LOWER(service) LIKE ? OR LOWER(instance) LIKE ? OR LOWER(trace_id) LIKE ? OR LOWER(attributes_json) LIKE ?)`)
		for range 6 {
			args = append(args, like)
		}
	}
	if len(clauses) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(clauses, " AND "), args
}

type scanner interface{ Scan(...any) error }

func scanEvent(row scanner) (Event, error) {
	var e Event
	var timestamp, received int64
	var metric sql.NullFloat64
	var attrs string
	err := row.Scan(&e.ID, &e.Signal, &timestamp, &received, &e.Service, &e.Instance, &e.Scope, &e.Name, &e.Severity, &e.Message,
		&e.TraceID, &e.SpanID, &e.ParentSpanID, &e.Kind, &e.DurationMS, &metric, &e.Unit, &e.MetricType, &attrs)
	if err != nil {
		return e, err
	}
	e.Timestamp = time.Unix(0, timestamp).UTC()
	e.ReceivedAt = time.Unix(0, received).UTC()
	if metric.Valid {
		value := metric.Float64
		e.Value = &value
	}
	if err := json.Unmarshal([]byte(attrs), &e.Attributes); err != nil {
		return e, err
	}
	return e, nil
}

func scanEvents(rows *sql.Rows) ([]Event, error) {
	out := make([]Event, 0)
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) Event(id uint64) (Event, error) {
	row := s.rdb.QueryRow(`SELECT id,signal,timestamp_ns,received_at_ns,service,instance,scope,name,severity,message,trace_id,span_id,parent_span_id,kind,duration_ms,metric_value,unit,metric_type,attributes_json FROM events WHERE id = ?`, id)
	return scanEvent(row)
}

func (s *Store) Snapshot() (Summary, error) {
	settings, err := s.Settings()
	if err != nil {
		return Summary{}, err
	}
	var summary Summary
	summary.Capacity = settings.MaxEvents
	var started int64
	if err := s.rdb.QueryRow(`SELECT started_at_ns,total_received FROM metadata WHERE id=1`).Scan(&started, &summary.Received); err != nil {
		return summary, err
	}
	summary.StartedAt = time.Unix(0, started).UTC()
	if err := s.rdb.QueryRow(`SELECT stored,logs,errors,spans,metrics FROM event_totals WHERE id=1`).Scan(&summary.Stored, &summary.Logs, &summary.Errors, &summary.Spans, &summary.Metrics); err != nil {
		return summary, err
	}
	rows, err := s.rdb.Query(`SELECT service,instance,last_seen_ns,logs,errors,spans,metrics
FROM event_instances ORDER BY last_seen_ns DESC LIMIT 100`)
	if err != nil {
		return summary, err
	}
	for rows.Next() {
		var inst Instance
		var seen int64
		if err := rows.Scan(&inst.Service, &inst.Instance, &seen, &inst.Logs, &inst.Errors, &inst.Spans, &inst.Metrics); err != nil {
			rows.Close()
			return summary, err
		}
		inst.LastSeen = time.Unix(0, seen).UTC()
		summary.Instances = append(summary.Instances, inst)
	}
	if err := rows.Close(); err != nil {
		return summary, err
	}
	summary.Recent, err = s.Query(Filter{Limit: 12})
	return summary, err
}

func (s *Store) Facets() (Facets, error) {
	var result Facets
	for query, target := range map[string]*[]string{
		`SELECT DISTINCT service FROM events WHERE service<>'' ORDER BY service`:                      &result.Services,
		`SELECT DISTINCT severity FROM events WHERE signal='logs' AND severity<>'' ORDER BY severity`: &result.Severities,
		`SELECT DISTINCT name FROM events WHERE signal='metrics' AND name<>'' ORDER BY name`:          &result.MetricNames,
	} {
		rows, err := s.rdb.Query(query)
		if err != nil {
			return result, err
		}
		for rows.Next() {
			var value string
			if err := rows.Scan(&value); err != nil {
				rows.Close()
				return result, err
			}
			*target = append(*target, value)
		}
		if err := rows.Close(); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (s *Store) Metrics(f Filter, groupBy string) ([]MetricSeries, error) {
	f.Signal = "metrics"
	if f.Limit <= 0 || f.Limit > 5000 {
		f.Limit = 2000
	}
	where, args, err := s.filterSQL(f)
	if err != nil {
		return nil, err
	}
	rows, err := s.rdb.Query(`SELECT timestamp_ns,service,instance,name,metric_value,unit,metric_type,attributes_json FROM events `+where+` AND metric_value IS NOT NULL ORDER BY timestamp_ns ASC LIMIT ?`, append(args, f.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	series := map[string]*MetricSeries{}
	for rows.Next() {
		var timestamp int64
		var service, instance, name, unit, metricType, attributesJSON string
		var value float64
		if err := rows.Scan(&timestamp, &service, &instance, &name, &value, &unit, &metricType, &attributesJSON); err != nil {
			return nil, err
		}
		key := name
		switch groupBy {
		case "service":
			key += " · " + service
		case "instance":
			key += " · " + service + "/" + instance
		}
		item := series[key]
		if item == nil {
			item = &MetricSeries{Key: key, Unit: unit, Type: metricType}
			series[key] = item
		}
		point := MetricPoint{Timestamp: time.Unix(0, timestamp).UTC(), Value: value}
		if metricType == "histogram" || metricType == "exponential histogram" || metricType == "summary" {
			var attributes map[string]any
			if json.Unmarshal([]byte(attributesJSON), &attributes) == nil {
				if count, ok := attributes["guard.count"].(float64); ok && count >= 0 {
					point.Count = uint64(count)
				}
				if min, ok := attributes["guard.min"].(float64); ok { point.Min = &min }
				if max, ok := attributes["guard.max"].(float64); ok { point.Max = &max }
			}
		}
		item.Points = append(item.Points, point)
	}
	out := make([]MetricSeries, 0, len(series))
	for _, item := range series {
		out = append(out, *item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, rows.Err()
}

func (s *Store) Settings() (Settings, error) {
	settings := Settings{DatabasePath: s.path}
	err := s.rdb.QueryRow(`SELECT retention_hours,max_events,analytics_rollup_days,analytics_seen_days FROM settings WHERE id=1`).
		Scan(&settings.RetentionHours, &settings.MaxEvents, &settings.AnalyticsRollupDays, &settings.AnalyticsSeenDays)
	return settings, err
}

func (s *Store) UpdateSettings(settings Settings) error {
	if settings.RetentionHours < 1 || settings.RetentionHours > 24*365 {
		return errors.New("retention_hours must be between 1 and 8760")
	}
	if settings.MaxEvents < 100 || settings.MaxEvents > 100_000_000 {
		return errors.New("max_events must be between 100 and 100000000")
	}
	// A save that says nothing about the analytics windows leaves them alone.
	// JSON cannot tell "zero days" from "this form does not have the field",
	// and the form that types the first two numbers predates both — so a
	// missing one must never be read as "keep nothing".
	stored, err := s.Settings()
	if err != nil {
		return err
	}
	if settings.AnalyticsRollupDays <= 0 {
		settings.AnalyticsRollupDays = stored.AnalyticsRollupDays
	}
	if settings.AnalyticsSeenDays <= 0 {
		settings.AnalyticsSeenDays = stored.AnalyticsSeenDays
	}
	if settings.AnalyticsRollupDays > model.MaxAnalyticsDays {
		return fmt.Errorf("analytics_rollup_days must be between 1 and %d", model.MaxAnalyticsDays)
	}
	// Seen exists to make the rollup's session counts exact, so keeping it past
	// the rollup is growing the table that grows with traffic for a day nothing
	// can read.
	if settings.AnalyticsSeenDays > settings.AnalyticsRollupDays {
		return errors.New("analytics_seen_days must not be longer than analytics_rollup_days")
	}
	_, err = s.db.Exec(`UPDATE settings SET retention_hours=?,max_events=?,analytics_rollup_days=?,analytics_seen_days=? WHERE id=1`,
		settings.RetentionHours, settings.MaxEvents, settings.AnalyticsRollupDays, settings.AnalyticsSeenDays)
	if err == nil {
		_, err = s.Purge()
	}
	return err
}

func (s *Store) Purge() (int64, error) {
	settings, err := s.Settings()
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	cutoff := now.Add(-time.Duration(settings.RetentionHours) * time.Hour).UnixNano()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Analytics sweeps here too, on its own windows, and its rows are not in
	// the number this returns: that number is what the events table lost, which
	// is what the page reporting it has always meant.
	if err := purgeAnalytics(tx, settings, now); err != nil {
		return 0, err
	}
	result, err := tx.Exec(`DELETE FROM events WHERE received_at_ns < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	removed, _ := result.RowsAffected()
	result, err = tx.Exec(`DELETE FROM events WHERE id IN (SELECT id FROM events ORDER BY id DESC LIMIT -1 OFFSET ?)`, settings.MaxEvents)
	if err != nil {
		return removed, err
	}
	bounded, _ := result.RowsAffected()
	if removed+bounded > 0 {
		if err := rebuildSummaryStats(tx); err != nil {
			return removed + bounded, err
		}
	}
	if err := tx.Commit(); err != nil {
		return removed + bounded, err
	}
	return removed + bounded, nil
}

func rebuildSummaryStats(tx *sql.Tx) error {
	if _, err := tx.Exec(`UPDATE event_totals SET (stored,logs,errors,spans,metrics) = (
SELECT COUNT(*),COALESCE(SUM(signal='logs'),0),
COALESCE(SUM(UPPER(severity) LIKE '%ERROR%' OR UPPER(severity) LIKE '%FATAL%'),0),
COALESCE(SUM(signal='traces'),0),COALESCE(SUM(signal='metrics'),0) FROM events
) WHERE id=1`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM event_instances`); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO event_instances(service,instance,last_seen_ns,logs,errors,spans,metrics)
SELECT service,instance,MAX(received_at_ns),
SUM(signal='logs'),SUM(UPPER(severity) LIKE '%ERROR%' OR UPPER(severity) LIKE '%FATAL%'),SUM(signal='traces'),SUM(signal='metrics')
FROM events GROUP BY service,instance`)
	return err
}

type snapshotKey struct{}

func WithSnapshot(ctx context.Context, value Summary) context.Context {
	return context.WithValue(ctx, snapshotKey{}, value)
}
func SnapshotFrom(ctx context.Context) Summary {
	value, _ := ctx.Value(snapshotKey{}).(Summary)
	return value
}
