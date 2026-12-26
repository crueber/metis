package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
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
	DBFile             string              `json:"db_file"`
	ManifestFile       string              `json:"manifest_file,omitempty"`
	Timestamp          time.Time           `json:"timestamp"`
	SHA256             string              `json:"sha256"`
	SizeBytes          int64               `json:"size_bytes"`
	ContentFingerprint string              `json:"content_fingerprint,omitempty"`
	DeltaFile          string              `json:"delta_file,omitempty"`
	DeltaSHA256        string              `json:"delta_sha256,omitempty"`
	DeltaSizeBytes     int64               `json:"delta_size_bytes,omitempty"`
	DeltaBaseFile      string              `json:"delta_base_file,omitempty"`
	DeltaBaseSHA256    string              `json:"delta_base_sha256,omitempty"`
	Blobs              []BlobManifestEntry `json:"blobs,omitempty"`
	Encrypted          bool                `json:"encrypted,omitempty"`
	Cipher             string              `json:"cipher,omitempty"`
	KeyID              string              `json:"key_id,omitempty"`
	EncryptedFile      string              `json:"encrypted_file,omitempty"`
	EncryptedSHA256    string              `json:"encrypted_sha256,omitempty"`
	OffhostTarget      string              `json:"offhost_target,omitempty"`
}

// SnapshotManifestPath returns the per-snapshot manifest filename for a given backup DB,
// reverse delta (.rdelta.gz), or encrypted archive path.
func SnapshotManifestPath(backupPath string) string {
	dir := filepath.Dir(backupPath)
	base := filepath.Base(backupPath)
	for _, ext := range []string{".age", ".enc", ".rdelta.gz", ".rdelta", ".gz", ".db"} {
		base = strings.TrimSuffix(base, ext)
	}
	return filepath.Join(dir, base+".manifest.json")
}

// ErrBackupUnsupportedOnPostgres is returned when SQLite VACUUM INTO backup is invoked against a PostgreSQL store.
var ErrBackupUnsupportedOnPostgres = errors.New("sqlite VACUUM INTO backup is not supported on postgresql; use pg_dump or WAL archiving")

