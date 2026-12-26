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

	"git.packden.us/crueber/metis/internal/blob"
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
		"{subPageID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1019",
		"{collectionSlug}", "tasks",
		"{slug}", "sample-slug",
		"{blockID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1003",
		"{collectionID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1004",
		"{viewID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1005",
		"{propertyID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1006",
		"{templateID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1017",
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
		"{connID}", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1018",
		"{deviceSeq}", "1",
		"{version}", "1",
	)
	path = replacer.Replace(path)
	if path == "" {
		path = "/"
	}
	return method, path
}

func materializeRouteWithIDs(pattern string, replacements map[string]string) (string, string) {
	parts := strings.SplitN(strings.TrimSpace(pattern), " ", 2)
	if len(parts) != 2 {
		return http.MethodGet, "/"
	}
	method, path := parts[0], strings.ReplaceAll(parts[1], "{$}", "")
	pairs := make([]string, 0, len(replacements)*2)
	for k, v := range replacements {
		pairs = append(pairs, k, v)
	}
	path = strings.NewReplacer(pairs...).Replace(path)
	_, fallback := materializeRoutePattern(method + " " + path)
	return method, fallback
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

	// 3) Explicitly execute all 7 previously-untested handlers (QA-06) and seed live IDs for the exhaustive 413/415/429 matrices.
	// 3a. GET /w/{ws}/settings/account & GET /w/{ws}/settings/appearance
	if rec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/account", ownerCookies, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET settings/account: got %d", rec.Code)
	}
	if rec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/appearance", ownerCookies, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET settings/appearance: got %d", rec.Code)
	}

	// 3b. Removed /w/{ws}/settings/teamspaces returns 404
	if rec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/teamspaces", ownerCookies, "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET settings/teamspaces: expected 404, got %d", rec.Code)
	}

	// 3c. GET /api/v1/collections/{collectionID}/fragment & PATCH /api/v1/properties/{propertyID}
	coll, _, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Matrix DB",
		RowIDPrefix: "MX",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	views, err := env.server.dbViewSvc.ListViews(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatalf("ListViews: %v", err)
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

	// 3d. PATCH /api/v1/notifications/{notificationID}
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

	// 3e. DELETE /api/v1/share-links/{linkID}
	pgRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", ownerCookies, ownerCSRF, map[string]any{
		"workspace_id": ws.ID,
		"title":        "Shareable",
	})
	var created struct {
		Page struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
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

	// Publish the page so /pub/{slug} rate-limit test hits a live published page.
	pubRec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+created.Page.ID+"/share", ownerCookies, ownerCSRF, map[string]any{
		"published": true,
	})
	if pubRec.Code != http.StatusOK {
		t.Fatalf("publish page: got %d body=%s", pubRec.Code, pubRec.Body.String())
	}
	var pubResp struct {
		Publish struct {
			Slug string `json:"slug"`
		} `json:"publish"`
	}
	if err := json.Unmarshal(pubRec.Body.Bytes(), &pubResp); err != nil {
		t.Fatalf("decode publish response: %v body=%s", err, pubRec.Body.String())
	}
	if pubResp.Publish.Slug == "" {
		t.Fatalf("expected non-empty publish.slug in response: %s", pubRec.Body.String())
	}

	tplRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/collections/"+coll.ID+"/templates", ownerCookies, ownerCSRF, map[string]any{
		"name": "Matrix Template",
	})
	if tplRec.Code != http.StatusCreated {
		t.Fatalf("POST templates: got %d body=%s", tplRec.Code, tplRec.Body.String())
	}
	var tplResp struct {
		Template struct {
			ID string `json:"id"`
		} `json:"template"`
	}
	_ = json.Unmarshal(tplRec.Body.Bytes(), &tplResp)
	if rec := doAuthedReq(env, http.MethodGet, base+"/api/v1/collections/"+coll.ID+"/templates", ownerCookies, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET templates: got %d", rec.Code)
	}
	if rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/collections/"+coll.ID+"/formula-preview", ownerCookies, ownerCSRF, map[string]any{
		"expression": "1 + 2",
	}); rec.Code != http.StatusOK {
		t.Fatalf("POST formula-preview: got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doAuthedReq(env, http.MethodGet, base+"/api/v1/collections/"+coll.ID+"/export.csv", ownerCookies, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET export.csv: got %d", rec.Code)
	}
	if rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/collections/import-csv", ownerCookies, ownerCSRF, map[string]any{
		"workspace_id": ws.ID,
		"title":        "Matrix CSV",
		"csv":          "Title,Count\nOne,1\n",
	}); rec.Code != http.StatusCreated {
		t.Fatalf("POST import-csv: got %d body=%s", rec.Code, rec.Body.String())
	}

	// Negative ACL assertions for new collection parity routes (outsider must get 404/403).
	_, outsiderCookies, outsiderCSRF := loginTestUser(t, env, "matrix-outsider@acme.test", "Matrix Outsider", "CorrectHorseBattery2!")
	for _, neg := range []struct {
		method string
		path   string
		body   map[string]any
	}{
		{http.MethodGet, base + "/api/v1/collections/" + coll.ID + "/templates", nil},
		{http.MethodPost, base + "/api/v1/collections/" + coll.ID + "/templates", map[string]any{"name": "Sneak"}},
		{http.MethodPost, base + "/api/v1/collections/" + coll.ID + "/formula-preview", map[string]any{"expression": "1+1"}},
		{http.MethodGet, base + "/api/v1/collections/" + coll.ID + "/export.csv", nil},
		{http.MethodPost, base + "/api/v1/collections/import-csv", map[string]any{"workspace_id": ws.ID, "csv": "Title\nX\n"}},
	} {
		var rec *httptest.ResponseRecorder
		if neg.method == http.MethodGet {
			rec = doAuthedReq(env, neg.method, neg.path, outsiderCookies, "", "")
		} else {
			rec = doAuthedJSON(env, neg.method, neg.path, outsiderCookies, outsiderCSRF, neg.body)
		}
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
			t.Errorf("outsider %s %s: got %d, want 403/404", neg.method, neg.path, rec.Code)
		}
	}

	viewID := ""
	if len(views) > 0 {
		viewID = views[0].ID
	}
	liveIDs := map[string]string{
		"{ws}":             ws.Slug,
		"{workspaceID}":    ws.ID,
		"{pageID}":         created.Page.ID,
		"{collectionID}":   coll.ID,
		"{viewID}":         viewID,
		"{propertyID}":     nonTitleProp.ID,
		"{templateID}":     tplResp.Template.ID,
		"{notificationID}": nid,
		"{slug}":           pubResp.Publish.Slug,
	}

	// 4) Exhaustive 413 Payload Too Large check across EVERY registered POST/PATCH /api/v1/ route.
	oversizedJSON := bytes.Repeat([]byte("a"), maxJSONBodyBytes+128)
	checked413 := 0
	for _, rt := range env.server.routes {
		method, path := materializeRouteWithIDs(rt.pattern, liveIDs)
		if !strings.HasPrefix(path, "/api/v1/") || (method != http.MethodPost && method != http.MethodPatch) {
			continue
		}
		var req *http.Request
		if rt.pattern == "POST /api/v1/files" || rt.pattern == "POST /api/v1/workspaces/{workspaceID}/import" || rt.pattern == "POST /api/v1/workspaces/{workspaceID}/import/notion" || rt.pattern == "POST /api/v1/workspaces/{workspaceID}/import/markdown" || rt.pattern == "POST /api/v1/workspaces/{workspaceID}/pages/import" {
			req = httptest.NewRequest(method, base+path, strings.NewReader("x"))
			switch rt.pattern {
			case "POST /api/v1/workspaces/{workspaceID}/import", "POST /api/v1/workspaces/{workspaceID}/import/notion", "POST /api/v1/workspaces/{workspaceID}/import/markdown":
				req.ContentLength = maxImportArchiveBytes + 512*1024
			case "POST /api/v1/workspaces/{workspaceID}/pages/import":
				req.ContentLength = maxSubtreeBundleBytes + (2 << 20)
			default:
				req.ContentLength = blob.DefaultMaxFileBytes + 512*1024
			}
			req.Header.Set("Content-Type", "multipart/form-data; boundary=metis413")
		} else if rt.pattern == "POST /api/v1/collections/import-csv" {
			req = httptest.NewRequest(method, base+path, strings.NewReader("x"))
			req.ContentLength = (3 << 20) + 128
			req.Header.Set("Content-Type", "application/json")
		} else {
			req = httptest.NewRequest(method, base+path, bytes.NewReader(oversizedJSON))
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Origin", base)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-CSRF-Token", ownerCSRF)
		for _, c := range ownerCookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("exhaustive 413 %s (%s): got %d, want 413 (body=%s)", rt.pattern, path, rec.Code, rec.Body.String())
		}
		checked413++
	}
	if checked413 < 30 {
		t.Fatalf("expected >= 30 mutating /api/v1/ routes verified for 413, got %d", checked413)
	}

	// 5) Exhaustive 415 Unsupported Media Type check across EVERY registered POST/PATCH /api/v1/ route.
	checked415 := 0
	for _, rt := range env.server.routes {
		method, path := materializeRouteWithIDs(rt.pattern, liveIDs)
		if !strings.HasPrefix(path, "/api/v1/") || (method != http.MethodPost && method != http.MethodPatch) {
			continue
		}
		req := httptest.NewRequest(method, base+path, strings.NewReader("not-expected-media"))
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
			t.Errorf("exhaustive 415 %s (%s): got %d, want 415 (body=%s)", rt.pattern, path, rec.Code, rec.Body.String())
		}
		checked415++
	}
	if checked415 != checked413 {
		t.Fatalf("415 route count (%d) != 413 route count (%d)", checked415, checked413)
	}

	// 6) Exhaustive 429 Too Many Requests + Retry-After checks across EVERY rate-limited endpoint family.
	type rlCase struct {
		name      string
		maxReqs   int
		makeReqFn func(i int) *http.Request
	}
	rlCases := []rlCase{
		{
			name:    "GET /auth/oidc/login (PolicyLogin)",
			maxReqs: 15,
			makeReqFn: func(i int) *http.Request {
				req := httptest.NewRequest(http.MethodGet, base+"/auth/oidc/login", nil)
				req.RemoteAddr = "203.0.113.10:54321"
				return req
			},
		},
		{
			name:    "POST /oauth/register (PolicyOAuthClient)",
			maxReqs: 15,
			makeReqFn: func(i int) *http.Request {
				req := httptest.NewRequest(http.MethodPost, base+"/oauth/register", strings.NewReader(`{"client_name":"rl","redirect_uris":["http://127.0.0.1/cb"]}`))
				req.RemoteAddr = "203.0.113.11:54321"
				req.Header.Set("Content-Type", "application/json")
				return req
			},
		},
		{
			name:    "POST /oauth/token (PolicyOAuthClient)",
			maxReqs: 15,
			makeReqFn: func(i int) *http.Request {
				req := httptest.NewRequest(http.MethodPost, base+"/oauth/token", strings.NewReader("grant_type=authorization_code"))
				req.RemoteAddr = "203.0.113.12:54321"
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				return req
			},
		},
		{
			name:    "POST /api/v1/workspaces (PolicyWorkspaceCreate)",
			maxReqs: 15,
			makeReqFn: func(i int) *http.Request {
				req := httptest.NewRequest(http.MethodPost, base+"/api/v1/workspaces", strings.NewReader(`{}`))
				req.Header.Set("Origin", base)
				req.Header.Set("Accept", "application/json")
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-CSRF-Token", ownerCSRF)
				for _, c := range ownerCookies {
					req.AddCookie(c)
				}
				return req
			},
		},
		{
			name:    "POST /api/v1/pages/{pageID}/ops (policyOpBatch)",
			maxReqs: 40,
			makeReqFn: func(i int) *http.Request {
				req := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+created.Page.ID+"/ops", strings.NewReader(`{"ops":[]}`))
				req.Header.Set("Origin", base)
				req.Header.Set("Accept", "application/json")
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-CSRF-Token", ownerCSRF)
				for _, c := range ownerCookies {
					req.AddCookie(c)
				}
				return req
			},
		},
		{
			name:    "POST /api/v1/pages/{pageID}/threads (PolicyComment)",
			maxReqs: 20,
			makeReqFn: func(i int) *http.Request {
				req := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+created.Page.ID+"/threads", strings.NewReader(`{}`))
				req.Header.Set("Origin", base)
				req.Header.Set("Accept", "application/json")
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-CSRF-Token", ownerCSRF)
				for _, c := range ownerCookies {
					req.AddCookie(c)
				}
				return req
			},
		},
		{
			name:    "GET /api/v1/search (PolicySearch)",
			maxReqs: 30,
			makeReqFn: func(i int) *http.Request {
				req := httptest.NewRequest(http.MethodGet, base+"/api/v1/search?workspace_id="+ws.ID+"&q=shareable", nil)
				req.Header.Set("Accept", "application/json")
				for _, c := range ownerCookies {
					req.AddCookie(c)
				}
				return req
			},
		},
		{
			name:    "POST /api/v1/files (PolicyUploads)",
			maxReqs: 15,
			makeReqFn: func(i int) *http.Request {
				req := httptest.NewRequest(http.MethodPost, base+"/api/v1/files", strings.NewReader("--b--\r\n"))
				req.Header.Set("Origin", base)
				req.Header.Set("Accept", "application/json")
				req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
				req.Header.Set("X-CSRF-Token", ownerCSRF)
				for _, c := range ownerCookies {
					req.AddCookie(c)
				}
				return req
			},
		},
		{
			name:    "POST /api/v1/workspaces/{workspaceID}/invites (PolicyInvite)",
			maxReqs: 20,
			makeReqFn: func(i int) *http.Request {
				req := httptest.NewRequest(http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/invites", strings.NewReader(`{}`))
				req.Header.Set("Origin", base)
				req.Header.Set("Accept", "application/json")
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-CSRF-Token", ownerCSRF)
				for _, c := range ownerCookies {
					req.AddCookie(c)
				}
				return req
			},
		},
		{
			name:    "GET /pub/{slug} (PolicyPublicPage)",
			maxReqs: 50,
			makeReqFn: func(i int) *http.Request {
				req := httptest.NewRequest(http.MethodGet, base+"/pub/"+pubResp.Publish.Slug, nil)
				req.RemoteAddr = "203.0.113.14:54321"
				return req
			},
		},
	}

	for _, tc := range rlCases {
		got429 := false
		for i := 0; i < tc.maxReqs; i++ {
			rec := httptest.NewRecorder()
			env.server.Handler().ServeHTTP(rec, tc.makeReqFn(i))
			if rec.Code == http.StatusTooManyRequests {
				if rec.Header().Get("Retry-After") == "" {
					t.Errorf("%s: 429 response missing Retry-After header", tc.name)
				}
				got429 = true
				break
			}
		}
		if !got429 {
			t.Errorf("%s: burst of %d requests did not trigger 429 Too Many Requests", tc.name, tc.maxReqs)
		}
	}
}
