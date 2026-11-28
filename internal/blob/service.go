package blob

import (
	"context"
	"io"
	"os"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const BlobGCRetention = 30 * 24 * time.Hour

// UploadInput describes an incoming file upload.
type UploadInput struct {
	WorkspaceID  string
	PageID       *string
	BlockID      *string
	UploaderID   string
	Filename     string
	DeclaredMIME string
	Body         io.Reader
}

// Service coordinates content-addressed disk blobs with store.FileRecord metadata.
type Service struct {
	store *store.Store
	blobs *Store
	nowFn func() time.Time
}

// NewService constructs a blob Service backed by st and local disk store bs.
func NewService(st *store.Store, bs *Store, nowFn func() time.Time) *Service {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		store: st,
		blobs: bs,
		nowFn: nowFn,
	}
}

// Store returns the underlying disk Store.
func (s *Service) Store() *Store {
	return s.blobs
}

// Upload enforces workspace quota, ingests/sanitizes the upload to content-addressed storage,
// and records a ready store.FileRecord.
func (s *Service) Upload(ctx context.Context, in UploadInput) (store.FileRecord, error) {
	used, err := s.store.WorkspaceBlobUsageBytes(ctx, in.WorkspaceID)
	if err != nil {
		return store.FileRecord{}, err
	}

	ingested, err := s.blobs.Ingest(in.Body, in.DeclaredMIME, used)
	if err != nil {
		return store.FileRecord{}, err
	}

	rec, err := s.store.CreateFileRecord(ctx, store.FileRecord{
		ID:          ids.New(),
		WorkspaceID: in.WorkspaceID,
		PageID:      in.PageID,
		BlockID:     in.BlockID,
		UploaderID:  in.UploaderID,
		Name:        sanitizeFilename(in.Filename),
		MIME:        ingested.MIME,
		SizeBytes:   ingested.SizeBytes,
		SHA256:      ingested.SHA256,
		StorageKey:  ingested.StorageKey,
		Width:       ingested.Width,
		Height:      ingested.Height,
		Status:      "ready",
		CreatedAt:   s.nowFn().UTC(),
	})
	if err != nil {
		return store.FileRecord{}, err
	}
	return rec, nil
}

// OpenFile loads a ready file record for workspaceID and opens its content-addressed blob.
func (s *Service) OpenFile(ctx context.Context, workspaceID, fileID string) (store.FileRecord, *os.File, os.FileInfo, error) {
	rec, err := s.store.GetFileByID(ctx, workspaceID, fileID)
	if err != nil {
		return store.FileRecord{}, nil, nil, ErrBlobNotFound
	}
	if rec.Status != "ready" || rec.DeletedAt != nil {
		return store.FileRecord{}, nil, nil, ErrBlobNotFound
	}
	f, info, err := s.blobs.Open(rec.SHA256)
	if err != nil {
		return store.FileRecord{}, nil, nil, err
	}
	return rec, f, info, nil
}

// SoftDelete marks a file record as deleted so 30-day blob GC can reclaim unreferenced blobs.
func (s *Service) SoftDelete(ctx context.Context, workspaceID, fileID string) error {
	return s.store.SoftDeleteFile(ctx, workspaceID, fileID, s.nowFn().UTC())
}

// GCOrphanedBlobs deletes on-disk blobs whose last file reference was deleted >= 30 days ago
// and hard-deletes those expired file rows so workspace storage and metadata stay clean.
func (s *Service) GCOrphanedBlobs(ctx context.Context) (int, error) {
	cutoff := s.nowFn().UTC().Add(-BlobGCRetention)
	orphans, err := s.store.ListOrphanedBlobsForGC(ctx, cutoff)
	if err != nil {
		return 0, err
	}

	seen := make(map[string]struct{}, len(orphans))
	deleted := 0
	for _, rec := range orphans {
		if _, ok := seen[rec.SHA256]; ok {
			continue
		}
		seen[rec.SHA256] = struct{}{}
		if err := s.blobs.Delete(rec.SHA256); err != nil {
			return deleted, err
		}
		deleted++
	}
	if _, err := s.store.HardDeleteExpiredFiles(ctx, cutoff); err != nil {
		return deleted, err
	}
	return deleted, nil
}

// DeleteUnreferencedBlob removes sha256 from disk if zero file records still reference it.
func (s *Service) DeleteUnreferencedBlob(ctx context.Context, sha256 string) error {
	if sha256 == "" {
		return nil
	}
	refs, err := s.store.CountBlobReferences(ctx, sha256)
	if err != nil {
		return err
	}
	if refs > 0 {
		return nil
	}
	return s.blobs.Delete(sha256)
}
