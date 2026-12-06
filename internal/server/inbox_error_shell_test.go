package server

import (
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

func TestWorkspaceErrorInShellAndPartialAndJSON(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "err-shell-owner@example.com", "Error Shell Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "err-shell", "Error Shell WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Trashed Target",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	delRec := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/pages/"+pg.ID, ownerCookies, ownerCSRF, nil)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE page: got %d body=%s", delRec.Code, delRec.Body.String())
	}

	deletedURL := base + "/w/" + ws.Slug + "/p/" + pg.ID
	missingURL := base + "/w/" + ws.Slug + "/p/missing_page_id"

	// 1. Deleted page full HTML shell (410 Gone)
	recGone := doAuthedForm(env, http.MethodGet, deletedURL, ownerCookies, nil)
	if recGone.Code != http.StatusGone {
		t.Fatalf("GET deleted page: got %d, want 410", recGone.Code)
	}
	goneHTML := recGone.Body.String()
	for _, want := range []string{`id="sidebar"`, "Page Deleted", "This page was moved to trash.", "Open Trash", "Back to Home", "/w/" + ws.Slug + "/trash"} {
		if !strings.Contains(goneHTML, want) {
			t.Errorf("410 full shell missing %q", want)
		}
	}

	// 2. Deleted page partial HTML (410 Gone)
	reqGonePartial := httptest.NewRequest(http.MethodGet, deletedURL, nil)
	reqGonePartial.Header.Set("X-Metis-Partial", "1")
	for _, c := range ownerCookies {
		reqGonePartial.AddCookie(c)
	}
	recGonePartial := env.serve(reqGonePartial)
	if recGonePartial.Code != http.StatusGone {
		t.Fatalf("GET deleted page partial: got %d, want 410", recGonePartial.Code)
	}
	gonePartialHTML := recGonePartial.Body.String()
	for _, want := range []string{`id="main-content"`, "Open Trash", "Back to Home"} {
		if !strings.Contains(gonePartialHTML, want) {
			t.Errorf("410 partial HTML missing %q", want)
		}
	}

	// 3. Missing page full HTML shell (404 Not Found)
	recNotFound := doAuthedForm(env, http.MethodGet, missingURL, ownerCookies, nil)
	if recNotFound.Code != http.StatusNotFound {
		t.Fatalf("GET missing page: got %d, want 404", recNotFound.Code)
	}
	notFoundHTML := recNotFound.Body.String()
	for _, want := range []string{`id="sidebar"`, "Not Found", "Page not found.", "Back to Home"} {
		if !strings.Contains(notFoundHTML, want) {
			t.Errorf("404 full shell missing %q", want)
		}
	}
	if strings.Contains(notFoundHTML, "Open Trash") {
		t.Errorf("404 full shell should not render Open Trash")
	}

	// 4. Missing page partial HTML (404 Not Found)
	reqNotFoundPartial := httptest.NewRequest(http.MethodGet, missingURL, nil)
	reqNotFoundPartial.Header.Set("X-Metis-Partial", "1")
	for _, c := range ownerCookies {
		reqNotFoundPartial.AddCookie(c)
	}
	recNotFoundPartial := env.serve(reqNotFoundPartial)
	if recNotFoundPartial.Code != http.StatusNotFound {
		t.Fatalf("GET missing page partial: got %d, want 404", recNotFoundPartial.Code)
	}
	notFoundPartialHTML := recNotFoundPartial.Body.String()
	if !strings.Contains(notFoundPartialHTML, `id="main-content"`) || !strings.Contains(notFoundPartialHTML, "Back to Home") || strings.Contains(notFoundPartialHTML, "Open Trash") {
		t.Errorf("404 partial HTML unexpected output: %s", notFoundPartialHTML)
	}

	// 5. Accept: application/json returns RFC 9457 Problem JSON for 410 and 404
	for _, tc := range []struct {
		url      string
		wantCode int
		wantType string
	}{
		{url: deletedURL, wantCode: http.StatusGone, wantType: "page_deleted"},
		{url: missingURL, wantCode: http.StatusNotFound, wantType: "not_found"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		req.Header.Set("Accept", "application/json")
		for _, c := range ownerCookies {
			req.AddCookie(c)
		}
		rec := env.serve(req)
		if rec.Code != tc.wantCode {
			t.Fatalf("JSON %s: got %d, want %d", tc.url, rec.Code, tc.wantCode)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/problem+json") {
			t.Errorf("JSON %s: Content-Type=%q, want application/problem+json", tc.url, ct)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("JSON %s unmarshal: %v", tc.url, err)
		}
		if body["code"] != tc.wantType {
			t.Errorf("JSON %s code=%v, want %q", tc.url, body["code"], tc.wantType)
		}
	}
}

