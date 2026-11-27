package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestD1WorkspaceTeamspaceMembershipAndPrefs(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, err := st.CreateUser(ctx, "owner@acme.test", "hash", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	member, err := st.CreateUser(ctx, "maya@acme.test", "hash", "Maya", false)
	if err != nil {
		t.Fatal(err)
	}

	ws, err := st.CreateWorkspace(ctx, "acme", "Acme Corp", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace failed: %v", err)
	}

	// Default General teamspace and welcome page should exist
	tss, err := st.ListTeamspaces(ctx, ws.ID, false)
	if err != nil || len(tss) != 1 || tss[0].Slug != "general" {
		t.Fatalf("expected default General teamspace, got %+v (err=%v)", tss, err)
	}

	sidebar, err := st.ListSidebarPages(ctx, ws.ID, owner.ID)
	if err != nil || len(sidebar) != 2 || sidebar[0].Slug != "welcome" || sidebar[1].Slug != "task-tracker" || sidebar[1].Kind != "collection" {
		t.Fatalf("expected welcome doc and task-tracker collection in sidebar, got %+v (err=%v)", sidebar, err)
	}

	// Cannot demote or remove sole owner
	ownerMem, err := st.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0).UTC()
	if _, err := st.UpdateMembershipRole(ctx, ws.ID, ownerMem.ID, "admin", now); !errors.Is(err, ErrConflict) {
		t.Errorf("expected ErrConflict demoting sole owner, got %v", err)
	}
	if err := st.RemoveMembership(ctx, ws.ID, ownerMem.ID, now); !errors.Is(err, ErrConflict) {
		t.Errorf("expected ErrConflict removing sole owner, got %v", err)
	}

	// Add teamspace & member role
	engTS, err := st.CreateTeamspace(ctx, ws.ID, "", "Engineering", "#2D6A4F", "", "editor")
	if err != nil {
		t.Fatalf("CreateTeamspace failed: %v", err)
	}
	tsMem, err := st.UpsertTeamspaceMembership(ctx, ws.ID, engTS.ID, member.ID, "editor", &owner.ID, now)
	if err != nil || tsMem.Role != "editor" {
		t.Fatalf("UpsertTeamspaceMembership failed: %+v err=%v", tsMem, err)
	}
	tsMembers, err := st.ListTeamspaceMembers(ctx, ws.ID, engTS.ID)
	if err != nil || len(tsMembers) != 1 || tsMembers[0].UserID != member.ID {
		t.Fatalf("ListTeamspaceMembers mismatch: %+v err=%v", tsMembers, err)
	}

	// Preferences & Profile
	prefs, err := st.PatchUserPreferences(ctx, owner.ID, map[string]any{
		"theme":   "dark",
		"density": "tight",
		"collapsed_sections": map[string]any{
			"favorites": true,
		},
	})
	if err != nil {
		t.Fatalf("PatchUserPreferences failed: %v", err)
	}
	if prefs.Theme != "dark" || prefs.Density != "tight" || !prefs.CollapsedSections["favorites"] {
		t.Errorf("unexpected prefs: %+v", prefs)
	}

	updatedOwner, err := st.UpdateUserProfile(ctx, owner.ID, "Alice Owner", "America/Chicago", "#C25934")
	if err != nil || updatedOwner.DisplayName != "Alice Owner" || updatedOwner.Timezone != "America/Chicago" {
		t.Errorf("UpdateUserProfile mismatch: %+v err=%v", updatedOwner, err)
	}
}

