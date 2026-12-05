package jobs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	DefaultWorkers      = 4
	DefaultPollInterval = 1 * time.Second
	DefaultLockDuration = 5 * time.Minute
	MinBackoff          = 1 * time.Second
	MaxBackoff          = 5 * time.Minute

	KindSendEmail          = "send_email"
	KindBackup             = "backup"
	KindPurgeTrash         = "purge_trash"
	KindPruneRevisions     = "prune_revisions"
	KindPruneSessions      = "prune_sessions"
	KindPruneIdempotency   = "prune_idempotency"
	KindPruneJobs          = "prune_jobs"
	KindPruneNotifications = "prune_notifications"
	KindPruneTokens        = "prune_tokens"
	KindAuditDigest        = "audit_digest"
	KindAuditRetention     = "audit_retention"
	KindGCBlobs            = "gc_blobs"
	KindReindexSearch      = "reindex_search"
	KindExportWorkspace    = "export_workspace"
)

// Handler processes a single claimed durable job.
type Handler func(ctx context.Context, job store.Job) error

// Runner is an alias for Pool.
type Runner = Pool

type Options struct {
	Workers            int
	PollInterval       time.Duration
	LockDuration       time.Duration
	BackupDir          string
	BackupTarget       string
	BackupKey          string
	BackupAgeRecipient string
	ExportDir          string
	SessionIdleTTL     time.Duration
	Blobs              *blob.Service
	EnableScheduler    bool
	SchedulerInterval  time.Duration
	RetentionPolicy    *store.RetentionPolicy
	BackupInterval     time.Duration
	Clock              func() time.Time
}

// Pool executes durable jobs from the store across a fixed number of worker goroutines.
type Pool struct {
	store              *store.Store
	mailer             mailer.Mailer
	blobs              *blob.Service
	backupDir          string
	backupTarget       string
	backupKey          string
	backupAgeRecipient string
	exportDir          string
	sessionIdleTTL     time.Duration
	workers            int
	pollInterval       time.Duration
	lockDuration       time.Duration
	enableScheduler    bool
	schedulerInterval  time.Duration
	retentionPolicy    store.RetentionPolicy
	backupInterval     time.Duration
	clock              func() time.Time
	instanceID         string

	mu       sync.RWMutex
	handlers map[string]Handler

	schedMu sync.Mutex
	lastRun map[string]time.Time

	stopOnce sync.Once
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

// NewRunner creates a durable job Runner (Pool).
func NewRunner(st *store.Store, m mailer.Mailer, opts Options) *Runner {
	return NewPool(st, m, opts)
}

func NewPool(st *store.Store, m mailer.Mailer, opts Options) *Pool {
	workers := opts.Workers
	if workers <= 0 {
		workers = DefaultWorkers
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = DefaultPollInterval
	}
	lockDur := opts.LockDuration
	if lockDur <= 0 {
		lockDur = DefaultLockDuration
	}
	clock := opts.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	backupDir := opts.BackupDir
	if backupDir == "" && st != nil && st.DataDir() != "" {
		backupDir = filepath.Join(st.DataDir(), "backups")
	}
	exportDir := opts.ExportDir
	if exportDir == "" && st != nil && st.DataDir() != "" {
		exportDir = filepath.Join(st.DataDir(), "exports")
	}
	idleTTL := opts.SessionIdleTTL
	if idleTTL <= 0 {
		idleTTL = 7 * 24 * time.Hour
	}
	schedInterval := opts.SchedulerInterval
	if schedInterval <= 0 {
		schedInterval = 1 * time.Minute
	}
	retentionPolicy := store.DefaultRetentionPolicy
	if opts.RetentionPolicy != nil {
		retentionPolicy = *opts.RetentionPolicy
	}
	backupInterval := opts.BackupInterval
	if backupInterval <= 0 {
		backupInterval = 15 * time.Minute
	}
	blobSvc := opts.Blobs
	if blobSvc == nil && st != nil && st.DataDir() != "" {
		if bs, err := blob.NewStore(st.DataDir(), 0, 0); err == nil {
			blobSvc = blob.NewService(st, bs, clock)
		}
	}

	p := &Pool{
		store:              st,
		mailer:             m,
		blobs:              blobSvc,
		backupDir:          backupDir,
		backupTarget:       opts.BackupTarget,
		backupKey:          opts.BackupKey,
		backupAgeRecipient: opts.BackupAgeRecipient,
		exportDir:          exportDir,
		sessionIdleTTL:     idleTTL,
		workers:            workers,
		pollInterval:       poll,
		lockDuration:       lockDur,
		enableScheduler:    opts.EnableScheduler,
		schedulerInterval:  schedInterval,
		retentionPolicy:    retentionPolicy,
		backupInterval:     backupInterval,
		clock:              clock,
		instanceID:         makeWorkerInstanceID(),
		handlers:           make(map[string]Handler),
		lastRun:            make(map[string]time.Time),
	}

	p.Register(KindSendEmail, p.handleSendEmail)
	p.Register(KindBackup, p.handleBackup)
	p.Register(KindPurgeTrash, p.handlePurgeTrash)
	p.Register(KindPruneRevisions, p.handlePruneRevisions)
	p.Register(KindPruneSessions, p.handlePruneSessions)
	p.Register(KindPruneIdempotency, p.handlePruneIdempotency)
	p.Register(KindPruneJobs, p.handlePruneJobs)
	p.Register(KindPruneNotifications, p.handlePruneNotifications)
	p.Register(KindPruneTokens, p.handlePruneTokens)
	p.Register(KindAuditDigest, p.handleAuditDigest)
	p.Register(KindAuditRetention, p.handleAuditRetention)
	p.Register(KindGCBlobs, p.handleGCBlobs)
	p.Register(KindReindexSearch, p.handleReindexSearch)
	p.Register(KindExportWorkspace, p.handleExportWorkspace)
	return p
}

// Register registers a handler for a job kind.
func (p *Pool) Register(kind string, fn Handler) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handlers[kind] = fn
}

