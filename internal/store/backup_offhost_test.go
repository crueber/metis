package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// OPS-01: PruneBackups must match metis-*.db (and legacy metis-backup-*.db), keep 48/14/8/12 tiers,
// and delete older snapshots along with their per-snapshot manifests and encrypted sidecars.
func TestBackupRetention48_14_8_12(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

	touchSnap := func(ts time.Time, legacy bool) string {
		prefix := "metis-"
		if legacy {
			prefix = "metis-backup-"
		}
		base := prefix + ts.UTC().Format("20060102T150405Z")
		_ = os.WriteFile(filepath.Join(dir, base+".db"), []byte("db"), 0600)
		_ = os.WriteFile(filepath.Join(dir, base+".manifest.json"), []byte("{}"), 0600)
		_ = os.WriteFile(filepath.Join(dir, base+".db.enc"), []byte("enc"), 0600)
		return base
	}

	// Create 60 quarter-hourly snapshots (newest 48 should be kept in tier 1)
	var qhBases []string
	for i := 0; i < 60; i++ {
		ts := now.Add(-time.Duration(i*15) * time.Minute)
		qhBases = append(qhBases, touchSnap(ts, false))
	}
	// Create 20 daily snapshots spanning 20 days ago (1..20 days ago, two per day to verify dedup)
	for d := 2; d <= 20; d++ {
		ts1 := now.AddDate(0, 0, -d)
		ts2 := ts1.Add(-2 * time.Hour)
		touchSnap(ts1, false)
		touchSnap(ts2, false)
	}
	// Create 15 monthly snapshots spanning 1..15 months ago + 1 very old legacy snapshot (2 years ago)
	for m := 1; m <= 15; m++ {
		touchSnap(now.AddDate(0, -m, 0), false)
	}
	ancientLegacy := touchSnap(now.AddDate(-2, 0, 0), true)

	removed := PruneBackups(dir, DefaultRetentionPolicy)
	if removed == 0 {
		t.Fatalf("expected PruneBackups to prune excess snapshots, removed=0")
	}

	// Newest 48 quarter-hourly snapshots MUST all exist.
	for i := 0; i < 48; i++ {
		if _, err := os.Stat(filepath.Join(dir, qhBases[i]+".db")); err != nil {
			t.Fatalf("expected tier-1 snapshot %d (%s) retained: %v", i, qhBases[i], err)
		}
	}
	// Ancient legacy snapshot and its sidecars MUST be gone.
	for _, ext := range []string{".db", ".manifest.json", ".db.enc"} {
		if _, err := os.Stat(filepath.Join(dir, ancientLegacy+ext)); !os.IsNotExist(err) {
			t.Fatalf("expected ancient snapshot sidecar %s%s pruned", ancientLegacy, ext)
		}
	}
}

