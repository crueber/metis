package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestD5ShareACLInvitesAccessRequestsNotificationsAndFiles(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	alice, err := st.CreateUser(ctx, "alice@local.metis", "hash", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.CreateUser(ctx, "bob@local.metis", "hash", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}

	page, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Shared Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1700000000, 0).UTC()

	// 1. Page ACL + epoch bump
	grant, err := st.UpsertPageACL(ctx, ws.ID, page.ID, alice.ID, "edit", owner.ID, now)
	if err != nil || grant.Role != "edit" {
		t.Fatalf("UpsertPageACL failed: %+v err=%v", grant, err)
	}
	grants, err := st.ListPageACL(ctx, ws.ID, page.ID)
	if err != nil || len(grants) != 1 {
		t.Fatalf("ListPageACL failed: %+v err=%v", grants, err)
	}
	fetchedGrant, err := st.GetUserPageACL(ctx, ws.ID, page.ID, alice.ID)
	if err != nil || fetchedGrant.ID != grant.ID {
		t.Fatalf("GetUserPageACL failed: %+v err=%v", fetchedGrant, err)
	}
	if err := st.DeletePageACL(ctx, ws.ID, page.ID, grant.ID, now); err != nil {
		t.Fatalf("DeletePageACL failed: %v", err)
	}

	// 2. Share link + publish + max_uses + revoke
	tokHash := strings.Repeat("1", 64)
	maxUses := 1
	exp := now.Add(24 * time.Hour)
	sl, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: ws.ID,
		PageID:      &page.ID,
		Kind:        "page",
		TokenHash:   &tokHash,
		Role:        "view",
		MaxUses:     &maxUses,
		ExpiresAt:   &exp,
		CreatedBy:   owner.ID,
		Now:         now,
	})
	if err != nil {
		t.Fatalf("CreateShareLink failed: %v", err)
	}
	if _, err := st.GetShareLinkByTokenHash(ctx, tokHash); err != nil {
		t.Fatalf("GetShareLinkByTokenHash failed: %v", err)
	}
	if err := st.IncrementShareLinkUse(ctx, sl.ID, now); err != nil {
		t.Fatalf("first IncrementShareLinkUse failed: %v", err)
	}
	if err := st.IncrementShareLinkUse(ctx, sl.ID, now); !errors.Is(err, ErrTokenExpired) {
		t.Errorf("expected ErrTokenExpired on 2nd use beyond max_uses=1, got %v", err)
	}

	pubLink, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: ws.ID,
		PageID:      &page.ID,
		Kind:        "publish",
		Slug:        "public-spec",
		Role:        "view",
		AllowIndex:  false,
		CreatedBy:   owner.ID,
		Now:         now,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, pubPage, err := st.GetPublishedPageBySlug(ctx, "public-spec", now)
	if err != nil || pubPage.ID != page.ID {
		t.Fatalf("GetPublishedPageBySlug failed: %+v err=%v", pubPage, err)
	}
	allowIdx := true
	restricted := true
	genRole := "view"
	updPage, err := st.UpdatePageShareSettings(ctx, ws.ID, page.ID, &genRole, false, &restricted, &allowIdx, now)
	if err != nil || !updPage.Restricted || updPage.GeneralRole == nil || *updPage.GeneralRole != "view" {
		t.Fatalf("UpdatePageShareSettings failed: %+v err=%v", updPage, err)
	}
	if err := st.RevokeShareLink(ctx, ws.ID, pubLink.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.GetPublishedPageBySlug(ctx, "public-spec", now); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound after revoking publish link, got %v", err)
	}

	// 3. Workspace invite with page grant
	invHash := strings.Repeat("2", 64)
	pRole := "comment"
	if _, err := st.CreateWorkspaceInvite(ctx, CreateWorkspaceInviteInput{
		WorkspaceID:   ws.ID,
		Email:         "bob@local.metis",
		WorkspaceRole: "member",
		PageID:        &page.ID,
		PageRole:      &pRole,
		TokenHash:     invHash,
		InvitedBy:     owner.ID,
		ExpiresAt:     now.Add(48 * time.Hour),
		Now:           now,
	}); err != nil {
		t.Fatal(err)
	}
	pending, err := st.ListPendingWorkspaceInvites(ctx, ws.ID, now)
	if err != nil || len(pending) != 1 {
		t.Fatalf("ListPendingWorkspaceInvites failed: %+v err=%v", pending, err)
	}
	if _, err := st.AcceptWorkspaceInviteTx(ctx, invHash, bob.ID, now); err != nil {
		t.Fatalf("AcceptWorkspaceInviteTx failed: %v", err)
	}
	bobGrant, err := st.GetUserPageACL(ctx, ws.ID, page.ID, bob.ID)
	if err != nil || bobGrant.Role != "comment" {
		t.Fatalf("expected bob to receive page comment grant from invite, got %+v err=%v", bobGrant, err)
	}

	// 4. Access request -> owner notification -> once-only approve -> requester notification
	hasPending, err := st.HasPendingAccessRequest(ctx, ws.ID, page.ID, alice.ID)
	if err != nil || hasPending {
		t.Fatalf("expected no pending access request initially, got hasPending=%v err=%v", hasPending, err)
	}
	ar, err := st.CreateAccessRequest(ctx, ws.ID, page.ID, alice.ID, "edit", now)
	if err != nil {
		t.Fatalf("CreateAccessRequest failed: %v", err)
	}
	hasPending, err = st.HasPendingAccessRequest(ctx, ws.ID, page.ID, alice.ID)
	if err != nil || !hasPending {
		t.Fatalf("expected pending access request after create, got hasPending=%v err=%v", hasPending, err)
	}
	ownerNotifs, err := st.ListNotifications(ctx, ws.ID, owner.ID, "unread", nil, "", 50)
	if err != nil || ownerNotifs.UnreadCount != 1 || len(ownerNotifs.Items) != 1 {
		t.Fatalf("expected 1 unread notification for owner, got %+v err=%v", ownerNotifs, err)
	}
	decided, err := st.DecideAccessRequestTx(ctx, ws.ID, ar.ID, owner.ID, true, "edit", now.Add(time.Minute))
	if err != nil || decided.Status != "approved" {
		t.Fatalf("DecideAccessRequestTx failed: %+v err=%v", decided, err)
	}
	hasPending, err = st.HasPendingAccessRequest(ctx, ws.ID, page.ID, alice.ID)
	if err != nil || hasPending {
		t.Fatalf("expected no pending access request after decision, got hasPending=%v err=%v", hasPending, err)
	}
	// Second decision must fail with ErrConflict
	if _, err := st.DecideAccessRequestTx(ctx, ws.ID, ar.ID, owner.ID, false, "", now.Add(2*time.Minute)); !errors.Is(err, ErrConflict) {
		t.Errorf("expected ErrConflict on duplicate access request decision, got %v", err)
	}
	aliceGrant, err := st.GetUserPageACL(ctx, ws.ID, page.ID, alice.ID)
	if err != nil || aliceGrant.Role != "edit" {
		t.Fatalf("expected alice page_acl edit after approval, got %+v err=%v", aliceGrant, err)
	}
	aliceNotifs, err := st.ListNotifications(ctx, ws.ID, alice.ID, "all", nil, "", 50)
	if err != nil || len(aliceNotifs.Items) != 1 || aliceNotifs.UnreadCount != 1 {
		t.Fatalf("expected requester decision notification, got %+v err=%v", aliceNotifs, err)
	}
	if _, err := st.MarkAllNotificationsRead(ctx, ws.ID, alice.ID, now); err != nil {
		t.Fatal(err)
	}

	// 5. Files / blobs
	sha := strings.Repeat("a", 64)
	w, h := 800, 600
	fRec, err := st.CreateFileRecord(ctx, FileRecord{
		WorkspaceID: ws.ID,
		PageID:      &page.ID,
		UploaderID:  owner.ID,
		Name:        "diagram.png",
		MIME:        "image/png",
		SizeBytes:   4096,
		SHA256:      sha,
		StorageKey:  "aa/aa/" + sha,
		Status:      "pending",
		CreatedAt:   now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkFileReady(ctx, ws.ID, fRec.ID, &w, &h); err != nil {
		t.Fatal(err)
	}
	usage, err := st.WorkspaceBlobUsageBytes(ctx, ws.ID)
	if err != nil || usage != 4096 {
		t.Fatalf("expected workspace blob usage 4096, got %d (err=%v)", usage, err)
	}
	if err := st.SoftDeleteFile(ctx, ws.ID, fRec.ID, now); err != nil {
		t.Fatal(err)
	}
	orphans, err := st.ListOrphanedBlobsForGC(ctx, now.Add(time.Second))
	if err != nil || len(orphans) != 1 || orphans[0].ID != fRec.ID {
		t.Fatalf("expected 1 orphaned blob for GC, got %+v err=%v", orphans, err)
	}
}
