package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func TestD6RealtimeWSInvalidationACLRevocationAndCookieOnlyReject(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "d6-owner@example.com", "Maya WS", "strong-d6-owner-pass-123")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "d6-member@example.com", "Liam WS", "strong-d6-member-pass-123")

	ws, err := env.store.CreateWorkspace(ctx, "d6-acme", "D6 Acme", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}

	ownerMem, _ := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   ws.ID,
		OwnerMemberID: &ownerMem.ID,
		Title:         "Realtime Spec",
		CreatedBy:     owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := env.store.UpsertPageACL(ctx, ws.ID, pg.ID, member.ID, "edit", owner.ID, env.now)
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(env.server.Handler())
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/v1/ws"

	// 1. Cookie-only WebSocket upgrade without ticket MUST be rejected with 401.
	cookieHeader := make(http.Header)
	cookieHeader.Set("Origin", base)
	for _, c := range memberCookies {
		cookieHeader.Add("Cookie", c.Name+"="+c.Value)
	}
	_, respCookieOnly, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader:   cookieHeader,
		Subprotocols: []string{realtime.Subprotocol},
	})
	if err == nil {
		t.Fatal("expected cookie-only WS upgrade to fail")
	}
	if respCookieOnly != nil && respCookieOnly.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie-only WS upgrade status = %d, want 401", respCookieOnly.StatusCode)
	}

	// 2. A33 Mint single-use WS ticket -> A34 Dial /api/v1/ws with Origin + metis.v1
	ticketReqBody, _ := json.Marshal(map[string]any{"workspace_id": ws.ID})
	recTicket := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/ws-ticket", memberCookies, memberCSRF, nil, ticketReqBody)
	if recTicket.Code != http.StatusOK {
		t.Fatalf("A33 ws-ticket status = %d: %s", recTicket.Code, recTicket.Body.String())
	}
	var ticketResp struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(recTicket.Body.Bytes(), &ticketResp)

	// Disallowed cross-origin -> 403
	_, respBadOrig, err := websocket.Dial(ctx, wsURL+"?ticket="+ticketResp.Ticket, &websocket.DialOptions{
		HTTPHeader:   http.Header{"Origin": []string{"https://evil.example.com"}},
		Subprotocols: []string{realtime.Subprotocol},
	})
	if err == nil || (respBadOrig != nil && respBadOrig.StatusCode != http.StatusForbidden) {
		t.Fatalf("bad origin WS upgrade expected 403, got err=%v resp=%+v", err, respBadOrig)
	}

	conn, _, err := websocket.Dial(ctx, wsURL+"?ticket="+ticketResp.Ticket, &websocket.DialOptions{
		HTTPHeader:   http.Header{"Origin": []string{base}},
		Subprotocols: []string{realtime.Subprotocol},
	})
	if err != nil {
		t.Fatalf("A34 websocket.Dial failed: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	readFrame := func() realtime.Frame {
		t.Helper()
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, data, rerr := conn.Read(rctx)
		if rerr != nil {
			t.Fatalf("WS read frame failed: %v", rerr)
		}
		var f realtime.Frame
		if uerr := json.Unmarshal(data, &f); uerr != nil {
			t.Fatalf("decode WS frame: %v (%s)", uerr, string(data))
		}
		return f
	}

	// Expect hello -> send sub
	hello := readFrame()
	if hello.Type != realtime.FrameHello {
		t.Fatalf("expected hello frame, got %+v", hello)
	}
	subBytes, _ := json.Marshal(map[string]any{
		"type":   realtime.FrameSub,
		"topics": []string{"page:" + pg.ID, "inbox:" + member.ID, "tree:" + ws.ID},
		"since":  0,
	})
	if err := conn.Write(ctx, websocket.MessageText, subBytes); err != nil {
		t.Fatal(err)
	}
	subAck := readFrame()
	if subAck.Type != realtime.FrameSubscribed || len(subAck.Denied) != 0 {
		t.Fatalf("expected subscribed without denials, got %+v", subAck)
	}

	// 3. A6 op mutation by owner -> member receives live inv {type:"inv", topic:"page:<id>", parts:["blocks"]}
	opBody, _ := json.Marshal(map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"client_id":    "owner-tab-1",
		"ops": []map[string]any{
			{"op_id": ids.New(), "kind": "insert_block", "block_id": ids.New(), "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Live WS synced block"}}}},
		},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, opBody); rec.Code != http.StatusOK {
		t.Fatalf("A6 ops failed: %d %s", rec.Code, rec.Body.String())
	}
	invFrame := readFrame()
	if invFrame.Type != realtime.FrameInv || invFrame.Topic != "page:"+pg.ID || len(invFrame.Parts) == 0 || invFrame.Parts[0] != "blocks" {
		t.Fatalf("expected live blocks inv frame, got %+v", invFrame)
	}

	// 4. A42 remove member grant -> hub broadcasts acl.changed with Revoked: true!
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share/grants/"+grant.ID, ownerCookies, ownerCSRF, nil, []byte(`{"role":null}`)); rec.Code != http.StatusOK {
		t.Fatalf("A42 revoke grant failed: %d %s", rec.Code, rec.Body.String())
	}
	aclFrame := readFrame()
	if aclFrame.Type != realtime.FrameACLChanged || aclFrame.PageID != pg.ID || !aclFrame.Revoked {
		t.Fatalf("expected acl.changed Revoked=true, got %+v", aclFrame)
	}
}

