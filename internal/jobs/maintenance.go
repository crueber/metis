package jobs

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	TrashRetention             = 30 * 24 * time.Hour
	RevisionRetention          = 90 * 24 * time.Hour
	JobRetention               = 7 * 24 * time.Hour
	NotificationRetention      = 90 * 24 * time.Hour
	AuditPseudonymizeRetention = 90 * 24 * time.Hour
	AuditPruneRetention        = 400 * 24 * time.Hour
	exportBlobReadTimeout      = 30 * time.Second
)

type maintenanceCadence struct {
	kind     string
	interval time.Duration
}

var defaultMaintenanceSchedule = []maintenanceCadence{
	{kind: KindBackup, interval: 15 * time.Minute},
	{kind: KindPruneSessions, interval: 1 * time.Hour},
	{kind: KindPruneIdempotency, interval: 1 * time.Hour},
	{kind: KindPurgeTrash, interval: 24 * time.Hour},
	{kind: KindPruneRevisions, interval: 24 * time.Hour},
	{kind: KindPruneJobs, interval: 24 * time.Hour},
	{kind: KindPruneNotifications, interval: 24 * time.Hour},
	{kind: KindPruneTokens, interval: 24 * time.Hour},
	{kind: KindAuditDigest, interval: 24 * time.Hour},
	{kind: KindAuditRetention, interval: 24 * time.Hour},
	{kind: KindGCBlobs, interval: 24 * time.Hour},
}

func (p *Pool) schedulerLoop(ctx context.Context) {
	ticker := time.NewTicker(p.schedulerInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := p.EnqueueDueMaintenance(ctx, p.clock()); err != nil && ctx.Err() == nil {
				slog.Warn("maintenance schedule tick failed", "error", err)
			}
		}
	}
}

// EnqueueDueMaintenance enqueues any periodic maintenance jobs whose interval has elapsed
// and which do not already have a pending/running instance in the durable job table.
func (p *Pool) EnqueueDueMaintenance(ctx context.Context, now time.Time) ([]string, error) {
	now = now.UTC()
	var enqueued []string

	isPG := p.store.Dialect() == store.DialectPostgres
	for _, item := range defaultMaintenanceSchedule {
		if isPG && item.kind == KindBackup {
			continue
		}
		interval := item.interval
		if item.kind == KindBackup && p.backupInterval > 0 {
			interval = p.backupInterval
		}
		p.schedMu.Lock()
		last := p.lastRun[item.kind]
		due := last.IsZero() || !now.Before(last.Add(interval))
		p.schedMu.Unlock()
		if !due {
			continue
		}

		// Avoid flooding the queue (and race-duplicating across replicas or rolling restarts) if an instance
		// is already pending/running or finished within its cadence interval.
		_, lastDone, created, err := p.store.EnqueueDueSingletonJob(ctx, nil, item.kind, "{}", now, interval, 5)
		if err != nil {
			return enqueued, err
		}
		if created {
			enqueued = append(enqueued, item.kind)
			p.schedMu.Lock()
			p.lastRun[item.kind] = now
			p.schedMu.Unlock()
		} else if !lastDone.IsZero() {
			p.schedMu.Lock()
			p.lastRun[item.kind] = lastDone
			p.schedMu.Unlock()
		}
	}
	return enqueued, nil
}

func (p *Pool) handlePurgeTrash(ctx context.Context, job store.Job) error {
	cutoff := p.clock().UTC().Add(-TrashRetention)
	rep, err := p.store.PurgeExpiredTrash(ctx, cutoff)
	if err != nil {
		return err
	}
	if p.blobs != nil {
		for _, sha := range rep.OrphanedSHA256 {
			if berr := p.blobs.DeleteUnreferencedBlob(ctx, sha); berr != nil {
				slog.Warn("failed to remove orphaned blob during trash purge", "sha256", sha, "error", berr)
			}
		}
	}
	return nil
}

