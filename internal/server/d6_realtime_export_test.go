package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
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
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}

	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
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
	_ = tss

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
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}

	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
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
