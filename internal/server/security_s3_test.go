package server

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/store"
)

// TestSecurityF7F8AuditRetentionIPAndCheckpoint verifies F7/F8:
// - AuditPruneRetention is 400 days
// - IPv4/IPv6 client IPs are truncated to /24 and /48 on append
// - 90d pseudonymization scrubs actor_id, ip, user_agent, sensitive target_id & metadata PII without changing hashes
// - 400d pruning records an immutable audit_checkpoint and preserves kept rows' original hashes without rewriting them
func TestSecurityF7F8AuditRetentionIPAndCheckpoint(t *testing.T) {
	if jobs.AuditPruneRetention != 400*24*time.Hour {
		t.Fatalf("AuditPruneRetention = %v, want 400d", jobs.AuditPruneRetention)
	}
	if got := store.TruncateIP("203.0.113.42"); got != "203.0.113.0/24" {
		t.Fatalf("TruncateIP(v4) = %q, want 203.0.113.0/24", got)
	}
	if got := store.TruncateIP("2001:db8:abcd:1234::99"); got != "2001:db8:abcd::/48" {
		t.Fatalf("TruncateIP(v6) = %q, want 2001:db8:abcd::/48", got)
	}

	env := newTestEnv(t, false, false)
	ctx := context.Background()
	alice, _, _ := loginTestUser(t, env, "alice-f7@acme.test", "Alice F7", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "f7-ws", "F7 Workspace", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := env.server.nowFn().UTC()

	oldEvt, err := env.store.AppendAuditEvent(ctx, nil, store.AuditEventInput{
		WorkspaceID: ws.ID, ActorID: alice.ID, ActorKind: "user",
		Action: "invite_sent", TargetType: "invite", TargetID: "bob@example.com",
		Outcome: "allow", Metadata: `{"email":"bob@example.com","role":"member"}`,
		IP: "203.0.113.99", UserAgent: "SecretUA/1.0", CreatedAt: now.Add(-410 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("append old: %v", err)
	}
	if oldEvt.IP != "203.0.113.0/24" {
		t.Fatalf("expected truncated /24 IP, got %q", oldEvt.IP)
	}

	midEvt, err := env.store.AppendAuditEvent(ctx, nil, store.AuditEventInput{
		WorkspaceID: ws.ID, ActorID: alice.ID, ActorKind: "user",
		Action: "invite_sent", TargetType: "invite", TargetID: "carol@example.com",
		Outcome: "allow", Metadata: `{"email":"carol@example.com","invite_email":"carol@example.com","role":"editor"}`,
		IP: "2001:db8:1234:5678::1", UserAgent: "CarolUA/2.0", CreatedAt: now.Add(-120 * 24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("append mid: %v", err)
	}
	if midEvt.IP != "2001:db8:1234::/48" {
		t.Fatalf("expected truncated /48 IP, got %q", midEvt.IP)
	}

	freshEvt, err := env.store.AppendAuditEvent(ctx, nil, store.AuditEventInput{
		WorkspaceID: ws.ID, ActorID: alice.ID, ActorKind: "user",
		Action: "page_create", TargetType: "page", TargetID: "pg-1",
		Outcome: "allow", Metadata: `{"title":"Fresh"}`,
		IP: "198.51.100.77", UserAgent: "FreshUA/3.0", CreatedAt: now.Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("append fresh: %v", err)
	}

	ret, err := env.store.PruneAndPseudonymizeAuditEvents(ctx, now.Add(-jobs.AuditPseudonymizeRetention), now.Add(-jobs.AuditPruneRetention))
	if err != nil {
		t.Fatalf("PruneAndPseudonymizeAuditEvents: %v", err)
	}
	if ret.Pruned < 1 || ret.Pseudonymized < 1 {
		t.Fatalf("expected pruned>=1 and pseudo>=1, got %+v", ret)
	}

	// Verify chain integrity holds and kept row hashes were NEVER rewritten!
	ok, err := env.store.VerifyAuditChain(ctx)
	if err != nil || !ok {
		t.Fatalf("VerifyAuditChain after checkpoint prune/pseudo: ok=%v err=%v", ok, err)
	}
	events, err := env.store.ListAuditEvents(ctx, ws.ID, 20, 0)
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	var gotMid, gotFresh *store.AuditEvent
	for i := range events {
		switch events[i].ID {
		case oldEvt.ID:
			t.Fatalf("expected >400d event %s to be pruned", oldEvt.ID)
		case midEvt.ID:
			gotMid = &events[i]
		case freshEvt.ID:
			gotFresh = &events[i]
		}
	}
	if gotMid == nil || gotFresh == nil {
		t.Fatalf("missing kept events: mid=%v fresh=%v", gotMid != nil, gotFresh != nil)
	}
	if gotMid.Hash != midEvt.Hash || gotMid.PrevHash != midEvt.PrevHash || gotFresh.Hash != freshEvt.Hash {
		t.Fatalf("F8: kept row hashes must never be rewritten! mid=%q/%q fresh=%q/%q", gotMid.Hash, midEvt.Hash, gotFresh.Hash, freshEvt.Hash)
	}
	if gotMid.ActorID != "" || gotMid.IP != "" || gotMid.UserAgent != "" || gotMid.TargetID != "redacted" || strings.Contains(gotMid.Metadata, "carol@example.com") {
		t.Fatalf("F7: mid-aged event PII not fully scrubbed: %+v", *gotMid)
	}
}

// TestSecurityF11MoveOutOfRestrictedAncestor verifies F11:
// Moving a child out of a restricted ancestor requires workspace admin or explicit confirmation,
// and ALWAYS propagates restricted=1 + ancestor page_acl grants onto the moved page.
func TestSecurityF11MoveOutOfRestrictedAncestor(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "alice-f11@acme.test", "Alice F11", "CorrectHorseBattery1!")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "bob-f11@acme.test", "Bob F11", "CorrectHorseBattery2!")
	outsider, outsiderCookies, _ := loginTestUser(t, env, "outsider-f11@acme.test", "Outsider F11", "CorrectHorseBattery3!")

	ws, err := env.store.CreateWorkspace(ctx, "f11-ws", "F11 Workspace", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	addWorkspaceMember(t, env, ws.ID, bob.ID, "member")
	addWorkspaceMember(t, env, ws.ID, outsider.ID, "member")

	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "open-ts", "Open TS", "terracotta", "folder", "editor")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID, TeamspaceID: &ts.ID, Title: "Secret Parent", CreatedBy: alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID, TeamspaceID: &ts.ID, ParentPageID: &parent.ID, Title: "Secret Child", CreatedBy: alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Restrict parent and grant Bob full (share) access on parent, while Outsider has NO grant.
	if rec := doJSONReq(t, env, http.MethodPatch, base+"/api/v1/pages/"+parent.ID+"/share", aliceCookies, aliceCSRF, map[string]any{"restricted": true}); rec.Code != http.StatusOK {
		t.Fatalf("restrict parent: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, parent.ID, bob.ID, "full", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// Non-admin Bob moving child out of restricted parent to teamspace root WITHOUT confirmation -> 403
	recDeny := doJSONReq(t, env, http.MethodPatch, base+"/api/v1/pages/"+child.ID, bobCookies, bobCSRF, map[string]any{
		"parent_page_id": nil,
		"teamspace_id":   ts.ID,
	})
	if recDeny.Code != http.StatusForbidden {
		t.Fatalf("F11: non-admin move out without confirmation got %d, want 403: %s", recDeny.Code, recDeny.Body.String())
	}

	// Admin Alice moves child out of restricted parent to open teamspace root -> 200 AND restriction + ACL MUST propagate!
	recOK := doJSONReq(t, env, http.MethodPatch, base+"/api/v1/pages/"+child.ID, aliceCookies, aliceCSRF, map[string]any{
		"parent_page_id": nil,
		"teamspace_id":   ts.ID,
	})
	if recOK.Code != http.StatusOK {
		t.Fatalf("admin move out got %d: %s", recOK.Code, recOK.Body.String())
	}
	moved, err := env.store.GetPageByID(ctx, ws.ID, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !moved.Restricted {
		t.Fatalf("F11: moved child must have restricted=true propagated from restricted ancestor")
	}
	// Outsider (open teamspace editor, not granted on Secret Parent) MUST still get 403 on moved child!
	recOut := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+child.ID+"/snapshot", outsiderCookies, "", nil, nil)
	if recOut.Code != http.StatusForbidden {
		t.Fatalf("F11: outsider snapshot on moved restricted child got %d, want 403", recOut.Code)
	}
	// Bob (had grant on Secret Parent) MUST retain access on moved child!
	recBob := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+child.ID+"/snapshot", bobCookies, "", nil, nil)
	if recBob.Code != http.StatusOK {
		t.Fatalf("F11: granted Bob snapshot on moved restricted child got %d, want 200", recBob.Code)
	}
}

// TestSecurityF14WorkspacePinsAdminOnly verifies F14:
// Non-admin workspace members cannot rewrite workspace-global pins via POST /w/{ws}/home/pin (403).
func TestSecurityF14WorkspacePinsAdminOnly(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "alice-f14@acme.test", "Alice F14", "CorrectHorseBattery1!")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "bob-f14@acme.test", "Bob F14", "CorrectHorseBattery2!")
	ws, err := env.store.CreateWorkspace(ctx, "f14-ws", "F14 Workspace", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	addWorkspaceMember(t, env, ws.ID, bob.ID, "member")

	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "general-f14", "General", "terracotta", "folder", "editor")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID, TeamspaceID: &ts.ID, Title: "Pinned Candidate", CreatedBy: alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Non-admin member Bob -> 403
	recBob := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/home/pin", bobCookies, url.Values{
		"csrf_token": {bobCSRF}, "page_id": {pg.ID}, "action": {"pin"},
	})
	if recBob.Code != http.StatusForbidden {
		t.Fatalf("F14: non-admin POST /home/pin got %d, want 403", recBob.Code)
	}

	// Workspace owner Alice -> 303 SeeOther
	recAlice := doAuthedForm(env, http.MethodPost, base+"/w/"+ws.Slug+"/home/pin", aliceCookies, url.Values{
		"csrf_token": {aliceCSRF}, "page_id": {pg.ID}, "action": {"pin"},
	})
	if recAlice.Code != http.StatusSeeOther {
		t.Fatalf("F14: admin POST /home/pin got %d, want 303", recAlice.Code)
	}
}
