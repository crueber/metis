package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"

	"git.packden.us/crueber/metis/internal/metrics"
)

const timeLayout = "2006-01-02T15:04:05.000Z"

var (
	ErrNotFound     = errors.New("record not found")
	ErrTokenExpired = errors.New("token has expired")
	ErrTokenUsed    = errors.New("token has already been used")
	ErrConflict     = errors.New("conflict")
)

type Store struct {
	writer     *sql.DB
	reader     *sql.DB
	dataDir    string
	dbPath     string
	dialect    Dialect
	lockFile   *os.File
	noLock     bool
	queryCount atomic.Int64
}

func (s *Store) isPostgres() bool {
	if s == nil {
		return false
	}
	return s.dialect == DialectPostgres || s.Dialect() == DialectPostgres
}

type countingConnector struct {
	drv     *sqlite.Driver
	dsn     string
	counter *atomic.Int64
}

func (c *countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	raw, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: raw, counter: c.counter}, nil
}

func (c *countingConnector) Driver() driver.Driver { return c.drv }

type countingConn struct {
	driver.Conn
	counter *atomic.Int64
}

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.counter != nil {
		c.counter.Add(1)
	}
	if qc, ok := c.Conn.(driver.QueryerContext); ok {
		return qc.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.counter != nil {
		c.counter.Add(1)
	}
	if ec, ok := c.Conn.(driver.ExecerContext); ok {
		return ec.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var st driver.Stmt
	var err error
	if pc, ok := c.Conn.(driver.ConnPrepareContext); ok {
		st, err = pc.PrepareContext(ctx, query)
	} else {
		st, err = c.Conn.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &countingStmt{Stmt: st, counter: c.counter}, nil
}

func (c *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if bt, ok := c.Conn.(driver.ConnBeginTx); ok {
		return bt.BeginTx(ctx, opts)
	}
	//lint:ignore SA1019 countingConn must satisfy driver.Conn for drivers without ConnBeginTx
	return c.Conn.Begin()
}

type countingStmt struct {
	driver.Stmt
	counter *atomic.Int64
}

func (s *countingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if s.counter != nil {
		s.counter.Add(1)
	}
	if qc, ok := s.Stmt.(driver.StmtQueryContext); ok {
		return qc.QueryContext(ctx, args)
	}
	return nil, driver.ErrSkip
}

func (s *countingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if s.counter != nil {
		s.counter.Add(1)
	}
	if ec, ok := s.Stmt.(driver.StmtExecContext); ok {
		return ec.ExecContext(ctx, args)
	}
	return nil, driver.ErrSkip
}

// QueryCount returns the total number of SQL queries and statements executed against this Store.
func (s *Store) QueryCount() int64 { return s.queryCount.Load() }

// ResetQueryCount resets the SQL query counter to zero.
func (s *Store) ResetQueryCount() { s.queryCount.Store(0) }

type Options struct {
	NoLock    bool
	NoMigrate bool
	ReadDBURL string
}

// Open initializes the data directory lock, opens SQLite WAL writer and reader pools
// with mandatory PRAGMAs (or PostgreSQL pools when dbPath is a postgres:// URL),
// verifies FTS support, and runs pending migrations.
func Open(ctx context.Context, dataDir, dbPath string, opts Options) (*Store, error) {
	if DetectDialect(dbPath) == DialectPostgres {
		return openPostgres(ctx, dbPath, opts)
	}

	if dataDir == "" {
		home, _ := os.UserHomeDir()
		if home == "" {
			home = "."
		}
		dataDir = filepath.Join(home, ".metis")
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create data dir: %w", err)
	}

	if dbPath == "" {
		dbPath = filepath.Join(dataDir, "metis.db")
	}

	var lockFile *os.File
	if !opts.NoLock {
		lockPath := filepath.Join(dataDir, "metis.lock")
		var err error
		// #nosec G304 -- lock path is dataDir/metis.lock under the operator-configured data dir
		lockFile, err = os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, fmt.Errorf("failed to open lock file: %w", err)
		}

		if err := flock(lockFile); err != nil {
			holderPID := readLockHolderPID(lockPath)
			_ = lockFile.Close()
			if holderPID != "" {
				return nil, fmt.Errorf("database locked by another Metis instance (data dir: %s, holder PID: %s): %w", dataDir, holderPID, err)
			}
			return nil, fmt.Errorf("database locked by another Metis instance (data dir: %s): %w", dataDir, err)
		}

		_ = lockFile.Truncate(0)
		_, _ = lockFile.Seek(0, 0)
		_, _ = fmt.Fprintf(lockFile, "%d\n", os.Getpid())
		_ = lockFile.Sync()
	}

	s := &Store{
		dataDir:  dataDir,
		dbPath:   dbPath,
		dialect:  DialectSQLite,
		lockFile: lockFile,
		noLock:   opts.NoLock,
	}

	drv := &sqlite.Driver{}
	basePragmas := "_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-65536)&_pragma=wal_autocheckpoint(1000)&_pragma=journal_size_limit(67108864)"
	writerDSN := fmt.Sprintf("file:%s?%s&_txlock=immediate", dbPath, basePragmas)
	writer := sql.OpenDB(&countingConnector{drv: drv, dsn: writerDSN, counter: &s.queryCount})
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)

	maxReaders := runtime.NumCPU()
	if maxReaders < 4 {
		maxReaders = 4
	}
	readerDSN := fmt.Sprintf("file:%s?%s", dbPath, basePragmas)
	reader := sql.OpenDB(&countingConnector{drv: drv, dsn: readerDSN, counter: &s.queryCount})
	reader.SetMaxOpenConns(maxReaders)
	reader.SetMaxIdleConns(maxReaders)

	s.writer = writer
	s.reader = reader

	if err := s.VerifyFTS5(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}

	if !opts.NoMigrate {
		if err := s.Migrate(ctx); err != nil {
			_ = s.Close()
			return nil, err
		}
	}

	return s, nil
}

