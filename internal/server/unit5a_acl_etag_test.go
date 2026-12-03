package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestCrossWorkspaceMoveDescendantACLGuard(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, _, _ := loginTestUser(t, env, "alice-mv@example.com", "Alice", "StrongPass!1234")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "bob-mv@example.com", "Bob", "StrongPass!1234")

	wsSrc, err := env.store.CreateWorkspaceWithKind(ctx, "src-ws", "Source WS", alice.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, wsSrc.ID, bob.ID, "member", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}
	wsDst, err := env.store.CreateWorkspaceWithKind(ctx, "dst-ws", "Dest WS", alice.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, wsDst.ID, bob.ID, "member", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// Alice grants Bob full access on an open parent page, with a restricted child underneath.
	parent, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: wsSrc.ID,
		Title:       "Bob Full Parent",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, wsSrc.ID, parent.ID, bob.ID, "full", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}
	secretChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  wsSrc.ID,
		ParentPageID: &parent.ID,
		Title:        "Alice Restricted Secret Child",
		Restricted:   true,
		CreatedBy:    alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Bob tries to move Parent (plus rename in same PATCH) into wsDst -> MUST get 403 and zero partial title change.
	recDenied := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+parent.ID, bobCookies, bobCSRF, map[string]any{
		"title":        "Hijacked Title",
		"workspace_id": wsDst.ID,
	})
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 moving parent with restricted child, got %d body=%s", recDenied.Code, recDenied.Body.String())
	}
	gotParent, err := env.store.GetPageByID(ctx, wsSrc.ID, parent.ID)
	if err != nil || gotParent.WorkspaceID != wsSrc.ID || gotParent.Title != "Bob Full Parent" {
		t.Fatalf("parent mutated or moved despite 403: pg=%+v err=%v", gotParent, err)
	}
	gotChild, err := env.store.GetPageByID(ctx, wsSrc.ID, secretChild.ID)
	if err != nil || gotChild.WorkspaceID != wsSrc.ID {
		t.Fatalf("restricted child left source workspace despite 403: pg=%+v err=%v", gotChild, err)
	}

	// 2. Soft-delete secretChild: Bob MUST still get 403 and soft-deleted child stays in wsSrc.
	if err := env.store.DeletePageSoft(ctx, wsSrc.ID, secretChild.ID, alice.ID, env.now); err != nil {
		t.Fatal(err)
	}
	recDeniedDeleted := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+parent.ID, bobCookies, bobCSRF, map[string]any{
		"workspace_id": wsDst.ID,
	})
	if recDeniedDeleted.Code != http.StatusForbidden {
		t.Fatalf("expected 403 moving parent with soft-deleted restricted child, got %d body=%s", recDeniedDeleted.Code, recDeniedDeleted.Body.String())
	}
	if _, err := env.store.GetPageByID(ctx, wsSrc.ID, secretChild.ID); err != nil {
		t.Fatalf("expected soft-deleted child to remain in wsSrc: %v", err)
	}

	// 3. Un-restricted child carrying narrower explicit page_acl for Bob (`view`) MUST also block cross-workspace move.
	parent2, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: wsSrc.ID,
		Title:       "Parent With Narrow Child",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, wsSrc.ID, parent2.ID, bob.ID, "full", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}
	narrowChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  wsSrc.ID,
		ParentPageID: &parent2.ID,
		Title:        "View Only Child",
		CreatedBy:    alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, wsSrc.ID, narrowChild.ID, bob.ID, "view", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}
	recNarrow := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+parent2.ID, bobCookies, bobCSRF, map[string]any{
		"workspace_id": wsDst.ID,
	})
	if recNarrow.Code != http.StatusForbidden {
		t.Fatalf("expected 403 moving parent with narrower page_acl child, got %d body=%s", recNarrow.Code, recNarrow.Body.String())
	}

	// 4. Source workspace owner Alice can cleanly move Parent2 (including narrowChild) across workspaces.
	if _, err := env.store.MovePageToWorkspace(ctx, wsSrc.ID, wsDst.ID, parent2.ID, alice.ID, env.now); err != nil {
		t.Fatalf("expected source owner Alice move to succeed, got %v", err)
	}
}

