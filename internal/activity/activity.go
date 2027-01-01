package activity

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	defaultCapacity      = 100
	defaultQueryLimit    = 50
	maxQueryLimit        = 500
	defaultWriteBufSize  = 1024
	defaultBatchSize     = 64
	defaultFlushInterval = 100 * time.Millisecond
	defaultPruneInterval = 10 * time.Minute
	flushWaitTimeout     = 2 * time.Second
	latestSchemaVersion  = 7
	maxReasonDetailRunes = 256
	readPoolMaxOpenConns = 4
)

// Listener identifies which proxy listener received an inference request.
type Listener string

const (
	ListenerProxy        Listener = "proxy"
	ListenerTrustedProxy Listener = "trusted_proxy"
)

// Kind identifies the workload kind of an inference request.
type Kind string

const (
	KindChat      Kind = "chat"
	KindEmbedding Kind = "embedding"
	KindImage     Kind = "image"
	KindAudio     Kind = "audio"
	KindRerank    Kind = "rerank"
	KindDecision  Kind = "decision"
)

// ResultFilter selects which request outcomes match a Query.
type ResultFilter string

const (
	ResultAll    ResultFilter = "all"
	ResultOK     ResultFilter = "ok"
	ResultDenied ResultFilter = "denied"
	ResultError  ResultFilter = "error"
)

// SortOrder selects how Query results are ordered.
type SortOrder string

const (
	SortNewest       SortOrder = "newest"
	SortOldest       SortOrder = "oldest"
	SortDurationDesc SortOrder = "duration_desc"
)

// Query describes filters, ordering, and cursor bounds for Store.Query.
type Query struct {
	User               string
	Client             string
	Model              string
	Kind               Kind
	Endpoint           string
	Result             ResultFilter
	Reason             string
	Since              time.Time
	Until              time.Time
	Sort               SortOrder
	Before             uint64
	After              uint64
	Limit              int
	ScopeSummaryToUser bool
}

// Page holds one filtered, sorted page of request records and retention metadata.
type Page struct {
	Total      int
	Denied     int
	Matched    int
	Capacity   int
	OldestAt   time.Time
	NextBefore uint64
	Events     []Record
}

// Record holds the normalized metadata and usage of one completed or denied inference request.
// Prompts, responses, and raw API keys are never stored.
type Record struct {
	ID              uint64
	At              time.Time
	Upstream        string
	Listener        Listener
	UserID          string
	UserName        string
	ClientID        string
	Model           string
	Endpoint        string
	Kind            Kind
	Stream          bool
	Status          int
	Denied          bool
	Reason          string
	ReasonDetail    string
	RuntimeState    string
	Duration        time.Duration
	LeaseDuration   time.Duration
	TTFT            time.Duration
	DecodeSeconds   float64
	HasUsage        bool
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
}

// Options configures an embedded SQLite activity Store.
type Options struct {
	Path          string
	Capacity      int
	Retention     time.Duration
	Now           func() time.Time
	Logger        *slog.Logger
	OnError       func(op string)
	FlushInterval time.Duration
	PruneInterval time.Duration

	// OldUpstreamID replaces the upstream "default" in events from before schema version 5.
	OldUpstreamID string
}

