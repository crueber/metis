package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func addWorkspaceMember(t *testing.T, env *testEnv, wsID, userID, role string) {
	t.Helper()
	if _, err := env.store.Writer().ExecContext(context.Background(),
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, ?, datetime('now'), datetime('now'));`,
		ids.New(), wsID, userID, role); err != nil {
		t.Fatalf("insert membership(%s,%s): %v", userID, role, err)
	}
}

func doJSONReq(t *testing.T, env *testEnv, method, rawURL string, cookies []*http.Cookie, csrf string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, rawURL, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", "https://metis.example.com")
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(rec, req)
	return rec
}

func TestSecurityF1DuplicateRestrictedPage(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "f1-alice@acme.test", "Alice F1", "CorrectHorseBattery1!")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "f1-bob@acme.test", "Bob F1", "CorrectHorseBattery1!")
	carol, carolCookies, _ := loginTestUser(t, env, "f1-carol@acme.test", "Carol F1", "CorrectHorseBattery1!")
	dave, daveCookies, daveCSRF := loginTestUser(t, env, "f1-dave@acme.test", "Dave F1", "CorrectHorseBattery1!")

	ws, err := env.store.CreateWorkspace(ctx, "f1-ws", "F1 Workspace", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	addWorkspaceMember(t, env, ws.ID, bob.ID, "member")
	addWorkspaceMember(t, env, ws.ID, carol.ID, "member")
	addWorkspaceMember(t, env, ws.ID, dave.ID, "member")

	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "engineering", "Engineering", "terracotta", "🚀", "editor")
	if err != nil {
		t.Fatalf("CreateTeamspace: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &ts.ID,
		Title:       "Restricted Secrets",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	// Restrict page (no general role), grant Bob view-only, Dave full access, Carol nothing.
	recRestrict := doJSONReq(t, env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", aliceCookies, aliceCSRF, map[string]any{
		"restricted":   true,
		"general_role": nil,
	})
	if recRestrict.Code != http.StatusOK {
		t.Fatalf("restrict page: got %d body=%s", recRestrict.Code, recRestrict.Body.String())
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, pg.ID, bob.ID, "view", alice.ID, time.Now().UTC()); err != nil {
		t.Fatalf("grant bob view: %v", err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, pg.ID, dave.ID, "full", alice.ID, time.Now().UTC()); err != nil {
		t.Fatalf("grant dave full: %v", err)
	}

	// Sanity: Carol cannot view the original restricted page.
	if rec := doJSONReq(t, env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/snapshot", carolCookies, "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected Carol 403 on original restricted page, got %d", rec.Code)
	}

	// F1a: Bob (view-only grantee) MUST be denied duplicating the restricted page.
	if rec := doJSONReq(t, env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/duplicate", bobCookies, bobCSRF, map[string]any{}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected Bob view-only duplicate 403, got %d body=%s", rec.Code, rec.Body.String())
	}

	// F1b: Dave (full-access grantee) CAN duplicate, and the copy MUST preserve restriction + ACLs (Carol STILL 403).
	recDup := doJSONReq(t, env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/duplicate", daveCookies, daveCSRF, map[string]any{})
	if recDup.Code != http.StatusCreated {
		t.Fatalf("expected Dave duplicate 201, got %d body=%s", recDup.Code, recDup.Body.String())
	}
	var dupResp struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	if err := json.Unmarshal(recDup.Body.Bytes(), &dupResp); err != nil || dupResp.Page.ID == "" {
		t.Fatalf("decode dup response: %v body=%s", err, recDup.Body.String())
	}
	copyPg, err := env.store.GetPageByID(ctx, ws.ID, dupResp.Page.ID)
	if err != nil {
		t.Fatalf("GetPageByID copy: %v", err)
	}
	if !copyPg.Restricted {
		t.Fatalf("expected duplicated copy of restricted page to have restricted=true")
	}
	if rec := doJSONReq(t, env, http.MethodGet, base+"/api/v1/pages/"+copyPg.ID+"/snapshot", carolCookies, "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected Carol 403 on duplicated restricted copy, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, env, http.MethodGet, base+"/api/v1/pages/"+copyPg.ID+"/snapshot", daveCookies, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("expected Dave 200 on duplicated restricted copy, got %d body=%s", rec.Code, rec.Body.String())
	}

	// F1c: Child under restricted parent — Bob still denied 403, Alice's copy preserves restriction.
	childPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		TeamspaceID:  &ts.ID,
		ParentPageID: &pg.ID,
		Title:        "Restricted Child",
		CreatedBy:    alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage child: %v", err)
	}
	if rec := doJSONReq(t, env, http.MethodPost, base+"/api/v1/pages/"+childPg.ID+"/duplicate", bobCookies, bobCSRF, map[string]any{}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected Bob 403 duplicating child of restricted parent, got %d", rec.Code)
	}
}

func TestSecurityF2RestoreUnderTrashedRestrictedParent(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "f2-alice@acme.test", "Alice F2", "CorrectHorseBattery1!")
	carol, carolCookies, _ := loginTestUser(t, env, "f2-carol@acme.test", "Carol F2", "CorrectHorseBattery1!")

	ws, err := env.store.CreateWorkspace(ctx, "f2-ws", "F2 Workspace", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	addWorkspaceMember(t, env, ws.ID, carol.ID, "member")
	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "ops", "Ops", "sage", "⚙", "editor")
	if err != nil {
		t.Fatalf("CreateTeamspace: %v", err)
	}

	parent, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &ts.ID,
		Title:       "Restricted Parent",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage parent: %v", err)
	}
	if rec := doJSONReq(t, env, http.MethodPatch, base+"/api/v1/pages/"+parent.ID+"/share", aliceCookies, aliceCSRF, map[string]any{
		"restricted":   true,
		"general_role": nil,
	}); rec.Code != http.StatusOK {
		t.Fatalf("restrict parent: %d %s", rec.Code, rec.Body.String())
	}
	child, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		TeamspaceID:  &ts.ID,
		ParentPageID: &parent.ID,
		Title:        "Child Secret",
		CreatedBy:    alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage child: %v", err)
	}
	if rec := doJSONReq(t, env, http.MethodGet, base+"/api/v1/pages/"+child.ID+"/snapshot", carolCookies, "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected Carol 403 on child before trash, got %d", rec.Code)
	}

	// Trash parent (cascades soft delete to child).
	if err := env.store.DeletePageSoft(ctx, ws.ID, parent.ID, alice.ID, time.Now().UTC()); err != nil {
		t.Fatalf("DeletePageSoft parent: %v", err)
	}

	// Restore ONLY the child while parent remains trashed -> detaches to root, MUST preserve restriction!
	form := url.Values{"csrf_token": {aliceCSRF}}
	reqRes := httptest.NewRequest(http.MethodPost, base+"/w/"+ws.Slug+"/trash/"+child.ID+"/restore", strings.NewReader(form.Encode()))
	reqRes.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqRes.Header.Set("Origin", base)
	for _, c := range aliceCookies {
		reqRes.AddCookie(c)
	}
	recRes := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recRes, reqRes)
	if recRes.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on restore, got %d body=%s", recRes.Code, recRes.Body.String())
	}

	restoredChild, err := env.store.GetPageByID(ctx, ws.ID, child.ID)
	if err != nil {
		t.Fatalf("GetPageByID restored child: %v", err)
	}
	if restoredChild.ParentPageID != nil {
		t.Fatalf("expected detached child parent_page_id=nil, got %v", *restoredChild.ParentPageID)
	}
	if !restoredChild.Restricted {
		t.Fatalf("expected restored child to preserve restricted=true when detached from trashed restricted parent")
	}
	if rec := doJSONReq(t, env, http.MethodGet, base+"/api/v1/pages/"+child.ID+"/snapshot", carolCookies, "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected Carol STILL 403 after child restore under trashed restricted parent, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, env, http.MethodGet, base+"/api/v1/pages/"+child.ID+"/snapshot", aliceCookies, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("expected Alice 200 on restored child, got %d", rec.Code)
	}
}

func TestSecurityF3AndU4ShareLinkExpiryAndOriginNull(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "f3-alice@acme.test", "Alice F3", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "f3-ws", "F3 Workspace", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Share Security Doc",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	// F3: expires_in_hours=0, -1, 2161 must ALL be rejected with 422.
	for _, bad := range []int{0, -1, 2161} {
		rec := doJSONReq(t, env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/share/links", aliceCookies, aliceCSRF, map[string]any{
			"role":             "view",
			"expires_in_hours": bad,
		})
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expires_in_hours=%d: expected 422, got %d body=%s", bad, rec.Code, rec.Body.String())
		}
	}

	// F3: omitted expires_in_hours defaults to 168h (never NULL).
	recDef := doJSONReq(t, env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/share/links", aliceCookies, aliceCSRF, map[string]any{
		"role": "view",
	})
	if recDef.Code != http.StatusCreated {
		t.Fatalf("default expiry share link: expected 201, got %d body=%s", recDef.Code, recDef.Body.String())
	}
	var defResp struct {
		Link struct {
			ExpiresAt *time.Time `json:"expires_at"`
		} `json:"link"`
	}
	if err := json.Unmarshal(recDef.Body.Bytes(), &defResp); err != nil || defResp.Link.ExpiresAt == nil {
		t.Fatalf("expected non-nil default expires_at, got err=%v body=%s", err, recDef.Body.String())
	}
	delta := defResp.Link.ExpiresAt.Sub(env.server.nowFn().UTC())
	if delta < 167*time.Hour || delta > 169*time.Hour {
		t.Fatalf("expected ~168h default expiry, got %v", delta)
	}

	// U4: password-protected comment share link works when Chromium sends Origin: null (Referrer-Policy: no-referrer).
	recLink := doJSONReq(t, env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/share/links", aliceCookies, aliceCSRF, map[string]any{
		"role":             "comment",
		"expires_in_hours": 24,
		"password":         "share-secret-pass",
	})
	if recLink.Code != http.StatusCreated {
		t.Fatalf("create password comment share link: %d %s", recLink.Code, recLink.Body.String())
	}
	var linkResp struct {
		Link struct {
			Token string `json:"token"`
		} `json:"link"`
	}
	if err := json.Unmarshal(recLink.Body.Bytes(), &linkResp); err != nil || linkResp.Link.Token == "" {
		t.Fatalf("decode link resp: %v", err)
	}
	shareURL := base + "/s/" + linkResp.Link.Token

	// GET /s/{token} -> 200 with Referrer-Policy: no-referrer & csrf_token
	recGet := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, shareURL, nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET share link: %d", recGet.Code)
	}
	if got := recGet.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("expected Referrer-Policy=no-referrer, got %q", got)
	}
	csrfRe := regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)
	unlockRe := regexp.MustCompile(`name="unlock_token"\s+value="([^"]+)"`)
	cm := csrfRe.FindStringSubmatch(recGet.Body.String())
	if len(cm) < 2 {
		t.Fatalf("missing csrf_token in share password form")
	}
	shareCSRF := cm[1]

	// POST unlock with Origin: null (Chromium no-referrer behavior) -> MUST succeed (200) and return unlock_token!
	postShare := func(vals url.Values, origin, fetchSite string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, shareURL, strings.NewReader(vals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", fetchSite)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		return rec
	}

	recUnlock := postShare(url.Values{"csrf_token": {shareCSRF}, "password": {"share-secret-pass"}}, "null", "same-origin")
	if recUnlock.Code != http.StatusOK {
		t.Fatalf("unlock with Origin: null expected 200, got %d body=%s", recUnlock.Code, recUnlock.Body.String())
	}
	um := unlockRe.FindStringSubmatch(recUnlock.Body.String())
	if len(um) < 2 {
		t.Fatalf("expected unlock_token in unlocked comment form, body=%s", recUnlock.Body.String())
	}
	unlockTok := um[1]

	// POST comment with Origin: null + csrf_token + unlock_token -> MUST succeed (200) and persist comment!
	recComment := postShare(url.Values{
		"csrf_token":   {shareCSRF},
		"unlock_token": {unlockTok},
		"body":         {"Chromium Origin-null share comment"},
	}, "null", "same-origin")
	if recComment.Code != http.StatusOK || !strings.Contains(recComment.Body.String(), "Chromium Origin-null share comment") {
		t.Fatalf("comment with Origin: null expected 200 with comment text, got %d body=%s", recComment.Code, recComment.Body.String())
	}

	// Negative security checks: cross-origin Origin, cross-site Sec-Fetch-Site, and missing CSRF MUST all be 403!
	if rec := postShare(url.Values{"csrf_token": {shareCSRF}, "password": {"share-secret-pass"}}, "https://evil.example", "cross-site"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin unlock expected 403, got %d", rec.Code)
	}
	if rec := postShare(url.Values{"csrf_token": {shareCSRF}, "password": {"share-secret-pass"}}, "null", "cross-site"); rec.Code != http.StatusForbidden {
		t.Fatalf("Origin: null with Sec-Fetch-Site: cross-site expected 403, got %d", rec.Code)
	}
	if rec := postShare(url.Values{"password": {"share-secret-pass"}}, "null", "same-origin"); rec.Code != http.StatusForbidden {
		t.Fatalf("Origin: null without csrf_token expected 403, got %d", rec.Code)
	}
}