func TestInboxTrashedMissingAndRestrictedPageTargets(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "inbox-def-owner@example.com", "Inbox Def Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "inbox-def", "Inbox Defense", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	trashedPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Secret Before Trash",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	trashedNotifID := ids.New()
	missingNotifID := ids.New()
	ts := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	payloadJSON, _ := json.Marshal(map[string]any{
		"page_title": "Secret Before Trash",
		"snippet":    "Confidential snippet",
		"block_id":   "b1",
	})
	for _, row := range []struct {
		id     string
		pageID string
	}{
		{id: trashedNotifID, pageID: trashedPg.ID},
		{id: missingNotifID, pageID: "nonexistent_page_id"},
	} {
		if _, err := env.store.Writer().ExecContext(ctx, `
			INSERT INTO notification (id, workspace_id, user_id, type, actor_id, page_id, is_mention, payload, created_at)
			VALUES (?, ?, ?, 'mention', ?, ?, 1, ?, ?);`,
			row.id, ws.ID, owner.ID, owner.ID, row.pageID, string(payloadJSON), ts); err != nil {
			t.Fatalf("insert notification %s: %v", row.id, err)
		}
	}

	delRec := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/pages/"+trashedPg.ID, ownerCookies, ownerCSRF, nil)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE trashedPg: got %d body=%s", delRec.Code, delRec.Body.String())
	}

	// Trashed page notification: HTML inbox?item=...
	recInbox := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/inbox?item="+trashedNotifID, ownerCookies, nil)
	if recInbox.Code != http.StatusOK {
		t.Fatalf("GET inbox trashed item: got %d", recInbox.Code)
	}
	inboxHTML := recInbox.Body.String()
	for _, want := range []string{"Deleted page", "This page was moved to trash."} {
		if !strings.Contains(inboxHTML, want) {
			t.Errorf("trashed inbox HTML missing %q", want)
		}
	}
	if strings.Contains(inboxHTML, "Open page") {
		t.Errorf("trashed inbox HTML should not render Open page link")
	}
	if strings.Contains(inboxHTML, "Confidential snippet") {
		t.Errorf("trashed inbox HTML leaked snippet")
	}

	// Trashed page notification: API JSON
	apiTrashed := doAuthedJSON(env, http.MethodGet, base+"/api/v1/notifications?workspace_id="+ws.ID+"&item="+trashedNotifID, ownerCookies, "", nil)
	if apiTrashed.Code != http.StatusOK {
		t.Fatalf("GET notifications trashed item: got %d", apiTrashed.Code)
	}
	var trashedResp struct {
		Selected struct {
			PageTitle    string `json:"page_title"`
			PageHref     string `json:"page_href"`
			BlockPreview string `json:"block_preview"`
		} `json:"selected"`
	}
	if err := json.Unmarshal(apiTrashed.Body.Bytes(), &trashedResp); err != nil {
		t.Fatalf("unmarshal trashed API response: %v", err)
	}
	if trashedResp.Selected.PageTitle != "Deleted page" || trashedResp.Selected.PageHref != "" || trashedResp.Selected.BlockPreview != "This page was moved to trash." {
		t.Fatalf("unexpected trashed selected view: %+v", trashedResp.Selected)
	}

	// Missing page notification: HTML + API JSON
	recMissing := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/inbox?item="+missingNotifID, ownerCookies, nil)
	if recMissing.Code != http.StatusOK {
		t.Fatalf("GET inbox missing item: got %d", recMissing.Code)
	}
	missingHTML := recMissing.Body.String()
	for _, want := range []string{"Deleted page", "This page is no longer available."} {
		if !strings.Contains(missingHTML, want) {
			t.Errorf("missing inbox HTML missing %q", want)
		}
	}
	if strings.Contains(missingHTML, "Open page") {
		t.Errorf("missing inbox HTML should not render Open page link")
	}

	// Restricted live page notification for a member without access:
	// hosted mode keeps page_href so the user can open Access Denied, while hiding title/snippet.
	member, memberCookies, _ := loginTestUser(t, env, "inbox-def-member@example.com", "Inbox Def Member", "CorrectHorseBattery1!")
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-12-01T10:00:00.000Z', '2026-12-01T10:00:00.000Z');`,
		ids.New(), ws.ID, member.ID); err != nil {
		t.Fatalf("insert member: %v", err)
	}
	restrPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Board Secret",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage restricted: %v", err)
	}
	restrTrue := true
	if _, err := env.store.UpdatePageShareSettings(ctx, ws.ID, restrPg.ID, nil, false, &restrTrue, nil, env.now); err != nil {
		t.Fatalf("UpdatePageShareSettings: %v", err)
	}
	restrNotifID := ids.New()
	if _, err := env.store.Writer().ExecContext(ctx, `
		INSERT INTO notification (id, workspace_id, user_id, type, actor_id, page_id, is_mention, payload, created_at)
		VALUES (?, ?, ?, 'mention', ?, ?, 1, ?, ?);`,
		restrNotifID, ws.ID, member.ID, owner.ID, restrPg.ID, string(payloadJSON), ts); err != nil {
		t.Fatalf("insert restricted notification: %v", err)
	}
	apiRestr := doAuthedJSON(env, http.MethodGet, base+"/api/v1/notifications?workspace_id="+ws.ID+"&item="+restrNotifID, memberCookies, "", nil)
	if apiRestr.Code != http.StatusOK {
		t.Fatalf("GET notifications restricted item: got %d body=%s", apiRestr.Code, apiRestr.Body.String())
	}
	var restrResp struct {
		Selected struct {
			PageTitle    string `json:"page_title"`
			PageHref     string `json:"page_href"`
			BlockPreview string `json:"block_preview"`
		} `json:"selected"`
	}
	if err := json.Unmarshal(apiRestr.Body.Bytes(), &restrResp); err != nil {
		t.Fatalf("unmarshal restricted API response: %v", err)
	}
	wantHref := "/w/" + ws.Slug + "/p/" + restrPg.ID + "#b-b1"
	if restrResp.Selected.PageTitle != "Restricted page" || restrResp.Selected.PageHref != wantHref || restrResp.Selected.BlockPreview != "Access to this page is restricted." {
		t.Fatalf("unexpected restricted selected view: %+v", restrResp.Selected)
	}
}
