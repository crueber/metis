package jobs

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/store"
)

type stubRemoteBackend struct {
	mu      sync.Mutex
	objects map[string][]byte
	openErr error
}

func newStubRemoteBackend() *stubRemoteBackend {
	return &stubRemoteBackend{objects: make(map[string][]byte)}
}

type bytesReadSeekCloser struct {
	*bytes.Reader
}

func (bytesReadSeekCloser) Close() error { return nil }

func (b *stubRemoteBackend) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	b.objects[key] = raw
	b.mu.Unlock()
	return int64(len(raw)), nil
}

func (b *stubRemoteBackend) Open(ctx context.Context, key string) (blob.ReadSeekCloser, blob.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, blob.ObjectInfo{}, err
	}
	b.mu.Lock()
	openErr := b.openErr
	raw, ok := b.objects[key]
	b.mu.Unlock()
	if openErr != nil {
		return nil, blob.ObjectInfo{}, openErr
	}
	if !ok {
		return nil, blob.ObjectInfo{}, blob.ErrBlobNotFound
	}
	cp := append([]byte(nil), raw...)
	return bytesReadSeekCloser{Reader: bytes.NewReader(cp)}, blob.ObjectInfo{
		Size:    int64(len(cp)),
		ModTime: time.Unix(1700000000, 0).UTC(),
	}, nil
}

func (b *stubRemoteBackend) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	delete(b.objects, key)
	b.mu.Unlock()
	return nil
}

func (b *stubRemoteBackend) Exists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	b.mu.Lock()
	_, ok := b.objects[key]
	b.mu.Unlock()
	return ok, nil
}

func TestBuildWorkspaceExportZipIncludesRemoteBackendMediaAndFailsOnReadError(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Unix(1700000000, 0).UTC()
	remote := newStubRemoteBackend()
	bs, err := blob.NewStoreWithBackend(tmpDir, remote, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	blobSvc := blob.NewService(st, bs, func() time.Time { return now })

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "$argon2id$SECRET", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "S3 Media Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	mediaBytes := []byte("remote-s3-export-media-payload")
	rec, err := blobSvc.Upload(ctx, blob.UploadInput{
		WorkspaceID:  ws.ID,
		PageID:       &pg.ID,
		UploaderID:   owner.ID,
		Filename:     "remote.txt",
		DeclaredMIME: "text/plain",
		Body:         bytes.NewReader(mediaBytes),
	})
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	// Ensure local data/blobs/ directory is completely empty (non-LocalFS backend).
	localEntries, err := os.ReadDir(filepath.Join(tmpDir, "blobs"))
	if err != nil {
		t.Fatalf("readdir blobs: %v", err)
	}
	if len(localEntries) != 0 {
		t.Fatalf("expected empty local blobs dir for remote backend, found %d entries", len(localEntries))
	}

	zipPath := filepath.Join(tmpDir, "exports", "s3-export.zip")
	if _, err := BuildWorkspaceExportZip(ctx, st, blobSvc, ws.ID, zipPath); err != nil {
		t.Fatalf("BuildWorkspaceExportZip: %v", err)
	}

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()

	var foundBlob []byte
	for _, zf := range zr.File {
		if zf.Name == "blobs/"+rec.SHA256 {
			rc, oerr := zf.Open()
			if oerr != nil {
				t.Fatal(oerr)
			}
			foundBlob, _ = io.ReadAll(rc)
			_ = rc.Close()
		}
	}
	if !bytes.Equal(foundBlob, mediaBytes) {
		t.Fatalf("export zip blob %q mismatch: got %q, want %q", "blobs/"+rec.SHA256, string(foundBlob), string(mediaBytes))
	}

	// Backend read error must fail the export loudly instead of silently producing zero-media ZIP.
	remote.mu.Lock()
	remote.openErr = errors.New("simulated s3 timeout")
	remote.mu.Unlock()

	errZipPath := filepath.Join(tmpDir, "exports", "s3-export-err.zip")
	if _, err := BuildWorkspaceExportZip(ctx, st, blobSvc, ws.ID, errZipPath); err == nil || !strings.Contains(err.Error(), "simulated s3 timeout") {
		t.Fatalf("expected BuildWorkspaceExportZip to fail loudly on backend read error, got err=%v", err)
	}
}
