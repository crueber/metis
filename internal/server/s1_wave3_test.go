package server

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

// BE-22 / RUN-04: Share and public pages must serve image and file blocks via page-scoped signed URLs
// while keeping unauthenticated /f/{id} and /api/v1/files/{id} 403/401 and revoking immediately.
func TestS1ShareAndPublicPageMediaAccess(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "s1media-owner@example.com", "Media Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "s1media-ws", "S1 Media WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
		Title:       "Shared Media Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	otherPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
		Title:       "Unshared Private Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	uploadFile := func(targetPageID, filename string, payload []byte) string {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("page_id", targetPageID)
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(payload)
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, base+"/api/v1/files", &buf)
		req.Header.Set("Origin", base)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-CSRF-Token", ownerCSRF)
		for _, c := range ownerCookies {
			req.AddCookie(c)
		}
		rec := env.serve(req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("upload %s got %d: %s", filename, rec.Code, rec.Body.String())
		}
		var out struct {
			File struct {
				ID string `json:"id"`
			} `json:"file"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.File.ID
	}

	// Minimal valid 1x1 PNG
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4, 0x89,
		0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41, 0x54,
		0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
		0x0D, 0x0A, 0x2D, 0xB4,
		0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE, 0x42, 0x60, 0x82,
	}
	txtBytes := []byte("shared attachment content")

	imgFileID := uploadFile(pg.ID, "diagram.png", pngBytes)
	docFileID := uploadFile(pg.ID, "notes.txt", txtBytes)
	otherFileID := uploadFile(otherPg.ID, "secret.txt", []byte("do not leak"))

	// Attach image + file blocks to pg
	opsBody, _ := json.Marshal(map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"ops": []map[string]any{
			{"op_id": ids.New(), "op": "insert", "client_block_id": ids.New(), "type": "image", "props": map[string]any{"file_id": imgFileID, "alt": "Diagram"}},
			{"op_id": ids.New(), "op": "insert", "client_block_id": ids.New(), "type": "file", "props": map[string]any{"file_id": docFileID, "name": "notes.txt", "size": len(txtBytes), "mime": "text/plain"}},
		},
	})
	recOps := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, opsBody)
	if recOps.Code != http.StatusOK {
		t.Fatalf("insert media blocks got %d: %s", recOps.Code, recOps.Body.String())
	}

	// Create share link AND publish page
	recSL := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/share/links", ownerCookies, ownerCSRF, nil, []byte(`{"role":"view"}`))
	if recSL.Code != http.StatusCreated {
		t.Fatalf("create share link got %d: %s", recSL.Code, recSL.Body.String())
	}
	var slOut struct {
		Link struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"link"`
	}
	_ = json.Unmarshal(recSL.Body.Bytes(), &slOut)

	recPub := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", ownerCookies, ownerCSRF, nil, []byte(`{"published":true}`))
	if recPub.Code != http.StatusOK {
		t.Fatalf("publish page got %d: %s", recPub.Code, recPub.Body.String())
	}
	var pubOut struct {
		Publish struct {
			URL string `json:"url"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(recPub.Body.Bytes(), &pubOut)

	// Anonymous GET /s/{token} -> extract signed /f/{id}?st=... URLs and fetch them anonymously
	recShareHTML := env.serve(httptest.NewRequest(http.MethodGet, slOut.Link.URL, nil))
	if recShareHTML.Code != http.StatusOK {
		t.Fatalf("GET share link got %d", recShareHTML.Code)
	}
	reSigned := regexp.MustCompile(`/f/[^"'<> ]+\?st=[^"'<> ]+`)
	shareURLs := reSigned.FindAllString(recShareHTML.Body.String(), -1)
	if len(shareURLs) < 2 {
		t.Fatalf("expected >=2 signed media URLs in share page, found %v", shareURLs)
	}
	for _, u := range shareURLs {
		recF := env.serve(httptest.NewRequest(http.MethodGet, base+u, nil))
		if recF.Code != http.StatusOK {
			t.Fatalf("anonymous GET %s expected 200, got %d body=%s", u, recF.Code, recF.Body.String())
		}
	}

	// Anonymous GET /pub/{slug} -> extract signed media URLs and fetch anonymously
	recPubHTML := env.serve(httptest.NewRequest(http.MethodGet, pubOut.Publish.URL, nil))
	if recPubHTML.Code != http.StatusOK {
		t.Fatalf("GET public page got %d", recPubHTML.Code)
	}
	pubURLs := reSigned.FindAllString(recPubHTML.Body.String(), -1)
	if len(pubURLs) < 2 {
		t.Fatalf("expected >=2 signed media URLs in public page, found %v", pubURLs)
	}
	for _, u := range pubURLs {
		recF := env.serve(httptest.NewRequest(http.MethodGet, base+u, nil))
		if recF.Code != http.StatusOK {
			t.Fatalf("anonymous public GET %s expected 200, got %d", u, recF.Code)
		}
	}

	// Negative checks:
	// 1. Anonymous GET /f/{id} WITHOUT ?st= MUST be 403
	recNoTok := env.serve(httptest.NewRequest(http.MethodGet, base+"/f/"+imgFileID, nil))
	if recNoTok.Code != http.StatusForbidden {
		t.Fatalf("anonymous /f/{id} without token expected 403, got %d", recNoTok.Code)
	}
	// 2. Anonymous GET /api/v1/files/{id} MUST be 401/403
	recAPINoSess := env.serve(httptest.NewRequest(http.MethodGet, base+"/api/v1/files/"+imgFileID, nil))
	if recAPINoSess.Code != http.StatusUnauthorized && recAPINoSess.Code != http.StatusForbidden {
		t.Fatalf("anonymous /api/v1/files/{id} expected 401/403, got %d", recAPINoSess.Code)
	}
	// 3. Reusing a valid token against another page's fileID MUST be 403
	tokPart := shareURLs[0][strings.Index(shareURLs[0], "?st="):]
	recCross := env.serve(httptest.NewRequest(http.MethodGet, base+"/f/"+otherFileID+tokPart, nil))
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("cross-file signed token reuse expected 403, got %d", recCross.Code)
	}
	// 4. Revoking the share link MUST immediately deny previously minted share media URLs
	recRevoke := doAuthedJSONWithHeaders(env, http.MethodDelete, base+"/api/v1/share-links/"+slOut.Link.ID, ownerCookies, ownerCSRF, nil, nil)
	if recRevoke.Code != http.StatusNoContent {
		t.Fatalf("revoke share link got %d", recRevoke.Code)
	}
	recAfterRevoke := env.serve(httptest.NewRequest(http.MethodGet, base+shareURLs[0], nil))
	if recAfterRevoke.Code != http.StatusForbidden {
		t.Fatalf("revoked share link media expected 403, got %d", recAfterRevoke.Code)
	}
}
