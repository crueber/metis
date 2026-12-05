package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/store/migrations"
)

type migrationFile struct {
	version  int
	name     string
	content  string
	checksum string
}

// legacyMigrationChecksums records the historical pre-privacy-fix SHA-256 digests
// of Migration 0006 so already-migrated databases continue to pass verification
// while unapplied pre-0006 databases execute the corrected ownership remap.
var legacyMigrationChecksums = map[string]map[int]string{
	".pg.sql": {
		6: "597f80aa48160c7fb9886918ae6e6765c229eb5787b1c7f629a21058306b8a99",
	},
	".sqlite.sql": {
		6: "7cc6298d60b3e2f3c3d3102c98d29ff201c5ab17f53099104e0ff45fd783f92e",
	},
}

func isAcceptableMigrationChecksum(suffix string, version int, existing, current string) bool {
	if existing == current {
		return true
	}
	if byVer, ok := legacyMigrationChecksums[suffix]; ok {
		if legacy, ok2 := byVer[version]; ok2 && existing == legacy {
			return true
		}
	}
	return false
}

func loadEmbeddedSQLiteMigrations() ([]migrationFile, error) {
	return loadEmbeddedMigrations(".sqlite.sql")
}

func loadEmbeddedMigrations(suffix string) ([]migrationFile, error) {
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return nil, fmt.Errorf("failed to read migrations FS: %w", err)
	}

	var mFiles []migrationFile
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), suffix) {
			continue
		}
		var version int
		if _, err := fmt.Sscanf(entry.Name(), "%d_", &version); err != nil {
			continue
		}
		b, err := fs.ReadFile(migrations.FS, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("failed to read migration %s: %w", entry.Name(), err)
		}
		sum := fmt.Sprintf("%x", sha256.Sum256(b))
		mFiles = append(mFiles, migrationFile{
			version:  version,
			name:     entry.Name(),
			content:  string(b),
			checksum: sum,
		})
	}

	sort.Slice(mFiles, func(i, j int) bool {
		return mFiles[i].version < mFiles[j].version
	})
	return mFiles, nil
}