func TestD1PageTreeDepthSlugAliasMoveDeleteRestore(t *testing.T) {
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
	tss, err := st.ListTeamspaces(ctx, ws.ID, false)
	if err != nil || len(tss) == 0 {
		t.Fatal(err)
	}
	tsID := tss[0].ID

	// Build depth 0..9 (10 levels) and assert level 11 (depth 10) fails with ErrMaxDepth
	var parentID *string
	var chain []Page
	for d := 0; d < 10; d++ {
		p, err := st.CreatePage(ctx, CreatePageInput{
			WorkspaceID:  ws.ID,
			TeamspaceID:  &tsID,
			ParentPageID: parentID,
			Title:        "Architecture Spec",
			CreatedBy:    owner.ID,
		})
		if err != nil {
			t.Fatalf("CreatePage depth %d failed: %v", d, err)
		}
		if p.Depth != d {
			t.Fatalf("expected depth %d, got %d", d, p.Depth)
		}
		chain = append(chain, p)
		pid := p.ID
		parentID = &pid
	}

	// Depth 10 (11th level) must fail
	if _, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  ws.ID,
		TeamspaceID:  &tsID,
		ParentPageID: parentID,
		Title:        "Too Deep",
		CreatedBy:    owner.ID,
	}); !errors.Is(err, ErrMaxDepth) {
		t.Errorf("expected ErrMaxDepth at 11th level, got %v", err)
	}

	// Unique slugs with -2 suffix
	if chain[0].Slug != "architecture-spec" || chain[1].Slug != "architecture-spec-2" {
		t.Errorf("unexpected collision slugs: %q, %q", chain[0].Slug, chain[1].Slug)
	}

	// Ancestry breadcrumbs for deepest page
	ancestry, err := st.GetPageAncestry(ctx, ws.ID, chain[9].ID)
	if err != nil || len(ancestry) != 10 || ancestry[0].ID != chain[0].ID || ancestry[9].ID != chain[9].ID {
		t.Fatalf("unexpected ancestry len=%d err=%v", len(ancestry), err)
	}

	// Rename creates slug alias for 301 redirect
	now := time.Unix(1700000000, 0).UTC()
	renamed, err := st.RenamePage(ctx, ws.ID, chain[0].ID, "Q4 Architecture Spec", owner.ID, now)
	if err != nil {
		t.Fatalf("RenamePage failed: %v", err)
	}
	if renamed.Slug != "q4-architecture-spec" || renamed.Version != 2 {
		t.Errorf("unexpected renamed page: %+v", renamed)
	}

	res, err := st.GetPageBySlugOrAlias(ctx, "", "architecture-spec", now.Add(time.Hour))
	if err != nil || !res.IsAlias || res.Page.ID != chain[0].ID || res.CanonicalSlug != "q4-architecture-spec" {
		t.Errorf("alias resolution failed: %+v err=%v", res, err)
	}

	// Move cycle check: moving root under its child must fail
	childID := chain[1].ID
	if _, err := st.MovePage(ctx, ws.ID, chain[0].ID, &childID, nil, nil, owner.ID, now); !errors.Is(err, ErrInvalidMove) {
		t.Errorf("expected ErrInvalidMove on cycle, got %v", err)
	}

	// Recent & favorite state
	if err := st.RecordPageVisit(ctx, owner.ID, ws.ID, chain[0].ID, now); err != nil {
		t.Fatal(err)
	}
	favAt, err := st.SetPageFavorite(ctx, owner.ID, ws.ID, chain[0].ID, true, now)
	if err != nil || favAt == nil {
		t.Fatalf("SetPageFavorite failed: %v", err)
	}
	recents, err := st.ListRecentPages(ctx, owner.ID, ws.ID, 4)
	if err != nil || len(recents) != 1 || recents[0].ID != chain[0].ID {
		t.Errorf("unexpected recents: %+v err=%v", recents, err)
	}
	favs, err := st.ListFavoritePages(ctx, owner.ID, ws.ID, 10)
	if err != nil || len(favs) != 1 || favs[0].ID != chain[0].ID {
		t.Errorf("unexpected favs: %+v err=%v", favs, err)
	}

	// Soft delete & restore
	if err := st.DeletePageSoft(ctx, ws.ID, chain[8].ID, owner.ID, now); err != nil {
		t.Fatalf("DeletePageSoft failed: %v", err)
	}
	deletedChild, err := st.GetPageByID(ctx, ws.ID, chain[9].ID)
	if err != nil || deletedChild.DeletedAt == nil {
		t.Errorf("expected descendant to be soft-deleted too, got %+v err=%v", deletedChild, err)
	}
	restored, err := st.RestorePage(ctx, ws.ID, chain[9].ID, owner.ID, now.Add(time.Minute))
	if err != nil || restored.DeletedAt != nil || restored.ParentPageID != nil || restored.Depth != 0 {
		t.Errorf("expected restored page with deleted parent to move to root, got %+v err=%v", restored, err)
	}
}
