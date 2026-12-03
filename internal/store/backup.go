package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type BlobManifestEntry struct {
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
	RelPath   string `json:"rel_path"`
}

type BackupManifest struct {
	DBFile          string              `json:"db_file"`
	ManifestFile    string              `json:"manifest_file,omitempty"`
	Timestamp       time.Time           `json:"timestamp"`
	SHA256          string              `json:"sha256"`
	SizeBytes       int64               `json:"size_bytes"`
	Blobs           []BlobManifestEntry `json:"blobs,omitempty"`
	Encrypted       bool                `json:"encrypted,omitempty"`
	Cipher          string              `json:"cipher,omitempty"`
	EncryptedFile   string              `json:"encrypted_file,omitempty"`
	EncryptedSHA256 string              `json:"encrypted_sha256,omitempty"`
	OffhostTarget   string              `json:"offhost_target,omitempty"`
}

// SnapshotManifestPath returns the per-snapshot manifest filename for a given backup DB or encrypted archive path.
func SnapshotManifestPath(backupPath string) string {
	dir := filepath.Dir(backupPath)
	base := filepath.Base(backupPath)
	for _, ext := range []string{".age", ".enc", ".db"} {
		base = strings.TrimSuffix(base, ext)
	}
	return filepath.Join(dir, base+".manifest.json")
}

// ErrBackupUnsupportedOnPostgres is returned when SQLite VACUUM INTO backup is invoked against a PostgreSQL store.
var ErrBackupUnsupportedOnPostgres = errors.New("sqlite VACUUM INTO backup is not supported on postgresql; use pg_dump or WAL archiving")

// Backup writes a consistent VACUUM INTO SQLite snapshot, fsyncs it, hashes it,
// records the content-addressed blob manifest, and writes both a per-snapshot manifest
// (<snapshot>.manifest.json) and the latest manifest.json pointer.
func (s *Store) Backup(ctx context.Context, destDir string) (BackupManifest, error) {
	if s.isPostgres() {
		return BackupManifest{}, ErrBackupUnsupportedOnPostgres
	}
	if err := os.MkdirAll(destDir, 0700); err != nil {
		return BackupManifest{}, fmt.Errorf("failed to create backup dest dir: %w", err)
	}

	now := time.Now().UTC()
	tsBase := now.Format("20060102T150405Z")
	dbFile := fmt.Sprintf("metis-%s.db", tsBase)
	backupDBPath := filepath.Join(destDir, dbFile)
	for seq := 1; ; seq++ {
		if _, err := os.Stat(backupDBPath); os.IsNotExist(err) {
			break
		}
		dbFile = fmt.Sprintf("metis-%s-%03d.db", tsBase, seq)
		backupDBPath = filepath.Join(destDir, dbFile)
	}

	if _, err := s.writer.ExecContext(ctx, "VACUUM INTO ?;", backupDBPath); err != nil {
		return BackupManifest{}, fmt.Errorf("VACUUM INTO failed: %w", err)
	}

	sum, sizeBytes, err := hashAndSyncFile(backupDBPath)
	if err != nil {
		return BackupManifest{}, err
	}

	blobs, err := buildBlobManifest(filepath.Join(s.dataDir, "blobs"))
	if err != nil {
		return BackupManifest{}, fmt.Errorf("failed to build blob manifest: %w", err)
	}

	snapManifestPath := SnapshotManifestPath(backupDBPath)
	manifest := BackupManifest{
		DBFile:       dbFile,
		ManifestFile: filepath.Base(snapManifestPath),
		Timestamp:    now,
		SHA256:       sum,
		SizeBytes:    sizeBytes,
		Blobs:        blobs,
	}

	if err := writeBackupManifestFiles(destDir, snapManifestPath, manifest); err != nil {
		return BackupManifest{}, err
	}

	return manifest, nil
}

// WriteBackupManifestFiles persists both the per-snapshot manifest and latest manifest.json.
func WriteBackupManifestFiles(destDir, snapManifestPath string, manifest BackupManifest) error {
	return writeBackupManifestFiles(destDir, snapManifestPath, manifest)
}

func writeBackupManifestFiles(destDir, snapManifestPath string, manifest BackupManifest) error {
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(snapManifestPath, manifestBytes, 0600); err != nil {
		return fmt.Errorf("failed to write snapshot manifest: %w", err)
	}
	latestPath := filepath.Join(destDir, "manifest.json")
	if err := os.WriteFile(latestPath, manifestBytes, 0600); err != nil {
		return fmt.Errorf("failed to write manifest.json: %w", err)
	}
	return nil
}

// Restore restores a plaintext or encrypted database backup (verifying its per-snapshot manifest)
// and optional blobs directory.
func Restore(dbBackupPath, blobsSrcDir, targetDataDir string) error {
	return RestoreWithKey(dbBackupPath, blobsSrcDir, targetDataDir, "", "")
}

