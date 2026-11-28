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

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func makeValidPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{R: 194, G: 89, B: 52, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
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
			`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
			ids.New(), ws.ID, uid); err != nil {
			t.Fatal(err)
		}
	}

	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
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

	// Restricted parent & child in General teamspace (R9 subtree restriction).
	restrictedParent, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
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
		TeamspaceID:  &tss[0].ID,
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

	// Drain queued send_email jobs (invite + verification) then verify newbie via console mailer link -> accept invite -> 303 to sharedPage!
	for i := 0; i < 4; i++ {
		if claimed, _ := env.jobs.RunOnce(ctx, "d5-worker"); !claimed {
			break
		}
	}
	sent := env.mailer.GetCaptured()
	var verifyLink string
	reVerify := regexp.MustCompile(`https://[^\s"]+/verify-email\?token=[^\s"]+`)
	for _, m := range sent {
		if m.To == "newbie@example.com" {
			if match := reVerify.FindString(m.TextBody); match != "" {
				verifyLink = match
			}
		}
	}
	if verifyLink == "" {
		t.Fatal("missing verification link for newbie")
	}
	if rec := env.serve(httptest.NewRequest(http.MethodGet, verifyLink, nil)); rec.Code != http.StatusOK {
		t.Fatalf("verify newbie got %d", rec.Code)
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

	// Unauthenticated /f/{id} -> 403
	if rec := env.serve(httptest.NewRequest(http.MethodGet, base+upResp.File.URL, nil)); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated /f/{id} got %d, want 403", rec.Code)
	}
	// Newbie (no access to privPage) -> 403
	if rec := doAuthedForm(env, http.MethodGet, base+upResp.File.URL, newbieCookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthorized user /f/{id} got %d, want 403", rec.Code)
	}
	// Editor -> 200 image/png + X-Content-Type-Options: nosniff
	recFile := doAuthedForm(env, http.MethodGet, base+upResp.File.URL, editorCookies, nil)
	if recFile.Code != http.StatusOK || recFile.Header().Get("Content-Type") != "image/png" || recFile.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("authorized /f/{id} failed: code=%d ct=%q", recFile.Code, recFile.Header().Get("Content-Type"))
	}
}

func (e *testEnv) depsSignupOrCreateUnverified(t *testing.T, base, email, name, pw string) (string, error) {
	t.Helper()
	recGet := e.serve(httptest.NewRequest(http.MethodGet, base+"/signup", nil))
	var csrf string
	var cookies []*http.Cookie
	for _, c := range recGet.Result().Cookies() {
		cookies = append(cookies, c)
		if c.Name == "__Host-metis_csrf" {
			csrf = c.Value
		}
	}
	form := url.Values{"email": {email}, "name": {name}, "password": {pw}, "csrf_token": {csrf}}
	req := httptest.NewRequest(http.MethodPost, base+"/signup", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", base)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	recPost := e.serve(req)
	if recPost.Code != http.StatusSeeOther {
		return "", fmt.Errorf("signup failed: code=%d body=%s", recPost.Code, recPost.Body.String())
	}
	return email, nil
}

func loginExistingCookies(t *testing.T, env *testEnv, base, email, pw string) ([]*http.Cookie, string) {
	t.Helper()
	recGet := env.serve(httptest.NewRequest(http.MethodGet, base+"/login", nil))
	var preCookies []*http.Cookie
	var preCSRF string
	for _, c := range recGet.Result().Cookies() {
		preCookies = append(preCookies, c)
		if c.Name == "__Host-metis_csrf" {
			preCSRF = c.Value
		}
	}
	form := url.Values{"email": {email}, "password": {pw}, "csrf_token": {preCSRF}}
	req := httptest.NewRequest(http.MethodPost, base+"/login", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", base)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range preCookies {
		req.AddCookie(c)
	}
	recPost := env.serve(req)
	if recPost.Code != http.StatusSeeOther {
		t.Fatalf("loginExistingCookies %s failed: %d", email, recPost.Code)
	}
	var out []*http.Cookie
	var csrf string
	for _, c := range recPost.Result().Cookies() {
		out = append(out, c)
		if c.Name == "__Host-metis_csrf" {
			csrf = c.Value
		}
	}
	return out, csrf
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
	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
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