// ContentFingerprint computes a deterministic SHA-256 summary across user/content/ACL tables
// (excluding transient jobs, sessions, notifications, idempotency keys, leases, and audit logs)
// so scheduled backups can skip creating duplicate snapshots when user data is unchanged.
func (s *Store) ContentFingerprint(ctx context.Context) (string, error) {
	if s == nil || s.writer == nil {
		return "", errors.New("store is not open")
	}
	// Query static table summaries (no dynamic SQL concatenation). Works on both SQLite and PostgreSQL.
	queries := []struct {
		name string
		sql  string
	}{
		{"workspace", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(MAX(deleted_at) AS TEXT), ''), COALESCE(CAST(SUM(tree_version + acl_epoch) AS TEXT), '0') FROM workspace;"},
		{"page", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(MAX(deleted_at) AS TEXT), ''), COALESCE(CAST(MAX(archived_at) AS TEXT), '') FROM page;"},
		{"page_template", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(MAX(created_at) AS TEXT), ''), '' FROM page_template;"},
		{"block", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(MAX(deleted_at) AS TEXT), ''), '' FROM block;"},
		{"block_revision", "SELECT COUNT(*), COALESCE(CAST(MAX(created_at) AS TEXT), ''), '', '' FROM block_revision;"},
		{"collection", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(MAX(deleted_at) AS TEXT), ''), '' FROM collection;"},
		{"property", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(MAX(deleted_at) AS TEXT), ''), '' FROM property;"},
		{"view", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(MAX(deleted_at) AS TEXT), ''), '' FROM view;"},
		{"view_config", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(SUM(version) AS TEXT), '0'), '' FROM view_config;"},
		{"row_values", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(SUM(version) AS TEXT), '0'), '' FROM row_values;"},
		{"row_relation", "SELECT COUNT(*), COALESCE(CAST(MAX(created_at) AS TEXT), ''), '', '' FROM row_relation;"},
		{"collection_template", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(MAX(deleted_at) AS TEXT), ''), '' FROM collection_template;"},
		{"thread", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), COALESCE(CAST(MAX(deleted_at) AS TEXT), ''), '' FROM thread;"},
		{"comment", "SELECT COUNT(*), COALESCE(CAST(MAX(created_at) AS TEXT), ''), COALESCE(CAST(MAX(edited_at) AS TEXT), ''), COALESCE(CAST(MAX(deleted_at) AS TEXT), '') FROM comment;"},
		{"comment_reaction", "SELECT COUNT(*), COALESCE(CAST(MAX(created_at) AS TEXT), ''), '', '' FROM comment_reaction;"},
		{"page_meta_revision", "SELECT COUNT(*), COALESCE(CAST(MAX(created_at) AS TEXT), ''), '', '' FROM page_meta_revision;"},
		{"file", "SELECT COUNT(*), COALESCE(CAST(MAX(created_at) AS TEXT), ''), COALESCE(CAST(MAX(deleted_at) AS TEXT), ''), COALESCE(CAST(SUM(CASE WHEN status = 'ready' THEN 1 ELSE 0 END) AS TEXT), '0') FROM file;"},
		{"share_link", "SELECT COUNT(*), COALESCE(CAST(MAX(created_at) AS TEXT), ''), COALESCE(CAST(MAX(revoked_at) AS TEXT), ''), '' FROM share_link;"},
		{"page_acl", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), '', '' FROM page_acl;"},
		{"remote_connection", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), '', '' FROM remote_connection;"},
		{"remote_outbox", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), '', '' FROM remote_outbox;"},
		{"app_user", "SELECT COUNT(*), COALESCE(CAST(MAX(created_at) AS TEXT), ''), COALESCE(CAST(MAX(deactivated_at) AS TEXT), ''), COALESCE(CAST(SUM(session_version) AS TEXT), '0') FROM app_user;"},
		{"membership", "SELECT COUNT(*), COALESCE(CAST(MAX(updated_at) AS TEXT), ''), '', '' FROM membership;"},
	}

	h := sha256.New()
	for _, q := range queries {
		var cnt int64
		var v1, v2, v3 string
		if err := s.writer.QueryRowContext(ctx, q.sql).Scan(&cnt, &v1, &v2, &v3); err != nil {
			return "", fmt.Errorf("content fingerprint query %s: %w", q.name, err)
		}
		_, _ = fmt.Fprintf(h, "%s:%d:%s:%s:%s\n", q.name, cnt, v1, v2, v3)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// BackupOptions configures optional behavior for Store.BackupWithOptions.
type BackupOptions struct {
	IncludeBlobs bool
}

// Backup writes a consistent VACUUM INTO SQLite snapshot, verifies PRAGMA quick_check,
// fsyncs and hashes it, records the content-addressed blob manifest and content fingerprint,
// writes both a per-snapshot manifest (<snapshot>.manifest.json) and latest manifest.json,
// and compacts prior local full .db snapshots into shift-immune reverse deltas (.rdelta.gz).
func (s *Store) Backup(ctx context.Context, destDir string) (BackupManifest, error) {
	return s.BackupWithOptions(ctx, destDir, BackupOptions{})
}

// BackupWithOptions performs Backup and optionally copies referenced blobs into <destDir>/blobs.
func (s *Store) BackupWithOptions(ctx context.Context, destDir string, opts BackupOptions) (BackupManifest, error) {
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
		if !backupSnapshotArtifactExists(destDir, dbFile) {
			break
		}
		dbFile = fmt.Sprintf("metis-%s-%03d.db", tsBase, seq)
		backupDBPath = filepath.Join(destDir, dbFile)
	}

	if _, err := s.writer.ExecContext(ctx, "VACUUM INTO ?;", backupDBPath); err != nil {
		return BackupManifest{}, fmt.Errorf("VACUUM INTO failed: %w", err)
	}
	if err := os.Chmod(backupDBPath, 0600); err != nil {
		_ = os.Remove(backupDBPath)
		return BackupManifest{}, fmt.Errorf("chmod backup snapshot failed: %w", err)
	}

	if err := verifySQLiteSnapshotIntegrity(ctx, backupDBPath); err != nil {
		_ = os.Remove(backupDBPath)
		return BackupManifest{}, err
	}

	fp, err := s.ContentFingerprint(ctx)
	if err != nil {
		_ = os.Remove(backupDBPath)
		return BackupManifest{}, fmt.Errorf("failed to compute content fingerprint: %w", err)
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
		DBFile:             dbFile,
		ManifestFile:       filepath.Base(snapManifestPath),
		Timestamp:          now,
		SHA256:             sum,
		SizeBytes:          sizeBytes,
		ContentFingerprint: fp,
		Blobs:              blobs,
	}

	if err := writeBackupManifestFiles(destDir, snapManifestPath, manifest); err != nil {
		return BackupManifest{}, err
	}

	if opts.IncludeBlobs {
		if err := copyBackupBlobs(filepath.Join(s.dataDir, "blobs"), filepath.Join(destDir, "blobs"), blobs); err != nil {
			return BackupManifest{}, fmt.Errorf("failed to copy backup blobs: %w", err)
		}
	}

	compactPriorSnapshots(destDir, dbFile, sum)

	return manifest, nil
}

func copyBackupBlobs(srcBlobsDir, dstBlobsDir string, entries []BlobManifestEntry) error {
	if err := os.MkdirAll(dstBlobsDir, 0700); err != nil {
		return err
	}
	for _, entry := range entries {
		relOS := filepath.FromSlash(strings.TrimSpace(entry.RelPath))
		if relOS == "" || filepath.IsAbs(relOS) || strings.Contains(relOS, "..") {
			return fmt.Errorf("unsafe blob rel_path %q", entry.RelPath)
		}
		src := filepath.Join(srcBlobsDir, relOS)
		dst := filepath.Join(dstBlobsDir, relOS)
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return err
		}
		if err := copyAndSyncFile(src, dst, 0600); err != nil {
			return err
		}
	}
	return nil
}

