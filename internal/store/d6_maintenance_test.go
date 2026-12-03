package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestD6MaintenanceRetentionPseudonymizationAndExport(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	secretPassHash := "$argon2id$v=19$m=65536,t=3,p=2$c2VjcmV0$SUPER_SECRET_HASH_VALUE"
	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", secretPassHash, "Owner")
	if err != nil {
		t.Fatal(err)
	}
	deactivatedUser, err := st.CreateUser(ctx, "departed@local.metis", secretPassHash, "Departed User", false)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1700000000, 0).UTC()
	oldTime := now.Add(-120 * 24 * time.Hour)
	trashCutoff := now.Add(-30 * 24 * time.Hour)

	// Mark departedUser deactivated 120 days ago
	if _, err := st.Writer().ExecContext(ctx, `UPDATE app_user SET deactivated_at = ? WHERE id = ?;`, formatTime(oldTime), deactivatedUser.ID); err != nil {
		t.Fatal(err)
	}

	// Create live page + collection + block + comment + ready file (for export)
	livePage, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Live Export Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	liveBlockID := ids.New()
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := st.InsertBlockTx(ctx, tx, Block{
			ID:          liveBlockID,
			WorkspaceID: ws.ID,
			PageID:      livePage.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"Exported body"}]}`,
			PlainText:   "Exported body",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			return err
		}
		// Add 2 revisions for liveBlock: one 120d old (v1), one 120d old (v2, newest per block -> MUST be kept!)
		if _, err := st.AppendBlockRevisionTx(ctx, tx, BlockRevision{
			WorkspaceID:  ws.ID,
			PageID:       livePage.ID,
			BlockID:      liveBlockID,
			PageVersion:  1,
			BlockVersion: 1,
			Op:           "insert",
			BatchID:      ids.New(),
			ActorID:      owner.ID,
			CreatedAt:    oldTime,
		}); err != nil {
			return err
		}
		if _, err := st.AppendBlockRevisionTx(ctx, tx, BlockRevision{
			WorkspaceID:  ws.ID,
			PageID:       livePage.ID,
			BlockID:      liveBlockID,
			PageVersion:  2,
			BlockVersion: 2,
			Op:           "update_text",
			BatchID:      ids.New(),
			ActorID:      owner.ID,
			CreatedAt:    oldTime.Add(time.Minute),
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.CreateThread(ctx, ws.ID, livePage.ID, &liveBlockID, `{}`, `[{"t":"text","v":"Export comment"}]`, "Export comment", owner.ID, nil, now); err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("b", 64)
	if _, err := st.CreateFileRecord(ctx, FileRecord{
		WorkspaceID: ws.ID,
		PageID:      &livePage.ID,
		BlockID:     &liveBlockID,
		UploaderID:  owner.ID,
		Name:        "notes.txt",
		MIME:        "text/plain",
		SizeBytes:   512,
		SHA256:      sha,
		StorageKey:  "bb/bb/" + sha,
		Status:      "ready",
		CreatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}

	// Create secret items that MUST NEVER appear in export
	sessTokHash := "SECRET_SESSION_TOKEN_HASH_" + strings.Repeat("9", 38)
	if _, err := st.CreateSession(ctx, owner.ID, sessTokHash, &ws.ID, owner.SessionVersion, nil, nil, now, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	shareTokHash := "SECRET_SHARE_TOKEN_HASH_" + strings.Repeat("8", 40)
	sharePassHash := "SECRET_SHARE_PASS_HASH"
	if _, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID:  ws.ID,
		PageID:       &livePage.ID,
		Kind:         "page",
		TokenHash:    &shareTokHash,
		Role:         "view",
		PasswordHash: &sharePassHash,
		CreatedBy:    owner.ID,
		Now:          now,
	}); err != nil {
		t.Fatal(err)
	}

	// Create trashed page + child block + comment + collection older than 30 days
	trashedColl, trashedHostPage, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Old Trashed DB",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCollectionRow(ctx, ws.ID, trashedColl.ID, "Trashed Row", owner.ID, nil, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := st.DeletePageSoft(ctx, ws.ID, trashedHostPage.ID, owner.ID, oldTime); err != nil {
		t.Fatal(err)
	}

	// Create expired idempotency key, old done job, old notification, old audit event
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		if err := st.PutIdempotencyKeyTx(ctx, tx, IdempotencyRecord{
			WorkspaceID: ws.ID,
			ActorID:     owner.ID,
			Key:         "expired-idem",
			RequestHash: "h1",
			Status:      200,
			CreatedAt:   oldTime,
			ExpiresAt:   now.Add(-time.Hour),
		}); err != nil {
			return err
		}
		_, err := st.AppendAuditEvent(ctx, tx, AuditEventInput{
			WorkspaceID: ws.ID,
			ActorID:     deactivatedUser.ID,
			ActorKind:   "user",
			Action:      "login",
			TargetType:  "user",
			TargetID:    deactivatedUser.ID,
			Outcome:     "allow",
			IP:          "192.0.2.0",
			UserAgent:   "TestBrowser",
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// Backdate audit event created_at? Wait: BEFORE UPDATE trigger forbids updating audit_event!
	// So test pseudonymization using cutoff = time.Now().Add(time.Hour) for old-event projection!
	j, err := st.EnqueueJob(ctx, &ws.ID, "send_email", "{}", oldTime, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteJob(ctx, j.ID, oldTime); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertMentionNotification(ctx, MentionNotificationInput{
		WorkspaceID:     ws.ID,
		RecipientUserID: owner.ID,
		ActorID:         deactivatedUser.ID,
		PageID:          livePage.ID,
		Payload:         `{"old":true}`,
		CreatedAt:       oldTime,
	}); err != nil {
		t.Fatal(err)
	}

	// Run maintenance operations
	purgeRep, err := st.PurgeExpiredTrash(ctx, trashCutoff)
	if err != nil {
		t.Fatalf("PurgeExpiredTrash failed: %v", err)
	}
	if purgeRep.PagesPurged < 2 { // trashed host page + trashed row page
		t.Errorf("expected >= 2 trashed pages purged, got %+v", purgeRep)
	}

	prunedRevs, err := st.PruneOldRevisions(ctx, now.Add(-90*24*time.Hour))
	if err != nil || prunedRevs != 1 {
		t.Errorf("expected 1 old revision pruned (keeping newest), got %d (err=%v)", prunedRevs, err)
	}
	var remainingRevs int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE block_id = ?;`, liveBlockID).Scan(&remainingRevs); err != nil || remainingRevs != 1 {
		t.Errorf("expected newest revision retained, got %d (err=%v)", remainingRevs, err)
	}

	if n, err := st.PruneExpiredIdempotencyKeys(ctx, now); err != nil || n != 1 {
		t.Errorf("expected 1 idempotency key pruned, got %d (err=%v)", n, err)
	}
	if n, err := st.PruneOldJobs(ctx, now.Add(-7*24*time.Hour)); err != nil || n != 1 {
		t.Errorf("expected 1 old job pruned, got %d (err=%v)", n, err)
	}
	if n, err := st.PruneOldNotifications(ctx, now.Add(-90*24*time.Hour)); err != nil || n != 1 {
		t.Errorf("expected 1 old notification pruned, got %d (err=%v)", n, err)
	}

	// Pseudonymize old audit actors (using future cutoff on test event since audit_event is immutable)
	pseudoRep, err := st.PseudonymizeOldAuditActors(ctx, ws.ID, now.Add(-90*24*time.Hour))
	if err != nil || pseudoRep.UsersScrubbed != 1 {
		t.Errorf("expected 1 deactivated user scrubbed, got %+v (err=%v)", pseudoRep, err)
	}
	pseudoEvents, err := st.ListAuditEventsPseudonymized(ctx, ws.ID, time.Now().UTC().Add(time.Minute), 10, 0)
	if err != nil || len(pseudoEvents) != 1 || !strings.HasPrefix(pseudoEvents[0].ActorID, "deleted-user:") || pseudoEvents[0].IP != "" {
		t.Errorf("expected pseudonymized audit actor & stripped IP, got %+v (err=%v)", pseudoEvents, err)
	}
	chainOK, err := st.VerifyAuditChain(ctx)
	if err != nil || !chainOK {
		t.Fatalf("audit chain MUST remain intact after pseudonymization, ok=%t err=%v", chainOK, err)
	}

	// Export workspace snapshot and verify zero secret leaks
	exp, err := st.ExportWorkspaceSnapshot(ctx, ws.ID)
	if err != nil {
		t.Fatalf("ExportWorkspaceSnapshot failed: %v", err)
	}
	if len(exp.Pages) < 2 || len(exp.Blocks) != 1 || len(exp.Threads) != 1 || len(exp.Files) != 1 {
		t.Errorf("unexpected export counts: pages=%d blocks=%d threads=%d files=%d", len(exp.Pages), len(exp.Blocks), len(exp.Threads), len(exp.Files))
	}
	expJSON, err := json.Marshal(exp)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(expJSON)
	for _, forbidden := range []string{secretPassHash, sessTokHash, shareTokHash, sharePassHash, pseudoEvents[0].Hash} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("export leaked forbidden secret/hash %q", forbidden)
		}
	}
}

