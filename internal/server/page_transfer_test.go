package server

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func seedPageWithTextAndChild(t *testing.T, env *testEnv, wsID, userID, rootTitle, childTitle string) (store.Page, store.Page) {
	t.Helper()
	ctx := context.Background()
	root, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: wsID,
		Title:       rootTitle,
		CreatedBy:   userID,
	})
	if err != nil {
		t.Fatal(err)
	}
	insertBlk := func(pageID, text string) {
		if err := env.store.WithTx(ctx, func(tx *sql.Tx) error {
			_, berr := env.store.InsertBlockTx(ctx, tx, store.Block{
				ID:          ids.New(),
				WorkspaceID: wsID,
				PageID:      pageID,
				OrderKey:    "V",
				Type:        "paragraph",
				Props:       `{"spans":[{"text":"` + text + `"}]}`,
				PlainText:   text,
				Version:     1,
				CreatedBy:   userID,
				UpdatedBy:   userID,
				CreatedAt:   env.now,
				UpdatedAt:   env.now,
			})
			return berr
		}); err != nil {
			t.Fatal(err)
		}
	}
	insertBlk(root.ID, "Root body")
	child, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  wsID,
		ParentPageID: &root.ID,
		Title:        childTitle,
		CreatedBy:    userID,
	})
	if err != nil {
		t.Fatal(err)
	}
	insertBlk(child.ID, "Child body")
	return root, child
}

func doTransferJSON(t *testing.T, env *testEnv, base string, cookies []*http.Cookie, csrf string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, base+"/api/v1/transfer", bytes.NewReader(raw))
	addCookies(req, cookies)
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	req.Header.Set("Content-Type", "application/json")
	return env.serve(req)
}

