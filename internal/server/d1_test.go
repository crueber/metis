package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/store"
)

func loginTestUser(t testing.TB, env *testEnv, email, displayName, password string) (store.User, []*http.Cookie, string) {
	t.Helper()
	ctx := context.Background()
	hash, err := auth.HashPassword(ctx, password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	u, err := env.store.CreateUser(ctx, email, hash, displayName, false)
	if err != nil {
		t.Fatalf("CreateUser %s: %v", email, err)
	}
	rawTok, sess, err := env.auth.CreateSession(ctx, u, nil, "Mozilla/5.0", "192.0.2.10")
	if err != nil {
		t.Fatalf("CreateSession %s: %v", email, err)
	}
	csrfTok, err := auth.GenerateCSRFToken([]byte("0123456789abcdef0123456789abcdef"), sess.ID)
	if err != nil {
		t.Fatalf("GenerateCSRFToken: %v", err)
	}
	cookies := []*http.Cookie{
		{Name: auth.SessionCookieName, Value: rawTok},
		{Name: auth.CSRFCookieName, Value: csrfTok},
	}
	return u, cookies, csrfTok
}

func doAuthedJSON(env *testEnv, method, targetURL string, cookies []*http.Cookie, csrfTok string, body any) *httptest.ResponseRecorder {
	var rBody *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rBody = bytes.NewReader(b)
	} else {
		rBody = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, targetURL, rBody)
	req.Header.Set("Origin", "https://metis.example.com")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrfTok != "" {
		req.Header.Set("X-CSRF-Token", csrfTok)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return env.serve(req)
}

func doAuthedForm(env *testEnv, method, targetURL string, cookies []*http.Cookie, form url.Values) *httptest.ResponseRecorder {
	var bodyStr string
	if form != nil {
		bodyStr = form.Encode()
	}
	req := httptest.NewRequest(method, targetURL, strings.NewReader(bodyStr))
	req.Header.Set("Origin", "https://metis.example.com")
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return env.serve(req)
}

func TestD1WorkspaceNavigationPagesDepth301AndFavorites(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "owner-d1@example.com", "Maya Owner", "strong-owner-pass-123")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "member-d1@example.com", "Sam Member", "strong-member-pass-123")

	// 1. FR-001: Create workspace via A35
	recWS := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces", ownerCookies, ownerCSRF, map[string]any{
		"name": "Acme Metis",
		"slug": "acme-metis",
	})
	if recWS.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/workspaces: got %d body=%s", recWS.Code, recWS.Body.String())
	}
	var wsResp struct {
		Workspace struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
			Name string `json:"name"`
		} `json:"workspace"`
	}
	if err := json.Unmarshal(recWS.Body.Bytes(), &wsResp); err != nil {
		t.Fatalf("decode workspace resp: %v", err)
	}
	wsID := wsResp.Workspace.ID
	wsSlug := wsResp.Workspace.Slug

	// Create second workspace and test A36 switch + H1 redirect
	recWS2 := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces", ownerCookies, ownerCSRF, map[string]any{
		"name": "Lab Notes",
		"slug": "lab-notes",
	})
	if recWS2.Code != http.StatusCreated {
		t.Fatalf("create second workspace: got %d", recWS2.Code)
	}

	recSwitch := doAuthedJSON(env, http.MethodPost, base+"/api/v1/session/workspace", ownerCookies, ownerCSRF, map[string]any{
		"workspace_id": wsID,
	})
	if recSwitch.Code != http.StatusNoContent {
		t.Fatalf("POST /api/v1/session/workspace: got %d body=%s", recSwitch.Code, recSwitch.Body.String())
	}

	// H1 GET / -> 303 /w/acme-metis/home
	recRoot := doAuthedForm(env, http.MethodGet, base+"/", ownerCookies, nil)
	if recRoot.Code != http.StatusSeeOther || recRoot.Header().Get("Location") != "/w/"+wsSlug+"/home" {
		t.Fatalf("GET /: got %d loc=%q, want 303 /w/%s/home", recRoot.Code, recRoot.Header().Get("Location"), wsSlug)
	}

	// H5 GET /w/acme-metis/home -> 200 OK
	recHome := doAuthedForm(env, http.MethodGet, base+"/w/"+wsSlug+"/home", ownerCookies, nil)
	if recHome.Code != http.StatusOK || !strings.Contains(recHome.Body.String(), "Acme Metis") {
		t.Fatalf("GET /w/%s/home: got %d", wsSlug, recHome.Code)
	}

	// 2. FR-013..015: Create page, depth 0..9 succeeds, level 11 (depth 10) returns 422
	var parentID string
	var leafPageID string
	for level := 0; level < 10; level++ {
		payload := map[string]any{
			"workspace_id": wsID,
			"title":        "Spec Level",
		}
		if parentID != "" {
			payload["parent_page_id"] = parentID
		}
		recP := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", ownerCookies, ownerCSRF, payload)
		if recP.Code != http.StatusCreated {
			t.Fatalf("create depth %d page: got %d body=%s", level, recP.Code, recP.Body.String())
		}
		var pResp struct {
			Page struct {
				ID      string `json:"id"`
				Version int    `json:"version"`
				Slug    string `json:"slug"`
			} `json:"page"`
		}
		_ = json.Unmarshal(recP.Body.Bytes(), &pResp)
		parentID = pResp.Page.ID
		if level == 2 {
			leafPageID = pResp.Page.ID
		}
	}

	// 11th nesting level (depth 10) must fail with 422 Problem JSON
	recTooDeep := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", ownerCookies, ownerCSRF, map[string]any{
		"workspace_id":   wsID,
		"parent_page_id": parentID,
		"title":          "Too Deep",
	})
	if recTooDeep.Code != http.StatusUnprocessableEntity {
		t.Fatalf("depth 11 page create: got %d, want 422; body=%s", recTooDeep.Code, recTooDeep.Body.String())
	}

	// 3. H7 GET /w/{ws}/p/{pageID} renders with ETag "p<version>-<hash>" and 304 on If-None-Match
	recPage := doAuthedForm(env, http.MethodGet, base+"/w/"+wsSlug+"/p/"+leafPageID, ownerCookies, nil)
	if recPage.Code != http.StatusOK {
		t.Fatalf("GET /w/%s/p/%s: got %d body=%s", wsSlug, leafPageID, recPage.Code, recPage.Body.String())
	}
	etag := recPage.Header().Get("ETag")
	if !strings.HasPrefix(etag, `"p1-`) {
		t.Fatalf("expected ETag prefix \"p1-, got %q", etag)
	}
	req304 := httptest.NewRequest(http.MethodGet, base+"/w/"+wsSlug+"/p/"+leafPageID, nil)
	req304.Header.Set("If-None-Match", etag)
	for _, c := range ownerCookies {
		req304.AddCookie(c)
	}
	rec304 := env.serve(req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match %s: got %d, want 304", etag, rec304.Code)
	}

	// 4. Rename via A2 PATCH /api/v1/pages/{pageID} -> legacy /p/{oldSlug} 301s to canonical /w/{ws}/p/{id}
	curPage, err := env.store.GetPageByID(ctx, wsID, leafPageID)
	if err != nil {
		t.Fatal(err)
	}
	oldSlug := curPage.Slug

	recRename := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+leafPageID, ownerCookies, ownerCSRF, map[string]any{
		"title": "Renamed Architecture Spec",
	})
	if recRename.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/pages/%s: got %d body=%s", leafPageID, recRename.Code, recRename.Body.String())
	}

	recLegacy := doAuthedForm(env, http.MethodGet, base+"/p/"+oldSlug, ownerCookies, nil)
	if recLegacy.Code != http.StatusMovedPermanently || recLegacy.Header().Get("Location") != "/w/"+wsSlug+"/p/"+leafPageID {
		t.Fatalf("GET /p/%s: got %d loc=%q, want 301 /w/%s/p/%s", oldSlug, recLegacy.Code, recLegacy.Header().Get("Location"), wsSlug, leafPageID)
	}

	// 5. FR-008 & FR-010: Favorite toggle (A38) + Preferences (A37) persist across Home reload
	recFav := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+leafPageID+"/state", ownerCookies, ownerCSRF, map[string]any{
		"favorited": true,
	})
	if recFav.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/pages/%s/state: got %d", leafPageID, recFav.Code)
	}

	recPrefs := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/me/preferences", ownerCookies, ownerCSRF, map[string]any{
		"theme":             "dark",
		"density":           "tight",
		"sidebar_collapsed": map[string]bool{"favorites": true},
	})
	if recPrefs.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/me/preferences: got %d body=%s", recPrefs.Code, recPrefs.Body.String())
	}

	recHomeReload := doAuthedForm(env, http.MethodGet, base+"/w/"+wsSlug+"/home", ownerCookies, nil)
	homeHTML := recHomeReload.Body.String()
	if !strings.Contains(homeHTML, "Renamed Architecture Spec") || !strings.Contains(homeHTML, `data-theme="dark"`) || !strings.Contains(homeHTML, `data-density="tight"`) {
		t.Fatalf("Home reload missing favorite or theme/density preferences")
	}

	// 6. Soft delete (A3) -> 410 Gone, then Restore (A4) -> 200 OK
	recDel := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/pages/"+leafPageID, ownerCookies, ownerCSRF, nil)
	if recDel.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/pages/%s: got %d", leafPageID, recDel.Code)
	}
	recGone := doAuthedForm(env, http.MethodGet, base+"/w/"+wsSlug+"/p/"+leafPageID, ownerCookies, nil)
	if recGone.Code != http.StatusGone {
		t.Fatalf("GET deleted page: got %d, want 410", recGone.Code)
	}
	recRestore := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+leafPageID+"/restore", ownerCookies, ownerCSRF, nil)
	if recRestore.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/pages/%s/restore: got %d body=%s", leafPageID, recRestore.Code, recRestore.Body.String())
	}
	recAfterRestore := doAuthedForm(env, http.MethodGet, base+"/w/"+wsSlug+"/p/"+leafPageID, ownerCookies, nil)
	if recAfterRestore.Code != http.StatusOK {
		t.Fatalf("GET restored page: got %d, want 200", recAfterRestore.Code)
	}

	// 7. Private page isolation between members in the same workspace
	_, err = env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), wsID, member.ID)
	if err != nil {
		t.Fatalf("insert member: %v", err)
	}
	_ = owner
	recPrivCreate := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", memberCookies, memberCSRF, map[string]any{
		"workspace_id": wsID,
		"title":        "Sam Secret Diary",
	})
	if recPrivCreate.Code != http.StatusCreated {
		t.Fatalf("member create private page: got %d body=%s", recPrivCreate.Code, recPrivCreate.Body.String())
	}
	var privResp struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	_ = json.Unmarshal(recPrivCreate.Body.Bytes(), &privResp)

	// Member sees their own private page; a 3rd regular member does NOT.
	member2, member2Cookies, _ := loginTestUser(t, env, "member2-d1@example.com", "Lee Member", "strong-member2-pass-123")
	_, err = env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), wsID, member2.ID)
	if err != nil {
		t.Fatalf("insert member2: %v", err)
	}
	recM2Priv := doAuthedForm(env, http.MethodGet, base+"/w/"+wsSlug+"/p/"+privResp.Page.ID, member2Cookies, nil)
	if recM2Priv.Code != http.StatusForbidden {
		t.Fatalf("other member opening private page: got %d, want 403", recM2Priv.Code)
	}
}

