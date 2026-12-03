package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestOIDCUserUpsertDirectoryAndLookup(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	u, err := st.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:        "https://passage.example.org/",
		Subject:       "sub-1",
		Email:         "ada@example.org",
		EmailVerified: true,
		DisplayName:   "Ada Lovelace",
		Tier:          "metis_admin",
	})
	if err != nil {
		t.Fatalf("UpsertOIDCUser create: %v", err)
	}
	if !u.IsInstanceAdmin || u.OIDCTier != "metis_admin" || u.OIDCSubject == nil || *u.OIDCSubject != "sub-1" {
		t.Fatalf("unexpected created OIDC user: %+v", u)
	}

	// Demote tier & change display name on next login.
	updated, err := st.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:        "https://passage.example.org",
		Subject:       "sub-1",
		Email:         "ada@example.org",
		EmailVerified: true,
		DisplayName:   "Ada Updated",
		Tier:          "metis_guest",
	})
	if err != nil {
		t.Fatalf("UpsertOIDCUser update: %v", err)
	}
	if updated.ID != u.ID || updated.IsInstanceAdmin || updated.OIDCTier != "metis_guest" || updated.DisplayName != "Ada Updated" {
		t.Fatalf("unexpected updated OIDC user: %+v", updated)
	}

	got, err := st.GetUserByOIDC(ctx, "https://passage.example.org/", "sub-1")
	if err != nil || got.ID != u.ID {
		t.Fatalf("GetUserByOIDC = (%+v, %v)", got, err)
	}

	// Second user without email gets synthetic unique email + normalized default tier.
	u2, err := st.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:  "https://passage.example.org",
		Subject: "sub-2",
	})
	if err != nil {
		t.Fatalf("UpsertOIDCUser synthetic email: %v", err)
	}
	if u2.OIDCTier != "metis_user" {
		t.Fatalf("expected default metis_user, got %q", u2.OIDCTier)
	}

	dir, err := st.ListOIDCUserDirectory(ctx, 50)
	if err != nil || len(dir) < 2 {
		t.Fatalf("ListOIDCUserDirectory = (%d, %v)", len(dir), err)
	}

	// Unverified email must be rejected when provisioning or linking.
	if _, err := st.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:        "https://passage.example.org",
		Subject:       "sub-unverified",
		Email:         "unverified@example.org",
		EmailVerified: false,
		Tier:          "metis_user",
	}); err == nil {
		t.Fatal("expected unverified email OIDC provisioning to fail")
	}

	// Different (issuer, subject) claiming an already-linked user's verified email must be rejected (never overwrite).
	if _, err := st.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:        "https://evil-idp.example.org",
		Subject:       "sub-attacker",
		Email:         "ada@example.org",
		EmailVerified: true,
		Tier:          "metis_admin",
	}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict when hijacking already-linked email, got %v", err)
	}

	// Unlinked user (NULL oidc_issuer/oidc_subject) CAN be linked when email is verified.
	unlinked, err := st.CreateUser(ctx, "unlinked@example.org", "", "Unlinked User", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := st.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:        "https://passage.example.org",
		Subject:       "sub-unlinked-fail",
		Email:         "unlinked@example.org",
		EmailVerified: false,
		Tier:          "metis_user",
	}); err == nil {
		t.Fatal("expected unverified email linking to fail")
	}
	linked, err := st.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:        "https://passage.example.org",
		Subject:       "sub-linked-1",
		Email:         "unlinked@example.org",
		EmailVerified: true,
		Tier:          "metis_user",
	})
	if err != nil || linked.ID != unlinked.ID || linked.OIDCSubject == nil || *linked.OIDCSubject != "sub-linked-1" {
		t.Fatalf("expected verified email linking to unlinked user, got (%+v, %v)", linked, err)
	}

	// Verify GetSessionAndUserByTokenHash populates OIDCIssuer, OIDCSubject, and OIDCTier.
	now := time.Now().UTC()
	if _, err := st.CreateSession(ctx, updated.ID, "sess-hash-oidc-1", nil, updated.SessionVersion, nil, nil, now, now.Add(time.Hour)); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_, sessUser, err := st.GetSessionAndUserByTokenHash(ctx, "sess-hash-oidc-1")
	if err != nil {
		t.Fatalf("GetSessionAndUserByTokenHash: %v", err)
	}
	if sessUser.OIDCIssuer == nil || *sessUser.OIDCIssuer != "https://passage.example.org" ||
		sessUser.OIDCSubject == nil || *sessUser.OIDCSubject != "sub-1" ||
		sessUser.OIDCTier != "metis_guest" {
		t.Fatalf("GetSessionAndUserByTokenHash missing OIDC fields: %+v", sessUser)
	}
}