func TestPageTransferLocalMoveCopyAndPermissions(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"

	ownerCookies, ownerCSRF := createSessionAndCSRF(t, env, base, "xfer-owner@example.com", "Owner", []string{"metis_admin"})
	owner, err := env.store.GetUserByEmail(ctx, "xfer-owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	guestCookies, guestCSRF := createSessionAndCSRF(t, env, base, "xfer-guest@example.com", "Guest", []string{"metis_guest"})
	guest, err := env.store.GetUserByEmail(ctx, "xfer-guest@example.com")
	if err != nil {
		t.Fatal(err)
	}

	wsA, err := env.store.CreateWorkspaceWithKind(ctx, "xfer-ws-a", "WS A", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	wsB, err := env.store.CreateWorkspaceWithKind(ctx, "xfer-ws-b", "WS B", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, wsA.ID, guest.ID, "guest", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, wsB.ID, guest.ID, "guest", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// Verify GET /api/v1/workspaces includes can_write per caller capability.
	wsReq := httptest.NewRequest(http.MethodGet, base+"/api/v1/workspaces", nil)
	addCookies(wsReq, guestCookies)
	wsRec := env.serve(wsReq)
	if wsRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/workspaces guest expected 200, got %d", wsRec.Code)
	}
	var wsResp struct {
		Workspaces []struct {
			ID       string `json:"id"`
			CanWrite bool   `json:"can_write"`
		} `json:"workspaces"`
	}
	if err := json.Unmarshal(wsRec.Body.Bytes(), &wsResp); err != nil {
		t.Fatal(err)
	}
	for _, w := range wsResp.Workspaces {
		if w.CanWrite {
			t.Fatalf("expected guest can_write=false for workspace %s", w.ID)
		}
	}

	root, child := seedPageWithTextAndChild(t, env, wsA.ID, owner.ID, "Manual", "Chapter One")
	anchor, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: wsA.ID, Title: "Shelf", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Reject move with include_subpages=false.
	badMove := doTransferJSON(t, env, base, ownerCookies, ownerCSRF, map[string]any{
		"mode":                "move",
		"include_subpages":    false,
		"source_workspace_id": wsA.ID,
		"source_page_id":      root.ID,
		"target_workspace_id": wsB.ID,
	})
	if badMove.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for move include_subpages=false, got %d (%s)", badMove.Code, badMove.Body.String())
	}

	// Copy single page ONLY (This page only) into wsB -> 0 child pages.
	copySingle := doTransferJSON(t, env, base, ownerCookies, ownerCSRF, map[string]any{
		"mode":                "copy",
		"include_subpages":    false,
		"source_workspace_id": wsA.ID,
		"source_page_id":      root.ID,
		"target_workspace_id": wsB.ID,
	})
	if copySingle.Code != http.StatusCreated {
		t.Fatalf("single copy failed: %d %s", copySingle.Code, copySingle.Body.String())
	}
	var singleRes transferResponse
	if err := json.Unmarshal(copySingle.Body.Bytes(), &singleRes); err != nil {
		t.Fatal(err)
	}
	if singleRes.ImportedPages != 1 || singleRes.FirstPageID == root.ID {
		t.Fatalf("unexpected single copy result: %+v", singleRes)
	}

	// Copy with subpages into wsA nested under Shelf -> imports both root & child with fresh IDs.
	copyTree := doTransferJSON(t, env, base, ownerCookies, ownerCSRF, map[string]any{
		"mode":                  "copy",
		"include_subpages":      true,
		"source_workspace_id":   wsA.ID,
		"source_page_id":        root.ID,
		"target_workspace_id":   wsA.ID,
		"target_parent_page_id": anchor.ID,
	})
	if copyTree.Code != http.StatusCreated {
		t.Fatalf("subtree copy failed: %d %s", copyTree.Code, copyTree.Body.String())
	}
	var treeRes transferResponse
	if err := json.Unmarshal(copyTree.Body.Bytes(), &treeRes); err != nil {
		t.Fatal(err)
	}
	if treeRes.ImportedPages != 2 {
		t.Fatalf("expected 2 imported pages for subtree copy, got %+v", treeRes)
	}

	// Guest cannot copy into wsB (403) nor export unreadable restricted descendant.
	guestCopy := doTransferJSON(t, env, base, guestCookies, guestCSRF, map[string]any{
		"mode":                "copy",
		"include_subpages":    false,
		"source_workspace_id": wsA.ID,
		"source_page_id":      root.ID,
		"target_workspace_id": wsB.ID,
	})
	if guestCopy.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for guest copy, got %d", guestCopy.Code)
	}

	// Same-host Move root + child from wsA to wsB.
	moveResp := doTransferJSON(t, env, base, ownerCookies, ownerCSRF, map[string]any{
		"mode":                "move",
		"include_subpages":    true,
		"source_workspace_id": wsA.ID,
		"source_page_id":      root.ID,
		"target_workspace_id": wsB.ID,
	})
	if moveResp.Code != http.StatusOK {
		t.Fatalf("same-host cross-ws move failed: %d %s", moveResp.Code, moveResp.Body.String())
	}
	if _, err := env.store.GetPageByID(ctx, wsA.ID, root.ID); !errorsIsNotFound(err) {
		t.Fatalf("expected source page removed from wsA, got err=%v", err)
	}
	if movedChild, err := env.store.GetPageByID(ctx, wsB.ID, child.ID); err != nil || movedChild.Title != "Chapter One" {
		t.Fatalf("expected child moved to wsB, got %+v err=%v", movedChild, err)
	}

	// Restricted child denies bundle export for unauthorized viewer.
	restrictedChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  wsA.ID,
		ParentPageID: &anchor.ID,
		Title:        "Secret Child",
		Restricted:   true,
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = restrictedChild
	bundleReq := httptest.NewRequest(http.MethodGet, base+"/api/v1/pages/"+anchor.ID+"/bundle?include_subpages=1", nil)
	addCookies(bundleReq, guestCookies)
	bundleRec := env.serve(bundleReq)
	if bundleRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 bundling subtree with unreadable restricted child, got %d", bundleRec.Code)
	}
}