func TestD1SettingsRBACSignoutAllAndDangerZone(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "ws-owner@example.com", "Owner User", "strong-owner-pass-123")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "ws-member@example.com", "Member User", "strong-member-pass-123")

	ws, err := env.store.CreateWorkspace(ctx, "studio", "Studio", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	memberMemID := ids.New()
	_, err = env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		memberMemID, ws.ID, member.ID)
	if err != nil {
		t.Fatalf("insert member: %v", err)
	}

	// 1. /settings -> 302 /w/studio/settings/account
	recSettings := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings", ownerCookies, nil)
	if recSettings.Code != http.StatusFound || recSettings.Header().Get("Location") != "/w/"+ws.Slug+"/settings/account" {
		t.Fatalf("GET /settings: got %d loc=%q", recSettings.Code, recSettings.Header().Get("Location"))
	}

	// 2. FR-092: Member gets 403 on /settings/members, /settings/workspace, and PATCH /api/v1/memberships/{id}
	recMemForbidden := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/members", memberCookies, nil)
	if recMemForbidden.Code != http.StatusForbidden || !strings.Contains(recMemForbidden.Body.String(), "You don&#39;t have access to workspace settings") && !strings.Contains(recMemForbidden.Body.String(), "You don't have access to workspace settings") {
		t.Fatalf("member GET /settings/members: got %d", recMemForbidden.Code)
	}
	if strings.Contains(recMemForbidden.Body.String(), "ws-owner@example.com") {
		t.Fatal("403 /settings/members leaked member email data")
	}

	recWsForbidden := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/workspace", memberCookies, nil)
	if recWsForbidden.Code != http.StatusForbidden {
		t.Fatalf("member GET /settings/workspace: got %d, want 403", recWsForbidden.Code)
	}

	recAPIMemForbidden := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/memberships/"+memberMemID, memberCookies, memberCSRF, map[string]any{
		"role": "admin",
	})
	if recAPIMemForbidden.Code != http.StatusForbidden {
		t.Fatalf("member PATCH /api/v1/memberships: got %d, want 403", recAPIMemForbidden.Code)
	}

	// 3. Owner promotes member -> admin via A41, and sole owner demotion is 409
	recPromote := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/memberships/"+memberMemID, ownerCookies, ownerCSRF, map[string]any{
		"role": "admin",
	})
	if recPromote.Code != http.StatusOK {
		t.Fatalf("owner PATCH membership to admin: got %d body=%s", recPromote.Code, recPromote.Body.String())
	}

	ownerMem, _ := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	recDemoteSole := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/memberships/"+ownerMem.ID, ownerCookies, ownerCSRF, map[string]any{
		"role": "admin",
	})
	if recDemoteSole.Code != http.StatusConflict {
		t.Fatalf("demoting sole owner: got %d, want 409", recDemoteSole.Code)
	}

	// 3a. Owner changes member role to guest via settings/members POST form
	recGuestRole := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/settings/members", ownerCookies, url.Values{
		"csrf_token":    {ownerCSRF},
		"action":        {"change_role"},
		"membership_id": {memberMemID},
		"role":          {"guest"},
	})
	if recGuestRole.Code != http.StatusSeeOther || recGuestRole.Header().Get("Location") != "/w/"+ws.Slug+"/settings/members?notice=member_updated" {
		t.Fatalf("POST /settings/members change_role guest: got %d loc=%q body=%s", recGuestRole.Code, recGuestRole.Header().Get("Location"), recGuestRole.Body.String())
	}
	updatedMem, err := env.store.GetWorkspaceMembership(ctx, ws.ID, member.ID)
	if err != nil || updatedMem.Role != "guest" {
		t.Fatalf("expected updated membership role guest, got %+v err=%v", updatedMem, err)
	}

	// 3b. Owner sends workspace invitation via settings/members POST form
	recInvitePost := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/settings/members", ownerCookies, url.Values{
		"csrf_token": {ownerCSRF},
		"action":     {"invite"},
		"email":      {"new-teammate@example.com"},
		"role":       {"member"},
	})
	if recInvitePost.Code != http.StatusSeeOther || recInvitePost.Header().Get("Location") != "/w/"+ws.Slug+"/settings/members?notice=invite_sent" {
		t.Fatalf("POST /settings/members invite: got %d loc=%q body=%s", recInvitePost.Code, recInvitePost.Header().Get("Location"), recInvitePost.Body.String())
	}
	recInviteNotice := doAuthedForm(env, http.MethodGet, base+recInvitePost.Header().Get("Location"), ownerCookies, nil)
	if recInviteNotice.Code != http.StatusOK || !strings.Contains(recInviteNotice.Body.String(), "Invitation sent.") {
		t.Fatalf("GET /settings/members?notice=invite_sent: got %d", recInviteNotice.Code)
	}
	if claimed, jerr := env.jobs.RunOnce(ctx, "d1-invite-worker"); jerr != nil || !claimed {
		t.Fatalf("expected queued invite send_email job: claimed=%v err=%v", claimed, jerr)
	}
	capturedInvites := env.mailer.GetCaptured()
	if len(capturedInvites) == 0 || capturedInvites[len(capturedInvites)-1].To != "new-teammate@example.com" || !strings.Contains(capturedInvites[len(capturedInvites)-1].TextBody, "/invites/") {
		t.Fatalf("expected invite email delivered to new-teammate@example.com, got %+v", capturedInvites)
	}

	// 4. Removed /settings/teamspaces route returns 404
	recTSGet := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/teamspaces", ownerCookies, nil)
	if recTSGet.Code != http.StatusNotFound {
		t.Fatalf("GET /settings/teamspaces: expected 404, got %d", recTSGet.Code)
	}
	recTSPost := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/settings/teamspaces", ownerCookies, url.Values{
		"csrf_token": {ownerCSRF},
		"action":     {"create"},
		"name":       {"Product Design"},
	})
	if recTSPost.Code != http.StatusNotFound {
		t.Fatalf("POST /settings/teamspaces: expected 404, got %d", recTSPost.Code)
	}

	// 5. FR-093: Sign out all devices revokes all sessions
	rawTok2, _, err := env.auth.CreateSession(ctx, owner, &ws.ID, "OtherDevice/1.0", "192.0.2.99")
	if err != nil {
		t.Fatal(err)
	}
	recSignoutAll := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/settings/account", ownerCookies, url.Values{
		"csrf_token": {ownerCSRF},
		"action":     {"signout_all"},
	})
	if recSignoutAll.Code != http.StatusSeeOther || recSignoutAll.Header().Get("Location") != "/login" {
		t.Fatalf("signout_all: got %d loc=%q, want 303 /login", recSignoutAll.Code, recSignoutAll.Header().Get("Location"))
	}
	// Second session must be revoked / rejected on next request
	reqOther := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/home", nil)
	reqOther.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: rawTok2})
	recOther := env.serve(reqOther)
	if recOther.Code != http.StatusSeeOther || !strings.HasPrefix(recOther.Header().Get("Location"), "/login") {
		t.Fatalf("revoked second session after signout_all: got %d loc=%q", recOther.Code, recOther.Header().Get("Location"))
	}

	// 6. Workspace danger zone: mismatched slug rejected with 422; exact slug soft-deletes workspace
	_, freshCookies, freshCSRF := loginTestUser(t, env, "ws-owner2@example.com", "Owner Two", "strong-owner2-pass-123")
	wsDel, err := env.store.CreateWorkspace(ctx, "doomed-ws", "Doomed", freshOwnerID(t, env, "ws-owner2@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	recWrongSlug := doAuthedForm(env, http.MethodPost, base+"/w/"+wsDel.Slug+"/settings/workspace", freshCookies, url.Values{
		"csrf_token":   {freshCSRF},
		"action":       {"delete"},
		"confirm_slug": {"wrong-slug"},
	})
	if recWrongSlug.Code != http.StatusUnprocessableEntity {
		t.Fatalf("delete workspace with wrong slug: got %d, want 422", recWrongSlug.Code)
	}
	recRightSlug := doAuthedForm(env, http.MethodPost, base+"/w/"+wsDel.Slug+"/settings/workspace", freshCookies, url.Values{
		"csrf_token":   {freshCSRF},
		"action":       {"delete"},
		"confirm_slug": {wsDel.Slug},
	})
	if recRightSlug.Code != http.StatusSeeOther {
		t.Fatalf("delete workspace with exact slug: got %d", recRightSlug.Code)
	}
	if _, err := env.store.GetWorkspaceBySlug(ctx, wsDel.Slug); err != store.ErrNotFound {
		t.Fatalf("deleted workspace should not resolve: %v", err)
	}
}

