package jobs

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/store"
)

func TestMaintenanceHandlersAndScheduler(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Unix(1700000000, 0).UTC()
	current := now
	clock := func() time.Time { return current }

	bs, err := blob.NewStore(tmpDir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	blobSvc := blob.NewService(st, bs, clock)

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "$argon2id$SECRET_PW_HASH", "Owner")
	if err != nil {
		t.Fatal(err)
	}

	// Upload a real blob and attach to a live page
	livePage, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Export Guide",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	blockID := ids.New()
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID:          blockID,
			WorkspaceID: ws.ID,
			PageID:      livePage.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"Backup and restore guide"}]}`,
			PlainText:   "Backup and restore guide",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	uploaded, err := blobSvc.Upload(ctx, blob.UploadInput{
		WorkspaceID:  ws.ID,
		PageID:       &livePage.ID,
		BlockID:      &blockID,
		UploaderID:   owner.ID,
		Filename:     "guide.txt",
		DeclaredMIME: "text/plain",
		Body:         strings.NewReader("attachment bytes"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Orphaned blob older than 30d to verify gc_blobs
	orphan, err := blobSvc.Upload(ctx, blob.UploadInput{
		WorkspaceID:  ws.ID,
		PageID:       &livePage.ID,
		UploaderID:   owner.ID,
		Filename:     "orphan.txt",
		DeclaredMIME: "text/plain",
		Body:         strings.NewReader("orphan bytes"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SoftDeleteFile(ctx, ws.ID, orphan.ID, now.Add(-35*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	pool := NewPool(st, mailer.NewNoopMailer(), Options{
		BackupDir: filepath.Join(tmpDir, "backups"),
		ExportDir: filepath.Join(tmpDir, "exports"),
		Blobs:     blobSvc,
		Clock:     clock,
	})

	// Enqueue due maintenance jobs (scheduler deduplicates)
	kinds, err := pool.EnqueueDueMaintenance(ctx, current)
	if err != nil {
		t.Fatal(err)
	}
	if len(kinds) != len(defaultMaintenanceSchedule) {
		t.Fatalf("expected %d due maintenance jobs, got %d (%v)", len(defaultMaintenanceSchedule), len(kinds), kinds)
	}
	// Immediate second tick should enqueue 0
	kinds2, err := pool.EnqueueDueMaintenance(ctx, current)
	if err != nil || len(kinds2) != 0 {
		t.Fatalf("expected 0 jobs on duplicate tick, got %v err=%v", kinds2, err)
	}

	// Also enqueue reindex_search and export_workspace
	if _, err := st.EnqueueJob(ctx, &ws.ID, KindReindexSearch, `{}`, current, 5); err != nil {
		t.Fatal(err)
	}
	exportZipPath := filepath.Join(tmpDir, "exports", "ws.zip")
	expPayload, _ := json.Marshal(ExportWorkspacePayload{
		WorkspaceID: ws.ID,
		DestPath:    exportZipPath,
	})
	if _, err := st.EnqueueJob(ctx, &ws.ID, KindExportWorkspace, string(expPayload), current, 5); err != nil {
		t.Fatal(err)
	}

	// Drain all queued jobs via RunOnce
	for {
		claimed, err := pool.RunOnce(ctx, "maint-worker")
		if err != nil {
			t.Fatalf("RunOnce error: %v", err)
		}
		if !claimed {
			break
		}
	}

	// Verify orphan blob deleted and live blob retained
	if _, _, err := bs.Open(orphan.SHA256); err == nil {
		t.Error("expected 35d orphan blob to be deleted by gc_blobs job")
	}
	if f, _, err := bs.Open(uploaded.SHA256); err != nil {
		t.Errorf("expected referenced blob to remain on disk: %v", err)
	} else {
		_ = f.Close()
	}

	// Verify export ZIP contents and absence of secrets
	zr, err := zip.OpenReader(exportZipPath)
	if err != nil {
		t.Fatalf("open export zip: %v", err)
	}
	defer zr.Close()

	var hasWorkspaceJSON, hasMarkdown, hasBlob bool
	for _, zf := range zr.File {
		switch {
		case zf.Name == "workspace.json":
			hasWorkspaceJSON = true
			rc, err := zf.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			if bytes.Contains(b, []byte("SECRET_PW_HASH")) {
				t.Error("export workspace.json leaked password hash")
			}
		case strings.HasPrefix(zf.Name, "pages/") && strings.HasSuffix(zf.Name, ".md"):
			hasMarkdown = true
		case zf.Name == "blobs/"+uploaded.SHA256:
			hasBlob = true
			if zf.Method != zip.Store {
				t.Errorf("expected blob %s to use zip.Store, got method %d", zf.Name, zf.Method)
			}
		}
	}
	if !hasWorkspaceJSON || !hasMarkdown || !hasBlob {
		t.Errorf("export zip missing entries: json=%t md=%t blob=%t", hasWorkspaceJSON, hasMarkdown, hasBlob)
	}
}

func TestBuildWorkspaceExportZipWithOptionsAndPayload(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Unix(1700000000, 0).UTC()
	clock := func() time.Time { return now }

	bs, err := blob.NewStore(tmpDir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	blobSvc := blob.NewService(st, bs, clock)

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "$argon2id$SECRET", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Media Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	smallFile, err := blobSvc.Upload(ctx, blob.UploadInput{
		WorkspaceID:  ws.ID,
		PageID:       &page.ID,
		UploaderID:   owner.ID,
		Filename:     "small.txt",
		DeclaredMIME: "text/plain",
		Body:         strings.NewReader("tiny"),
	})
	if err != nil {
		t.Fatal(err)
	}
	largeContent := strings.Repeat("A", 512)
	largeFile, err := blobSvc.Upload(ctx, blob.UploadInput{
		WorkspaceID:  ws.ID,
		PageID:       &page.ID,
		UploaderID:   owner.ID,
		Filename:     "large.txt",
		DeclaredMIME: "text/plain",
		Body:         strings.NewReader(largeContent),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. ExcludeBlobs: true -> zero blobs/* entries, valid media-manifest.json present
	excludeZipPath := filepath.Join(tmpDir, "exports", "exclude-blobs.zip")
	if _, err := BuildWorkspaceExportZipWithOptions(ctx, st, blobSvc, ws.ID, excludeZipPath, ExportOptions{
		ExcludeBlobs: true,
	}); err != nil {
		t.Fatalf("BuildWorkspaceExportZipWithOptions(ExcludeBlobs): %v", err)
	}

	zrEx, err := zip.OpenReader(excludeZipPath)
	if err != nil {
		t.Fatalf("open exclude-blobs zip: %v", err)
	}
	defer zrEx.Close()

	var manifestBytes []byte
	for _, zf := range zrEx.File {
		if strings.HasPrefix(zf.Name, "blobs/") {
			t.Fatalf("expected zero blobs/* entries when ExcludeBlobs=true, found %s", zf.Name)
		}
		if zf.Name == "media-manifest.json" {
			rc, err := zf.Open()
			if err != nil {
				t.Fatal(err)
			}
			manifestBytes, err = io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(manifestBytes) == 0 {
		t.Fatal("expected media-manifest.json when ExcludeBlobs=true")
	}
	var exManifest []MediaManifestEntry
	if err := json.Unmarshal(manifestBytes, &exManifest); err != nil {
		t.Fatalf("unmarshal media-manifest.json: %v", err)
	}
	if len(exManifest) != 2 {
		t.Fatalf("expected 2 manifest entries, got %d", len(exManifest))
	}
	for _, entry := range exManifest {
		if entry.Included {
			t.Errorf("expected included=false when ExcludeBlobs=true, got %+v", entry)
		}
		if entry.FileID == "" || entry.PageID == nil || *entry.PageID != page.ID || entry.StorageKey == "" || entry.SHA256 == "" {
			t.Errorf("manifest entry missing metadata: %+v", entry)
		}
	}

	// 2. MaxInlineBlobBytes threshold + zip.Store verification via export_workspace job payload
	pool := NewPool(st, mailer.NewNoopMailer(), Options{
		BackupDir: filepath.Join(tmpDir, "backups"),
		ExportDir: filepath.Join(tmpDir, "exports"),
		Blobs:     blobSvc,
		Clock:     clock,
	})
	thresholdZipPath := filepath.Join(tmpDir, "exports", "threshold.zip")
	payloadBytes, _ := json.Marshal(ExportWorkspacePayload{
		WorkspaceID:        ws.ID,
		DestPath:           thresholdZipPath,
		MaxInlineBlobBytes: 64,
	})
	if _, err := st.EnqueueJob(ctx, &ws.ID, KindExportWorkspace, string(payloadBytes), now, 5); err != nil {
		t.Fatal(err)
	}
	claimed, err := pool.RunOnce(ctx, "export-worker")
	if err != nil || !claimed {
		t.Fatalf("RunOnce export_workspace failed: claimed=%t err=%v", claimed, err)
	}

	zrTh, err := zip.OpenReader(thresholdZipPath)
	if err != nil {
		t.Fatalf("open threshold zip: %v", err)
	}
	defer zrTh.Close()

	var sawSmallBlob, sawLargeBlob bool
	var thManifest []MediaManifestEntry
	for _, zf := range zrTh.File {
		switch zf.Name {
		case "blobs/" + smallFile.SHA256:
			sawSmallBlob = true
			if zf.Method != zip.Store {
				t.Errorf("expected small blob to use zip.Store, got method %d", zf.Method)
			}
		case "blobs/" + largeFile.SHA256:
			sawLargeBlob = true
		case "media-manifest.json":
			rc, err := zf.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &thManifest); err != nil {
				t.Fatalf("unmarshal threshold media-manifest.json: %v", err)
			}
		}
	}
	if !sawSmallBlob || sawLargeBlob {
		t.Fatalf("unexpected blob inclusion: small=%t (want true), large=%t (want false)", sawSmallBlob, sawLargeBlob)
	}
	if len(thManifest) != 2 {
		t.Fatalf("expected 2 entries in threshold media-manifest.json, got %d", len(thManifest))
	}
	byID := make(map[string]MediaManifestEntry, len(thManifest))
	for _, e := range thManifest {
		byID[e.FileID] = e
	}
	if !byID[smallFile.ID].Included || byID[smallFile.ID].StorageKey != smallFile.StorageKey {
		t.Errorf("expected smallFile included=true with storage_key=%q, got %+v", smallFile.StorageKey, byID[smallFile.ID])
	}
	if byID[largeFile.ID].Included || byID[largeFile.ID].StorageKey != largeFile.StorageKey {
		t.Errorf("expected largeFile included=false with storage_key=%q, got %+v", largeFile.StorageKey, byID[largeFile.ID])
	}
}