func makeWorkerInstanceID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "host"
	}
	var buf [4]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("%s-%d-%s", host, os.Getpid(), hex.EncodeToString(buf[:]))
}

// Start launches the worker goroutines (and optional maintenance scheduler). Call Stop to wait for graceful shutdown.
func (p *Pool) Start(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel

	for i := 0; i < p.workers; i++ {
		workerID := fmt.Sprintf("%s-w%d", p.instanceID, i+1)
		p.wg.Add(1)
		go func(id string) {
			defer p.wg.Done()
			p.workerLoop(runCtx, id)
		}(workerID)
	}

	if p.enableScheduler {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			p.schedulerLoop(runCtx)
		}()
	}
}

// Stop signals workers to stop claiming new jobs and waits for in-flight jobs to finish.
func (p *Pool) Stop() {
	p.stopOnce.Do(func() {
		if p.cancel != nil {
			p.cancel()
		}
	})
	p.wg.Wait()
}

// RunOnce claims and executes at most one ready job; useful for deterministic tests.
func (p *Pool) RunOnce(ctx context.Context, workerID string) (bool, error) {
	if workerID == "" {
		workerID = p.instanceID
	}
	fencedWorkerID := fmt.Sprintf("%s#%s", workerID, ids.New())
	now := p.clock()
	job, err := p.store.ClaimJob(ctx, fencedWorkerID, "", now, p.lockDuration)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	p.executeJob(ctx, job)
	return true, nil
}

