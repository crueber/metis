package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestUIWave1TrashWorkspaceAndShareLinkControls(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "ui1-alice@acme.test", "Alice UI1", "CorrectHorseBattery1!")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "ui1-bob@acme.test", "Bob UI1", "CorrectHorseBattery2!")

	ws, err := env.store.CreateWorkspace(ctx, "ui1-ws", "UI1 Workspace", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', datetime('now'), datetime('now'));`,
		ids.New(), ws.ID, bob.ID,
	); err != nil {
		t.Fatalf("insert member: %v", err)
	}

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Trashed Spec",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	// Verify Share modal exposes role/expiry/password inputs and sidebar exposes Trash & + New workspace
	reqPg := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg.ID, nil)
	for _, c := range aliceCookies {
		reqPg.AddCookie(c)
	}
	recPg := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recPg, reqPg)
	if recPg.Code != http.StatusOK {
		t.Fatalf("GET page got %d", recPg.Code)
	}
	pgHTML := recPg.Body.String()
	for _, want := range []string{`href="/w/` + ws.Slug + `/trash"`, `id="btn-new-workspace"`, `id="new-ws-modal"`, `id="share-link-role"`, `id="share-link-expiry"`, `id="share-link-password"`} {
		if !strings.Contains(pgHTML, want) {
			t.Errorf("page HTML missing %s", want)
		}
	}

	// Soft-delete pg -> Alice sees it in Trash, Bob (no delete permission on Alice's private doc) does NOT.
	if err := env.store.DeletePageSoft(ctx, ws.ID, pg.ID, alice.ID, time.Now().UTC()); err != nil {
		t.Fatalf("DeletePageSoft: %v", err)
	}

	reqTrashBob := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/trash", nil)
	for _, c := range bobCookies {
		reqTrashBob.AddCookie(c)
	}
	recTrashBob := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recTrashBob, reqTrashBob)
	if recTrashBob.Code != http.StatusOK || strings.Contains(recTrashBob.Body.String(), "Trashed Spec") {
		t.Fatalf("bob trash leaked private page: code=%d", recTrashBob.Code)
	}

	// Bob cannot POST restore (404 per B6)
	reqRestoreBob := httptest.NewRequest(http.MethodPost, base+"/w/"+ws.Slug+"/trash/"+pg.ID+"/restore", strings.NewReader("csrf_token="+bobCSRF))
	reqRestoreBob.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqRestoreBob.Header.Set("Origin", base)
	for _, c := range bobCookies {
		reqRestoreBob.AddCookie(c)
	}
	recRestoreBob := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recRestoreBob, reqRestoreBob)
	if recRestoreBob.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for bob restore, got %d", recRestoreBob.Code)
	}

	// Alice sees Trashed Spec and restores it via SSR POST
	reqTrashAlice := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/trash", nil)
	for _, c := range aliceCookies {
		reqTrashAlice.AddCookie(c)
	}
	recTrashAlice := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recTrashAlice, reqTrashAlice)
	if recTrashAlice.Code != http.StatusOK || !strings.Contains(recTrashAlice.Body.String(), "Trashed Spec") {
		t.Fatalf("alice trash missing Trashed Spec: code=%d", recTrashAlice.Code)
	}

	reqRestoreAlice := httptest.NewRequest(http.MethodPost, base+"/w/"+ws.Slug+"/trash/"+pg.ID+"/restore", strings.NewReader("csrf_token="+aliceCSRF))
	reqRestoreAlice.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqRestoreAlice.Header.Set("Origin", base)
	for _, c := range aliceCookies {
		reqRestoreAlice.AddCookie(c)
	}
	recRestoreAlice := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recRestoreAlice, reqRestoreAlice)
	if recRestoreAlice.Code != http.StatusSeeOther {
		t.Fatalf("alice restore got %d: %s", recRestoreAlice.Code, recRestoreAlice.Body.String())
	}
	reloaded, err := env.store.GetPageByID(ctx, ws.ID, pg.ID)
	if err != nil || reloaded.DeletedAt != nil {
		t.Fatalf("expected restored live page, got deleted=%v err=%v", reloaded.DeletedAt, err)
	}
}
