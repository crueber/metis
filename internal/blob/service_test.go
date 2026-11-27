package blob

import (
	"bytes"
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir, filepath.Join(dir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestBlobServiceUploadServeQuotaAnd30DayGC(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	bs, err := NewStore(t.TempDir(), DefaultMaxFileBytes, 512)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	svc := NewService(st, bs, func() time.Time { return now })

	u, err := st.CreateUser(ctx, "uploader@example.com", "hash", "Uploader", true)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "blob-ws", "Blob WS", u.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Upload a 300-byte plain text file (fits 512-byte workspace quota)
	body1 := bytes.Repeat([]byte("A"), 300)
	rec1, err := svc.Upload(ctx, UploadInput{
		WorkspaceID:  ws.ID,
		UploaderID:   u.ID,
		Filename:     "notes.txt",
		DeclaredMIME: "text/plain",
		Body:         bytes.NewReader(body1),
	})
	if err != nil {
		t.Fatalf("Upload 1 failed: %v", err)
	}
	if rec1.Status != "ready" || rec1.SizeBytes != 300 {
		t.Fatalf("unexpected FileRecord: %+v", rec1)
	}

	// Second 300-byte upload exceeds 512-byte workspace quota -> 413
	if _, err := svc.Upload(ctx, UploadInput{
		WorkspaceID:  ws.ID,
		UploaderID:   u.ID,
		Filename:     "more.txt",
		DeclaredMIME: "text/plain",
		Body:         bytes.NewReader(bytes.Repeat([]byte("B"), 300)),
	}); HTTPErrorStatus(err) != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 workspace quota exceeded, got %v", err)
	}

	// OpenFile serves uploaded bytes
	openedRec, f, info, err := svc.OpenFile(ctx, ws.ID, rec1.ID)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	_ = f.Close()
	if openedRec.ID != rec1.ID || info.Size() != 300 {
		t.Fatalf("unexpected OpenFile result: rec=%+v size=%d", openedRec, info.Size())
	}
	if _, _, _, err := svc.OpenFile(ctx, ws.ID, "missing-id"); HTTPErrorStatus(err) != http.StatusNotFound {
		t.Fatalf("expected 404 for missing file ID, got %v", err)
	}
	if _, err := NewStore("", 0, 0); err == nil {
		t.Fatalf("expected error for empty dataDir")
	}
	if _, err := bs.Ingest(bytes.NewReader(nil), "text/plain", 0); err != ErrUnsupportedMediaType {
		t.Fatalf("expected ErrUnsupportedMediaType for empty upload, got %v", err)
	}

	// Soft-delete file: before 30 days, GC must NOT delete the blob
	if err := svc.SoftDelete(ctx, ws.ID, rec1.ID); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	if _, _, _, err := svc.OpenFile(ctx, ws.ID, rec1.ID); err != ErrBlobNotFound {
		t.Fatalf("expected ErrBlobNotFound after soft delete, got %v", err)
	}

	now = now.Add(29 * 24 * time.Hour)
	nDeleted, err := svc.GCOrphanedBlobs(ctx)
	if err != nil || nDeleted != 0 {
		t.Fatalf("GC before 30 days should delete 0 blobs, got %d err=%v", nDeleted, err)
	}

	// At 30 days + 1s, GC deletes orphaned blob from disk
	now = now.Add(24*time.Hour + time.Second)
	nDeleted, err = svc.GCOrphanedBlobs(ctx)
	if err != nil || nDeleted != 1 {
		t.Fatalf("GC at 30+ days should delete 1 blob, got %d err=%v", nDeleted, err)
	}
	if _, _, err := svc.Store().Open(rec1.SHA256); err != ErrBlobNotFound {
		t.Fatalf("expected physical blob removed after GC, got %v", err)
	}
}
