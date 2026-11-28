package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func materializeRoutePattern(pattern string) (string, string) {
	parts := strings.SplitN(strings.TrimSpace(pattern), " ", 2)
	if len(parts) != 2 {
		return http.MethodGet, "/"
	}
	method, path := parts[0], parts[1]
	path = strings.ReplaceAll(path, "{$}", "")
	replacer := strings.NewReplacer(
		"{ws}", "nonexistent-ws",
		"{pageID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1001",
		"{collectionSlug}", "tasks",
		"{slug}", "sample-slug",
		"{teamspaceID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1002",
		"{blockID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1003",
		"{collectionID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1004",
		"{viewID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1005",
		"{propertyID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1006",
		"{threadID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1007",
		"{commentID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1008",
		"{notificationID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1009",
		"{requestID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1010",
		"{linkID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1011",
		"{grantID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1012",
		"{workspaceID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1013",
		"{fileID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1014",
		"{exportID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1015",
		"{token}", "invalid-token-0000",
		"{membershipID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1016",
		"{version}", "1",
	)
	path = replacer.Replace(path)
	if path == "" {
		path = "/"
	}
	return method, path
}

func TestRouteMatrixNegativesAndAllHandlers(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	if len(env.server.routes) < 80 {
		t.Fatalf("expected >= 80 registered routes, got %d", len(env.server.routes))
	}

	// 1) Unauthenticated requests to every non-public route must fail closed (never 200/500).
	for _, rt := range env.server.routes {
		if rt.cap == CapPublic || rt.cap == CapShareLink {
			continue
		}
		method, path := materializeRoutePattern(rt.pattern)
		req := httptest.NewRequest(method, base+path, strings.NewReader("{}"))
		if strings.HasPrefix(path, "/api/") {
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)

		allowed := rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden || rec.Code == http.StatusSeeOther
		if !allowed {
			t.Errorf("unauthenticated %s (%s): got %d, want 401/403/303", rt.pattern, path, rec.Code)
		}
	}

	// 2) Authenticated mutating routes must reject missing/stale CSRF with 403.
	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "matrix-owner@acme.test", "Matrix Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "matrix-ws", "Matrix WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	for _, rt := range env.server.routes {
		if rt.cap == CapPublic || rt.cap == CapShareLink {
			continue
		}
		method, path := materializeRoutePattern(rt.pattern)
		if method != http.MethodPost && method != http.MethodPatch && method != http.MethodDelete {
			continue
		}
		path = strings.ReplaceAll(path, "nonexistent-ws", ws.Slug)
		req := httptest.NewRequest(method, base+path, strings.NewReader("{}"))
		req.Header.Set("Origin", base)
		if strings.HasPrefix(path, "/api/") {
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Content-Type", "application/json")
		} else {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.Header.Set("X-CSRF-Token", "stale-invalid-csrf-token")
		for _, c := range ownerCookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("stale CSRF %s (%s): got %d, want 403", rt.pattern, path, rec.Code)
		}
	}

	// 3) Oversized JSON payloads (>1 MiB) on JSON API mutating routes must return 413.
	oversized := bytes.Repeat([]byte("a"), (1<<20)+128)
	for _, path := range []string{
		"/api/v1/pages",
		"/api/v1/collections",
		"/api/v1/me/preferences",
		"/api/v1/workspaces",
	} {
		method := http.MethodPost
		if path == "/api/v1/me/preferences" {
			method = http.MethodPatch
		}
		req := httptest.NewRequest(method, base+path, bytes.NewReader(oversized))
		req.Header.Set("Origin", base)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", ownerCSRF)
		for _, c := range ownerCookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("oversized body %s %s: got %d, want 413", method, path, rec.Code)
		}
	}

	// 4) Explicitly execute all 7 previously-untested handlers (QA-06).
	// 4a. GET /w/{ws}/settings/account & GET /w/{ws}/settings/appearance
	if rec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/account", ownerCookies, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET settings/account: got %d", rec.Code)
	}
	if rec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/appearance", ownerCookies, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET settings/appearance: got %d", rec.Code)
	}

	// 4b. GET /w/{ws}/settings/teamspaces/{teamspaceID}
	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "eng", "Engineering", "accent", "", "editor")
	if err != nil {
		t.Fatalf("CreateTeamspace: %v", err)
	}
	if rec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/teamspaces/"+ts.ID, ownerCookies, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET settings/teamspaces/{id}: got %d", rec.Code)
	}

	// 4c. GET /api/v1/collections/{collectionID}/fragment & PATCH /api/v1/properties/{propertyID}
	coll, _, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Matrix DB",
		RowIDPrefix: "MX",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	if rec := doAuthedReq(env, http.MethodGet, base+"/api/v1/collections/"+coll.ID+"/fragment", ownerCookies, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET collections/{id}/fragment: got %d", rec.Code)
	}
	props, err := env.server.dbViewSvc.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil || len(props) == 0 {
		t.Fatalf("ListProperties: err=%v len=%d", err, len(props))
	}
	var nonTitleProp store.Property
	for _, p := range props {
		if p.Type != "title" {
			nonTitleProp = p
			break
		}
	}
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/properties/"+nonTitleProp.ID, ownerCookies, ownerCSRF, map[string]any{
		"name": "Renamed Property",
	}); rec.Code != http.StatusOK {
		t.Fatalf("PATCH properties/{id}: got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4d. PATCH /api/v1/notifications/{notificationID}
	nid := ids.New()
	if _, err := env.store.Writer().ExecContext(ctx, `
		INSERT INTO notification (id, workspace_id, user_id, type, actor_id, is_mention, payload, created_at)
		VALUES (?, ?, ?, 'mention', ?, 1, '{"snippet":"hi"}', ?);`,
		nid, ws.ID, owner.ID, owner.ID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("insert notification: %v", err)
	}
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/notifications/"+nid+"?workspace_id="+ws.ID, ownerCookies, ownerCSRF, map[string]any{
		"read": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("PATCH notifications/{id}: got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4e. DELETE /api/v1/share-links/{linkID}
	pgRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", ownerCookies, ownerCSRF, map[string]any{
		"workspace_id": ws.ID,
		"title":        "Shareable",
	})
	var created struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	_ = json.Unmarshal(pgRec.Body.Bytes(), &created)
	linkRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+created.Page.ID+"/share/links", ownerCookies, ownerCSRF, map[string]any{
		"role": "view",
	})
	if linkRec.Code != http.StatusCreated {
		t.Fatalf("create share link: got %d body=%s", linkRec.Code, linkRec.Body.String())
	}
	var linkResp struct {
		Link struct {
			ID string `json:"id"`
		} `json:"link"`
	}
	_ = json.Unmarshal(linkRec.Body.Bytes(), &linkResp)
	if delRec := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/share-links/"+linkResp.Link.ID, ownerCookies, ownerCSRF, nil); delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE share-links/{id}: got %d body=%s", delRec.Code, delRec.Body.String())
	}

	// 5) 415 Unsupported Media Type negative checks on JSON API routes.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/collections"},
		{http.MethodPatch, "/api/v1/me/preferences"},
		{http.MethodPost, "/api/v1/workspaces"},
		{http.MethodPatch, "/api/v1/pages/" + created.Page.ID},
	} {
		req := httptest.NewRequest(tc.method, base+tc.path, strings.NewReader("not-json"))
		req.Header.Set("Origin", base)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("X-CSRF-Token", ownerCSRF)
		for _, c := range ownerCookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("415 check %s %s: got %d, want 415 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 6) 429 Too Many Requests negative check on rate-limited auth endpoint.
	got429 := false
	for i := 0; i < 35; i++ {
		req := httptest.NewRequest(http.MethodPost, base+"/login", strings.NewReader("email=nobody@acme.test&password=WrongPassword123!&csrf_token="+ownerCSRF))
		req.RemoteAddr = "203.0.113.77:54321"
		req.Header.Set("Origin", base)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range ownerCookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			if rec.Header().Get("Retry-After") == "" {
				t.Errorf("429 response missing Retry-After header")
			}
			got429 = true
			break
		}
	}
	if !got429 {
		t.Errorf("expected POST /login burst from single IP to trigger 429 Too Many Requests")
	}
}