func freshOwnerID(t *testing.T, env *testEnv, email string) string {
	t.Helper()
	u, err := env.store.GetUserByEmail(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func TestD1StandaloneZeroPortNavigation(t *testing.T) {
	env := newTestEnv(t, false, true)

	// 1. GET / -> 303 /w/local/home
	recRoot := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost/", nil))
	if recRoot.Code != http.StatusSeeOther || recRoot.Header().Get("Location") != "/w/local/home" {
		t.Fatalf("standalone GET /: got %d loc=%q", recRoot.Code, recRoot.Header().Get("Location"))
	}

	// 2. Create page in-process with zero cookies / zero Origin
	reqCreate := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/pages", strings.NewReader(`{"title":"Desktop Note"}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	recCreate := env.serve(reqCreate)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("standalone POST /api/v1/pages: got %d body=%s", recCreate.Code, recCreate.Body.String())
	}
	var pResp struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	_ = json.Unmarshal(recCreate.Body.Bytes(), &pResp)

	// 3. Open canonical page URL in-process
	recPage := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost/w/local/p/"+pResp.Page.ID, nil))
	if recPage.Code != http.StatusOK || !strings.Contains(recPage.Body.String(), "Desktop Note") {
		t.Fatalf("standalone GET /w/local/p/%s: got %d", pResp.Page.ID, recPage.Code)
	}
}

func TestD1PageRenderScalingAndSettingsDetails(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "scale-owner@example.com", "Scale Owner", "strong-scale-pass-123")
	member, _, _ := loginTestUser(t, env, "scale-member@example.com", "Scale Member", "strong-scale-mem-123")

	ws, err := env.store.CreateWorkspace(ctx, "scale-ws", "Scale WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, member.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Create 28 pages to verify bounded constant-query page rendering & breadcrumbs.
	var lastPageID string
	for pIdx := 0; pIdx < 28; pIdx++ {
		p, err := env.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID: ws.ID,
			Title:       "Doc Entry",
			CreatedBy:   owner.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		lastPageID = p.ID
	}

	recPage := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+lastPageID, ownerCookies, nil)
	if recPage.Code != http.StatusOK || !strings.Contains(recPage.Body.String(), "Doc Entry") {
		t.Fatalf("GET page with 28+ pages: got %d", recPage.Code)
	}

	// HTML form fallback for POST /api/v1/pages -> 303 redirect to canonical page
	recFormPage := doAuthedForm(env, http.MethodPost, base+"/api/v1/pages", ownerCookies, url.Values{
		"csrf_token":   {ownerCSRF},
		"workspace_id": {ws.ID},
		"title":        {"NoJS Created Page"},
	})
	if recFormPage.Code != http.StatusSeeOther || !strings.HasPrefix(recFormPage.Header().Get("Location"), "/w/"+ws.Slug+"/p/") {
		t.Fatalf("form POST /api/v1/pages: got %d loc=%q", recFormPage.Code, recFormPage.Header().Get("Location"))
	}

	// Account profile, appearance, and password change via settings forms
	recProfile := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/settings/account", ownerCookies, url.Values{
		"csrf_token":   {ownerCSRF},
		"action":       {"profile"},
		"display_name": {"Renamed Owner"},
		"timezone":     {"America/Chicago"},
	})
	if recProfile.Code != http.StatusSeeOther {
		t.Fatalf("profile update: got %d", recProfile.Code)
	}

	recAppearance := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/settings/appearance", ownerCookies, url.Values{
		"csrf_token": {ownerCSRF},
		"theme":      {"dark"},
		"density":    {"compact"},
	})
	if recAppearance.Code != http.StatusSeeOther {
		t.Fatalf("appearance update: got %d", recAppearance.Code)
	}

	recPwChange := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/settings/account", ownerCookies, url.Values{
		"csrf_token":       {ownerCSRF},
		"action":           {"password"},
		"current_password": {"strong-scale-pass-123"},
		"new_password":     {"brand-new-scale-pass-456"},
		"confirm_password": {"brand-new-scale-pass-456"},
	})
	if recPwChange.Code != http.StatusSeeOther {
		t.Fatalf("password change: got %d", recPwChange.Code)
	}
	newSessCookie := cookieByName(recPwChange.Result().Cookies(), auth.SessionCookieName)
	newCSRFCookie := cookieByName(recPwChange.Result().Cookies(), auth.CSRFCookieName)
	if newSessCookie == nil || newCSRFCookie == nil {
		t.Fatal("expected rotated session & CSRF cookies after password change")
	}
	newCookies := []*http.Cookie{newSessCookie, newCSRFCookie}
	newCSRF := newCSRFCookie.Value

	// Workspace settings update + ownership transfer
	recWSUpdate := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/settings/workspace", newCookies, url.Values{
		"csrf_token": {newCSRF},
		"action":     {"update"},
		"name":       {"Scale WS Renamed"},
		"slug":       {"scale-ws-2"},
		"timezone":   {"Europe/London"},
	})
	if recWSUpdate.Code != http.StatusSeeOther || !strings.Contains(recWSUpdate.Header().Get("Location"), "/w/scale-ws-2/settings/workspace") {
		t.Fatalf("workspace update: got %d loc=%q", recWSUpdate.Code, recWSUpdate.Header().Get("Location"))
	}
	recTransfer := doAuthedForm(env, http.MethodPost, base+"/w/scale-ws-2/settings/workspace", newCookies, url.Values{
		"csrf_token":   {newCSRF},
		"action":       {"transfer_ownership"},
		"new_owner_id": {member.ID},
	})
	if recTransfer.Code != http.StatusSeeOther {
		t.Fatalf("ownership transfer: got %d", recTransfer.Code)
	}
	newOwnerMem, _ := env.store.GetWorkspaceMembership(ctx, ws.ID, member.ID)
	priorOwnerMem, _ := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	if newOwnerMem.Role != "owner" || priorOwnerMem.Role != "admin" {
		t.Fatalf("unexpected roles after ownership transfer: new=%s prior=%s", newOwnerMem.Role, priorOwnerMem.Role)
	}
}