// Store persists request events in embedded pure-Go SQLite outside policy.Engine.
// Writes are batched asynchronously off the inference path so storage errors never block requests.
type Store struct {
	db            *sql.DB
	readDB        *sql.DB // separate read-only WAL pool on disk, equals db for :memory:
	isDisk        bool
	capacity      int
	retention     time.Duration
	now           func() time.Time
	logger        *slog.Logger
	onError       func(op string)
	flushInterval time.Duration
	pruneInterval time.Duration

	nextID atomic.Uint64

	writeCh   chan Record
	flushCh   chan chan struct{}
	stopCh    chan struct{}
	doneCh    chan struct{}
	closeMu   sync.RWMutex
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

// Open creates or opens an embedded SQLite request-event Store.
// An empty Path or ":memory:" uses an in-memory database.
func Open(opts Options) (*Store, error) {
	now := opts.Now
	if now == nil {
		now = time.Now
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	flushInterval := opts.FlushInterval
	if flushInterval <= 0 {
		flushInterval = defaultFlushInterval
	}

	pruneInterval := opts.PruneInterval
	if pruneInterval <= 0 {
		pruneInterval = defaultPruneInterval
	}

	rawPath := strings.TrimSpace(opts.Path)
	isDisk := rawPath != "" && rawPath != ":memory:"
	dsn := ":memory:"
	capacity := opts.Capacity

	if isDisk {
		absPath, pathErr := prepareDiskPath(rawPath)
		if pathErr != nil {
			return nil, pathErr
		}
		rawPath = absPath
		dsn = sqliteFileURI(absPath, "")
	} else if capacity <= 0 {
		capacity = defaultCapacity
	}

	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite database: %w", err)
	}

	// One connection guarantees :memory: shares a single DB and avoids writer lock contention.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	ctx := context.Background()
	if err = configurePragmas(ctx, db, isDisk); err != nil {
		_ = db.Close()
		return nil, err
	}

	if err = migrate(ctx, db, opts.OldUpstreamID); err != nil {
		_ = db.Close()
		return nil, err
	}

	var maxID uint64
	if err = db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM request_events`).Scan(&maxID); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("seed next event id: %w", err)
	}

	readDB := db
	if isDisk {
		readDSN := sqliteFileURI(
			rawPath,
			"_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)&_pragma=query_only(ON)&_pragma=foreign_keys(ON)",
		)
		rdb, openErr := sql.Open(driverName, readDSN)
		if openErr != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open sqlite reader pool: %w", openErr)
		}
		rdb.SetMaxOpenConns(readPoolMaxOpenConns)
		rdb.SetMaxIdleConns(readPoolMaxOpenConns)
		if pingErr := rdb.PingContext(ctx); pingErr != nil {
			_ = rdb.Close()
			_ = db.Close()
			return nil, fmt.Errorf("ping sqlite reader pool: %w", pingErr)
		}
		readDB = rdb
	}

	s := &Store{
		db:            db,
		readDB:        readDB,
		isDisk:        isDisk,
		capacity:      capacity,
		retention:     opts.Retention,
		now:           now,
		logger:        logger,
		onError:       opts.OnError,
		flushInterval: flushInterval,
		pruneInterval: pruneInterval,
		writeCh:       make(chan Record, defaultWriteBufSize),
		flushCh:       make(chan chan struct{}, 4),
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
	}
	s.nextID.Store(maxID)

	if s.retention > 0 {
		if _, pruneErr := s.pruneDB(ctx); pruneErr != nil {
			s.reportError("prune", pruneErr)
		}
	}

	go s.runWriter()

	return s, nil
}

// NewStore creates an in-memory SQLite Store with the given row capacity.
func NewStore(capacity int, now func() time.Time) *Store {
	s, err := Open(Options{
		Capacity: capacity,
		Now:      now,
	})
	if err != nil {
		panic(fmt.Sprintf("open in-memory activity store: %v", err))
	}

	return s
}

func configurePragmas(ctx context.Context, db *sql.DB, isDisk bool) error {
	pragmas := []string{
		`PRAGMA busy_timeout = 5000`,
		`PRAGMA foreign_keys = ON`,
		// a container with a read-only filesystem has no directory for temporary files
		`PRAGMA temp_store = MEMORY`,
	}
	if isDisk {
		pragmas = append(pragmas,
			`PRAGMA journal_mode = WAL`,
			`PRAGMA synchronous = NORMAL`,
		)
	}

	for _, stmt := range pragmas {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply %s: %w", stmt, err)
		}
	}

	return nil
}

func migrate(ctx context.Context, db *sql.DB, oldUpstreamID string) error {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}

	if version > latestSchemaVersion {
		return fmt.Errorf("database schema version %d is newer than supported version %d", version, latestSchemaVersion)
	}

	if version < 1 {
		if err := applyMigrationV1(ctx, db); err != nil {
			return fmt.Errorf("apply migration v1: %w", err)
		}
	}

	if version < 2 {
		if err := applyMigrationV2(ctx, db); err != nil {
			return fmt.Errorf("apply migration v2: %w", err)
		}
	}

	if version < 3 {
		if err := applyMigrationV3(ctx, db); err != nil {
			return fmt.Errorf("apply migration v3: %w", err)
		}
	}

	if version < 4 {
		if err := applyMigrationV4(ctx, db); err != nil {
			return fmt.Errorf("apply migration v4: %w", err)
		}
	}

	if version < 5 {
		if err := applyMigrationV5(ctx, db, oldUpstreamID); err != nil {
			return fmt.Errorf("apply migration v5: %w", err)
		}
	}

	if version < 6 {
		if err := applyMigrationV6(ctx, db); err != nil {
			return fmt.Errorf("apply migration v6: %w", err)
		}
	}

	if version < 7 {
		if err := applyMigrationV7(ctx, db); err != nil {
			return fmt.Errorf("apply migration v7: %w", err)
		}
	}

	return nil
}

// applyMigrationV7 adds indexes for user-scoped cursor pagination and fast denial summaries.
func applyMigrationV7(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS idx_request_events_user_id ON request_events (user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_request_events_user_denied ON request_events (user_id) WHERE denied = 1`,
		`CREATE INDEX IF NOT EXISTS idx_request_events_denied ON request_events (id) WHERE denied = 1`,
		`PRAGMA user_version = 7`,
	} {
		if _, err = tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// applyMigrationV6 renames two reasons to the words of the glossary.
func applyMigrationV6(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, stmt := range []string{
		`UPDATE request_events SET reason = 'pool_busy' WHERE reason = 'server_busy'`,
		`UPDATE request_events SET reason = 'request_canceled' WHERE reason = 'request_aborted'`,
		`PRAGMA user_version = 6`,
	} {
		if _, err = tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// applyMigrationV5 changes the models to their full names (ADR 0018).
func applyMigrationV5(ctx context.Context, db *sql.DB, oldUpstreamID string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if oldUpstreamID != "" {
		if _, err = tx.ExecContext(
			ctx, `UPDATE request_events SET upstream = ? WHERE upstream = 'default'`, oldUpstreamID,
		); err != nil {
			return err
		}
	}
	for _, stmt := range []string{
		`UPDATE request_events SET model = upstream || '/' || model WHERE model NOT IN ('', 'unknown')`,
		`PRAGMA user_version = 5`,
	} {
		if _, err = tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func applyMigrationV4(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, stmt := range []string{
		`ALTER TABLE request_events ADD COLUMN lease_duration_ns INTEGER NOT NULL DEFAULT 0`,
		`PRAGMA user_version = 4`,
	} {
		if _, err = tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func applyMigrationV3(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, stmt := range []string{
		`ALTER TABLE request_events ADD COLUMN runtime_state TEXT NOT NULL DEFAULT ''`,
		`PRAGMA user_version = 3`,
	} {
		if _, err = tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func applyMigrationV2(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, stmt := range []string{
		`ALTER TABLE request_events ADD COLUMN reason_detail TEXT NOT NULL DEFAULT ''`,
		`PRAGMA user_version = 2`,
	} {
		if _, err = tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func applyMigrationV1(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS request_events (
			id INTEGER PRIMARY KEY,
			at_unix_ns INTEGER NOT NULL,
			upstream TEXT NOT NULL DEFAULT 'default',
			listener TEXT NOT NULL DEFAULT '',
			user_id TEXT NOT NULL DEFAULT '',
			user_name TEXT NOT NULL DEFAULT '',
			client_id TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			endpoint TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL DEFAULT 'chat',
			stream INTEGER NOT NULL DEFAULT 0,
			status INTEGER NOT NULL DEFAULT 0,
			denied INTEGER NOT NULL DEFAULT 0,
			reason TEXT NOT NULL DEFAULT '',
			duration_ns INTEGER NOT NULL DEFAULT 0,
			ttft_ns INTEGER NOT NULL DEFAULT 0,
			decode_seconds REAL NOT NULL DEFAULT 0,
			has_usage INTEGER NOT NULL DEFAULT 0,
			input_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_request_events_at ON request_events (at_unix_ns)`,
		`CREATE INDEX IF NOT EXISTS idx_request_events_user_at ON request_events (user_id, at_unix_ns)`,
		`CREATE INDEX IF NOT EXISTS idx_request_events_model_at ON request_events (model, at_unix_ns)`,
		`PRAGMA user_version = 1`,
	}
	for _, stmt := range stmts {
		if _, err = tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// Record assigns a monotonically increasing ID and timestamp (when unset) and enqueues rec
// for asynchronous batched persistence. It never blocks on storage I/O.
func (s *Store) Record(rec Record) Record {
	rec.ID = s.nextID.Add(1)
	if rec.At.IsZero() {
		rec.At = s.now().UTC()
	} else {
		rec.At = rec.At.UTC()
	}

	if rec.Kind == "" {
		rec.Kind = KindChat
	}

	rec.ReasonDetail = truncateRunes(strings.TrimSpace(rec.ReasonDetail), maxReasonDetailRunes)
	rec.RuntimeState = normalizeRuntimeState(rec.RuntimeState)

	s.closeMu.RLock()
	defer s.closeMu.RUnlock()

	if s.closed {
		s.reportError("enqueue", errors.New("activity store is closed"))
		return rec
	}

	select {
	case s.writeCh <- rec:
	default:
		s.reportError("enqueue", errors.New("activity write queue full"))
	}

	return rec
}

// Flush waits until all previously enqueued records have been committed to SQLite.
func (s *Store) Flush() {
	_ = s.FlushContext(context.Background())
}

// FlushContext waits until all previously enqueued records have been committed to SQLite,
// or until ctx is canceled or flushWaitTimeout elapses.
func (s *Store) FlushContext(ctx context.Context) error {
	timer := time.NewTimer(flushWaitTimeout)
	defer timer.Stop()

	done := make(chan struct{})

	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		return nil
	}

	select {
	case s.flushCh <- done:
		s.closeMu.RUnlock()
	case <-s.doneCh:
		s.closeMu.RUnlock()
		return nil
	case <-ctx.Done():
		s.closeMu.RUnlock()
		return ctx.Err()
	case <-timer.C:
		s.closeMu.RUnlock()
		s.reportError("flush", errors.New("timed out waiting to enqueue writer flush"))
		return context.DeadlineExceeded
	}

	select {
	case <-done:
		return nil
	case <-s.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		s.reportError("flush", errors.New("timed out waiting for writer flush"))
		return context.DeadlineExceeded
	}
}

// IsDisk reports whether the store is backed by an on-disk SQLite file.
func (s *Store) IsDisk() bool {
	return s.isDisk
}

func prepareDiskPath(rawPath string) (string, error) {
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return "", fmt.Errorf("resolve storage path %q: %w", rawPath, err)
	}
	dir := filepath.Dir(absPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return "", fmt.Errorf("create storage directory %q: %w", dir, err)
		}
	}

	return absPath, nil
}

func sqliteFileURI(absPath, rawQuery string) string {
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}

	return (&url.URL{
		Scheme:   "file",
		Path:     slashPath,
		RawQuery: rawQuery,
	}).String()
}

// Close flushes queued writes, checkpoints WAL on disk databases, and closes SQLite.
func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		s.closeMu.Lock()
		s.closed = true
		close(s.stopCh)
		s.closeMu.Unlock()

		<-s.doneCh

		if s.readDB != nil && s.readDB != s.db {
			if err := s.readDB.Close(); err != nil {
				s.logger.Warn("sqlite reader pool close failed", "error", err)
			}
		}

		ctx := context.Background()
		if s.isDisk {
			if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
				s.logger.Warn("sqlite wal checkpoint failed on close", "error", err)
			}
		}

		s.closeErr = s.db.Close()
	})

	return s.closeErr
}

// Prune deletes events older than Retention when Retention > 0.
func (s *Store) Prune() (int64, error) {
	if s.retention <= 0 {
		return 0, nil
	}

	s.Flush()

	return s.pruneDB(context.Background())
}

func (s *Store) pruneDB(ctx context.Context) (int64, error) {
	cutoff := s.now().UTC().Add(-s.retention).UnixNano()
	res, err := s.db.ExecContext(ctx, `DELETE FROM request_events WHERE at_unix_ns < ?`, cutoff)
	if err != nil {
		return 0, err
	}

	return res.RowsAffected()
}

func (s *Store) commitBatch(batch []Record) []Record {
	if len(batch) == 0 {
		return batch
	}

	if err := s.writeBatch(context.Background(), batch); err != nil {
		s.reportError("write", err)
	}

	clear(batch)

	return batch[:0]
}

func (s *Store) drainPending(batch []Record) []Record {
	for {
		select {
		case rec := <-s.writeCh:
			batch = append(batch, rec)
			if len(batch) >= defaultBatchSize {
				batch = s.commitBatch(batch)
			}
		default:
			return s.commitBatch(batch)
		}
	}
}

func (s *Store) runWriter() {
	defer close(s.doneCh)

	flushTicker := time.NewTicker(s.flushInterval)
	defer flushTicker.Stop()

	pruneTicker := time.NewTicker(s.pruneInterval)
	defer pruneTicker.Stop()

	batch := make([]Record, 0, defaultBatchSize)

	for {
		select {
		case rec := <-s.writeCh:
			batch = append(batch, rec)
			if len(batch) >= defaultBatchSize {
				batch = s.commitBatch(batch)
			}
		case done := <-s.flushCh:
			batch = s.drainPending(batch)
			close(done)
		case <-flushTicker.C:
			batch = s.commitBatch(batch)
		case <-pruneTicker.C:
			if s.retention > 0 {
				if _, err := s.pruneDB(context.Background()); err != nil {
					s.reportError("prune", err)
				}
			}
		case <-s.stopCh:
			_ = s.drainPending(batch)
			s.closeWaiters()
			return
		}
	}
}

func (s *Store) closeWaiters() {
	for {
		select {
		case done := <-s.flushCh:
			close(done)
		default:
			return
		}
	}
}

const insertEventSQL = `INSERT INTO request_events (
	id, at_unix_ns, upstream, listener, user_id, user_name, client_id, model,
	endpoint, kind, stream, status, denied, reason, reason_detail, runtime_state, duration_ns, lease_duration_ns, ttft_ns,
	decode_seconds, has_usage, input_tokens, cache_read_tokens, output_tokens
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

func (s *Store) writeBatch(ctx context.Context, batch []Record) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, insertEventSQL)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()

	for _, rec := range batch {
		_, err = stmt.ExecContext(ctx,
			rec.ID,
			rec.At.UTC().UnixNano(),
			rec.Upstream,
			string(rec.Listener),
			rec.UserID,
			rec.UserName,
			rec.ClientID,
			rec.Model,
			rec.Endpoint,
			string(rec.Kind),
			boolToInt(rec.Stream),
			rec.Status,
			boolToInt(rec.Denied),
			rec.Reason,
			rec.ReasonDetail,
			rec.RuntimeState,
			rec.Duration.Nanoseconds(),
			rec.LeaseDuration.Nanoseconds(),
			rec.TTFT.Nanoseconds(),
			rec.DecodeSeconds,
			boolToInt(rec.HasUsage),
			rec.InputTokens,
			rec.CacheReadTokens,
			rec.OutputTokens,
		)
		if err != nil {
			return err
		}
	}

	if s.capacity > 0 {
		_, err = tx.ExecContext(
			ctx,
			`DELETE FROM request_events WHERE id <= (SELECT id FROM request_events ORDER BY id DESC LIMIT 1 OFFSET ?)`,
			s.capacity,
		)
		if err != nil {
			return err
		}
	}

	return tx.Commit()
}

func (s *Store) reportError(op string, err error) {
	s.logger.Warn("activity storage error", "op", op, "error", err)
	if s.onError != nil {
		s.onError(op)
	}
}

const selectColumns = `id, at_unix_ns, upstream, listener, user_id, user_name, client_id, model,
	endpoint, kind, stream, status, denied, reason, reason_detail, runtime_state, duration_ns, lease_duration_ns, ttft_ns,
	decode_seconds, has_usage, input_tokens, cache_read_tokens, output_tokens`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRecord(rs rowScanner) (Record, error) {
	var (
		rec        Record
		atNs       int64
		listener   string
		kind       string
		streamInt  int
		deniedInt  int
		durNs      int64
		leaseNs    int64
		ttftNs     int64
		hasUsageIn int
	)

	err := rs.Scan(
		&rec.ID,
		&atNs,
		&rec.Upstream,
		&listener,
		&rec.UserID,
		&rec.UserName,
		&rec.ClientID,
		&rec.Model,
		&rec.Endpoint,
		&kind,
		&streamInt,
		&rec.Status,
		&deniedInt,
		&rec.Reason,
		&rec.ReasonDetail,
		&rec.RuntimeState,
		&durNs,
		&leaseNs,
		&ttftNs,
		&rec.DecodeSeconds,
		&hasUsageIn,
		&rec.InputTokens,
		&rec.CacheReadTokens,
		&rec.OutputTokens,
	)
	if err != nil {
		return Record{}, err
	}

	rec.At = time.Unix(0, atNs).UTC()
	rec.Listener = Listener(listener)
	rec.Kind = Kind(kind)
	rec.Stream = streamInt != 0
	rec.Denied = deniedInt != 0
	rec.Duration = time.Duration(durNs)
	rec.LeaseDuration = time.Duration(leaseNs)
	rec.TTFT = time.Duration(ttftNs)
	rec.HasUsage = hasUsageIn != 0

	return rec, nil
}

// Recent returns all retained records ordered newest first.
func (s *Store) Recent() []Record {
	s.Flush()

	ctx := context.Background()
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+selectColumns+` FROM request_events ORDER BY id DESC`)
	if err != nil {
		s.reportError("query", err)
		return nil
	}
	defer func() { _ = rows.Close() }()

	var out []Record
	for rows.Next() {
		rec, scanErr := scanRecord(rows)
		if scanErr != nil {
			s.reportError("query", scanErr)
			return out
		}
		out = append(out, rec)
	}

	if err = rows.Err(); err != nil {
		s.reportError("query", err)
	}

	return out
}

// Get returns the retained record with the given ID.
func (s *Store) Get(id uint64) (Record, bool) {
	return s.GetContext(context.Background(), id)
}

// GetContext returns the retained record with the given ID, respecting ctx cancellation.
func (s *Store) GetContext(ctx context.Context, id uint64) (Record, bool) {
	if id == 0 {
		return Record{}, false
	}

	if err := s.FlushContext(ctx); err != nil && ctx.Err() != nil {
		return Record{}, false
	}

	row := s.readDB.QueryRowContext(ctx, `SELECT `+selectColumns+` FROM request_events WHERE id = ?`, id)
	rec, err := scanRecord(row)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
			s.reportError("query", err)
		}
		return Record{}, false
	}

	return rec, true
}

// Count returns the number of retained records.
func (s *Store) Count() int {
	s.Flush()

	var count int
	err := s.readDB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM request_events`).Scan(&count)
	if err != nil {
		s.reportError("query", err)
		return 0
	}

	return count
}

// Capacity returns the maximum number of retained records (0 when unbounded by row count).
func (s *Store) Capacity() int {
	return s.capacity
}

// Query filters, sorts, and cursor-paginates retained records.
func (s *Store) Query(q Query) Page {
	return s.QueryContext(context.Background(), q)
}

func (s *Store) querySummary(ctx context.Context, q Query) (int, int, time.Time, error) {
	var (
		total       int
		denied      int
		oldestNs    sql.NullInt64
		summarySQL  string
		summaryArgs []any
	)
	if q.ScopeSummaryToUser && q.User != "" {
		summarySQL = `SELECT
			(SELECT COUNT(*) FROM request_events WHERE user_id = ?),
			(SELECT COUNT(*) FROM request_events WHERE user_id = ? AND denied = 1),
			(SELECT MIN(at_unix_ns) FROM request_events WHERE user_id = ?)`
		summaryArgs = []any{q.User, q.User, q.User}
	} else {
		summarySQL = `SELECT
			(SELECT COUNT(*) FROM request_events),
			(SELECT COUNT(*) FROM request_events WHERE denied = 1),
			(SELECT MIN(at_unix_ns) FROM request_events)`
	}
	if err := s.readDB.QueryRowContext(ctx, summarySQL, summaryArgs...).Scan(&total, &denied, &oldestNs); err != nil {
		return 0, 0, time.Time{}, err
	}

	var oldest time.Time
	if oldestNs.Valid {
		oldest = time.Unix(0, oldestNs.Int64).UTC()
	}

	return total, denied, oldest, nil
}

// QueryContext filters, sorts, and cursor-paginates retained records, respecting ctx cancellation.
func (s *Store) QueryContext(ctx context.Context, q Query) Page {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultQueryLimit
	}

	limit = min(limit, maxQueryLimit)

	page := Page{
		Capacity: s.capacity,
		Events:   []Record{},
	}

	if err := s.FlushContext(ctx); err != nil && ctx.Err() != nil {
		return page
	}

	total, denied, oldest, err := s.querySummary(ctx, q)
	if err != nil {
		if ctx.Err() == nil {
			s.reportError("query", err)
		}
		return page
	}

	page.Total = total
	page.Denied = denied
	page.OldestAt = oldest

	whereClause, args := buildWhere(q, false)
	sameAsSummary := whereClause == "" ||
		(q.ScopeSummaryToUser && q.User != "" && whereClause == " WHERE user_id = ?")
	if sameAsSummary {
		page.Matched = page.Total
	} else if err = s.readDB.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM request_events`+whereClause,
		args...,
	).Scan(&page.Matched); err != nil {
		if ctx.Err() == nil {
			s.reportError("query", err)
		}
		return page
	}

	sortOrder := q.Sort
	if sortOrder == "" {
		sortOrder = SortNewest
	}

	pageWhere, pageArgs := buildWhere(q, true)
	orderClause := orderByFor(sortOrder)
	pageArgs = append(pageArgs, limit+1)

	//nolint:gosec // predicates and order clauses are constant strings, all values are bound parameters
	query := `SELECT ` + selectColumns + ` FROM request_events` + pageWhere + orderClause + ` LIMIT ?`
	rows, err := s.readDB.QueryContext(ctx, query, pageArgs...)
	if err != nil {
		if ctx.Err() == nil {
			s.reportError("query", err)
		}
		return page
	}
	defer func() { _ = rows.Close() }()

	results := make([]Record, 0, limit+1)
	for rows.Next() {
		rec, scanErr := scanRecord(rows)
		if scanErr != nil {
			if ctx.Err() == nil {
				s.reportError("query", scanErr)
			}
			return page
		}
		results = append(results, rec)
	}

	if err = rows.Err(); err != nil {
		if ctx.Err() == nil {
			s.reportError("query", err)
		}
		return page
	}

	if len(results) > limit {
		page.Events = results[:limit]
		if sortOrder == SortNewest {
			page.NextBefore = page.Events[len(page.Events)-1].ID
		}
	} else if len(results) > 0 {
		page.Events = results
	}

	return page
}

func buildWhere(q Query, includeCursors bool) (string, []any) {
	var (
		clauses []string
		args    []any
	)

	if q.User != "" {
		clauses = append(clauses, "user_id = ?")
		args = append(args, q.User)
	}

	if q.Client != "" {
		clauses = append(clauses, "client_id = ?")
		args = append(args, q.Client)
	}

	if q.Model != "" {
		clauses = append(clauses, "model = ?")
		args = append(args, q.Model)
	}

	if q.Kind != "" {
		clauses = append(clauses, "kind = ?")
		args = append(args, string(q.Kind))
	}

	if q.Endpoint != "" {
		clauses = append(clauses, "endpoint = ?")
		args = append(args, q.Endpoint)
	}

	if q.Reason != "" {
		switch q.Reason {
		case "client_canceled":
			clauses = append(clauses, "(reason = ? OR (reason = '' AND status = 499))")
		case "upstream_capacity":
			clauses = append(clauses, "(reason = ? OR (reason = '' AND status = 429))")
		case "upstream_error":
			clauses = append(clauses, "(reason = ? OR (reason = '' AND status >= 500))")
		case "request_error":
			clauses = append(
				clauses,
				"(reason = ? OR (reason = '' AND (status < 200 OR (status >= 400 AND status < 500 AND status != 429 AND status != 499))))",
			)
		default:
			clauses = append(clauses, "reason = ?")
		}
		args = append(args, q.Reason)
	}

	if !q.Since.IsZero() {
		clauses = append(clauses, "at_unix_ns >= ?")
		args = append(args, q.Since.UTC().UnixNano())
	}

	if !q.Until.IsZero() {
		clauses = append(clauses, "at_unix_ns <= ?")
		args = append(args, q.Until.UTC().UnixNano())
	}

	switch q.Result {
	case ResultOK:
		clauses = append(clauses, "denied = 0 AND status >= 200 AND status < 400")
	case ResultDenied:
		clauses = append(clauses, "denied = 1")
	case ResultError:
		clauses = append(clauses, "denied = 0 AND (status < 200 OR status >= 400)")
	case "", ResultAll:
	}

	if includeCursors {
		if q.Before > 0 {
			clauses = append(clauses, "id < ?")
			args = append(args, q.Before)
		}

		if q.After > 0 {
			clauses = append(clauses, "id > ?")
			args = append(args, q.After)
		}
	}

	if len(clauses) == 0 {
		return "", nil
	}

	return " WHERE " + strings.Join(clauses, " AND "), args
}

func orderByFor(sort SortOrder) string {
	switch sort {
	case SortOldest:
		return " ORDER BY id ASC"
	case SortDurationDesc:
		return " ORDER BY duration_ns DESC, id DESC"
	case SortNewest:
		return " ORDER BY id DESC"
	default:
		return " ORDER BY id DESC"
	}
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}

	return string([]rune(s)[:maxRunes])
}

func boolToInt(b bool) int {
	if b {
		return 1
	}

	return 0
}

// ActiveTimeBucket holds summed non-denied request duration for one user and UTC minute.
type ActiveTimeBucket struct {
	UserID        string
	Minute        int64
	DurationNs    int64
	ResetFiltered bool
}

// LoadActiveTimeBuckets returns aggregated active request time per user and UTC minute
// for all non-denied events at or after since. When userResets is provided, events at or
// before each user's reset timestamp are filtered out before minute bucketing.
func (s *Store) LoadActiveTimeBuckets(
	ctx context.Context,
	since time.Time,
	userResets ...map[string]time.Time,
) ([]ActiveTimeBucket, error) {
	if err := s.FlushContext(ctx); err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("flush before loading active time buckets: %w", err)
	}

	var resets map[string]time.Time
	hasResetMap := len(userResets) > 0 && userResets[0] != nil
	if hasResetMap {
		resets = userResets[0]
	}

	const minuteNs = int64(time.Minute)
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT user_id, at_unix_ns, CASE WHEN lease_duration_ns > 0 THEN lease_duration_ns ELSE duration_ns END
		FROM request_events
		WHERE denied = 0 AND at_unix_ns >= ? AND (lease_duration_ns > 0 OR duration_ns > 0)
	`, since.UTC().UnixNano())
	if err != nil {
		return nil, fmt.Errorf("load active time buckets: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type bucketKey struct {
		userID string
		minute int64
	}
	sums := make(map[bucketKey]int64)

	for rows.Next() {
		var (
			userID   string
			atUnixNs int64
			durNs    int64
		)
		if err := rows.Scan(&userID, &atUnixNs, &durNs); err != nil {
			return nil, fmt.Errorf("scan active time bucket: %w", err)
		}
		if durNs <= 0 {
			continue
		}
		if hasResetMap {
			if resetAt, ok := resets[userID]; ok {
				resetNs := resetAt.UTC().UnixNano()
				if atUnixNs <= resetNs {
					continue
				}
				durNs = min(durNs, atUnixNs-resetNs)
			}
		}

		k := bucketKey{userID: userID, minute: atUnixNs / minuteNs}
		sums[k] += durNs
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate active time buckets: %w", err)
	}

	out := make([]ActiveTimeBucket, 0, len(sums))
	for k, total := range sums {
		out = append(out, ActiveTimeBucket{
			UserID:        k.userID,
			Minute:        k.minute,
			DurationNs:    total,
			ResetFiltered: hasResetMap,
		})
	}
	slices.SortFunc(out, func(a, b ActiveTimeBucket) int {
		return cmp.Or(strings.Compare(a.UserID, b.UserID), cmp.Compare(a.Minute, b.Minute))
	})

	return out, nil
}

func normalizeRuntimeState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "loaded", "loading", "unloaded":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}