func (p *Pool) handlePruneRevisions(ctx context.Context, job store.Job) error {
	cutoff := p.clock().UTC().Add(-RevisionRetention)
	if _, err := p.store.PruneBlockRevisionsBatched(ctx, cutoff, 1000); err != nil {
		return err
	}
	return p.store.CompactSQLite(ctx)
}

func (p *Pool) handlePruneSessions(ctx context.Context, job store.Job) error {
	now := p.clock().UTC()
	_, err := p.store.PruneExpiredSessions(ctx, now, now.Add(-p.sessionIdleTTL))
	return err
}

func (p *Pool) handlePruneIdempotency(ctx context.Context, job store.Job) error {
	_, err := p.store.PruneExpiredIdempotencyKeys(ctx, p.clock().UTC())
	return err
}

func (p *Pool) handlePruneJobs(ctx context.Context, job store.Job) error {
	cutoff := p.clock().UTC().Add(-JobRetention)
	_, err := p.store.PruneOldJobs(ctx, cutoff)
	return err
}

func (p *Pool) handlePruneNotifications(ctx context.Context, job store.Job) error {
	cutoff := p.clock().UTC().Add(-NotificationRetention)
	_, err := p.store.PruneOldNotifications(ctx, cutoff)
	return err
}

func (p *Pool) handlePruneTokens(ctx context.Context, job store.Job) error {
	now := p.clock().UTC()
	if _, err := p.store.PruneExpiredTokens(ctx, now); err != nil {
		return err
	}
	_, err := p.store.PruneExpiredOAuthAndAliasesAndLeases(ctx, now)
	return err
}

func (p *Pool) handleAuditDigest(ctx context.Context, job store.Job) error {
	ok, err := p.store.VerifyAuditChain(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("audit hash chain integrity check failed")
	}
	count, head, err := p.store.AuditChainHead(ctx)
	if err != nil {
		return err
	}
	slog.Info("daily audit digest verified", "events", count, "head_hash", head)
	return nil
}

func (p *Pool) handleAuditRetention(ctx context.Context, job store.Job) error {
	now := p.clock().UTC()
	res, err := p.store.PruneAndPseudonymizeAuditEvents(ctx, now.Add(-AuditPseudonymizeRetention), now.Add(-AuditPruneRetention))
	if err != nil {
		return err
	}
	slog.Info("audit retention completed", "pseudonymized", res.Pseudonymized, "pruned", res.Pruned)
	return nil
}

func (p *Pool) handleGCBlobs(ctx context.Context, job store.Job) error {
	if p.blobs == nil {
		return errors.New("blob service is not configured")
	}
	_, err := p.blobs.GCOrphanedBlobs(ctx)
	return err
}

type ReindexSearchPayload struct {
	WorkspaceID string `json:"workspace_id,omitempty"`
}

