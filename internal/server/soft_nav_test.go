package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/store"
)

func headerContainsToken(vals []string, want string) bool {
	for _, v := range vals {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), want) {
				return true
			}
		}
	}
	return false
}

func TestSoftNavigationPartialEndpointsAndETag(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"

	_, cookies, csrf := loginTestUser(t, env, "softnav@example.com", "Soft Nav", "strong-softnav-pass-123")
	recWS := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces", cookies, csrf, map[string]any{
		"name": "SoftNav Space",
		"slug": "softnav-space",
	})
	if recWS.Code != http.StatusCreated {
		t.Fatalf("create workspace: %d (%s)", recWS.Code, recWS.Body.String())
	}
	var wsResp struct {
		Workspace struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"workspace"`
	}
	_ = json.Unmarshal(recWS.Body.Bytes(), &wsResp)
	ws := wsResp.Workspace

	recPage := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", cookies, csrf, map[string]any{
		"workspace_id": ws.ID,
		"title":        "Partial Target",
	})
	if recPage.Code != http.StatusCreated {
		t.Fatalf("create page: %d (%s)", recPage.Code, recPage.Body.String())
	}
	var pgResp struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	_ = json.Unmarshal(recPage.Body.Bytes(), &pgResp)
	pageID := pgResp.Page.ID
	if pageID == "" {
		t.Fatal("missing page id")
	}

	// Create a collection and row to verify row_detail partial rendering as well.
	recColl := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", cookies, csrf, map[string]any{
		"workspace_id": ws.ID,
		"title":        "Tasks DB",
		"kind":         "collection",
		"template":     "tasks",
	})
	if recColl.Code != http.StatusCreated {
		t.Fatalf("create collection: %d (%s)", recColl.Code, recColl.Body.String())
	}
	var collResp struct {
		Collection struct {
			ID string `json:"id"`
		} `json:"collection"`
	}
	_ = json.Unmarshal(recColl.Body.Bytes(), &collResp)
	recRow := doAuthedJSON(env, http.MethodPost, base+"/api/v1/collections/"+collResp.Collection.ID+"/rows", cookies, csrf, map[string]any{
		"title": "Row One",
	})
	if recRow.Code != http.StatusCreated {
		t.Fatalf("create row: %d (%s)", recRow.Code, recRow.Body.String())
	}
	var rowResp struct {
		Row struct {
			PageID string `json:"page_id"`
		} `json:"row"`
	}
	_ = json.Unmarshal(recRow.Body.Bytes(), &rowResp)
	rowPageID := rowResp.Row.PageID
	if rowPageID == "" {
		t.Fatal("missing row page_id")
	}

	doGet := func(path string, partial bool, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, base+path, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if partial {
			req.Header.Set("X-Metis-Partial", "1")
		}
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		return env.serve(req)
	}

	for _, path := range []string{
		"/w/" + ws.Slug + "/home",
		"/w/" + ws.Slug + "/inbox",
		"/w/" + ws.Slug + "/trash",
		"/w/" + ws.Slug + "/p/" + pageID,
		"/w/" + ws.Slug + "/p/" + rowPageID,
	} {
		fullRec := doGet(path, false, "")
		if fullRec.Code != http.StatusOK {
			t.Fatalf("full GET %s: got %d (%s)", path, fullRec.Code, fullRec.Body.String())
		}
		if !headerContainsToken(fullRec.Header().Values("Vary"), "X-Metis-Partial") {
			t.Errorf("full GET %s missing Vary: X-Metis-Partial", path)
		}
		fullBody := fullRec.Body.String()
		if !strings.Contains(fullBody, `id="sidebar"`) || !strings.Contains(fullBody, `data-tree-src="/static/blocks/sidebar/tree.js?v=`) {
			t.Errorf("full GET %s missing sidebar or hashed data-tree-src", path)
		}

		partRec := doGet(path, true, "")
		if partRec.Code != http.StatusOK {
			t.Fatalf("partial GET %s: got %d (%s)", path, partRec.Code, partRec.Body.String())
		}
		if !headerContainsToken(partRec.Header().Values("Vary"), "X-Metis-Partial") {
			t.Errorf("partial GET %s missing Vary: X-Metis-Partial", path)
		}
		partBody := partRec.Body.String()
		for _, want := range []string{`<meta name="metis-partial" content="1">`, `<meta name="metis-islands"`, `<header class="topbar">`, `id="main-content"`, `id="page-bootstrap"`} {
			if !strings.Contains(partBody, want) {
				t.Errorf("partial GET %s missing %q", path, want)
			}
		}
		for _, avoid := range []string{`id="sidebar"`, `id="quickfind-modal"`, `id="move-page-modal"`, `<script type="module"`} {
			if strings.Contains(partBody, avoid) {
				t.Errorf("partial GET %s unexpectedly contained %q", path, avoid)
			}
		}
	}

	// Verify partial and full ETags never collide on /p/{id}.
	pagePath := "/w/" + ws.Slug + "/p/" + pageID
	fullRec := doGet(pagePath, false, "")
	partRec := doGet(pagePath, true, "")
	fullETag := fullRec.Header().Get("ETag")
	partETag := partRec.Header().Get("ETag")
	if fullETag == "" || partETag == "" {
		t.Fatalf("expected non-empty ETags: full=%q partial=%q", fullETag, partETag)
	}
	if fullETag == partETag {
		t.Fatalf("expected distinct ETags for full vs partial response, both=%q", fullETag)
	}
	if cross1 := doGet(pagePath, true, fullETag); cross1.Code != http.StatusOK {
		t.Fatalf("partial GET with full ETag should return 200, got %d", cross1.Code)
	}
	if cross2 := doGet(pagePath, false, partETag); cross2.Code != http.StatusOK {
		t.Fatalf("full GET with partial ETag should return 200, got %d", cross2.Code)
	}
	if matchPart := doGet(pagePath, true, partETag); matchPart.Code != http.StatusNotModified {
		t.Fatalf("partial GET with matching partial ETag expected 304, got %d", matchPart.Code)
	}
}

