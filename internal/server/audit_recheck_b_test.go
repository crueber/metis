package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestAuditRecheckBRuntimeValidationAndACL(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "recheckb-alice@acme.test", "Alice B", "CorrectHorseBattery1!")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "recheckb-bob@acme.test", "Bob B", "CorrectHorseBattery1!")

	ws, err := env.store.CreateWorkspace(ctx, "recheckb-ws", "Recheck B", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', datetime('now'), datetime('now'));`,
		ids.New(), ws.ID, bob.ID); err != nil {
		t.Fatalf("insert bob membership: %v", err)
	}
	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "eng-b", "Engineering B", "sage", "", "editor")
	if err != nil {
		t.Fatalf("CreateTeamspace: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &ts.ID,
		Title:       "Valid Page",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	// RUN-13: Comment thread with bogus block_id must return 422 invalid_anchor
	recBadAnchor := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/threads", aliceCookies, aliceCSRF, map[string]any{
		"block_id": "nonexistent-block-id",
		"body":     "Comment on ghost block",
	})
	if recBadAnchor.Code != http.StatusUnprocessableEntity {
		t.Fatalf("RUN-13 bogus block_id got %d, want 422: %s", recBadAnchor.Code, recBadAnchor.Body.String())
	}

	// RUN-15: Empty property name returns 422
	coll, _, err := env.store.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &ts.ID,
		Name:        "Tracker",
		RowIDPrefix: "TRK",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	recEmptyProp := doAuthedJSON(env, http.MethodPost, base+"/api/v1/collections/"+coll.ID+"/properties", aliceCookies, aliceCSRF, map[string]any{
		"name": "   ",
		"type": "text",
	})
	if recEmptyProp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("RUN-15 empty property name got %d, want 422: %s", recEmptyProp.Code, recEmptyProp.Body.String())
	}

	// RUN-16: Oversized titles (>255 runes) on page create, page patch, collection create, row create return 422
	longTitle := strings.Repeat("x", 256)
	recLongCreate := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", aliceCookies, aliceCSRF, map[string]any{
		"workspace_id": ws.ID,
		"teamspace_id": ts.ID,
		"title":        longTitle,
	})
	if recLongCreate.Code != http.StatusUnprocessableEntity {
		t.Fatalf("RUN-16 long page create title got %d, want 422: %s", recLongCreate.Code, recLongCreate.Body.String())
	}
	recLongPatch := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID, aliceCookies, aliceCSRF, map[string]any{
		"title": longTitle,
	})
	if recLongPatch.Code != http.StatusUnprocessableEntity {
		t.Fatalf("RUN-16 long page patch title got %d, want 422: %s", recLongPatch.Code, recLongPatch.Body.String())
	}
	recLongColl := doAuthedJSON(env, http.MethodPost, base+"/api/v1/collections", aliceCookies, aliceCSRF, map[string]any{
		"workspace_id": ws.ID,
		"teamspace_id": ts.ID,
		"title":        longTitle,
	})
	if recLongColl.Code != http.StatusUnprocessableEntity {
		t.Fatalf("RUN-16 long collection title got %d, want 422: %s", recLongColl.Code, recLongColl.Body.String())
	}
	recLongRow := doAuthedJSON(env, http.MethodPost, base+"/api/v1/collections/"+coll.ID+"/rows", aliceCookies, aliceCSRF, map[string]any{
		"title": longTitle,
	})
	if recLongRow.Code != http.StatusUnprocessableEntity {
		t.Fatalf("RUN-16 long row title got %d, want 422: %s", recLongRow.Code, recLongRow.Body.String())
	}

	// RUN-03 remainder: Share modal & grants JSON must use snake_case keys (no PascalCase ID/UserID/Role)
	recGrant := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/invite", aliceCookies, aliceCSRF, map[string]any{
		"email": bob.Email,
		"role":  "comment",
	})
	if recGrant.Code != http.StatusOK && recGrant.Code != http.StatusCreated {
		t.Fatalf("invite bob got %d: %s", recGrant.Code, recGrant.Body.String())
	}
	if strings.Contains(recGrant.Body.String(), `"UserID"`) || strings.Contains(recGrant.Body.String(), `"PageID"`) {
		t.Fatalf("share grant response leaked PascalCase fields: %s", recGrant.Body.String())
	}
	recShareGet := doAuthedJSON(env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/share", aliceCookies, aliceCSRF, nil)
	if recShareGet.Code != http.StatusOK {
		t.Fatalf("GET share got %d: %s", recShareGet.Code, recShareGet.Body.String())
	}
	if strings.Contains(recShareGet.Body.String(), `"UserID"`) || strings.Contains(recShareGet.Body.String(), `"DisplayName"`) {
		t.Fatalf("GET share response leaked PascalCase fields: %s", recShareGet.Body.String())
	}

	// Teamspace favorites preference persists and renders on workspace home
	recPref := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/me/preferences", bobCookies, bobCSRF, map[string]any{
		"favorite_teamspaces": []string{ts.ID},
	})
	if recPref.Code != http.StatusOK {
		t.Fatalf("PATCH favorite_teamspaces got %d: %s", recPref.Code, recPref.Body.String())
	}
	recHome := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/home", bobCookies, nil)
	if recHome.Code != http.StatusOK || !strings.Contains(recHome.Body.String(), "Engineering B") {
		t.Fatalf("home did not render favorited teamspace (status=%d)", recHome.Code)
	}

	// RUN-14: Trashed page PATCH & DELETE return 410 Gone for authorized owner, 403 for unauthorized member
	recDel := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/pages/"+pg.ID, aliceCookies, aliceCSRF, nil)
	if recDel.Code != http.StatusNoContent {
		t.Fatalf("initial DELETE got %d, want 204: %s", recDel.Code, recDel.Body.String())
	}
	recPatchTrashed := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID, aliceCookies, aliceCSRF, map[string]any{
		"title": "Edit Trashed",
	})
	if recPatchTrashed.Code != http.StatusGone {
		t.Fatalf("RUN-14 PATCH trashed page got %d, want 410: %s", recPatchTrashed.Code, recPatchTrashed.Body.String())
	}
	recDelTrashed := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/pages/"+pg.ID, aliceCookies, aliceCSRF, nil)
	if recDelTrashed.Code != http.StatusGone {
		t.Fatalf("RUN-14 DELETE trashed page got %d, want 410: %s", recDelTrashed.Code, recDelTrashed.Body.String())
	}
	// Bob (only comment grant) must still get 403 on DELETE trashed page
	recBobDelTrashed := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/pages/"+pg.ID, bobCookies, bobCSRF, nil)
	if recBobDelTrashed.Code != http.StatusForbidden {
		t.Fatalf("unauthorized DELETE trashed page got %d, want 403: %s", recBobDelTrashed.Code, recBobDelTrashed.Body.String())
	}

	// ARCH-01: Middleware fail-closed on HTML CapWorkspaceAdmin route for non-admin Bob
	recBobSettings := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/workspace", bobCookies, nil)
	if recBobSettings.Code != http.StatusForbidden {
		t.Fatalf("ARCH-01 non-admin GET /settings/workspace got %d, want 403", recBobSettings.Code)
	}
}

