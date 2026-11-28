package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestUIWave2DuplicateMoveIconAndSidebarQuickAdd(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, cookies, csrf := loginTestUser(t, env, "ui2-alice@acme.test", "Alice UI2", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "ui2-ws", "UI2 Workspace", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Source Spec",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}
	parentPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Design Guidelines",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage parent: %v", err)
	}
	childPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &parentPg.ID,
		Title:        "Typography Scale",
		CreatedBy:    alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage child: %v", err)
	}

	// Insert a block into Source Spec
	opsBody, _ := json.Marshal(map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"client_id":    "ui2-c1",
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": ids.New(),
			"type":            "paragraph",
			"props":           map[string]any{"text": []map[string]any{{"t": "text", "v": "Cloned content check"}}},
		}},
	})
	reqOps := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", bytes.NewReader(opsBody))
	reqOps.Header.Set("Content-Type", "application/json")
	reqOps.Header.Set("Origin", base)
	reqOps.Header.Set("X-CSRF-Token", csrf)
	reqOps.Header.Set("Idempotency-Key", ids.New())
	for _, c := range cookies {
		reqOps.AddCookie(c)
	}
	recOps := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recOps, reqOps)
	if recOps.Code != http.StatusOK {
		t.Fatalf("insert op got %d: %s", recOps.Code, recOps.Body.String())
	}

	// Verify UI renders Duplicate/Move menu items, Move modal, Icon picker, and Sidebar quick-add + drag attributes
	reqPg := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg.ID, nil)
	for _, c := range cookies {
		reqPg.AddCookie(c)
	}
	recPg := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recPg, reqPg)
	if recPg.Code != http.StatusOK {
		t.Fatalf("GET page got %d", recPg.Code)
	}
	html := recPg.Body.String()
	for _, want := range []string{
		`data-paction="duplicate"`,
		`data-paction="move"`,
		`id="move-page-modal"`,
		`id="move-page-search"`,
		`id="move-page-results"`,
		`data-fuzzy-select="move-page-dest"`,
		`value="p:` + parentPg.ID + `">Design Guidelines</option>`,
		`value="p:` + childPg.ID + `">Design Guidelines / Typography Scale</option>`,
		`id="page-icon-btn"`,
		`id="page-icon-picker"`,
		`data-quick-new-parent`,
		`data-quick-new-ts`,
		`draggable="true"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page HTML missing %s", want)
		}
	}
	if strings.Contains(html, `value="p:`+pg.ID+`"`) {
		t.Errorf("move page picker should exclude current page %s", pg.ID)
	}

	// Verify Home screen renders the unified fuzzy-find Pin page picker
	reqHome := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/home", nil)
	for _, c := range cookies {
		reqHome.AddCookie(c)
	}
	recHome := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recHome, reqHome)
	if recHome.Code != http.StatusOK {
		t.Fatalf("GET home got %d", recHome.Code)
	}
	homeHTML := recHome.Body.String()
	for _, want := range []string{`class="home-pin-form fuzzy-picker"`, `id="home-pin-search"`, `id="home-pin-results"`, `data-fuzzy-select="home-pin-select"`, `id="home-pin-select"`, `favicon.svg`, `href="/favicon.ico"`, `apple-touch-icon.png`, `stroke="#0F4C81"`} {
		if !strings.Contains(homeHTML, want) {
			t.Errorf("home HTML missing %s", want)
		}
	}

	// Verify /favicon.ico and static icon assets serve cleanly with proper MIME types
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/favicon.ico", "image/x-icon"},
		{"/static/favicon.svg", "image/svg+xml"},
		{"/static/icon.svg", "image/svg+xml"},
		{"/static/apple-touch-icon.png", "image/png"},
	} {
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, base+tc.path, nil))
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("GET %s: code=%d len=%d", tc.path, rec.Code, rec.Body.Len())
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, tc.ct) {
			t.Errorf("GET %s Content-Type = %q, want prefix %q", tc.path, got, tc.ct)
		}
	}

	// Duplicate page via POST /api/v1/pages/{id}/duplicate -> clones blocks cleanly
	reqDup := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/duplicate", nil)
	reqDup.Header.Set("Accept", "application/json")
	reqDup.Header.Set("Origin", base)
	reqDup.Header.Set("X-CSRF-Token", csrf)
	for _, c := range cookies {
		reqDup.AddCookie(c)
	}
	recDup := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusCreated {
		t.Fatalf("duplicate got %d: %s", recDup.Code, recDup.Body.String())
	}
	var dupResp struct {
		Page struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"page"`
	}
	_ = json.Unmarshal(recDup.Body.Bytes(), &dupResp)
	if dupResp.Page.ID == "" || dupResp.Page.ID == pg.ID || dupResp.Page.Title != "Source Spec (Copy)" {
		t.Fatalf("unexpected duplicate response: %+v", dupResp)
	}
	copiedBlocks, err := env.store.ListLiveBlocksByPage(ctx, dupResp.Page.ID)
	if err != nil || len(copiedBlocks) != 1 || copiedBlocks[0].PlainText != "Cloned content check" {
		t.Fatalf("expected cloned block, got %+v err=%v", copiedBlocks, err)
	}
}