func backupSnapshotArtifactExists(destDir, dbFile string) bool {
	base := strings.TrimSuffix(dbFile, ".db")
	for _, candidate := range []string{
		dbFile,
		base + ".manifest.json",
		base + ".rdelta.gz",
		dbFile + ".enc",
		dbFile + ".age",
	} {
		if _, err := os.Stat(filepath.Join(destDir, candidate)); !os.IsNotExist(err) {
			return true
		}
	}
	return false
}

func verifySQLiteSnapshotIntegrity(ctx context.Context, dbPath string) error {
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(5000)", filepath.ToSlash(dbPath))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("open backup snapshot for integrity check: %w", err)
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, "PRAGMA quick_check;")
	if err != nil {
		return fmt.Errorf("backup quick_check failed: %w", err)
	}
	defer rows.Close()

	var results []string
	for rows.Next() {
		var res string
		if err := rows.Scan(&res); err != nil {
			return fmt.Errorf("scan backup quick_check result: %w", err)
		}
		results = append(results, res)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate backup quick_check results: %w", err)
	}
	if len(results) != 1 || results[0] != "ok" {
		return fmt.Errorf("backup quick_check integrity check failed: %v", results)
	}
	return nil
}

func compactPriorSnapshots(destDir, newestDBFile, newestSHA string) {
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return
	}

	type priorDB struct {
		name string
		base string
		ts   time.Time
	}
	var priors []priorDB
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".db") || name == newestDBFile || strings.HasPrefix(name, "pre-migrate-") {
			continue
		}
		base, ts, ok := parseBackupBaseAndTime(name)
		if !ok {
			continue
		}
		priors = append(priors, priorDB{name: name, base: base, ts: ts})
	}
	if len(priors) == 0 {
		return
	}

	// Sort newest first so prior[0] diffs against newestDBFile and older snapshots link forward.
	sort.Slice(priors, func(i, j int) bool {
		if !priors[i].ts.Equal(priors[j].ts) {
			return priors[i].ts.After(priors[j].ts)
		}
		return priors[i].base > priors[j].base
	})

	type baseRef struct {
		dbFile string
		sha256 string
		path   string
	}
	curBase := baseRef{
		dbFile: newestDBFile,
		sha256: newestSHA,
		path:   filepath.Join(destDir, newestDBFile),
	}

	var toRemove []string
	for _, p := range priors {
		oldDBPath := filepath.Join(destDir, p.name)
		oldManifestPath := SnapshotManifestPath(oldDBPath)
		oldManifest, err := loadAndValidateBackupManifest(oldDBPath)
		if err != nil {
			// Never destroy an unmanifested or invalid snapshot file.
			continue
		}
		actualOldSum, actualOldSize, err := hashFile(oldDBPath)
		if err != nil || actualOldSum != oldManifest.SHA256 || actualOldSize != oldManifest.SizeBytes {
			continue
		}

		deltaName := p.base + ".rdelta.gz"
		deltaPath := filepath.Join(destDir, deltaName)
		deltaSHA, deltaSize, err := CreateReverseDelta(curBase.path, oldDBPath, deltaPath)
		if err != nil {
			_ = os.Remove(deltaPath)
			continue
		}

		// Verify the generated reverse delta reconstructs oldDBPath bit-for-bit before deleting oldDBPath.
		verifyFile, verr := os.CreateTemp(destDir, ".metis-verify-*.db")
		if verr != nil {
			_ = os.Remove(deltaPath)
			continue
		}
		verifyPath := verifyFile.Name()
		_ = verifyFile.Close()

		applyErr := ApplyReverseDelta(curBase.path, deltaPath, verifyPath)
		var verifySum string
		var verifySize int64
		if applyErr == nil {
			verifySum, verifySize, applyErr = hashFile(verifyPath)
		}
		_ = os.Remove(verifyPath)
		if applyErr != nil || verifySum != oldManifest.SHA256 || verifySize != oldManifest.SizeBytes {
			_ = os.Remove(deltaPath)
			continue
		}

		oldManifest.DeltaFile = deltaName
		oldManifest.DeltaSHA256 = deltaSHA
		oldManifest.DeltaSizeBytes = deltaSize
		oldManifest.DeltaBaseFile = curBase.dbFile
		oldManifest.DeltaBaseSHA256 = curBase.sha256
		if err := writeSingleSnapshotManifest(oldManifestPath, oldManifest); err != nil {
			_ = os.Remove(deltaPath)
			continue
		}

		toRemove = append(toRemove, oldDBPath)
		// Chain the next older snapshot onto this oldDBPath (still on disk until after the loop).
		curBase = baseRef{
			dbFile: p.name,
			sha256: oldManifest.SHA256,
			path:   oldDBPath,
		}
	}

	for _, p := range toRemove {
		_ = os.Remove(p)
	}
}