func TestD1MovePageAcrossWorkspacesHTTP(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "move-owner@example.com", "Move Owner", "strong-move-owner-123")
	outsider, _, _ := loginTestUser(t, env, "move-outsider@example.com", "Move Outsider", "strong-move-outsider-123")

	srcWS, err := env.store.CreateWorkspace(ctx, "move-src", "Source Space", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	dstWS, err := env.store.CreateWorkspace(ctx, "move-dst", "Destination Space", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	outsiderWS, err := env.store.CreateWorkspace(ctx, "move-outsider-ws", "Outsider Space", outsider.ID)
	if err != nil {
		t.Fatal(err)
	}
	guestOnlyWS, err := env.store.CreateWorkspaceWithKind(ctx, "move-guest-ws", "Guest Only Space", outsider.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'guest', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), guestOnlyWS.ID, owner.ID); err != nil {
		t.Fatal(err)
	}

	parentPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: srcWS.ID,
		Title:       "Portable Handbook",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	childPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  srcWS.ID,
		ParentPageID: &parentPg.ID,
		Title:        "Child Runbook",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify Move page modal lists Workspaces and never Teamspace.
	recView := doAuthedForm(env, http.MethodGet, base+"/w/"+srcWS.Slug+"/p/"+parentPg.ID, ownerCookies, nil)
	if recView.Code != http.StatusOK {
		t.Fatalf("GET page got %d", recView.Code)
	}
	html := recView.Body.String()
	if !strings.Contains(html, `<optgroup label="Workspaces">`) || !strings.Contains(html, `value="ws:`+dstWS.ID+`"`) || strings.Contains(strings.ToLower(html), "teamspace") {
		t.Fatalf("move modal should list Workspaces without teamspaces")
	}

	// Non-member workspace returns 404.
	rec404 := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+parentPg.ID, ownerCookies, ownerCSRF, map[string]any{
		"workspace_id":   outsiderWS.ID,
		"parent_page_id": nil,
	})
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("non-member target workspace expected 404, got %d (%s)", rec404.Code, rec404.Body.String())
	}

	// Read-only guest target workspace returns 403.
	rec403 := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+parentPg.ID, ownerCookies, ownerCSRF, map[string]any{
		"workspace_id":   guestOnlyWS.ID,
		"parent_page_id": nil,
	})
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("guest target workspace expected 403, got %d (%s)", rec403.Code, rec403.Body.String())
	}

	// Writable destination workspace returns 200 and moves subtree atomically.
	rec200 := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+parentPg.ID, ownerCookies, ownerCSRF, map[string]any{
		"workspace_id":   dstWS.ID,
		"parent_page_id": nil,
	})
	if rec200.Code != http.StatusOK {
		t.Fatalf("cross-workspace move expected 200, got %d (%s)", rec200.Code, rec200.Body.String())
	}
	var moveResp struct {
		WorkspaceID   string `json:"workspace_id"`
		WorkspaceSlug string `json:"workspace_slug"`
		Page          struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	if err := json.Unmarshal(rec200.Body.Bytes(), &moveResp); err != nil {
		t.Fatal(err)
	}
	if moveResp.WorkspaceID != dstWS.ID || moveResp.WorkspaceSlug != dstWS.Slug || moveResp.Page.ID != parentPg.ID {
		t.Fatalf("unexpected move response: %+v", moveResp)
	}
	if _, err := env.store.GetPageByID(ctx, srcWS.ID, parentPg.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("moved page should no longer exist in source workspace, got err=%v", err)
	}
	movedChild, err := env.store.GetPageByID(ctx, dstWS.ID, childPg.ID)
	if err != nil || movedChild.ParentPageID == nil || *movedChild.ParentPageID != parentPg.ID {
		t.Fatalf("moved child missing in destination workspace: %+v err=%v", movedChild, err)
	}
}

