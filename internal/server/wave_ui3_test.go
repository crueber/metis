package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestUIWave3SettingsAuthHomeAndCollections(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "ui3-alice@acme.test", "Alice UI3", "CorrectHorseBattery1!")
	bob, bobCookies, _ := loginTestUser(t, env, "ui3-bob@acme.test", "Bob UI3", "CorrectHorseBattery1!")

	ws, err := env.store.CreateWorkspace(ctx, "ui3-ws", "UI3 Workspace", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', datetime('now'), datetime('now'));`,
		ids.New(), ws.ID, bob.ID); err != nil {
		t.Fatalf("insert bob membership: %v", err)
	}

	// 1. U8: Teamspace Archive & Unarchive
	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "eng", "Engineering", "sage", "", "editor")
	if err != nil {
		t.Fatalf("CreateTeamspace: %v", err)
	}
	postForm := func(path string, vals url.Values, cookies []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, base+path, strings.NewReader(vals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", base)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		return rec
	}

	recArch := postForm("/w/"+ws.Slug+"/settings/teamspaces/"+ts.ID, url.Values{"csrf_token": {aliceCSRF}, "action": {"archive"}}, aliceCookies)
	if recArch.Code != http.StatusSeeOther {
		t.Fatalf("archive teamspace got %d", recArch.Code)
	}
	reqTS := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/settings/teamspaces/"+ts.ID, nil)
	for _, c := range aliceCookies {
		reqTS.AddCookie(c)
	}
	recTS := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recTS, reqTS)
	if !strings.Contains(recTS.Body.String(), `value="unarchive"`) {
		t.Fatalf("archived teamspace detail missing unarchive form")
	}
	recUnarch := postForm("/w/"+ws.Slug+"/settings/teamspaces/"+ts.ID, url.Values{"csrf_token": {aliceCSRF}, "action": {"unarchive"}}, aliceCookies)
	if recUnarch.Code != http.StatusSeeOther {
		t.Fatalf("unarchive teamspace got %d", recUnarch.Code)
	}
	tsAfter, err := env.store.GetTeamspaceByID(ctx, ws.ID, ts.ID)
	if err != nil || tsAfter.ArchivedAt != nil {
		t.Fatalf("expected teamspace to be unarchived, got %+v err=%v", tsAfter.ArchivedAt, err)
	}

	// 2. U8: Pending Invites display + Resend + Revoke
	recInv := postForm("/w/"+ws.Slug+"/settings/members", url.Values{
		"csrf_token": {aliceCSRF}, "action": {"invite"}, "email": {"invitee@acme.test"}, "role": {"member"},
	}, aliceCookies)
	if recInv.Code != http.StatusSeeOther {
		t.Fatalf("invite member got %d", recInv.Code)
	}
	invites, err := env.store.ListPendingWorkspaceInvites(ctx, ws.ID, env.server.nowFn().UTC())
	if err != nil || len(invites) != 1 {
		t.Fatalf("expected 1 pending invite, got %d err=%v", len(invites), err)
	}
	reqMem := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/settings/members", nil)
	for _, c := range aliceCookies {
		reqMem.AddCookie(c)
	}
	recMem := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recMem, reqMem)
	if !strings.Contains(recMem.Body.String(), "invitee@acme.test") || !strings.Contains(recMem.Body.String(), `value="revoke_invite"`) || !strings.Contains(recMem.Body.String(), `value="resend_invite"`) {
		t.Fatalf("settings/members missing pending invite actions")
	}
	recResend := postForm("/w/"+ws.Slug+"/settings/members", url.Values{
		"csrf_token": {aliceCSRF}, "action": {"resend_invite"}, "invite_id": {invites[0].ID},
	}, aliceCookies)
	if recResend.Code != http.StatusSeeOther {
		t.Fatalf("resend invite got %d", recResend.Code)
	}
	invites2, _ := env.store.ListPendingWorkspaceInvites(ctx, ws.ID, env.server.nowFn().UTC())
	if len(invites2) != 1 || invites2[0].ID == invites[0].ID {
		t.Fatalf("expected fresh pending invite after resend, got %+v", invites2)
	}
	recRevoke := postForm("/w/"+ws.Slug+"/settings/members", url.Values{
		"csrf_token": {aliceCSRF}, "action": {"revoke_invite"}, "invite_id": {invites2[0].ID},
	}, aliceCookies)
	if recRevoke.Code != http.StatusSeeOther {
		t.Fatalf("revoke invite got %d", recRevoke.Code)
	}
	invites3, _ := env.store.ListPendingWorkspaceInvites(ctx, ws.ID, env.server.nowFn().UTC())
	if len(invites3) != 0 {
		t.Fatalf("expected 0 pending invites after revoke, got %d", len(invites3))
	}

	// 3. U8: Resend Email Verification on /login & POST /verify-email/resend
	reqLogin := httptest.NewRequest(http.MethodGet, base+"/login", nil)
	recLogin := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recLogin, reqLogin)
	if !strings.Contains(recLogin.Body.String(), `/verify-email/resend`) {
		t.Fatalf("/login missing resend verification form")
	}
	var anonCSRF string
	var anonCookies []*http.Cookie
	for _, c := range recLogin.Result().Cookies() {
		anonCookies = append(anonCookies, c)
		if c.Name == "metis_csrf" || c.Name == "__Host-metis_csrf" {
			anonCSRF = c.Value
		}
	}
	recVerifyResend := postForm("/verify-email/resend", url.Values{"csrf_token": {anonCSRF}, "email": {"nobody@acme.test"}}, anonCookies)
	if recVerifyResend.Code != http.StatusSeeOther || !strings.Contains(recVerifyResend.Header().Get("Location"), "verify=resent") {
		t.Fatalf("expected non-enumerating redirect to verify=resent, got %d loc=%s", recVerifyResend.Code, recVerifyResend.Header().Get("Location"))
	}

	// 4. U8: Home Pinned Pages + Interactive Checklist
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &ts.ID,
		Title:       "Pinned Runbook",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}
	todoID := ids.New()
	opsBody, _ := json.Marshal(map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"client_id":    "ui3-c1",
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": todoID,
			"type":            "todo",
			"props":           map[string]any{"checked": false, "text": []map[string]any{{"t": "text", "v": "Ship Wave 3"}}},
		}},
	})
	reqOps := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", bytes.NewReader(opsBody))
	reqOps.Header.Set("Content-Type", "application/json")
	reqOps.Header.Set("Origin", base)
	reqOps.Header.Set("X-CSRF-Token", aliceCSRF)
	reqOps.Header.Set("Idempotency-Key", ids.New())
	for _, c := range aliceCookies {
		reqOps.AddCookie(c)
	}
	recOps := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recOps, reqOps)
	if recOps.Code != http.StatusOK {
		t.Fatalf("insert todo op got %d: %s", recOps.Code, recOps.Body.String())
	}

	// Pin page to Home
	recPin := postForm("/w/"+ws.Slug+"/home/pin", url.Values{"csrf_token": {aliceCSRF}, "page_id": {pg.ID}, "action": {"pin"}}, aliceCookies)
	if recPin.Code != http.StatusSeeOther {
		t.Fatalf("pin page got %d", recPin.Code)
	}
	// Toggle todo item from Home
	recTodo := postForm("/w/"+ws.Slug+"/home/todo/"+todoID, url.Values{"csrf_token": {aliceCSRF}}, aliceCookies)
	if recTodo.Code != http.StatusSeeOther {
		t.Fatalf("toggle home todo got %d: %s", recTodo.Code, recTodo.Body.String())
	}
	blkAfter, err := env.store.GetBlockByIDWorkspace(ctx, ws.ID, todoID)
	if err != nil || !strings.Contains(blkAfter.Props, `"checked":true`) {
		t.Fatalf("expected todo checked=true after Home toggle, got props=%s err=%v", blkAfter.Props, err)
	}
	reqHome := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/home", nil)
	for _, c := range aliceCookies {
		reqHome.AddCookie(c)
	}
	recHome := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recHome, reqHome)
	homeHTML := recHome.Body.String()
	for _, want := range []string{"Pinned Pages", "Pinned Runbook", "Ship Wave 3", "/home/todo/" + todoID, `id="btn-new-db"`} {
		if !strings.Contains(homeHTML, want) {
			t.Errorf("home HTML missing %q", want)
		}
	}

	// 5. U6: GET /api/v1/collections ACL-filtered + view visible_property_ids
	collShared, _, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID, TeamspaceID: &ts.ID, Name: "Shared Roadmap", Template: "blank", CreatedBy: alice.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection shared: %v", err)
	}
	collPrivate, _, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID, Name: "Alice Private DB", Template: "blank", CreatedBy: alice.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection private: %v", err)
	}

	reqListBob := httptest.NewRequest(http.MethodGet, base+"/api/v1/collections?workspace_id="+ws.ID, nil)
	for _, c := range bobCookies {
		reqListBob.AddCookie(c)
	}
	recListBob := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recListBob, reqListBob)
	if recListBob.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/collections got %d: %s", recListBob.Code, recListBob.Body.String())
	}
	bodyBob := recListBob.Body.String()
	if !strings.Contains(bodyBob, collShared.ID) {
		t.Errorf("bob should see shared collection %s", collShared.ID)
	}
	if strings.Contains(bodyBob, collPrivate.ID) {
		t.Errorf("bob must NOT see Alice's private collection %s", collPrivate.ID)
	}
}
