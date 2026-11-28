package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func addMemberToWS(t *testing.T, env *testEnv, wsID, userID, role string) store.Membership {
	t.Helper()
	ctx := context.Background()
	tsStr := env.now.UTC().Format(time.RFC3339)
	mid := ids.New()
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, ?, ?, ?);`,
		mid, wsID, userID, role, tsStr, tsStr,
	); err != nil {
		t.Fatal(err)
	}
	mem, err := env.store.GetWorkspaceMembership(ctx, wsID, userID)
	if err != nil {
		t.Fatal(err)
	}
	return mem
}

// SEC-01 / BE-06 / RUN-02: Page edit and teamspace editor cannot delete or restore a page;
// page full / teamspace admin / owner can.
func TestS1PageDeleteAndRestoreCapabilities(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "s1del-owner@example.com", "Owner", "StrongPass!1234")
	editor, editorCookies, editorCSRF := loginTestUser(t, env, "s1del-edit@example.com", "Editor", "StrongPass!1234")
	tsEditor, tsEditorCookies, tsEditorCSRF := loginTestUser(t, env, "s1del-tsed@example.com", "TSEditor", "StrongPass!1234")
	fullUser, fullCookies, fullCSRF := loginTestUser(t, env, "s1del-full@example.com", "FullUser", "StrongPass!1234")

	ws, err := env.store.CreateWorkspace(ctx, "s1del-ws", "S1 Del WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	addMemberToWS(t, env, ws.ID, editor.ID, "member")
	addMemberToWS(t, env, ws.ID, tsEditor.ID, "member")
	addMemberToWS(t, env, ws.ID, fullUser.ID, "member")

	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "eng-del", "Engineering", "accent", "", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertTeamspaceMembership(ctx, ws.ID, ts.ID, tsEditor.ID, "editor", &owner.ID, env.now); err != nil {
		t.Fatal(err)
	}

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &ts.ID,
		Title:       "Protected Doc",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, pg.ID, editor.ID, "edit", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, pg.ID, fullUser.ID, "full", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// Page edit grantee gets 403 on DELETE page
	recEditDel := doAuthedJSONWithHeaders(env, http.MethodDelete, base+"/api/v1/pages/"+pg.ID, editorCookies, editorCSRF, nil, nil)
	if recEditDel.Code != http.StatusForbidden {
		t.Fatalf("page edit DELETE expected 403, got %d body=%s", recEditDel.Code, recEditDel.Body.String())
	}
	// Teamspace editor gets 403 on DELETE page
	recTSEdDel := doAuthedJSONWithHeaders(env, http.MethodDelete, base+"/api/v1/pages/"+pg.ID, tsEditorCookies, tsEditorCSRF, nil, nil)
	if recTSEdDel.Code != http.StatusForbidden {
		t.Fatalf("teamspace editor DELETE expected 403, got %d body=%s", recTSEdDel.Code, recTSEdDel.Body.String())
	}
	// Page full grantee CAN delete (204)
	recFullDel := doAuthedJSONWithHeaders(env, http.MethodDelete, base+"/api/v1/pages/"+pg.ID, fullCookies, fullCSRF, nil, nil)
	if recFullDel.Code != http.StatusNoContent {
		t.Fatalf("page full DELETE expected 204, got %d body=%s", recFullDel.Code, recFullDel.Body.String())
	}
	// Page edit and teamspace editor CANNOT restore (403)
	recEditRest := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/restore", editorCookies, editorCSRF, nil, nil)
	if recEditRest.Code != http.StatusForbidden {
		t.Fatalf("page edit RESTORE expected 403, got %d body=%s", recEditRest.Code, recEditRest.Body.String())
	}
	recTSEdRest := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/restore", tsEditorCookies, tsEditorCSRF, nil, nil)
	if recTSEdRest.Code != http.StatusForbidden {
		t.Fatalf("teamspace editor RESTORE expected 403, got %d body=%s", recTSEdRest.Code, recTSEdRest.Body.String())
	}
	// Owner CAN restore (200)
	recOwnerRest := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/restore", ownerCookies, ownerCSRF, nil, nil)
	if recOwnerRest.Code != http.StatusOK {
		t.Fatalf("owner RESTORE expected 200, got %d body=%s", recOwnerRest.Code, recOwnerRest.Body.String())
	}
}

// BE-03 / BE-04 / BE-05 / SEC-02:
// - Private collection owner CAN edit own rows (BE-04)
// - Unauthorized embed of private collection returns 403 on ops and never leaks rows on render (BE-03)
// - Restricted collection host hides rows from non-invited teamspace viewers (BE-05)
// - Trashing collection host cascades to rows and removes them from search/list (SEC-02)
func TestS1CollectionPrivateOwnerEmbeddedAndRestrictedACLs(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, _, _ := loginTestUser(t, env, "s1db-owner@example.com", "WS Owner", "StrongPass!1234")
	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "s1db-alice@example.com", "Alice Member", "StrongPass!1234")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "s1db-bob@example.com", "Bob Member", "StrongPass!1234")

	ws, err := env.store.CreateWorkspace(ctx, "s1db-ws", "S1 DB WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	addMemberToWS(t, env, ws.ID, alice.ID, "member")
	addMemberToWS(t, env, ws.ID, bob.ID, "member")

	// 1. BE-04: Alice creates a PRIVATE collection (as regular workspace member) and adds/edits a row.
	createCollBody, _ := json.Marshal(map[string]any{
		"workspace_id": ws.ID,
		"kind":         "collection",
		"title":        "Alice Private Tracker",
	})
	recColl := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages", aliceCookies, aliceCSRF, nil, createCollBody)
	if recColl.Code != http.StatusCreated {
		t.Fatalf("create private collection got %d: %s", recColl.Code, recColl.Body.String())
	}
	var collOut struct {
		Collection struct {
			ID     string `json:"id"`
			PageID string `json:"page_id"`
		} `json:"collection"`
		Properties []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(recColl.Body.Bytes(), &collOut); err != nil {
		t.Fatal(err)
	}

	recRow := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+collOut.Collection.ID+"/rows", aliceCookies, aliceCSRF, nil, []byte(`{"title":"Secret Private Row"}`))
	if recRow.Code != http.StatusCreated {
		t.Fatalf("create private row got %d: %s", recRow.Code, recRow.Body.String())
	}
	var rowOut struct {
		Row struct {
			PageID string `json:"page_id"`
		} `json:"row"`
	}
	_ = json.Unmarshal(recRow.Body.Bytes(), &rowOut)

	// Alice MUST be able to view row detail and PATCH row values (BE-04)
	recRowHTML := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+rowOut.Row.PageID, aliceCookies, nil)
	if recRowHTML.Code != http.StatusOK {
		t.Fatalf("BE-04 private row detail expected 200, got %d", recRowHTML.Code)
	}
	recRowsList := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/collections/"+collOut.Collection.ID+"/rows", aliceCookies, "", nil, nil)
	if recRowsList.Code != http.StatusOK {
		t.Fatalf("BE-04 GET collection rows expected 200, got %d: %s", recRowsList.Code, recRowsList.Body.String())
	}
	var rowsListOut struct {
		Properties []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(recRowsList.Body.Bytes(), &rowsListOut); err != nil {
		t.Fatal(err)
	}
	var titlePropID string
	for _, pr := range rowsListOut.Properties {
		if pr.Type == dbview.PropTitle {
			titlePropID = pr.ID
		}
	}
	if titlePropID == "" {
		t.Fatalf("expected title property in rows list, got %s", recRowsList.Body.String())
	}
	patchRowBody, _ := json.Marshal(map[string]any{
		"values": []map[string]any{{"property_id": titlePropID, "value": "Updated Private Row"}},
	})
	recPatch := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/rows/"+rowOut.Row.PageID+"/values", aliceCookies, aliceCSRF, nil, patchRowBody)
	if recPatch.Code != http.StatusOK {
		t.Fatalf("BE-04 PATCH private row values expected 200, got %d: %s", recPatch.Code, recPatch.Body.String())
	}

	// 2. BE-03: Bob tries to embed Alice's private collection into Bob's page -> 403 on ops!
	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	bobPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
		Title:       "Bob Embed Page",
		CreatedBy:   bob.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	embedBatch, _ := json.Marshal(map[string]any{
		"base_version": bobPage.Version,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": ids.New(),
			"type":            "database",
			"props":           map[string]any{"collection_id": collOut.Collection.ID},
		}},
	})
	recEmbedOp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+bobPage.ID+"/ops", bobCookies, bobCSRF, map[string]string{"Idempotency-Key": ids.New()}, embedBatch)
	if recEmbedOp.Code != http.StatusForbidden {
		t.Fatalf("BE-03 unauthorized embed op expected 403, got %d: %s", recEmbedOp.Code, recEmbedOp.Body.String())
	}
	// Even if a database block already exists pointing at Alice's private collection, Bob's page render MUST NOT leak Alice's rows!
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO block (id, workspace_id, page_id, depth, order_key, type, props, plain_text, version, created_by, updated_by, created_at, updated_at)
		 VALUES (?, ?, ?, 0, 'a0', 'database', ?, '', 1, ?, ?, ?, ?);`,
		ids.New(), ws.ID, bobPage.ID, `{"collection_id":"`+collOut.Collection.ID+`"}`, bob.ID, bob.ID, env.now.UTC().Format(time.RFC3339), env.now.UTC().Format(time.RFC3339),
	); err != nil {
		t.Fatal(err)
	}
	recBobHTML := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+bobPage.ID, bobCookies, nil)
	if recBobHTML.Code != http.StatusOK {
		t.Fatalf("GET bobPage got %d", recBobHTML.Code)
	}
	if strings.Contains(recBobHTML.Body.String(), "Updated Private Row") {
		t.Fatalf("BE-03 SECURITY LEAK: Bob's page rendered Alice's private collection row!")
	}

	// 3. BE-05: Restricted collection host in open teamspace must cap rows for non-invited Bob.
	tsColl, tsHostPg, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
		Name:        "Restricted Team DB",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, tsHostPg.ID, alice.ID, "full", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx, `UPDATE page SET restricted = 1, acl_epoch = acl_epoch + 1 WHERE workspace_id = ? AND id = ?;`, ws.ID, tsHostPg.ID); err != nil {
		t.Fatal(err)
	}
	tsRow, err := env.server.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
		WorkspaceID:  ws.ID,
		CollectionID: tsColl.ID,
		Title:        "Restricted Row Alpha",
		ActorID:      alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	recBobRestrRow := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+tsRow.Page.ID, bobCookies, nil)
	if recBobRestrRow.Code != http.StatusForbidden {
		t.Fatalf("BE-05 restricted collection row expected 403 for non-invited Bob, got %d", recBobRestrRow.Code)
	}

	// 4. SEC-02: Trashing collection host cascades to rows and removes them from search & direct access.
	recTrashColl := doAuthedJSONWithHeaders(env, http.MethodDelete, base+"/api/v1/pages/"+tsHostPg.ID, aliceCookies, aliceCSRF, nil, nil)
	if recTrashColl.Code != http.StatusNoContent {
		t.Fatalf("DELETE collection host expected 204, got %d: %s", recTrashColl.Code, recTrashColl.Body.String())
	}
	recRowAfterTrash := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+tsRow.Page.ID, aliceCookies, nil)
	if recRowAfterTrash.Code != http.StatusGone && recRowAfterTrash.Code != http.StatusNotFound {
		t.Fatalf("trashed collection row expected 410/404, got %d", recRowAfterTrash.Code)
	}
	recSearch := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/search?workspace_id="+ws.ID+"&q=Restricted+Row+Alpha", aliceCookies, "", nil, nil)
	if strings.Contains(recSearch.Body.String(), "Restricted Row Alpha") {
		t.Fatalf("SEC-02 trashed collection row still appeared in search: %s", recSearch.Body.String())
	}
}