func TestFederatedSoftNavigationPartialProxy(t *testing.T) {
	t.Parallel()

	// Remote hosted server
	remoteEnv := newTestEnv(t, true, false)
	remoteEnv.server.deps.Config.BaseURL = "http://127.0.0.1"
	remoteSrv := httptest.NewServer(remoteEnv.server.Handler())
	t.Cleanup(remoteSrv.Close)
	remoteEnv.server.deps.Config.BaseURL = remoteSrv.URL

	idpRemote := newMockPassageDynamic(t)
	idpRemote.sub, idpRemote.email, idpRemote.name, idpRemote.groups = "sub-soft-rem", "alice@remote.org", "Remote Alice", []string{"metis_user"}
	idpRemote.configureEnv(t, remoteEnv, remoteSrv.URL)

	aliceRec := oidcRoundTrip(t, remoteEnv, idpRemote, remoteSrv.URL, "/")
	aliceCookies, remCSRF := sessionCookiesWithCSRF(t, remoteEnv, aliceRec)

	reqCreateWS := httptest.NewRequest(http.MethodPost, remoteSrv.URL+"/api/v1/workspaces", strings.NewReader(`{"name":"Remote SoftNav"}`))
	addCookies(reqCreateWS, aliceCookies)
	reqCreateWS.Header.Set("Content-Type", "application/json")
	reqCreateWS.Header.Set("X-CSRF-Token", remCSRF)
	recWS := remoteEnv.serve(reqCreateWS)
	if recWS.Code != http.StatusCreated {
		t.Fatalf("create remote ws: %d (%s)", recWS.Code, recWS.Body.String())
	}
	var wsResp struct {
		Workspace struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"workspace"`
	}
	_ = json.Unmarshal(recWS.Body.Bytes(), &wsResp)

	reqCreatePg := httptest.NewRequest(http.MethodPost, remoteSrv.URL+"/api/v1/pages", strings.NewReader(`{"workspace_id":"`+wsResp.Workspace.ID+`","title":"Remote Doc"}`))
	addCookies(reqCreatePg, aliceCookies)
	reqCreatePg.Header.Set("Content-Type", "application/json")
	reqCreatePg.Header.Set("X-CSRF-Token", remCSRF)
	recPg := remoteEnv.serve(reqCreatePg)
	if recPg.Code != http.StatusCreated {
		t.Fatalf("create remote page: %d (%s)", recPg.Code, recPg.Body.String())
	}
	var pgResp struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	_ = json.Unmarshal(recPg.Body.Bytes(), &pgResp)

	tokPair := issueOAuthTokensForUser(t, remoteEnv, remoteSrv.URL, aliceCookies[0], "http://127.0.0.1/cb")

	// Local server proxying to remote
	localEnv := newTestEnv(t, true, false)
	localEnv.server.deps.Config.FederationAllowPrivateNetwork = true
	localBase := "http://local.example.test"
	localEnv.server.deps.Config.BaseURL = localBase
	ownerCookies, ownerCSRF := createSessionAndCSRF(t, localEnv, localBase, "owner-soft@example.org", "Owner Soft", []string{"metis_user"})

	payload, _ := json.Marshal(map[string]any{
		"name":          "Remote Hub",
		"server_url":    remoteSrv.URL,
		"access_token":  tokPair.AccessToken,
		"refresh_token": tokPair.RefreshToken,
		"client_id":     tokPair.ClientID,
		"expires_in":    3600,
	})
	reqConn := httptest.NewRequest(http.MethodPost, localBase+"/api/v1/remotes", strings.NewReader(string(payload)))
	addCookies(reqConn, ownerCookies)
	reqConn.Header.Set("Content-Type", "application/json")
	reqConn.Header.Set("X-CSRF-Token", ownerCSRF)
	recConn := localEnv.serve(reqConn)
	if recConn.Code != http.StatusCreated {
		t.Fatalf("connect remote: %d (%s)", recConn.Code, recConn.Body.String())
	}
	var connResp struct {
		Remote struct {
			ID string `json:"id"`
		} `json:"remote"`
	}
	_ = json.Unmarshal(recConn.Body.Bytes(), &connResp)
	connID := connResp.Remote.ID

	proxyURL := localBase + "/r/" + connID + "/w/" + wsResp.Workspace.Slug + "/p/" + pgResp.Page.ID
	reqPartial := httptest.NewRequest(http.MethodGet, proxyURL, nil)
	addCookies(reqPartial, ownerCookies)
	reqPartial.Header.Set("X-Metis-Partial", "1")
	recPartial := localEnv.serve(reqPartial)
	if recPartial.Code != http.StatusOK {
		t.Fatalf("federated partial GET: %d (%s)", recPartial.Code, recPartial.Body.String())
	}
	body := recPartial.Body.String()
	for _, want := range []string{
		`<meta name="metis-partial" content="1">`,
		`<meta name="metis-islands" content="`,
		`editor=/static/islands/editor.js?v=`,
		`<link rel="stylesheet" href="/static/cover.css?v=`,
		`<header class="topbar">`,
		`<main class="workspace-body" id="main-content">`,
		`<script type="application/json" id="page-bootstrap">`,
		`href="/r/` + connID + `/w/` + wsResp.Workspace.Slug + `/home"`,
		"Remote Doc",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("federated partial response missing %q", want)
		}
	}
	if strings.Contains(body, `id="sidebar"`) || strings.Contains(body, `id="quickfind-modal"`) {
		t.Errorf("federated partial response unexpectedly included full-shell sidebar/quickfind")
	}
}