func TestD6WorkspaceZIPExportAndSecretExclusion(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "d6-exp-owner@example.com", "Export Owner", "strong-d6-exp-owner-123")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "d6-exp-member@example.com", "Export Member", "strong-d6-exp-member-123")

	ws, err := env.store.CreateWorkspace(ctx, "d6-export", "D6 Export WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Exported Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	opBody, _ := json.Marshal(map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"client_id":    "exp-c1",
		"ops": []map[string]any{
			{"op_id": ids.New(), "kind": "insert_block", "block_id": ids.New(), "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Export body paragraph content."}}}},
		},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, opBody); rec.Code != http.StatusOK {
		t.Fatalf("insert block for export: %d", rec.Code)
	}

	// Upload a PNG blob so export bundles blobs/<sha256>
	if rec := doMultipartUpload(env, base+"/api/v1/files", ownerCookies, ownerCSRF, "file", "arch.png", "image/png", makeValidPNGBytes(t), map[string]string{"page_id": pg.ID}); rec.Code != http.StatusCreated {
		t.Fatalf("upload PNG for export: %d %s", rec.Code, rec.Body.String())
	}

	// Create a secret share link to verify secrets NEVER leak into export
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/share/links", ownerCookies, ownerCSRF, nil, []byte(`{"role":"view","password":"super-secret-share-pw"}`)); rec.Code != http.StatusCreated {
		t.Fatalf("create share link for export test: %d", rec.Code)
	}

	// Non-admin member MUST NOT export -> 403
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/export", memberCookies, memberCSRF, nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin export got %d, want 403", rec.Code)
	}

	// Owner creates export -> 201 signed URL -> downloads valid ZIP containing workspace.json, pages/*.md, and blobs/<sha256>
	recExp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/export", ownerCookies, ownerCSRF, nil, nil)
	if recExp.Code != http.StatusCreated {
		t.Fatalf("owner export got %d: %s", recExp.Code, recExp.Body.String())
	}
	var expResp struct {
		ExportID    string `json:"export_id"`
		DownloadURL string `json:"download_url"`
	}
	_ = json.Unmarshal(recExp.Body.Bytes(), &expResp)
	if expResp.DownloadURL == "" || strings.Contains(expResp.DownloadURL, "token=") {
		t.Fatalf("F13: expected token-free download_url, got: %s", recExp.Body.String())
	}

	// Query-string token MUST be rejected (400) and missing cookie MUST be rejected (403)
	if rec := doAuthedForm(env, http.MethodGet, base+expResp.DownloadURL+"?token=leaked", ownerCookies, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("query-string export token got %d, want 400", rec.Code)
	}
	if rec := doAuthedForm(env, http.MethodGet, base+expResp.DownloadURL, ownerCookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("missing export cookie got %d, want 403", rec.Code)
	}

	dlCookies := append(append([]*http.Cookie{}, ownerCookies...), recExp.Result().Cookies()...)
	recDL := doAuthedForm(env, http.MethodGet, base+expResp.DownloadURL, dlCookies, nil)
	if recDL.Code != http.StatusOK || recDL.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("download export failed: code=%d ct=%q", recDL.Code, recDL.Header().Get("Content-Type"))
	}
	// One-time export download cannot be replayed (410 Gone)
	if recReplay := doAuthedForm(env, http.MethodGet, base+expResp.DownloadURL, dlCookies, nil); recReplay.Code != http.StatusGone {
		t.Fatalf("F13: replayed export download got %d, want 410", recReplay.Code)
	}

	zr, err := zip.NewReader(bytes.NewReader(recDL.Body.Bytes()), int64(recDL.Body.Len()))
	if err != nil {
		t.Fatalf("invalid ZIP archive: %v", err)
	}
	var sawWorkspaceJSON, sawPageMD, sawBlob bool
	for _, f := range zr.File {
		rc, oerr := f.Open()
		if oerr != nil {
			t.Fatal(oerr)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		txt := string(b)
		if strings.Contains(txt, "$argon2id$") || strings.Contains(txt, "super-secret-share-pw") || strings.Contains(txt, "token_hash") || strings.Contains(txt, "storage_key") {
			t.Fatalf("export file %s leaked secret/hash/storage_key!", f.Name)
		}
		switch {
		case f.Name == "workspace.json":
			sawWorkspaceJSON = true
		case strings.HasPrefix(f.Name, "pages/") && strings.HasSuffix(f.Name, ".md"):
			if strings.Contains(txt, "Export body paragraph content.") {
				sawPageMD = true
			}
		case strings.HasPrefix(f.Name, "blobs/"):
			sawBlob = true
		}
	}
	if !sawWorkspaceJSON || !sawPageMD || !sawBlob {
		t.Fatalf("export ZIP missing expected contents: workspace.json=%v page.md=%v blob=%v", sawWorkspaceJSON, sawPageMD, sawBlob)
	}
}