func (p *Pool) workerLoop(ctx context.Context, workerID string) {
	ticker := time.NewTicker(p.pollInterval)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return
		}
		claimed, err := p.RunOnce(ctx, workerID)
		if err != nil && ctx.Err() == nil {
			slog.Warn("job claim failed", "worker", workerID, "error", err)
		}
		if claimed {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *Pool) executeJob(ctx context.Context, job store.Job) {
	p.mu.RLock()
	handler, ok := p.handlers[job.Kind]
	p.mu.RUnlock()

	var lockedBy string
	if job.LockedBy != nil {
		lockedBy = *job.LockedBy
	}

	jobCtx, cancelJob := context.WithCancel(ctx)
	hbCtx, cancelHB := context.WithCancel(ctx)
	var hbDone chan struct{}

	if ok && lockedBy != "" && p.store != nil {
		hbInterval := p.lockDuration / 3
		if hbInterval < 5*time.Millisecond {
			hbInterval = 5 * time.Millisecond
		}
		hbDone = make(chan struct{})
		go func() {
			defer close(hbDone)
			ticker := time.NewTicker(hbInterval)
			defer ticker.Stop()
			for {
				select {
				case <-hbCtx.Done():
					return
				case <-ticker.C:
					hbNow := p.clock()
					if err := p.store.HeartbeatJob(hbCtx, job.ID, lockedBy, hbNow.Add(p.lockDuration)); errors.Is(err, store.ErrJobLeaseLost) {
						slog.Warn("job lease lost during heartbeat; cancelling execution", "job_id", job.ID, "kind", job.Kind, "locked_by", lockedBy)
						cancelJob()
						return
					}
				}
			}
		}()
	}

	var execErr error
	if !ok {
		execErr = fmt.Errorf("no handler registered for job kind %q", job.Kind)
	} else {
		execErr = handler(jobCtx, job)
	}

	cancelHB()
	if hbDone != nil {
		<-hbDone
	}
	cancelJob()

	now := p.clock()
	persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelPersist()

	if execErr == nil {
		var err error
		if lockedBy != "" {
			err = p.store.CompleteJobFenced(persistCtx, job.ID, lockedBy, now)
		} else {
			err = p.store.CompleteJob(persistCtx, job.ID, now)
		}
		if errors.Is(err, store.ErrJobLeaseLost) {
			slog.Warn("job lease lost before completion; skipping done transition", "job_id", job.ID, "kind", job.Kind, "locked_by", lockedBy)
			return
		}
		if err != nil {
			slog.Error("failed to mark job done", "job_id", job.ID, "kind", job.Kind, "error", err)
		}
		return
	}

	backoff := BackoffDuration(job.Attempts)
	nextRun := now.Add(backoff)
	var becameDead bool
	var failErr error
	if lockedBy != "" {
		becameDead, failErr = p.store.FailJobFenced(persistCtx, job.ID, lockedBy, execErr.Error(), nextRun, now)
	} else {
		becameDead, failErr = p.store.FailJob(persistCtx, job.ID, execErr.Error(), nextRun, now)
	}
	if errors.Is(failErr, store.ErrJobLeaseLost) {
		slog.Warn("job lease lost before failure transition; skipping overwrite", "job_id", job.ID, "kind", job.Kind, "locked_by", lockedBy)
		return
	}
	if failErr != nil {
		slog.Error("failed to record job failure", "job_id", job.ID, "kind", job.Kind, "error", failErr)
		return
	}
	if becameDead {
		metrics.IncCounterWithLabels("metis_job_failures_total", metrics.Labels{"kind": job.Kind})
		slog.Error("job exhausted max attempts and moved to dead", "job_id", job.ID, "kind", job.Kind, "attempts", job.Attempts, "error", execErr)
	} else {
		slog.Warn("job failed and scheduled for retry", "job_id", job.ID, "kind", job.Kind, "attempts", job.Attempts, "next_run", nextRun, "error", execErr)
	}
}

// BackoffDuration computes exponential backoff starting at 1s and capped at 5m.
func BackoffDuration(attempt int) time.Duration {
	if attempt <= 1 {
		return MinBackoff
	}
	shift := attempt - 1
	if shift > 10 {
		return MaxBackoff
	}
	mult := math.Pow(2, float64(shift))
	d := time.Duration(float64(MinBackoff) * mult)
	if d > MaxBackoff || d <= 0 {
		return MaxBackoff
	}
	return d
}

