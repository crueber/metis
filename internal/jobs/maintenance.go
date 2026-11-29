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
	"git.packden.us/crueber/metis/internal/store"
)

const (
	TrashRetention             = 30 * 24 * time.Hour
	RevisionRetention          = 90 * 24 * time.Hour
	JobRetention               = 7 * 24 * time.Hour
	NotificationRetention      = 90 * 24 * time.Hour
	AuditPseudonymizeRetention = 90 * 24 * time.Hour
	AuditPruneRetention        = 400 * 24 * time.Hour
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

	for _, item := range defaultMaintenanceSchedule {
		p.schedMu.Lock()
		last := p.lastRun[item.kind]
		due := last.IsZero() || !now.Before(last.Add(item.interval))
		p.schedMu.Unlock()
		if !due {
			continue
		}

		// Avoid flooding the queue if an instance of this maintenance kind is already pending/running.
		activeCount, err := p.store.CountActiveJobsByKind(ctx, item.kind)
		if err != nil {
			return enqueued, err
		}
		if activeCount == 0 {
			if _, err := p.store.EnqueueJob(ctx, nil, item.kind, "{}", now, 5); err != nil {
				return enqueued, err
			}
			enqueued = append(enqueued, item.kind)
		}

		p.schedMu.Lock()
		p.lastRun[item.kind] = now
		p.schedMu.Unlock()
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
	_, err := p.store.PruneOldRevisions(ctx, cutoff)
	return err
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
	_, err := p.store.PruneExpiredTokens(ctx, p.clock().UTC())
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
	WorkspaceID string `json:"workspace_id"`
	DestPath    string `json:"dest_path,omitempty"`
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
	_, err := BuildWorkspaceExportZip(ctx, p.store, p.blobs, wsID, destPath)
	return err
}

// BuildWorkspaceExportZip streams a workspace export directly to a ZIP archive containing
// workspace.json, Markdown pages (pages/*.md), and deduplicated content-addressed blobs (blobs/<sha256>),
// strictly excluding password hashes, sessions, share-link secrets, and audit internals.
func BuildWorkspaceExportZip(ctx context.Context, st *store.Store, blobSvc *blob.Service, workspaceID, destPath string) (string, error) {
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

	// 3. Deduplicated referenced blobs
	if blobSvc != nil && blobSvc.Store() != nil {
		seenSHA := make(map[string]bool)
		for _, ref := range files {
			if ref.SHA256 == "" || seenSHA[ref.SHA256] {
				continue
			}
			seenSHA[ref.SHA256] = true
			bf, _, err := blobSvc.Store().Open(ref.SHA256)
			if err != nil {
				continue
			}
			bw, createErr := zw.Create("blobs/" + ref.SHA256)
			if createErr == nil {
				_, _ = io.Copy(bw, bf)
			}
			_ = bf.Close()
			if createErr != nil {
				return "", createErr
			}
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
		indent := strings.Repeat("  ", b.Depth)
		switch b.Type {
		case "heading":
			sb.WriteString("## ")
			sb.WriteString(b.PlainText)
			sb.WriteString("\n\n")
		case "todo":
			sb.WriteString(indent)
			sb.WriteString("- [ ] ")
			sb.WriteString(b.PlainText)
			sb.WriteByte('\n')
		case "code":
			sb.WriteString("```\n")
			sb.WriteString(b.PlainText)
			sb.WriteString("\n```\n\n")
		case "divider":
			sb.WriteString("---\n\n")
		case "callout":
			sb.WriteString("> ")
			sb.WriteString(b.PlainText)
			sb.WriteString("\n\n")
		default:
			if b.PlainText != "" {
				sb.WriteString(indent)
				sb.WriteString(b.PlainText)
				sb.WriteString("\n\n")
			}
		}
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