func writeSingleSnapshotManifest(snapManifestPath string, manifest BackupManifest) error {
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(snapManifestPath), ".metis-manifest-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp manifest: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if tmpFile != nil {
			_ = tmpFile.Close()
		}
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(manifestBytes); err != nil {
		return fmt.Errorf("write snapshot manifest: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("sync snapshot manifest: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		tmpFile = nil
		return fmt.Errorf("close snapshot manifest: %w", err)
	}
	tmpFile = nil

	if err := os.Chmod(tmpPath, 0600); err != nil {
		return fmt.Errorf("chmod snapshot manifest: %w", err)
	}
	if err := os.Rename(tmpPath, snapManifestPath); err != nil {
		return fmt.Errorf("commit snapshot manifest: %w", err)
	}
	cleanup = false
	return nil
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

	_, statErr := os.Stat(dbBackupPath)
	isReverseDelta := strings.HasSuffix(dbBackupPath, ".rdelta.gz") ||
		(os.IsNotExist(statErr) && manifest.DeltaFile != "")

	plainPath := dbBackupPath
	if isReverseDelta {
		tmpFile, terr := os.CreateTemp(targetDataDir, ".metis-restore-delta-*.db")
		if terr != nil {
			return fmt.Errorf("failed to create temp restore file: %w", terr)
		}
		tmpPath := tmpFile.Name()
		_ = tmpFile.Close()
		defer os.Remove(tmpPath)

		if rerr := ReconstructSnapshot(filepath.Dir(dbBackupPath), manifest, tmpPath); rerr != nil {
			return fmt.Errorf("failed to reconstruct reverse delta backup: %w", rerr)
		}
		plainPath = tmpPath
	} else {
		hasEncMagic := fileHasEncryptedMagic(dbBackupPath)
		isPlainSQLite := fileHasSQLiteMagic(dbBackupPath)
		needsDecrypt := opts.Decrypt ||
			strings.HasSuffix(dbBackupPath, ".enc") ||
			strings.HasSuffix(dbBackupPath, ".age") ||
			(manifest.Encrypted && !isPlainSQLite) ||
			hasEncMagic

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
		if err := os.Chmod(stagedBlobsDir, 0700); err != nil { // #nosec G302 -- 0700 directory; no group/other access
			return fmt.Errorf("failed to chmod staged blobs dir: %w", err)
		}
		cleanupStagedBlobs = true

		variantsSrcDir := filepath.Clean(filepath.Join(blobsSrcDir, "variants"))
		seenBlobs := make(map[string]bool, len(expectedBlobs))
		if err := filepath.WalkDir(blobsSrcDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if filepath.Clean(path) == variantsSrcDir {
					return filepath.SkipDir
				}
				return nil
			}
			rel, rerr := filepath.Rel(blobsSrcDir, path)
			if rerr != nil {
				return rerr
			}
			relSlash := filepath.ToSlash(rel)
			if strings.HasPrefix(relSlash, "variants/") {
				return nil
			}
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
	_ = os.RemoveAll(filepath.Join(targetDataDir, "blobs", "variants"))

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
	if manifest.DeltaSHA256 != "" {
		manifest.DeltaSHA256 = strings.ToLower(strings.TrimSpace(manifest.DeltaSHA256))
		if !isValidSHA256Hex(manifest.DeltaSHA256) {
			return BackupManifest{}, errors.New("corrupt backup manifest: invalid delta_sha256")
		}
	}
	if manifest.DeltaBaseSHA256 != "" {
		manifest.DeltaBaseSHA256 = strings.ToLower(strings.TrimSpace(manifest.DeltaBaseSHA256))
		if !isValidSHA256Hex(manifest.DeltaBaseSHA256) {
			return BackupManifest{}, errors.New("corrupt backup manifest: invalid delta_base_sha256")
		}
	}
	if manifest.DeltaFile != "" && !isSafeSnapshotFilename(manifest.DeltaFile) {
		return BackupManifest{}, fmt.Errorf("corrupt backup manifest: unsafe delta_file %q", manifest.DeltaFile)
	}
	if manifest.DeltaBaseFile != "" && !isSafeSnapshotFilename(manifest.DeltaBaseFile) {
		return BackupManifest{}, fmt.Errorf("corrupt backup manifest: unsafe delta_base_file %q", manifest.DeltaBaseFile)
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

func fileHasSQLiteMagic(path string) bool {
	// #nosec G304 -- path is operator-supplied backup snapshot
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [16]byte
	n, _ := io.ReadFull(f, hdr[:])
	return bytes.HasPrefix(hdr[:n], []byte("SQLite format 3\x00"))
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
		{"comment_reaction", "SELECT COUNT(*) FROM comment_reaction;"},
		{"page_meta_revision", "SELECT COUNT(*) FROM page_meta_revision;"},
		{"remote_outbox", "SELECT COUNT(*) FROM remote_outbox;"},
		{"page_template", "SELECT COUNT(*) FROM page_template;"},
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

	variantsDir := filepath.Clean(filepath.Join(blobsDir, "variants"))
	var entries []BlobManifestEntry
	err = filepath.WalkDir(blobsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if filepath.Clean(path) == variantsDir {
				return filepath.SkipDir
			}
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
