package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func doAuthedReq(env *testEnv, method, target string, cookies []*http.Cookie, csrf, formBody string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(formBody))
	if formBody != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Origin", "https://metis.example.com")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(rec, req)
	return rec
}

func TestWave5SystemThemePersistenceAndDefault(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "theme-owner@acme.test", "Theme Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "w5-theme", "W5 Theme", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// Fresh user defaults to theme="system" so OS prefers-color-scheme is honored on first paint.
	homeRec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/home", ownerCookies, "", "")
	if homeRec.Code != http.StatusOK {
		t.Fatalf("GET home: got %d", homeRec.Code)
	}
	if !strings.Contains(homeRec.Body.String(), `data-theme="system"`) {
		t.Fatalf("expected fresh user HTML to render data-theme=\"system\"")
	}

	// Switch to dark via API preferences patch.
	darkRec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/me/preferences", ownerCookies, ownerCSRF, map[string]any{
		"theme": "dark",
	})
	if darkRec.Code != http.StatusOK {
		t.Fatalf("PATCH theme=dark: got %d body=%s", darkRec.Code, darkRec.Body.String())
	}

	// Switch back to system via settings appearance form and verify "system" persists literally.
	form := url.Values{
		"csrf_token": {ownerCSRF},
		"theme":      {"system"},
		"density":    {"compact"},
	}
	sysRec := doAuthedReq(env, http.MethodPost, base+"/w/"+ws.Slug+"/settings/appearance", ownerCookies, ownerCSRF, form.Encode())
	if sysRec.Code != http.StatusSeeOther {
		t.Fatalf("POST appearance theme=system: got %d body=%s", sysRec.Code, sysRec.Body.String())
	}

	acctRec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/account", ownerCookies, "", "")
	if acctRec.Code != http.StatusOK {
		t.Fatalf("GET settings/account: got %d", acctRec.Code)
	}
	body := acctRec.Body.String()
	if !strings.Contains(body, `data-theme="system"`) {
		t.Fatalf("expected persisted theme=system on <html>")
	}
	if !strings.Contains(body, `<option value="system" selected>System</option>`) {
		t.Fatalf("expected System option to remain selected after reload")
	}

	// Verify API also accepts and returns theme="system".
	apiSys := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/me/preferences", ownerCookies, ownerCSRF, map[string]any{
		"theme": "system",
	})
	if apiSys.Code != http.StatusOK || !strings.Contains(apiSys.Body.String(), `"theme":"system"`) {
		t.Fatalf("PATCH theme=system: got %d body=%s", apiSys.Code, apiSys.Body.String())
	}

	// Verify new curated themes persist across API, appearance form, SSR HTML tone, and reject invalid names.
	for _, tc := range []struct {
		theme string
		tone  string
	}{
		{"papyrus", "light"},
		{"twilight", "dark"},
		{"blackout", "dark"},
		{"forest", "dark"},
	} {
		rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/me/preferences", ownerCookies, ownerCSRF, map[string]any{
			"theme": tc.theme,
		})
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"theme":"`+tc.theme+`"`) {
			t.Fatalf("PATCH theme=%s: got %d body=%s", tc.theme, rec.Code, rec.Body.String())
		}
		pageRec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/home", ownerCookies, "", "")
		if pageRec.Code != http.StatusOK {
			t.Fatalf("GET home (%s): got %d", tc.theme, pageRec.Code)
		}
		b := pageRec.Body.String()
		if !strings.Contains(b, `data-theme="`+tc.theme+`"`) || !strings.Contains(b, `data-theme-tone="`+tc.tone+`"`) {
			t.Fatalf("expected data-theme=%q data-theme-tone=%q in SSR HTML", tc.theme, tc.tone)
		}
	}
	badRec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/me/preferences", ownerCookies, ownerCSRF, map[string]any{
		"theme": "invalid-theme",
	})
	if badRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid theme, got %d body=%s", badRec.Code, badRec.Body.String())
	}
}

func TestWave5InboxDeepLinkBeyondPage1AndResponsive(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, _ := loginTestUser(t, env, "inbox5-owner@acme.test", "Inbox Owner", "CorrectHorseBattery1!")
	_, otherCookies, _ := loginTestUser(t, env, "inbox5-other@acme.test", "Other User", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "w5-inbox", "W5 Inbox", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// Insert 55 notifications so the oldest item is outside the 50-item first page.
	baseTime := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	var oldestID string
	for i := 0; i < 55; i++ {
		nid := ids.New()
		if i == 0 {
			oldestID = nid
		}
		ts := baseTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano)
		payload, _ := json.Marshal(map[string]any{
			"page_title": fmt.Sprintf("Doc %02d", i),
			"snippet":    fmt.Sprintf("Deep link snippet %02d", i),
		})
		if _, err := env.store.Writer().ExecContext(ctx, `
			INSERT INTO notification (id, workspace_id, user_id, type, actor_id, is_mention, payload, created_at)
			VALUES (?, ?, ?, 'mention', ?, 1, ?, ?);`,
			nid, ws.ID, owner.ID, owner.ID, string(payload), ts); err != nil {
			t.Fatalf("insert notification %d: %v", i, err)
		}
	}

	// HTML deep link to page-2 item renders its preview, has-selection class, back button, and sr-only unread cue.
	rec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/inbox?item="+oldestID, ownerCookies, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET inbox deep link: got %d", rec.Code)
	}
	html := rec.Body.String()
	for _, want := range []string{
		`class="inbox-shell has-selection"`,
		`id="inbox-back-btn"`,
		`Deep link snippet 00`,
		`Doc 00`,
		`<span class="sr-only">Unread: </span>`,
		`aria-controls="inbox-list"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("inbox deep link HTML missing %q", want)
		}
	}

	// API deep link also resolves item outside limit=5 first page.
	apiRec := doAuthedJSON(env, http.MethodGet, base+"/api/v1/notifications?workspace_id="+ws.ID+"&limit=5&item="+oldestID, ownerCookies, "", nil)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/notifications deep link: got %d body=%s", apiRec.Code, apiRec.Body.String())
	}
	var payload struct {
		Items    []map[string]any `json:"items"`
		Selected map[string]any   `json:"selected"`
	}
	if err := json.Unmarshal(apiRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode notifications response: %v", err)
	}
	if len(payload.Items) != 5 {
		t.Fatalf("expected 5 items on first page, got %d", len(payload.Items))
	}
	if payload.Selected == nil || payload.Selected["id"] != oldestID {
		t.Fatalf("expected selected=%s outside first page, got %#v", oldestID, payload.Selected)
	}

	// Another user cannot resolve owner's notification via deep link.
	otherRec := doAuthedJSON(env, http.MethodGet, base+"/api/v1/notifications?limit=5&item="+oldestID, otherCookies, "", nil)
	if otherRec.Code == http.StatusOK && strings.Contains(otherRec.Body.String(), "Deep link snippet 00") {
		t.Fatalf("cross-user deep link leaked notification snippet")
	}

	// Without explicit ?item=, has-selection is NOT set on .inbox-shell so <=1024px opens on list.
	listRec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/inbox", ownerCookies, "", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET inbox list: got %d", listRec.Code)
	}
	if strings.Contains(listRec.Body.String(), `class="inbox-shell has-selection"`) {
		t.Fatalf("expected inbox without ?item= not to set has-selection")
	}
}