func TestD6StandaloneWorkspaceExportWithoutCookie(t *testing.T) {
	env := newTestEnv(t, false, true)
	ctx := context.Background()

	ws, err := env.store.GetWorkspaceBySlug(ctx, "local")
	if err != nil {
		t.Fatalf("GetWorkspaceBySlug(local): %v", err)
	}

	// Standalone desktop exports must succeed without requiring WKWebView path-scoped cookies.
	reqCreate := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/workspaces/"+ws.ID+"/export", strings.NewReader("{}"))
	reqCreate.Header.Set("Content-Type", "application/json")
	recCreate := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("standalone export create status = %d: %s", recCreate.Code, recCreate.Body.String())
	}
	var expResp struct {
		DownloadURL string `json:"download_url"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &expResp); err != nil || expResp.DownloadURL == "" {
		t.Fatalf("decode export create response: err=%v body=%s", err, recCreate.Body.String())
	}

	reqDL := httptest.NewRequest(http.MethodGet, "wails://wails.localhost"+expResp.DownloadURL, nil)
	recDL := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recDL, reqDL)
	if recDL.Code != http.StatusOK || recDL.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("standalone cookie-less export download = %d ct=%q body=%s", recDL.Code, recDL.Header().Get("Content-Type"), recDL.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(recDL.Body.Bytes()), int64(recDL.Body.Len()))
	if err != nil {
		t.Fatalf("standalone ZIP invalid: %v", err)
	}
	var hasJSON bool
	for _, f := range zr.File {
		if f.Name == "workspace.json" {
			hasJSON = true
			break
		}
	}
	if !hasJSON {
		t.Fatalf("standalone ZIP missing workspace.json")
	}

	// One-time export cannot be replayed.
	reqReplay := httptest.NewRequest(http.MethodGet, "wails://wails.localhost"+expResp.DownloadURL, nil)
	recReplay := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recReplay, reqReplay)
	if recReplay.Code != http.StatusGone {
		t.Fatalf("standalone export replay status = %d, want 410", recReplay.Code)
	}
}

func TestD6WorkspaceZIPImportRoundTrip(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "d6-imp-owner@example.com", "Import Owner", "strong-d6-imp-owner-123")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "d6-imp-member@example.com", "Import Member", "strong-d6-imp-member-123")

	srcWS, err := env.store.CreateWorkspace(ctx, "d6-src", "Source WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	dstWS, err := env.store.CreateWorkspace(ctx, "d6-dst", "Dest WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), dstWS.ID, member.ID); err != nil {
		t.Fatal(err)
	}

	parentPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: srcWS.ID,
		Title:       "Roadmap Root",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	childPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  srcWS.ID,
		ParentPageID: &parentPage.ID,
		Title:        "Milestone Details",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	pngRaw := makeValidPNGBytes(t)
	upRec := doMultipartUpload(env, base+"/api/v1/files", ownerCookies, ownerCSRF, "file", "diagram.png", "image/png", pngRaw, map[string]string{"page_id": parentPage.ID})
	if upRec.Code != http.StatusCreated {
		t.Fatalf("upload PNG failed: %d %s", upRec.Code, upRec.Body.String())
	}
	var upResp struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	_ = json.Unmarshal(upRec.Body.Bytes(), &upResp)

	opBody, _ := json.Marshal(map[string]any{
		"base_version": parentPage.Version,
		"atomic":       true,
		"client_id":    "imp-c1",
		"ops": []map[string]any{
			{"op_id": ids.New(), "kind": "insert_block", "block_id": ids.New(), "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Imported roadmap summary"}}}},
			{"op_id": ids.New(), "kind": "insert_block", "block_id": ids.New(), "type": "image", "prepend": false, "props": map[string]any{"file_id": upResp.File.ID, "caption": "Arch PNG"}},
		},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+parentPage.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, opBody); rec.Code != http.StatusOK {
		t.Fatalf("insert blocks for import: %d %s", rec.Code, rec.Body.String())
	}

	childOpBody, _ := json.Marshal(map[string]any{
		"base_version": childPage.Version,
		"atomic":       true,
		"client_id":    "imp-c2",
		"ops": []map[string]any{
			{"op_id": ids.New(), "kind": "insert_block", "block_id": ids.New(), "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Child milestone note"}}}},
		},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+childPage.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, childOpBody); rec.Code != http.StatusOK {
		t.Fatalf("insert child block for import: %d %s", rec.Code, rec.Body.String())
	}

	// Export source workspace ZIP.
	recExp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/workspaces/"+srcWS.ID+"/export", ownerCookies, ownerCSRF, nil, nil)
	if recExp.Code != http.StatusCreated {
		t.Fatalf("source export failed: %d %s", recExp.Code, recExp.Body.String())
	}
	var expResp struct {
		DownloadURL string `json:"download_url"`
	}
	_ = json.Unmarshal(recExp.Body.Bytes(), &expResp)
	dlCookies := append(append([]*http.Cookie{}, ownerCookies...), recExp.Result().Cookies()...)
	recDL := doAuthedForm(env, http.MethodGet, base+expResp.DownloadURL, dlCookies, nil)
	if recDL.Code != http.StatusOK {
		t.Fatalf("source download failed: %d", recDL.Code)
	}
	zipBytes := recDL.Body.Bytes()

	// Non-admin member MUST NOT import -> 403.
	if recForbid := doMultipartUpload(env, base+"/api/v1/workspaces/"+dstWS.ID+"/import", memberCookies, memberCSRF, "file", "export.zip", "application/zip", zipBytes, nil); recForbid.Code != http.StatusForbidden {
		t.Fatalf("non-admin import got %d, want 403", recForbid.Code)
	}

	// Invalid / non-ZIP archive -> 422.
	if recBadZip := doMultipartUpload(env, base+"/api/v1/workspaces/"+dstWS.ID+"/import", ownerCookies, ownerCSRF, "file", "broken.zip", "application/zip", []byte("not-a-zip"), nil); recBadZip.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid zip import got %d, want 422", recBadZip.Code)
	}

	// ZIP missing workspace.json -> 422.
	var noJSONBuf bytes.Buffer
	zwMissing := zip.NewWriter(&noJSONBuf)
	fwMissing, _ := zwMissing.Create("readme.txt")
	_, _ = fwMissing.Write([]byte("hello"))
	_ = zwMissing.Close()
	if recMissing := doMultipartUpload(env, base+"/api/v1/workspaces/"+dstWS.ID+"/import", ownerCookies, ownerCSRF, "file", "missing.zip", "application/zip", noJSONBuf.Bytes(), nil); recMissing.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing workspace.json import got %d, want 422", recMissing.Code)
	}

	srcSnap, err := env.store.ExportWorkspaceSnapshot(ctx, srcWS.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantPages := 0
	for _, p := range srcSnap.Pages {
		if p.Kind != "row" {
			wantPages++
		}
	}

	// Owner imports valid ZIP into dstWS -> 200 OK with preserved hierarchy, blocks, and remapped blob.
	recImp := doMultipartUpload(env, base+"/api/v1/workspaces/"+dstWS.ID+"/import", ownerCookies, ownerCSRF, "file", "export.zip", "application/zip", zipBytes, nil)
	if recImp.Code != http.StatusOK {
		t.Fatalf("owner import got %d: %s", recImp.Code, recImp.Body.String())
	}
	var impResp struct {
		ImportedPages  int    `json:"imported_pages"`
		ImportedBlocks int    `json:"imported_blocks"`
		ImportedFiles  int    `json:"imported_files"`
		FirstPageID    string `json:"first_page_id"`
	}
	if err := json.Unmarshal(recImp.Body.Bytes(), &impResp); err != nil {
		t.Fatalf("decode import response: %v", err)
	}
	if impResp.ImportedPages != wantPages || impResp.ImportedBlocks != len(srcSnap.Blocks) || impResp.ImportedFiles != 1 || impResp.FirstPageID == "" {
		t.Fatalf("unexpected import counts: %+v (want pages=%d blocks=%d files=1)", impResp, wantPages, len(srcSnap.Blocks))
	}

	dstPages, err := env.store.ListSidebarPages(ctx, dstWS.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	var impRoot, impChild store.Page
	for _, pg := range dstPages {
		if pg.Title == "Roadmap Root" {
			impRoot = pg
		} else if pg.Title == "Milestone Details" {
			impChild = pg
		}
	}
	if impRoot.ID == "" || impChild.ID == "" {
		t.Fatalf("imported pages missing in dstWS: root=%+v child=%+v", impRoot, impChild)
	}
	if impChild.ParentPageID == nil || *impChild.ParentPageID != impRoot.ID {
		t.Fatalf("child parent mismatch: got %v, want %s", impChild.ParentPageID, impRoot.ID)
	}

	rootBlocks, err := env.store.ListLiveBlocksByPage(ctx, impRoot.ID)
	if err != nil || len(rootBlocks) != 2 {
		t.Fatalf("imported root blocks = %d err=%v", len(rootBlocks), err)
	}
	if !strings.Contains(rootBlocks[0].PlainText, "Imported roadmap summary") {
		t.Fatalf("imported paragraph text = %q", rootBlocks[0].PlainText)
	}
	var imgProps struct {
		FileID string `json:"file_id"`
	}
	if err := json.Unmarshal([]byte(rootBlocks[1].Props), &imgProps); err != nil || imgProps.FileID == "" || imgProps.FileID == upResp.File.ID {
		t.Fatalf("expected remapped file_id in image block props, got %s (src=%s)", rootBlocks[1].Props, upResp.File.ID)
	}
	recFile := doAuthedForm(env, http.MethodGet, base+"/f/"+imgProps.FileID, ownerCookies, nil)
	if recFile.Code != http.StatusOK || !bytes.Equal(recFile.Body.Bytes(), pngRaw) {
		t.Fatalf("remapped imported file fetch code=%d len=%d", recFile.Code, recFile.Body.Len())
	}
}

type sharedMemReadSeekCloser struct {
	*bytes.Reader
}

func (sharedMemReadSeekCloser) Close() error { return nil }

type sharedMemBlobBackend struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newSharedMemBlobBackend() *sharedMemBlobBackend {
	return &sharedMemBlobBackend{objects: make(map[string][]byte)}
}

func (b *sharedMemBlobBackend) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	b.objects[key] = data
	b.mu.Unlock()
	return int64(len(data)), nil
}

func (b *sharedMemBlobBackend) Open(_ context.Context, key string) (blob.ReadSeekCloser, blob.ObjectInfo, error) {
	b.mu.Lock()
	data, ok := b.objects[key]
	b.mu.Unlock()
	if !ok {
		return nil, blob.ObjectInfo{}, blob.ErrBlobNotFound
	}
	return sharedMemReadSeekCloser{Reader: bytes.NewReader(data)}, blob.ObjectInfo{Size: int64(len(data))}, nil
}

func (b *sharedMemBlobBackend) Delete(_ context.Context, key string) error {
	b.mu.Lock()
	delete(b.objects, key)
	b.mu.Unlock()
	return nil
}

func (b *sharedMemBlobBackend) Exists(_ context.Context, key string) (bool, error) {
	b.mu.Lock()
	_, ok := b.objects[key]
	b.mu.Unlock()
	return ok, nil
}

func TestMultiReplicaSharedBlobExportDownloadAndReplay(t *testing.T) {
	ctx := context.Background()
	sharedDir := t.TempDir()
	st, err := store.Open(ctx, sharedDir, filepath.Join(sharedDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	nowFn := func() time.Time { return time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC) }
	sharedBackend := newSharedMemBlobBackend()
	sharedBroker := realtime.NewInProcessBroker()
	defer sharedBroker.Close()

	makeReplica := func() *testEnv {
		repDir := t.TempDir()
		cfg := config.DefaultConfig()
		cfg.Mode = config.ModeServer
		cfg.DataDir = repDir
		cfg.DBURL = filepath.Join(sharedDir, "metis.db")
		cfg.BaseURL = "https://metis.example.com"
		cfg.SecretKey = "0123456789abcdef0123456789abcdef"
		cfg.Mailer = "console"
		cfg.BlobBackend = "s3"

		authSvc := auth.NewService(st, auth.Config{SecretKey: []byte(cfg.SecretKey), BaseURL: cfg.BaseURL, Now: nowFn})
		bs, berr := blob.NewStoreWithBackend(repDir, sharedBackend, cfg.MaxUploadBytes, cfg.WorkspaceQuotaBytes)
		if berr != nil {
			t.Fatal(berr)
		}
		blobSvc := blob.NewService(st, bs, nowFn)
		rend, rerr := view.NewRenderer("test")
		if rerr != nil {
			t.Fatal(rerr)
		}
		hub := realtime.NewHub(realtime.HubOptions{Broker: sharedBroker, Now: nowFn})
		t.Cleanup(func() { _ = hub.Close() })
		srv, serr := New(Deps{
			Config: cfg,
			Store:  st,
			Auth:   authSvc,
			Audit:  audit.NewService(st),
			View:   rend,
			Jobs:   jobs.NewPool(st, mailer.NewConsoleMailer(), jobs.Options{}),
			Mailer: mailer.NewConsoleMailer(),
			Blob:   blobSvc,
			Hub:    hub,
			Now:    nowFn,
		})
		if serr != nil {
			t.Fatal(serr)
		}
		return &testEnv{store: st, auth: authSvc, server: srv}
	}

	replicaA := makeReplica()
	replicaB := makeReplica()
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, replicaA, "cluster-export@example.com", "Cluster Owner", "strong-cluster-pass-123")
	ws, err := st.CreateWorkspace(ctx, "cluster-ws", "Cluster WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Replicated Export", CreatedBy: owner.ID}); err != nil {
		t.Fatal(err)
	}

	// Create export on Replica A.
	recCreate := doAuthedJSONWithHeaders(replicaA, http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/export", cookies, csrf, nil, nil)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("replicaA create export got %d: %s", recCreate.Code, recCreate.Body.String())
	}
	var expResp struct {
		ExportID    string `json:"export_id"`
		DownloadURL string `json:"download_url"`
	}
	_ = json.Unmarshal(recCreate.Body.Bytes(), &expResp)
	if expResp.ExportID == "" {
		t.Fatalf("expected export_id in response: %s", recCreate.Body.String())
	}
	if ok, _ := sharedBackend.Exists(ctx, "exports/"+expResp.ExportID+".zip"); !ok {
		t.Fatalf("expected export archive staged in shared blob backend")
	}

	// Download export from Replica B cleanly succeeds!
	dlCookies := append(append([]*http.Cookie{}, cookies...), recCreate.Result().Cookies()...)
	recDL := doAuthedForm(replicaB, http.MethodGet, base+expResp.DownloadURL, dlCookies, nil)
	if recDL.Code != http.StatusOK || recDL.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("replicaB download export got %d ct=%q body=%s", recDL.Code, recDL.Header().Get("Content-Type"), recDL.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(recDL.Body.Bytes()), int64(recDL.Body.Len()))
	if err != nil || len(zr.File) == 0 {
		t.Fatalf("replicaB downloaded invalid zip: err=%v files=%d", err, len(zr.File))
	}
	if ok, _ := sharedBackend.Exists(ctx, "exports/"+expResp.ExportID+".zip"); ok {
		t.Fatalf("expected shared blob export object to be deleted after download")
	}

	// Replay on Replica A must return 410 Gone via shared broker single-use ticket claim.
	if recReplay := doAuthedForm(replicaA, http.MethodGet, base+expResp.DownloadURL, dlCookies, nil); recReplay.Code != http.StatusGone {
		t.Fatalf("replay export on replicaA got %d, want 410", recReplay.Code)
	}
}