func TestCollectionViewsAndRowsAPIPerRowACL(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, _, _ := loginTestUser(t, env, "coll-owner@example.com", "Coll Owner", "StrongPass!1234")
	member, memCookies, _ := loginTestUser(t, env, "coll-mem@example.com", "Coll Member", "StrongPass!1234")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "coll-acl-ws", "Collection ACL WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, ws.ID, member.ID, "member", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}

	coll, hostPage, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Roadmap",
		RowIDPrefix: "RMP",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	props, err := env.server.dbViewSvc.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	var statusPropID string
	for _, pr := range props {
		if pr.Type == "status" {
			statusPropID = pr.ID
			break
		}
	}

	mkRow := func(title, status string) store.CollectionRow {
		r, rerr := env.server.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
			WorkspaceID:  ws.ID,
			CollectionID: coll.ID,
			Title:        title,
			ActorID:      owner.ID,
			InitialValues: map[string]json.RawMessage{
				statusPropID: json.RawMessage(`"` + status + `"`),
			},
		})
		if rerr != nil {
			t.Fatal(rerr)
		}
		return r
	}

	_ = mkRow("Public Visible Row", "todo")
	restrictedRow := mkRow("Secret Restricted Row", "todo")
	noneRow := mkRow("Denied RoleNone Row", "doing")

	restrictTrue := true
	if _, err := env.store.UpdatePageShareSettings(ctx, ws.ID, restrictedRow.Page.ID, nil, false, &restrictTrue, nil, env.now); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, noneRow.Page.ID, member.ID, "none", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}

	getAsMember := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, base+path, nil)
		for _, c := range memCookies {
			req.AddCookie(c)
		}
		return env.serve(req)
	}

	// 1. JSON Rows API excludes restricted and role=none rows from rows & total_count.
	recAPI := getAsMember("/api/v1/collections/" + coll.ID + "/rows")
	if recAPI.Code != http.StatusOK {
		t.Fatalf("GET collection rows API: got %d body=%s", recAPI.Code, recAPI.Body.String())
	}
	var rowsResp struct {
		Rows []struct {
			PageID string `json:"page_id"`
			Title  string `json:"title"`
		} `json:"rows"`
		TotalCount int `json:"total_count"`
	}
	if err := json.Unmarshal(recAPI.Body.Bytes(), &rowsResp); err != nil {
		t.Fatal(err)
	}
	if rowsResp.TotalCount != 1 || len(rowsResp.Rows) != 1 || rowsResp.Rows[0].Title != "Public Visible Row" {
		t.Fatalf("expected only Public Visible Row (total=1), got %+v", rowsResp)
	}

	// 2. HTML Table, Board, and List views omit hidden rows cleanly.
	for _, viewSlug := range []string{"table", "board", "list"} {
		recHTML := getAsMember(fmt.Sprintf("/w/%s/p/%s?view=%s", ws.Slug, hostPage.ID, viewSlug))
		if recHTML.Code != http.StatusOK {
			t.Fatalf("GET view=%s: got %d", viewSlug, recHTML.Code)
		}
		body := recHTML.Body.String()
		if !strings.Contains(body, "Public Visible Row") {
			t.Fatalf("view=%s missing Public Visible Row", viewSlug)
		}
		if strings.Contains(body, "Secret Restricted Row") || strings.Contains(body, "Denied RoleNone Row") {
			t.Fatalf("view=%s leaked denied/restricted row in HTML", viewSlug)
		}
	}

	// 3. Direct navigation to restricted row returns 403.
	recDirect := getAsMember(fmt.Sprintf("/w/%s/p/%s", ws.Slug, restrictedRow.Page.ID))
	if recDirect.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on direct restricted row navigation, got %d", recDirect.Code)
	}
}