// SEC-03 & SEC-04:
// - Edit-only grantee cannot move a private page into a teamspace (403); conflicting create teamspace_id -> 422.
// - Page full non-admin grantee cannot invite an outsider as a workspace member (403), but CAN grant an existing workspace member (201).
func TestS1VisibilityMoveAndPageInviteEscalation(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, _, _ := loginTestUser(t, env, "s1esc-owner@example.com", "Owner", "StrongPass!1234")
	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "s1esc-alice@example.com", "Alice", "StrongPass!1234")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "s1esc-bob@example.com", "Bob", "StrongPass!1234")
	carol, _, _ := loginTestUser(t, env, "s1esc-carol@example.com", "Carol", "StrongPass!1234")

	ws, err := env.store.CreateWorkspace(ctx, "s1esc-ws", "S1 Esc WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	aliceMem := addMemberToWS(t, env, ws.ID, alice.ID, "member")
	addMemberToWS(t, env, ws.ID, bob.ID, "member")
	addMemberToWS(t, env, ws.ID, carol.ID, "member")

	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	openTS := tss[0]

	// Alice owns a private page and grants Bob edit (not share).
	privPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   ws.ID,
		OwnerMemberID: &aliceMem.ID,
		Title:         "Alice Secret Note",
		CreatedBy:     alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, privPg.ID, bob.ID, "edit", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// SEC-03: Bob (edit-only) tries to move Alice's private page into open teamspace -> 403!
	moveBody, _ := json.Marshal(map[string]any{"teamspace_id": openTS.ID})
	recMove := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+privPg.ID, bobCookies, bobCSRF, nil, moveBody)
	if recMove.Code != http.StatusForbidden {
		t.Fatalf("SEC-03 edit-only move expected 403, got %d: %s", recMove.Code, recMove.Body.String())
	}

	// SEC-03: Create page with conflicting parent_page_id (private) and teamspace_id (openTS) -> 422!
	conflictCreate, _ := json.Marshal(map[string]any{
		"workspace_id":   ws.ID,
		"parent_page_id": privPg.ID,
		"teamspace_id":   openTS.ID,
		"title":          "Conflicting Child",
	})
	recConflict := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages", aliceCookies, aliceCSRF, nil, conflictCreate)
	if recConflict.Code != http.StatusUnprocessableEntity {
		t.Fatalf("SEC-03 conflicting create expected 422, got %d: %s", recConflict.Code, recConflict.Body.String())
	}

	// SEC-04: Alice (page full / owner of privPg, workspace role=member) tries to invite outsider email -> 403!
	recOutsider := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+privPg.ID+"/invite", aliceCookies, aliceCSRF, nil, []byte(`{"email":"outsider@evil.example","role":"view"}`))
	if recOutsider.Code != http.StatusForbidden {
		t.Fatalf("SEC-04 non-admin page invite of outsider expected 403, got %d: %s", recOutsider.Code, recOutsider.Body.String())
	}
	// SEC-04: Alice CAN grant access to existing workspace member Carol -> 201!
	recExisting := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+privPg.ID+"/invite", aliceCookies, aliceCSRF, nil, []byte(`{"email":"s1esc-carol@example.com","role":"view"}`))
	if recExisting.Code != http.StatusCreated {
		t.Fatalf("SEC-04 page grant to existing workspace member expected 201, got %d: %s", recExisting.Code, recExisting.Body.String())
	}
}