func TestSharedWorkspaceAndPageProtectionRepo(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	u, err := st.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:        "https://idp.example",
		Subject:       "owner-sub",
		Email:         "owner@example.org",
		EmailVerified: true,
		Tier:          "metis_user",
	})
	if err != nil {
		t.Fatal(err)
	}

	ws, err := st.CreateWorkspaceWithKind(ctx, "eng-shared", "Engineering Shared", u.ID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspaceWithKind: %v", err)
	}
	if ws.Kind != "shared" || ws.OwnerUserID == nil || *ws.OwnerUserID != u.ID {
		t.Fatalf("unexpected workspace fields: %+v", ws)
	}

	pg, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Protected Runbook",
		CreatedBy:   u.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := st.SetPageEditProtection(ctx, ws.ID, pg.ID, true, true, u.ID)
	if err != nil {
		t.Fatalf("SetPageEditProtection: %v", err)
	}
	if !updated.EditProtected || !updated.ProtectManagers || updated.ACLEpoch <= pg.ACLEpoch {
		t.Fatalf("unexpected page protection state: %+v", updated)
	}

	uMember, err := st.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:        "https://idp.example",
		Subject:       "user-sub",
		Email:         "user@example.org",
		EmailVerified: true,
		Tier:          "metis_user",
	})
	if err != nil {
		t.Fatal(err)
	}
	mem, err := st.UpsertWorkspaceMembership(ctx, ws.ID, uMember.ID, "member", u.ID, time.Now().UTC())
	if err != nil || mem.Role != "member" {
		t.Fatalf("UpsertWorkspaceMembership insert = (%+v, %v)", mem, err)
	}
	fetched, err := st.GetWorkspaceMembershipByID(ctx, ws.ID, mem.ID)
	if err != nil || fetched.ID != mem.ID {
		t.Fatalf("GetWorkspaceMembershipByID = (%+v, %v)", fetched, err)
	}
	memUpdated, err := st.UpsertWorkspaceMembership(ctx, ws.ID, uMember.ID, "admin", u.ID, time.Now().UTC())
	if err != nil || memUpdated.ID != mem.ID || memUpdated.Role != "admin" {
		t.Fatalf("UpsertWorkspaceMembership update = (%+v, %v)", memUpdated, err)
	}
	if _, err := st.UpsertWorkspaceMembership(ctx, ws.ID, u.ID, "guest", u.ID, time.Now().UTC()); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict overwriting owner, got %v", err)
	}
	if _, err := st.UpsertWorkspaceMembership(ctx, ws.ID, uMember.ID, "owner", u.ID, time.Now().UTC()); err == nil {
		t.Fatal("expected invalid assignable role error for owner")
	}
}

