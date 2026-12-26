package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func makeValidPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{R: 194, G: 89, B: 52, A: 255})
	var buf bytes.Buffer
	enc := &png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func doMultipartUpload(env *testEnv, targetURL string, cookies []*http.Cookie, csrfTok, fieldFile, filename, contentType string, fileBytes []byte, extraFields map[string]string) *httptest.ResponseRecorder {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range extraFields {
		_ = mw.WriteField(k, v)
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, fieldFile, filename))
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	part, _ := mw.CreatePart(h)
	_, _ = part.Write(fileBytes)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, targetURL, &body)
	req.Header.Set("Origin", "https://metis.example.com")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if csrfTok != "" {
		req.Header.Set("X-CSRF-Token", csrfTok)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return env.serve(req)
}

func TestD5SharingPublishInvitesAccessRequestsAndACL(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "d5-owner@example.com", "Maya Owner", "strong-d5-owner-pass-123")
	editor, editorCookies, editorCSRF := loginTestUser(t, env, "d5-editor@example.com", "Liam Editor", "strong-d5-editor-pass-123")
	outsider, outsiderCookies, outsiderCSRF := loginTestUser(t, env, "d5-outsider@example.com", "Nora Member", "strong-d5-outsider-pass-123")

	ws, err := env.store.CreateWorkspace(ctx, "d5-acme", "D5 Acme", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{editor.ID, outsider.ID} {
		if _, err := env.store.Writer().ExecContext(ctx,
			`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
			ids.New(), ws.ID, uid); err != nil {
			t.Fatal(err)
		}
	}

	ownerMem, _ := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	editorMem, _ := env.store.GetWorkspaceMembership(ctx, ws.ID, editor.ID)

	// Private page owned by editor (for R7 admin_override + access request + invite + publish tests).
	privPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   ws.ID,
		OwnerMemberID: &editorMem.ID,
		Title:         "Editor Roadmap",
		CreatedBy:     editor.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Restricted parent & child in workspace (R9 subtree restriction).
	restrictedParent, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Board Strategy",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, restrictedParent.ID, owner.ID, "full", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}
	restrTrue := true
	if _, err := env.store.UpdatePageShareSettings(ctx, ws.ID, restrictedParent.ID, nil, false, &restrTrue, nil, env.now); err != nil {
		t.Fatal(err)
	}
	restrictedChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &restrictedParent.ID,
		Title:        "Confidential M&A Memo",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Outsider is denied access to editor's privPage & restrictedChild -> renders access_denied.html (403)
	recDenied := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+privPage.ID, outsiderCookies, nil)
	if recDenied.Code != http.StatusForbidden || !strings.Contains(recDenied.Body.String(), "Request access") {
		t.Fatalf("expected access_denied 403, got %d body=%s", recDenied.Code, recDenied.Body.String())
	}
	recRestrDenied := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+restrictedChild.ID, outsiderCookies, nil)
	if recRestrDenied.Code != http.StatusForbidden {
		t.Fatalf("restricted child should deny outsider (403), got %d", recRestrDenied.Code)
	}

	// 2. R7 Admin override audited when workspace owner views editor's private page
	recAdminView := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+privPage.ID, ownerCookies, nil)
	if recAdminView.Code != http.StatusOK {
		t.Fatalf("owner admin_override view got %d: %s", recAdminView.Code, recAdminView.Body.String())
	}

	// 3. A39 Outsider requests edit access -> A25 page edit CANNOT decide (403), editor (owner of privPage -> full) approves!
	reqAccessBody, _ := json.Marshal(map[string]any{"desired_role": "edit"})
	recReq := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+privPage.ID+"/access-requests", outsiderCookies, outsiderCSRF, nil, reqAccessBody)
	if recReq.Code != http.StatusCreated {
		t.Fatalf("A39 access request got %d: %s", recReq.Code, recReq.Body.String())
	}
	var reqResp struct {
		AccessRequest struct {
			ID string `json:"id"`
		} `json:"access_request"`
	}
	_ = json.Unmarshal(recReq.Body.Bytes(), &reqResp)

	// Give a third-party viewer/edit grant on a workspace page to verify R5: page edit cannot decide access requests or share!
	sharedPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   ws.ID,
		OwnerMemberID: &ownerMem.ID,
		Title:         "Owner Shared Doc",
		CreatedBy:     owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, sharedPage.ID, editor.ID, "edit", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}
	// A26 (F10): page edit CANNOT read share settings/grantee emails (403); full/owner gets 200
	recA26 := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+sharedPage.ID+"/share", editorCookies, "", nil, nil)
	if recA26.Code != http.StatusForbidden {
		t.Fatalf("A26 for page edit got %d, want 403: %s", recA26.Code, recA26.Body.String())
	}
	recA26Owner := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+sharedPage.ID+"/share", ownerCookies, "", nil, nil)
	if recA26Owner.Code != http.StatusOK || !strings.Contains(recA26Owner.Body.String(), `"can_share":true`) {
		t.Fatalf("A26 for owner got %d: %s", recA26Owner.Code, recA26Owner.Body.String())
	}
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+sharedPage.ID+"/share/links", editorCookies, editorCSRF, nil, []byte(`{"role":"view"}`)); rec.Code != http.StatusForbidden {
		t.Fatalf("R5 page edit share link create got %d, want 403", rec.Code)
	}
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+sharedPage.ID+"/share", editorCookies, editorCSRF, nil, []byte(`{"published":true}`)); rec.Code != http.StatusForbidden {
		t.Fatalf("R5 page edit publish got %d, want 403", rec.Code)
	}

	// Editor owns privPage -> approves outsider's access request via A25 -> outsider gains edit access + notification!
	recDecide := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/access-requests/"+reqResp.AccessRequest.ID+"/decide", editorCookies, editorCSRF, nil, []byte(`{"decision":"approve"}`))
	if recDecide.Code != http.StatusOK {
		t.Fatalf("A25 approve got %d: %s", recDecide.Code, recDecide.Body.String())
	}
	recAfterGrant := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+privPage.ID, outsiderCookies, nil)
	if recAfterGrant.Code != http.StatusOK {
		t.Fatalf("outsider after A25 approval got %d: %s", recAfterGrant.Code, recAfterGrant.Body.String())
	}

	// 4. A30 invite existing member + A42 remove grant bumps acl_epoch -> outsider immediately loses access!
	recInvExisting := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+sharedPage.ID+"/invite", ownerCookies, ownerCSRF, nil, []byte(`{"email":"d5-outsider@example.com","role":"view"}`))
	if recInvExisting.Code != http.StatusCreated {
		t.Fatalf("A30 invite existing member got %d: %s", recInvExisting.Code, recInvExisting.Body.String())
	}
	var grantResp struct {
		Grant struct {
			ID string `json:"ID"`
		} `json:"grant"`
	}
	_ = json.Unmarshal(recInvExisting.Body.Bytes(), &grantResp)
	if rec := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+sharedPage.ID, outsiderCookies, nil); rec.Code != http.StatusOK {
		t.Fatalf("outsider after A30 grant got %d", rec.Code)
	}
	recRevokeGrant := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+sharedPage.ID+"/share/grants/"+grantResp.Grant.ID, ownerCookies, ownerCSRF, nil, []byte(`{"role":null}`))
	if recRevokeGrant.Code != http.StatusOK {
		t.Fatalf("A42 remove grant got %d: %s", recRevokeGrant.Code, recRevokeGrant.Body.String())
	}
	if rec := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+sharedPage.ID, outsiderCookies, nil); rec.Code != http.StatusForbidden && rec.Code != http.StatusSeeOther {
		t.Fatalf("outsider after A42 removal got %d, want 403 or 303", rec.Code)
	}
	outsiderCookies, outsiderCSRF = loginExistingCookies(t, env, base, "d5-outsider@example.com", "strong-d5-outsider-pass-123")
	if rec := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+sharedPage.ID, outsiderCookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("outsider re-authed after A42 removal got %d, want 403", rec.Code)
	}

	// 5. A29 Publish /pub/{slug}: chrome-free public renderer, X-Metis-Purge-Tag, noindex, zero Set-Cookie, unpublish -> 404
	recPub := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+sharedPage.ID+"/share", ownerCookies, ownerCSRF, nil, []byte(`{"published":true,"allow_index":false}`))
	if recPub.Code != http.StatusOK || recPub.Header().Get("X-Metis-Purge-Tag") == "" {
		t.Fatalf("A29 publish got %d purge=%q body=%s", recPub.Code, recPub.Header().Get("X-Metis-Purge-Tag"), recPub.Body.String())
	}
	var pubResp struct {
		Publish struct {
			Slug string `json:"slug"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(recPub.Body.Bytes(), &pubResp)

	recPublicGet := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+pubResp.Publish.Slug, nil))
	if recPublicGet.Code != http.StatusOK {
		t.Fatalf("H13 GET /pub/ got %d: %s", recPublicGet.Code, recPublicGet.Body.String())
	}
	if len(recPublicGet.Result().Cookies()) != 0 {
		t.Fatalf("H13 /pub/ MUST NOT set any cookies: %+v", recPublicGet.Result().Cookies())
	}
	if recPublicGet.Header().Get("X-Robots-Tag") != "noindex, nofollow" || recPublicGet.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("H13 headers mismatch: robots=%q ref=%q", recPublicGet.Header().Get("X-Robots-Tag"), recPublicGet.Header().Get("Referrer-Policy"))
	}
	pubHTML := recPublicGet.Body.String()
	if strings.Contains(pubHTML, "sidebar") || strings.Contains(pubHTML, "editor.js") {
		t.Fatalf("H13 public HTML leaked workspace chrome or editor JS")
	}

	// Unpublish -> immediate 404
	recUnpub := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+sharedPage.ID+"/share", ownerCookies, ownerCSRF, nil, []byte(`{"published":false}`))
	if recUnpub.Code != http.StatusOK {
		t.Fatalf("A29 unpublish got %d", recUnpub.Code)
	}
	if rec := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+pubResp.Publish.Slug, nil)); rec.Code != http.StatusNotFound {
		t.Fatalf("H13 after unpublish got %d, want 404", rec.Code)
	}

	// 6. A27 + H23 /s/{token}: password protection, comment role, zero session cookie, revoke -> 410!
	linkReq, _ := json.Marshal(map[string]any{
		"role":     "comment",
		"password": "share-secret-password-99",
	})
	recLink := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+sharedPage.ID+"/share/links", ownerCookies, ownerCSRF, nil, linkReq)
	if recLink.Code != http.StatusCreated {
		t.Fatalf("A27 share link got %d: %s", recLink.Code, recLink.Body.String())
	}
	var linkResp struct {
		Link struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		} `json:"link"`
	}
	_ = json.Unmarshal(recLink.Body.Bytes(), &linkResp)

	// GET /s/{token} shows password prompt, link-scoped CSRF token, and zero cookies
	recSharePrompt := env.serve(httptest.NewRequest(http.MethodGet, base+"/s/"+linkResp.Link.Token, nil))
	if recSharePrompt.Code != http.StatusOK || !strings.Contains(recSharePrompt.Body.String(), `name="password"`) || len(recSharePrompt.Result().Cookies()) != 0 {
		t.Fatalf("H23 password prompt failed: code=%d cookies=%d", recSharePrompt.Code, len(recSharePrompt.Result().Cookies()))
	}
	reShareCSRF := regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)
	csrfMatch := reShareCSRF.FindStringSubmatch(recSharePrompt.Body.String())
	if len(csrfMatch) < 2 {
		t.Fatalf("H23 password prompt missing link-scoped csrf_token: %s", recSharePrompt.Body.String())
	}
	shareCSRF := csrfMatch[1]

	// POST /s/{token} with valid password + comment + CSRF posts comment with ZERO Set-Cookie!
	shareForm := url.Values{"password": {"share-secret-password-99"}, "body": {"External share comment"}, "csrf_token": {shareCSRF}}
	reqSharePost := httptest.NewRequest(http.MethodPost, base+"/s/"+linkResp.Link.Token, strings.NewReader(shareForm.Encode()))
	reqSharePost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqSharePost.Header.Set("Origin", base)
	recSharePost := env.serve(reqSharePost)
	if recSharePost.Code != http.StatusOK || !strings.Contains(recSharePost.Body.String(), "External share comment") || len(recSharePost.Result().Cookies()) != 0 {
		t.Fatalf("H23 share comment POST failed: code=%d cookies=%d body=%s", recSharePost.Code, len(recSharePost.Result().Cookies()), recSharePost.Body.String())
	}

	// Wrong password -> 403
	badShareForm := url.Values{"password": {"wrong-pass"}, "csrf_token": {shareCSRF}}
	reqBadShare := httptest.NewRequest(http.MethodPost, base+"/s/"+linkResp.Link.Token, strings.NewReader(badShareForm.Encode()))
	reqBadShare.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBadShare.Header.Set("Origin", base)
	if rec := env.serve(reqBadShare); rec.Code != http.StatusForbidden {
		t.Fatalf("H23 bad password got %d, want 403", rec.Code)
	}

	// A28 revoke -> H23 returns 410 Gone
	recDelLink := doAuthedJSONWithHeaders(env, http.MethodDelete, base+"/api/v1/share-links/"+linkResp.Link.ID, ownerCookies, ownerCSRF, nil, nil)
	if recDelLink.Code != http.StatusNoContent {
		t.Fatalf("A28 delete share link got %d", recDelLink.Code)
	}
	if rec := env.serve(httptest.NewRequest(http.MethodGet, base+"/s/"+linkResp.Link.Token, nil)); rec.Code != http.StatusGone {
		t.Fatalf("H23 revoked share link got %d, want 410", rec.Code)
	}

	// 7. A30 pending workspace invite + H22 /invites/{token} (requires verified email FR-089!)
	recInvUnknown := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+sharedPage.ID+"/invite", ownerCookies, ownerCSRF, nil, []byte(`{"email":"newbie@example.com","role":"comment"}`))
	if recInvUnknown.Code != http.StatusCreated {
		t.Fatalf("A30 invite unknown email got %d: %s", recInvUnknown.Code, recInvUnknown.Body.String())
	}
	var invResp struct {
		InviteURL string `json:"invite_url"`
	}
	_ = json.Unmarshal(recInvUnknown.Body.Bytes(), &invResp)
	invTok := strings.TrimPrefix(invResp.InviteURL, base+"/invites/")

	// Create unverified newbie user -> cannot accept invite until email verified!
	if _, err := env.depsSignupOrCreateUnverified(t, base, "newbie@example.com", "Newbie User", "strong-newbie-pass-123"); err != nil {
		t.Fatal(err)
	}
	newbieCookies, newbieCSRF := loginExistingCookies(t, env, base, "newbie@example.com", "strong-newbie-pass-123")
	recUnverInv := doAuthedForm(env, http.MethodPost, base+"/invites/"+invTok, newbieCookies, url.Values{"csrf_token": {newbieCSRF}})
	if recUnverInv.Code != http.StatusForbidden {
		t.Fatalf("FR-089 unverified invite accept got %d, want 403", recUnverInv.Code)
	}

	// Verify newbie directly via Store -> accept invite -> 303 to sharedPage!
	newbieUser, err := env.store.GetUserByEmail(ctx, "newbie@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail newbie: %v", err)
	}
	if err := env.store.VerifyUserEmail(ctx, newbieUser.ID, env.server.nowFn().UTC()); err != nil {
		t.Fatalf("VerifyUserEmail newbie: %v", err)
	}
	recAccept := doAuthedForm(env, http.MethodPost, base+"/invites/"+invTok, newbieCookies, url.Values{"csrf_token": {newbieCSRF}})
	if recAccept.Code != http.StatusSeeOther || !strings.Contains(recAccept.Header().Get("Location"), sharedPage.ID) {
		t.Fatalf("H22 verified invite accept got %d loc=%q", recAccept.Code, recAccept.Header().Get("Location"))
	}
	// Newbie now has comment access (not edit) on sharedPage!
	if rec := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+sharedPage.ID, newbieCookies, nil); rec.Code != http.StatusOK {
		t.Fatalf("newbie view sharedPage got %d", rec.Code)
	}

	// 8. H6 Inbox + A22..A24 Notifications & Read-all
	reqInbox := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/inbox", nil)
	for _, c := range outsiderCookies {
		reqInbox.AddCookie(c)
	}
	recInbox := env.serve(reqInbox)
	if recInbox.Code != http.StatusOK || !strings.Contains(recInbox.Body.String(), "islands/inbox.js") {
		t.Fatalf("H6 inbox failed: code=%d", recInbox.Code)
	}
	recNotifs := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/notifications?workspace_id="+ws.ID, outsiderCookies, "", nil, nil)
	if recNotifs.Code != http.StatusOK {
		t.Fatalf("A22 list notifications got %d", recNotifs.Code)
	}
	recReadAll := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/notifications/read-all?workspace_id="+ws.ID, outsiderCookies, outsiderCSRF, nil, nil)
	if recReadAll.Code != http.StatusOK || !strings.Contains(recReadAll.Body.String(), `"unread":0`) {
		t.Fatalf("A24 read-all got %d: %s", recReadAll.Code, recReadAll.Body.String())
	}

	// 9. A31 + A32 Files: valid PNG succeeds, SVG rejected 415, unauthenticated /f/{id} rejected 403, authorized gets image, unauthorized gets 403!
	pngBytes := makeValidPNGBytes(t)
	recUp := doMultipartUpload(env, base+"/api/v1/files", editorCookies, editorCSRF, "file", "diagram.png", "image/png", pngBytes, map[string]string{"page_id": privPage.ID})
	if recUp.Code != http.StatusCreated {
		t.Fatalf("A31 valid PNG got %d: %s", recUp.Code, recUp.Body.String())
	}
	var upResp struct {
		File struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"file"`
	}
	_ = json.Unmarshal(recUp.Body.Bytes(), &upResp)

	// SVG rejected 415
	recSVG := doMultipartUpload(env, base+"/api/v1/files", editorCookies, editorCSRF, "file", "evil.svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), map[string]string{"page_id": privPage.ID})
	if recSVG.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("A31 SVG got %d, want 415: %s", recSVG.Code, recSVG.Body.String())
	}

	// Unauthenticated /f/{id} -> 401
	if rec := env.serve(httptest.NewRequest(http.MethodGet, base+upResp.File.URL, nil)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /f/{id} got %d, want 401", rec.Code)
	}
	// Newbie (no access to privPage) -> 404
	if rec := doAuthedForm(env, http.MethodGet, base+upResp.File.URL, newbieCookies, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unauthorized user /f/{id} got %d, want 404", rec.Code)
	}
	// Editor -> 200 image/png + X-Content-Type-Options: nosniff
	recFile := doAuthedForm(env, http.MethodGet, base+upResp.File.URL, editorCookies, nil)
	if recFile.Code != http.StatusOK || recFile.Header().Get("Content-Type") != "image/png" || recFile.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("authorized /f/{id} failed: code=%d ct=%q", recFile.Code, recFile.Header().Get("Content-Type"))
	}
}

func (e *testEnv) depsSignupOrCreateUnverified(t *testing.T, base, email, name, pw string) (string, error) {
	t.Helper()
	if _, err := e.store.CreateUser(context.Background(), email, "", name, false); err != nil {
		return "", err
	}
	return email, nil
}

func loginExistingCookies(t *testing.T, env *testEnv, base, email, pw string) ([]*http.Cookie, string) {
	t.Helper()
	ctx := context.Background()
	u, err := env.store.GetUserByEmail(ctx, email)
	if err != nil {
		t.Fatalf("loginExistingCookies GetUserByEmail(%s): %v", email, err)
	}
	rawTok, sess, err := env.auth.CreateSession(ctx, u, nil, "Mozilla/5.0", "192.0.2.11")
	if err != nil {
		t.Fatalf("loginExistingCookies CreateSession(%s): %v", email, err)
	}
	csrfTok, err := auth.GenerateCSRFToken([]byte("0123456789abcdef0123456789abcdef"), sess.ID)
	if err != nil {
		t.Fatalf("loginExistingCookies GenerateCSRFToken: %v", err)
	}
	return []*http.Cookie{
		{Name: auth.SessionCookieName, Value: rawTok},
		{Name: auth.CSRFCookieName, Value: csrfTok},
	}, csrfTok
}

func TestD5StandaloneZeroPortInboxAndFileUpload(t *testing.T) {
	env := newTestEnv(t, true, true)
	ctx := context.Background()

	ownerID := env.server.deps.StandaloneOwner.UserID
	wsID := env.server.deps.StandaloneOwner.WorkspaceID
	ws, err := env.store.GetWorkspaceByID(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Local Attachments",
		CreatedBy:   ownerID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Render inbox zero-port (H6) and page with calm standalone share notice (H7)
	recInbox := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost/w/"+ws.Slug+"/inbox", nil))
	if recInbox.Code != http.StatusOK || !strings.Contains(recInbox.Body.String(), "Inbox") {
		t.Fatalf("standalone H6 inbox failed: code=%d", recInbox.Code)
	}
	recPage := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost/w/"+ws.Slug+"/p/"+pg.ID, nil))
	if recPage.Code != http.StatusOK || !strings.Contains(recPage.Body.String(), "standalone desktop mode") {
		t.Fatalf("standalone H7 share notice missing: code=%d", recPage.Code)
	}

	// Upload PNG + serve zero-port
	recUp := doMultipartUpload(env, "wails://wails.localhost/api/v1/files", nil, "", "file", "local.png", "image/png", makeValidPNGBytes(t), map[string]string{"page_id": pg.ID})
	if recUp.Code != http.StatusCreated {
		t.Fatalf("standalone A31 upload failed: code=%d body=%s", recUp.Code, recUp.Body.String())
	}
	var upResp struct {
		File struct {
			URL string `json:"url"`
		} `json:"file"`
	}
	_ = json.Unmarshal(recUp.Body.Bytes(), &upResp)

	recServe := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost"+upResp.File.URL, nil))
	if recServe.Code != http.StatusOK || recServe.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("standalone /f/{id} failed: code=%d ct=%q", recServe.Code, recServe.Header().Get("Content-Type"))
	}
}

func TestPublicPageWorkspaceSlugCanonicalAndFallback(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	owner, cookies, csrf := loginTestUser(t, env, "pub-ws-owner@example.com", "Pub WS Owner", "StrongPass!1234")
	ws1, err := env.store.CreateWorkspaceWithKind(ctx, "shared", "Shared", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	ws2, err := env.store.CreateWorkspaceWithKind(ctx, "docs", "Docs", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	p1, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws1.ID, Kind: "doc", Title: "Lipsum", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws2.ID, Kind: "doc", Title: "Lipsum", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	base := "https://metis.example.com"
	publish := func(pageID string) struct {
		Publish struct {
			Published bool   `json:"published"`
			Slug      string `json:"slug"`
			URL       string `json:"url"`
		} `json:"publish"`
	} {
		rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pageID+"/share", cookies, csrf, nil, []byte(`{"published":true}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("publish %s: got %d %s", pageID, rec.Code, rec.Body.String())
		}
		var out struct {
			Publish struct {
				Published bool   `json:"published"`
				Slug      string `json:"slug"`
				URL       string `json:"url"`
			} `json:"publish"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	opaqueRe := regexp.MustCompile(`^[0-9a-f]{12}$`)

	pub1 := publish(p1.ID)
	if !opaqueRe.MatchString(pub1.Publish.Slug) || strings.Contains(strings.ToLower(pub1.Publish.Slug), "lipsum") {
		t.Fatalf("expected opaque 12-hex publish slug without title leak, got %q", pub1.Publish.Slug)
	}
	wantURL1 := base + "/pub/shared/" + pub1.Publish.Slug
	if pub1.Publish.URL != wantURL1 {
		t.Fatalf("expected canonical publish URL %q, got %q", wantURL1, pub1.Publish.URL)
	}

	// Share modal HTML also renders canonical /pub/{ws}/{slug}.
	recModal := doAuthedForm(env, http.MethodGet, base+"/w/shared/p/"+p1.ID, cookies, nil)
	if recModal.Code != http.StatusOK || !strings.Contains(recModal.Body.String(), wantURL1) {
		t.Fatalf("expected share modal to contain canonical URL %q (status=%d)", wantURL1, recModal.Code)
	}

	// Canonical /pub/shared/{slug} succeeds with 200, zero cookies, no-store.
	recCanon1 := env.serve(httptest.NewRequest(http.MethodGet, wantURL1, nil))
	if recCanon1.Code != http.StatusOK || len(recCanon1.Result().Cookies()) != 0 || !strings.Contains(recCanon1.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("GET %s unexpected: code=%d cookies=%d cc=%q", wantURL1, recCanon1.Code, len(recCanon1.Result().Cookies()), recCanon1.Header().Get("Cache-Control"))
	}
	// Wrong workspace slug returns 404.
	if recWrong := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/wrong-ws/"+pub1.Publish.Slug, nil)); recWrong.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for wrong workspace slug, got %d", recWrong.Code)
	}
	// Unambiguous legacy /pub/{slug} still works.
	if recLegacy := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+pub1.Publish.Slug, nil)); recLegacy.Code != http.StatusOK {
		t.Fatalf("expected 200 for unambiguous legacy /pub/{slug}, got %d", recLegacy.Code)
	}

	// Publish page with identical title in second workspace -> receives distinct opaque slug, and both canonical URLs resolve independently!
	pub2 := publish(p2.ID)
	if !opaqueRe.MatchString(pub2.Publish.Slug) || strings.Contains(strings.ToLower(pub2.Publish.Slug), "lipsum") {
		t.Fatalf("expected opaque 12-hex publish slug without title leak, got %q", pub2.Publish.Slug)
	}
	if pub2.Publish.Slug == pub1.Publish.Slug {
		t.Fatalf("expected distinct opaque publish slugs across pages/workspaces, both got %q", pub1.Publish.Slug)
	}
	wantURL2 := base + "/pub/docs/" + pub2.Publish.Slug
	if pub2.Publish.URL != wantURL2 {
		t.Fatalf("expected second workspace publish URL %q, got %+v", wantURL2, pub2.Publish)
	}
	recCanon2 := env.serve(httptest.NewRequest(http.MethodGet, wantURL2, nil))
	if recCanon2.Code != http.StatusOK || len(recCanon2.Result().Cookies()) != 0 || !strings.Contains(recCanon2.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("GET %s unexpected: code=%d cookies=%d cc=%q", wantURL2, recCanon2.Code, len(recCanon2.Result().Cookies()), recCanon2.Header().Get("Cache-Control"))
	}
	if recCanon1Again := env.serve(httptest.NewRequest(http.MethodGet, wantURL1, nil)); recCanon1Again.Code != http.StatusOK {
		t.Fatalf("expected 200 for %s, got %d", wantURL1, recCanon1Again.Code)
	}
	if recLegacy2 := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+pub2.Publish.Slug, nil)); recLegacy2.Code != http.StatusOK {
		t.Fatalf("expected 200 for unambiguous legacy /pub/{slug}, got %d", recLegacy2.Code)
	}

	// Legacy ambiguous /pub/{slug} collision guard: seed two workspaces with an identical legacy publish slug "legacy-dup".
	p3, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws1.ID, Kind: "doc", Title: "Legacy Dup 1", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	p4, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws2.ID, Kind: "doc", Title: "Legacy Dup 2", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range []struct {
		wsID   string
		pageID string
	}{
		{wsID: ws1.ID, pageID: p3.ID},
		{wsID: ws2.ID, pageID: p4.ID},
	} {
		pid := seed.pageID
		if _, err := env.store.CreateShareLink(ctx, store.CreateShareLinkInput{
			WorkspaceID: seed.wsID,
			PageID:      &pid,
			Kind:        "publish",
			Slug:        "legacy-dup",
			Role:        "view",
			CreatedBy:   owner.ID,
			Now:         env.now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if recDup1 := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/shared/legacy-dup", nil)); recDup1.Code != http.StatusOK {
		t.Fatalf("expected 200 for /pub/shared/legacy-dup, got %d", recDup1.Code)
	}
	if recDup2 := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/docs/legacy-dup", nil)); recDup2.Code != http.StatusOK {
		t.Fatalf("expected 200 for /pub/docs/legacy-dup, got %d", recDup2.Code)
	}
	if recAmbig := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/legacy-dup", nil)); recAmbig.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for ambiguous legacy /pub/legacy-dup, got %d", recAmbig.Code)
	}
}

func TestPublicWhiteboardPreviewOriginalAndDuplicatedPage(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	owner, cookies, csrf := loginTestUser(t, env, "wb-pub-owner@example.com", "WB Pub Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspaceWithKind(ctx, "shared", "Shared", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Whiteboard Pub", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	unrelatedPg, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Unrelated Page", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	base := "https://metis.example.com"
	recUp := doMultipartUpload(env, base+"/api/v1/files", cookies, csrf, "file", "whiteboard-preview.png", "image/png", makeValidPNGBytes(t), map[string]string{"page_id": pg.ID})
	if recUp.Code != http.StatusCreated {
		t.Fatalf("upload preview PNG failed: %d %s", recUp.Code, recUp.Body.String())
	}
	var upResp struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	if err := json.Unmarshal(recUp.Body.Bytes(), &upResp); err != nil {
		t.Fatal(err)
	}
	previewID := upResp.File.ID

	wbBlockID := ids.New()
	opsBody, _ := json.Marshal(map[string]any{
		"base_version": 1,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": wbBlockID,
			"type":            "whiteboard",
			"props": map[string]any{
				"_schema_version":  1,
				"_search_text":     "Diagram box notes",
				"_markdown":        "![Diagram box notes](/f/" + previewID + ")",
				"_preview_file_id": previewID,
				"_file_ids":        []string{previewID},
				"version":          1,
			},
		}},
	})
	recOps := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, opsBody)
	if recOps.Code != http.StatusOK {
		t.Fatalf("insert whiteboard block failed: %d %s", recOps.Code, recOps.Body.String())
	}

	verifyPubPreview := func(pageID string) string {
		recPub := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pageID+"/share", cookies, csrf, nil, []byte(`{"published":true}`))
		if recPub.Code != http.StatusOK {
			t.Fatalf("publish %s failed: %d %s", pageID, recPub.Code, recPub.Body.String())
		}
		var pubResp struct {
			Publish struct {
				URL string `json:"url"`
			} `json:"publish"`
		}
		_ = json.Unmarshal(recPub.Body.Bytes(), &pubResp)

		recHTML := env.serve(httptest.NewRequest(http.MethodGet, pubResp.Publish.URL, nil))
		if recHTML.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d", pubResp.Publish.URL, recHTML.Code)
		}
		html := recHTML.Body.String()
		if strings.Contains(html, `class="doc-plugin-fallback"`) {
			t.Fatalf("published whiteboard rendered fallback pre instead of preview img:\n%s", html)
		}
		re := regexp.MustCompile(`class="doc-plugin-preview"\s+src="(/f/` + regexp.QuoteMeta(previewID) + `\?st=[^"]+)"`)
		m := re.FindStringSubmatch(html)
		if len(m) != 2 {
			t.Fatalf("missing doc-plugin-preview signed img src for %s in:\n%s", previewID, html)
		}
		signedSrc := strings.ReplaceAll(m[1], "&amp;", "&")
		recImg := env.serve(httptest.NewRequest(http.MethodGet, base+signedSrc, nil))
		if recImg.Code != http.StatusOK || recImg.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("GET %s failed: code=%d ct=%q body=%s", signedSrc, recImg.Code, recImg.Header().Get("Content-Type"), recImg.Body.String())
		}
		return signedSrc
	}

	// Original published page renders preview PNG <img>.
	verifyPubPreview(pg.ID)

	// Duplicated published page (whose block still references previewID) also serves signed PNG!
	recDup := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/duplicate", cookies, csrf, nil, []byte(`{}`))
	if recDup.Code != http.StatusCreated {
		t.Fatalf("duplicate failed: %d %s", recDup.Code, recDup.Body.String())
	}
	var dupResp struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	_ = json.Unmarshal(recDup.Body.Bytes(), &dupResp)
	verifyPubPreview(dupResp.Page.ID)

	// Unrelated page share link token CANNOT access previewID (must return 403).
	recOtherPub := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+unrelatedPg.ID+"/share", cookies, csrf, nil, []byte(`{"published":true}`))
	if recOtherPub.Code != http.StatusOK {
		t.Fatalf("publish unrelated page failed: %d", recOtherPub.Code)
	}
	links, err := env.store.ListPageShareLinks(ctx, ws.ID, unrelatedPg.ID)
	if err != nil || len(links) == 0 {
		t.Fatalf("expected share link for unrelated page: %+v err=%v", links, err)
	}
	tok, err := env.server.signShareMediaToken(shareMediaTokenClaims{
		WorkspaceID: ws.ID,
		PageID:      unrelatedPg.ID,
		ShareLinkID: links[0].ID,
		FileID:      previewID,
		ExpiresAt:   env.now.Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	recDenied := env.serve(httptest.NewRequest(http.MethodGet, base+"/f/"+previewID+"?st="+url.QueryEscape(tok), nil))
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unrelated page token accessing previewID, got %d", recDenied.Code)
	}
}

