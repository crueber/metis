package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreOpenMigrateBackupRestoreDoctor(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "metis.db")
	ctx := context.Background()

	st, err := Open(ctx, tmpDir, dbPath, Options{})
	if err != nil {
		t.Fatalf("failed to open store: %v", err)
	}
	defer st.Close()

	// Verify lock file exists and a second Open fails naming holder PID
	_, errSecond := Open(ctx, tmpDir, dbPath, Options{})
	if errSecond == nil || !strings.Contains(errSecond.Error(), "holder PID:") {
		t.Fatalf("expected second Open to fail with holder PID, got: %v", errSecond)
	}

	// Verify PRAGMAs on writer
	var journalMode string
	if err := st.Writer().QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&journalMode); err != nil || strings.ToLower(journalMode) != "wal" {
		t.Errorf("expected journal_mode=wal, got %q (err=%v)", journalMode, err)
	}
	var fk int
	if err := st.Writer().QueryRowContext(ctx, "PRAGMA foreign_keys;").Scan(&fk); err != nil || fk != 1 {
		t.Errorf("expected foreign_keys=1, got %d (err=%v)", fk, err)
	}

	// Ensure standalone owner & workspace
	u, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "", "Local Owner")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner failed: %v", err)
	}
	if !u.IsInstanceAdmin || ws.Slug != "local" {
		t.Errorf("unexpected owner/workspace: %+v / %+v", u, ws)
	}

	// Case-insensitive email lookup
	fetched, err := st.GetUserByEmail(ctx, "OWNER@LOCAL.METIS")
	if err != nil || fetched.ID != u.ID {
		t.Fatalf("failed to get user by email: %v", err)
	}

	// Test audit chain (genesis NULL prev_hash -> chained row)
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.AppendAuditEvent(ctx, tx, AuditEventInput{
			WorkspaceID: ws.ID,
			ActorID:     u.ID,
			ActorKind:   "user",
			Action:      "login",
			TargetType:  "user",
			TargetID:    u.ID,
			Outcome:     "allow",
			RequestID:   "req-1",
			IP:          "127.0.0.0",
			UserAgent:   "metis-test",
			Metadata:    `{"method":"standalone"}`,
		})
		if err != nil {
			return err
		}
		_, err = st.AppendAuditEvent(ctx, tx, AuditEventInput{
			WorkspaceID: ws.ID,
			ActorID:     u.ID,
			ActorKind:   "user",
			Action:      "page.view",
			TargetType:  "page",
			TargetID:    "page-1",
			Outcome:     "allow",
			RequestID:   "req-2",
		})
		return err
	})
	if err != nil {
		t.Fatalf("failed to append audit events: %v", err)
	}

	// Verify append-only triggers reject UPDATE and DELETE
	if _, err := st.Writer().ExecContext(ctx, "UPDATE audit_event SET action = 'tampered';"); err == nil {
		t.Error("expected audit_event UPDATE trigger to reject mutation")
	}
	if _, err := st.Writer().ExecContext(ctx, "DELETE FROM audit_event;"); err == nil {
		t.Error("expected audit_event DELETE trigger to reject mutation")
	}

	chainOK, err := st.VerifyAuditChain(ctx)
	if err != nil || !chainOK {
		t.Fatalf("audit chain verification failed: %v, ok=%t", err, chainOK)
	}

	// Test doctor report
	report, err := st.DoctorVerify(ctx)
	if err != nil {
		t.Fatalf("doctor verify failed: %v", err)
	}
	if !report.IntegrityOK || !report.ChecksumsOK || !report.SchemaOK || !report.FTS5OK || !report.AuditChainOK {
		t.Errorf("expected all doctor checks to pass, got report: %+v", report)
	}

	// Place a sample blob to verify blob manifest + restore
	blobRel := filepath.Join("aa", "bb", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	blobFull := filepath.Join(tmpDir, "blobs", blobRel)
	if err := os.MkdirAll(filepath.Dir(blobFull), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blobFull, []byte("hello-blob"), 0600); err != nil {
		t.Fatal(err)
	}

	// Test backup and restore
	backupDir := filepath.Join(tmpDir, "backup")
	manifest, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatalf("backup failed: %v", err)
	}
	if manifest.SizeBytes == 0 || manifest.SHA256 == "" || len(manifest.Blobs) != 1 {
		t.Errorf("invalid backup manifest: %+v", manifest)
	}

	restoreDir := filepath.Join(tmpDir, "restore")
	err = Restore(filepath.Join(backupDir, manifest.DBFile), filepath.Join(tmpDir, "blobs"), restoreDir)
	if err != nil {
		t.Fatalf("restore failed: %v", err)
	}

	restoredStore, err := Open(ctx, restoreDir, filepath.Join(restoreDir, "metis.db"), Options{})
	if err != nil {
		t.Fatalf("failed to open restored store: %v", err)
	}
	defer restoredStore.Close()

	uRestored, err := restoredStore.GetUserByEmail(ctx, "owner@local.metis")
	if err != nil || uRestored.Email != "owner@local.metis" {
		t.Errorf("restored user not found: %v", err)
	}
	restoredBlob, err := os.ReadFile(filepath.Join(restoreDir, "blobs", blobRel))
	if err != nil || string(restoredBlob) != "hello-blob" {
		t.Errorf("restored blob mismatch: err=%v content=%q", err, string(restoredBlob))
	}
}

func TestSessionCapRotationAndTokens(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u, ws, err := st.EnsureStandaloneOwner(ctx, "alice@example.com", "hash", "Alice")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1700000000, 0).UTC()
	// Create 11 sessions; max 10 active allowed
	for i := 0; i < 11; i++ {
		hash := strings.Repeat(string(rune('a'+i)), 64)
		_, err := st.CreateSession(ctx, u.ID, hash, &ws.ID, u.SessionVersion, nil, nil, now.Add(time.Duration(i)*time.Second), now.Add(24*time.Hour))
		if err != nil {
			t.Fatalf("CreateSession %d failed: %v", i, err)
		}
	}
	sessions, err := st.ListUserSessions(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 10 {
		t.Errorf("expected 10 active sessions (cap enforced), got %d", len(sessions))
	}

	// Single-use reset token with expiry
	if err := st.CreateResetToken(ctx, u.ID, "reset-hash-1", now, now.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Expired check
	if _, err := st.ConsumeResetToken(ctx, "reset-hash-1", now.Add(31*time.Minute)); !errors.Is(err, ErrTokenExpired) {
		t.Errorf("expected ErrTokenExpired, got %v", err)
	}
	// Valid consumption
	uid, err := st.ConsumeResetToken(ctx, "reset-hash-1", now.Add(10*time.Minute))
	if err != nil || uid != u.ID {
		t.Fatalf("ConsumeResetToken failed: uid=%q err=%v", uid, err)
	}
	// Replay check
	if _, err := st.ConsumeResetToken(ctx, "reset-hash-1", now.Add(11*time.Minute)); !errors.Is(err, ErrTokenUsed) {
		t.Errorf("expected ErrTokenUsed on replay, got %v", err)
	}
}