func TestRemoteConnectionsAndOAuthRepos(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	u, _, err := st.EnsureStandaloneOwner(ctx, "local@metis.local", "", "Local")
	if err != nil {
		t.Fatal(err)
	}

	exp := time.Now().UTC().Add(time.Hour)
	rc, err := st.CreateRemoteConnection(ctx, store.RemoteConnection{
		UserID:          u.ID,
		Name:            "Team Host",
		ServerURL:       "https://team.example.org/",
		ClientID:        "mcp_client_1",
		AccessTokenEnc:  []byte("enc-acc"),
		RefreshTokenEnc: []byte("enc-ref"),
		ExpiresAt:       &exp,
	})
	if err != nil {
		t.Fatalf("CreateRemoteConnection: %v", err)
	}
	list, err := st.ListRemoteConnections(ctx, u.ID)
	if err != nil || len(list) != 1 || list[0].ServerURL != "https://team.example.org" {
		t.Fatalf("ListRemoteConnections = (%+v, %v)", list, err)
	}
	newExp := exp.Add(time.Hour)
	if err := st.UpdateRemoteConnectionTokens(ctx, u.ID, rc.ID, []byte("enc-acc-2"), []byte("enc-ref-2"), &newExp); err != nil {
		t.Fatalf("UpdateRemoteConnectionTokens: %v", err)
	}
	gotRC, err := st.GetRemoteConnection(ctx, u.ID, rc.ID)
	if err != nil || string(gotRC.AccessTokenEnc) != "enc-acc-2" {
		t.Fatalf("GetRemoteConnection = (%+v, %v)", gotRC, err)
	}
	if err := st.DeleteRemoteConnection(ctx, u.ID, rc.ID); err != nil {
		t.Fatalf("DeleteRemoteConnection: %v", err)
	}
	if _, err := st.GetRemoteConnection(ctx, u.ID, rc.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}

	// OAuth client + PKCE auth code + access/refresh token lifecycle.
	cl, err := st.CreateOAuthClient(ctx, store.OAuthClient{
		ClientID:     "client-1",
		ClientName:   "Claude Code",
		RedirectURIs: `["http://127.0.0.1:4321/cb"]`,
	})
	if err != nil {
		t.Fatalf("CreateOAuthClient: %v", err)
	}
	if _, err := st.GetOAuthClient(ctx, cl.ClientID); err != nil {
		t.Fatalf("GetOAuthClient: %v", err)
	}

	now := time.Now().UTC()
	if err := st.CreateOAuthAuthCode(ctx, store.OAuthAuthCode{
		CodeHash:      "codehash-1",
		ClientID:      cl.ClientID,
		UserID:        u.ID,
		RedirectURI:   "http://127.0.0.1:4321/cb",
		Scope:         "mcp",
		CodeChallenge: "chal",
		ExpiresAt:     now.Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("CreateOAuthAuthCode: %v", err)
	}
	consumed, err := st.ConsumeOAuthAuthCode(ctx, "codehash-1", now)
	if err != nil || consumed.UsedAt == nil {
		t.Fatalf("ConsumeOAuthAuthCode = (%+v, %v)", consumed, err)
	}
	if _, err := st.ConsumeOAuthAuthCode(ctx, "codehash-1", now); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict on replay, got %v", err)
	}

	// Concurrent ConsumeOAuthAuthCode: exactly one goroutine succeeds, all others fail with ErrConflict.
	if err := st.CreateOAuthAuthCode(ctx, store.OAuthAuthCode{
		CodeHash:      "codehash-concurrent",
		ClientID:      cl.ClientID,
		UserID:        u.ID,
		RedirectURI:   "http://127.0.0.1:4321/cb",
		Scope:         "mcp",
		CodeChallenge: "chal",
		ExpiresAt:     now.Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("CreateOAuthAuthCode concurrent: %v", err)
	}
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := st.ConsumeOAuthAuthCode(ctx, "codehash-concurrent", now)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	successes, conflicts := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, store.ErrConflict):
			conflicts++
		default:
			t.Fatalf("unexpected concurrent ConsumeOAuthAuthCode error: %v", err)
		}
	}
	if successes != 1 || conflicts != workers-1 {
		t.Fatalf("expected 1 success and %d conflicts, got successes=%d conflicts=%d", workers-1, successes, conflicts)
	}

	ref1 := "refhash-1"
	refExp := now.Add(24 * time.Hour)
	if err := st.CreateOAuthToken(ctx, store.OAuthToken{
		ID:               "tok-1",
		ClientID:         cl.ClientID,
		UserID:           u.ID,
		AccessTokenHash:  "acchash-1",
		RefreshTokenHash: &ref1,
		Scope:            "mcp",
		AccessExpiresAt:  now.Add(time.Hour),
		RefreshExpiresAt: &refExp,
	}); err != nil {
		t.Fatalf("CreateOAuthToken: %v", err)
	}
	if _, err := st.GetOAuthTokenByAccessHash(ctx, "acchash-1", now); err != nil {
		t.Fatalf("GetOAuthTokenByAccessHash: %v", err)
	}
	if _, err := st.GetOAuthTokenByRefreshHash(ctx, ref1, now); err != nil {
		t.Fatalf("GetOAuthTokenByRefreshHash: %v", err)
	}

	ref2 := "refhash-2"
	if err := st.RotateOAuthToken(ctx, "tok-1", store.OAuthToken{
		ID:               "tok-2",
		ClientID:         cl.ClientID,
		UserID:           u.ID,
		AccessTokenHash:  "acchash-2",
		RefreshTokenHash: &ref2,
		Scope:            "mcp",
		AccessExpiresAt:  now.Add(2 * time.Hour),
		RefreshExpiresAt: &refExp,
	}, now); err != nil {
		t.Fatalf("RotateOAuthToken: %v", err)
	}
	if _, err := st.GetOAuthTokenByAccessHash(ctx, "acchash-1", now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected old token revoked, got %v", err)
	}
	if _, err := st.GetOAuthTokenByAccessHash(ctx, "acchash-2", now); err != nil {
		t.Fatalf("expected rotated token active, got %v", err)
	}
	if err := st.RevokeOAuthToken(ctx, "tok-2", now); err != nil {
		t.Fatalf("RevokeOAuthToken: %v", err)
	}
	if _, err := st.GetOAuthTokenByAccessHash(ctx, "acchash-2", now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected revoked token inactive, got %v", err)
	}
}