func TestAuditRecheckBStreamingExportAndAuditRetention(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	alice, _, _ := loginTestUser(t, env, "recheckb-exp@acme.test", "Alice Export", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "recheckb-exp-ws", "Export WS", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := env.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID: ws.ID,
			Title:       "Export Page",
			CreatedBy:   alice.ID,
		}); err != nil {
			t.Fatalf("CreatePage: %v", err)
		}
	}

	// Streaming export succeeds within row cap and returns ErrExportTooLarge when cap exceeded
	var buf bytes.Buffer
	pages, _, err := env.store.StreamWorkspaceExportJSON(ctx, ws.ID, &buf, 100)
	if err != nil {
		t.Fatalf("StreamWorkspaceExportJSON within budget: %v", err)
	}
	if len(pages) < 3 || !json.Valid(buf.Bytes()) {
		t.Fatalf("invalid streamed export JSON: pages=%d valid=%v", len(pages), json.Valid(buf.Bytes()))
	}
	buf.Reset()
	if _, _, err := env.store.StreamWorkspaceExportJSON(ctx, ws.ID, &buf, 2); err != store.ErrExportTooLarge {
		t.Fatalf("expected ErrExportTooLarge for tight row budget, got %v", err)
	}

	// Audit retention: prune old (>365d), pseudonymize mid-aged (>90d), keep recent, and preserve verifiable SHA-256 chain
	now := time.Now().UTC()
	for _, tc := range []struct {
		action string
		at     time.Time
		ip     string
	}{
		{"old_event", now.AddDate(0, 0, -400), "198.51.100.1"},
		{"mid_event", now.AddDate(0, 0, -120), "198.51.100.2"},
		{"new_event", now.Add(-time.Hour), "198.51.100.3"},
	} {
		if _, err := env.store.AppendAuditEvent(ctx, nil, store.AuditEventInput{
			WorkspaceID: ws.ID,
			ActorID:     alice.ID,
			ActorKind:   "user",
			Action:      tc.action,
			TargetType:  "workspace",
			TargetID:    ws.ID,
			Outcome:     "allow",
			IP:          tc.ip,
			UserAgent:   "TestAgent/1.0",
			CreatedAt:   tc.at,
		}); err != nil {
			t.Fatalf("AppendAuditEvent(%s): %v", tc.action, err)
		}
	}

	retRes, err := env.store.PruneAndPseudonymizeAuditEvents(ctx, now.AddDate(0, 0, -90), now.AddDate(0, 0, -365))
	if err != nil {
		t.Fatalf("PruneAndPseudonymizeAuditEvents: %v", err)
	}
	if retRes.Pruned < 1 || retRes.Pseudonymized < 1 {
		t.Fatalf("expected pruned>=1 and pseudo>=1, got pruned=%d pseudo=%d", retRes.Pruned, retRes.Pseudonymized)
	}
	if _, err := env.store.VerifyAuditChain(ctx); err != nil {
		t.Fatalf("VerifyAuditChain failed after retention re-seal: %v", err)
	}
}