func TestEnqueueSingletonJobDeduplicates(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC()
	j1, created1, err := st.EnqueueSingletonJob(ctx, nil, "maintenance_prune", "{}", now, 3)
	if err != nil || !created1 || j1.ID == "" {
		t.Fatalf("first EnqueueSingletonJob = (%+v, %t, %v), want created=true", j1, created1, err)
	}

	// Second enqueue while pending is suppressed.
	_, created2, err := st.EnqueueSingletonJob(ctx, nil, "maintenance_prune", "{}", now, 3)
	if err != nil || created2 {
		t.Fatalf("second EnqueueSingletonJob while pending = (%t, %v), want (false, nil)", created2, err)
	}

	// Claim transitions job to running -> still deduplicated.
	claimed, err := st.ClaimJob(ctx, "worker-a", "maintenance_prune", now, time.Minute)
	if err != nil || claimed.ID != j1.ID {
		t.Fatalf("ClaimJob = (%+v, %v)", claimed, err)
	}
	_, created3, err := st.EnqueueSingletonJob(ctx, nil, "maintenance_prune", "{}", now, 3)
	if err != nil || created3 {
		t.Fatalf("third EnqueueSingletonJob while running = (%t, %v), want (false, nil)", created3, err)
	}

	// Completing the job allows a subsequent singleton enqueue.
	if err := st.CompleteJob(ctx, j1.ID, now); err != nil {
		t.Fatal(err)
	}
	j2, created4, err := st.EnqueueSingletonJob(ctx, nil, "maintenance_prune", "{}", now, 3)
	if err != nil || !created4 || j2.ID == "" || j2.ID == j1.ID {
		t.Fatalf("EnqueueSingletonJob after completion = (%+v, %t, %v)", j2, created4, err)
	}
}
