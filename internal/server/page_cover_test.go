package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/store"
)

// 1x1 transparent PNG
var tinyValidPNG, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=")

func uploadPageTestPNG(t *testing.T, env *testEnv, base string, cookies []*http.Cookie, csrf, pageID string) string {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("page_id", pageID)
	part, err := mw.CreateFormFile("file", "cover.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(tinyValidPNG); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, base+"/api/v1/files", &buf)
	addCookies(req, cookies)
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := env.serve(req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/files failed: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.File.ID == "" {
		t.Fatalf("unexpected upload response: %s (err=%v)", rec.Body.String(), err)
	}
	return out.File.ID
}

func TestPageCoverPatchPublicShareAndCrossHostTransfer(t *testing.T) {
	ctx := context.Background()
	remoteEnv := newTestEnv(t, false, false)
	remoteSrv := httptest.NewServer(remoteEnv.server.Handler())
	defer remoteSrv.Close()
	remoteEnv.server.deps.Config.BaseURL = remoteSrv.URL
	remoteEnv.server.deps.Config.OIDCIssuer = remoteSrv.URL
	remoteEnv.server.deps.Config.FederationAllowPrivateNetwork = true
	remoteEnv.auth = auth.NewService(remoteEnv.store, auth.Config{
		SecretKey: []byte(remoteEnv.server.deps.Config.SecretKey),
		BaseURL:   remoteSrv.URL,
		Now:       func() time.Time { return remoteEnv.now },
	})

	remCookies, remCSRF := createSessionAndCSRF(t, remoteEnv, remoteSrv.URL, "rem-cov@example.com", "Rem Cov", []string{"metis_admin"})
	remOwner, _ := remoteEnv.store.GetUserByEmail(ctx, "rem-cov@example.com")
	remWS, err := remoteEnv.store.CreateWorkspaceWithKind(ctx, "cov-rem", "Cover Remote", remOwner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	remToks := issueOAuthTokensForUser(t, remoteEnv, remoteSrv.URL, remCookies[0], "http://127.0.0.1/cb")

	// Standalone local env connected to remoteSrv.
	localEnv := newTestEnv(t, false, true)
	localEnv.server.deps.Config.FederationAllowPrivateNetwork = true
	localOwnerID := localEnv.server.deps.StandaloneOwner.UserID
	localWS, _ := localEnv.store.GetWorkspaceByID(ctx, localEnv.server.deps.StandaloneOwner.WorkspaceID)
	accEnc, err := sealRemoteToken(localEnv.server.secretKey, remToks.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := localEnv.store.CreateRemoteConnection(ctx, store.RemoteConnection{
		UserID:         localOwnerID,
		Name:           "Cover Peer",
		ServerURL:      remoteSrv.URL,
		AccessTokenEnc: accEnc,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create two pages on remoteSrv (so we test foreign file rejection, SSR, /pub/, AND cross-host transfer).
	pg1, err := remoteEnv.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: remWS.ID, Title: "Masthead Story", CreatedBy: remOwner.ID})
	if err != nil {
		t.Fatal(err)
	}
	pg2, err := remoteEnv.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: remWS.ID, Title: "Other Page", CreatedBy: remOwner.ID})
	if err != nil {
		t.Fatal(err)
	}

	otherFileID := uploadPageTestPNG(t, remoteEnv, remoteSrv.URL, remCookies, remCSRF, pg2.ID)
	ownFileID := uploadPageTestPNG(t, remoteEnv, remoteSrv.URL, remCookies, remCSRF, pg1.ID)

	// Reject foreign file_id belonging to pg2, and reject arbitrary external preset.
	for _, badBody := range []string{
		`{"cover":{"kind":"color","value":"neon"}}`,
		`{"cover":{"kind":"image","file_id":"` + otherFileID + `","focal_y":50}}`,
	} {
		req := httptest.NewRequest(http.MethodPatch, remoteSrv.URL+"/api/v1/pages/"+pg1.ID, strings.NewReader(badBody))
		addCookies(req, remCookies)
		req.Header.Set("X-CSRF-Token", remCSRF)
		req.Header.Set("Content-Type", "application/json")
		if rec := remoteEnv.serve(req); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for %s, got %d (%s)", badBody, rec.Code, rec.Body.String())
		}
	}

	// Patch light pattern cover -> SSR contains page-masthead + is-light.
	patReq := httptest.NewRequest(http.MethodPatch, remoteSrv.URL+"/api/v1/pages/"+pg1.ID, strings.NewReader(`{"cover":{"kind":"pattern","value":"topo"}}`))
	addCookies(patReq, remCookies)
	patReq.Header.Set("X-CSRF-Token", remCSRF)
	patReq.Header.Set("Content-Type", "application/json")
	if rec := remoteEnv.serve(patReq); rec.Code != http.StatusOK {
		t.Fatalf("PATCH pattern cover failed: %d %s", rec.Code, rec.Body.String())
	}
	ssrReq := httptest.NewRequest(http.MethodGet, remoteSrv.URL+"/w/"+remWS.Slug+"/p/"+pg1.ID, nil)
	addCookies(ssrReq, remCookies)
	ssrRec := remoteEnv.serve(ssrReq)
	if ssrRec.Code != http.StatusOK || !strings.Contains(ssrRec.Body.String(), `class="page-header page-masthead is-light"`) || !strings.Contains(ssrRec.Body.String(), `data-cover-value="topo"`) {
		t.Fatalf("expected is-light masthead in SSR, code=%d body=%s", ssrRec.Code, ssrRec.Body.String())
	}

	// Patch uploaded image cover with focal_y=28.
	imgReq := httptest.NewRequest(http.MethodPatch, remoteSrv.URL+"/api/v1/pages/"+pg1.ID, strings.NewReader(`{"cover":{"kind":"image","file_id":"`+ownFileID+`","focal_y":28}}`))
	addCookies(imgReq, remCookies)
	imgReq.Header.Set("X-CSRF-Token", remCSRF)
	imgReq.Header.Set("Content-Type", "application/json")
	if rec := remoteEnv.serve(imgReq); rec.Code != http.StatusOK {
		t.Fatalf("PATCH image cover failed: %d %s", rec.Code, rec.Body.String())
	}

	// Publish page and verify public /pub/{ws}/{slug} serves masthead image with signed ?st= token.
	pubReq := httptest.NewRequest(http.MethodPatch, remoteSrv.URL+"/api/v1/pages/"+pg1.ID+"/share", strings.NewReader(`{"published":true}`))
	addCookies(pubReq, remCookies)
	pubReq.Header.Set("X-CSRF-Token", remCSRF)
	pubReq.Header.Set("Content-Type", "application/json")
	pubRec := remoteEnv.serve(pubReq)
	if pubRec.Code != http.StatusOK {
		t.Fatalf("publish page failed: %d %s", pubRec.Code, pubRec.Body.String())
	}
	var pubOut struct {
		Publish struct {
			URL string `json:"url"`
		} `json:"publish"`
	}
	if err := json.Unmarshal(pubRec.Body.Bytes(), &pubOut); err != nil || pubOut.Publish.URL == "" {
		t.Fatalf("unexpected publish JSON: %s", pubRec.Body.String())
	}
	pubHTMLRec := remoteEnv.serve(httptest.NewRequest(http.MethodGet, pubOut.Publish.URL, nil))
	if pubHTMLRec.Code != http.StatusOK {
		t.Fatalf("GET public page failed: %d", pubHTMLRec.Code)
	}
	pubHTML := pubHTMLRec.Body.String()
	if !strings.Contains(pubHTML, `class="page-header page-masthead"`) || !strings.Contains(pubHTML, `size=preview&amp;st=`) {
		t.Fatalf("expected masthead with signed cover URL on /pub/, got:\n%s", pubHTML)
	}

	// Copy remote -> local and verify new page has remapped local cover file ID & focal_y=28.
	copyResp := doTransferJSON(t, localEnv, "wails://", nil, "", map[string]any{
		"mode":                "copy",
		"include_subpages":    false,
		"source_conn_id":      rc.ID,
		"source_workspace_id": remWS.ID,
		"source_page_id":      pg1.ID,
		"target_workspace_id": localWS.ID,
	})
	if copyResp.Code != http.StatusCreated {
		t.Fatalf("cross-host cover copy failed: %d %s", copyResp.Code, copyResp.Body.String())
	}
	var xfer transferResponse
	_ = json.Unmarshal(copyResp.Body.Bytes(), &xfer)
	copiedPg, err := localEnv.store.GetPageByID(ctx, localWS.ID, xfer.FirstPageID)
	if err != nil || copiedPg.Cover == nil {
		t.Fatalf("expected copied page cover on local target, got %+v err=%v", copiedPg, err)
	}
	pc, ok := store.ParsePageCover(*copiedPg.Cover)
	if !ok || pc.Kind != "image" || pc.FileID == ownFileID || pc.FocalY != 28 {
		t.Fatalf("expected remapped local cover file_id with focal_y=28, got %+v (orig=%s)", pc, ownFileID)
	}
	// Verify local preview rendition of remapped cover image serves 200 OK.
	fileRec := localEnv.serve(httptest.NewRequest(http.MethodGet, "wails:///f/"+pc.FileID+"?size=preview", nil))
	if fileRec.Code != http.StatusOK || fileRec.Body.Len() == 0 {
		t.Fatalf("expected local remapped cover image served 200, got %d len=%d", fileRec.Code, fileRec.Body.Len())
	}
	_ = io.Discard
}