type EmailJobPayload struct {
	Template      string `json:"template,omitempty"` // verification, password_reset, invite, or empty for raw
	To            string `json:"to"`
	Subject       string `json:"subject,omitempty"`
	TextBody      string `json:"text_body,omitempty"`
	HTMLBody      string `json:"html_body,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
	InviterName   string `json:"inviter_name,omitempty"`
	WorkspaceName string `json:"workspace_name,omitempty"`
	URL           string `json:"url,omitempty"`
}

func (p *Pool) handleSendEmail(ctx context.Context, job store.Job) error {
	if p.mailer == nil {
		return errors.New("mailer is not configured")
	}
	var payload EmailJobPayload
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
		return fmt.Errorf("invalid send_email payload: %w", err)
	}
	if payload.To == "" {
		return errors.New("send_email payload missing 'to'")
	}

	var msg mailer.Message
	switch payload.Template {
	case "verification":
		msg = mailer.BuildVerificationEmail(payload.To, payload.DisplayName, payload.URL)
	case "password_reset":
		msg = mailer.BuildPasswordResetEmail(payload.To, payload.DisplayName, payload.URL)
	case "invite":
		msg = mailer.BuildInviteEmail(payload.To, payload.InviterName, payload.WorkspaceName, payload.URL)
	case "":
		msg = mailer.Message{
			To:       payload.To,
			Subject:  payload.Subject,
			TextBody: payload.TextBody,
			HTMLBody: payload.HTMLBody,
		}
	default:
		return fmt.Errorf("unknown email template %q", payload.Template)
	}

	return p.mailer.Send(ctx, msg)
}

type BackupJobPayload struct {
	DestDir string `json:"dest_dir,omitempty"`
}

func (p *Pool) handleBackup(ctx context.Context, job store.Job) error {
	if p.store.Dialect() == store.DialectPostgres {
		slog.Info("skipping sqlite backup job on postgresql backend; use pg_dump or WAL archiving")
		return nil
	}
	var payload BackupJobPayload
	if job.Payload != "" && job.Payload != "{}" {
		if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
			return fmt.Errorf("invalid backup payload: %w", err)
		}
	}
	destDir := payload.DestDir
	if destDir == "" {
		destDir = p.backupDir
	}
	if destDir == "" {
		return errors.New("backup destination directory is not configured")
	}

	now := p.clock().UTC()
	// Idle-skip scheduled periodic backups when user/content/ACL fingerprint is unchanged
	// and the latest full .db snapshot still exists on disk.
	if payload.DestDir == "" {
		if existing, ok := loadLatestBackupManifest(destDir); ok {
			if p.backupTarget == "" || existing.OffhostTarget != "" {
				if fp, err := p.store.ContentFingerprint(ctx); err == nil && fp != "" && existing.ContentFingerprint == fp {
					store.PruneBackups(destDir, p.retentionPolicy)
					metrics.SetGauge("metis_backup_last_success_timestamp_seconds", existing.Timestamp.Unix())
					age := int64(now.Sub(existing.Timestamp).Seconds())
					if age < 0 {
						age = 0
					}
					metrics.SetGauge("metis_backup_age_seconds", age)
					return nil
				}
			}
		}
	}

	manifest, err := p.store.Backup(ctx, destDir)
	if err != nil {
		return err
	}
	now = p.clock().UTC()
	if p.backupTarget != "" {
		localDBPath := filepath.Join(destDir, manifest.DBFile)
		if err := store.ShipBackupOffhost(ctx, localDBPath, &manifest, p.backupTarget, p.backupKey, p.backupAgeRecipient, now); err != nil {
			return err
		}
	}
	store.PruneBackups(destDir, p.retentionPolicy)
	metrics.SetGauge("metis_backup_last_success_timestamp_seconds", manifest.Timestamp.Unix())
	age := int64(now.Sub(manifest.Timestamp).Seconds())
	if age < 0 {
		age = 0
	}
	metrics.SetGauge("metis_backup_age_seconds", age)
	return nil
}

func loadLatestBackupManifest(destDir string) (store.BackupManifest, bool) {
	manifestPath := filepath.Join(destDir, "manifest.json")
	// #nosec G304 -- manifestPath is inside the configured backup directory
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return store.BackupManifest{}, false
	}
	var m store.BackupManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return store.BackupManifest{}, false
	}
	if m.ContentFingerprint == "" || m.DBFile == "" || filepath.Base(m.DBFile) != m.DBFile || strings.Contains(m.DBFile, "..") {
		return store.BackupManifest{}, false
	}
	info, err := os.Stat(filepath.Join(destDir, m.DBFile))
	if err != nil || !info.Mode().IsRegular() {
		return store.BackupManifest{}, false
	}
	return m, true
}