func TestWave5AccessibilityAndEditorContracts(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "a11y-owner@acme.test", "A11y Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "w5-a11y", "W5 A11y", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	pgRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", ownerCookies, ownerCSRF, map[string]any{
		"workspace_id": ws.ID,
		"title":        "A11y Spec",
	})
	if pgRec.Code != http.StatusCreated {
		t.Fatalf("create page: got %d body=%s", pgRec.Code, pgRec.Body.String())
	}
	var created struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	_ = json.Unmarshal(pgRec.Body.Bytes(), &created)
	pageID := created.Page.ID

	todoID := ids.New()
	opsRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pageID+"/ops", ownerCookies, ownerCSRF, map[string]any{
		"base_version": 1,
		"atomic":       true,
		"ops": []map[string]any{
			{"op_id": ids.New(), "op": "insert", "client_block_id": ids.New(), "type": "heading", "props": map[string]any{"level": 1, "text": []map[string]any{{"t": "text", "v": "Major Section"}}}},
			{"op_id": ids.New(), "op": "insert", "client_block_id": todoID, "type": "todo", "props": map[string]any{"checked": false, "text": []map[string]any{{"t": "text", "v": "Ship WCAG fixes"}}}},
			{"op_id": ids.New(), "op": "insert", "client_block_id": ids.New(), "type": "code", "props": map[string]any{"language": "go", "code": "fmt.Println()"}},
			{"op_id": ids.New(), "op": "insert", "client_block_id": ids.New(), "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "mention", "id": owner.ID, "v": "@A11y Owner"}}}},
		},
	})
	if opsRec.Code != http.StatusOK {
		t.Fatalf("insert blocks: got %d body=%s", opsRec.Code, opsRec.Body.String())
	}

	pageRec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pageID, ownerCookies, "", "")
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET page: got %d", pageRec.Code)
	}
	html := pageRec.Body.String()

	// FE-16 / FE-A2: Single <h1> (#page-title-h1), H1 block renders <h2 class="doc-h1", headings lack role="textbox".
	if strings.Count(html, "<h1 ") != 1 {
		t.Errorf("expected exactly one <h1> on page, found %d", strings.Count(html, "<h1 "))
	}
	if !strings.Contains(html, `<h2 class="doc-h1 block-editable"`) {
		t.Errorf("expected Heading 1 block to render as <h2 class=\"doc-h1 block-editable\"")
	}
	if strings.Contains(html, `doc-h1 block-editable" data-field="text" spellcheck="false" role="textbox"`) {
		t.Errorf("heading block must not carry role=\"textbox\"")
	}

	// FE-17: Server-rendered mention carries contenteditable="false".
	if !strings.Contains(html, fmt.Sprintf(`<span data-mention data-user-id="%s" contenteditable="false">@A11y Owner</span>`, strings.ToLower(owner.ID))) {
		t.Errorf("expected atomic SSR mention with contenteditable=\"false\"")
	}

	// FE-A4: Todo checkbox labelled by its item text span.
	if !strings.Contains(html, fmt.Sprintf(`aria-labelledby="todo-txt-%s"`, todoID)) || !strings.Contains(html, fmt.Sprintf(`id="todo-txt-%s"`, todoID)) {
		t.Errorf("expected todo checkbox aria-labelledby to reference todo-txt-%s", todoID)
	}

	// FE-A8: Editable code block language selector is a focusable <button> whose aria-label includes visible text (WCAG 2.5.3).
	if !strings.Contains(html, `<button class="code-lang" type="button" aria-label="go, change code language">go</button>`) {
		t.Errorf("expected keyboard-accessible <button class=\"code-lang\"> with label-in-name")
	}

	// FE-A3: Quick Find combobox attributes.
	for _, want := range []string{`role="combobox"`, `aria-controls="qf-results"`, `aria-autocomplete="list"`} {
		if !strings.Contains(html, want) {
			t.Errorf("Quick Find missing %q", want)
		}
	}

	// FE-A6: Tab sets carry aria-controls and roving tabindex.
	for _, want := range []string{
		`aria-controls="drawer-panel-comments"`,
		`aria-controls="drawer-panel-backlinks"`,
		`aria-controls="share-tab-share"`,
		`aria-controls="share-tab-publish"`,
		`tabindex="-1"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("tab pattern missing %q", want)
		}
	}

	// Verify static CSS/source contracts for FE-04/05/13/14 and FE-A7.
	cssBytes, err := os.ReadFile(filepath.Join("..", "..", "web", "static", "app.css"))
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(cssBytes)
	for _, want := range []string{
		`@media (prefers-color-scheme: dark)`,
		`[data-theme="system"]`,
		`body.drawer-open .toast`,
		`.inbox-shell.has-selection .inbox-preview-pane`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css missing %q", want)
		}
	}
}