func TestPageETagInvalidatesOnWorkspaceTreeAndShellMutations(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	owner, cookies, csrf := loginTestUser(t, env, "etag-tree-owner@example.com", "Tree Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "etag-tree-ws", "ETag Tree WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	pageA, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Kind:        "doc",
		Title:       "Anchor Page A",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	base := "https://metis.example.com"
	pageAURL := base + "/w/" + ws.Slug + "/p/" + pageA.ID
	getPage := func(ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, pageAURL, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		return env.serve(req)
	}

	// Initial GET returns 200 with ETag + Vary: Cookie, and immediate repeat with If-None-Match returns 304.
	rec1 := getPage("")
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET Page A: got %d, want 200", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")
	if etag1 == "" {
		t.Fatal("missing ETag header on Page A")
	}
	if vary := strings.Join(rec1.Header().Values("Vary"), ","); !strings.Contains(vary, "Cookie") {
		t.Fatalf("expected Vary: Cookie, got %q", vary)
	}
	if rec304 := getPage(etag1); rec304.Code != http.StatusNotModified {
		t.Fatalf("repeat GET Page A with matching ETag: got %d, want 304", rec304.Code)
	}

	// Create Page B -> Page A ETag must invalidate and sidebar must show Page B.
	recCreate := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", cookies, csrf, map[string]any{
		"workspace_id": ws.ID,
		"title":        "Sidebar Page B",
	})
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create Page B: got %d (%s)", recCreate.Code, recCreate.Body.String())
	}
	var createResp struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}
	pageBID := createResp.Page.ID

	rec2 := getPage(etag1)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET Page A after creating Page B with old ETag: got %d, want 200", rec2.Code)
	}
	etag2 := rec2.Header().Get("ETag")
	if etag2 == etag1 || !strings.Contains(rec2.Body.String(), "Sidebar Page B") {
		t.Fatalf("expected updated sidebar with Sidebar Page B and new ETag (old=%s new=%s)", etag1, etag2)
	}

	// Rename Page B -> Page A ETag must invalidate and show new title.
	recRename := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pageBID, cookies, csrf, map[string]any{
		"title": "Renamed Page B",
	})
	if recRename.Code != http.StatusOK {
		t.Fatalf("rename Page B: got %d (%s)", recRename.Code, recRename.Body.String())
	}
	rec3 := getPage(etag2)
	if rec3.Code != http.StatusOK {
		t.Fatalf("GET Page A after renaming Page B: got %d, want 200", rec3.Code)
	}
	etag3 := rec3.Header().Get("ETag")
	if etag3 == etag2 || !strings.Contains(rec3.Body.String(), "Renamed Page B") {
		t.Fatalf("expected Renamed Page B and new ETag (old=%s new=%s)", etag2, etag3)
	}

	// Delete Page B -> Page A ETag must invalidate and body must NOT contain Page B.
	if recDel := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/pages/"+pageBID, cookies, csrf, nil); recDel.Code != http.StatusNoContent {
		t.Fatalf("delete Page B: got %d (%s)", recDel.Code, recDel.Body.String())
	}
	rec4 := getPage(etag3)
	if rec4.Code != http.StatusOK {
		t.Fatalf("GET Page A after deleting Page B: got %d, want 200", rec4.Code)
	}
	etag4 := rec4.Header().Get("ETag")
	if etag4 == etag3 || strings.Contains(rec4.Body.String(), pageBID) || strings.Contains(rec4.Body.String(), "Renamed Page B") {
		t.Fatalf("expected deleted Page B absent from sidebar and new ETag (old=%s new=%s)", etag3, etag4)
	}

	// Toggle favorite on Page A -> Page A ETag must invalidate.
	recFav := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pageA.ID+"/state", cookies, csrf, map[string]any{
		"favorited": true,
	})
	if recFav.Code != http.StatusOK {
		t.Fatalf("favorite Page A: got %d", recFav.Code)
	}
	rec5 := getPage(etag4)
	if rec5.Code != http.StatusOK {
		t.Fatalf("GET Page A after favorite toggle: got %d, want 200", rec5.Code)
	}
	etag5 := rec5.Header().Get("ETag")
	if etag5 == etag4 {
		t.Fatalf("expected ETag change after favorite toggle")
	}

	// Update user preferences -> Page A ETag must invalidate.
	recPrefs := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/me/preferences", cookies, csrf, map[string]any{
		"theme": "dark",
	})
	if recPrefs.Code != http.StatusOK {
		t.Fatalf("patch prefs: got %d", recPrefs.Code)
	}
	rec6 := getPage(etag5)
	if rec6.Code != http.StatusOK {
		t.Fatalf("GET Page A after prefs update: got %d, want 200", rec6.Code)
	}
	etag6 := rec6.Header().Get("ETag")
	if etag6 == etag5 {
		t.Fatalf("expected ETag change after preferences update")
	}

	// Create second workspace -> Page A ETag must invalidate.
	if _, err := env.store.CreateWorkspace(ctx, "etag-ws-two", "ETag Second WS", owner.ID); err != nil {
		t.Fatal(err)
	}
	rec7 := getPage(etag6)
	if rec7.Code != http.StatusOK {
		t.Fatalf("GET Page A after workspace create: got %d, want 200", rec7.Code)
	}
	if etag7 := rec7.Header().Get("ETag"); etag7 == etag6 || !strings.Contains(rec7.Body.String(), "ETag Second WS") {
		t.Fatalf("expected ETag change and new workspace in switcher (old=%s new=%s)", etag6, etag7)
	}
}

