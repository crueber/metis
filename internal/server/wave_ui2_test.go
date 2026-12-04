package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		`data-quick-new-root`,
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
	for _, want := range []string{`class="home-pin-form fuzzy-picker"`, `id="home-pin-search"`, `id="home-pin-results"`, `data-fuzzy-select="home-pin-select"`, `id="home-pin-select"`, `favicon.svg`, `favicon-light.svg`, `media="(prefers-color-scheme: light)"`, `href="/favicon.ico"`, `apple-touch-icon.png`, `class="brand-mark"`, `stroke="currentColor"`, `--brand-fill`, `--brand-accent`, `id="btn-new-menu"`, `id="new-page-menu"`, `data-tpl="meeting"`, `data-kind="collection" data-tpl="tasks"`, `data-kind="collection" data-tpl="notes"`, `data-kind="collection" data-tpl="reading"`} {
		if !strings.Contains(homeHTML, want) {
			t.Errorf("home HTML missing %s", want)
		}
	}

	// Verify creating a page from the "meeting" template seeds title and starter blocks
	tplBody, _ := json.Marshal(map[string]any{"workspace_id": ws.ID, "template": "meeting"})
	reqTpl := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages", bytes.NewReader(tplBody))
	reqTpl.Header.Set("Content-Type", "application/json")
	reqTpl.Header.Set("Accept", "application/json")
	reqTpl.Header.Set("Origin", base)
	reqTpl.Header.Set("X-CSRF-Token", csrf)
	for _, c := range cookies {
		reqTpl.AddCookie(c)
	}
	recTpl := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recTpl, reqTpl)
	if recTpl.Code != http.StatusCreated {
		t.Fatalf("create meeting template got %d: %s", recTpl.Code, recTpl.Body.String())
	}
	var tplResp struct {
		Page struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"page"`
	}
	_ = json.Unmarshal(recTpl.Body.Bytes(), &tplResp)
	if tplResp.Page.Title != "Meeting Notes" {
		t.Fatalf("template page title = %q, want Meeting Notes", tplResp.Page.Title)
	}
	if tplBlocks, err := env.store.ListLiveBlocksByPage(ctx, tplResp.Page.ID); err != nil || len(tplBlocks) < 5 {
		t.Fatalf("expected seeded meeting template blocks, got %d err=%v", len(tplBlocks), err)
	}

	// Verify Notes and Reading List database templates create collections with expected titles & schemas
	for _, tc := range []struct {
		tpl       string
		wantTitle string
		wantProp  string
	}{
		{"notes", "Notes", "Topic"},
		{"reading", "Reading List", "Author"},
	} {
		dbBody, _ := json.Marshal(map[string]any{"workspace_id": ws.ID, "kind": "collection", "template": tc.tpl})
		reqDB := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages", bytes.NewReader(dbBody))
		reqDB.Header.Set("Content-Type", "application/json")
		reqDB.Header.Set("Accept", "application/json")
		reqDB.Header.Set("Origin", base)
		reqDB.Header.Set("X-CSRF-Token", csrf)
		for _, c := range cookies {
			reqDB.AddCookie(c)
		}
		recDB := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(recDB, reqDB)
		if recDB.Code != http.StatusCreated {
			t.Fatalf("create %s db template got %d: %s", tc.tpl, recDB.Code, recDB.Body.String())
		}
		var dbResp struct {
			Page struct {
				Title string `json:"title"`
			} `json:"page"`
			Collection struct {
				ID string `json:"id"`
			} `json:"collection"`
		}
		_ = json.Unmarshal(recDB.Body.Bytes(), &dbResp)
		if dbResp.Page.Title != tc.wantTitle {
			t.Fatalf("db template %s title = %q, want %q", tc.tpl, dbResp.Page.Title, tc.wantTitle)
		}
		props, perr := env.store.ListProperties(ctx, ws.ID, dbResp.Collection.ID)
		if perr != nil {
			t.Fatalf("list properties %s: %v", tc.tpl, perr)
		}
		foundProp := false
		for _, pr := range props {
			if pr.Name == tc.wantProp {
				foundProp = true
			}
		}
		if !foundProp {
			t.Fatalf("db template %s missing expected property %q (got %+v)", tc.tpl, tc.wantProp, props)
		}
	}

	// Verify fluid vs fixed editor width preference persists via PATCH /api/v1/me/preferences
	reqW := httptest.NewRequest(http.MethodPatch, base+"/api/v1/me/preferences", strings.NewReader(`{"width":"fluid"}`))
	reqW.Header.Set("Content-Type", "application/json")
	reqW.Header.Set("Origin", base)
	reqW.Header.Set("X-CSRF-Token", csrf)
	for _, c := range cookies {
		reqW.AddCookie(c)
	}
	recW := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recW, reqW)
	if recW.Code != http.StatusOK || !strings.Contains(recW.Body.String(), `"width":"fluid"`) {
		t.Fatalf("PATCH width pref got %d: %s", recW.Code, recW.Body.String())
	}
	reqPgFluid := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg.ID, nil)
	for _, c := range cookies {
		reqPgFluid.AddCookie(c)
	}
	recPgFluid := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recPgFluid, reqPgFluid)
	if !strings.Contains(recPgFluid.Body.String(), `data-width="fluid"`) || !strings.Contains(recPgFluid.Body.String(), `id="toggle-width"`) {
		t.Errorf("expected persisted data-width=fluid and #toggle-width in rendered page")
	}

	// Verify /favicon.ico and static icon assets serve cleanly with proper MIME types and transparent backgrounds
	for _, tc := range []struct {
		path      string
		ct        string
		wantParts []string
	}{
		{"/favicon.ico", "image/x-icon", nil},
		{"/static/favicon.svg", "image/svg+xml", []string{"#EAE3D6", "#F0B44C", "#38536E"}},
		{"/static/favicon-light.svg", "image/svg+xml", []string{"#272D38", "#B86A14", "#1D4E78"}},
		{"/static/icon.svg", "image/svg+xml", []string{"#EAE3D6", "#F0B44C", "#38536E"}},
		{"/static/apple-touch-icon.png", "image/png", nil},
	} {
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, base+tc.path, nil))
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("GET %s: code=%d len=%d", tc.path, rec.Code, rec.Body.Len())
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, tc.ct) {
			t.Errorf("GET %s Content-Type = %q, want prefix %q", tc.path, got, tc.ct)
		}
		if tc.ct == "image/svg+xml" {
			svgBody := rec.Body.String()
			if strings.Contains(svgBody, "<rect") || strings.Contains(svgBody, "<style") {
				t.Errorf("GET %s must have transparent background (no <rect>) and no inline <style> for CSP", tc.path)
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(svgBody, part) {
					t.Errorf("GET %s missing expected color token %q", tc.path, part)
				}
			}
		}
		if tc.path == "/favicon.ico" {
			ico := rec.Body.Bytes()
			if len(ico) < 22 || binary.LittleEndian.Uint16(ico[2:4]) != 1 || binary.LittleEndian.Uint16(ico[4:6]) < 1 {
				t.Fatalf("GET /favicon.ico returned invalid ICO header (len=%d)", len(ico))
			}
			sz := int(binary.LittleEndian.Uint32(ico[14:18]))
			off := int(binary.LittleEndian.Uint32(ico[18:22]))
			if off+sz > len(ico) {
				t.Fatalf("GET /favicon.ico out-of-range PNG payload off=%d sz=%d len=%d", off, sz, len(ico))
			}
			img, err := png.Decode(bytes.NewReader(ico[off : off+sz]))
			if err != nil {
				t.Fatalf("decode first favicon.ico PNG payload: %v", err)
			}
			if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
				t.Errorf("favicon.ico corner pixel alpha = %d, want 0 (transparent)", a)
			}
		}
		if tc.path == "/static/apple-touch-icon.png" {
			img, err := png.Decode(bytes.NewReader(rec.Body.Bytes()))
			if err != nil {
				t.Fatalf("decode apple-touch-icon.png: %v", err)
			}
			if b := img.Bounds(); b.Dx() != 180 || b.Dy() != 180 {
				t.Errorf("apple-touch-icon.png bounds = %dx%d, want 180x180", b.Dx(), b.Dy())
			}
			r, g, b, _ := img.At(0, 0).RGBA()
			if (r>>8) >= 60 || (g>>8) >= 60 || (b>>8) >= 60 {
				t.Errorf("apple-touch-icon.png corner RGB=(%d,%d,%d) should be dark espresso (<60)", r>>8, g>>8, b>>8)
			}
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

func TestSidebarPageIconSSR(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	user, cookies, csrf := loginTestUser(t, env, "icon@acme.test", "Icon Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "icon-ws", "Icon WS", user.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Custom Icon Page",
		CreatedBy:   user.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	patchJSON := func(path string, body map[string]any) {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPatch, base+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", base)
		req.Header.Set("X-CSRF-Token", csrf)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s got %d: %s", path, rec.Code, rec.Body.String())
		}
	}

	patchJSON("/api/v1/pages/"+pg.ID, map[string]any{"icon": "✅"})
	patchJSON("/api/v1/pages/"+pg.ID+"/state", map[string]any{"favorited": true})

	fetchPage := func() string {
		req := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg.ID, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET page got %d", rec.Code)
		}
		return rec.Body.String()
	}

	htmlWithIcon := fetchPage()
	wantSlot := `<span class="nav-icon" aria-hidden="true">✅</span>`
	if got := strings.Count(htmlWithIcon, wantSlot); got < 2 {
		t.Fatalf("expected sidebar Favorites and Pages tree to render %s (count=%d)", wantSlot, got)
	}

	patchJSON("/api/v1/pages/"+pg.ID, map[string]any{"icon": ""})
	htmlCleared := fetchPage()
	if strings.Contains(htmlCleared, wantSlot) {
		t.Fatalf("expected cleared icon slot not to render emoji")
	}
	if !strings.Contains(htmlCleared, `<span class="nav-icon" aria-hidden="true"><svg`) {
		t.Fatalf("expected cleared icon slot to fall back to default SVG icon")
	}

	// Verify multi-codepoint emojis (Objects/Places/ZWJ) succeed and overlong icons are rejected with 422.
	for _, multi := range []string{"🗂️", "🏛️", "🧑‍💻"} {
		patchJSON("/api/v1/pages/"+pg.ID, map[string]any{"icon": multi})
		if gotHTML := fetchPage(); !strings.Contains(gotHTML, multi) {
			t.Fatalf("expected page HTML to render multi-codepoint icon %q", multi)
		}
	}
	for _, badIcon := range []string{strings.Repeat("x", 17), strings.Repeat("🏛️", 10)} {
		raw, _ := json.Marshal(map[string]any{"icon": badIcon})
		req := httptest.NewRequest(http.MethodPatch, base+"/api/v1/pages/"+pg.ID, bytes.NewReader(raw))
		for _, c := range cookies {
			req.AddCookie(c)
		}
		req.Header.Set("Origin", base)
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for overlong icon len=%d, got %d (%s)", len(badIcon), rec.Code, rec.Body.String())
		}
	}
}

func TestFourTierDensityPreferencesAndPicker(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	user, cookies, csrf := loginTestUser(t, env, "density@acme.test", "Density Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "density-ws", "Density WS", user.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Density Page",
		CreatedBy:   user.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	getHTML := func(path string) string {
		req := httptest.NewRequest(http.MethodGet, base+path, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s got %d", path, rec.Code)
		}
		return rec.Body.String()
	}

	// Default renders compact + all 4 options in #density-menu
	defaultHTML := getHTML("/w/" + ws.Slug + "/p/" + pg.ID)
	for _, want := range []string{
		`data-density="compact"`,
		`id="density-menu"`,
		`data-pick-density="tight"`,
		`data-pick-density="compact"`,
		`data-pick-density="comfortable"`,
		`data-pick-density="spacious"`,
	} {
		if !strings.Contains(defaultHTML, want) {
			t.Fatalf("default SSR missing %s", want)
		}
	}

	// PATCH /api/v1/me/preferences supports comfortable and spacious, rejects invalid
	patchPref := func(density string) int {
		body, _ := json.Marshal(map[string]any{"density": density})
		req := httptest.NewRequest(http.MethodPatch, base+"/api/v1/me/preferences", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", base)
		req.Header.Set("X-CSRF-Token", csrf)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	if code := patchPref("comfortable"); code != http.StatusOK {
		t.Fatalf("PATCH comfortable got %d", code)
	}
	if html := getHTML("/w/" + ws.Slug + "/p/" + pg.ID); !strings.Contains(html, `data-density="comfortable"`) {
		t.Fatalf("expected persisted data-density=comfortable in SSR")
	}
	if code := patchPref("giant"); code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid density, got %d", code)
	}

	// POST /w/{ws}/settings/appearance accepts spacious, rejects invalid
	postAppearance := func(density string) *httptest.ResponseRecorder {
		form := url.Values{
			"csrf_token": {csrf},
			"density":    {density},
		}
		return doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/settings/appearance", cookies, form)
	}
	if rec := postAppearance("spacious"); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST appearance spacious got %d", rec.Code)
	}
	acctHTML := getHTML("/w/" + ws.Slug + "/settings/account")
	if !strings.Contains(acctHTML, `value="spacious" selected`) || !strings.Contains(acctHTML, `data-density="spacious"`) {
		t.Fatalf("expected spacious selected in Settings Account")
	}
	if rec := postAppearance("giant"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid settings density, got %d", rec.Code)
	}
}
