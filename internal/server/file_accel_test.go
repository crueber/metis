package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func makeSizedPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(1, 1, color.RGBA{R: 32, G: 128, B: 224, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFileAccelOffloadAndACL(t *testing.T) {
	env := newTestEnv(t, false, false)
	env.server.deps.Config.BlobAccelHeader = "X-Accel-Redirect"
	env.server.deps.Config.BlobAccelPrefix = "/_internal_blobs"

	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "accel-owner@example.com", "Accel Owner", "StrongPass!12345")
	member, memberCookies, _ := loginTestUser(t, env, "accel-member@example.com", "Accel Member", "StrongPass!12345")
	_, outsiderCookies, _ := loginTestUser(t, env, "accel-outsider@example.com", "Accel Outsider", "StrongPass!12345")

	ws, err := env.store.CreateWorkspace(ctx, "accel-ws", "Accel WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-12-03T12:00:00.000Z', '2026-12-03T12:00:00.000Z');`,
		ids.New(), ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	ownerMem, err := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   ws.ID,
		OwnerMemberID: &ownerMem.ID,
		Title:         "Accel Attachments",
		CreatedBy:     owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	uploadFile := func(name, ct string, data []byte) store.FileRecord {
		recUp := doMultipartUpload(env, base+"/api/v1/files", ownerCookies, ownerCSRF, "file", name, ct, data, map[string]string{"page_id": pg.ID})
		if recUp.Code != http.StatusCreated {
			t.Fatalf("upload %s failed: %d %s", name, recUp.Code, recUp.Body.String())
		}
		var upResp struct {
			File struct {
				ID string `json:"id"`
			} `json:"file"`
		}
		if err := json.Unmarshal(recUp.Body.Bytes(), &upResp); err != nil {
			t.Fatal(err)
		}
		rec, err := env.store.GetFileByID(ctx, ws.ID, upResp.File.ID)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}

	largeRec := uploadFile("large.png", "image/png", makeSizedPNGBytes(t, 800, 600))
	smallRec := uploadFile("small.png", "image/png", makeSizedPNGBytes(t, 16, 16))
	pdfRec := uploadFile("doc.pdf", "application/pdf", []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n"))

	// 1. Unauthorized callers get 401 (unauth) or 404 (!canView) and NO accel header.
	unauthRec := env.serve(httptest.NewRequest(http.MethodGet, base+"/f/"+largeRec.ID, nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /f/{id} got %d, want 401", unauthRec.Code)
	}
	if h := unauthRec.Header().Get("X-Accel-Redirect"); h != "" {
		t.Fatalf("unauthenticated response unexpectedly leaked X-Accel-Redirect: %q", h)
	}

	memberRec := doAuthedForm(env, http.MethodGet, base+"/f/"+largeRec.ID, memberCookies, nil)
	if memberRec.Code != http.StatusNotFound {
		t.Fatalf("unauthorized workspace member /f/{id} got %d, want 404", memberRec.Code)
	}
	if h := memberRec.Header().Get("X-Accel-Redirect"); h != "" {
		t.Fatalf("unauthorized member response unexpectedly leaked X-Accel-Redirect: %q", h)
	}

	outsiderRec := doAuthedForm(env, http.MethodGet, base+"/f/"+largeRec.ID, outsiderCookies, nil)
	if outsiderRec.Code != http.StatusNotFound {
		t.Fatalf("non-member outsider /f/{id} got %d, want 404", outsiderRec.Code)
	}
	if h := outsiderRec.Header().Get("X-Accel-Redirect"); h != "" {
		t.Fatalf("outsider response unexpectedly leaked X-Accel-Redirect: %q", h)
	}

	// 2. Authorized GET /f/{id} emits X-Accel-Redirect with empty body + ETag.
	recOrig := doAuthedForm(env, http.MethodGet, base+"/f/"+largeRec.ID, ownerCookies, nil)
	if recOrig.Code != http.StatusOK {
		t.Fatalf("authorized /f/{id} got %d, want 200", recOrig.Code)
	}
	if recOrig.Body.Len() != 0 {
		t.Fatalf("expected empty body on accel offload, got %d bytes", recOrig.Body.Len())
	}
	wantETag := `"` + largeRec.SHA256 + `"`
	if gotETag := recOrig.Header().Get("ETag"); gotETag != wantETag {
		t.Fatalf("ETag = %q, want %q", gotETag, wantETag)
	}
	wantAccel := "/_internal_blobs/" + largeRec.StorageKey
	if gotAccel := recOrig.Header().Get("X-Accel-Redirect"); gotAccel != wantAccel {
		t.Fatalf("X-Accel-Redirect = %q, want %q", gotAccel, wantAccel)
	}
	if recOrig.Header().Get("Content-Type") != "image/png" || recOrig.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected headers: ct=%q nosniff=%q", recOrig.Header().Get("Content-Type"), recOrig.Header().Get("X-Content-Type-Options"))
	}

	// 3. Conditional If-None-Match returns 304 Not Modified with no accel header and empty body.
	req304 := httptest.NewRequest(http.MethodGet, base+"/f/"+largeRec.ID, nil)
	for _, c := range ownerCookies {
		req304.AddCookie(c)
	}
	req304.Header.Set("If-None-Match", wantETag)
	rec304 := env.serve(req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match got %d, want 304", rec304.Code)
	}
	if rec304.Body.Len() != 0 || rec304.Header().Get("X-Accel-Redirect") != "" {
		t.Fatalf("unexpected body/accel on 304: len=%d accel=%q", rec304.Body.Len(), rec304.Header().Get("X-Accel-Redirect"))
	}

	// 4. ?size=thumb materializes derived variant and points X-Accel-Redirect at variant key.
	recThumb := doAuthedForm(env, http.MethodGet, base+"/f/"+largeRec.ID+"?size=thumb", ownerCookies, nil)
	if recThumb.Code != http.StatusOK || recThumb.Body.Len() != 0 {
		t.Fatalf("thumb accel got code=%d bodyLen=%d", recThumb.Code, recThumb.Body.Len())
	}
	wantThumbKey := blob.VariantStorageKey("thumb", largeRec.SHA256)
	if got := recThumb.Header().Get("X-Accel-Redirect"); got != "/_internal_blobs/"+wantThumbKey {
		t.Fatalf("thumb X-Accel-Redirect = %q, want %q", got, "/_internal_blobs/"+wantThumbKey)
	}
	if gotETag := recThumb.Header().Get("ETag"); gotETag != `"`+blob.VariantETag(largeRec.SHA256, "thumb")+`"` {
		t.Fatalf("thumb ETag = %q", gotETag)
	}
	exists, err := env.server.blobSvc.Store().Backend().Exists(ctx, wantThumbKey)
	if err != nil || !exists {
		t.Fatalf("expected thumb variant %q to exist in backend: exists=%v err=%v", wantThumbKey, exists, err)
	}

	// 5. Small image ?size=thumb falls back to original storage key (never a nonexistent variant path).
	recSmallThumb := doAuthedForm(env, http.MethodGet, base+"/f/"+smallRec.ID+"?size=thumb", ownerCookies, nil)
	if recSmallThumb.Code != http.StatusOK {
		t.Fatalf("small thumb got %d", recSmallThumb.Code)
	}
	if got := recSmallThumb.Header().Get("X-Accel-Redirect"); got != "/_internal_blobs/"+smallRec.StorageKey {
		t.Fatalf("small thumb X-Accel-Redirect = %q, want original %q", got, "/_internal_blobs/"+smallRec.StorageKey)
	}

	// 6. PDF ?inline=1 preserves inline Content-Disposition and CSP alongside accel offload.
	recPDF := doAuthedForm(env, http.MethodGet, base+"/f/"+pdfRec.ID+"?inline=1", ownerCookies, nil)
	if recPDF.Code != http.StatusOK || recPDF.Body.Len() != 0 {
		t.Fatalf("pdf inline got code=%d bodyLen=%d", recPDF.Code, recPDF.Body.Len())
	}
	if got := recPDF.Header().Get("X-Accel-Redirect"); got != "/_internal_blobs/"+pdfRec.StorageKey {
		t.Fatalf("pdf X-Accel-Redirect = %q", got)
	}
	if cd := recPDF.Header().Get("Content-Disposition"); cd == "" || cd[:6] != "inline" {
		t.Fatalf("expected inline Content-Disposition, got %q", cd)
	}
	if csp := recPDF.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; frame-ancestors 'self'" {
		t.Fatalf("unexpected PDF CSP: %q", csp)
	}
}