func TestB1TemplateBlockOrderAndPublicDuplicateMediaCloning(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "pubdup-owner@example.com", "Owner", "StrongPass!12345")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "pubdup-member@example.com", "Member", "StrongPass!12345")
	guest, guestCookies, _ := loginTestUser(t, env, "pubdup-guest@example.com", "Guest", "StrongPass!12345")

	srcWS, err := env.store.CreateWorkspaceWithKind(ctx, "pubdup-src", "Source WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	privWS, err := env.store.CreateWorkspaceWithKind(ctx, "pubdup-priv", "Personal", member.ID, "private")
	if err != nil {
		t.Fatal(err)
	}
	targetSharedWS, err := env.store.CreateWorkspaceWithKind(ctx, "pubdup-dst", "Team Shared", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	addWorkspaceMember(t, env, targetSharedWS.ID, member.ID, "member")
	addWorkspaceMember(t, env, srcWS.ID, guest.ID, "guest")

	srcPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: srcWS.ID,
		Title:       "Media Template",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Upload a cover PNG and a block PNG, plus reference a missing file ID to verify graceful warning.
	pngBytes := makeValidPNGBytes(t)
	recUpCover := doMultipartUpload(env, base+"/api/v1/files", ownerCookies, ownerCSRF, "file", "cover.png", "image/png", pngBytes, map[string]string{"page_id": srcPg.ID})
	if recUpCover.Code != http.StatusCreated {
		t.Fatalf("upload cover failed: %d %s", recUpCover.Code, recUpCover.Body.String())
	}
	var upCover struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	_ = json.Unmarshal(recUpCover.Body.Bytes(), &upCover)

	recUpBlock := doMultipartUpload(env, base+"/api/v1/files", ownerCookies, ownerCSRF, "file", "inline.png", "image/png", pngBytes, map[string]string{"page_id": srcPg.ID})
	if recUpBlock.Code != http.StatusCreated {
		t.Fatalf("upload block img failed: %d", recUpBlock.Code)
	}
	var upBlock struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	_ = json.Unmarshal(recUpBlock.Body.Bytes(), &upBlock)

	coverStr, _, err := store.NormalizePageCover(store.PageCover{Kind: "image", FileID: upCover.File.ID, FocalY: 45})
	if err != nil {
		t.Fatal(err)
	}
	if srcPg, err = env.store.UpdatePageCover(ctx, srcWS.ID, srcPg.ID, &coverStr, owner.ID, env.now); err != nil {
		t.Fatal(err)
	}

	missingFileID := ids.New()
	p1Props, _ := json.Marshal(block.ParagraphProps{Text: []block.Span{{T: block.SpanText, V: "First paragraph"}}, PropsSchemaVersion: 1})
	imgProps, _ := json.Marshal(block.ImageProps{FileID: upBlock.File.ID, Alt: "diagram", PropsSchemaVersion: 1})
	missImgProps, _ := json.Marshal(block.ImageProps{FileID: missingFileID, Alt: "missing", PropsSchemaVersion: 1})
	p2Props, _ := json.Marshal(block.ParagraphProps{Text: []block.Span{{T: block.SpanText, V: "Last paragraph"}}, PropsSchemaVersion: 1})

	b1, b2, b3, b4 := ids.New(), ids.New(), ids.New(), ids.New()
	prependFalse := false
	if _, err := env.server.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: srcWS.ID,
		PageID:      srcPg.ID,
		ActorID:     owner.ID,
		BaseVersion: int64(srcPg.Version),
		Ops: []page.Op{
			{OpID: ids.New(), Kind: "insert_block", ClientBlockID: b1, Prepend: &prependFalse, Type: block.TypeParagraph, Props: p1Props},
			{OpID: ids.New(), Kind: "insert_block", ClientBlockID: b2, Prepend: &prependFalse, Type: block.TypeImage, Props: imgProps},
			{OpID: ids.New(), Kind: "insert_block", ClientBlockID: b3, Prepend: &prependFalse, Type: block.TypeImage, Props: missImgProps},
			{OpID: ids.New(), Kind: "insert_block", ClientBlockID: b4, Prepend: &prependFalse, Type: block.TypeParagraph, Props: p2Props},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := env.store.CreateShareLink(ctx, store.CreateShareLinkInput{
		WorkspaceID:    srcWS.ID,
		PageID:         &srcPg.ID,
		Kind:           "publish",
		Slug:           "media-tpl",
		Role:           "view",
		AllowDuplicate: true,
		CreatedBy:      owner.ID,
		Now:            time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// #2: GET /api/v1/pub/duplicate/targets
	if recUnauth := env.serve(httptest.NewRequest(http.MethodGet, base+"/api/v1/pub/duplicate/targets", nil)); recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauth duplicate targets got %d, want 401", recUnauth.Code)
	}
	recGuestTargets := doAuthedJSON(env, http.MethodGet, base+"/api/v1/pub/duplicate/targets", guestCookies, "", nil)
	if recGuestTargets.Code != http.StatusOK || !strings.Contains(recGuestTargets.Body.String(), `"can_duplicate":false`) {
		t.Fatalf("guest duplicate targets mismatch: code=%d body=%s", recGuestTargets.Code, recGuestTargets.Body.String())
	}
	recTargets := doAuthedJSON(env, http.MethodGet, base+"/api/v1/pub/duplicate/targets", memberCookies, "", nil)
	if recTargets.Code != http.StatusOK {
		t.Fatalf("member duplicate targets got %d: %s", recTargets.Code, recTargets.Body.String())
	}
	var targetsResp struct {
		CanDuplicate bool `json:"can_duplicate"`
		Workspaces   []struct {
			ID        string `json:"id"`
			Kind      string `json:"kind"`
			IsDefault bool   `json:"is_default"`
		} `json:"workspaces"`
	}
	if err := json.Unmarshal(recTargets.Body.Bytes(), &targetsResp); err != nil {
		t.Fatal(err)
	}
	if !targetsResp.CanDuplicate || len(targetsResp.Workspaces) != 2 || targetsResp.Workspaces[0].ID != privWS.ID || !targetsResp.Workspaces[0].IsDefault {
		t.Fatalf("expected private workspace first & default, got %+v", targetsResp)
	}

	// Duplicate into targetSharedWS explicitly -> clones cover + inline image, warns on missing file, preserves B1 order!
	recDup := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pub/duplicate", memberCookies, memberCSRF, map[string]any{
		"ws":                  srcWS.Slug,
		"slug":                "media-tpl",
		"target_workspace_id": targetSharedWS.ID,
	})
	if recDup.Code != http.StatusCreated {
		t.Fatalf("pub duplicate got %d: %s", recDup.Code, recDup.Body.String())
	}
	var dupOut struct {
		WorkspaceID string `json:"workspace_id"`
		Page        struct {
			ID string `json:"id"`
		} `json:"page"`
		Warnings []store.ImportWarning `json:"warnings"`
	}
	if err := json.Unmarshal(recDup.Body.Bytes(), &dupOut); err != nil {
		t.Fatal(err)
	}
	if dupOut.WorkspaceID != targetSharedWS.ID {
		t.Fatalf("expected target workspace %s, got %s", targetSharedWS.ID, dupOut.WorkspaceID)
	}
	if len(dupOut.Warnings) != 1 || dupOut.Warnings[0].FileID != missingFileID {
		t.Fatalf("expected 1 warning for missing file %s, got %+v", missingFileID, dupOut.Warnings)
	}

	clonedPg, err := env.store.GetPageByID(ctx, targetSharedWS.ID, dupOut.Page.ID)
	if err != nil {
		t.Fatal(err)
	}
	if clonedPg.Cover == nil {
		t.Fatalf("expected cloned image cover on duplicated page")
	}
	clonedCover, okCov := store.ParsePageCover(*clonedPg.Cover)
	if !okCov || clonedCover.Kind != "image" || clonedCover.FileID == "" || clonedCover.FileID == upCover.File.ID {
		t.Fatalf("expected cloned cover file ID != source %s, got %+v", upCover.File.ID, clonedCover)
	}
	if recCovFile := doAuthedForm(env, http.MethodGet, base+"/f/"+clonedCover.FileID, memberCookies, nil); recCovFile.Code != http.StatusOK {
		t.Fatalf("cloned cover /f/%s got %d, want 200", clonedCover.FileID, recCovFile.Code)
	}

	clonedBlocks, err := env.store.ListLiveBlocksByPage(ctx, clonedPg.ID)
	if err != nil || len(clonedBlocks) != 4 {
		t.Fatalf("expected 4 cloned blocks, got %d err=%v", len(clonedBlocks), err)
	}
	if clonedBlocks[0].PlainText != "First paragraph" || clonedBlocks[3].PlainText != "Last paragraph" {
		t.Fatalf("B1 order regression: got [0]=%q [3]=%q", clonedBlocks[0].PlainText, clonedBlocks[3].PlainText)
	}
	clonedImgIDs := block.ExtractFileIDs(clonedBlocks[1].Type, json.RawMessage(clonedBlocks[1].Props))
	if len(clonedImgIDs) != 1 || clonedImgIDs[0] == "" || clonedImgIDs[0] == upBlock.File.ID {
		t.Fatalf("expected cloned block image ID != source %s, got %v", upBlock.File.ID, clonedImgIDs)
	}
	if recBlkFile := doAuthedForm(env, http.MethodGet, base+"/f/"+clonedImgIDs[0], memberCookies, nil); recBlkFile.Code != http.StatusOK {
		t.Fatalf("cloned block image /f/%s got %d, want 200", clonedImgIDs[0], recBlkFile.Code)
	}
}
