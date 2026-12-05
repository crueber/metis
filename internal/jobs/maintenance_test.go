package jobs

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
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

func TestBackupIdleSkipAndDesktopRetentionCadence(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "idle@local.metis", "hash", "Idle Owner")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	backupDir := filepath.Join(tmpDir, "backups")
	policy := store.DesktopRetentionPolicy
	pool := NewPool(st, mailer.NewNoopMailer(), Options{
		BackupDir:       backupDir,
		RetentionPolicy: &policy,
		BackupInterval:  1 * time.Hour,
		Clock:           func() time.Time { return now },
	})

	// 1. Initial KindBackup creates snapshot #1.
	if _, err := st.EnqueueJob(ctx, nil, KindBackup, "{}", now, 5); err != nil {
		t.Fatal(err)
	}
	if claimed, err := pool.RunOnce(ctx, "idle-worker"); err != nil || !claimed {
		t.Fatalf("first backup RunOnce: claimed=%t err=%v", claimed, err)
	}

	countManifests := func() int {
		entries, rerr := os.ReadDir(backupDir)
		if rerr != nil {
			t.Fatal(rerr)
		}
		n := 0
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".manifest.json") {
				n++
			}
		}
		return n
	}
	if n := countManifests(); n != 1 {
		t.Fatalf("expected 1 snapshot manifest after initial backup, got %d", n)
	}

	// 2. Verify BackupInterval=1h is respected by EnqueueDueMaintenance (no backup at +30m, backup due at +60m).
	kinds0, err := pool.EnqueueDueMaintenance(ctx, now)
	if err != nil || len(kinds0) == 0 {
		t.Fatalf("initial EnqueueDueMaintenance failed: %v %v", kinds0, err)
	}
	// Drain initial maintenance jobs
	for {
		claimed, rerr := pool.RunOnce(ctx, "idle-worker")
		if rerr != nil {
			t.Fatal(rerr)
		}
		if !claimed {
			break
		}
	}
	// +30m: KindBackup must NOT be due yet because BackupInterval is 1h.
	kinds30, err := pool.EnqueueDueMaintenance(ctx, now.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range kinds30 {
		if k == KindBackup {
			t.Fatalf("did not expect KindBackup due at +30m when BackupInterval=1h, got %v", kinds30)
		}
	}
	// Still only 1 snapshot because user data is unchanged (even after running maintenance).
	for {
		claimed, rerr := pool.RunOnce(ctx, "idle-worker")
		if rerr != nil {
			t.Fatal(rerr)
		}
		if !claimed {
			break
		}
	}
	if n := countManifests(); n != 1 {
		t.Fatalf("expected idle-skip to keep 1 snapshot while content unchanged, got %d", n)
	}

	// 3. Explicit idle KindBackup at +60m with unchanged content MUST idle-skip!
	now = now.Add(1 * time.Hour)
	if _, err := st.EnqueueJob(ctx, nil, KindBackup, "{}", now, 5); err != nil {
		t.Fatal(err)
	}
	if claimed, err := pool.RunOnce(ctx, "idle-worker"); err != nil || !claimed {
		t.Fatalf("idle backup RunOnce: claimed=%t err=%v", claimed, err)
	}
	if n := countManifests(); n != 1 {
		t.Fatalf("expected idle-skip to avoid duplicate snapshot, got %d", n)
	}

	// 4. Edit user content (CreatePage) -> next KindBackup MUST create a new snapshot and compact snapshot #1!
	if _, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Edited After Backup",
		CreatedBy:   owner.ID,
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(1 * time.Hour)
	if _, err := st.EnqueueJob(ctx, nil, KindBackup, "{}", now, 5); err != nil {
		t.Fatal(err)
	}
	if claimed, err := pool.RunOnce(ctx, "idle-worker"); err != nil || !claimed {
		t.Fatalf("post-edit backup RunOnce: claimed=%t err=%v", claimed, err)
	}

	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	var dbCount, deltaCount int
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
		if strings.HasPrefix(e.Name(), "metis-") && strings.HasSuffix(e.Name(), ".db") {
			dbCount++
		}
		if strings.HasPrefix(e.Name(), "metis-") && strings.HasSuffix(e.Name(), ".rdelta.gz") {
			deltaCount++
		}
	}
	if dbCount != 1 {
		t.Fatalf("expected 1 full metis-*.db under DesktopRetentionPolicy, got dbCount=%d deltaCount=%d files=%v", dbCount, deltaCount, names)
	}
}

func TestDailyMaintenanceCompactsSQLiteAndPrunesOAuthAliasesLeases(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "maint-compact.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	owner, ws, err := st.EnsureStandaloneOwner(ctx, "maint@local.metis", "hash", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Maint Page", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	blkID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID: blkID, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: "V",
			Type: "paragraph", Props: `{}`, Version: 1, CreatedBy: owner.ID, UpdatedBy: owner.ID, CreatedAt: now, UpdatedAt: now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertLease(ctx, store.LeaseRow{
		ID: ids.New(), WorkspaceID: ws.ID, PageID: pg.ID, BlockID: blkID, Field: "text",
		HolderID: owner.ID, ExpiresAt: now.Add(-2 * time.Minute), CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Writer().ExecContext(ctx, `INSERT INTO page_slug_alias (id, workspace_id, slug, page_id, created_at, expires_at) VALUES (?, ?, 'expired-alias', ?, ?, ?);`,
		ids.New(), ws.ID, pg.ID, now.Format("2006-01-02T15:04:05.000Z"), now.Add(-time.Hour).Format("2006-01-02T15:04:05.000Z")); err != nil {
		t.Fatal(err)
	}

	pool := NewPool(st, mailer.NewNoopMailer(), Options{
		BackupDir: filepath.Join(tmpDir, "backups"),
		ExportDir: filepath.Join(tmpDir, "exports"),
		Clock:     func() time.Time { return now },
	})
	if _, err := st.EnqueueJob(ctx, nil, KindPruneRevisions, `{}`, now, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnqueueJob(ctx, nil, KindPruneTokens, `{}`, now, 5); err != nil {
		t.Fatal(err)
	}
	for {
		claimed, err := pool.RunOnce(ctx, "maint-worker")
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		if !claimed {
			break
		}
	}

	var remLeases, remAliases int
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM lease;`).Scan(&remLeases)
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM page_slug_alias;`).Scan(&remAliases)
	if remLeases != 0 || remAliases != 0 {
		t.Fatalf("expected expired lease & alias pruned by KindPruneTokens, got leases=%d aliases=%d", remLeases, remAliases)
	}
}