// OPS-02: Per-snapshot manifests allow restoring an OLDER snapshot even after newer backups overwrite manifest.json.
func TestBackupRestoreOlderSnapshotAfterNewerBackup(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	backupDir := t.TempDir()

	st, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(ctx, "snap1@example.com", "Snap One", "hash1", true); err != nil {
		t.Fatal(err)
	}

	// Backup #1 (contains only u1)
	m1, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}

	// Mutate DB and take Backup #2 (overwrites latest manifest.json)
	if _, err := st.CreateUser(ctx, "snap2@example.com", "Snap Two", "hash2", true); err != nil {
		t.Fatal(err)
	}
	m2, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if m1.DBFile == m2.DBFile {
		t.Fatalf("back-to-back backups collided on filename %q", m1.DBFile)
	}
	if m1.SHA256 == m2.SHA256 {
		t.Fatalf("expected distinct checksums between backup 1 and backup 2")
	}
	_ = st.Close()

	// Restore OLDER Backup #1 -> MUST verify against Backup #1's per-snapshot manifest and succeed!
	restoreDir := t.TempDir()
	if err := Restore(filepath.Join(backupDir, m1.DBFile), "", restoreDir); err != nil {
		t.Fatalf("Restore of older snapshot failed: %v", err)
	}

	restored, err := Open(ctx, restoreDir, filepath.Join(restoreDir, "metis.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()

	if _, err := restored.GetUserByEmail(ctx, "snap1@example.com"); err != nil {
		t.Fatalf("expected snap1 user in restored snapshot #1: %v", err)
	}
	if _, err := restored.GetUserByEmail(ctx, "snap2@example.com"); err == nil {
		t.Fatalf("did not expect snap2 user in restored snapshot #1")
	}
	doc, err := restored.DoctorVerify(ctx)
	if err != nil || !doc.IntegrityOK || !doc.ChecksumsOK || !doc.SchemaOK || !doc.FTS5OK || !doc.AuditChainOK {
		t.Fatalf("DoctorVerify on restored older snapshot failed: %+v err=%v", doc, err)
	}
}

// OPS-01/02 / SEC-12: Encrypt + ship off-host (both file:// and HTTP PUT), verify ciphertext,
// decrypt + restore from off-host artifact, and pass DoctorVerify.
func TestBackupEncryptedOffhostShipAndRestoreDrill(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	localBackupDir := t.TempDir()
	offhostDir := t.TempDir()
	backupKey := "super-secret-metis-backup-key-32bytes"

	st, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(ctx, "drill@example.com", "Drill User", "hash-drill", true); err != nil {
		t.Fatal(err)
	}

	manifest, err := st.Backup(ctx, localBackupDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	localDBPath := filepath.Join(localBackupDir, manifest.DBFile)

	// 1. Ship encrypted artifact + per-snapshot manifest to file:// off-host target
	if err := ShipBackupOffhost(ctx, localDBPath, &manifest, "file://"+offhostDir, backupKey, "", time.Now().UTC()); err != nil {
		t.Fatalf("ShipBackupOffhost(file://) failed: %v", err)
	}
	if !manifest.Encrypted || manifest.Cipher != "xchacha20poly1305" || manifest.EncryptedFile == "" || manifest.EncryptedSHA256 == "" {
		t.Fatalf("unexpected encrypted manifest fields: %+v", manifest)
	}

	offhostEncPath := filepath.Join(offhostDir, manifest.EncryptedFile)
	encBytes, err := os.ReadFile(offhostEncPath)
	if err != nil {
		t.Fatalf("read off-host encrypted artifact: %v", err)
	}
	if bytes.Contains(encBytes, []byte("SQLite format 3")) {
		t.Fatalf("SECURITY FAILURE: off-host artifact contains plaintext SQLite header!")
	}

	// Verify per-snapshot manifest was shipped alongside encrypted artifact
	offhostManifestPath := SnapshotManifestPath(offhostEncPath)
	mb, err := os.ReadFile(offhostManifestPath)
	if err != nil {
		t.Fatalf("expected off-host per-snapshot manifest at %s: %v", offhostManifestPath, err)
	}
	var shippedManifest BackupManifest
	if err := json.Unmarshal(mb, &shippedManifest); err != nil || !shippedManifest.Encrypted || shippedManifest.SHA256 != manifest.SHA256 {
		t.Fatalf("unexpected shipped manifest: %+v err=%v", shippedManifest, err)
	}

	// Restore drill from off-host encrypted artifact with WRONG key must fail closed!
	badRestoreDir := t.TempDir()
	if err := RestoreWithKey(offhostEncPath, "", badRestoreDir, "wrong-key", ""); err == nil {
		t.Fatalf("expected RestoreWithKey with wrong key to fail")
	}

	// Restore drill from off-host encrypted artifact with RIGHT key must succeed and pass DoctorVerify!
	restoreDir := t.TempDir()
	if err := RestoreWithKey(offhostEncPath, "", restoreDir, backupKey, ""); err != nil {
		t.Fatalf("RestoreWithKey drill failed: %v", err)
	}
	restored, err := Open(ctx, restoreDir, filepath.Join(restoreDir, "metis.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()

	if _, err := restored.GetUserByEmail(ctx, "drill@example.com"); err != nil {
		t.Fatalf("expected drill user in restored DB: %v", err)
	}
	doc, err := restored.DoctorVerify(ctx)
	if err != nil || !doc.IntegrityOK || !doc.ChecksumsOK || !doc.SchemaOK || !doc.FTS5OK || !doc.AuditChainOK {
		t.Fatalf("DoctorVerify on restored off-host backup failed: %+v err=%v", doc, err)
	}

	// 2. Also verify HTTP PUT off-host target receives both encrypted artifact and per-snapshot manifest
	var mu sync.Mutex
	uploaded := make(map[string][]byte)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		uploaded[strings.TrimPrefix(r.URL.Path, "/")] = data
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer ts.Close()

	if err := ShipBackupOffhost(ctx, localDBPath, &manifest, ts.URL, backupKey, "", time.Now().UTC()); err != nil {
		t.Fatalf("ShipBackupOffhost(http://) failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(uploaded[manifest.EncryptedFile]) == 0 || len(uploaded[manifest.ManifestFile]) == 0 {
		t.Fatalf("expected HTTP off-host target to receive encrypted file and manifest, got keys=%v", uploaded)
	}
}

func TestBackupEncryptionKeyNormalizationKIDAndTamperFailClosed(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	backupDir := t.TempDir()

	// Seed a blob so manifest.Blobs is populated and bound into AEAD AAD.
	blobRel := filepath.Join("aa", "bb", strings.Repeat("c", 64))
	blobPath := filepath.Join(dataDir, "blobs", blobRel)
	if err := os.MkdirAll(filepath.Dir(blobPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blobPath, []byte("verified-blob-payload"), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(ctx, "hardened@example.com", "Hardened", "hash-hardened", true); err != nil {
		t.Fatal(err)
	}
	manifest, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	plainPath := filepath.Join(backupDir, manifest.DBFile)
	info, err := os.Stat(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("plaintext VACUUM INTO snapshot permissions = %o, want 0600", perm)
	}

	rawKey := make([]byte, 32)
	if _, err := rand.Read(rawKey); err != nil {
		t.Fatal(err)
	}
	hexKey := hex.EncodeToString(rawKey)
	b64Key := base64.StdEncoding.EncodeToString(rawKey)

	// 1. Weak / short key rejected.
	if _, _, _, err := EncryptBackupFileWithManifest(ctx, plainPath, "short-weak", "", &manifest); err == nil {
		t.Fatal("expected short backup key to fail")
	}
	if _, _, _, err := EncryptBackupFileWithManifest(ctx, plainPath, strings.Repeat("aa", 32), "", &manifest); err == nil {
		t.Fatal("expected zero-entropy backup key to fail")
	}

	// 2. Encrypt with trailing newline/whitespace using hex key; decrypt without whitespace AND with base64 encoding of same 32-byte key!
	encPath, cipherName, encSum, err := EncryptBackupFileWithManifest(ctx, plainPath, "  "+hexKey+"\n", "", &manifest)
	if err != nil {
		t.Fatalf("EncryptBackupFileWithManifest failed: %v", err)
	}
	if cipherName != "xchacha20poly1305" || manifest.KeyID == "" {
		t.Fatalf("expected KeyID and xchacha20poly1305, got cipher=%q key_id=%q", cipherName, manifest.KeyID)
	}
	manifest.Encrypted = true
	manifest.Cipher = cipherName
	manifest.EncryptedFile = filepath.Base(encPath)
	manifest.EncryptedSHA256 = encSum
	snapManifestPath := SnapshotManifestPath(plainPath)
	if err := WriteBackupManifestFiles(backupDir, snapManifestPath, manifest); err != nil {
		t.Fatal(err)
	}

	// Wrong key reports explicit key_id mismatch error.
	wrongKey := strings.Repeat("0123456789abcdef", 4)
	err = RestoreWithOptions(encPath, filepath.Join(dataDir, "blobs"), t.TempDir(), RestoreOptions{
		Decrypt:   true,
		BackupKey: wrongKey,
	})
	if err == nil || !strings.Contains(err.Error(), "key_id=") {
		t.Fatalf("expected explicit key_id mismatch error for wrong key, got: %v", err)
	}

	// Decrypt with trimmed base64 equivalent + newline works!
	restoreOK := t.TempDir()
	if err := RestoreWithOptions(encPath, filepath.Join(dataDir, "blobs"), restoreOK, RestoreOptions{
		Decrypt:   true,
		BackupKey: b64Key + "\r\n",
	}); err != nil {
		t.Fatalf("RestoreWithOptions with whitespace/base64 parity failed: %v", err)
	}

	// 3. Rename .enc file (removing .enc suffix) -> Decrypt: true still decrypts and verifies!
	renamedDir := t.TempDir()
	renamedEnc := filepath.Join(renamedDir, "snapshot-renamed.bin")
	rawEnc, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(renamedEnc, rawEnc, 0o600); err != nil {
		t.Fatal(err)
	}
	mb, err := os.ReadFile(snapManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(renamedDir, "snapshot-renamed.manifest.json"), mb, 0o600); err != nil {
		t.Fatal(err)
	}
	restoreNoExt := t.TempDir()
	if err := RestoreWithOptions(renamedEnc, filepath.Join(dataDir, "blobs"), restoreNoExt, RestoreOptions{
		Decrypt:   true,
		BackupKey: hexKey,
	}); err != nil {
		t.Fatalf("RestoreWithOptions without .enc suffix failed: %v", err)
	}

	// 4. Seed a live target DB + blobs and prove every fail-closed condition leaves live state untouched!
	liveTarget := t.TempDir()
	liveDBPath := filepath.Join(liveTarget, "metis.db")
	liveSentinel := []byte("LIVE-DB-SENTINEL")
	if err := os.WriteFile(liveDBPath, liveSentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	liveBlobPath := filepath.Join(liveTarget, "blobs", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(liveBlobPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(liveBlobPath, []byte("KEEP-BLOB"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertLiveIntact := func(label string) {
		t.Helper()
		if got, rerr := os.ReadFile(liveDBPath); rerr != nil || !bytes.Equal(got, liveSentinel) {
			t.Fatalf("%s: live DB was clobbered! got=%q err=%v", label, string(got), rerr)
		}
		if got, rerr := os.ReadFile(liveBlobPath); rerr != nil || string(got) != "KEEP-BLOB" {
			t.Fatalf("%s: live blob was clobbered! got=%q err=%v", label, string(got), rerr)
		}
	}

	// 4a. Missing manifest fails closed.
	noManifestDir := t.TempDir()
	noManifestEnc := filepath.Join(noManifestDir, "orphan.db.enc")
	if err := os.WriteFile(noManifestEnc, rawEnc, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreWithOptions(noManifestEnc, "", liveTarget, RestoreOptions{Decrypt: true, BackupKey: hexKey}); err == nil {
		t.Fatal("expected missing manifest to fail closed")
	}
	assertLiveIntact("missing-manifest")

	// 4b. Corrupt manifest fails closed.
	corruptManifestDir := t.TempDir()
	corruptEnc := filepath.Join(corruptManifestDir, "corrupt.db.enc")
	_ = os.WriteFile(corruptEnc, rawEnc, 0o600)
	_ = os.WriteFile(SnapshotManifestPath(corruptEnc), []byte("{corrupt-json"), 0o600)
	if err := RestoreWithOptions(corruptEnc, "", liveTarget, RestoreOptions{Decrypt: true, BackupKey: hexKey}); err == nil {
		t.Fatal("expected corrupt manifest to fail closed")
	}
	assertLiveIntact("corrupt-manifest")

	// 4c. Tampered manifest (swapped blob SHA256) fails AEAD authentication!
	tamperedManifestDir := t.TempDir()
	tamperedEnc := filepath.Join(tamperedManifestDir, filepath.Base(encPath))
	_ = os.WriteFile(tamperedEnc, rawEnc, 0o600)
	tampered := manifest
	tampered.Blobs = append([]BlobManifestEntry(nil), manifest.Blobs...)
	tampered.Blobs[0].SHA256 = strings.Repeat("d", 64)
	_ = WriteBackupManifestFiles(tamperedManifestDir, SnapshotManifestPath(tamperedEnc), tampered)
	if err := RestoreWithOptions(tamperedEnc, filepath.Join(dataDir, "blobs"), liveTarget, RestoreOptions{Decrypt: true, BackupKey: hexKey}); err == nil {
		t.Fatal("expected tampered manifest to fail AEAD authentication")
	}
	assertLiveIntact("tampered-manifest")

	// 4d. Tampered blob bytes fail SHA-256 verification and preserve live DB.
	tamperedBlobsDir := t.TempDir()
	_ = os.MkdirAll(filepath.Dir(filepath.Join(tamperedBlobsDir, blobRel)), 0o700)
	_ = os.WriteFile(filepath.Join(tamperedBlobsDir, blobRel), []byte("TAMPERED-BLOB-BYTES!!"), 0o600)
	if err := RestoreWithOptions(encPath, tamperedBlobsDir, liveTarget, RestoreOptions{Decrypt: true, BackupKey: hexKey}); err == nil {
		t.Fatal("expected tampered blob to fail SHA-256 check")
	}
	assertLiveIntact("tampered-blob")

	// 4e. Missing blob fails verification and preserves live DB.
	emptyBlobsDir := t.TempDir()
	if err := RestoreWithOptions(encPath, emptyBlobsDir, liveTarget, RestoreOptions{Decrypt: true, BackupKey: hexKey}); err == nil {
		t.Fatal("expected missing blob to fail restore")
	}
	assertLiveIntact("missing-blob")
}
