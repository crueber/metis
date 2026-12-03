package store

import (
	"bytes"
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
	KeyID           string              `json:"key_id,omitempty"`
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
	if err := os.Chmod(backupDBPath, 0600); err != nil {
		return BackupManifest{}, fmt.Errorf("chmod backup snapshot failed: %w", err)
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

// RestoreOptions configures backup decryption and restore verification.
type RestoreOptions struct {
	Decrypt         bool
	BackupKey       string
	AgeIdentityFile string
}

// Restore restores a plaintext or encrypted database backup (verifying its per-snapshot manifest)
// and optional blobs directory.
func Restore(dbBackupPath, blobsSrcDir, targetDataDir string) error {
	return RestoreWithOptions(dbBackupPath, blobsSrcDir, targetDataDir, RestoreOptions{})
}

// RestoreWithKey restores a plaintext or encrypted (.enc / .age) backup using the provided
// backupKey (for built-in XChaCha20-Poly1305) or ageIdentityFile (for .age archives),
// verifying the per-snapshot manifest checksum before replacing metis.db.
func RestoreWithKey(dbBackupPath, blobsSrcDir, targetDataDir, backupKey, ageIdentityFile string) error {
	return RestoreWithOptions(dbBackupPath, blobsSrcDir, targetDataDir, RestoreOptions{
		BackupKey:       backupKey,
		AgeIdentityFile: ageIdentityFile,
	})
}

// RestoreWithOptions verifies the snapshot manifest, optionally decrypts the snapshot
// (honoring opts.Decrypt regardless of filename suffix), verifies DB and every blob SHA-256
// in staging, and atomically swaps files into targetDataDir without clobbering live state on error.
func RestoreWithOptions(dbBackupPath, blobsSrcDir, targetDataDir string, opts RestoreOptions) error {
	if err := os.MkdirAll(targetDataDir, 0700); err != nil {
		return err
	}

	manifest, err := loadAndValidateBackupManifest(dbBackupPath)
	if err != nil {
		return err
	}

	hasEncMagic := fileHasEncryptedMagic(dbBackupPath)
	needsDecrypt := opts.Decrypt ||
		strings.HasSuffix(dbBackupPath, ".enc") ||
		strings.HasSuffix(dbBackupPath, ".age") ||
		manifest.Encrypted ||
		hasEncMagic

	plainPath := dbBackupPath
	if needsDecrypt {
		if manifest.Encrypted && manifest.EncryptedSHA256 == "" {
			return errors.New("corrupt backup manifest: encrypted snapshot missing encrypted_sha256")
		}
		if manifest.EncryptedSHA256 != "" {
			encSum, _, herr := hashFile(dbBackupPath)
			if herr != nil {
				return fmt.Errorf("failed to hash encrypted backup: %w", herr)
			}
			if encSum != manifest.EncryptedSHA256 {
				return fmt.Errorf("encrypted backup checksum mismatch: got %s, expected %s", encSum, manifest.EncryptedSHA256)
			}
		}
		tmpFile, terr := os.CreateTemp(targetDataDir, ".metis-restore-*.db")
		if terr != nil {
			return fmt.Errorf("failed to create temp restore file: %w", terr)
		}
		tmpPath := tmpFile.Name()
		_ = tmpFile.Close()
		defer os.Remove(tmpPath)

		if derr := DecryptBackupFileWithManifest(context.Background(), dbBackupPath, tmpPath, opts.BackupKey, opts.AgeIdentityFile, &manifest); derr != nil {
			return fmt.Errorf("failed to decrypt backup: %w", derr)
		}
		plainPath = tmpPath
	}

	actualSum, actualSize, err := hashFile(plainPath)
	if err != nil {
		return fmt.Errorf("failed to hash backup db: %w", err)
	}
	if actualSum != manifest.SHA256 {
		return fmt.Errorf("backup db checksum mismatch: got %s, expected %s", actualSum, manifest.SHA256)
	}
	if actualSize != manifest.SizeBytes {
		return fmt.Errorf("backup db size mismatch: got %d, expected %d", actualSize, manifest.SizeBytes)
	}

	// Stage verified DB into targetDataDir before touching any live files.
	stagedDBFile, err := os.CreateTemp(targetDataDir, ".metis-db-stage-*")
	if err != nil {
		return fmt.Errorf("failed to create staged db file: %w", err)
	}
	stagedDBPath := stagedDBFile.Name()
	_ = stagedDBFile.Close()
	cleanupStagedDB := true
	defer func() {
		if cleanupStagedDB {
			_ = os.Remove(stagedDBPath)
		}
	}()

	if err := copyAndSyncFile(plainPath, stagedDBPath, 0600); err != nil {
		return fmt.Errorf("failed to stage db backup: %w", err)
	}
	stagedSum, stagedSize, err := hashFile(stagedDBPath)
	if err != nil {
		return fmt.Errorf("failed to verify staged db: %w", err)
	}
	if stagedSum != manifest.SHA256 || stagedSize != manifest.SizeBytes {
		return fmt.Errorf("staged db verification mismatch: got %s (%d), expected %s (%d)", stagedSum, stagedSize, manifest.SHA256, manifest.SizeBytes)
	}

	// Stage and verify every blob against the authenticated manifest before swapping live DB/blobs.
	var stagedBlobsDir string
	cleanupStagedBlobs := false
	defer func() {
		if cleanupStagedBlobs && stagedBlobsDir != "" {
			_ = os.RemoveAll(stagedBlobsDir)
		}
	}()

	if blobsSrcDir != "" {
		info, serr := os.Stat(blobsSrcDir)
		if serr != nil {
			return fmt.Errorf("failed to stat blobs source dir: %w", serr)
		}
		if !info.IsDir() {
			return fmt.Errorf("blobs source %s is not a directory", blobsSrcDir)
		}

		expectedBlobs := make(map[string]BlobManifestEntry, len(manifest.Blobs))
		for _, entry := range manifest.Blobs {
			relSlash := filepath.ToSlash(strings.TrimSpace(entry.RelPath))
			expectedBlobs[relSlash] = entry
		}

		stagedBlobsDir, err = os.MkdirTemp(targetDataDir, ".metis-blobs-stage-*")
		if err != nil {
			return fmt.Errorf("failed to create staged blobs dir: %w", err)
		}
		if err := os.Chmod(stagedBlobsDir, 0700); err != nil {
			return fmt.Errorf("failed to chmod staged blobs dir: %w", err)
		}
		cleanupStagedBlobs = true

		seenBlobs := make(map[string]bool, len(expectedBlobs))
		if err := filepath.WalkDir(blobsSrcDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(blobsSrcDir, path)
			if rerr != nil {
				return rerr
			}
			relSlash := filepath.ToSlash(rel)
			expected, ok := expectedBlobs[relSlash]
			if !ok {
				return fmt.Errorf("unexpected unmanifested blob %q in %s", relSlash, blobsSrcDir)
			}

			dst := filepath.Join(stagedBlobsDir, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
				return err
			}
			if err := copyAndSyncFile(path, dst, 0600); err != nil {
				return err
			}
			gotSum, gotSize, herr := hashFile(dst)
			if herr != nil {
				return herr
			}
			wantSum := strings.ToLower(strings.TrimSpace(expected.SHA256))
			if gotSum != wantSum || gotSize != expected.SizeBytes {
				return fmt.Errorf("blob %q verification failed: got sha256=%s size=%d, expected sha256=%s size=%d",
					relSlash, gotSum, gotSize, wantSum, expected.SizeBytes)
			}
			seenBlobs[relSlash] = true
			return nil
		}); err != nil {
			return fmt.Errorf("failed to stage and verify blobs: %w", err)
		}

		for relSlash, entry := range expectedBlobs {
			if !seenBlobs[relSlash] {
				return fmt.Errorf("missing blob %q (%s) in %s", relSlash, entry.SHA256, blobsSrcDir)
			}
		}
	}

	// All verifications succeeded. Atomically swap staged blobs and DB into targetDataDir.
	if stagedBlobsDir != "" {
		targetBlobsDir := filepath.Join(targetDataDir, "blobs")
		var oldBlobsDir string
		if _, statErr := os.Stat(targetBlobsDir); statErr == nil {
			oldBlobsDir = filepath.Join(targetDataDir, fmt.Sprintf(".metis-blobs-old-%d", time.Now().UTC().UnixNano()))
			if err := os.Rename(targetBlobsDir, oldBlobsDir); err != nil {
				return fmt.Errorf("failed to rotate existing blobs dir: %w", err)
			}
		}
		if err := os.Rename(stagedBlobsDir, targetBlobsDir); err != nil {
			if oldBlobsDir != "" {
				_ = os.Rename(oldBlobsDir, targetBlobsDir)
			}
			return fmt.Errorf("failed to commit staged blobs dir: %w", err)
		}
		cleanupStagedBlobs = false
		if oldBlobsDir != "" {
			_ = os.RemoveAll(oldBlobsDir)
		}
	}

	targetDB := filepath.Join(targetDataDir, "metis.db")
	if err := os.Rename(stagedDBPath, targetDB); err != nil {
		return fmt.Errorf("failed to commit staged db: %w", err)
	}
	cleanupStagedDB = false
	_ = os.Remove(targetDB + "-wal")
	_ = os.Remove(targetDB + "-shm")

	return nil
}

func loadAndValidateBackupManifest(dbBackupPath string) (BackupManifest, error) {
	snapManifestPath := SnapshotManifestPath(dbBackupPath)
	candidates := []string{snapManifestPath}
	if ext := filepath.Ext(dbBackupPath); ext != "" {
		alt := strings.TrimSuffix(dbBackupPath, ext) + ".manifest.json"
		if alt != snapManifestPath {
			candidates = append(candidates, alt)
		}
	}

	var manifest BackupManifest
	loaded := false
	for _, cand := range candidates {
		// #nosec G304 -- manifest path is derived from the operator-supplied backup file path
		mb, err := os.ReadFile(cand)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return BackupManifest{}, fmt.Errorf("failed to read backup manifest %s: %w", cand, err)
		}
		if err := json.Unmarshal(mb, &manifest); err != nil {
			return BackupManifest{}, fmt.Errorf("corrupt backup manifest %s: %w", cand, err)
		}
		loaded = true
		break
	}

	if !loaded {
		legacyManifestPath := filepath.Join(filepath.Dir(dbBackupPath), "manifest.json")
		// #nosec G304 -- legacy manifest path is the directory of the operator-supplied backup path
		mb, err := os.ReadFile(legacyManifestPath)
		if err != nil {
			return BackupManifest{}, fmt.Errorf("backup manifest missing at %s: restore requires a verified snapshot manifest", snapManifestPath)
		}
		var cand BackupManifest
		if err := json.Unmarshal(mb, &cand); err != nil {
			return BackupManifest{}, fmt.Errorf("corrupt backup manifest %s: %w", legacyManifestPath, err)
		}
		baseName := filepath.Base(dbBackupPath)
		if cand.DBFile != "" && cand.DBFile != baseName && cand.EncryptedFile != baseName {
			return BackupManifest{}, fmt.Errorf("backup manifest %s does not match snapshot %s", legacyManifestPath, baseName)
		}
		manifest = cand
	}

	manifest.SHA256 = strings.ToLower(strings.TrimSpace(manifest.SHA256))
	if !isValidSHA256Hex(manifest.SHA256) || manifest.SizeBytes <= 0 {
		return BackupManifest{}, errors.New("corrupt backup manifest: missing or invalid sha256/size_bytes")
	}
	if manifest.EncryptedSHA256 != "" {
		manifest.EncryptedSHA256 = strings.ToLower(strings.TrimSpace(manifest.EncryptedSHA256))
		if !isValidSHA256Hex(manifest.EncryptedSHA256) {
			return BackupManifest{}, errors.New("corrupt backup manifest: invalid encrypted_sha256")
		}
	}
	for _, entry := range manifest.Blobs {
		rel := filepath.ToSlash(strings.TrimSpace(entry.RelPath))
		if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") || filepath.IsAbs(entry.RelPath) {
			return BackupManifest{}, fmt.Errorf("corrupt backup manifest: unsafe blob rel_path %q", entry.RelPath)
		}
		if !isValidSHA256Hex(strings.ToLower(strings.TrimSpace(entry.SHA256))) || entry.SizeBytes < 0 {
			return BackupManifest{}, fmt.Errorf("corrupt backup manifest: invalid blob entry %q", entry.RelPath)
		}
	}
	return manifest, nil
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func fileHasEncryptedMagic(path string) bool {
	// #nosec G304 -- path is operator-supplied backup snapshot
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [32]byte
	n, _ := io.ReadFull(f, hdr[:])
	head := hdr[:n]
	return bytes.HasPrefix(head, []byte(backupEncMagicV2)) ||
		bytes.HasPrefix(head, []byte(backupEncMagicV1)) ||
		bytes.HasPrefix(head, []byte("age-encryption.org/"))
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
