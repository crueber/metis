package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func openIsolatedPGStore(t *testing.T) (*Store, func()) {
	t.Helper()
	baseDSN := strings.TrimSpace(os.Getenv("METIS_TEST_PG_DSN"))
	if baseDSN == "" {
		t.Skip("METIS_TEST_PG_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Upgrade base database first so upgrade path (0001..0009 -> 0010) is always exercised too.
	adminSt, err := Open(ctx, "", baseDSN, Options{})
	if err != nil {
		t.Fatalf("Open base postgres: %v", err)
	}

	rawID := strings.ReplaceAll(ids.New(), "-", "")
	schemaName := "test_parity_" + rawID[len(rawID)-12:]
	if _, err := adminSt.Writer().ExecContext(ctx, fmt.Sprintf("CREATE SCHEMA %s;", schemaName)); err != nil {
		_ = adminSt.Close()
		t.Fatalf("create isolated schema %s: %v", schemaName, err)
	}

	parsed, err := url.Parse(baseDSN)
	if err != nil {
		_, _ = adminSt.Writer().ExecContext(context.Background(), fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE;", schemaName))
		_ = adminSt.Close()
		t.Fatalf("parse METIS_TEST_PG_DSN: %v", err)
	}
	q := parsed.Query()
	q.Set("search_path", schemaName)
	parsed.RawQuery = q.Encode()

	st, err := Open(ctx, "", parsed.String(), Options{})
	if err != nil {
		_, _ = adminSt.Writer().ExecContext(context.Background(), fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE;", schemaName))
		_ = adminSt.Close()
		t.Fatalf("Open isolated postgres schema %s: %v", schemaName, err)
	}

	cleanup := func() {
		_ = st.Close()
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		_, _ = adminSt.Writer().ExecContext(cleanCtx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE;", schemaName))
		_ = adminSt.Close()
	}
	return st, cleanup
}

func TestPGMovePageToWorkspaceWithCollectionBlocksThreadAndShareLink(t *testing.T) {
	st, cleanup := openIsolatedPGStore(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now().UTC()

	owner, err := st.CreateUser(ctx, "pg-mover@example.com", "hash", "PG Mover", true)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	wsSrc, err := st.CreateWorkspace(ctx, "pg-src-"+owner.ID[:6], "PG Source", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace src: %v", err)
	}
	wsDstPriv, err := st.CreateWorkspace(ctx, "pg-dstp-"+owner.ID[:6], "PG Dest Private", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace dst private: %v", err)
	}
	wsDstShared, err := st.CreateWorkspaceWithKind(ctx, "pg-dsts-"+owner.ID[:6], "PG Dest Shared", owner.ID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspaceWithKind dst shared: %v", err)
	}

	// Host page -> child doc -> nested collection + row + blocks + thread + comment + share link + file.
	rootPage, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: wsSrc.ID,
		Title:       "PG Move Root",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage root: %v", err)
	}
	childPage, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  wsSrc.ID,
		ParentPageID: &rootPage.ID,
		Title:        "PG Move Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage child: %v", err)
	}
	coll, collHost, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID:  wsSrc.ID,
		ParentPageID: &rootPage.ID,
		Name:         "PG Tasks",
		RowIDPrefix:  "PGT",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	row, err := st.CreateCollectionRow(ctx, wsSrc.ID, coll.ID, "Ship PG Parity", owner.ID, nil, now)
	if err != nil {
		t.Fatalf("CreateCollectionRow: %v", err)
	}

	blkID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, Block{
			ID:          blkID,
			WorkspaceID: wsSrc.ID,
			PageID:      rootPage.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"Moved PG block"}]}`,
			PlainText:   "Moved PG block",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
		return err
	}); err != nil {
		t.Fatalf("InsertBlockTx: %v", err)
	}

	thr, err := st.CreateThread(ctx, wsSrc.ID, rootPage.ID, &blkID, `{}`, `[{"t":"text","v":"PG comment"}]`, "PG comment", owner.ID, nil, now)
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	tokHash := strings.Repeat("a", 64)
	if _, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: wsSrc.ID,
		PageID:      &rootPage.ID,
		Kind:        "publish",
		Slug:        "pg-move-pub-" + rootPage.ID[:8],
		TokenHash:   &tokHash,
		Role:        "view",
		CreatedBy:   owner.ID,
		Now:         now,
	}); err != nil {
		t.Fatalf("CreateShareLink: %v", err)
	}

	// Move from private source -> private destination (exercises non-NULL owner_member_id ::uuid cast + deferrable composite FKs).
	movedPriv, err := st.MovePageToWorkspace(ctx, wsSrc.ID, wsDstPriv.ID, rootPage.ID, owner.ID, now)
	if err != nil {
		t.Fatalf("MovePageToWorkspace -> private: %v", err)
	}
	if movedPriv.WorkspaceID != wsDstPriv.ID || movedPriv.OwnerMemberID == nil {
		t.Fatalf("unexpected movedPriv: %+v", movedPriv)
	}

	// Verify child, collection, row, block, thread, participant query, and share_link all moved cleanly to wsDstPriv.
	if _, err := st.GetPageByID(ctx, wsDstPriv.ID, childPage.ID); err != nil {
		t.Fatalf("childPage not found in wsDstPriv: %v", err)
	}
	if _, err := st.GetPageByID(ctx, wsDstPriv.ID, collHost.ID); err != nil {
		t.Fatalf("collHost not found in wsDstPriv: %v", err)
	}
	if _, err := st.GetPageByID(ctx, wsDstPriv.ID, row.Page.ID); err != nil {
		t.Fatalf("row page not found in wsDstPriv: %v", err)
	}
	blocks, err := st.ListLiveBlocksByPage(ctx, rootPage.ID)
	if err != nil || len(blocks) != 1 || blocks[0].WorkspaceID != wsDstPriv.ID {
		t.Fatalf("moved blocks mismatch: len=%d err=%v blocks=%+v", len(blocks), err, blocks)
	}
	parts, err := st.ListThreadParticipantIDs(ctx, wsDstPriv.ID, thr.ID)
	if err != nil || len(parts) != 1 || parts[0] != owner.ID {
		t.Fatalf("ListThreadParticipantIDs after move: parts=%v err=%v", parts, err)
	}
	var slWS string
	if err := st.Reader().QueryRowContext(ctx, `SELECT workspace_id FROM share_link WHERE page_id = ?;`, rootPage.ID).Scan(&slWS); err != nil || slWS != wsDstPriv.ID {
		t.Fatalf("share_link workspace_id=%q want %q err=%v", slWS, wsDstPriv.ID, err)
	}

	// Now move to shared destination (exercises NULL owner_member_id ::uuid cast).
	movedShared, err := st.MovePageToWorkspace(ctx, wsDstPriv.ID, wsDstShared.ID, rootPage.ID, owner.ID, now)
	if err != nil {
		t.Fatalf("MovePageToWorkspace -> shared: %v", err)
	}
	if movedShared.WorkspaceID != wsDstShared.ID || movedShared.OwnerMemberID != nil {
		t.Fatalf("expected shared destination to clear owner_member_id, got %+v", movedShared)
	}
}

func TestPGDeleteRestorePurgeCollectionParity(t *testing.T) {
	st, cleanup := openIsolatedPGStore(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now().UTC()

	owner, err := st.CreateUser(ctx, "pg-col@example.com", "hash", "PG Owner", true)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "pg-col-"+owner.ID[:6], "PG Col WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// 1. DeletePageSoft + RestorePage + PurgeExpiredTrash with image block file reference.
	parent, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Parent Doc", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage parent: %v", err)
	}
	child, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &parent.ID, Title: "Child Doc", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage child: %v", err)
	}
	grandchild, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &child.ID, Title: "Grandchild Doc", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage grandchild: %v", err)
	}
	sha := strings.Repeat("c", 64)
	fRec, err := st.CreateFileRecord(ctx, FileRecord{
		WorkspaceID: ws.ID,
		PageID:      &parent.ID,
		UploaderID:  owner.ID,
		Name:        "photo.png",
		MIME:        "image/png",
		SizeBytes:   123,
		SHA256:      sha,
		StorageKey:  "cc/cc/" + sha,
		Status:      "ready",
		CreatedAt:   now,
	})
	if err != nil {
		t.Fatalf("CreateFileRecord: %v", err)
	}
	blkID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := st.InsertBlockTx(ctx, tx, Block{
			ID:          blkID,
			WorkspaceID: ws.ID,
			PageID:      parent.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "image",
			Props:       fmt.Sprintf(`{"file_id":%q}`, fRec.ID),
			PlainText:   "",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			return err
		}
		if _, err := st.AppendBlockRevisionTx(ctx, tx, BlockRevision{
			WorkspaceID: ws.ID, PageID: parent.ID, BlockID: blkID, PageVersion: 1, BlockVersion: 1,
			Op: "insert", BatchID: ids.New(), ActorID: owner.ID, CreatedAt: now.Add(-120 * 24 * time.Hour),
		}); err != nil {
			return err
		}
		_, err := st.AppendBlockRevisionTx(ctx, tx, BlockRevision{
			WorkspaceID: ws.ID, PageID: parent.ID, BlockID: blkID, PageVersion: 2, BlockVersion: 2,
			Op: "update_props", BatchID: ids.New(), ActorID: owner.ID, CreatedAt: now.Add(-119 * 24 * time.Hour),
		})
		return err
	}); err != nil {
		t.Fatalf("InsertBlockTx/AppendBlockRevisionTx: %v", err)
	}

	delTime := now.Add(-60 * 24 * time.Hour)
	// Test detached-child restore on a separate hierarchy to exercise GREATEST(0, depth + delta) on grandchild.
	detParent, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Detached Parent", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage detParent: %v", err)
	}
	detChild, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &detParent.ID, Title: "Detached Child", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage detChild: %v", err)
	}
	detGrand, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &detChild.ID, Title: "Detached Grand", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage detGrand: %v", err)
	}
	if err := st.DeletePageSoft(ctx, ws.ID, detParent.ID, owner.ID, delTime); err != nil {
		t.Fatalf("DeletePageSoft detParent: %v", err)
	}
	restoredChildDetached, err := st.RestorePage(ctx, ws.ID, detChild.ID, owner.ID, now)
	if err != nil || restoredChildDetached.Depth != 0 || restoredChildDetached.ParentPageID != nil {
		t.Fatalf("RestorePage detached child: got=%+v err=%v", restoredChildDetached, err)
	}
	restoredGrand, err := st.GetPageByID(ctx, ws.ID, detGrand.ID)
	if err != nil || restoredGrand.DeletedAt != nil || restoredGrand.Depth != 1 {
		t.Fatalf("expected grandchild restored at depth 1, got=%+v err=%v", restoredGrand, err)
	}

	if err := st.DeletePageSoft(ctx, ws.ID, parent.ID, owner.ID, delTime); err != nil {
		t.Fatalf("DeletePageSoft: %v", err)
	}
	restored, err := st.RestorePage(ctx, ws.ID, parent.ID, owner.ID, now)
	if err != nil || restored.DeletedAt != nil {
		t.Fatalf("RestorePage parent: restored=%+v err=%v", restored, err)
	}
	restoredChild, err := st.GetPageByID(ctx, ws.ID, child.ID)
	if err != nil || restoredChild.DeletedAt != nil {
		t.Fatalf("expected child restored too, got %+v err=%v", restoredChild, err)
	}
	restoredChildGrand, err := st.GetPageByID(ctx, ws.ID, grandchild.ID)
	if err != nil || restoredChildGrand.DeletedAt != nil || restoredChildGrand.Depth != 2 {
		t.Fatalf("expected grandchild restored at depth 2, got %+v err=%v", restoredChildGrand, err)
	}

	if n, err := st.PruneOldRevisions(ctx, now.Add(-90*24*time.Hour)); err != nil || n != 1 {
		t.Fatalf("PruneOldRevisions: n=%d err=%v", n, err)
	}

	// Trash parent subtree again and purge permanently (parent + child + grandchild + detParent = 4 pages).
	if err := st.DeletePageSoft(ctx, ws.ID, parent.ID, owner.ID, delTime); err != nil {
		t.Fatalf("DeletePageSoft 2: %v", err)
	}
	rep, err := st.PurgeExpiredTrash(ctx, now.Add(-30*24*time.Hour))
	if err != nil || rep.PagesPurged != 4 || rep.FilesPurged != 1 {
		t.Fatalf("PurgeExpiredTrash: rep=%+v err=%v", rep, err)
	}

	// 2. CreateProperty + QueryCollectionRows (contains, eq, neq, date sort, status CTE sort) + ListUserAssignedTasks.
	coll, _, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "PG Board",
		RowIDPrefix: "PGB",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	extraProp, err := st.CreateProperty(ctx, ws.ID, coll.ID, "Notes", "text", "{}")
	if err != nil {
		t.Fatalf("CreateProperty: %v", err)
	}
	views, err := st.ListViews(ctx, ws.ID, coll.ID)
	if err != nil || len(views) == 0 || !strings.Contains(views[0].VisiblePropertyIDs, extraProp.ID) {
		t.Fatalf("expected CreateProperty to append %s to view_config.visible_property_ids, got views=%+v err=%v", extraProp.ID, views, err)
	}
	props, err := st.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatalf("ListProperties: %v", err)
	}
	var statusPropID, duePropID, ownerPropID string
	for _, p := range props {
		switch p.Type {
		case "status":
			statusPropID = p.ID
		case "date":
			duePropID = p.ID
		case "person":
			ownerPropID = p.ID
		}
	}
	r1, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, "Alpha Launch", owner.ID, map[string]string{
		statusPropID: `"doing"`,
		duePropID:    `"2026-12-10T00:00:00Z"`,
		ownerPropID:  fmt.Sprintf("%q", owner.ID),
		extraProp.ID: `"needle text"`,
	}, now)
	if err != nil {
		t.Fatalf("CreateCollectionRow r1: %v", err)
	}
	if _, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, "Beta Review", owner.ID, map[string]string{
		statusPropID: `"todo"`,
	}, now); err != nil {
		t.Fatalf("CreateCollectionRow r2: %v", err)
	}

	qDate, err := st.QueryCollectionRows(ctx, QueryCollectionRowsInput{
		WorkspaceID:    ws.ID,
		CollectionID:   coll.ID,
		SortKind:       "date",
		SortPropertyID: duePropID,
		SortDir:        "asc",
		Limit:          1,
	})
	if err != nil || len(qDate.Rows) != 1 || qDate.Rows[0].Page.ID != r1.Page.ID || !qDate.HasMore {
		t.Fatalf("QueryCollectionRows date page1: res=%+v err=%v", qDate, err)
	}
	qDatePage2, err := st.QueryCollectionRows(ctx, QueryCollectionRowsInput{
		WorkspaceID:    ws.ID,
		CollectionID:   coll.ID,
		SortKind:       "date",
		SortPropertyID: duePropID,
		SortDir:        "asc",
		Limit:          1,
		Cursor:         qDate.NextCursor,
	})
	if err != nil || len(qDatePage2.Rows) != 1 {
		t.Fatalf("QueryCollectionRows date page2: res=%+v err=%v", qDatePage2, err)
	}

	qFilter, err := st.QueryCollectionRows(ctx, QueryCollectionRowsInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		SavedFilters: []CollectionFilterRule{
			{PropertyID: extraProp.ID, PropertyType: "text", Op: "contains", Value: "needle"},
			{PropertyID: "title", PropertyType: "title", Op: "contains", Value: "alpha"},
			{PropertyID: statusPropID, PropertyType: "status", Op: "neq", Value: "done"},
		},
		SortKind:        "status",
		SortPropertyID:  statusPropID,
		GroupPropertyID: statusPropID,
	})
	if err != nil || len(qFilter.Rows) != 1 || qFilter.Rows[0].Page.ID != r1.Page.ID {
		t.Fatalf("QueryCollectionRows filter+status: res=%+v err=%v", qFilter, err)
	}

	tasks, err := st.ListUserAssignedTasks(ctx, ws.ID, owner.ID, 10)
	if err != nil || len(tasks) != 1 || tasks[0].DueDate == "" {
		t.Fatalf("ListUserAssignedTasks: tasks=%+v err=%v", tasks, err)
	}
}

func TestPGAuditRetentionAndConcurrentAppendChain(t *testing.T) {
	st, cleanup := openIsolatedPGStore(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	u, err := st.CreateUser(ctx, "pg-audit@example.com", "hash", "PG Auditor", true)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "pg-aud-"+u.ID[:6], "PG Audit WS", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	oldPrune := now.Add(-410 * 24 * time.Hour)
	oldPseudo := now.Add(-120 * 24 * time.Hour)
	recent := now.Add(-10 * 24 * time.Hour)

	if _, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
		WorkspaceID: ws.ID, ActorID: u.ID, Action: "login_success", TargetType: "user", TargetID: u.ID,
		IP: "198.51.100.12", UserAgent: "PGAgent", Metadata: `{"email":"a@example.com"}`, CreatedAt: oldPrune,
	}); err != nil {
		t.Fatalf("AppendAuditEvent 1: %v", err)
	}
	e2, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
		WorkspaceID: ws.ID, ActorID: u.ID, Action: "invite_create", TargetType: "invite", TargetID: "inv-1",
		IP: "2001:db8:abcd:1::5", UserAgent: "PGAgent2", Metadata: `{"email":"b@example.com","role":"member"}`, CreatedAt: oldPseudo,
	})
	if err != nil {
		t.Fatalf("AppendAuditEvent 2: %v", err)
	}
	e3, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
		WorkspaceID: ws.ID, ActorID: u.ID, Action: "page_create", TargetType: "page", TargetID: "p-1",
		IP: "10.0.0.5", UserAgent: "PGAgent3", Metadata: `{"title":"Keep"}`, CreatedAt: recent,
	})
	if err != nil {
		t.Fatalf("AppendAuditEvent 3: %v", err)
	}

	// Tamper attempts MUST still fail on PostgreSQL triggers.
	if _, err := st.Writer().ExecContext(ctx, `UPDATE audit_event SET action = 'tampered' WHERE id = ?;`, e3.ID); err == nil {
		t.Fatalf("expected PG audit_event_no_update trigger to reject action mutation")
	}
	if _, err := st.Writer().ExecContext(ctx, `DELETE FROM audit_event WHERE id = ?;`, e3.ID); err == nil {
		t.Fatalf("expected PG audit_event_no_delete trigger to reject uncheckpointed delete")
	}

	ret, err := st.PruneAndPseudonymizeAuditEvents(ctx, now.Add(-90*24*time.Hour), now.Add(-400*24*time.Hour))
	if err != nil {
		t.Fatalf("PruneAndPseudonymizeAuditEvents on PG: %v", err)
	}
	if ret.Pruned != 1 || ret.Pseudonymized != 1 {
		t.Fatalf("expected pruned=1 pseudo=1, got %+v", ret)
	}
	ok, err := st.VerifyAuditChain(ctx)
	if err != nil || !ok {
		t.Fatalf("VerifyAuditChain after PG retention: ok=%v err=%v", ok, err)
	}

	evts, err := st.ListAuditEvents(ctx, ws.ID, 10, 0)
	if err != nil || len(evts) != 2 {
		t.Fatalf("ListAuditEvents: len=%d err=%v", len(evts), err)
	}
	var gotE2 AuditEvent
	for _, ev := range evts {
		if ev.ID == e2.ID {
			gotE2 = ev
		}
	}
	if gotE2.ActorID != "" || gotE2.IP != "" || gotE2.UserAgent != "" || gotE2.TargetID != "redacted" || strings.Contains(gotE2.Metadata, "b@example.com") {
		t.Fatalf("expected e2 PII scrubbed on PG, got %+v", gotE2)
	}

	// Concurrent appends on PG must serialize via pg_advisory_xact_lock without forking prev_hash.
	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, aerr := st.AppendAuditEvent(ctx, nil, AuditEventInput{
				WorkspaceID: ws.ID,
				ActorID:     u.ID,
				Action:      "concurrent_op",
				TargetType:  "page",
				TargetID:    fmt.Sprintf("p-%d", idx),
				Metadata:    fmt.Sprintf(`{"idx":%d}`, idx),
			})
			if aerr != nil {
				errs <- aerr
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for aerr := range errs {
		t.Fatalf("concurrent AppendAuditEvent failed: %v", aerr)
	}

	ok, err = st.VerifyAuditChain(ctx)
	if err != nil || !ok {
		t.Fatalf("VerifyAuditChain after %d concurrent PG appends: ok=%v err=%v", workers, ok, err)
	}
}

func TestPGAndSQLiteOptimisticConcurrency(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		tmp := t.TempDir()
		ctx := context.Background()
		st, err := Open(ctx, tmp, filepath.Join(tmp, "occ.db"), Options{NoLock: true})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		runOptimisticConcurrencyAssertions(t, st, false)
	})

	t.Run("postgres", func(t *testing.T) {
		if strings.TrimSpace(os.Getenv("METIS_TEST_PG_DSN")) == "" {
			t.Skip("METIS_TEST_PG_DSN is not set")
		}
		st, cleanup := openIsolatedPGStore(t)
		defer cleanup()
		runOptimisticConcurrencyAssertions(t, st, true)
	})
}

func runOptimisticConcurrencyAssertions(t *testing.T, st *Store, concurrentPG bool) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()

	u, err := st.CreateUser(ctx, "occ-"+ids.New()[:6]+"@example.com", "hash", "OCC", true)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "occ-"+ids.New()[:6], "OCC WS", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	coll, hostPg, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID: ws.ID, Name: "OCC DB", RowIDPrefix: "OCC", CreatedBy: u.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	props, err := st.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatalf("ListProperties: %v", err)
	}
	var textPropID string
	for _, p := range props {
		if p.Type != "title" {
			textPropID = p.ID
			break
		}
	}
	row, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, "Row 1", u.ID, nil, now)
	if err != nil {
		t.Fatalf("CreateCollectionRow: %v", err)
	}

	// Seed row_values cell at version 1.
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		sVal := "v1"
		ver, err := st.UpsertRowCellValueTx(ctx, tx, ws.ID, row.Page.ID, textPropID, `"v1"`, &sVal, nil, nil, 0, "", u.ID, now)
		if err != nil || ver != 1 {
			return fmt.Errorf("seed UpsertRowCellValueTx: ver=%d err=%w", ver, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if concurrentPG {
		// Race 2 concurrent PG transactions against BumpPageVersionTx(expected=1) and UpsertRowCellValueTx(expected=1).
		// Exactly ONE must succeed and ONE must fail with ErrConflict (never silent overwrite!).
		raceTwo := func(fn func(tx *sql.Tx) error) {
			var wg sync.WaitGroup
			results := make(chan error, 2)
			barrier := make(chan struct{})
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-barrier
					results <- st.WithTx(ctx, fn)
				}()
			}
			close(barrier)
			wg.Wait()
			close(results)
			var okCount, conflictCount int
			for rerr := range results {
				switch {
				case rerr == nil:
					okCount++
				case errors.Is(rerr, ErrConflict):
					conflictCount++
				default:
					t.Fatalf("unexpected concurrent error: %v", rerr)
				}
			}
			if okCount != 1 || conflictCount != 1 {
				t.Fatalf("expected 1 success + 1 ErrConflict, got ok=%d conflict=%d", okCount, conflictCount)
			}
		}

		expectedPageVer := int64(hostPg.Version)
		raceTwo(func(tx *sql.Tx) error {
			_, err := st.BumpPageVersionTx(ctx, tx, ws.ID, hostPg.ID, u.ID, &expectedPageVer, now)
			return err
		})
		raceTwo(func(tx *sql.Tx) error {
			sVal := "race"
			_, err := st.UpsertRowCellValueTx(ctx, tx, ws.ID, row.Page.ID, textPropID, `"race"`, &sVal, nil, nil, 1, "", u.ID, now)
			return err
		})
	} else {
		// Sequential conflict checks on SQLite.
		staleVer := int64(hostPg.Version)
		if err := st.WithTx(ctx, func(tx *sql.Tx) error {
			nv, err := st.BumpPageVersionTx(ctx, tx, ws.ID, hostPg.ID, u.ID, &staleVer, now)
			if err != nil || nv != staleVer+1 {
				t.Fatalf("first BumpPageVersionTx: nv=%d err=%v", nv, err)
			}
			_, err = st.BumpPageVersionTx(ctx, tx, ws.ID, hostPg.ID, u.ID, &staleVer, now)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("expected ErrConflict on stale BumpPageVersionTx, got %v", err)
			}
			sVal := "v2"
			cv, err := st.UpsertRowCellValueTx(ctx, tx, ws.ID, row.Page.ID, textPropID, `"v2"`, &sVal, nil, nil, 1, "", u.ID, now)
			if err != nil || cv != 2 {
				t.Fatalf("first UpsertRowCellValueTx: cv=%d err=%v", cv, err)
			}
			_, err = st.UpsertRowCellValueTx(ctx, tx, ws.ID, row.Page.ID, textPropID, `"v3"`, &sVal, nil, nil, 1, "", u.ID, now)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("expected ErrConflict on stale UpsertRowCellValueTx, got %v", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMigration0006PreservesTeamspaceOwnerPrivacyAndAcceptsLegacyChecksum(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "pre0006.db")

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open sqlite: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
		PRAGMA foreign_keys = ON;
		CREATE TABLE schema_migration (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			checksum   TEXT NOT NULL,
			applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		);
	`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("create schema_migration: %v", err)
	}

	mFiles, err := loadEmbeddedSQLiteMigrations()
	if err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	for _, m := range mFiles {
		if m.version >= 6 {
			continue
		}
		if _, err := rawDB.ExecContext(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(ctx, m.content); err != nil {
			_ = rawDB.Close()
			t.Fatalf("apply migration %d: %v", m.version, err)
		}
		if _, err := rawDB.ExecContext(ctx, "INSERT INTO schema_migration (version, name, checksum) VALUES (?, ?, ?);", m.version, m.name, m.checksum); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
	}
	if _, err := rawDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}

	// Seed pre-0006 teamspace + two owners:
	// 1) User A has both workspace membership and teamspace membership.
	// 2) User B has only teamspace membership.
	wsID, tsID := ids.New(), ids.New()
	uAID, uBID := ids.New(), ids.New()
	mAWsID, mATsID, mBTsID := ids.New(), ids.New(), ids.New()
	pAID, pBID := ids.New(), ids.New()
	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{"INSERT INTO app_user (id, email, password_hash, display_name) VALUES (?, 'a@example.com', 'h', 'User A')", []any{uAID}},
		{"INSERT INTO app_user (id, email, password_hash, display_name) VALUES (?, 'b@example.com', 'h', 'User B')", []any{uBID}},
		{"INSERT INTO workspace (id, slug, name, owner_user_id) VALUES (?, 'ws', 'WS', ?)", []any{wsID, uAID}},
		{"INSERT INTO teamspace (id, workspace_id, slug, name) VALUES (?, ?, 'ts', 'TS')", []any{tsID, wsID}},
		{"INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role) VALUES (?, ?, NULL, ?, 'owner')", []any{mAWsID, wsID, uAID}},
		{"INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role) VALUES (?, ?, ?, ?, 'admin')", []any{mATsID, wsID, tsID, uAID}},
		{"INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role) VALUES (?, ?, ?, ?, 'editor')", []any{mBTsID, wsID, tsID, uBID}},
		{"INSERT INTO page (id, workspace_id, teamspace_id, owner_member_id, kind, title, slug, depth, restricted, order_key, version, created_by, updated_by) VALUES (?, ?, ?, ?, 'doc', 'A Private', 'a-private', 0, 0, 'a0', 1, ?, ?)", []any{pAID, wsID, tsID, mATsID, uAID, uAID}},
		{"INSERT INTO page (id, workspace_id, teamspace_id, owner_member_id, kind, title, slug, depth, restricted, order_key, version, created_by, updated_by) VALUES (?, ?, ?, ?, 'doc', 'B Private', 'b-private', 0, 0, 'a1', 1, ?, ?)", []any{pBID, wsID, tsID, mBTsID, uBID, uBID}},
	} {
		if _, err := rawDB.ExecContext(ctx, stmt.q, stmt.args...); err != nil {
			_ = rawDB.Close()
			t.Fatalf("seed SQL %s: %v", stmt.q, err)
		}
	}
	_ = rawDB.Close()

	st, err := Open(ctx, tmp, dbPath, Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open (migrate 0006+): %v", err)
	}
	pA, err := st.GetPageByID(ctx, wsID, pAID)
	if err != nil || pA.OwnerMemberID == nil || *pA.OwnerMemberID != mAWsID {
		_ = st.Close()
		t.Fatalf("page A should remap owner_member_id to workspace membership %q, got owner=%v err=%v", mAWsID, pA.OwnerMemberID, err)
	}
	pB, err := st.GetPageByID(ctx, wsID, pBID)
	if err != nil || pB.OwnerMemberID != nil || !pB.Restricted {
		_ = st.Close()
		t.Fatalf("page B without workspace membership should be restricted=true with nil owner_member_id, got owner=%v restricted=%v err=%v", pB.OwnerMemberID, pB.Restricted, err)
	}
	acls, err := st.ListPageACL(ctx, wsID, pBID)
	if err != nil || len(acls) != 1 || acls[0].UserID != uBID || acls[0].Role != "full" {
		_ = st.Close()
		t.Fatalf("page B should have explicit full ACL for User B, got %+v err=%v", acls, err)
	}
	_ = st.Close()

	// Verify exact legacy v6 checksum passes both Open and VerifyMigrationChecksums,
	// whereas an arbitrary tampered checksum fails closed.
	legacyDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacyDB.ExecContext(ctx, "UPDATE schema_migration SET checksum = ? WHERE version = 6;", legacyMigrationChecksums[".sqlite.sql"][6]); err != nil {
		_ = legacyDB.Close()
		t.Fatal(err)
	}
	_ = legacyDB.Close()

	stLegacy, err := Open(ctx, tmp, dbPath, Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open with legacy v6 checksum failed: %v", err)
	}
	if err := stLegacy.VerifyMigrationChecksums(ctx); err != nil {
		_ = stLegacy.Close()
		t.Fatalf("VerifyMigrationChecksums with legacy v6 checksum failed: %v", err)
	}
	_ = stLegacy.Close()

	tamperDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tamperDB.ExecContext(ctx, "UPDATE schema_migration SET checksum = 'deadbeef' WHERE version = 6;"); err != nil {
		_ = tamperDB.Close()
		t.Fatal(err)
	}
	_ = tamperDB.Close()

	if badSt, err := Open(ctx, tmp, dbPath, Options{NoLock: true}); err == nil {
		_ = badSt.Close()
		t.Fatal("expected tampered v6 checksum to fail Open")
	}
}