func TestRepublishUpgradesLegacySlugToOpaqueID(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	owner, cookies, csrf := loginTestUser(t, env, "repub-legacy@example.com", "Repub Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspaceWithKind(ctx, "shared", "Shared", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Lipsum", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Seed a legacy title-based publish link ("lipsum").
	if _, err := env.store.CreateShareLink(ctx, store.CreateShareLinkInput{
		WorkspaceID: ws.ID,
		PageID:      &pg.ID,
		Kind:        "publish",
		Slug:        "lipsum",
		Role:        "view",
		CreatedBy:   owner.ID,
		Now:         env.now,
	}); err != nil {
		t.Fatal(err)
	}

	base := "https://metis.example.com"
	hex12 := regexp.MustCompile(`^[0-9a-f]{12}$`)

	// Unpublish then republish -> upgrades legacy "lipsum" to fresh 12-hex opaque ID.
	recUnpub := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", cookies, csrf, nil, []byte(`{"published":false}`))
	if recUnpub.Code != http.StatusOK {
		t.Fatalf("unpublish failed: %d %s", recUnpub.Code, recUnpub.Body.String())
	}
	recRepub1 := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", cookies, csrf, nil, []byte(`{"published":true}`))
	if recRepub1.Code != http.StatusOK {
		t.Fatalf("republish 1 failed: %d %s", recRepub1.Code, recRepub1.Body.String())
	}
	var pub1 struct {
		Publish struct {
			Published bool   `json:"published"`
			Slug      string `json:"slug"`
			URL       string `json:"url"`
		} `json:"publish"`
	}
	if err := json.Unmarshal(recRepub1.Body.Bytes(), &pub1); err != nil {
		t.Fatal(err)
	}
	if !pub1.Publish.Published || !hex12.MatchString(pub1.Publish.Slug) || pub1.Publish.Slug == "lipsum" {
		t.Fatalf("expected upgraded 12-hex publish slug, got %+v", pub1.Publish)
	}
	wantURL := base + "/pub/shared/" + pub1.Publish.Slug
	if pub1.Publish.URL != wantURL {
		t.Fatalf("expected canonical URL %q, got %q", wantURL, pub1.Publish.URL)
	}

	// Legacy paths must return 404 while new canonical URL returns 200.
	if recOld := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/shared/lipsum", nil)); recOld.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on legacy /pub/shared/lipsum, got %d", recOld.Code)
	}
	if recOldShort := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/lipsum", nil)); recOldShort.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on legacy /pub/lipsum, got %d", recOldShort.Code)
	}
	if recNew := env.serve(httptest.NewRequest(http.MethodGet, wantURL, nil)); recNew.Code != http.StatusOK {
		t.Fatalf("expected 200 on upgraded %s, got %d", wantURL, recNew.Code)
	}

	// Unpublishing and republishing a second time reuses the upgraded 12-hex opaque ID.
	if recUnpub2 := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", cookies, csrf, nil, []byte(`{"published":false}`)); recUnpub2.Code != http.StatusOK {
		t.Fatalf("unpublish 2 failed: %d", recUnpub2.Code)
	}
	recRepub2 := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", cookies, csrf, nil, []byte(`{"published":true}`))
	if recRepub2.Code != http.StatusOK {
		t.Fatalf("republish 2 failed: %d %s", recRepub2.Code, recRepub2.Body.String())
	}
	var pub2 struct {
		Publish struct {
			Slug string `json:"slug"`
			URL  string `json:"url"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(recRepub2.Body.Bytes(), &pub2)
	if pub2.Publish.Slug != pub1.Publish.Slug || pub2.Publish.URL != wantURL {
		t.Fatalf("expected second republish to reuse %q (%q), got %+v", pub1.Publish.Slug, wantURL, pub2.Publish)
	}
}

func TestB2B6B33ShareGeneralRoleAccessRequestAndRateLimits(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "b2-owner@example.com", "Owner", "StrongPass!12345")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "b2-member@example.com", "Member", "StrongPass!12345")
	guest, guestCookies, guestCSRF := loginTestUser(t, env, "b2-guest@example.com", "Guest", "StrongPass!12345")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "b2-ws", "B2 Workspace", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	addWorkspaceMember(t, env, ws.ID, member.ID, "member")
	addWorkspaceMember(t, env, ws.ID, guest.ID, "guest")

	wsPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Workspace General Access Doc",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// B2: Initial unset workspace page reports effective_general_role="edit" and general_role_is_default=true.
	recGet0 := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+wsPg.ID+"/share", ownerCookies, "", nil, nil)
	if recGet0.Code != http.StatusOK || !strings.Contains(recGet0.Body.String(), `"effective_general_role":"edit"`) || !strings.Contains(recGet0.Body.String(), `"general_role_is_default":true`) {
		t.Fatalf("initial share GET mismatch: code=%d body=%s", recGet0.Code, recGet0.Body.String())
	}

	// B2: restricted:true + non-empty general_role -> 422 validation_failed.
	rec422 := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+wsPg.ID+"/share", ownerCookies, ownerCSRF, nil, []byte(`{"restricted":true,"general_role":"view"}`))
	if rec422.Code != http.StatusUnprocessableEntity {
		t.Fatalf("restricted+general_role expected 422, got %d: %s", rec422.Code, rec422.Body.String())
	}

	// B2: Setting general_role="view" restricts non-manager workspace member to view-only!
	recView := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+wsPg.ID+"/share", ownerCookies, ownerCSRF, nil, []byte(`{"general_role":"view"}`))
	if recView.Code != http.StatusOK || !strings.Contains(recView.Body.String(), `"effective_general_role":"view"`) || !strings.Contains(recView.Body.String(), `"general_role_is_default":false`) {
		t.Fatalf("PATCH general_role=view failed: code=%d body=%s", recView.Code, recView.Body.String())
	}
	if recSnap := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+wsPg.ID+"/snapshot", memberCookies, "", nil, nil); recSnap.Code != http.StatusOK {
		t.Fatalf("member view on general_role=view got %d, want 200", recSnap.Code)
	}
	if recComm := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+wsPg.ID+"/threads", memberCookies, memberCSRF, nil, []byte(`{"body":"hi","client_op_id":"`+ids.New()+`"}`)); recComm.Code != http.StatusForbidden {
		t.Fatalf("member comment on general_role=view got %d, want 403", recComm.Code)
	}

	// B2: Switching general_role=null sets restricted=true and grants actor "full" in grants list.
	recOnlyInv := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+wsPg.ID+"/share", ownerCookies, ownerCSRF, nil, []byte(`{"general_role":null}`))
	if recOnlyInv.Code != http.StatusOK || !strings.Contains(recOnlyInv.Body.String(), `"restricted":true`) || !strings.Contains(recOnlyInv.Body.String(), `"role":"full"`) {
		t.Fatalf("PATCH general_role=null failed: code=%d body=%s", recOnlyInv.Code, recOnlyInv.Body.String())
	}

	// B2: Child under restricted parent reports inherited_restricted=true.
	childPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &wsPg.ID,
		Title:        "Child Page",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	recChildShare := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+childPg.ID+"/share", ownerCookies, "", nil, nil)
	if recChildShare.Code != http.StatusOK || !strings.Contains(recChildShare.Body.String(), `"inherited_restricted":true`) {
		t.Fatalf("child inherited_restricted expected true: code=%d body=%s", recChildShare.Code, recChildShare.Body.String())
	}

	// B6: Non-viewable page returns 403 on HTML (with Back to Home) and 404 on API.
	recHTMLDenied := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+wsPg.ID, memberCookies, nil)
	if recHTMLDenied.Code != http.StatusForbidden || !strings.Contains(recHTMLDenied.Body.String(), "Back to Home") {
		t.Fatalf("expected 403 access_denied with Back to Home, got %d", recHTMLDenied.Code)
	}
	if recAPISnap := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+wsPg.ID+"/snapshot", memberCookies, "", nil, nil); recAPISnap.Code != http.StatusNotFound {
		t.Fatalf("member !canView /snapshot expected 404, got %d", recAPISnap.Code)
	}
	// B6: Pending access request persists across reload without ?requested=1.
	if recAR := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+wsPg.ID+"/access-requests", memberCookies, memberCSRF, nil, []byte(`{"desired_role":"edit"}`)); recAR.Code != http.StatusCreated {
		t.Fatalf("access request create got %d: %s", recAR.Code, recAR.Body.String())
	}
	recReload := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+wsPg.ID, memberCookies, nil)
	if recReload.Code != http.StatusForbidden || !strings.Contains(recReload.Body.String(), "Your access request is pending review.") {
		t.Fatalf("expected pending access request banner on reload, got %d body=%s", recReload.Code, recReload.Body.String())
	}
	// B6: Guest cannot request edit (422) and sees disabled view-only select.
	recGuestDenied := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+wsPg.ID, guestCookies, nil)
	if recGuestDenied.Code != http.StatusForbidden || !strings.Contains(recGuestDenied.Body.String(), "disabled") {
		t.Fatalf("expected guest access_denied disabled select, got %d", recGuestDenied.Code)
	}
	if recGuestAR := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+wsPg.ID+"/access-requests", guestCookies, guestCSRF, nil, []byte(`{"desired_role":"edit"}`)); recGuestAR.Code != http.StatusUnprocessableEntity {
		t.Fatalf("guest requesting edit expected 422, got %d: %s", recGuestAR.Code, recGuestAR.Body.String())
	}

	// B33: Share password rate limit uses PolicySharePassword (isolated from PolicyLogin) and renders 429 public_page.
	linkReq, _ := json.Marshal(map[string]any{"role": "comment", "password": "pw-rate-limit-secret"})
	recLink := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+wsPg.ID+"/share/links", ownerCookies, ownerCSRF, nil, linkReq)
	if recLink.Code != http.StatusCreated {
		t.Fatalf("create share link failed: %d", recLink.Code)
	}
	var linkResp struct {
		Link struct {
			Token string `json:"token"`
		} `json:"link"`
	}
	_ = json.Unmarshal(recLink.Body.Bytes(), &linkResp)
	recPrompt := env.serve(httptest.NewRequest(http.MethodGet, base+"/s/"+linkResp.Link.Token, nil))
	reShareCSRF := regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)
	csrfMatch := reShareCSRF.FindStringSubmatch(recPrompt.Body.String())
	if len(csrfMatch) < 2 {
		t.Fatalf("missing share CSRF token")
	}
	shareCSRF := csrfMatch[1]

	got429 := false
	for i := 0; i < 12; i++ {
		f := url.Values{"password": {"wrong-pw"}, "csrf_token": {shareCSRF}}
		req := httptest.NewRequest(http.MethodPost, base+"/s/"+linkResp.Link.Token, strings.NewReader(f.Encode()))
		req.RemoteAddr = "198.51.100.77:12345"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", base)
		rec := env.serve(req)
		if rec.Code == http.StatusTooManyRequests {
			got429 = true
			if rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "public-password-card") {
				t.Fatalf("share password 429 missing Retry-After or public_page password card: %s", rec.Body.String())
			}
			break
		}
	}
	if !got429 {
		t.Fatalf("expected 429 after exceeding share password rate limit")
	}
}

func TestAccessRequestFormPOSTRedirectVsJSON(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "ar-owner@example.com", "Owner", "StrongPass!12345")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "ar-member@example.com", "Member", "StrongPass!12345")
	member2, member2Cookies, member2CSRF := loginTestUser(t, env, "ar-member2@example.com", "Member2", "StrongPass!12345")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "ar-ws", "AR Workspace", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	addWorkspaceMember(t, env, ws.ID, member.ID, "member")
	addWorkspaceMember(t, env, ws.ID, member2.ID, "member")

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Restricted Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if recRest := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", ownerCookies, ownerCSRF, nil, []byte(`{"general_role":null}`)); recRest.Code != http.StatusOK {
		t.Fatalf("restrict page failed: code=%d body=%s", recRest.Code, recRest.Body.String())
	}

	wantLoc := "/w/" + ws.Slug + "/p/" + pg.ID + "?requested=1"

	// 1. HTML form POST -> 303 See Other (new request).
	form := url.Values{"desired_role": {"edit"}, "csrf_token": {memberCSRF}}
	recFormNew := doAuthedForm(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/access-requests", memberCookies, form)
	if recFormNew.Code != http.StatusSeeOther || recFormNew.Header().Get("Location") != wantLoc {
		t.Fatalf("form POST new access request: code=%d loc=%q body=%s", recFormNew.Code, recFormNew.Header().Get("Location"), recFormNew.Body.String())
	}

	// 2. HTML form POST duplicate (ErrConflict) -> 303 See Other instead of 409 JSON.
	recFormDup := doAuthedForm(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/access-requests", memberCookies, form)
	if recFormDup.Code != http.StatusSeeOther || recFormDup.Header().Get("Location") != wantLoc {
		t.Fatalf("form POST duplicate access request: code=%d loc=%q body=%s", recFormDup.Code, recFormDup.Header().Get("Location"), recFormDup.Body.String())
	}

	// 3. JSON POST -> 201 Created, duplicate JSON POST -> 409 Conflict.
	recJSONNew := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/access-requests", member2Cookies, member2CSRF, nil, []byte(`{"desired_role":"edit"}`))
	if recJSONNew.Code != http.StatusCreated {
		t.Fatalf("JSON POST new access request: code=%d body=%s", recJSONNew.Code, recJSONNew.Body.String())
	}
	recJSONDup := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/access-requests", member2Cookies, member2CSRF, nil, []byte(`{"desired_role":"edit"}`))
	if recJSONDup.Code != http.StatusConflict {
		t.Fatalf("JSON POST duplicate access request: code=%d body=%s", recJSONDup.Code, recJSONDup.Body.String())
	}
}
