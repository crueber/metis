package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestWave7StoreMethodsCoverage(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(ctx, dir, filepath.Join(dir, "metis.db"), Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "w7store@acme.test", "hash", "W7 Store", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "w7-store", "W7 Store", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// System audit scope + AuditChainHead
	if _, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
		WorkspaceID: "",
		ActorKind:   "anonymous",
		Action:      "login_failed",
		TargetType:  "session",
		Outcome:     "deny",
	}); err != nil {
		t.Fatalf("AppendAuditEvent: %v", err)
	}
	cnt, head, err := st.AuditChainHead(ctx)
	if err != nil || cnt < 1 || head == "" {
		t.Fatalf("AuditChainHead: cnt=%d head=%q err=%v", cnt, head, err)
	}
	if ok, err := st.VerifyAuditChain(ctx); err != nil || !ok {
		t.Fatalf("VerifyAuditChain: ok=%v err=%v", ok, err)
	}

	// PruneExpiredTokens
	past := time.Now().UTC().Add(-2 * time.Hour)
	if err := st.CreateVerificationToken(ctx, u.ID, "tokhash1", past.Add(-time.Hour), past); err != nil {
		t.Fatalf("CreateVerificationToken: %v", err)
	}
	if err := st.CreateResetToken(ctx, u.ID, "rhash1", past.Add(-time.Hour), past); err != nil {
		t.Fatalf("CreateResetToken: %v", err)
	}
	pruned, err := st.PruneExpiredTokens(ctx, time.Now().UTC())
	if err != nil || pruned < 2 {
		t.Fatalf("PruneExpiredTokens: pruned=%d err=%v", pruned, err)
	}

	// CreatePage invalid kind + valid page + ReactivatePublishedShareLink
	if _, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Kind:        "bogus",
		Title:       "Bad",
		CreatedBy:   u.ID,
	}); err == nil {
		t.Fatalf("expected error for invalid page kind")
	}
	pg, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Pub Page",
		CreatedBy:   u.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}
	now := time.Now().UTC()
	sl, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: ws.ID,
		PageID:      &pg.ID,
		Kind:        "publish",
		Slug:        pg.Slug,
		Role:        "view",
		CreatedBy:   u.ID,
		Now:         now,
	})
	if err != nil {
		t.Fatalf("CreateShareLink: %v", err)
	}
	if err := st.RevokeShareLink(ctx, ws.ID, sl.ID, now); err != nil {
		t.Fatalf("RevokeShareLink: %v", err)
	}
	reused, err := st.ReactivatePublishedShareLink(ctx, ws.ID, pg.ID, true, now)
	if err != nil || reused.Slug != sl.Slug || !reused.AllowIndex {
		t.Fatalf("ReactivatePublishedShareLink: got %+v err=%v", reused, err)
	}

	// GetNotificationByID (not found + found)
	if _, err := st.GetNotificationByID(ctx, ws.ID, u.ID, "missing"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}
