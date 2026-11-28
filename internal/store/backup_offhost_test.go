package store

import (
	"bytes"
	"context"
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

	removed := PruneBackups(dir, now, DefaultRetentionPolicy)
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
