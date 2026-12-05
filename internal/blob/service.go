package blob

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"image"
	"io"
	"net/http"
	"os"
	"strings"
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

// OpenStream opens a stored blob by SHA-256 digest via the configured Backend.
func (s *Service) OpenStream(ctx context.Context, sha256Hex string) (ReadSeekCloser, ObjectInfo, error) {
	if s == nil || s.blobs == nil {
		return nil, ObjectInfo{}, ErrBlobNotFound
	}
	return s.blobs.OpenStream(ctx, sha256Hex)
}

// Upload enforces workspace quota, ingests/sanitizes the upload to content-addressed storage,
// and records a ready store.FileRecord atomically under per-SHA and writer-transaction locks
// so concurrent GC/purge cannot delete the blob between deduplication and metadata insert.
func (s *Service) Upload(ctx context.Context, in UploadInput) (store.FileRecord, error) {
	used, err := s.store.WorkspaceBlobUsageBytes(ctx, in.WorkspaceID)
	if err != nil {
		return store.FileRecord{}, err
	}

	var rec store.FileRecord
	if _, err := s.blobs.ingestWithCommit(in.Body, in.DeclaredMIME, used, func(ingested StoredBlob, commit func() error) error {
		return s.store.WithBlobSHALock(ctx, ingested.SHA256, func(tx *sql.Tx) error {
			if err := commit(); err != nil {
				return err
			}
			var cerr error
			rec, cerr = s.store.CreateFileRecordTx(ctx, tx, store.FileRecord{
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
			return cerr
		})
	}); err != nil {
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

// VariantETag returns a deterministic ETag value for a blob or derived image variant.
func VariantETag(sha256Hex, size string) string {
	normSHA := strings.ToLower(strings.TrimSpace(sha256Hex))
	normSize, _, ok := NormalizeVariantSize(size)
	if !ok || normSHA == "" {
		return normSHA
	}
	return normSHA + "-" + normSize
}

// OpenVariant loads a ready file record for workspaceID and opens either the original
// blob (when size is empty/unknown, the file is not an image, or no downscaling is
// needed/supported) or a cached/generated image variant ("thumb" or "preview").
func (s *Service) OpenVariant(ctx context.Context, workspaceID, fileID, size string) (store.FileRecord, io.ReadSeekCloser, time.Time, string, string, error) {
	rec, err := s.store.GetFileByID(ctx, workspaceID, fileID)
	if err != nil {
		return store.FileRecord{}, nil, time.Time{}, "", "", ErrBlobNotFound
	}
	if rec.Status != "ready" || rec.DeletedAt != nil {
		return store.FileRecord{}, nil, time.Time{}, "", "", ErrBlobNotFound
	}

	normSize, maxEdge, isVariant := NormalizeVariantSize(size)
	if !isVariant || !IsResizableImageMIME(rec.MIME) {
		return s.openOriginalStream(ctx, rec)
	}

	backend := s.blobs.Backend()
	variantKey := VariantStorageKey(normSize, rec.SHA256)
	if backend == nil || variantKey == "" {
		return s.openOriginalStream(ctx, rec)
	}

	if rc, info, berr := backend.Open(ctx, variantKey); berr == nil {
		servedMIME, serr := sniffStreamMIME(rc, rec.MIME)
		if serr != nil {
			_ = rc.Close()
			return store.FileRecord{}, nil, time.Time{}, "", "", serr
		}
		return rec, rc, info.ModTime, servedMIME, VariantETag(rec.SHA256, normSize), nil
	} else if !errors.Is(berr, ErrBlobNotFound) {
		return store.FileRecord{}, nil, time.Time{}, "", "", berr
	}

	origRC, origInfo, oerr := s.blobs.OpenStream(ctx, rec.SHA256)
	if oerr != nil {
		return store.FileRecord{}, nil, time.Time{}, "", "", oerr
	}

	fallbackOriginal := func() (store.FileRecord, io.ReadSeekCloser, time.Time, string, string, error) {
		if _, serr := origRC.Seek(0, io.SeekStart); serr == nil {
			return rec, origRC, origInfo.ModTime, rec.MIME, rec.SHA256, nil
		}
		_ = origRC.Close()
		return s.openOriginalStream(ctx, rec)
	}

	variantBytes, variantMIME, genErr := GenerateImageVariant(origRC, rec.MIME, maxEdge)
	if genErr != nil {
		if errors.Is(genErr, ErrVariantNotNeeded) || errors.Is(genErr, image.ErrFormat) || errors.Is(genErr, ErrUnsupportedMediaType) {
			return fallbackOriginal()
		}
		_ = origRC.Close()
		return store.FileRecord{}, nil, time.Time{}, "", "", genErr
	}
	origSize := origInfo.Size
	if origSize <= 0 {
		origSize = rec.SizeBytes
	}
	if origSize > 0 && int64(len(variantBytes)) >= origSize {
		return fallbackOriginal()
	}
	_ = origRC.Close()

	if _, perr := backend.Put(ctx, variantKey, bytes.NewReader(variantBytes)); perr != nil {
		return store.FileRecord{}, nil, time.Time{}, "", "", perr
	}
	rc, info, berr := backend.Open(ctx, variantKey)
	if berr != nil {
		return store.FileRecord{}, nil, time.Time{}, "", "", berr
	}
	return rec, rc, info.ModTime, variantMIME, VariantETag(rec.SHA256, normSize), nil
}

func (s *Service) openOriginalStream(ctx context.Context, rec store.FileRecord) (store.FileRecord, io.ReadSeekCloser, time.Time, string, string, error) {
	rc, info, err := s.blobs.OpenStream(ctx, rec.SHA256)
	if err != nil {
		return store.FileRecord{}, nil, time.Time{}, "", "", err
	}
	return rec, rc, info.ModTime, rec.MIME, rec.SHA256, nil
}

func sniffStreamMIME(rs io.ReadSeeker, fallbackMIME string) (string, error) {
	var buf [512]byte
	n, err := io.ReadFull(rs, buf[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	if _, serr := rs.Seek(0, io.SeekStart); serr != nil {
		return "", serr
	}
	if n == 0 {
		return fallbackMIME, nil
	}
	detected, merr := normalizeMIME(http.DetectContentType(buf[:n]))
	if merr != nil || !allowedMIMEs[detected] {
		return fallbackMIME, nil
	}
	return detected, nil
}

// SoftDelete marks a file record as deleted so 30-day blob GC can reclaim unreferenced blobs.
func (s *Service) SoftDelete(ctx context.Context, workspaceID, fileID string) error {
	return s.store.SoftDeleteFile(ctx, workspaceID, fileID, s.nowFn().UTC())
}

// GCOrphanedBlobs deletes stored blobs whose last file reference was deleted >= 30 days ago
// and hard-deletes expired file rows using two-phase writer verification and per-SHA locking
// so concurrent re-uploads sharing the same SHA-256 can never lose their physical blob.
func (s *Service) GCOrphanedBlobs(ctx context.Context) (int, error) {
	cutoff := s.nowFn().UTC().Add(-BlobGCRetention)
	orphans, err := s.store.ListOrphanedBlobsForGC(ctx, cutoff)
	if err != nil {
		return 0, err
	}

	seen := make(map[string]struct{}, len(orphans))
	deleted := 0
	for _, rec := range orphans {
		if rec.SHA256 == "" {
			continue
		}
		if _, ok := seen[rec.SHA256]; ok {
			continue
		}
		seen[rec.SHA256] = struct{}{}

		unlock := s.blobs.lockSHA(rec.SHA256)
		removed, gerr := s.store.GCOrphanedBlobBySHA(ctx, rec.SHA256, cutoff, func() error {
			return s.blobs.deleteLocked(rec.SHA256)
		})
		unlock()
		if gerr != nil {
			return deleted, gerr
		}
		if removed {
			deleted++
		}
	}
	if _, err := s.store.HardDeleteExpiredFilesWithLiveRef(ctx, cutoff); err != nil {
		return deleted, err
	}
	return deleted, nil
}

// DeleteUnreferencedBlob removes sha256 from storage if zero file records still reference it,
// guarded by a per-SHA lock and writer-DB re-check so concurrent uploads cannot race with delete.
func (s *Service) DeleteUnreferencedBlob(ctx context.Context, sha256 string) error {
	if sha256 == "" {
		return nil
	}
	unlock := s.blobs.lockSHA(sha256)
	defer unlock()

	return s.store.WithBlobSHALock(ctx, sha256, func(tx *sql.Tx) error {
		refs, err := s.store.CountBlobReferencesTx(ctx, tx, sha256)
		if err != nil {
			return err
		}
		if refs > 0 {
			return nil
		}
		return s.blobs.deleteLocked(sha256)
	})
}
