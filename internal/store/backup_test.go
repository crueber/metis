package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOnlineBackupWithIncludeBlobsAndLockHeld(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	// Live store holds the data directory file lock.
	live, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{})
	if err != nil {
		t.Fatalf("open live store: %v", err)
	}
	defer live.Close()

	u, err := live.UpsertOIDCUser(ctx, UpsertOIDCUserInput{
		Issuer:        "https://idp.example.com",
		Subject:       "sub-backup-1",
		Email:         "backup-user@example.com",
		EmailVerified: true,
		DisplayName:   "Backup User",
		Tier:          "metis_user",
	})
	if err != nil {
		t.Fatalf("UpsertOIDCUser: %v", err)
	}
	ws, err := live.CreateWorkspace(ctx, "backup-ws", "Backup WS", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	blobRel := filepath.Join("ab", "online-blob.bin")
	blobFull := filepath.Join(dataDir, "blobs", blobRel)
	if err := os.MkdirAll(filepath.Dir(blobFull), 0o700); err != nil {
		t.Fatal(err)
	}
	const blobData = "online-backup-blob-payload"
	if err := os.WriteFile(blobFull, []byte(blobData), 0o600); err != nil {
		t.Fatal(err)
	}

	// Open an online backup reader/handle with NoLock + NoMigrate while live holds metis.lock.
	reader, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{NoLock: true, NoMigrate: true})
	if err != nil {
		t.Fatalf("open online backup store while locked: %v", err)
	}
	defer reader.Close()

	// 1. Default BackupWithOptions (IncludeBlobs: false) backs up DB online without copying blobs.
	destDBOnly := filepath.Join(t.TempDir(), "db-only")
	mDBOnly, err := reader.BackupWithOptions(ctx, destDBOnly, BackupOptions{IncludeBlobs: false})
	if err != nil {
		t.Fatalf("BackupWithOptions(IncludeBlobs=false): %v", err)
	}
	if len(mDBOnly.Blobs) != 1 {
		t.Fatalf("expected manifest.Blobs inventory of 1 blob, got %d", len(mDBOnly.Blobs))
	}
	if _, err := os.Stat(filepath.Join(destDBOnly, "blobs")); !os.IsNotExist(err) {
		t.Fatalf("expected no blobs dir copied in db-only backup, stat err=%v", err)
	}

	// 2. IncludeBlobs: true copies all non-variant blobs into dest/blobs and records manifest.Blobs.
	destWithBlobs := filepath.Join(t.TempDir(), "with-blobs")
	mFull, err := reader.BackupWithOptions(ctx, destWithBlobs, BackupOptions{IncludeBlobs: true})
	if err != nil {
		t.Fatalf("BackupWithOptions(IncludeBlobs=true): %v", err)
	}
	if len(mFull.Blobs) != 1 || filepath.ToSlash(mFull.Blobs[0].RelPath) != "ab/online-blob.bin" {
		t.Fatalf("expected 1 blob entry ab/online-blob.bin, got %+v", mFull.Blobs)
	}
	copied, err := os.ReadFile(filepath.Join(destWithBlobs, "blobs", "ab", "online-blob.bin"))
	if err != nil || string(copied) != blobData {
		t.Fatalf("copied blob mismatch: %q err=%v", string(copied), err)
	}

	// 3. Restore from the online backup + copied blobs into a fresh directory.
	restoreDir := filepath.Join(t.TempDir(), "restored")
	if err := RestoreWithOptions(filepath.Join(destWithBlobs, mFull.DBFile), filepath.Join(destWithBlobs, "blobs"), restoreDir, RestoreOptions{}); err != nil {
		t.Fatalf("RestoreWithOptions: %v", err)
	}
	restoredBlob, err := os.ReadFile(filepath.Join(restoreDir, "blobs", "ab", "online-blob.bin"))
	if err != nil || string(restoredBlob) != blobData {
		t.Fatalf("restored blob mismatch: %q err=%v", string(restoredBlob), err)
	}
	restoredStore, err := Open(ctx, restoreDir, filepath.Join(restoreDir, "metis.db"), Options{NoMigrate: true})
	if err != nil {
		t.Fatalf("open restored store: %v", err)
	}
	defer restoredStore.Close()
	if gotWS, err := restoredStore.GetWorkspaceByID(ctx, ws.ID); err != nil || gotWS.Slug != ws.Slug {
		t.Fatalf("restored workspace missing: %+v err=%v", gotWS, err)
	}
}