func TestPageTransferCrossHostLocalAndRemote(t *testing.T) {
	ctx := context.Background()

	// Remote sharing server (hosted OIDC mode)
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

	remCookies, _ := createSessionAndCSRF(t, remoteEnv, remoteSrv.URL, "rem-owner@example.com", "Rem Owner", []string{"metis_admin"})
	remOwner, err := remoteEnv.store.GetUserByEmail(ctx, "rem-owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	remWS, err := remoteEnv.store.CreateWorkspaceWithKind(ctx, "rem-book", "Remote Book", remOwner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	remToks := issueOAuthTokensForUser(t, remoteEnv, remoteSrv.URL, remCookies[0], "http://127.0.0.1/cb")

	// Standalone local desktop server connecting to remoteSrv
	localEnv := newTestEnv(t, false, true)
	localEnv.server.deps.Config.FederationAllowPrivateNetwork = true
	localOwnerID := localEnv.server.deps.StandaloneOwner.UserID
	localWS, err := localEnv.store.GetWorkspaceByID(ctx, localEnv.server.deps.StandaloneOwner.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	accEnc, err := sealRemoteToken(localEnv.server.secretKey, remToks.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := localEnv.store.CreateRemoteConnection(ctx, store.RemoteConnection{
		UserID:         localOwnerID,
		Name:           "Home Server",
		ServerURL:      remoteSrv.URL,
		AccessTokenEnc: accEnc,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create local subtree (Page + Child) and transfer Local -> Remote (Move), then Remote -> Local (Move), then Local -> Remote (Move) again!
	localRoot, localChild := seedPageWithTextAndChild(t, localEnv, localWS.ID, localOwnerID, "Back And Forth", "Nested Subpage")

	// 1. Cross-host Move failure safety: invalid target workspace leaves source untouched.
	badXfer := doTransferJSON(t, localEnv, "wails://", nil, localEnv.server.deps.StandaloneOwner.SessionID, map[string]any{
		"mode":                "move",
		"include_subpages":    true,
		"source_workspace_id": localWS.ID,
		"source_page_id":      localRoot.ID,
		"target_conn_id":      rc.ID,
		"target_workspace_id": ids.New(),
	})
	if badXfer.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when remote target workspace missing, got %d (%s)", badXfer.Code, badXfer.Body.String())
	}
	if stillHere, err := localEnv.store.GetPageByID(ctx, localWS.ID, localRoot.ID); err != nil || stillHere.DeletedAt != nil {
		t.Fatalf("source page must remain live after failed cross-host move: pg=%+v err=%v", stillHere, err)
	}

	// 2. Local -> Remote Copy (This page only).
	copySingle := doTransferJSON(t, localEnv, "wails://", nil, "", map[string]any{
		"mode":                "copy",
		"include_subpages":    false,
		"source_workspace_id": localWS.ID,
		"source_page_id":      localRoot.ID,
		"target_conn_id":      rc.ID,
		"target_workspace_id": remWS.ID,
	})
	if copySingle.Code != http.StatusCreated {
		t.Fatalf("local->remote single copy failed: %d %s", copySingle.Code, copySingle.Body.String())
	}
	var copyRes transferResponse
	if err := json.Unmarshal(copySingle.Body.Bytes(), &copyRes); err != nil {
		t.Fatal(err)
	}
	if copyRes.ImportedPages != 1 || copyRes.FirstPageID == "" || copyRes.SourceDeleted {
		t.Fatalf("unexpected local->remote copy response: %+v", copyRes)
	}

	// 3. Local -> Remote Move (entire subtree + soft-delete local source into Trash).
	moveToRemote := doTransferJSON(t, localEnv, "wails://", nil, "", map[string]any{
		"mode":                "move",
		"include_subpages":    true,
		"source_workspace_id": localWS.ID,
		"source_page_id":      localRoot.ID,
		"target_conn_id":      rc.ID,
		"target_workspace_id": remWS.ID,
	})
	if moveToRemote.Code != http.StatusOK {
		t.Fatalf("local->remote move failed: %d %s", moveToRemote.Code, moveToRemote.Body.String())
	}
	var move1 transferResponse
	if err := json.Unmarshal(moveToRemote.Body.Bytes(), &move1); err != nil {
		t.Fatal(err)
	}
	if !move1.SourceDeleted || move1.ImportedPages != 2 || move1.TargetConnID != rc.ID {
		t.Fatalf("unexpected local->remote move response: %+v", move1)
	}
	// Source subtree is in Trash locally.
	if gone, err := localEnv.store.GetPageByID(ctx, localWS.ID, localRoot.ID); err != nil || gone.DeletedAt == nil {
		t.Fatalf("expected local root soft-deleted in trash, got pg=%+v err=%v", gone, err)
	}
	if goneChild, err := localEnv.store.GetPageByID(ctx, localWS.ID, localChild.ID); err != nil || goneChild.DeletedAt == nil {
		t.Fatalf("expected local child soft-deleted in trash, got pg=%+v err=%v", goneChild, err)
	}
	// Remote copy is readable (StripPrivacy applied) and not locked under unmapped private owner.
	remPg, err := remoteEnv.store.GetPageByID(ctx, remWS.ID, move1.FirstPageID)
	if err != nil || remPg.Restricted {
		t.Fatalf("expected remote transferred page unrestricted in shared target WS, got pg=%+v err=%v", remPg, err)
	}

	// 4. Move BACK Remote -> Local, and then Local -> Remote again (multiple soft-deleted copies of same title!).
	moveBack := doTransferJSON(t, localEnv, "wails://", nil, "", map[string]any{
		"mode":                "move",
		"include_subpages":    true,
		"source_conn_id":      rc.ID,
		"source_workspace_id": remWS.ID,
		"source_page_id":      move1.FirstPageID,
		"target_workspace_id": localWS.ID,
	})
	if moveBack.Code != http.StatusOK {
		t.Fatalf("remote->local move failed: %d %s", moveBack.Code, moveBack.Body.String())
	}
	var move2 transferResponse
	if err := json.Unmarshal(moveBack.Body.Bytes(), &move2); err != nil {
		t.Fatal(err)
	}
	if !move2.SourceDeleted || move2.ImportedPages != 2 {
		t.Fatalf("unexpected remote->local move response: %+v", move2)
	}

	// Move Local -> Remote a second time -> multiple trashed copies with same title succeed!
	moveToRemoteAgain := doTransferJSON(t, localEnv, "wails://", nil, "", map[string]any{
		"mode":                "move",
		"include_subpages":    true,
		"source_workspace_id": localWS.ID,
		"source_page_id":      move2.FirstPageID,
		"target_conn_id":      rc.ID,
		"target_workspace_id": remWS.ID,
	})
	if moveToRemoteAgain.Code != http.StatusOK {
		t.Fatalf("second local->remote move with same title failed: %d %s", moveToRemoteAgain.Code, moveToRemoteAgain.Body.String())
	}
	var move3 transferResponse
	if err := json.Unmarshal(moveToRemoteAgain.Body.Bytes(), &move3); err != nil {
		t.Fatal(err)
	}
	if !move3.SourceDeleted || move3.ImportedPages != 2 {
		t.Fatalf("unexpected second move response: %+v", move3)
	}
}

func errorsIsNotFound(err error) bool {
	return err != nil && err.Error() == store.ErrNotFound.Error()
}

type slowChunkReader struct {
	data  []byte
	off   int
	split int
	delay time.Duration
	slept bool
}

func (s *slowChunkReader) Read(p []byte) (int, error) {
	if s.off >= len(s.data) {
		return 0, io.EOF
	}
	if !s.slept && s.off >= s.split {
		s.slept = true
		time.Sleep(s.delay)
	}
	end := len(s.data)
	if !s.slept && end > s.split {
		end = s.split
	}
	n := copy(p, s.data[s.off:end])
	s.off += n
	return n, nil
}

func TestPageTransferExtendsServerReadWriteDeadlines(t *testing.T) {
	ctx := context.Background()
	remoteEnv := newTestEnv(t, false, false)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	base := "http://" + ln.Addr().String()
	remoteEnv.server.deps.Config.BaseURL = base
	remoteEnv.server.deps.Config.OIDCIssuer = base
	remoteEnv.server.deps.Config.FederationAllowPrivateNetwork = true
	remoteEnv.auth = auth.NewService(remoteEnv.store, auth.Config{
		SecretKey: []byte(remoteEnv.server.deps.Config.SecretKey),
		BaseURL:   base,
		Now:       func() time.Time { return remoteEnv.now },
	})

	srv := &http.Server{
		Handler:           remoteEnv.server.Handler(),
		ReadHeaderTimeout: time.Second,
		ReadTimeout:       150 * time.Millisecond,
		WriteTimeout:      150 * time.Millisecond,
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	})

	remCookies, _ := createSessionAndCSRF(t, remoteEnv, base, "deadline-owner@example.com", "Deadline Owner", []string{"metis_admin"})
	remOwner, err := remoteEnv.store.GetUserByEmail(ctx, "deadline-owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	remWS, err := remoteEnv.store.CreateWorkspaceWithKind(ctx, "deadline-ws", "Deadline WS", remOwner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	remToks := issueOAuthTokensForUser(t, remoteEnv, base, remCookies[0], "http://127.0.0.1/cb")

	// Build minimal valid page-bundle.zip in memory.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	wj, err := zw.Create("workspace.json")
	if err != nil {
		t.Fatal(err)
	}
	srcPageID := ids.New()
	if err := json.NewEncoder(wj).Encode(store.WorkspaceExport{
		ExportedAt: remoteEnv.now,
		Workspace: store.ExportWorkspace{
			ID:        ids.New(),
			Slug:      "src-ws",
			Name:      "Src",
			CreatedAt: remoteEnv.now,
			UpdatedAt: remoteEnv.now,
		},
		Pages: []store.ExportPage{{
			ID:        srcPageID,
			Kind:      "doc",
			Title:     "Slow Transfer Page",
			Slug:      "slow-transfer-page",
			OrderKey:  "V",
			CreatedBy: remOwner.ID,
			CreatedAt: remoteEnv.now,
			UpdatedAt: remoteEnv.now,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, err := mw.CreateFormFile("file", "page-bundle.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(zipBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	bodyBytes := mpBuf.Bytes()
	slow := &slowChunkReader{
		data:  bodyBytes,
		split: len(bodyBytes) / 2,
		delay: 250 * time.Millisecond, // > server 150ms ReadTimeout & WriteTimeout
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/workspaces/"+remWS.ID+"/pages/import", slow)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(bodyBytes))
	req.Header.Set("Authorization", "Bearer "+remToks.AccessToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("slow import upload across 150ms server deadlines failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 201 Created, got %d (%s)", resp.StatusCode, string(raw))
	}
}

func TestPageTransferCrossHostLargeSubtreeDedupAndMissingBlob(t *testing.T) {
	ctx := context.Background()

	remoteEnv := newTestEnv(t, false, false)

	var mu sync.Mutex
	var gotImportContentLength int64
	var gotChunked bool

	spyHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pages/import") {
			mu.Lock()
			gotImportContentLength = r.ContentLength
			for _, te := range r.TransferEncoding {
				if strings.EqualFold(te, "chunked") {
					gotChunked = true
				}
			}
			mu.Unlock()
		}
		remoteEnv.server.Handler().ServeHTTP(w, r)
	})

	remoteSrv := httptest.NewServer(spyHandler)
	defer remoteSrv.Close()
	remoteEnv.server.deps.Config.BaseURL = remoteSrv.URL
	remoteEnv.server.deps.Config.OIDCIssuer = remoteSrv.URL
	remoteEnv.server.deps.Config.FederationAllowPrivateNetwork = true
	remoteEnv.auth = auth.NewService(remoteEnv.store, auth.Config{
		SecretKey: []byte(remoteEnv.server.deps.Config.SecretKey),
		BaseURL:   remoteSrv.URL,
		Now:       func() time.Time { return remoteEnv.now },
	})

	remCookies, _ := createSessionAndCSRF(t, remoteEnv, remoteSrv.URL, "bulk-rem@example.com", "Bulk Rem", []string{"metis_admin"})
	remOwner, err := remoteEnv.store.GetUserByEmail(ctx, "bulk-rem@example.com")
	if err != nil {
		t.Fatal(err)
	}
	remWS, err := remoteEnv.store.CreateWorkspaceWithKind(ctx, "bulk-rem-ws", "Bulk Rem WS", remOwner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	remToks := issueOAuthTokensForUser(t, remoteEnv, remoteSrv.URL, remCookies[0], "http://127.0.0.1/cb")

	localEnv := newTestEnv(t, false, true)
	localEnv.server.deps.Config.FederationAllowPrivateNetwork = true
	localOwnerID := localEnv.server.deps.StandaloneOwner.UserID
	localWS, err := localEnv.store.GetWorkspaceByID(ctx, localEnv.server.deps.StandaloneOwner.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	accEnc, err := sealRemoteToken(localEnv.server.secretKey, remToks.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := localEnv.store.CreateRemoteConnection(ctx, store.RemoteConnection{
		UserID:         localOwnerID,
		Name:           "Remote Bulk Server",
		ServerURL:      remoteSrv.URL,
		AccessTokenEnc: accEnc,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed 250-page subtree locally (1 root + 10 sections + 239 leaves).
	const totalPages = 250
	localRoot, err := localEnv.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: localWS.ID,
		Title:       "Large Book Root",
		CreatedBy:   localOwnerID,
	})
	if err != nil {
		t.Fatal(err)
	}
	sections := make([]string, 0, 10)
	allPages := make([]string, 0, totalPages)
	allPages = append(allPages, localRoot.ID)
	for i := 0; i < 10; i++ {
		sec, serr := localEnv.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  localWS.ID,
			ParentPageID: &localRoot.ID,
			Title:        fmt.Sprintf("Part %02d", i+1),
			CreatedBy:    localOwnerID,
		})
		if serr != nil {
			t.Fatal(serr)
		}
		sections = append(sections, sec.ID)
		allPages = append(allPages, sec.ID)
	}
	for i := 0; i < totalPages-11; i++ {
		parentID := sections[i%len(sections)]
		leaf, lerr := localEnv.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  localWS.ID,
			ParentPageID: &parentID,
			Title:        "Repeated Entry",
			CreatedBy:    localOwnerID,
		})
		if lerr != nil {
			t.Fatal(lerr)
		}
		allPages = append(allPages, leaf.ID)
	}

	// Seed 250 blocks + ingest one shared PNG referenced 10 times + 1 missing blob ref.
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 29, G: 78, B: 120, A: 255})
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	stored, err := localEnv.server.blobSvc.Store().Ingest(bytes.NewReader(pngBuf.Bytes()), "image/png", 0)
	if err != nil {
		t.Fatalf("Ingest PNG: %v", err)
	}

	if err := localEnv.store.WithTx(ctx, func(tx *sql.Tx) error {
		for idx, pid := range allPages {
			txt := fmt.Sprintf("Page text #%d", idx)
			if _, berr := localEnv.store.InsertBlockTx(ctx, tx, store.Block{
				ID:          ids.New(),
				WorkspaceID: localWS.ID,
				PageID:      pid,
				OrderKey:    "V",
				Type:        "paragraph",
				Props:       `{"spans":[{"text":"` + txt + `"}]}`,
				PlainText:   txt,
				Version:     1,
				CreatedBy:   localOwnerID,
				UpdatedBy:   localOwnerID,
				CreatedAt:   localEnv.now,
				UpdatedAt:   localEnv.now,
			}); berr != nil {
				return berr
			}
			if idx < 10 {
				pCopy := pid
				if _, ferr := localEnv.store.CreateFileRecordTx(ctx, tx, store.FileRecord{
					ID:          ids.New(),
					WorkspaceID: localWS.ID,
					PageID:      &pCopy,
					UploaderID:  localOwnerID,
					Name:        fmt.Sprintf("shared-%d.png", idx),
					MIME:        stored.MIME,
					SizeBytes:   stored.SizeBytes,
					SHA256:      stored.SHA256,
					StorageKey:  blob.StorageKey(stored.SHA256),
					Width:       stored.Width,
					Height:      stored.Height,
					Status:      "ready",
					CreatedAt:   localEnv.now,
				}); ferr != nil {
					return ferr
				}
			}
		}
		// Add one dangling missing blob reference that should emit a warning instead of 500.
		missSHA := strings.Repeat("a", 64)
		pCopy := localRoot.ID
		_, ferr := localEnv.store.CreateFileRecordTx(ctx, tx, store.FileRecord{
			ID:          ids.New(),
			WorkspaceID: localWS.ID,
			PageID:      &pCopy,
			UploaderID:  localOwnerID,
			Name:        "dangling.png",
			MIME:        "image/png",
			SizeBytes:   123,
			SHA256:      missSHA,
			StorageKey:  blob.StorageKey(missSHA),
			Status:      "ready",
			CreatedAt:   localEnv.now,
		})
		return ferr
	}); err != nil {
		t.Fatal(err)
	}

	resp := doTransferJSON(t, localEnv, "wails://", nil, localEnv.server.deps.StandaloneOwner.SessionID, map[string]any{
		"mode":                "copy",
		"include_subpages":    true,
		"source_workspace_id": localWS.ID,
		"source_page_id":      localRoot.ID,
		"target_conn_id":      rc.ID,
		"target_workspace_id": remWS.ID,
	})
	if resp.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created for 250-page cross-host copy, got %d (%s)", resp.Code, resp.Body.String())
	}

	var out transferResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.ImportedPages != totalPages {
		t.Fatalf("expected %d imported pages, got %+v", totalPages, out)
	}
	if out.ImportedFiles != 10 {
		t.Fatalf("expected 10 imported files (1 missing skipped), got %+v", out)
	}
	foundMissingWarn := false
	for _, w := range out.Warnings {
		if w.Code == "missing_blob_skipped" {
			foundMissingWarn = true
			break
		}
	}
	if !foundMissingWarn {
		t.Fatalf("expected missing_blob_skipped warning, got %+v", out.Warnings)
	}

	mu.Lock()
	cl := gotImportContentLength
	chunked := gotChunked
	mu.Unlock()
	if cl <= 0 || chunked {
		t.Fatalf("expected positive explicit Content-Length without chunked encoding, got ContentLength=%d chunked=%v", cl, chunked)
	}
}
