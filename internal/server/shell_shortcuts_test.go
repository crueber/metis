package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func extractBootstrapData(t *testing.T, htmlBody string) view.BootstrapData {
	t.Helper()
	const marker = `<script type="application/json" id="page-bootstrap">`
	start := strings.Index(htmlBody, marker)
	if start == -1 {
		t.Fatalf("missing %s in response body", marker)
	}
	rest := htmlBody[start+len(marker):]
	end := strings.Index(rest, `</script>`)
	if end == -1 {
		t.Fatalf("missing closing </script> for page-bootstrap")
	}
	raw := strings.TrimSpace(rest[:end])
	var boot view.BootstrapData
	if err := json.Unmarshal([]byte(raw), &boot); err != nil {
		t.Fatalf("unmarshal page-bootstrap JSON (%s): %v", raw, err)
	}
	return boot
}

func TestBootstrapPageParentID(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "shortcuts-owner@example.com", "Shortcuts Owner", "strong-shortcuts-pass-123")
	ws, err := env.store.CreateWorkspace(ctx, "shortcuts-ws", "Shortcuts WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	rootPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Root Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("create root page: %v", err)
	}
	childPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &rootPage.ID,
		Title:        "Child Page",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("create child page: %v", err)
	}
	grandchildPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &childPage.ID,
		Title:        "Grandchild Page",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("create grandchild page: %v", err)
	}

	// Create a collection and a database row page to verify row pages report "".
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
	if err := json.Unmarshal(recColl.Body.Bytes(), &collResp); err != nil {
		t.Fatalf("unmarshal collection response: %v", err)
	}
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
	if err := json.Unmarshal(recRow.Body.Bytes(), &rowResp); err != nil || rowResp.Row.PageID == "" {
		t.Fatalf("unmarshal row response: %v (%s)", err, recRow.Body.String())
	}

	getBootstrap := func(path string) view.BootstrapData {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, base+path, nil)
		addCookies(req, cookies)
		rec := env.serve(req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: got %d (%s)", path, rec.Code, rec.Body.String())
		}
		return extractBootstrapData(t, rec.Body.String())
	}

	cases := []struct {
		name                   string
		path                   string
		wantPageParentID       string
		wantActiveParentPageID string
	}{
		{
			name:                   "home screen",
			path:                   "/w/" + ws.Slug + "/home",
			wantPageParentID:       "",
			wantActiveParentPageID: "",
		},
		{
			name:                   "inbox screen",
			path:                   "/w/" + ws.Slug + "/inbox",
			wantPageParentID:       "",
			wantActiveParentPageID: "",
		},
		{
			name:                   "root page",
			path:                   "/w/" + ws.Slug + "/p/" + rootPage.ID,
			wantPageParentID:       "",
			wantActiveParentPageID: rootPage.ID,
		},
		{
			name:                   "nested child page",
			path:                   "/w/" + ws.Slug + "/p/" + childPage.ID,
			wantPageParentID:       rootPage.ID,
			wantActiveParentPageID: childPage.ID,
		},
		{
			name:                   "grandchild page",
			path:                   "/w/" + ws.Slug + "/p/" + grandchildPage.ID,
			wantPageParentID:       childPage.ID,
			wantActiveParentPageID: grandchildPage.ID,
		},
		{
			name:                   "database row page",
			path:                   "/w/" + ws.Slug + "/p/" + rowResp.Row.PageID,
			wantPageParentID:       "",
			wantActiveParentPageID: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			boot := getBootstrap(tc.path)
			if boot.PageParentID != tc.wantPageParentID {
				t.Errorf("PageParentID = %q, want %q", boot.PageParentID, tc.wantPageParentID)
			}
			if boot.ActiveParentPageID != tc.wantActiveParentPageID {
				t.Errorf("ActiveParentPageID = %q, want %q", boot.ActiveParentPageID, tc.wantActiveParentPageID)
			}
		})
	}
}