// Migrate verifies applied migration checksums, takes a pre-migration VACUUM INTO backup
// on SQLite when pending migrations exist, and applies pending migrations transactionally.
func (s *Store) Migrate(ctx context.Context) error {
	if s.isPostgres() {
		return migratePostgres(ctx, s.writer)
	}
	mFiles, err := loadEmbeddedMigrations(".sqlite.sql")
	if err != nil {
		return err
	}

	_, err = s.writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migration (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			checksum   TEXT NOT NULL,
			applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		);
	`)
	if err != nil {
		return fmt.Errorf("failed to ensure schema_migration table: %w", err)
	}

	var pending []migrationFile
	for _, m := range mFiles {
		var existingChecksum string
		err := s.writer.QueryRowContext(ctx, "SELECT checksum FROM schema_migration WHERE version = ?;", m.version).Scan(&existingChecksum)
		if err == nil {
			if !isAcceptableMigrationChecksum(".sqlite.sql", m.version, existingChecksum, m.checksum) {
				return fmt.Errorf("migration checksum mismatch for version %d (%s): database has %s, embedded has %s", m.version, m.name, existingChecksum, m.checksum)
			}
			continue
		} else if err != sql.ErrNoRows {
			return fmt.Errorf("failed to check migration version %d: %w", m.version, err)
		}
		pending = append(pending, m)
	}

	if len(pending) == 0 {
		return nil
	}

	// Pre-migration VACUUM INTO snapshot before applying DDL changes.
	if s.dataDir != "" && s.dbPath != ":memory:" {
		backupDir := filepath.Join(s.dataDir, "backups")
		if err := os.MkdirAll(backupDir, 0700); err != nil {
			return fmt.Errorf("failed to create pre-migration backup dir: %w", err)
		}
		prePath := filepath.Join(backupDir, fmt.Sprintf("pre-migrate-%s.db", time.Now().UTC().Format("20060102T150405Z")))
		_ = os.Remove(prePath)
		if _, err := s.writer.ExecContext(ctx, "VACUUM INTO ?;", prePath); err != nil {
			return fmt.Errorf("pre-migration VACUUM INTO failed: %w", err)
		}
		// #nosec G304 -- prePath is a timestamped backup inside the store data dir
		if f, err := os.Open(prePath); err == nil {
			_ = f.Sync()
			_ = f.Close()
		}
	}

	conn, err := s.writer.Conn(ctx)
	if err != nil {
		return fmt.Errorf("failed to acquire migration connection: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "PRAGMA foreign_keys = ON;")
		_ = conn.Close()
	}()

	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
		return fmt.Errorf("failed to disable foreign keys for migration: %w", err)
	}

	appliedVersion13 := false
	appliedVersion14 := false
	for _, m := range pending {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("failed to begin tx for migration %s: %w", m.name, err)
		}

		if _, err := tx.ExecContext(ctx, m.content); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("failed to execute migration %s: %w", m.name, err)
		}

		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migration (version, name, checksum) VALUES (?, ?, ?);", m.version, m.name, m.checksum); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("failed to record migration %s: %w", m.name, err)
		}

		fkRows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check;")
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("failed foreign_key_check after migration %s: %w", m.name, err)
		}
		var fkErr string
		if fkRows.Next() {
			var tbl, parent string
			var rowid, fkid int64
			if scanErr := fkRows.Scan(&tbl, &rowid, &parent, &fkid); scanErr == nil {
				fkErr = fmt.Sprintf("table=%s rowid=%d parent=%s fkid=%d", tbl, rowid, parent, fkid)
			} else {
				fkErr = scanErr.Error()
			}
		}
		_ = fkRows.Close()
		if fkErr != "" {
			_ = tx.Rollback()
			return fmt.Errorf("migration %s left foreign key violations (%s)", m.name, fkErr)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit migration %s: %w", m.name, err)
		}
		if m.version == 13 {
			appliedVersion13 = true
		}
		if m.version == 14 {
			appliedVersion14 = true
		}
	}

	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		return fmt.Errorf("failed to re-enable foreign keys after migration: %w", err)
	}

	if appliedVersion14 {
		// PRAGMA auto_vacuum = INCREMENTAL only takes effect when followed immediately by VACUUM.
		_, _ = conn.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL;")
		_, _ = conn.ExecContext(ctx, "VACUUM;")
		_, _ = conn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);")
	} else if appliedVersion13 {
		_, _ = conn.ExecContext(ctx, "VACUUM;")
		_, _ = conn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);")
	}

	_, _ = conn.ExecContext(ctx, "PRAGMA optimize;")
	_, _ = conn.ExecContext(ctx, "ANALYZE;")
	return nil
}

// migratePostgres verifies applied PostgreSQL migration checksums and applies pending .pg.sql
// migrations transactionally under a PostgreSQL session advisory lock so concurrent replicas serialize.
func migratePostgres(ctx context.Context, writer *sql.DB) error {
	mFiles, err := loadEmbeddedMigrations(".pg.sql")
	if err != nil {
		return err
	}

	const pgMigrationLockID int64 = 781234901234
	conn, err := writer.Conn(ctx)
	if err != nil {
		return fmt.Errorf("failed to acquire postgres migration connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1);", pgMigrationLockID); err != nil {
		return fmt.Errorf("failed to acquire postgres migration advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock($1);", pgMigrationLockID)
	}()

	_, err = conn.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migration (
			version    BIGINT PRIMARY KEY,
			name       TEXT NOT NULL,
			checksum   TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
	`)
	if err != nil {
		return fmt.Errorf("failed to ensure postgres schema_migration table: %w", err)
	}

	var pending []migrationFile
	for _, m := range mFiles {
		var existingChecksum string
		err := conn.QueryRowContext(ctx, "SELECT checksum FROM schema_migration WHERE version = $1;", m.version).Scan(&existingChecksum)
		if err == nil {
			if !isAcceptableMigrationChecksum(".pg.sql", m.version, existingChecksum, m.checksum) {
				return fmt.Errorf("migration checksum mismatch for version %d (%s): database has %s, embedded has %s", m.version, m.name, existingChecksum, m.checksum)
			}
			continue
		} else if err != sql.ErrNoRows {
			return fmt.Errorf("failed to check postgres migration version %d: %w", m.version, err)
		}
		pending = append(pending, m)
	}

	if len(pending) == 0 {
		return nil
	}

	for _, m := range pending {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("failed to begin tx for postgres migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, m.content); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("failed to execute postgres migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migration (version, name, checksum) VALUES ($1, $2, $3);", m.version, m.name, m.checksum); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("failed to record postgres migration %s: %w", m.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit postgres migration %s: %w", m.name, err)
		}
	}
	return nil
}

// VerifyMigrationChecksums verifies that applied migrations match the embedded ledger.
func (s *Store) VerifyMigrationChecksums(ctx context.Context) error {
	suffix := ".sqlite.sql"
	if s.isPostgres() {
		suffix = ".pg.sql"
	}
	mFiles, err := loadEmbeddedMigrations(suffix)
	if err != nil {
		return err
	}
	expected := make(map[int]migrationFile, len(mFiles))
	for _, m := range mFiles {
		expected[m.version] = m
	}

	rows, err := s.reader.QueryContext(ctx, "SELECT version, name, checksum FROM schema_migration ORDER BY version ASC;")
	if err != nil {
		return fmt.Errorf("failed to read schema_migration: %w", err)
	}
	defer rows.Close()

	appliedCount := 0
	for rows.Next() {
		var version int
		var name, checksum string
		if err := rows.Scan(&version, &name, &checksum); err != nil {
			return err
		}
		appliedCount++
		m, ok := expected[version]
		if !ok {
			return fmt.Errorf("unknown applied migration version %d (%s)", version, name)
		}
		if !isAcceptableMigrationChecksum(suffix, version, checksum, m.checksum) {
			return fmt.Errorf("checksum mismatch for migration %d (%s): db=%s embedded=%s", version, name, checksum, m.checksum)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if appliedCount != len(mFiles) {
		return fmt.Errorf("applied migration count %d does not match embedded count %d", appliedCount, len(mFiles))
	}
	return nil
}
