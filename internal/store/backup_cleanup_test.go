package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

func TestPrunePreMigrateBackupsPolicy(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	t.Run("keeps_at_most_one_newest_even_with_zero_regular_backups", func(t *testing.T) {
		dir := t.TempDir()
		old1 := "pre-migrate-20261208T100000Z.db"
		old2 := "pre-migrate-20261209T100000Z.db"
		newest := "pre-migrate-20261210T100000Z.db"
		orphanMF := "pre-migrate-20261201T000000Z.manifest.json"
		for _, name := range []string{old1, old2, newest} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("sqlite"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, strings.TrimSuffix(name, ".db")+".manifest.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, orphanMF), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}

		// PruneBackups must prune pre-migrate files even when there are 0 regular metis-*.db snapshots.
		removed := PruneBackups(dir, DesktopRetentionPolicy)
		if removed != 2 {
			t.Fatalf("expected 2 older pre-migrate files removed, got %d", removed)
		}
		for _, gone := range []string{old1, old2, "pre-migrate-20261208T100000Z.manifest.json", "pre-migrate-20261209T100000Z.manifest.json", orphanMF} {
			if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
				t.Fatalf("expected %s removed, stat err=%v", gone, err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, newest)); err != nil {
			t.Fatalf("expected newest %s kept: %v", newest, err)
		}
	})

	t.Run("fallback_modtime_sorting_for_unparseable_names", func(t *testing.T) {
		dir := t.TempDir()
		older := filepath.Join(dir, "pre-migrate-manual-old.db")
		newer := filepath.Join(dir, "pre-migrate-manual-new.db")
		_ = os.WriteFile(older, []byte("old"), 0600)
		_ = os.WriteFile(newer, []byte("new"), 0600)
		_ = os.Chtimes(older, now.Add(-48*time.Hour), now.Add(-48*time.Hour))
		_ = os.Chtimes(newer, now.Add(-24*time.Hour), now.Add(-24*time.Hour))

		removed := prunePreMigrateBackups(dir, now)
		if removed != 1 {
			t.Fatalf("expected 1 removed, got %d", removed)
		}
		if _, err := os.Stat(older); !os.IsNotExist(err) {
			t.Fatalf("expected modtime-older pre-migrate removed")
		}
		if _, err := os.Stat(newer); err != nil {
			t.Fatalf("expected modtime-newer pre-migrate kept: %v", err)
		}
	})

	t.Run("newest_over_7_days_kept_without_newer_verified_snapshot_and_pruned_with_one", func(t *testing.T) {
		dir := t.TempDir()
		staleTS := now.Add(-8 * 24 * time.Hour)
		stalePre := "pre-migrate-" + staleTS.Format("20060102T150405Z") + ".db"
		staleMF := "pre-migrate-" + staleTS.Format("20060102T150405Z") + ".manifest.json"
		if err := os.WriteFile(filepath.Join(dir, stalePre), []byte("pre"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, staleMF), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}

		// 1. No regular snapshot -> keep stale newest pre-migrate file.
		if removed := prunePreMigrateBackups(dir, now); removed != 0 {
			t.Fatalf("expected 0 removed with no regular snapshot, got %d", removed)
		}

		// 2. Unmanifested / corrupt newer regular snapshot -> still keep stale pre-migrate file.
		corruptSnapTS := now.Add(-2 * time.Hour)
		corruptName := "metis-" + corruptSnapTS.Format("20060102T150405Z") + ".db"
		if err := os.WriteFile(filepath.Join(dir, corruptName), []byte("unverified"), 0600); err != nil {
			t.Fatal(err)
		}
		if removed := prunePreMigrateBackups(dir, now); removed != 0 {
			t.Fatalf("expected 0 removed when regular snapshot is unverified, got %d", removed)
		}
		_ = os.Remove(filepath.Join(dir, corruptName))

		// 3. Verified older regular snapshot (before stalePre) -> still keep stalePre.
		dataDir := t.TempDir()
		st, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{NoLock: true})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		m, err := st.Backup(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		// Ensure regular snapshot is newer than stalePre (2026-12-10 vs 2026-12-02) OR rename cleanly to now-1h.
		newerBase := "metis-" + now.Add(-time.Hour).Format("20060102T150405Z")
		if m.DBFile != newerBase+".db" {
			loaded, err := loadAndValidateBackupManifest(filepath.Join(dir, m.DBFile))
			if err != nil {
				t.Fatal(err)
			}
			_ = os.Rename(filepath.Join(dir, m.DBFile), filepath.Join(dir, newerBase+".db"))
			_ = os.Remove(SnapshotManifestPath(filepath.Join(dir, m.DBFile)))
			loaded.DBFile = newerBase + ".db"
			loaded.ManifestFile = newerBase + ".manifest.json"
			_ = writeSingleSnapshotManifest(filepath.Join(dir, newerBase+".manifest.json"), loaded)
		}

		// 4. Within 7 days -> kept even with newer verified snapshot.
		if removed := prunePreMigrateBackups(dir, staleTS.Add(7*24*time.Hour)); removed != 0 {
			t.Fatalf("expected 0 removed at exact 7d boundary, got %d", removed)
		}

		// 5. Older than 7 days with newer verified metis-*.db -> pruned along with sidecar!
		if removed := prunePreMigrateBackups(dir, now); removed != 1 {
			t.Fatalf("expected stale pre-migrate pruned once >7d with verified newer snapshot, got %d", removed)
		}
		if _, err := os.Stat(filepath.Join(dir, stalePre)); !os.IsNotExist(err) {
			t.Fatalf("expected %s deleted", stalePre)
		}
		if _, err := os.Stat(filepath.Join(dir, staleMF)); !os.IsNotExist(err) {
			t.Fatalf("expected %s deleted", staleMF)
		}
	})
}

func TestBackupExcludesVariantsFromManifestAndRestore(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	backupDir := t.TempDir()

	st, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.EnsureStandaloneOwner(ctx, "var@local.metis", "hash", "Var Owner"); err != nil {
		t.Fatal(err)
	}

	// Seed an original blob and derived variants under blobs/variants/.
	sha := strings.Repeat("a", 64)
	origRel := filepath.Join("aa", "aa", sha)
	origPath := filepath.Join(dataDir, "blobs", origRel)
	if err := os.MkdirAll(filepath.Dir(origPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(origPath, []byte("original-blob-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	thumbVariant := filepath.Join(dataDir, "blobs", "variants", "thumb", "aa", "aa", sha)
	previewVariant := filepath.Join(dataDir, "blobs", "variants", "preview", "aa", "aa", sha)
	for _, vp := range []string{thumbVariant, previewVariant} {
		if err := os.MkdirAll(filepath.Dir(vp), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vp, []byte("derived-variant"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	manifest, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	if len(manifest.Blobs) != 1 || manifest.Blobs[0].RelPath != filepath.ToSlash(origRel) {
		t.Fatalf("expected manifest.Blobs to contain only original blob (no variants/), got %+v", manifest.Blobs)
	}

	// Restore into a target dir that already has stale blobs/variants/ files.
	restoreDir := t.TempDir()
	staleTargetVariant := filepath.Join(restoreDir, "blobs", "variants", "thumb", "bb", "cc", strings.Repeat("b", 64))
	if err := os.MkdirAll(filepath.Dir(staleTargetVariant), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleTargetVariant, []byte("stale-variant"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Restore directly from live dataDir/blobs (which still contains variants/) must NOT fail on unmanifested variants.
	if err := Restore(filepath.Join(backupDir, manifest.DBFile), filepath.Join(dataDir, "blobs"), restoreDir); err != nil {
		t.Fatalf("Restore with variants/ present in blobsSrcDir failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(restoreDir, "blobs", origRel)); err != nil {
		t.Fatalf("expected original blob restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(restoreDir, "blobs", "variants")); !os.IsNotExist(err) {
		t.Fatalf("expected stale blobs/variants removed during restore, stat err=%v", err)
	}

	// DB-only restore (blobsSrcDir == "") must also remove stale target blobs/variants/.
	stale2 := filepath.Join(restoreDir, "blobs", "variants", "preview", "stale")
	if err := os.MkdirAll(filepath.Dir(stale2), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale2, []byte("stale2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Restore(filepath.Join(backupDir, manifest.DBFile), "", restoreDir); err != nil {
		t.Fatalf("DB-only Restore failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(restoreDir, "blobs", "variants")); !os.IsNotExist(err) {
		t.Fatalf("expected stale blobs/variants removed on DB-only restore, stat err=%v", err)
	}
}

func TestShipBackupOffhostRemovesLocalEncAndGzipBeforeEncryptLegacyCompat(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	localBackupDir := t.TempDir()
	offhostDir := t.TempDir()
	backupKey := "super-secret-metis-backup-key-32bytes"

	st, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	owner, ws, err := st.EnsureStandaloneOwner(ctx, "ship@local.metis", "hash", "Ship Owner")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := st.CreatePage(ctx, CreatePageInput{
			WorkspaceID: ws.ID,
			Title:       fmt.Sprintf("Compressible Page %02d %s", i, strings.Repeat("metis-backup-text-", 8)),
			CreatedBy:   owner.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}

	manifest, err := st.Backup(ctx, localBackupDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	localDBPath := filepath.Join(localBackupDir, manifest.DBFile)
	localEncPath := localDBPath + ".enc"

	// 1. Ship to file:// target -> removes local .db.enc, ships gzipped .db.enc off-host.
	if err := ShipBackupOffhost(ctx, localDBPath, &manifest, "file://"+offhostDir, backupKey, "", time.Now().UTC()); err != nil {
		t.Fatalf("ShipBackupOffhost(file://) failed: %v", err)
	}
	if _, err := os.Stat(localEncPath); !os.IsNotExist(err) {
		t.Fatalf("expected local %s removed after ShipBackupOffhost, stat err=%v", localEncPath, err)
	}

	offhostEncPath := filepath.Join(offhostDir, manifest.EncryptedFile)
	encInfo, err := os.Stat(offhostEncPath)
	if err != nil {
		t.Fatalf("expected off-host encrypted file at %s: %v", offhostEncPath, err)
	}
	if encInfo.Size() >= manifest.SizeBytes {
		t.Fatalf("expected gzip-before-encrypt size (%d) < raw DB size (%d)", encInfo.Size(), manifest.SizeBytes)
	}

	// Verify local plaintext DB still restores cleanly even though local manifest has Encrypted=true!
	restoreLocalDir := t.TempDir()
	if err := Restore(localDBPath, "", restoreLocalDir); err != nil {
		t.Fatalf("Restore of local plaintext DB after ShipBackupOffhost failed: %v", err)
	}

	// 2. Ship to failing HTTP target -> local .db.enc must STILL be removed on error!
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	mCopy := manifest
	if err := ShipBackupOffhost(ctx, localDBPath, &mCopy, failSrv.URL, backupKey, "", time.Now().UTC()); err == nil {
		t.Fatal("expected ShipBackupOffhost to failing HTTP server to error")
	}
	if _, err := os.Stat(localEncPath); !os.IsNotExist(err) {
		t.Fatalf("expected local %s removed even after failed ShipBackupOffhost, stat err=%v", localEncPath, err)
	}

	// 3. Verify EncryptBackupFileWithManifest gzip-compresses payload before sealing, and
	// DecryptBackupFile decrypts BOTH gzipped and legacy uncompressed METISENC2/METISENC1 archives.
	plainBytes, err := os.ReadFile(localDBPath)
	if err != nil {
		t.Fatal(err)
	}

	// Verify gzip round-trip via DecryptBackupFile (manifest == nil path as well).
	decOut := filepath.Join(t.TempDir(), "decrypted-gz.db")
	if err := DecryptBackupFile(ctx, offhostEncPath, decOut, backupKey, ""); err != nil {
		t.Fatalf("DecryptBackupFile(gzipped) failed: %v", err)
	}
	decBytes, err := os.ReadFile(decOut)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decBytes, plainBytes) {
		t.Fatalf("decrypted gzipped backup mismatch: got %d bytes, want %d bytes", len(decBytes), len(plainBytes))
	}

	// Construct legacy uncompressed METISENC2 archive and verify DecryptBackupFileWithManifest handles it cleanly.
	key, kid, _, err := deriveBackupAEADKeyWithKID(backupKey)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		t.Fatal(err)
	}
	aad, err := canonicalManifestAAD(manifest)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		t.Fatal(err)
	}
	legacyV2Ciphertext := aead.Seal(nil, nonce, plainBytes, aad)
	var legacyV2Buf bytes.Buffer
	legacyV2Buf.WriteString(backupEncMagicV2)
	legacyV2Buf.Write(kid)
	legacyV2Buf.Write(nonce)
	legacyV2Buf.Write(legacyV2Ciphertext)
	legacyV2Path := filepath.Join(t.TempDir(), manifest.DBFile+".enc")
	if err := os.WriteFile(legacyV2Path, legacyV2Buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyV2Out := filepath.Join(t.TempDir(), "legacy-v2.db")
	if err := DecryptBackupFileWithManifest(ctx, legacyV2Path, legacyV2Out, backupKey, "", &manifest); err != nil {
		t.Fatalf("DecryptBackupFileWithManifest(legacy uncompressed v2) failed: %v", err)
	}
	gotV2, err := os.ReadFile(legacyV2Out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotV2, plainBytes) {
		t.Fatalf("legacy uncompressed v2 decrypted mismatch")
	}

	// Construct legacy uncompressed METISENC1 archive and verify DecryptBackupFile handles it cleanly.
	v1Key, err := deriveBackupAEADKeyV1(backupKey)
	if err != nil {
		t.Fatal(err)
	}
	v1AEAD, err := chacha20poly1305.NewX(v1Key)
	if err != nil {
		t.Fatal(err)
	}
	v1Path := filepath.Join(t.TempDir(), "legacy-v1.db.enc")
	v1Ciphertext := v1AEAD.Seal(nil, nonce, plainBytes, []byte("legacy-v1.db"))
	var v1Buf bytes.Buffer
	v1Buf.WriteString(backupEncMagicV1)
	v1Buf.Write(nonce)
	v1Buf.Write(v1Ciphertext)
	if err := os.WriteFile(v1Path, v1Buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	v1Out := filepath.Join(t.TempDir(), "legacy-v1.db")
	if err := DecryptBackupFile(ctx, v1Path, v1Out, backupKey, ""); err != nil {
		t.Fatalf("DecryptBackupFile(legacy uncompressed v1) failed: %v", err)
	}
	gotV1, err := os.ReadFile(v1Out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotV1, plainBytes) {
		t.Fatalf("legacy uncompressed v1 decrypted mismatch")
	}

	// Also confirm the raw sealed payload inside offhostEncPath actually has gzip magic (0x1f, 0x8b).
	rawOffhost, err := os.ReadFile(offhostEncPath)
	if err != nil {
		t.Fatal(err)
	}
	nonceStart := len(backupEncMagicV2) + backupEncKIDSize
	nonceEnd := nonceStart + chacha20poly1305.NonceSizeX
	sealedPayload, err := aead.Open(nil, rawOffhost[nonceStart:nonceEnd], rawOffhost[nonceEnd:], aad)
	if err != nil {
		t.Fatal(err)
	}
	if len(sealedPayload) < 2 || sealedPayload[0] != 0x1f || sealedPayload[1] != 0x8b {
		t.Fatalf("expected gzip header 0x1f 0x8b inside encrypted payload, got %x", sealedPayload[:min(4, len(sealedPayload))])
	}
	gr, err := gzip.NewReader(bytes.NewReader(sealedPayload))
	if err != nil {
		t.Fatal(err)
	}
	_ = gr.Close()
	_ = json.Valid([]byte("{}"))
}
