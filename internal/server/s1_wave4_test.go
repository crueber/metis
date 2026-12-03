package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

// FE-02 & FE-03:
//   - Quick Find renders standard Title only / Last 30 Days chips without teamspace branding.
//   - SSR page HTML must omit contenteditable attributes so no-JS browsers render strictly read-only.
func TestS1QuickFindNoJSReadOnlyAndSearch(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "s1fe-owner@example.com", "FE Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "s1fe-ws", "S1 FE WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	engPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Helios Runbook",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Add a paragraph block so we can verify blocks also omit SSR contenteditable.
	batchBody, _ := json.Marshal(map[string]any{
		"base_version": engPg.Version,
		"atomic":       true,
		"ops": []map[string]any{
			{"op_id": ids.New(), "op": "insert", "client_block_id": ids.New(), "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Server rendered content"}}}},
		},
	})
	recOps := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+engPg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, batchBody)
	if recOps.Code != http.StatusOK {
		t.Fatalf("POST ops got %d: %s", recOps.Code, recOps.Body.String())
	}

	recPage := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+engPg.ID, cookies, nil)
	if recPage.Code != http.StatusOK {
		t.Fatalf("GET page got %d", recPage.Code)
	}
	html := recPage.Body.String()

	// FE-02: SSR HTML must be read-only without JS
	if strings.Contains(html, `contenteditable="plaintext-only"`) {
		t.Fatalf("FE-02 violation: SSR page HTML contains contenteditable=\"plaintext-only\"")
	}
	if !strings.Contains(html, "Read-only mode: editing requires JavaScript.") {
		t.Fatalf("FE-02: missing no-JS read-only notice")
	}
	if !strings.Contains(html, `data-editable-title="true"`) {
		t.Fatalf("FE-02: missing data-editable-title hook for JS progressive enhancement")
	}

	// Verify Quick Find omits legacy In: chip while /api/v1/search finds Helios Runbook
	if strings.Contains(html, `data-chip="in"`) {
		t.Fatalf("unexpected In: chip in Quick Find HTML")
	}
	if !strings.Contains(html, `data-chip="title"`) || !strings.Contains(html, `data-chip="recent"`) {
		t.Fatalf("expected standard Quick Find filter chips in HTML")
	}

	recSearch := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/search?workspace_id="+ws.ID+"&q=Helios", cookies, "", nil, nil)
	if recSearch.Code != http.StatusOK {
		t.Fatalf("GET search got %d: %s", recSearch.Code, recSearch.Body.String())
	}
	var searchOut struct {
		Results []struct {
			PageID string `json:"page_id"`
			Title  string `json:"title"`
		} `json:"results"`
	}
	if err := json.Unmarshal(recSearch.Body.Bytes(), &searchOut); err != nil {
		t.Fatal(err)
	}
	if len(searchOut.Results) != 1 || searchOut.Results[0].PageID != engPg.ID {
		t.Fatalf("FE-03: expected 1 search hit (%s), got %+v", engPg.ID, searchOut.Results)
	}
}