func (p *Pool) handleReindexSearch(ctx context.Context, job store.Job) error {
	var payload ReindexSearchPayload
	if job.Payload != "" && job.Payload != "{}" {
		if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
			return fmt.Errorf("invalid reindex_search payload: %w", err)
		}
	}
	wsID := payload.WorkspaceID
	if wsID == "" && job.WorkspaceID != nil {
		wsID = *job.WorkspaceID
	}
	if wsID != "" {
		return p.store.ReindexWorkspaceSearch(ctx, wsID)
	}

	wsIDs, err := p.store.ListActiveWorkspaceIDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range wsIDs {
		if err := p.store.ReindexWorkspaceSearch(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

type ExportWorkspacePayload struct {
	WorkspaceID          string `json:"workspace_id"`
	DestPath             string `json:"dest_path,omitempty"`
	ExcludeBlobs         bool   `json:"exclude_blobs,omitempty"`
	MaxInlineBlobBytes   int64  `json:"max_inline_blob_bytes,omitempty"`
	IncludeMediaManifest bool   `json:"include_media_manifest,omitempty"`
}

func (p *Pool) handleExportWorkspace(ctx context.Context, job store.Job) error {
	var payload ExportWorkspacePayload
	if job.Payload != "" && job.Payload != "{}" {
		if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
			return fmt.Errorf("invalid export_workspace payload: %w", err)
		}
	}
	wsID := payload.WorkspaceID
	if wsID == "" && job.WorkspaceID != nil {
		wsID = *job.WorkspaceID
	}
	if wsID == "" {
		return errors.New("export_workspace requires workspace_id")
	}
	destPath := payload.DestPath
	if destPath == "" {
		if p.exportDir == "" {
			return errors.New("export directory is not configured")
		}
		destPath = filepath.Join(p.exportDir, fmt.Sprintf("export-%s-%s.zip", wsID, job.ID))
	}
	_, err := BuildWorkspaceExportZipWithOptions(ctx, p.store, p.blobs, wsID, destPath, ExportOptions{
		ExcludeBlobs:         payload.ExcludeBlobs,
		MaxInlineBlobBytes:   payload.MaxInlineBlobBytes,
		IncludeMediaManifest: payload.IncludeMediaManifest,
	})
	return err
}

// ExportOptions controls optional blob inclusion and manifest emission for workspace ZIP exports.
type ExportOptions struct {
	ExcludeBlobs         bool
	MaxInlineBlobBytes   int64
	IncludeMediaManifest bool
}

// MediaManifestEntry describes a referenced file in media-manifest.json within a workspace export ZIP.
type MediaManifestEntry struct {
	FileID     string  `json:"file_id"`
	PageID     *string `json:"page_id"`
	Name       string  `json:"name"`
	MIME       string  `json:"mime"`
	SHA256     string  `json:"sha256"`
	SizeBytes  int64   `json:"size_bytes"`
	StorageKey string  `json:"storage_key"`
	Included   bool    `json:"included"`
}

// BuildWorkspaceExportZip streams a workspace export directly to a ZIP archive containing
// workspace.json, Markdown pages (pages/*.md), and deduplicated content-addressed blobs (blobs/<sha256>),
// strictly excluding password hashes, sessions, share-link secrets, and audit internals.
func BuildWorkspaceExportZip(ctx context.Context, st *store.Store, blobSvc *blob.Service, workspaceID, destPath string) (string, error) {
	return BuildWorkspaceExportZipWithOptions(ctx, st, blobSvc, workspaceID, destPath, ExportOptions{})
}

// BuildWorkspaceExportZipWithOptions streams a workspace export directly to a ZIP archive with
// configurable blob inlining thresholds (using zip.Store for blobs) and optional media-manifest.json.
func BuildWorkspaceExportZipWithOptions(ctx context.Context, st *store.Store, blobSvc *blob.Service, workspaceID, destPath string, opts ExportOptions) (string, error) {
	if st == nil {
		return "", errors.New("store is required")
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
		return "", fmt.Errorf("create export dir: %w", err)
	}

	tmpPath := destPath + ".tmp"
	// #nosec G304 -- export path is the configured export dir or a job payload set by an operator
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", fmt.Errorf("create temp export zip: %w", err)
	}
	cleanup := true
	defer func() {
		_ = f.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	zw := zip.NewWriter(f)

	// 1. Stream workspace.json directly under row cap without materializing blocks/rows in RAM.
	jw, err := zw.Create("workspace.json")
	if err != nil {
		return "", err
	}
	pages, files, err := st.StreamWorkspaceExportJSON(ctx, workspaceID, jw, 250_000)
	if err != nil {
		return "", err
	}

	// 2. Per-page Markdown files streamed one page at a time.
	for _, p := range pages {
		shortID := p.ID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		mdName := fmt.Sprintf("pages/%s-%s.md", sanitizeZipSlug(p.Slug), shortID)
		mw, err := zw.Create(mdName)
		if err != nil {
			return "", err
		}
		rawBlocks, _ := st.ListLiveBlocksByPage(ctx, p.ID)
		exBlocks := make([]store.ExportBlock, 0, len(rawBlocks))
		for _, b := range rawBlocks {
			exBlocks = append(exBlocks, store.ExportBlock{Depth: b.Depth, Type: b.Type, PlainText: b.PlainText})
		}
		thRes, _ := st.ListThreadsByPage(ctx, workspaceID, p.ID, nil, "", 500)
		exThreads := make([]store.ExportThread, 0, len(thRes.Threads))
		for _, th := range thRes.Threads {
			ec := make([]store.ExportComment, 0, len(th.Comments))
			for _, cm := range th.Comments {
				ec = append(ec, store.ExportComment{AuthorName: cm.AuthorName, BodyText: cm.BodyText})
			}
			exThreads = append(exThreads, store.ExportThread{Comments: ec})
		}
		if _, err := io.WriteString(mw, renderPageMarkdown(p, exBlocks, exThreads)); err != nil {
			return "", err
		}
	}

	// 3. Deduplicated referenced blobs stored uncompressed (zip.Store) unless excluded or over threshold.
	seenSHA := make(map[string]bool)
	includedSHA := make(map[string]bool)
	manifest := make([]MediaManifestEntry, 0, len(files))

	for _, ref := range files {
		included := false
		shouldInline := !opts.ExcludeBlobs &&
			(opts.MaxInlineBlobBytes <= 0 || ref.SizeBytes <= opts.MaxInlineBlobBytes) &&
			ref.SHA256 != "" &&
			blobSvc != nil && blobSvc.Store() != nil

		if shouldInline {
			if includedSHA[ref.SHA256] {
				included = true
			} else if !seenSHA[ref.SHA256] {
				seenSHA[ref.SHA256] = true
				blobCtx, cancel := context.WithTimeout(ctx, exportBlobReadTimeout)
				bf, _, err := blobSvc.OpenStream(blobCtx, ref.SHA256)
				if err != nil {
					cancel()
					return "", fmt.Errorf("read export blob %s: %w", ref.SHA256, err)
				}
				bw, createErr := zw.CreateHeader(&zip.FileHeader{
					Name:   "blobs/" + ref.SHA256,
					Method: zip.Store,
				})
				if createErr != nil {
					_ = bf.Close()
					cancel()
					return "", createErr
				}
				_, copyErr := io.Copy(bw, bf)
				_ = bf.Close()
				cancel()
				if copyErr != nil {
					return "", copyErr
				}
				includedSHA[ref.SHA256] = true
				included = true
			}
		}

		manifest = append(manifest, MediaManifestEntry{
			FileID:     ref.ID,
			PageID:     ref.PageID,
			Name:       ref.Name,
			MIME:       ref.MIME,
			SHA256:     ref.SHA256,
			SizeBytes:  ref.SizeBytes,
			StorageKey: ref.StorageKey,
			Included:   included,
		})
	}

	// 4. Optional media-manifest.json
	if opts.IncludeMediaManifest || opts.ExcludeBlobs || opts.MaxInlineBlobBytes > 0 {
		mmw, err := zw.Create("media-manifest.json")
		if err != nil {
			return "", err
		}
		if err := json.NewEncoder(mmw).Encode(manifest); err != nil {
			return "", err
		}
	}

	if err := zw.Close(); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return "", err
	}
	cleanup = false
	return destPath, nil
}

func renderPageMarkdown(p store.ExportPage, blocks []store.ExportBlock, threads []store.ExportThread) string {
	var sb strings.Builder
	sb.WriteString("# ")
	sb.WriteString(p.Title)
	sb.WriteString("\n\n")

	for _, b := range blocks {
		sb.WriteString(block.ExportMarkdown(b.Type, json.RawMessage(b.Props), b.PlainText, b.Depth))
	}

	if len(threads) > 0 {
		sb.WriteString("\n## Comments\n\n")
		for _, th := range threads {
			for _, cm := range th.Comments {
				sb.WriteString("- **")
				sb.WriteString(cm.AuthorName)
				sb.WriteString("**: ")
				sb.WriteString(cm.BodyText)
				sb.WriteByte('\n')
			}
		}
	}
	return sb.String()
}

func sanitizeZipSlug(slug string) string {
	s := strings.TrimSpace(slug)
	if s == "" {
		return "page"
	}
	s = strings.ReplaceAll(s, "/", "-")
	s = strings.ReplaceAll(s, "..", "-")
	return s
}