// RestoreWithKey restores a plaintext or encrypted (.enc / .age) backup using the provided
// backupKey (for built-in XChaCha20-Poly1305) or ageIdentityFile (for .age archives),
// verifying the per-snapshot manifest checksum before replacing metis.db.
func RestoreWithKey(dbBackupPath, blobsSrcDir, targetDataDir, backupKey, ageIdentityFile string) error {
	if err := os.MkdirAll(targetDataDir, 0700); err != nil {
		return err
	}

	var manifest BackupManifest
	hasManifest := false
	snapManifestPath := SnapshotManifestPath(dbBackupPath)
	// #nosec G304 -- manifest path is derived from the operator-supplied backup file path
	if mb, err := os.ReadFile(snapManifestPath); err == nil {
		if err := json.Unmarshal(mb, &manifest); err == nil && manifest.SHA256 != "" {
			hasManifest = true
		}
	} else {
		legacyManifestPath := filepath.Join(filepath.Dir(dbBackupPath), "manifest.json")
		// #nosec G304 -- legacy manifest path is the directory of the operator-supplied backup path
		if mb, err := os.ReadFile(legacyManifestPath); err == nil {
			var cand BackupManifest
			if err := json.Unmarshal(mb, &cand); err == nil && cand.SHA256 != "" {
				baseName := filepath.Base(dbBackupPath)
				if cand.DBFile == "" || cand.DBFile == baseName || cand.EncryptedFile == baseName {
					manifest = cand
					hasManifest = true
				}
			}
		}
	}

	plainPath := dbBackupPath
	if strings.HasSuffix(dbBackupPath, ".enc") || strings.HasSuffix(dbBackupPath, ".age") {
		if hasManifest && manifest.EncryptedSHA256 != "" {
			encSum, _, err := hashFile(dbBackupPath)
			if err != nil {
				return fmt.Errorf("failed to hash encrypted backup: %w", err)
			}
			if encSum != manifest.EncryptedSHA256 {
				return fmt.Errorf("encrypted backup checksum mismatch: got %s, expected %s", encSum, manifest.EncryptedSHA256)
			}
		}
		tmpFile, err := os.CreateTemp(targetDataDir, ".metis-restore-*.db")
		if err != nil {
			return fmt.Errorf("failed to create temp restore file: %w", err)
		}
		tmpPath := tmpFile.Name()
		_ = tmpFile.Close()
		defer os.Remove(tmpPath)

		if err := DecryptBackupFile(context.Background(), dbBackupPath, tmpPath, backupKey, ageIdentityFile); err != nil {
			return fmt.Errorf("failed to decrypt backup: %w", err)
		}
		plainPath = tmpPath
	}

	if hasManifest {
		actualSum, _, err := hashFile(plainPath)
		if err != nil {
			return fmt.Errorf("failed to hash backup db: %w", err)
		}
		if actualSum != manifest.SHA256 {
			return fmt.Errorf("backup db checksum mismatch: got %s, expected %s", actualSum, manifest.SHA256)
		}
	}

	targetDB := filepath.Join(targetDataDir, "metis.db")
	_ = os.Remove(targetDB)
	_ = os.Remove(targetDB + "-wal")
	_ = os.Remove(targetDB + "-shm")

	if err := copyAndSyncFile(plainPath, targetDB, 0600); err != nil {
		return fmt.Errorf("failed to restore db backup: %w", err)
	}

	if blobsSrcDir != "" {
		info, err := os.Stat(blobsSrcDir)
		if err != nil {
			return fmt.Errorf("failed to stat blobs source dir: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("blobs source %s is not a directory", blobsSrcDir)
		}
		targetBlobsDir := filepath.Join(targetDataDir, "blobs")
		if err := filepath.WalkDir(blobsSrcDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(blobsSrcDir, path)
			if err != nil {
				return err
			}
			dst := filepath.Join(targetBlobsDir, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
				return err
			}
			return copyAndSyncFile(path, dst, 0600)
		}); err != nil {
			return fmt.Errorf("failed to restore blobs: %w", err)
		}
	}

	return nil
}

type DoctorReport struct {
	IntegrityOK  bool             `json:"integrity_ok"`
	ChecksumsOK  bool             `json:"checksums_ok"`
	SchemaOK     bool             `json:"schema_ok"`
	FTS5OK       bool             `json:"fts5_ok"`
	AuditChainOK bool             `json:"audit_chain_ok"`
	TableCounts  map[string]int64 `json:"table_counts"`
	ErrorDetails string           `json:"error_details,omitempty"`
}

