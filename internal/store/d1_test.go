package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestD1WorkspaceMembershipAndPrefs(t *testing.T) {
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

	// Add workspace member role
	wsMem, err := st.UpsertWorkspaceMembership(ctx, ws.ID, member.ID, "member", owner.ID, now)
	if err != nil || wsMem.Role != "member" {
		t.Fatalf("UpsertWorkspaceMembership failed: %+v err=%v", wsMem, err)
	}
	wsMembers, err := st.ListWorkspaceMembers(ctx, ws.ID)
	if err != nil || len(wsMembers) != 2 {
		t.Fatalf("ListWorkspaceMembers mismatch: %+v err=%v", wsMembers, err)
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
	for _, th := range []string{"papyrus", "linen", "chalk", "dusk", "sage", "rose", "twilight", "ash", "slate", "blackout", "forest", "midnight"} {
		if !IsValidTheme(th) {
			t.Errorf("expected IsValidTheme(%q) = true", th)
		}
		gotP, err := st.PatchUserPreferences(ctx, owner.ID, map[string]any{"theme": th})
		if err != nil || gotP.Theme != th {
			t.Fatalf("PatchUserPreferences(%q) failed: %+v err=%v", th, gotP, err)
		}
	}
	if !IsDarkTheme("blackout") || !IsDarkTheme("twilight") || !IsDarkTheme("forest") || IsDarkTheme("papyrus") || IsDarkTheme("dusk") {
		t.Errorf("unexpected IsDarkTheme classification")
	}
	if ThemeTone("papyrus") != "light" || ThemeTone("blackout") != "dark" || ThemeTone("system") != "system" {
		t.Errorf("unexpected ThemeTone results")
	}
	if _, err := st.PatchUserPreferences(ctx, owner.ID, map[string]any{"theme": "neon-invalid"}); err == nil {
		t.Errorf("expected error for invalid theme name")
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

	// Build depth 0..9 (10 levels) and assert level 11 (depth 10) fails with ErrMaxDepth
	var parentID *string
	var chain []Page
	for d := 0; d < 10; d++ {
		p, err := st.CreatePage(ctx, CreatePageInput{
			WorkspaceID:  ws.ID,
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
	if _, err := st.MovePage(ctx, ws.ID, chain[0].ID, &childID, nil, owner.ID, now); !errors.Is(err, ErrInvalidMove) {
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

func TestMigration0006DropsTeamspacesPreservingPages(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "pre0006.db")
	ctx := context.Background()

	// Seed a database with only migrations 0001..0005 and teamspace-scoped data.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	mFiles, err := loadEmbeddedSQLiteMigrations()
	if err != nil {
		rawDB.Close()
		t.Fatalf("load migrations: %v", err)
	}
	for _, m := range mFiles {
		if m.version >= 6 {
			continue
		}
		if _, err := rawDB.ExecContext(ctx, m.content); err != nil {
			rawDB.Close()
			t.Fatalf("apply migration %d: %v", m.version, err)
		}
		if _, err := rawDB.ExecContext(ctx, "INSERT INTO schema_migration (version, name, checksum) VALUES (?, ?, ?);", m.version, m.name, m.checksum); err != nil {
			rawDB.Close()
			t.Fatalf("record migration %d: %v", m.version, err)
		}
	}

	nowStr := "2026-12-01T12:00:00.000Z"
	for _, stmt := range []string{
		`INSERT INTO app_user (id, email, display_name, oidc_tier) VALUES ('u_1', 'owner@acme.test', 'Owner', 'metis_admin');`,
		`INSERT INTO workspace (id, slug, name, kind, owner_user_id) VALUES ('w_1', 'acme', 'Acme', 'shared', 'u_1');`,
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES ('m_ws', 'w_1', NULL, 'u_1', 'owner', '` + nowStr + `', '` + nowStr + `');`,
		`INSERT INTO teamspace (id, workspace_id, slug, name) VALUES ('ts_1', 'w_1', 'general', 'General');`,
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES ('m_ts', 'w_1', 'ts_1', 'u_1', 'admin', '` + nowStr + `', '` + nowStr + `');`,
		`INSERT INTO page (id, workspace_id, teamspace_id, kind, title, slug, depth, order_key, created_by, updated_by, edit_protected) VALUES ('p_1', 'w_1', 'ts_1', 'doc', 'Legacy TS Doc', 'legacy-ts-doc', 0, 'V', 'u_1', 'u_1', 1);`,
		`INSERT INTO workspace_invite (id, workspace_id, email, workspace_role, teamspace_id, teamspace_role, token_hash, invited_by, expires_at) VALUES ('inv_1', 'w_1', 'guest@acme.test', 'member', 'ts_1', 'editor', 'tokhash_1', 'u_1', '2027-01-01T00:00:00.000Z');`,
	} {
		if _, err := rawDB.ExecContext(ctx, stmt); err != nil {
			rawDB.Close()
			t.Fatalf("seed legacy data %q: %v", stmt, err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Re-open with store.Open to execute migration 0006 automatically.
	st, err := Open(ctx, tmpDir, dbPath, Options{NoLock: true})
	if err != nil {
		t.Fatalf("store.Open after 0005 failed: %v", err)
	}
	defer st.Close()

	if err := st.VerifyMigrationChecksums(ctx); err != nil {
		t.Fatalf("VerifyMigrationChecksums: %v", err)
	}
	if rep, err := st.DoctorVerify(ctx); err != nil || !rep.IntegrityOK || !rep.ChecksumsOK || !rep.SchemaOK || !rep.FTS5OK || !rep.AuditChainOK {
		t.Fatalf("DoctorVerify: rep=%+v err=%v", rep, err)
	}

	var tsTable int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'teamspace';`).Scan(&tsTable); err != nil || tsTable != 0 {
		t.Fatalf("expected teamspace table dropped, got count=%d err=%v", tsTable, err)
	}

	var fkViolations int
	fkRows, err := st.Writer().QueryContext(ctx, `PRAGMA foreign_key_check;`)
	if err != nil {
		t.Fatal(err)
	}
	for fkRows.Next() {
		fkViolations++
	}
	_ = fkRows.Close()
	if fkViolations != 0 {
		t.Fatalf("expected 0 foreign key violations, got %d", fkViolations)
	}

	pg, err := st.GetPageByID(ctx, "w_1", "p_1")
	if err != nil || pg.Title != "Legacy TS Doc" || !pg.EditProtected {
		t.Fatalf("expected legacy page preserved with edit_protected=true, got %+v err=%v", pg, err)
	}

	var memCnt int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM membership WHERE workspace_id = 'w_1';`).Scan(&memCnt); err != nil || memCnt != 1 {
		t.Fatalf("expected only workspace membership remaining, got count=%d err=%v", memCnt, err)
	}
}

func TestMovePageToWorkspaceAtomic(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, err := st.CreateUser(ctx, "mover@acme.test", "hash", "Mover", true)
	if err != nil {
		t.Fatal(err)
	}
	wsA, err := st.CreateWorkspace(ctx, "ws-a", "Workspace A", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	wsB, err := st.CreateWorkspace(ctx, "ws-b", "Workspace B", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-create a colliding slug in wsB to verify collision deduplication.
	if _, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: wsB.ID,
		Title:       "Moved Spec",
		CreatedBy:   owner.ID,
	}); err != nil {
		t.Fatal(err)
	}

	root, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: wsA.ID,
		Title:       "Moved Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  wsA.ID,
		ParentPageID: &root.ID,
		Title:        "Child Spec",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	coll, hostCollPage, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID:  wsA.ID,
		ParentPageID: &root.ID,
		Name:         "Roadmap",
		RowIDPrefix:  "RD",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	rowCreated, err := st.CreateCollectionRow(ctx, wsA.ID, coll.ID, "Launch Feature", owner.ID, nil, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1700000100, 0).UTC()
	blkID := ids.New()
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := st.InsertBlockTx(ctx, tx, Block{
			ID:          blkID,
			WorkspaceID: wsA.ID,
			PageID:      root.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"Quantumflux roadmap details"}]}`,
			PlainText:   "Quantumflux roadmap details",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			return err
		}
		if err := st.UpsertBlockFTSTx(ctx, tx, wsA.ID, root.ID, blkID, root.Title, "Quantumflux roadmap details"); err != nil {
			return err
		}
		return st.RebuildPageFTSBodyTx(ctx, tx, wsA.ID, root.ID)
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.CreateThread(ctx, wsA.ID, root.ID, &blkID, `{}`, `[{"t":"text","v":"Thread note"}]`, "Thread note", owner.ID, nil, now); err != nil {
		t.Fatal(err)
	}

	moved, err := st.MovePageToWorkspace(ctx, wsA.ID, wsB.ID, root.ID, owner.ID, now)
	if err != nil {
		t.Fatalf("MovePageToWorkspace failed: %v", err)
	}
	if moved.WorkspaceID != wsB.ID || moved.ParentPageID != nil || moved.Depth != 0 || moved.Slug == "moved-spec" {
		t.Fatalf("unexpected moved page state: %+v", moved)
	}

	// Verify child, embedded collection host & row all migrated cleanly to wsB.
	if _, err := st.GetPageByID(ctx, wsB.ID, child.ID); err != nil {
		t.Fatalf("expected child in wsB: %v", err)
	}
	if _, err := st.GetPageByID(ctx, wsB.ID, hostCollPage.ID); err != nil {
		t.Fatalf("expected collection host in wsB: %v", err)
	}
	if _, err := st.GetPageByID(ctx, wsB.ID, rowCreated.Page.ID); err != nil {
		t.Fatalf("expected collection row in wsB: %v", err)
	}
	if _, err := st.GetPageByID(ctx, wsA.ID, root.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected root absent from wsA, got err=%v", err)
	}

	// FTS search moved from wsA -> wsB cleanly.
	hitsA, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: wsA.ID, Query: "Quantumflux"})
	if err != nil || len(hitsA.Hits) != 0 {
		t.Fatalf("expected 0 hits in wsA, got %+v err=%v", hitsA, err)
	}
	hitsB, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: wsB.ID, Query: "Quantumflux"})
	if err != nil || len(hitsB.Hits) != 1 || hitsB.Hits[0].PageID != root.ID {
		t.Fatalf("expected 1 hit in wsB, got %+v err=%v", hitsB, err)
	}

	// Verify zero FK violations across entire DB.
	fkRows, err := st.Writer().QueryContext(ctx, `PRAGMA foreign_key_check;`)
	if err != nil {
		t.Fatal(err)
	}
	if fkRows.Next() {
		_ = fkRows.Close()
		t.Fatal("expected zero foreign key violations after cross-workspace move")
	}
	_ = fkRows.Close()
}

func TestMigration0007ShareLinkWorkspaceSlug(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "pre0007.db")
	ctx := context.Background()

	// Seed a database with migrations 0001..0006 and an existing publish link.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	mFiles, err := loadEmbeddedSQLiteMigrations()
	if err != nil {
		rawDB.Close()
		t.Fatalf("load migrations: %v", err)
	}
	for _, m := range mFiles {
		if m.version >= 7 {
			continue
		}
		if _, err := rawDB.ExecContext(ctx, m.content); err != nil {
			rawDB.Close()
			t.Fatalf("apply migration %d: %v", m.version, err)
		}
		if _, err := rawDB.ExecContext(ctx, "INSERT INTO schema_migration (version, name, checksum) VALUES (?, ?, ?);", m.version, m.name, m.checksum); err != nil {
			rawDB.Close()
			t.Fatalf("record migration %d: %v", m.version, err)
		}
	}

	nowStr := "2026-12-01T12:00:00.000Z"
	for _, stmt := range []string{
		`INSERT INTO app_user (id, email, display_name, oidc_tier) VALUES ('u_1', 'owner@acme.test', 'Owner', 'metis_admin');`,
		`INSERT INTO workspace (id, slug, name, kind, owner_user_id) VALUES ('w_1', 'shared', 'Shared', 'shared', 'u_1');`,
		`INSERT INTO workspace (id, slug, name, kind, owner_user_id) VALUES ('w_2', 'eng', 'Engineering', 'shared', 'u_1');`,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES ('m_1', 'w_1', 'u_1', 'owner', '` + nowStr + `', '` + nowStr + `');`,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES ('m_2', 'w_2', 'u_1', 'owner', '` + nowStr + `', '` + nowStr + `');`,
		`INSERT INTO page (id, workspace_id, kind, title, slug, depth, order_key, created_by, updated_by) VALUES ('p_1', 'w_1', 'doc', 'Lipsum One', 'lipsum', 0, 'V', 'u_1', 'u_1');`,
		`INSERT INTO page (id, workspace_id, kind, title, slug, depth, order_key, created_by, updated_by) VALUES ('p_2', 'w_2', 'doc', 'Lipsum Two', 'lipsum', 0, 'V', 'u_1', 'u_1');`,
		`INSERT INTO share_link (id, workspace_id, page_id, kind, slug, role, created_by) VALUES ('sl_1', 'w_1', 'p_1', 'publish', 'lipsum', 'view', 'u_1');`,
	} {
		if _, err := rawDB.ExecContext(ctx, stmt); err != nil {
			rawDB.Close()
			t.Fatalf("seed pre-0007 data %q: %v", stmt, err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(ctx, tmpDir, dbPath, Options{NoLock: true})
	if err != nil {
		t.Fatalf("store.Open after 0006 failed: %v", err)
	}
	defer st.Close()

	if rep, err := st.DoctorVerify(ctx); err != nil || !rep.IntegrityOK || !rep.ChecksumsOK || !rep.SchemaOK || !rep.FTS5OK || !rep.AuditChainOK {
		t.Fatalf("DoctorVerify after 0007: rep=%+v err=%v", rep, err)
	}

	// Single live match works for both canonical workspace+slug and legacy slug lookup.
	now := time.Now().UTC()
	if sl1, pg1, err := st.GetPublishedPageByWorkspaceAndSlug(ctx, "shared", "lipsum", now); err != nil || sl1.ID != "sl_1" || pg1.ID != "p_1" {
		t.Fatalf("GetPublishedPageByWorkspaceAndSlug(shared, lipsum): sl=%+v pg=%+v err=%v", sl1, pg1, err)
	}
	if slLeg, pgLeg, err := st.GetPublishedPageBySlug(ctx, "lipsum", now); err != nil || slLeg.ID != "sl_1" || pgLeg.ID != "p_1" {
		t.Fatalf("GetPublishedPageBySlug unambiguous: sl=%+v pg=%+v err=%v", slLeg, pgLeg, err)
	}

	// Publishing the same slug in a second workspace succeeds with workspace-scoped uniqueness!
	p2ID := "p_2"
	sl2, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: "w_2",
		PageID:      &p2ID,
		Kind:        "publish",
		Slug:        "lipsum",
		Role:        "view",
		CreatedBy:   "u_1",
		Now:         now,
	})
	if err != nil || sl2.Slug != "lipsum" {
		t.Fatalf("CreateShareLink second workspace same slug: sl=%+v err=%v", sl2, err)
	}
	if slGot, pgGot, err := st.GetPublishedPageByWorkspaceAndSlug(ctx, "eng", "lipsum", now); err != nil || slGot.ID != sl2.ID || pgGot.ID != "p_2" {
		t.Fatalf("GetPublishedPageByWorkspaceAndSlug(eng, lipsum): sl=%+v pg=%+v err=%v", slGot, pgGot, err)
	}
	// Legacy unscoped lookup refuses ambiguous slugs when two workspaces publish the same slug.
	if _, _, err := st.GetPublishedPageBySlug(ctx, "lipsum", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for ambiguous legacy slug, got %v", err)
	}

	// Moving p_2 into w_1 disambiguates colliding share_link.slug inside w_1 cleanly.
	if _, err := st.MovePageToWorkspace(ctx, "w_2", "w_1", "p_2", "u_1", now); err != nil {
		t.Fatalf("MovePageToWorkspace with colliding share_link slug: %v", err)
	}
	movedLink, err := st.GetShareLinkByID(ctx, "w_1", sl2.ID)
	if err != nil || movedLink.Slug == "lipsum" {
		t.Fatalf("expected moved share_link slug disambiguated, got %+v err=%v", movedLink, err)
	}
}

func TestCreatePageDuplicateTitlesUseBatchedSlugProbe(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, err := st.CreateUser(ctx, "bulk-slug@example.com", "hash", "Bulk Slug", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "bulk-slug", "Bulk Slug", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	const pageCount = 40
	st.ResetQueryCount()
	seen := make(map[string]bool, pageCount)
	for i := 0; i < pageCount; i++ {
		pg, err := st.CreatePage(ctx, CreatePageInput{
			WorkspaceID: ws.ID,
			Title:       "Bulk Note",
			CreatedBy:   owner.ID,
		})
		if err != nil {
			t.Fatalf("CreatePage %d: %v", i, err)
		}
		if seen[pg.Slug] {
			t.Fatalf("duplicate slug %q at page %d", pg.Slug, i)
		}
		seen[pg.Slug] = true
	}
	if len(seen) != pageCount {
		t.Fatalf("expected %d unique slugs, got %d", pageCount, len(seen))
	}
	// One batched probe per page; per-suffix probing would be O(n^2) queries.
	if qCount := st.QueryCount(); qCount > pageCount*12 {
		t.Fatalf("duplicate-title page creation issued %d queries for %d pages", qCount, pageCount)
	}
}