func TestRevocationMetadataLeaks(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "rev-owner@example.com", "Rev Owner", "StrongPass!1234")
	member, memCookies, memCSRF := loginTestUser(t, env, "rev-mem@example.com", "Rev Member", "StrongPass!1234")
	watcher, watcherCookies, watcherCSRF := loginTestUser(t, env, "rev-watch@example.com", "Rev Watcher", "StrongPass!1234")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "rev-ws", "Revocation WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	var watcherMem store.Membership
	for _, uid := range []string{member.ID, watcher.ID} {
		m, merr := env.store.UpsertWorkspaceMembership(ctx, ws.ID, uid, "member", owner.ID, env.now)
		if merr != nil {
			t.Fatal(merr)
		}
		if uid == watcher.ID {
			watcherMem = m
		}
	}

	secretTitle := "TopSecret M&A Acquisition Memo"
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       secretTitle,
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Member favorites pg; Watcher watches pg.
	if _, err := env.store.SetPageFavorite(ctx, member.ID, ws.ID, pg.ID, true, env.now); err != nil {
		t.Fatal(err)
	}
	recWatch := doAuthedJSON(env, http.MethodPut, base+"/api/v1/pages/"+pg.ID+"/watch", watcherCookies, watcherCSRF, nil)
	if recWatch.Code != http.StatusOK {
		t.Fatalf("watch page: got %d body=%s", recWatch.Code, recWatch.Body.String())
	}

	// Owner restricts pg without granting member or watcher.
	restrictTrue := true
	if _, err := env.store.UpdatePageShareSettings(ctx, ws.ID, pg.ID, nil, false, &restrictTrue, nil, env.now); err != nil {
		t.Fatal(err)
	}

	// 1. Restricted favorite title MUST NOT leak on Home, Search, Trash, or Settings shells.
	for _, shellPath := range []string{"/home", "/search", "/trash", "/settings/account"} {
		req := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+shellPath, nil)
		for _, c := range memCookies {
			req.AddCookie(c)
		}
		rec := env.serve(req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: got %d", shellPath, rec.Code)
		}
		if strings.Contains(rec.Body.String(), secretTitle) {
			t.Fatalf("revoked favorite title %q leaked on %s", secretTitle, shellPath)
		}
	}

	// 2. Page-edit ops MUST NOT notify revoked watcher and MUST prune stale page_watch.
	opBody, _ := json.Marshal(map[string]any{
		"base_version": pg.Version,
		"ops": []map[string]any{{
			"op_id":    ids.New(),
			"kind":     "insert_block",
			"block_id": ids.New(),
			"type":     block.TypeParagraph,
			"props":    map[string]any{"text": []map[string]any{{"t": "text", "v": "Secret update"}}},
		}},
	})
	recOp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{
		"Idempotency-Key": ids.New(),
	}, opBody)
	if recOp.Code != http.StatusOK {
		t.Fatalf("owner edit ops: got %d body=%s", recOp.Code, recOp.Body.String())
	}
	var watchNotifs int
	_ = env.store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE workspace_id = ? AND user_id = ?;`, ws.ID, watcher.ID).Scan(&watchNotifs)
	if watchNotifs != 0 {
		t.Fatalf("expected 0 notifications for revoked watcher after edit, got %d", watchNotifs)
	}
	remainingWatchers, err := env.store.ListPageWatchers(ctx, ws.ID, pg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(remainingWatchers) != 0 {
		t.Fatalf("expected stale watcher to be pruned, remaining=%v", remainingWatchers)
	}

	// 3. Re-add watch on an open page, then remove watcher from workspace -> watch row deleted immediately.
	openPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Open Watch Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.WatchPage(ctx, ws.ID, openPg.ID, watcher.ID, env.now); err != nil {
		t.Fatal(err)
	}
	recDelMem := doAuthedJSON(env, http.MethodDelete, fmt.Sprintf("%s/api/v1/workspaces/%s/members/%s", base, ws.ID, watcherMem.ID), ownerCookies, ownerCSRF, nil)
	if recDelMem.Code != http.StatusNoContent && recDelMem.Code != http.StatusOK {
		t.Fatalf("remove watcher member: got %d body=%s", recDelMem.Code, recDelMem.Body.String())
	}
	if watching, err := env.store.IsWatchingPage(ctx, ws.ID, openPg.ID, watcher.ID); err != nil || watching {
		t.Fatalf("expected watch deleted when member removed from workspace, watching=%v err=%v", watching, err)
	}
	_ = memCSRF
}

func TestETagDurabilityCollectionCommentRecentsCSRFAndRender500(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "etag-owner@example.com", "ETag Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "etag-ws", "ETag WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	doc1, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Doc One", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	doc2, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Doc Two", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	coll, hostPage, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "ETag Collection",
		RowIDPrefix: "ETG",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	props, err := env.server.dbViewSvc.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	var notesPropID string
	for _, pr := range props {
		if pr.Name == "Status" {
			notesPropID = pr.ID
		}
	}
	rowRes, err := env.server.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		Title:        "Row One",
		ActorID:      owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	getPage := func(srv *Server, c []*http.Cookie, pageID, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pageID, nil)
		for _, ck := range c {
			req.AddCookie(ck)
		}
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Fresh replica Server shares exact same durable ETag (no process-local rev mismatch) and returns 304.
	rec1 := getPage(env.server, cookies, doc1.ID, "")
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET doc1: got %d", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")
	if etag1 == "" {
		t.Fatal("missing ETag header")
	}
	replicaCfg := config.DefaultConfig()
	replicaCfg.Mode = config.ModeServer
	replicaCfg.BaseURL = base
	replicaCfg.DataDir = filepath.Dir(env.store.DBPath())
	replicaCfg.DBURL = env.store.DBPath()
	replicaCfg.SecretKey = "0123456789abcdef0123456789abcdef"
	replica2, err := New(Deps{
		Config:  replicaCfg,
		Store:   env.store,
		Auth:    env.auth,
		Audit:   env.audit,
		View:    env.view,
		Jobs:    env.jobs,
		Mailer:  env.mailer,
		Metrics: env.metrics,
		Logger:  env.logger,
		Build:   "test-build-1",
		Now: func() time.Time {
			env.nowMu.Lock()
			defer env.nowMu.Unlock()
			return env.now
		},
	})
	if err != nil {
		t.Fatalf("New replica2: %v", err)
	}
	if recReplica304 := getPage(replica2, cookies, doc1.ID, etag1); recReplica304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 from fresh replica Server with identical durable ETag %s, got %d (replica ETag=%s)",
			etag1, recReplica304.Code, recReplica304.Header().Get("ETag"))
	}

	// 2. recordPageVisitAsync STILL fires when returning 304 Not Modified!
	// First load doc2 and flush so doc2 is in Quick-Find Recents; second load gets stable ETag.
	if recWarm := getPage(env.server, cookies, doc2.ID, ""); recWarm.Code != http.StatusOK {
		t.Fatalf("warm GET doc2: got %d", recWarm.Code)
	}
	if err := env.server.flushUserPageVisits(ctx, owner.ID); err != nil {
		t.Fatal(err)
	}
	recDoc2 := getPage(env.server, cookies, doc2.ID, "")
	if recDoc2.Code != http.StatusOK {
		t.Fatalf("GET doc2: got %d", recDoc2.Code)
	}
	etagDoc2 := recDoc2.Header().Get("ETag")
	if err := env.server.flushUserPageVisits(ctx, owner.ID); err != nil {
		t.Fatal(err)
	}
	beforeRecents, err := env.store.ListRecentPages(ctx, owner.ID, ws.ID, 6)
	if err != nil {
		t.Fatal(err)
	}
	var beforeOpenedAt time.Time
	for _, rp := range beforeRecents {
		if rp.ID == doc2.ID && rp.LastOpenedAt != nil {
			beforeOpenedAt = *rp.LastOpenedAt
		}
	}
	env.advance(2 * time.Second)
	if rec304 := getPage(env.server, cookies, doc2.ID, etagDoc2); rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 on doc2, got %d", rec304.Code)
	}
	if err := env.server.flushUserPageVisits(ctx, owner.ID); err != nil {
		t.Fatal(err)
	}
	afterRecents, err := env.store.ListRecentPages(ctx, owner.ID, ws.ID, 6)
	if err != nil {
		t.Fatal(err)
	}
	var afterOpenedAt time.Time
	for _, rp := range afterRecents {
		if rp.ID == doc2.ID && rp.LastOpenedAt != nil {
			afterOpenedAt = *rp.LastOpenedAt
		}
	}
	if !afterOpenedAt.After(beforeOpenedAt) {
		t.Fatalf("expected doc2 LastOpenedAt to advance on 304 Not Modified: before=%v after=%v", beforeOpenedAt, afterOpenedAt)
	}

	// 3. Adding a comment invalidates doc1 ETag even across replicas.
	recComment := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+doc1.ID+"/threads", cookies, csrf, map[string]any{
		"text": "Fresh durable comment",
	})
	if recComment.Code != http.StatusCreated {
		t.Fatalf("create thread: got %d body=%s", recComment.Code, recComment.Body.String())
	}
	recAfterComment := getPage(replica2, cookies, doc1.ID, etag1)
	if recAfterComment.Code != http.StatusOK || recAfterComment.Header().Get("ETag") == etag1 {
		t.Fatalf("expected 200 and updated ETag after comment, got code=%d newETag=%s oldETag=%s",
			recAfterComment.Code, recAfterComment.Header().Get("ETag"), etag1)
	}

	// 4. Collection SetRowValues (JSON PATCH + no-JS POST form) invalidates host collection ETag.
	recColl1 := getPage(env.server, cookies, hostPage.ID, "")
	if recColl1.Code != http.StatusOK {
		t.Fatalf("GET collection page: got %d", recColl1.Code)
	}
	collETag1 := recColl1.Header().Get("ETag")
	recPatchVal := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/rows/"+rowRes.Page.ID+"/values", cookies, csrf, map[string]any{
		"values": []map[string]any{
			{"property_id": notesPropID, "value": "doing"},
		},
	})
	if recPatchVal.Code != http.StatusOK {
		t.Fatalf("PATCH row values: got %d body=%s", recPatchVal.Code, recPatchVal.Body.String())
	}
	recColl2 := getPage(replica2, cookies, hostPage.ID, collETag1)
	if recColl2.Code != http.StatusOK || recColl2.Header().Get("ETag") == collETag1 {
		t.Fatalf("expected host collection ETag to bust after JSON SetRowValues, code=%d old=%s new=%s",
			recColl2.Code, collETag1, recColl2.Header().Get("ETag"))
	}
	collETag2 := recColl2.Header().Get("ETag")

	form := url.Values{}
	form.Set("csrf_token", csrf)
	form.Set("prop_"+notesPropID, "done")
	recFormVal := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/p/"+rowRes.Page.ID+"/values", cookies, form)
	if recFormVal.Code != http.StatusSeeOther {
		t.Fatalf("POST row values form: got %d body=%s", recFormVal.Code, recFormVal.Body.String())
	}
	recColl3 := getPage(replica2, cookies, hostPage.ID, collETag2)
	if recColl3.Code != http.StatusOK || recColl3.Header().Get("ETag") == collETag2 {
		t.Fatalf("expected host collection ETag to bust after form SetRowValues, code=%d old=%s new=%s",
			recColl3.Code, collETag2, recColl3.Header().Get("ETag"))
	}

	// 5. Rotating CSRF / re-login session invalidates ETag so stale pre-login ETag cannot return old CSRF token.
	currentETagDoc1 := recAfterComment.Header().Get("ETag")
	rawTokNew, sessNew, err := env.auth.CreateSession(ctx, owner, &ws.ID, "TestUA", "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	csrfNew, err := auth.GenerateCSRFToken([]byte("0123456789abcdef0123456789abcdef"), sessNew.ID)
	if err != nil {
		t.Fatalf("GenerateCSRFToken: %v", err)
	}
	cookiesNew := []*http.Cookie{
		{Name: auth.SessionCookieName, Value: rawTokNew},
		{Name: auth.CSRFCookieName, Value: csrfNew},
	}
	recRelogin := getPage(env.server, cookiesNew, doc1.ID, currentETagDoc1)
	if recRelogin.Code != http.StatusOK || recRelogin.Header().Get("ETag") == currentETagDoc1 {
		t.Fatalf("expected ETag to invalidate on new session/CSRF login, code=%d old=%s new=%s",
			recRelogin.Code, currentETagDoc1, recRelogin.Header().Get("ETag"))
	}

	// 6. Template render 500 failure clears ETag and sets Cache-Control: no-store.
	rec500 := httptest.NewRecorder()
	rec500.Header().Set("ETag", `"stale-etag"`)
	_ = env.view.Render(rec500, http.StatusOK, "page", "invalid-template-data")
	if rec500.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on template execution failure, got %d", rec500.Code)
	}
	if rec500.Header().Get("ETag") != "" {
		t.Fatalf("expected empty ETag on 500 render error, got %q", rec500.Header().Get("ETag"))
	}
	if rec500.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on 500 render error, got %q", rec500.Header().Get("Cache-Control"))
	}
}

func TestAPIPagePatchNoOpMoveAndDuplicateCollectionAndUploadCleanup(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "dup-owner@example.com", "Dup Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "dup-ws", "Dup WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	parent, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Parent", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	c1, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &parent.ID, Title: "Child 1", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	c2, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &parent.ID, Title: "Child 2", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	// 1. PATCH with unchanged parent_page_id & omitted after_page_id does NOT reorder c1 past c2.
	recPatch := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+c1.ID, cookies, csrf, map[string]any{
		"title":          "Child 1 Renamed",
		"parent_page_id": parent.ID,
	})
	if recPatch.Code != http.StatusOK {
		t.Fatalf("PATCH c1 unchanged parent: got %d body=%s", recPatch.Code, recPatch.Body.String())
	}
	c1After, err := env.store.GetPageByID(ctx, ws.ID, c1.ID)
	if err != nil || c1After.OrderKey != c1.OrderKey {
		t.Fatalf("expected unchanged OrderKey %q after no-op parent_page_id PATCH, got %q (err=%v)", c1.OrderKey, c1After.OrderKey, err)
	}
	_ = c2

	// 2. Duplicate collection preserves kind=collection, views, properties, and rows, while row -> 422.
	coll, collHost, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Original Tracker",
		RowIDPrefix: "ORG",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	rowRes, err := env.server.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		Title:        "Tracked Task",
		ActorID:      owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	recDupRow := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+rowRes.Page.ID+"/duplicate", cookies, csrf, nil)
	if recDupRow.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 duplicating standalone row page, got %d body=%s", recDupRow.Code, recDupRow.Body.String())
	}

	recDupColl := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+collHost.ID+"/duplicate", cookies, csrf, nil)
	if recDupColl.Code != http.StatusCreated {
		t.Fatalf("expected 201 duplicating collection page, got %d body=%s", recDupColl.Code, recDupColl.Body.String())
	}
	var dupResp struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	if err := json.Unmarshal(recDupColl.Body.Bytes(), &dupResp); err != nil {
		t.Fatal(err)
	}
	dupPg, err := env.store.GetPageByID(ctx, ws.ID, dupResp.Page.ID)
	if err != nil || dupPg.Kind != "collection" {
		t.Fatalf("expected duplicated page kind=collection, got %+v err=%v", dupPg, err)
	}
	dupColl, err := env.server.dbViewSvc.GetCollectionByPageID(ctx, ws.ID, dupPg.ID)
	if err != nil || dupColl.ID == coll.ID {
		t.Fatalf("expected distinct duplicated collection row for %s, got %+v err=%v", dupPg.ID, dupColl, err)
	}
	dupProj, err := env.server.dbViewSvc.ProjectView(ctx, dbview.ProjectViewInput{
		WorkspaceID:  ws.ID,
		CollectionID: dupColl.ID,
		ViewSlug:     "table",
	})
	if err != nil || dupProj.TotalCount != 1 || dupProj.Rows[0].Title != "Tracked Task" {
		t.Fatalf("expected duplicated collection to contain Tracked Task, got %+v err=%v", dupProj, err)
	}

	// 3. Multipart upload works cleanly with deferred MultipartForm cleanup.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("page_id", c1.ID)
	fw, err := mw.CreateFormFile("file", "note.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("hello attachment"))
	_ = mw.Close()

	reqUp := httptest.NewRequest(http.MethodPost, base+"/api/v1/files", &mpBuf)
	reqUp.Header.Set("Content-Type", mw.FormDataContentType())
	reqUp.Header.Set("Origin", base)
	reqUp.Header.Set("X-CSRF-Token", csrf)
	for _, ck := range cookies {
		reqUp.AddCookie(ck)
	}
	recUp := env.serve(reqUp)
	if recUp.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/files: got %d body=%s", recUp.Code, recUp.Body.String())
	}
}