// DoctorVerify checks database integrity, migration checksums, search readiness (FTS5 or PostgreSQL tsvector), and the audit hash chain.
func (s *Store) DoctorVerify(ctx context.Context) (DoctorReport, error) {
	report := DoctorReport{
		TableCounts: make(map[string]int64),
	}

	// 1. Integrity / connectivity check
	if s.isPostgres() {
		var okVal int
		if err := s.reader.QueryRowContext(ctx, "SELECT 1;").Scan(&okVal); err != nil || okVal != 1 {
			report.IntegrityOK = false
			report.ErrorDetails += fmt.Sprintf("postgres connectivity check failed: %v; ", err)
		} else {
			report.IntegrityOK = true
		}
	} else {
		var integrityRes string
		if err := s.reader.QueryRowContext(ctx, "PRAGMA integrity_check;").Scan(&integrityRes); err != nil || integrityRes != "ok" {
			report.IntegrityOK = false
			report.ErrorDetails += fmt.Sprintf("integrity_check failed: %v / %s; ", err, integrityRes)
		} else {
			report.IntegrityOK = true
		}
	}

	// 2. Migration checksums & schema count
	if err := s.VerifyMigrationChecksums(ctx); err != nil {
		report.ChecksumsOK = false
		report.SchemaOK = false
		report.ErrorDetails += fmt.Sprintf("migration checksum check failed: %v; ", err)
	} else {
		report.ChecksumsOK = true
		report.SchemaOK = true
	}

	// 3. Full-text search check (SQLite block_fts & page_fts, or PostgreSQL tsvector)
	if s.isPostgres() {
		if err := s.VerifyFTS5(ctx); err != nil {
			report.FTS5OK = false
			report.ErrorDetails += fmt.Sprintf("PostgreSQL tsvector check failed: %v; ", err)
		} else {
			report.FTS5OK = true
		}
	} else {
		var blockFTSCount, pageFTSCount int64
		errBlockFTS := s.reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM block_fts;").Scan(&blockFTSCount)
		errPageFTS := s.reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM page_fts;").Scan(&pageFTSCount)
		if errBlockFTS != nil || errPageFTS != nil {
			report.FTS5OK = false
			report.ErrorDetails += fmt.Sprintf("FTS5 check failed: block_fts=%v page_fts=%v; ", errBlockFTS, errPageFTS)
		} else {
			report.FTS5OK = true
			report.TableCounts["block_fts"] = blockFTSCount
			report.TableCounts["page_fts"] = pageFTSCount
		}
	}

	// 4. Audit chain check
	chainOK, err := s.VerifyAuditChain(ctx)
	report.AuditChainOK = chainOK && err == nil
	if !report.AuditChainOK {
		report.ErrorDetails += fmt.Sprintf("audit chain verification failed: %v; ", err)
	}

	// 5. Static table counts (no dynamic SQL string concatenation)
	countQueries := []struct {
		name  string
		query string
	}{
		{"app_user", "SELECT COUNT(*) FROM app_user;"},
		{"workspace", "SELECT COUNT(*) FROM workspace;"},
		{"membership", "SELECT COUNT(*) FROM membership;"},
		{"page", "SELECT COUNT(*) FROM page;"},
		{"block", "SELECT COUNT(*) FROM block;"},
		{"session", "SELECT COUNT(*) FROM session;"},
		{"audit_event", "SELECT COUNT(*) FROM audit_event;"},
		{"job", "SELECT COUNT(*) FROM job;"},
	}
	for _, cq := range countQueries {
		var cnt int64
		if err := s.reader.QueryRowContext(ctx, cq.query).Scan(&cnt); err == nil {
			report.TableCounts[cq.name] = cnt
		}
	}

	return report, nil
}

func buildBlobManifest(blobsDir string) ([]BlobManifestEntry, error) {
	info, err := os.Stat(blobsDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", blobsDir)
	}

	var entries []BlobManifestEntry
	err = filepath.WalkDir(blobsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		sum, size, err := hashFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(blobsDir, path)
		if err != nil {
			return err
		}
		entries = append(entries, BlobManifestEntry{
			SHA256:    sum,
			SizeBytes: size,
			RelPath:   filepath.ToSlash(rel),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].RelPath < entries[j].RelPath
	})
	return entries, nil
}

func hashAndSyncFile(path string) (string, int64, error) {
	// #nosec G304 -- caller passes a backup artifact path, not request-controlled input
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	if err := f.Sync(); err != nil {
		return "", 0, err
	}
	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), info.Size(), nil
}

func hashFile(path string) (string, int64, error) {
	// #nosec G304 -- caller passes a backup artifact path, not request-controlled input
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), info.Size(), nil
}

func copyAndSyncFile(srcPath, dstPath string, mode os.FileMode) error {
	// #nosec G304 -- backup copy between operator-configured source and destination paths
	srcF, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer srcF.Close()

	// #nosec G304 -- backup copy between operator-configured source and destination paths
	dstF, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer dstF.Close()

	if _, err := io.Copy(dstF, srcF); err != nil {
		return err
	}
	return dstF.Sync()
}
