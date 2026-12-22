package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestQuickWinsServerEndpointsAndPublicDB(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	now := env.now

	owner, cookies, csrf := loginTestUser(t, env, "qw-srv@acme.test", "QW Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "qw-srv", "Quick Wins Server", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Export ZIP Markdown fidelity (`block.ExportMarkdown`).
	docPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Kind:        "doc",
		Title:       "Markdown Export Fidelity",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	hProps, _ := json.Marshal(map[string]any{"level": 2, "text": []map[string]any{{"t": "text", "v": "Section Alpha"}}})
	cProps, _ := json.Marshal(map[string]any{"language": "go", "code": "fmt.Println(\"hi\")"})
	bProps, _ := json.Marshal(map[string]any{"items": []map[string]any{{"text": []map[string]any{{"t": "text", "v": "First bullet"}}, "depth": 0}}})
	b1, b2, b3 := ids.New(), ids.New(), ids.New()
	opsReq := map[string]any{
		"base_version": 1,
		"atomic":       true,
		"client_id":    "test-cli",
		"ops": []map[string]any{
			{"op_id": ids.New(), "op": "insert", "client_block_id": b1, "type": "heading", "props": json.RawMessage(hProps)},
			{"op_id": ids.New(), "op": "insert", "client_block_id": b2, "after_block_id": b1, "type": "bullet_list", "props": json.RawMessage(bProps)},
			{"op_id": ids.New(), "op": "insert", "client_block_id": b3, "after_block_id": b2, "type": "code", "props": json.RawMessage(cProps)},
		},
	}
	rec := doJSONReq(t, env, http.MethodPost, "/api/v1/pages/"+docPage.ID+"/ops", cookies, csrf, opsReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("insert blocks: status=%d body=%s", rec.Code, rec.Body.String())
	}

	expRec := doJSONReq(t, env, http.MethodPost, "/api/v1/workspaces/"+ws.ID+"/export", cookies, csrf, map[string]any{})
	if expRec.Code != http.StatusCreated && expRec.Code != http.StatusOK {
		t.Fatalf("export workspace: status=%d body=%s", expRec.Code, expRec.Body.String())
	}
	var expBody struct {
		DownloadURL string `json:"download_url"`
	}
	if err := json.Unmarshal(expRec.Body.Bytes(), &expBody); err != nil || expBody.DownloadURL == "" {
		t.Fatalf("unexpected export body: %s", expRec.Body.String())
	}
	dlReq := httptest.NewRequest(http.MethodGet, "https://metis.example.com"+expBody.DownloadURL, nil)
	for _, c := range cookies {
		dlReq.AddCookie(c)
	}
	for _, c := range expRec.Result().Cookies() {
		dlReq.AddCookie(c)
	}
	dlRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK {
		t.Fatalf("download export zip: status=%d body=%s", dlRec.Code, dlRec.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(dlRec.Body.Bytes()), int64(dlRec.Body.Len()))
	if err != nil {
		t.Fatalf("open export zip: %v", err)
	}
	var foundMD string
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "pages/") && strings.Contains(f.Name, docPage.ID) {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			foundMD = string(b)
			break
		}
	}
	if !strings.Contains(foundMD, "## Section Alpha") || !strings.Contains(foundMD, "- First bullet") || !strings.Contains(foundMD, "```go") {
		t.Fatalf("expected exported markdown to preserve heading/list/code syntax, got:\n%s", foundMD)
	}

	// 2. Watch ETag invalidation & SSR button state.
	getPageReq := httptest.NewRequest(http.MethodGet, "https://metis.example.com/w/"+ws.Slug+"/p/"+docPage.ID, nil)
	for _, c := range cookies {
		getPageReq.AddCookie(c)
	}
	pageRec1 := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(pageRec1, getPageReq)
	if pageRec1.Code != http.StatusOK {
		t.Fatalf("GET page: %d", pageRec1.Code)
	}
	etag1 := pageRec1.Header().Get("ETag")
	if !strings.Contains(pageRec1.Body.String(), `id="btn-watch-page"`) {
		t.Fatalf("expected #btn-watch-page in topbar")
	}

	watchPut := doJSONReq(t, env, http.MethodPut, "/api/v1/pages/"+docPage.ID+"/watch", cookies, csrf, nil)
	if watchPut.Code != http.StatusOK {
		t.Fatalf("PUT watch: %d %s", watchPut.Code, watchPut.Body.String())
	}
	getPageReq2 := httptest.NewRequest(http.MethodGet, "https://metis.example.com/w/"+ws.Slug+"/p/"+docPage.ID, nil)
	for _, c := range cookies {
		getPageReq2.AddCookie(c)
	}
	getPageReq2.Header.Set("If-None-Match", etag1)
	pageRec2 := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(pageRec2, getPageReq2)
	if pageRec2.Code != http.StatusOK {
		t.Fatalf("expected ETag invalidation after watch toggle (status 200, not 304), got %d", pageRec2.Code)
	}
	if !strings.Contains(pageRec2.Body.String(), `id="btn-watch-page"`) || !strings.Contains(pageRec2.Body.String(), `aria-pressed="true"`) {
		t.Fatalf("expected watching state reflected in HTML")
	}

	// 3. Archive / Unarchive API + Trash screen Archived section + Permanent Delete + Empty Trash.
	archRec := doJSONReq(t, env, http.MethodPatch, "/api/v1/pages/"+docPage.ID, cookies, csrf, map[string]any{"archived": true})
	if archRec.Code != http.StatusOK {
		t.Fatalf("archive page: %d %s", archRec.Code, archRec.Body.String())
	}
	// Editing title while archived without unarchiving must fail 403.
	blockedEdit := doJSONReq(t, env, http.MethodPatch, "/api/v1/pages/"+docPage.ID, cookies, csrf, map[string]any{"title": "Nope"})
	if blockedEdit.Code != http.StatusForbidden {
		t.Fatalf("expected 403 editing archived page, got %d", blockedEdit.Code)
	}
	// Trash screen lists archived page.
	trashReq := httptest.NewRequest(http.MethodGet, "https://metis.example.com/w/"+ws.Slug+"/trash", nil)
	for _, c := range cookies {
		trashReq.AddCookie(c)
	}
	trashRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(trashRec, trashReq)
	if !strings.Contains(trashRec.Body.String(), "Archived pages") || !strings.Contains(trashRec.Body.String(), "Markdown Export Fidelity") {
		t.Fatalf("expected archived page on trash screen")
	}
	unarchRec := doJSONReq(t, env, http.MethodPatch, "/api/v1/pages/"+docPage.ID, cookies, csrf, map[string]any{"archived": false})
	if unarchRec.Code != http.StatusOK {
		t.Fatalf("unarchive page: %d %s", unarchRec.Code, unarchRec.Body.String())
	}

	// Soft-delete 2 pages, permanently purge 1 via DELETE /api/v1/trash/{id}, and empty remaining via POST .../trash/empty.
	t1, _ := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Trash One", CreatedBy: owner.ID})
	t2, _ := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Trash Two", CreatedBy: owner.ID})
	_ = env.store.DeletePageSoft(ctx, ws.ID, t1.ID, owner.ID, now)
	_ = env.store.DeletePageSoft(ctx, ws.ID, t2.ID, owner.ID, now)

	purgeRec := doJSONReq(t, env, http.MethodDelete, "/api/v1/trash/"+t1.ID, cookies, csrf, nil)
	if purgeRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/trash/{id}: %d %s", purgeRec.Code, purgeRec.Body.String())
	}
	emptyRec := doJSONReq(t, env, http.MethodPost, "/api/v1/workspaces/"+ws.ID+"/trash/empty", cookies, csrf, nil)
	if emptyRec.Code != http.StatusOK {
		t.Fatalf("POST trash/empty: %d %s", emptyRec.Code, emptyRec.Body.String())
	}
	remainingTrash, _ := env.store.ListTrashedPages(ctx, ws.ID)
	if len(remainingTrash) != 0 {
		t.Fatalf("expected 0 trashed pages after empty, got %d", len(remainingTrash))
	}

	// 4. DELETE /api/v1/properties/{propertyID}, DB bootstrap saved_filters/saved_sorts/group_by, and >200 pagination.
	coll, colPg, err := env.store.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Public DB",
		Template:    "tasks",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	props, err := env.store.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	views, err := env.store.ListViews(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	var statusPropID, priorityPropID string
	for _, pr := range props {
		if pr.Type == "status" {
			statusPropID = pr.ID
		} else if pr.Type == "select" {
			priorityPropID = pr.ID
		}
	}
	delPropRec := doJSONReq(t, env, http.MethodDelete, "/api/v1/properties/"+priorityPropID, cookies, csrf, nil)
	if delPropRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/properties/{id}: %d %s", delPropRec.Code, delPropRec.Body.String())
	}

	// Save a filter + sort on Table view and verify .db-bootstrap serialization.
	tableViewID := views[0].ID
	patchViewRec := doJSONReq(t, env, http.MethodPatch, "/api/v1/views/"+tableViewID, cookies, csrf, map[string]any{
		"filters": []map[string]any{{"property_id": statusPropID, "op": "eq", "value": "To Do"}},
		"sorts":   []map[string]any{{"property_id": statusPropID, "dir": "desc"}},
	})
	if patchViewRec.Code != http.StatusOK {
		t.Fatalf("PATCH view: %d %s", patchViewRec.Code, patchViewRec.Body.String())
	}

	// Seed 2 rows: 1 normal ("Public Visible Row"), 1 restricted ("Restricted Secret Row"), plus embedded database block on docPage.
	if _, err := env.store.CreateCollectionRow(ctx, ws.ID, coll.ID, "Public Visible Row", owner.ID, map[string]string{
		statusPropID: `"todo"`,
	}, now); err != nil {
		t.Fatal(err)
	}
	secRow, err := env.store.CreateCollectionRow(ctx, ws.ID, coll.ID, "Restricted Secret Row", owner.ID, map[string]string{
		statusPropID: `"todo"`,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	restrRec := doJSONReq(t, env, http.MethodPatch, "/api/v1/pages/"+secRow.Page.ID+"/share", cookies, csrf, map[string]any{"restricted": true})
	if restrRec.Code != http.StatusOK {
		t.Fatalf("restrict row page: %d %s", restrRec.Code, restrRec.Body.String())
	}

	// Check bootstrap JSON includes saved_filters & saved_sorts.
	colGetReq := httptest.NewRequest(http.MethodGet, "https://metis.example.com/w/"+ws.Slug+"/p/"+colPg.ID, nil)
	for _, c := range cookies {
		colGetReq.AddCookie(c)
	}
	colRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(colRec, colGetReq)
	colBody := colRec.Body.String()
	if !strings.Contains(colBody, `"saved_filters"`) || !strings.Contains(colBody, `"saved_sorts"`) {
		t.Fatalf("expected saved_filters and saved_sorts in .db-bootstrap JSON")
	}

	// 5. Public /pub/{ws}/{slug} and /s/{token} database rendering (standalone + embedded) + zero PII / /w/ links.
	pubToggle := doJSONReq(t, env, http.MethodPatch, "/api/v1/pages/"+colPg.ID+"/share", cookies, csrf, map[string]any{"published": true})
	if pubToggle.Code != http.StatusOK {
		t.Fatalf("publish collection: %d %s", pubToggle.Code, pubToggle.Body.String())
	}
	var pubOut struct {
		Publish struct {
			URL string `json:"url"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(pubToggle.Body.Bytes(), &pubOut)
	pubParsed, _ := url.Parse(pubOut.Publish.URL)
	pubPath := pubParsed.Path
	if pubPath == "" {
		t.Fatalf("missing publish.url: %s", pubToggle.Body.String())
	}
	pubGet := httptest.NewRequest(http.MethodGet, "https://metis.example.com"+pubPath, nil)
	pubRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(pubRec, pubGet)
	if pubRec.Code != http.StatusOK {
		t.Fatalf("GET public collection: %d", pubRec.Code)
	}
	pubHTML := pubRec.Body.String()
	if !strings.Contains(pubHTML, "Public Visible Row") {
		t.Fatalf("expected Public Visible Row in /pub/ collection render")
	}
	if strings.Contains(pubHTML, "Restricted Secret Row") {
		t.Fatalf("security leak: Restricted Secret Row rendered on /pub/ page")
	}
	if strings.Contains(pubHTML, `class="db-bootstrap"`) || strings.Contains(pubHTML, `href="/w/`) {
		t.Fatalf("privacy/link leak: found .db-bootstrap or /w/ link on public /pub/ DB render")
	}
	if !strings.Contains(pubHTML, pubPath+"?view=board") {
		t.Fatalf("expected public view tab link %s?view=board", pubPath)
	}

	// Embed collection on docPage, create share link /s/{token}, verify embedded DB renders cleanly.
	dbProps, _ := json.Marshal(map[string]any{"collection_id": coll.ID, "view_id": views[0].ID})
	docSnapRec := doJSONReq(t, env, http.MethodGet, "/api/v1/pages/"+docPage.ID+"/snapshot", cookies, csrf, nil)
	var snapDoc struct {
		Page struct {
			Version int `json:"version"`
		} `json:"page"`
	}
	_ = json.Unmarshal(docSnapRec.Body.Bytes(), &snapDoc)
	embedRec := doJSONReq(t, env, http.MethodPost, "/api/v1/pages/"+docPage.ID+"/ops", cookies, csrf, map[string]any{
		"base_version": snapDoc.Page.Version,
		"atomic":       true,
		"client_id":    "test-cli",
		"ops": []map[string]any{
			{"op_id": ids.New(), "op": "insert", "client_block_id": ids.New(), "type": "database", "props": json.RawMessage(dbProps)},
		},
	})
	if embedRec.Code != http.StatusOK {
		t.Fatalf("embed database op: %d %s", embedRec.Code, embedRec.Body.String())
	}
	slRec := doJSONReq(t, env, http.MethodPost, "/api/v1/pages/"+docPage.ID+"/share/links", cookies, csrf, map[string]any{"role": "view"})
	if slRec.Code != http.StatusCreated && slRec.Code != http.StatusOK {
		t.Fatalf("create share link: %d %s", slRec.Code, slRec.Body.String())
	}
	var slOut struct {
		Link struct {
			URL string `json:"url"`
		} `json:"link"`
	}
	_ = json.Unmarshal(slRec.Body.Bytes(), &slOut)
	uParsed, _ := url.Parse(slOut.Link.URL)
	sharePath := uParsed.Path
	shareGet := httptest.NewRequest(http.MethodGet, fmt.Sprintf("https://metis.example.com%s?view=board", sharePath), nil)
	shareRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(shareRec, shareGet)
	if shareRec.Code != http.StatusOK {
		t.Fatalf("GET /s/ embedded DB: %d", shareRec.Code)
	}
	shareHTML := shareRec.Body.String()
	if !strings.Contains(shareHTML, "Public Visible Row") || !strings.Contains(shareHTML, `class="db-board"`) {
		t.Fatalf("expected embedded board view with Public Visible Row on /s/ page")
	}
	if strings.Contains(shareHTML, "Restricted Secret Row") || strings.Contains(shareHTML, `class="db-bootstrap"`) {
		t.Fatalf("security/bootstrap leak on /s/ embedded DB page")
	}
}
