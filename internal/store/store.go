package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	_ "modernc.org/sqlite"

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
	writer   *sql.DB
	reader   *sql.DB
	dataDir  string
	dbPath   string
	lockFile *os.File
	noLock   bool
}

type Options struct {
	NoLock    bool
	NoMigrate bool
}

// Open initializes the data directory lock, opens SQLite WAL writer and reader pools
// with mandatory PRAGMAs, verifies FTS5 support, and runs pending migrations.
func Open(ctx context.Context, dataDir, dbPath string, opts Options) (*Store, error) {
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
		lockFile, err = os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, fmt.Errorf("failed to open lock file: %w", err)
		}

		if err := flock(lockFile); err != nil {
			holderPID := readLockHolderPID(lockPath)
			lockFile.Close()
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

	basePragmas := "_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-65536)&_pragma=wal_autocheckpoint(1000)"
	writerDSN := fmt.Sprintf("file:%s?%s&_txlock=immediate", dbPath, basePragmas)
	writer, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		releaseLockFile(lockFile)
		return nil, fmt.Errorf("failed to open writer db: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)

	maxReaders := runtime.NumCPU()
	if maxReaders < 4 {
		maxReaders = 4
	}
	readerDSN := fmt.Sprintf("file:%s?%s", dbPath, basePragmas)
	reader, err := sql.Open("sqlite", readerDSN)
	if err != nil {
		writer.Close()
		releaseLockFile(lockFile)
		return nil, fmt.Errorf("failed to open reader db: %w", err)
	}
	reader.SetMaxOpenConns(maxReaders)
	reader.SetMaxIdleConns(maxReaders)

	s := &Store{
		writer:   writer,
		reader:   reader,
		dataDir:  dataDir,
		dbPath:   dbPath,
		lockFile: lockFile,
		noLock:   opts.NoLock,
	}

	if err := s.VerifyFTS5(ctx); err != nil {
		s.Close()
		return nil, err
	}

	if !opts.NoMigrate {
		if err := s.Migrate(ctx); err != nil {
			s.Close()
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
	_, _ = s.writer.Exec("PRAGMA optimize;")
	_, _ = s.writer.Exec("PRAGMA wal_checkpoint(TRUNCATE);")

	errWriter := s.writer.Close()
	errReader := s.reader.Close()

	if s.lockFile != nil {
		releaseLockFile(s.lockFile)
		_ = os.Remove(filepath.Join(s.dataDir, "metis.lock"))
	}

	if errWriter != nil {
		return errWriter
	}
	return errReader
}

// CheckpointWAL checkpoints the WAL and updates the wal size metric.
func (s *Store) CheckpointWAL(ctx context.Context) error {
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

// VerifyFTS5 checks PRAGMA compile_options for ENABLE_FTS5 and probes FTS5 virtual table creation.
func (s *Store) VerifyFTS5(ctx context.Context) error {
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
