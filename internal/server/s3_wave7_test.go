package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/store"
)

func TestWave7BackendPolishAndAuditLifecycle(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "w7-owner@acme.test", "W7 Owner", "CorrectHorseBattery1!")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "w7-member@acme.test", "W7 Member", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "w7-ws", "W7 Workspace", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	memID := ids.New()
	nowStr := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', ?, ?);`,
		memID, ws.ID, member.ID, nowStr, nowStr); err != nil {
		t.Fatalf("insert membership: %v", err)
	}
	memRec := store.Membership{ID: memID}
	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "eng", "Engineering", "accent", "", "editor")
	if err != nil {
		t.Fatalf("CreateTeamspace: %v", err)
	}

	// BE-40: CreatePage rejects invalid kind.
	if _, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Kind:        "invalid_kind",
		Title:       "Bad",
		CreatedBy:   owner.ID,
	}); err == nil {
		t.Fatalf("expected error for invalid page kind")
	}

	// Create teamspace page and publish it.
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &ts.ID,
		Title:       "Alpha Beta Guide",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	// BE-37: Publish -> unpublish -> republish reuses original slug and persists allow_index.
	pub1 := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", ownerCookies, ownerCSRF, map[string]any{
		"published":   true,
		"allow_index": false,
	})
	if pub1.Code != http.StatusOK {
		t.Fatalf("publish 1: got %d body=%s", pub1.Code, pub1.Body.String())
	}
	var pubResp1 struct {
		Publish struct {
			Slug       string `json:"slug"`
			AllowIndex bool   `json:"allow_index"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(pub1.Body.Bytes(), &pubResp1)
	origSlug := pubResp1.Publish.Slug
	if origSlug == "" {
		t.Fatalf("expected non-empty publish slug")
	}

	// BE-33: Unauthenticated legacy /p/{slug} redirects 301 to /pub/{origSlug} for published pages.
	legReq := httptest.NewRequest(http.MethodGet, base+"/p/"+pg.Slug, nil)
	legRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(legRec, legReq)
	if legRec.Code != http.StatusMovedPermanently || legRec.Header().Get("Location") != "/pub/"+origSlug {
		t.Fatalf("unauthenticated /p/%s: got %d loc=%q, want 301 /pub/%s", pg.Slug, legRec.Code, legRec.Header().Get("Location"), origSlug)
	}

	// Unpublish then republish with allow_index=true: must reuse origSlug and persist allow_index.
	_ = doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", ownerCookies, ownerCSRF, map[string]any{"published": false})
	pub2 := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", ownerCookies, ownerCSRF, map[string]any{
		"published":   true,
		"allow_index": true,
	})
	if pub2.Code != http.StatusOK {
		t.Fatalf("republish: got %d body=%s", pub2.Code, pub2.Body.String())
	}
	var pubResp2 struct {
		Publish struct {
			Slug       string `json:"slug"`
			AllowIndex bool   `json:"allow_index"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(pub2.Body.Bytes(), &pubResp2)
	if pubResp2.Publish.Slug != origSlug || !pubResp2.Publish.AllowIndex {
		t.Fatalf("republish slug=%q (want %q), allow_index=%v (want true)", pubResp2.Publish.Slug, origSlug, pubResp2.Publish.AllowIndex)
	}

	// BE-34: Setting page grant role="none" explicitly denies the user (200, never 500) and role="" removes the grant.
	grant, err := env.store.UpsertPageACL(ctx, ws.ID, pg.ID, member.ID, "edit", owner.ID, time.Now().UTC())
	if err != nil {
		t.Fatalf("UpsertPageACL: %v", err)
	}
	noneRec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share/grants/"+grant.ID, ownerCookies, ownerCSRF, map[string]any{
		"role": "none",
	})
	if noneRec.Code != http.StatusOK {
		t.Fatalf("PATCH grant role=none: got %d body=%s", noneRec.Code, noneRec.Body.String())
	}
	// Verify explicit deny blocks member even on an open teamspace page.
	deniedRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/threads", memberCookies, memberCSRF, map[string]any{
		"body": []map[string]any{{"t": "text", "v": "Should be denied"}},
	})
	if deniedRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 while explicit deny role=none is set, got %d body=%s", deniedRec.Code, deniedRec.Body.String())
	}
	// Clearing the grant restores teamspace access.
	clearRec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share/grants/"+grant.ID, ownerCookies, ownerCSRF, map[string]any{
		"role": "",
	})
	if clearRec.Code != http.StatusOK {
		t.Fatalf("PATCH grant role='': got %d body=%s", clearRec.Code, clearRec.Body.String())
	}

	// BE-36: Workspace admin can edit another member's comment (matching CanEdit affordance).
	thRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/threads", memberCookies, memberCSRF, map[string]any{
		"body": []map[string]any{{"t": "text", "v": "Member comment"}},
	})
	if thRec.Code != http.StatusCreated {
		t.Fatalf("create thread: got %d body=%s", thRec.Code, thRec.Body.String())
	}
	var thResp struct {
		Comment struct {
			ID string `json:"id"`
		} `json:"comment"`
	}
	_ = json.Unmarshal(thRec.Body.Bytes(), &thResp)
	editRec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/comments/"+thResp.Comment.ID, ownerCookies, ownerCSRF, map[string]any{
		"text": "Admin moderated comment",
	})
	if editRec.Code != http.StatusOK {
		t.Fatalf("admin EditComment: got %d body=%s", editRec.Code, editRec.Body.String())
	}

	// BE-38: Drawer fragment honors Accept: application/json and search highlights all terms + handles type=page.
	fragReq := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg.ID+"/comments", nil)
	fragReq.Header.Set("Accept", "application/json")
	for _, c := range ownerCookies {
		fragReq.AddCookie(c)
	}
	fragRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(fragRec, fragReq)
	if fragRec.Code != http.StatusOK || !strings.Contains(fragRec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("drawer fragment JSON: got %d ct=%q", fragRec.Code, fragRec.Header().Get("Content-Type"))
	}

	searchRec := doAuthedJSON(env, http.MethodGet, base+"/api/v1/search?workspace_id="+ws.ID+"&type=page&q=Alpha+Beta", ownerCookies, "", nil)
	if searchRec.Code != http.StatusOK {
		t.Fatalf("search type=page: got %d body=%s", searchRec.Code, searchRec.Body.String())
	}
	var searchResp struct {
		Results []struct {
			Snippet string `json:"snippet"`
		} `json:"results"`
	}
	_ = json.Unmarshal(searchRec.Body.Bytes(), &searchResp)
	if len(searchResp.Results) == 0 || !strings.Contains(searchResp.Results[0].Snippet, "<mark>Alpha</mark>") || !strings.Contains(searchResp.Results[0].Snippet, "<mark>Beta</mark>") {
		t.Fatalf("expected all query terms highlighted in search snippet: %+v", searchResp.Results)
	}

	// SEC-08: Empty-workspace auth audit events are stored under "system" and pass hash-chain verification.
	if _, err := env.store.AppendAuditEvent(ctx, nil, store.AuditEventInput{
		WorkspaceID: "",
		ActorKind:   "anonymous",
		Action:      "login_failed",
		TargetType:  "session",
		Outcome:     "deny",
	}); err != nil {
		t.Fatalf("AppendAuditEvent empty workspace: %v", err)
	}
	sysEvts, err := env.store.ListAuditEvents(ctx, store.SystemAuditWorkspaceID, 20, 0)
	if err != nil || len(sysEvts) == 0 {
		t.Fatalf("expected system-scoped audit events, got len=%d err=%v", len(sysEvts), err)
	}
	okChain, err := env.store.VerifyAuditChain(ctx)
	if err != nil || !okChain {
		t.Fatalf("VerifyAuditChain failed: ok=%v err=%v", okChain, err)
	}

	// Verify scheduled audit_digest and prune_tokens jobs execute cleanly.
	pool := jobs.NewPool(env.store, nil, jobs.Options{})
	if _, err := env.store.EnqueueJob(ctx, nil, jobs.KindAuditDigest, "{}", time.Now().UTC(), 1); err != nil {
		t.Fatalf("enqueue audit_digest: %v", err)
	}
	if _, err := env.store.EnqueueJob(ctx, nil, jobs.KindPruneTokens, "{}", time.Now().UTC(), 1); err != nil {
		t.Fatalf("enqueue prune_tokens: %v", err)
	}
	if _, err := pool.RunOnce(ctx, "w1"); err != nil {
		t.Fatalf("RunOnce audit_digest: %v", err)
	}
	if _, err := pool.RunOnce(ctx, "w1"); err != nil {
		t.Fatalf("RunOnce prune_tokens: %v", err)
	}

	// SEC-21: Role change bumps app_user.session_version in the same transaction.
	beforeUser, err := env.store.GetUserByID(ctx, member.ID)
	if err != nil {
		t.Fatalf("GetUserByID before: %v", err)
	}
	if _, err := env.store.UpdateMembershipRole(ctx, ws.ID, memRec.ID, "admin", time.Now().UTC()); err != nil {
		t.Fatalf("UpdateMembershipRole: %v", err)
	}
	afterUser, err := env.store.GetUserByID(ctx, member.ID)
	if err != nil {
		t.Fatalf("GetUserByID after: %v", err)
	}
	if afterUser.SessionVersion != beforeUser.SessionVersion+1 {
		t.Fatalf("expected session_version %d -> %d on role change, got %d", beforeUser.SessionVersion, beforeUser.SessionVersion+1, afterUser.SessionVersion)
	}

	// OPS-10 & SEC-16: Metrics include method label and collapse unmatched routes to "not_found".
	nfReq := httptest.NewRequest(http.MethodGet, base+"/random-unmatched-"+ids.New(), nil)
	nfRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(nfRec, nfReq)
	var mBuf bytes.Buffer
	if err := env.server.metrics.WritePrometheus(&mBuf); err != nil {
		t.Fatalf("WritePrometheus: %v", err)
	}
	metricsOut := mBuf.String()
	if !strings.Contains(metricsOut, `method="GET",route="not_found",status="404"`) {
		t.Fatalf("expected method label and bounded route=\"not_found\" in metrics:\n%s", metricsOut)
	}
}