func TestWindowedSoftNavRestoresActiveAncestorChain(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, cookies, _ := loginTestUser(t, env, "softnav-win@example.com", "SoftNav Window", "strong-softnav-pass-123")
	ws, err := env.store.CreateWorkspace(ctx, "softnav-win-ws", "SoftNav Window WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// Exceed DefaultSidebarInlineLimit (200) inside a collapsed branch so sidebarTruncated is true.
	collapsedRoot, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Collapsed Root",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	collapsedChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &collapsedRoot.ID,
		Title:        "Collapsed Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 205; i++ {
		if _, err := env.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  ws.ID,
			ParentPageID: &collapsedChild.ID,
			Title:        fmt.Sprintf("Collapsed Leaf %03d", i),
			CreatedBy:    owner.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Create a deep active chain: DeepRoot -> DeepChild -> DeepTarget (plus >100 siblings under DeepParent).
	deepRoot, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Deep Active Root",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	deepChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &deepRoot.ID,
		Title:        "Deep Active Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	var deepTarget store.Page
	for i := 1; i <= 115; i++ {
		pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  ws.ID,
			ParentPageID: &deepChild.ID,
			Title:        fmt.Sprintf("Target Sibling %03d", i),
			CreatedBy:    owner.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if i == 115 {
			deepTarget = pg
		}
	}

	doPartialGet := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, base+path, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		req.Header.Set("X-Metis-Partial", "1")
		return env.serve(req)
	}

	// Home partial has no active page -> no soft-nav-ancestors template.
	homeRec := doPartialGet("/w/" + ws.Slug + "/home")
	if homeRec.Code != http.StatusOK {
		t.Fatalf("partial home: %d", homeRec.Code)
	}
	if strings.Contains(homeRec.Body.String(), `id="soft-nav-ancestors"`) {
		t.Fatalf("did not expect soft-nav-ancestors on home partial")
	}

	// Partial GET for deepTarget outside initial window includes soft-nav-ancestors with active branch only.
	targetRec := doPartialGet("/w/" + ws.Slug + "/p/" + deepTarget.ID)
	if targetRec.Code != http.StatusOK {
		t.Fatalf("partial deepTarget: %d (%s)", targetRec.Code, targetRec.Body.String())
	}
	body := targetRec.Body.String()
	for _, want := range []string{
		`<template id="soft-nav-ancestors" data-windowed="1" data-active-page="` + deepTarget.ID + `" hidden>`,
		`data-row-page-id="` + deepRoot.ID + `"`,
		`data-row-page-id="` + deepChild.ID + `"`,
		`data-row-page-id="` + deepTarget.ID + `"`,
		`id="nav-branch-` + deepRoot.ID + `"`,
		`id="nav-branch-` + deepChild.ID + `"`,
		"Target Sibling 115",
		`aria-current="page"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("windowed partial missing %q", want)
		}
	}
	for _, avoid := range []string{
		`id="sidebar"`,
		`data-row-page-id="` + collapsedRoot.ID + `"`,
		"Collapsed Leaf 000",
	} {
		if strings.Contains(body, avoid) {
			t.Errorf("windowed partial unexpectedly contained %q", avoid)
		}
	}
}
