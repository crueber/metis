package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestBlockPluginDiscoveryAssetServingAndLifecycle(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"

	// Install a disk block plugin inside the server's DataDir/plugins/test-card/.
	plugDir := filepath.Join(env.server.deps.Config.DataDir, "plugins", "test-card")
	if err := os.MkdirAll(plugDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"api_version":1,"type":"test.card","name":"Test Card","description":"Card plugin","entry":"index.js","style":"style.css","aliases":["card"]}`
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "index.js"), []byte(`export default { type: 'test.card', mount() {} };`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "style.css"), []byte(`.test-card { padding: 8px; }`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlink pointing outside the plugin directory must be rejected with 404.
	outsideFile := filepath.Join(t.TempDir(), "secret.js")
	_ = os.WriteFile(outsideFile, []byte(`console.log("escape");`), 0o600)
	_ = os.Symlink(outsideFile, filepath.Join(plugDir, "escape.js"))

	// Reload plugin registry on server (same function called during server.New).
	env.server.plugins, env.server.pluginsByType, env.server.pluginDirs = loadBlockPlugins(env.server.deps.Config.DataDir, env.logger)
	if _, ok := env.server.pluginsByType["pdf"]; !ok {
		t.Fatalf("expected built-in pdf plugin to be discovered, got %+v", env.server.plugins)
	}
	if _, ok := env.server.pluginsByType["test.card"]; !ok {
		t.Fatalf("expected disk plugin test.card to be discovered, got %+v", env.server.plugins)
	}

	// Unauthenticated request to /plugins/ must be rejected (CapSession).
	unauthRec := env.serve(httptest.NewRequest(http.MethodGet, base+"/plugins/test-card/index.js", nil))
	if unauthRec.Code != http.StatusSeeOther && unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected redirect/401 for unauthenticated /plugins/, got %d", unauthRec.Code)
	}

	// Login owner and create workspace + page.
	owner, cookies, csrf := loginTestUser(t, env, "plug-owner@example.com", "Plug Owner", "StrongPass!123")
	ws, err := env.store.CreateWorkspace(ctx, "plug-ws", "Plugin WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// Authenticated asset requests (disk + built-in static plugin assets).
	for _, tc := range []struct {
		path     string
		wantCode int
		wantMIME string
	}{
		{"/static/blocks/pdf/index.js", http.StatusOK, "application/javascript"},
		{"/static/blocks/pdf/style.css", http.StatusOK, "text/css"},
		{"/static/blocks/diagram/index.js", http.StatusOK, "application/javascript"},
		{"/static/blocks/diagram/engine.js", http.StatusOK, "application/javascript"},
		{"/static/blocks/diagram/style.css", http.StatusOK, "text/css"},
		{"/static/blocks/whiteboard/index.js", http.StatusOK, "application/javascript"},
		{"/static/blocks/whiteboard/canvas.js", http.StatusOK, "application/javascript"},
		{"/static/blocks/whiteboard/style.css", http.StatusOK, "text/css"},
		{"/static/blocks/export/page-png.js", http.StatusOK, "application/javascript"},
		{"/plugins/test-card/index.js", http.StatusOK, "application/javascript"},
		{"/plugins/test-card/style.css", http.StatusOK, "text/css"},
		{"/plugins/test-card/manifest.json", http.StatusNotFound, ""},
		{"/plugins/test-card/%2e%2e/outside.js", http.StatusNotFound, ""},
		{"/plugins/test-card/escape.js", http.StatusNotFound, ""},
		{"/plugins/missing/index.js", http.StatusNotFound, ""},
		{"/plugins/", http.StatusNotFound, ""},
		{"/plugins/test-card/", http.StatusNotFound, ""},
	} {
		req := httptest.NewRequest(http.MethodGet, base+tc.path, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := env.serve(req)
		if rec.Code != tc.wantCode {
			t.Errorf("GET %s = %d, want %d", tc.path, rec.Code, tc.wantCode)
		}
		if tc.wantMIME != "" {
			if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, tc.wantMIME) {
				t.Errorf("GET %s Content-Type = %q, want %q", tc.path, ct, tc.wantMIME)
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("GET %s missing nosniff header", tc.path)
			}
		}
	}

	// Create page via API.
	createBody, _ := json.Marshal(map[string]any{"workspace_id": ws.ID, "title": "Plugin Lifecycle Page"})
	createRec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages", cookies, csrf, nil, createBody)
	if createRec.Code != http.StatusCreated && createRec.Code != http.StatusOK {
		t.Fatalf("create page status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
		ID string `json:"id"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)
	pageID := created.Page.ID
	if pageID == "" {
		pageID = created.ID
	}

	// Attach a workspace file so we can test _file_ids + _preview_file_id + soft-delete GC.
	fileID := ids.New()
	if _, err := env.store.CreateFileRecord(ctx, store.FileRecord{
		ID:          fileID,
		WorkspaceID: ws.ID,
		PageID:      &pageID,
		UploaderID:  owner.ID,
		SHA256:      strings.Repeat("a", 64),
		StorageKey:  "blobs/aa/" + strings.Repeat("a", 64),
		Name:        "preview.png",
		MIME:        "image/png",
		SizeBytes:   128,
		Status:      "ready",
		CreatedAt:   env.now,
	}); err != nil {
		t.Fatalf("CreateFileRecord: %v", err)
	}

	// Insert plugin block via /api/v1/pages/{id}/ops.
	blockID := ids.New()
	opsBody, _ := json.Marshal(map[string]any{
		"base_version": 1,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": blockID,
			"type":            "test.card",
			"props": map[string]any{
				"_schema_version":  1,
				"_search_text":     "UniquePluginKeywordXyz",
				"_markdown":        "Static Plugin Preview Text",
				"_preview_file_id": fileID,
				"_file_ids":        []string{fileID},
				"title":            "Card One",
			},
		}},
	})
	insRec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pageID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, opsBody)
	if insRec.Code != http.StatusOK {
		t.Fatalf("insert plugin block status=%d body=%s", insRec.Code, insRec.Body.String())
	}

	// Verify FTS5 search finds the plugin block via _search_text.
	sReq := httptest.NewRequest(http.MethodGet, base+"/api/v1/search?q=UniquePluginKeywordXyz&workspace_id="+ws.ID, nil)
	for _, c := range cookies {
		sReq.AddCookie(c)
	}
	sRec := env.serve(sReq)
	if sRec.Code != http.StatusOK || !strings.Contains(sRec.Body.String(), "Plugin Lifecycle Page") {
		t.Fatalf("search for plugin _search_text failed: code=%d body=%s", sRec.Code, sRec.Body.String())
	}

	// Verify page HTML includes plugin manifest in bootstrap, dynamic slash menu item, and .doc-plugin SSR node.
	pReq := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pageID, nil)
	for _, c := range cookies {
		pReq.AddCookie(c)
	}
	pRec := env.serve(pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("GET page status=%d", pRec.Code)
	}
	pHTML := pRec.Body.String()
	for _, want := range []string{`data-plugin-type="test.card"`, `/plugins/test-card/index.js`, `data-insert="test.card"`, `/f/` + fileID} {
		if !strings.Contains(pHTML, want) {
			t.Errorf("page HTML missing %q", want)
		}
	}

	// Publish page and verify zero-JS /pub/{slug} renders static fallback/preview.
	pubRec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pageID+"/share", cookies, csrf, nil, []byte(`{"published":true,"allow_index":false}`))
	if pubRec.Code != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", pubRec.Code, pubRec.Body.String())
	}
	var pubResp struct {
		Publish struct {
			Slug string `json:"slug"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(pubRec.Body.Bytes(), &pubResp)
	if pubResp.Publish.Slug == "" {
		t.Fatalf("expected non-empty publish slug, body=%s", pubRec.Body.String())
	}
	anonPub := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+pubResp.Publish.Slug, nil))
	if anonPub.Code != http.StatusOK || !strings.Contains(anonPub.Body.String(), `class="doc-plugin"`) || !strings.Contains(anonPub.Body.String(), `class="doc-plugin-preview"`) || !strings.Contains(anonPub.Body.String(), `/f/`+fileID+`?st=`) {
		t.Fatalf("zero-JS /pub/ render failed: code=%d body=%s", anonPub.Code, anonPub.Body.String())
	}

	// Deleting the plugin block soft-deletes its referenced _file_ids blob.
	delBody, _ := json.Marshal(map[string]any{
		"base_version": 2,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":    ids.New(),
			"op":       "delete",
			"block_id": blockID,
		}},
	})
	dRec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pageID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, delBody)
	if dRec.Code != http.StatusOK {
		t.Fatalf("delete plugin block status=%d body=%s", dRec.Code, dRec.Body.String())
	}
	if _, err := env.store.GetFileByID(ctx, ws.ID, fileID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected file %s referenced by plugin _file_ids to be soft-deleted on block delete, got err=%v", fileID, err)
	}

	// Upload a PDF file and verify /f/{id} stays attachment while /f/{id}?inline=1 serves inline PDF with frame-ancestors 'self'.
	pdfBytes := []byte("%PDF-1.4\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n%%EOF\n")
	pdfRec := doMultipartUpload(env, base+"/api/v1/files", cookies, csrf, "file", "sample.pdf", "application/pdf", pdfBytes, map[string]string{"page_id": pageID})
	if pdfRec.Code != http.StatusCreated && pdfRec.Code != http.StatusOK {
		t.Fatalf("upload pdf status=%d body=%s", pdfRec.Code, pdfRec.Body.String())
	}
	var pdfUp struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	_ = json.Unmarshal(pdfRec.Body.Bytes(), &pdfUp)
	pdfReq := httptest.NewRequest(http.MethodGet, base+"/f/"+pdfUp.File.ID, nil)
	for _, c := range cookies {
		pdfReq.AddCookie(c)
	}
	if rec := env.serve(pdfReq); rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("GET /f/{pdf} expected attachment, got %d cd=%q", rec.Code, rec.Header().Get("Content-Disposition"))
	}
	pdfInlineReq := httptest.NewRequest(http.MethodGet, base+"/f/"+pdfUp.File.ID+"?inline=1", nil)
	for _, c := range cookies {
		pdfInlineReq.AddCookie(c)
	}
	if rec := env.serve(pdfInlineReq); rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "inline") || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'self'") {
		t.Fatalf("GET /f/{pdf}?inline=1 expected inline + frame-ancestors self, got %d cd=%q csp=%q", rec.Code, rec.Header().Get("Content-Disposition"), rec.Header().Get("Content-Security-Policy"))
	}

	// Verify standalone desktop mode also allows /plugins/ via auto-bootstrapped owner.
	stEnv := newTestEnv(t, true, true)
	stPlugDir := filepath.Join(stEnv.server.deps.Config.DataDir, "plugins", "desk-card")
	_ = os.MkdirAll(stPlugDir, 0o700)
	_ = os.WriteFile(filepath.Join(stPlugDir, "manifest.json"), []byte(`{"api_version":1,"type":"desk.card","name":"Desk Card","entry":"index.js"}`), 0o600)
	_ = os.WriteFile(filepath.Join(stPlugDir, "index.js"), []byte(`export default { type: 'desk.card' };`), 0o600)
	stEnv.server.plugins, stEnv.server.pluginsByType, stEnv.server.pluginDirs = loadBlockPlugins(stEnv.server.deps.Config.DataDir, stEnv.logger)
	if stEnv.server.deps.Config.Mode != config.ModeStandalone {
		t.Fatalf("expected standalone mode")
	}
	stRec := stEnv.serve(httptest.NewRequest(http.MethodGet, "http://127.0.0.1/plugins/desk-card/index.js", nil))
	if stRec.Code != http.StatusOK {
		t.Fatalf("standalone /plugins/ status=%d, want 200", stRec.Code)
	}

	var _ []block.PluginManifest = stEnv.server.plugins
}