func (s *Store) Writer() *sql.DB { return s.writer }
func (s *Store) Reader() *sql.DB { return s.reader }
func (s *Store) DataDir() string { return s.dataDir }
func (s *Store) DBPath() string  { return s.dbPath }

// Close optimizes SQLite statistics, truncates the WAL, closes connection pools, and releases the lock.
func (s *Store) Close() error {
	if !s.isPostgres() {
		_, _ = s.writer.Exec("PRAGMA optimize;")
		_, _ = s.writer.Exec("PRAGMA wal_checkpoint(TRUNCATE);")
	}

	errWriter := s.writer.Close()
	var errReader error
	if s.reader != nil && s.reader != s.writer {
		errReader = s.reader.Close()
	}

	if s.lockFile != nil {
		releaseLockFile(s.lockFile)
		_ = os.Remove(filepath.Join(s.dataDir, "metis.lock"))
	}

	if errWriter != nil {
		return errWriter
	}
	return errReader
}

// CheckpointWAL checkpoints the WAL and updates the wal size metric (no-op for PostgreSQL).
func (s *Store) CheckpointWAL(ctx context.Context) error {
	if s.isPostgres() {
		return nil
	}
	if _, err := s.writer.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE);"); err != nil {
		return err
	}
	if info, err := os.Stat(s.dbPath + "-wal"); err == nil {
		metrics.SetGauge("metis_wal_size_bytes", info.Size())
	} else {
		metrics.SetGauge("metis_wal_size_bytes", 0)
	}
	return nil
}

// CompactSQLite reclaims free pages incrementally, truncates the WAL, refreshes planner stats,
// and merges FTS5 b-tree segments (no-op on PostgreSQL).
func (s *Store) CompactSQLite(ctx context.Context) error {
	if s == nil || s.isPostgres() {
		return nil
	}
	for _, stmt := range []string{
		"INSERT INTO block_fts(block_fts, rank) VALUES('merge', 200);",
		"PRAGMA incremental_vacuum(500);",
		"PRAGMA optimize;",
		"PRAGMA wal_checkpoint(TRUNCATE);",
	} {
		if _, err := s.writer.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// WithTx executes fn inside a BEGIN IMMEDIATE transaction, retrying up to 3 times on SQLITE_BUSY with 10-40ms jitter.
func (s *Store) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	var tx *sql.Tx
	var err error

	for attempt := 0; attempt < 3; attempt++ {
		tx, err = s.writer.BeginTx(ctx, nil)
		if err == nil {
			break
		}
		if !isSQLiteBusy(err) {
			return err
		}
		metrics.IncCounter("metis_sqlite_busy_total")
		if attempt < 2 {
			// #nosec G404 -- jitter for SQLITE_BUSY retry backoff, not security-sensitive
			jitter := time.Duration(10+rand.IntN(31)) * time.Millisecond
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(jitter):
			}
		}
	}
	if err != nil {
		return fmt.Errorf("failed to begin immediate tx: %w", err)
	}

	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}

	if err := tx.Commit(); err != nil {
		if isSQLiteBusy(err) {
			metrics.IncCounter("metis_sqlite_busy_total")
		}
		return err
	}
	return nil
}

// VerifyFTS5 checks PRAGMA compile_options for ENABLE_FTS5 and probes FTS5 virtual table creation
// on SQLite, or verifies PostgreSQL tsvector FTS readiness on PostgreSQL.
func (s *Store) VerifyFTS5(ctx context.Context) error {
	if s.isPostgres() {
		var vec string
		if err := s.writer.QueryRowContext(ctx, "SELECT to_tsvector('english', 'metis')::text;").Scan(&vec); err != nil {
			return fmt.Errorf("PostgreSQL tsvector FTS check failed: %w", err)
		}
		return nil
	}

	rows, err := s.writer.QueryContext(ctx, "PRAGMA compile_options;")
	if err != nil {
		return fmt.Errorf("failed to query SQLite compile_options: %w", err)
	}
	hasFTS5 := false
	for rows.Next() {
		var opt string
		if err := rows.Scan(&opt); err == nil && opt == "ENABLE_FTS5" {
			hasFTS5 = true
		}
	}
	_ = rows.Close()
	if !hasFTS5 {
		return errors.New("FTS5 extension not compiled into SQLite (missing ENABLE_FTS5)")
	}

	_, err = s.writer.ExecContext(ctx, "CREATE VIRTUAL TABLE IF NOT EXISTS _fts5_probe USING fts5(x); DROP TABLE IF EXISTS _fts5_probe;")
	if err != nil {
		return fmt.Errorf("FTS5 extension not available in SQLite: %w", err)
	}
	return nil
}

func readLockHolderPID(lockPath string) string {
	// #nosec G304 -- reads the file holding the PID of the process that owns the data dir lock
	b, err := os.ReadFile(lockPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func releaseLockFile(f *os.File) {
	if f == nil {
		return
	}
	funlock(f)
	_ = f.Close()
}

func isSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "database is locked") || strings.Contains(msg, "SQLITE_BUSY")
}

func formatTime(t time.Time) string {
	return t.UTC().Format(timeLayout)
}

func parseTime(s string) (time.Time, error) {
	for _, layout := range []string{
		timeLayout,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid timestamp format: %q", s)
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullStringPtr(s *string) any {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}
