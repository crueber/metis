package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/realtime"
)

func TestDesktopRemoteRealtimeBridgeAndProxy(t *testing.T) {
	ctx := context.Background()

	// 1. Live hosted Metis server B on loopback listener.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	remoteBase := "http://" + ln.Addr().String()
	remoteDir := t.TempDir()
	remoteCfg := config.DefaultConfig()
	remoteCfg.Mode = config.ModeServer
	remoteCfg.DataDir = remoteDir
	remoteCfg.DBURL = filepath.Join(remoteDir, "remote.db")
	remoteCfg.BaseURL = remoteBase
	remoteCfg.SecretKey = "0123456789abcdef0123456789abcdef"
	remoteCfg.Mailer = "console"
	remoteCfg.Dev = true

	remoteApp, err := app.NewServerApp(ctx, remoteCfg, app.Options{
		Build:       "remote-rt-test",
		Mailer:      mailer.NewNoopMailer(),
		NoScheduler: true,
	})
	if err != nil {
		_ = ln.Close()
		t.Fatalf("remote NewServerApp: %v", err)
	}
	defer remoteApp.Close(ctx)

	remoteSrv := httptest.NewUnstartedServer(remoteApp.Handler())
	remoteSrv.Listener = ln
	remoteSrv.Start()
	defer remoteSrv.Close()

	remoteUser, err := remoteApp.Store().CreateUser(ctx, "shared-owner@example.org", "", "Shared Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	remoteWSInit, err := remoteApp.Store().CreateWorkspace(ctx, "personal-rem", "Personal Remote", remoteUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	rawSessTok, sess, err := remoteApp.Auth().CreateSession(ctx, remoteUser, &remoteWSInit.ID, "test-browser", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	remCSRF, err := auth.GenerateCSRFToken([]byte(remoteCfg.SecretKey), sess.ID)
	if err != nil {
		t.Fatal(err)
	}

	doRemoteJSON := func(method, path string, body any) *http.Response {
		t.Helper()
		var rdr *strings.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = strings.NewReader(string(b))
		} else {
			rdr = strings.NewReader("")
		}
		req, rerr := http.NewRequestWithContext(ctx, method, remoteBase+path, rdr)
		if rerr != nil {
			t.Fatal(rerr)
		}
		req.Header.Set("Origin", remoteBase)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if method != http.MethodGet {
			req.Header.Set("X-CSRF-Token", remCSRF)
			req.Header.Set("Idempotency-Key", ids.New())
		}
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: rawSessTok})
		req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: remCSRF})
		resp, derr := http.DefaultClient.Do(req)
		if derr != nil {
			t.Fatal(derr)
		}
		return resp
	}

	// Create Shared workspace + Lipsum page + heading block on Remote Server B
	wsResp := doRemoteJSON(http.MethodPost, "/api/v1/workspaces", map[string]any{
		"name": "Shared",
		"kind": "shared",
	})
	var remoteWSOut struct {
		Workspace struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"workspace"`
	}
	_ = json.NewDecoder(wsResp.Body).Decode(&remoteWSOut)
	_ = wsResp.Body.Close()
	if wsResp.StatusCode != http.StatusCreated || remoteWSOut.Workspace.ID == "" {
		t.Fatalf("create remote shared workspace = %d", wsResp.StatusCode)
	}
	remoteWS := remoteWSOut.Workspace

	pgResp := doRemoteJSON(http.MethodPost, "/api/v1/pages", map[string]any{
		"workspace_id": remoteWS.ID,
		"title":        "Lipsum",
	})
	var pgOut struct {
		Page struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		} `json:"page"`
	}
	_ = json.NewDecoder(pgResp.Body).Decode(&pgOut)
	_ = pgResp.Body.Close()
	if pgResp.StatusCode != http.StatusCreated || pgOut.Page.ID == "" {
		t.Fatalf("create remote page = %d", pgResp.StatusCode)
	}
	remPageID := pgOut.Page.ID

	blockID := ids.New()
	insResp := doRemoteJSON(http.MethodPost, "/api/v1/pages/"+remPageID+"/ops", map[string]any{
		"base_version": pgOut.Page.Version,
		"atomic":       true,
		"client_id":    "rem-init",
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": blockID,
			"type":            "heading",
			"props":           map[string]any{"level": 1, "text": []map[string]any{{"t": "text", "v": "First Header"}}},
		}},
	})
	_ = insResp.Body.Close()
	if insResp.StatusCode != http.StatusOK {
		t.Fatalf("insert remote heading = %d", insResp.StatusCode)
	}

	// 2. Standalone zero-port desktop app + OAuth + realtime bridge.
	desktopDir := t.TempDir()
	desktopApp, err := newDesktopStandaloneApp(ctx, desktopDir, "desktop-rt-test", "sha")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer desktopApp.Close(ctx)

	var (
		evMu   sync.Mutex
		events []map[string]any
		invCh  = make(chan map[string]any, 16)
	)
	rtBridge := newDesktopRemoteRealtimeBridge(desktopApp, func(evName string, payload any) {
		if evName != "metis:remote-realtime" {
			return
		}
		m, ok := payload.(map[string]any)
		if !ok {
			return
		}
		evMu.Lock()
		events = append(events, m)
		evMu.Unlock()
		if fr, ok := m["frame"].(map[string]any); ok && fr["type"] == "inv" {
			invCh <- m
		}
	})
	defer rtBridge.Close()

	openedCh := make(chan string, 2)
	oauthCoord := newDesktopOAuthCoordinator(desktopApp, func(u string) error {
		openedCh <- u
		return nil
	})
	defer oauthCoord.Close()

	handler := newDesktopHandlerWithBridges(desktopApp, oauthCoord, rtBridge, nil, func(u string) error {
		openedCh <- u
		return nil
	}, nil, nil, nil)
	localCSRF := extractMetaCSRFToken(t, handler, desktopApp.DefaultHomePath())

	// Connect standalone desktop to Remote Server B via loopback OAuth flow
	startReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/remotes/oauth/start", strings.NewReader(`{"name":"Hosted Shared","server_url":"`+remoteBase+`"}`))
	startReq.Header.Set("Content-Type", "application/json")
	startReq.Header.Set("X-CSRF-Token", localCSRF)
	startRec := httptest.NewRecorder()
	handler.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("oauth/start = %d (%s)", startRec.Code, startRec.Body.String())
	}
	openedURL := <-openedCh
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	cbURL := approveRemoteOAuthConsent(t, ctx, noRedirect, openedURL, rawSessTok)
	cbResp, err := http.Get(cbURL) // #nosec G107 -- test loopback OAuth callback URL
	if err != nil {
		t.Fatal(err)
	}
	_ = cbResp.Body.Close()

	listReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/api/v1/remotes", nil)
	listRec := httptest.NewRecorder()
	handler.ServeHTTP(listRec, listReq)
	var listOut struct {
		Remotes []struct {
			ID string `json:"id"`
		} `json:"remotes"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listOut)
	if len(listOut.Remotes) == 0 || listOut.Remotes[0].ID == "" {
		t.Fatalf("expected connected remote, got %s", listRec.Body.String())
	}
	connID := listOut.Remotes[0].ID

	// 3. Verify proxied remote HTML injects standalone CSRF token, wails/runtime.js before islands/chrome.js, and keeps /static/ local.
	pageReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/r/"+connID+"/w/"+remoteWS.Slug+"/p/"+remPageID, nil)
	pageRec := httptest.NewRecorder()
	handler.ServeHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET proxied remote page = %d (%s)", pageRec.Code, pageRec.Body.String())
	}
	body := pageRec.Body.String()
	const metaPrefix = `<meta name="csrf-token" content="`
	idx := strings.Index(body, metaPrefix)
	if idx < 0 {
		t.Fatalf("proxied HTML missing csrf-token meta tag")
	}
	remPageCSRF := body[idx+len(metaPrefix):]
	remPageCSRF = remPageCSRF[:strings.IndexByte(remPageCSRF, '"')]
	if !desktopApp.VerifyStandaloneCSRFToken(remPageCSRF) {
		t.Fatalf("proxied HTML csrf-token %q failed VerifyStandaloneCSRFToken", remPageCSRF)
	}
	wailsIdx := strings.Index(body, `<script type="module" src="/wails/runtime.js" nonce="`)
	chromeIdx := strings.Index(body, `/static/islands/chrome.js`)
	if wailsIdx < 0 || chromeIdx < 0 || wailsIdx > chromeIdx {
		t.Fatalf("expected /wails/runtime.js before islands/chrome.js in proxied desktop HTML")
	}
	if strings.Contains(body, "/r/"+connID+"/static/") {
		t.Fatalf("proxied HTML must NOT rewrite /static/ paths")
	}

	// 4. Reject /_desktop/realtime/sub without valid CSRF.
	badSubReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/realtime/sub", strings.NewReader(`{"conn_id":"`+connID+`","workspace_id":"`+remoteWS.ID+`","topics":["page:`+remPageID+`"]}`))
	badSubReq.Header.Set("Content-Type", "application/json")
	badSubRec := httptest.NewRecorder()
	handler.ServeHTTP(badSubRec, badSubReq)
	if badSubRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing CSRF on /_desktop/realtime/sub, got %d", badSubRec.Code)
	}

	// 5. Subscribe desktop bridge to remote page topic.
	subPayload, _ := json.Marshal(map[string]any{
		"conn_id":      connID,
		"workspace_id": remoteWS.ID,
		"topics":       []string{"page:" + remPageID},
		"since":        0,
	})
	subReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/realtime/sub", strings.NewReader(string(subPayload)))
	subReq.Header.Set("Content-Type", "application/json")
	subReq.Header.Set("X-CSRF-Token", remPageCSRF)
	subRec := httptest.NewRecorder()
	handler.ServeHTTP(subRec, subReq)
	if subRec.Code != http.StatusOK {
		t.Fatalf("POST /_desktop/realtime/sub = %d (%s)", subRec.Code, subRec.Body.String())
	}

	deadline := time.Now().Add(4 * time.Second)
	subscribed := false
	for time.Now().Before(deadline) {
		evMu.Lock()
		for _, ev := range events {
			if fr, ok := ev["frame"].(map[string]any); ok && fr["type"] == "subscribed" {
				subscribed = true
				break
			}
		}
		evMu.Unlock()
		if subscribed {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !subscribed {
		t.Fatal("desktop bridge never received remote subscribed frame")
	}

	// 6. Edit the first heading directly on Hosted Server B and verify desktop receives metis:remote-realtime inv.
	leaseResp := doRemoteJSON(http.MethodPost, "/api/v1/pages/"+remPageID+"/leases", map[string]any{"block_id": blockID, "field": "text", "conn_id": "browser-tab"})
	var leaseOut struct {
		Lease struct {
			ID string `json:"id"`
		} `json:"lease"`
	}
	_ = json.NewDecoder(leaseResp.Body).Decode(&leaseOut)
	_ = leaseResp.Body.Close()

	updResp := doRemoteJSON(http.MethodPost, "/api/v1/pages/"+remPageID+"/ops", map[string]any{
		"base_version": pgOut.Page.Version + 1,
		"atomic":       true,
		"client_id":    "browser-tab",
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_text",
			"block_id":      blockID,
			"block_version": 1,
			"lease_id":      leaseOut.Lease.ID,
			"text":          []map[string]any{{"t": "text", "v": "Renamed First Header"}},
		}},
	})
	_ = updResp.Body.Close()
	if updResp.StatusCode != http.StatusOK {
		t.Fatalf("remote /ops status = %d", updResp.StatusCode)
	}

	select {
	case ev := <-invCh:
		if ev["conn_id"] != connID {
			t.Fatalf("expected conn_id %q, got %v", connID, ev["conn_id"])
		}
		fr := ev["frame"].(map[string]any)
		if fr["topic"] != "page:"+remPageID {
			t.Fatalf("unexpected inv topic %v", fr["topic"])
		}
		if ver, _ := fr["version"].(float64); int64(ver) <= pgOut.Page.Version+1 {
			t.Fatalf("expected incremented page version in inv frame, got %v", fr["version"])
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for desktop metis:remote-realtime inv frame")
	}

	// 7. Send presence via /_desktop/realtime/send and edit from desktop proxy back to remote.
	sendReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/realtime/send", strings.NewReader(`{"conn_id":"`+connID+`","frame":{"type":"presence","topic":"page:`+remPageID+`"}}`))
	sendReq.Header.Set("Content-Type", "application/json")
	sendReq.Header.Set("X-CSRF-Token", remPageCSRF)
	sendRec := httptest.NewRecorder()
	handler.ServeHTTP(sendRec, sendReq)
	if sendRec.Code != http.StatusOK {
		t.Fatalf("POST /_desktop/realtime/send = %d", sendRec.Code)
	}

	proxyOpsBody, _ := json.Marshal(map[string]any{
		"base_version": pgOut.Page.Version + 2,
		"atomic":       true,
		"client_id":    "desktop-tab",
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_text",
			"block_id":      blockID,
			"block_version": 2,
			"lease_id":      leaseOut.Lease.ID,
			"text":          []map[string]any{{"t": "text", "v": "Edited From Desktop"}},
		}},
	})
	proxyOpsReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/r/"+connID+"/api/v1/pages/"+remPageID+"/ops", strings.NewReader(string(proxyOpsBody)))
	proxyOpsReq.Header.Set("Content-Type", "application/json")
	proxyOpsReq.Header.Set("X-CSRF-Token", remPageCSRF)
	proxyOpsReq.Header.Set("Idempotency-Key", ids.New())
	proxyOpsRec := httptest.NewRecorder()
	handler.ServeHTTP(proxyOpsRec, proxyOpsReq)
	if proxyOpsRec.Code != http.StatusOK {
		t.Fatalf("desktop proxied /ops failed: %d (%s)", proxyOpsRec.Code, proxyOpsRec.Body.String())
	}

	snapResp := doRemoteJSON(http.MethodGet, "/api/v1/pages/"+remPageID+"/snapshot?since=0", nil)
	var snapBuf strings.Builder
	buf := make([]byte, 4096)
	for {
		n, rerr := snapResp.Body.Read(buf)
		if n > 0 {
			snapBuf.Write(buf[:n])
		}
		if rerr != nil {
			break
		}
	}
	_ = snapResp.Body.Close()
	if !strings.Contains(snapBuf.String(), "Edited From Desktop") {
		t.Fatalf("remote snapshot not updated from desktop proxy: %s", snapBuf.String())
	}

	// 8. Full local<->hosted federation parity checks: comments, notifications with workspace_id, form POST body buffering, and /r/ file download allowlist.
	collaborator, err := remoteApp.Store().CreateUser(ctx, "collab@example.org", "", "Collaborator", false)
	if err != nil {
		t.Fatal(err)
	}
	if addMemResp := doRemoteJSON(http.MethodPost, "/api/v1/workspaces/"+remoteWS.ID+"/members", map[string]any{"user_id": collaborator.ID, "role": "member"}); addMemResp.StatusCode != http.StatusCreated && addMemResp.StatusCode != http.StatusOK {
		_ = addMemResp.Body.Close()
		t.Fatalf("add workspace member = %d", addMemResp.StatusCode)
	} else {
		_ = addMemResp.Body.Close()
	}
	collabSessTok, collabSess, err := remoteApp.Auth().CreateSession(ctx, collaborator, &remoteWS.ID, "collab-browser", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	collabCSRF, err := auth.GenerateCSRFToken([]byte(remoteCfg.SecretKey), collabSess.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Resubscribe desktop bridge to BOTH page and remote inbox topics.
	subBothPayload, _ := json.Marshal(map[string]any{
		"conn_id":      connID,
		"workspace_id": remoteWS.ID,
		"topics":       []string{"page:" + remPageID, "inbox:" + remoteUser.ID},
		"since":        0,
	})
	subBothReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/realtime/sub", strings.NewReader(string(subBothPayload)))
	subBothReq.Header.Set("Content-Type", "application/json")
	subBothReq.Header.Set("X-CSRF-Token", remPageCSRF)
	subBothRec := httptest.NewRecorder()
	handler.ServeHTTP(subBothRec, subBothReq)
	if subBothRec.Code != http.StatusOK {
		t.Fatalf("resubscribe page+inbox = %d", subBothRec.Code)
	}
	subAckDeadline := time.Now().Add(5 * time.Second)
	foundInboxSub := false
	for time.Now().Before(subAckDeadline) {
		evMu.Lock()
		for _, ev := range events {
			fr, _ := ev["frame"].(map[string]any)
			if fr != nil && fr["type"] == "subscribed" {
				if ts, ok := fr["topics"].([]any); ok {
					for _, tp := range ts {
						if tp == "inbox:"+remoteUser.ID {
							foundInboxSub = true
						}
					}
				}
			}
		}
		evMu.Unlock()
		if foundInboxSub {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !foundInboxSub {
		t.Fatalf("timed out waiting for inbox subscription ack")
	}

	// Collaborator comments on Hosted Shared page -> desktop receives page comments inv & inbox inv, and desktop can read + mark read via /r/{connID}/api/v1/notifications?workspace_id=...
	collabThreadReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, remoteBase+"/api/v1/pages/"+remPageID+"/threads", strings.NewReader(`{"text":"Hosted collaborator comment"}`))
	collabThreadReq.Header.Set("Origin", remoteBase)
	collabThreadReq.Header.Set("Content-Type", "application/json")
	collabThreadReq.Header.Set("Accept", "application/json")
	collabThreadReq.Header.Set("X-CSRF-Token", collabCSRF)
	collabThreadReq.AddCookie(&http.Cookie{Name: auth.DevSessionCookieName, Value: collabSessTok})
	collabThreadReq.AddCookie(&http.Cookie{Name: auth.DevCSRFCookieName, Value: collabCSRF})
	collabThreadResp, err := http.DefaultClient.Do(collabThreadReq)
	if err != nil {
		t.Fatal(err)
	}
	var collabThreadOut struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	var errBodyBuf [2048]byte
	ebn, _ := collabThreadResp.Body.Read(errBodyBuf[:])
	_ = json.Unmarshal(errBodyBuf[:ebn], &collabThreadOut)
	_ = collabThreadResp.Body.Close()
	if collabThreadResp.StatusCode != http.StatusCreated {
		t.Fatalf("collaborator thread status = %d body=%s", collabThreadResp.StatusCode, string(errBodyBuf[:ebn]))
	}

	inboxDeadline := time.Now().Add(4 * time.Second)
	var sawCommentsInv, sawInboxInv bool
	for time.Now().Before(inboxDeadline) {
		evMu.Lock()
		for _, ev := range events {
			fr, _ := ev["frame"].(map[string]any)
			if fr == nil || fr["type"] != "inv" {
				continue
			}
			if fr["topic"] == "page:"+remPageID {
				sawCommentsInv = true
			}
			if fr["topic"] == "inbox:"+remoteUser.ID {
				sawInboxInv = true
			}
		}
		evMu.Unlock()
		if sawCommentsInv && sawInboxInv {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sawCommentsInv || !sawInboxInv {
		t.Fatalf("expected desktop to receive both page (%t) and inbox (%t) inv frames", sawCommentsInv, sawInboxInv)
	}

	// Desktop posts reply to thread via /r/{connID} proxy and verifies open_comment_count=2
	deskReplyReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/r/"+connID+"/api/v1/threads/"+collabThreadOut.Thread.ID+"/comments", strings.NewReader(`{"text":"Desktop reply"}`))
	deskReplyReq.Header.Set("Content-Type", "application/json")
	deskReplyReq.Header.Set("X-CSRF-Token", remPageCSRF)
	deskReplyRec := httptest.NewRecorder()
	handler.ServeHTTP(deskReplyRec, deskReplyReq)
	if deskReplyRec.Code != http.StatusCreated {
		t.Fatalf("desktop proxied comment reply = %d (%s)", deskReplyRec.Code, deskReplyRec.Body.String())
	}

	threadsReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/r/"+connID+"/api/v1/pages/"+remPageID+"/threads", nil)
	threadsRec := httptest.NewRecorder()
	handler.ServeHTTP(threadsRec, threadsReq)
	if threadsRec.Code != http.StatusOK || !strings.Contains(threadsRec.Body.String(), `"open_comment_count":2`) {
		t.Fatalf("expected open_comment_count=2 via desktop proxy, got %d (%s)", threadsRec.Code, threadsRec.Body.String())
	}

	// Fetch remote notifications with workspace_id and mark read
	notifsReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/r/"+connID+"/api/v1/notifications?workspace_id="+remoteWS.ID, nil)
	notifsRec := httptest.NewRecorder()
	handler.ServeHTTP(notifsRec, notifsReq)
	if notifsRec.Code != http.StatusOK || !strings.Contains(notifsRec.Body.String(), "Hosted collaborator comment") {
		t.Fatalf("remote notifications via desktop proxy missing comment: %d (%s)", notifsRec.Code, notifsRec.Body.String())
	}
	var notifsOut struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	_ = json.Unmarshal(notifsRec.Body.Bytes(), &notifsOut)
	if len(notifsOut.Items) == 0 {
		t.Fatal("expected at least 1 notification item")
	}
	markReadReq := httptest.NewRequest(http.MethodPatch, "wails://wails.localhost/r/"+connID+"/api/v1/notifications/"+notifsOut.Items[0].ID+"?workspace_id="+remoteWS.ID, strings.NewReader(`{"read":true}`))
	markReadReq.Header.Set("Content-Type", "application/json")
	markReadReq.Header.Set("X-CSRF-Token", remPageCSRF)
	markReadRec := httptest.NewRecorder()
	handler.ServeHTTP(markReadRec, markReadReq)
	if markReadRec.Code != http.StatusOK {
		t.Fatalf("remote mark notification read = %d (%s)", markReadRec.Code, markReadRec.Body.String())
	}

	// Verify desktop download allowlist supports /r/{connID}/f/ & exports and rejects traversal
	if _, ok := parseAllowedDesktopDownloadPath("/r/" + connID + "/f/file123"); !ok {
		t.Fatal("expected /r/{connID}/f/ download path to be allowed")
	}
	if _, ok := parseAllowedDesktopDownloadPath("/r/" + connID + "/api/v1/exports/exp123"); !ok {
		t.Fatal("expected /r/{connID}/api/v1/exports/ download path to be allowed")
	}
	if _, ok := parseAllowedDesktopDownloadPath("/r/" + connID + "/../secret"); ok {
		t.Fatal("expected traversal path to be rejected")
	}

	// Verify proxied HTML form POST preserves request body after CSRF validation (e.g. pin page)
	pinReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/r/"+connID+"/w/"+remoteWS.Slug+"/home/pin", strings.NewReader("page_id="+remPageID+"&action=pin&csrf_token="+remPageCSRF))
	pinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	pinReq.Header.Set("X-CSRF-Token", remPageCSRF)
	pinRec := httptest.NewRecorder()
	handler.ServeHTTP(pinRec, pinReq)
	if pinRec.Code != http.StatusOK && pinRec.Code != http.StatusSeeOther {
		t.Fatalf("proxied form POST pin failed: %d (%s)", pinRec.Code, pinRec.Body.String())
	}

	// 9. Navigating to local home stops the active remote upstream WS loop.
	localNavReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost"+desktopApp.DefaultHomePath(), nil)
	localNavRec := httptest.NewRecorder()
	handler.ServeHTTP(localNavRec, localNavReq)
	if localNavRec.Code != http.StatusOK {
		t.Fatalf("local home navigation = %d", localNavRec.Code)
	}
	rtBridge.mu.Lock()
	activeConn := rtBridge.connID
	rtBridge.mu.Unlock()
	if activeConn != "" {
		t.Fatalf("expected active remote WS bridge cleared on local navigation, got %q", activeConn)
	}
}

func TestDesktopRemoteRealtimeBridgeReconnectReplayAndEpochResync(t *testing.T) {
	oldBackoff := remoteRealtimeBackoff
	remoteRealtimeBackoff = []time.Duration{20 * time.Millisecond}
	defer func() { remoteRealtimeBackoff = oldBackoff }()

	newHubSrv := func() (*realtime.Hub, *httptest.Server) {
		hub := realtime.NewHub(realtime.HubOptions{
			Tickets:           realtime.NewTicketManager([]byte("0123456789abcdef0123456789abcdef"), nil),
			AuthorizeTopic:    func(context.Context, string, string, string) bool { return true },
			HeartbeatInterval: 2 * time.Second,
			SubTimeout:        2 * time.Second,
		})
		ts := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
		return hub, ts
	}

	hub1, ts1 := newHubSrv()
	defer hub1.Close()
	defer ts1.Close()

	hub2, ts2 := newHubSrv()
	defer hub2.Close()
	defer ts2.Close()

	var targetHub atomic.Int32
	emittedCh := make(chan map[string]any, 64)

	dialFn := func(ctx context.Context, connID, workspaceID string, since int64) (*websocket.Conn, error) {
		hub, ts := hub1, ts1
		if targetHub.Load() == 1 {
			hub, ts = hub2, ts2
		}
		tok, _, err := hub.Tickets().MintTicket("s-bridge", "u1", workspaceID, ts.URL)
		if err != nil {
			return nil, err
		}
		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/v1/ws?ticket=" + tok
		conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			Subprotocols: []string{realtime.Subprotocol},
			HTTPHeader:   http.Header{"Origin": []string{ts.URL}},
		})
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return conn, err
	}

	bridge := &desktopRemoteRealtimeBridge{
		dialFn: dialFn,
		emit: func(event string, payload any) {
			if event != "metis:remote-realtime" {
				return
			}
			if m, ok := payload.(map[string]any); ok {
				if f, ok := m["frame"].(map[string]any); ok {
					emittedCh <- f
				}
			}
		},
	}
	defer bridge.Close()

	waitFrame := func(pred func(map[string]any) bool, desc string) map[string]any {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for {
			select {
			case f := <-emittedCh:
				if pred(f) {
					return f
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s", desc)
			}
		}
	}

	bridge.Subscribe("conn-r", "ws1", []string{"tree:ws1", "page:p1"}, 0, "")
	waitFrame(func(f map[string]any) bool { return f["type"] == "subscribed" }, "initial subscribed frame")

	// 1. Deliver inv v1 while connected -> bridge records since=1, epoch=hub1.Epoch().
	hub1.PublishInv("ws1", "tree:ws1", 1, []string{"tree"}, "")
	waitFrame(func(f map[string]any) bool {
		return f["type"] == "inv" && int(f["version"].(float64)) == 1
	}, "initial inv v1")

	// 2. Drop active WS, emit v2 and v3 on hub1 while disconnected -> reconnect must NOT clobber since with hello.Seq=3!
	bridge.mu.Lock()
	curWS := bridge.ws
	bridge.mu.Unlock()
	if curWS == nil {
		t.Fatal("expected connected WS before drop")
	}
	_ = curWS.Close(websocket.StatusGoingAway, "simulate blip")

	hub1.PublishInv("ws1", "tree:ws1", 2, []string{"tree"}, "")
	hub1.PublishInv("ws1", "page:p1", 3, []string{"comments"}, "")

	waitFrame(func(f map[string]any) bool {
		return f["type"] == "inv" && int(f["version"].(float64)) == 2
	}, "replayed inv v2 after reconnect")
	waitFrame(func(f map[string]any) bool {
		return f["type"] == "inv" && int(f["version"].(float64)) == 3
	}, "replayed inv v3 after reconnect")

	// 3. Switch dialer to hub2 (new epoch) -> bridge must send pre-hello hub1 epoch so hub2 triggers resync(epoch_changed).
	hub2.PublishInv("ws1", "tree:ws1", 1, []string{"tree"}, "")
	targetHub.Store(1)
	bridge.mu.Lock()
	curWS = bridge.ws
	bridge.mu.Unlock()
	if curWS != nil {
		_ = curWS.Close(websocket.StatusGoingAway, "simulate server restart")
	}
	waitFrame(func(f map[string]any) bool {
		return f["type"] == "resync" && f["reason"] == "epoch_changed"
	}, "resync(epoch_changed) after hub epoch rotation")
}
