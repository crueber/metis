package server

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func TestSitesCustomSlugValidationConflictsAndClear(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "sites-slug@example.com", "Sites Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspaceWithKind(ctx, "docs-ws", "Docs Workspace", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	pg1, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Guide", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	pg2, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "API", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Invalid format & reserved words -> 422 validation_failed
	for _, bad := range []string{"My-Site", "-leading", "trailing-", "ab", "admin", "api", "auth", "login", "logout", "oauth", "pub", "s", "w", "r", "f", "robots.txt", "sitemap.xml", "healthz", "readyz", "metrics", "static", "mcp"} {
		payload, _ := json.Marshal(map[string]any{"published": true, "custom_slug": bad})
		rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg1.ID+"/share", cookies, csrf, nil, payload)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("custom_slug %q got %d (%s), want 422", bad, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "validation_failed") {
			t.Fatalf("custom_slug %q expected validation_failed, got %s", bad, rec.Body.String())
		}
	}

	// 2. Valid custom slug + include_subpages + allow_duplicate
	recPub1 := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg1.ID+"/share", cookies, csrf, nil, []byte(`{
		"published": true,
		"allow_index": true,
		"include_subpages": true,
		"allow_duplicate": true,
		"custom_slug": "product-docs"
	}`))
	if recPub1.Code != http.StatusOK {
		t.Fatalf("publish custom_slug failed: %d %s", recPub1.Code, recPub1.Body.String())
	}
	var pubResp struct {
		Publish struct {
			Published       bool   `json:"published"`
			Slug            string `json:"slug"`
			URL             string `json:"url"`
			AllowIndex      bool   `json:"allow_index"`
			IncludeSubpages bool   `json:"include_subpages"`
			CustomSlug      string `json:"custom_slug"`
			AllowDuplicate  bool   `json:"allow_duplicate"`
		} `json:"publish"`
	}
	if err := json.Unmarshal(recPub1.Body.Bytes(), &pubResp); err != nil {
		t.Fatal(err)
	}
	if !pubResp.Publish.Published || pubResp.Publish.Slug != "product-docs" || pubResp.Publish.CustomSlug != "product-docs" || !pubResp.Publish.IncludeSubpages || !pubResp.Publish.AllowDuplicate || !pubResp.Publish.AllowIndex {
		t.Fatalf("unexpected publish response: %+v", pubResp.Publish)
	}
	if pubResp.Publish.URL != base+"/pub/docs-ws/product-docs" {
		t.Fatalf("URL = %q, want %s/pub/docs-ws/product-docs", pubResp.Publish.URL, base)
	}

	// GET /api/v1/pages/{id}/share reflects custom_slug, include_subpages, allow_duplicate
	recGet := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+pg1.ID+"/share", cookies, csrf, nil, nil)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET share failed: %d %s", recGet.Code, recGet.Body.String())
	}
	var getResp struct {
		IncludeSubpages bool   `json:"include_subpages"`
		CustomSlug      string `json:"custom_slug"`
		AllowDuplicate  bool   `json:"allow_duplicate"`
	}
	if err := json.Unmarshal(recGet.Body.Bytes(), &getResp); err != nil {
		t.Fatal(err)
	}
	if !getResp.IncludeSubpages || getResp.CustomSlug != "product-docs" || !getResp.AllowDuplicate {
		t.Fatalf("GET share mismatch: %+v", getResp)
	}

	// Public route serves custom slug 200
	if recPubPage := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/docs-ws/product-docs", nil)); recPubPage.Code != http.StatusOK {
		t.Fatalf("GET /pub/docs-ws/product-docs = %d, want 200", recPubPage.Code)
	}

	// 3. Conflict 409 slug_taken on second page
	recConflict := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg2.ID+"/share", cookies, csrf, nil, []byte(`{"published":true,"custom_slug":"product-docs"}`))
	if recConflict.Code != http.StatusConflict || !strings.Contains(recConflict.Body.String(), "slug_taken") {
		t.Fatalf("expected 409 slug_taken, got %d %s", recConflict.Code, recConflict.Body.String())
	}

	// 4. Clearing custom_slug: "" reverts to 12-hex CSPRNG
	recClear := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg1.ID+"/share", cookies, csrf, nil, []byte(`{"custom_slug":""}`))
	if recClear.Code != http.StatusOK {
		t.Fatalf("clear custom_slug failed: %d %s", recClear.Code, recClear.Body.String())
	}
	var clearResp struct {
		Publish struct {
			Slug       string `json:"slug"`
			CustomSlug string `json:"custom_slug"`
		} `json:"publish"`
	}
	if err := json.Unmarshal(recClear.Body.Bytes(), &clearResp); err != nil {
		t.Fatal(err)
	}
	hex12 := regexp.MustCompile(`^[0-9a-f]{12}$`)
	if !hex12.MatchString(clearResp.Publish.Slug) || clearResp.Publish.CustomSlug != "" {
		t.Fatalf("expected reverted 12-hex slug and empty custom_slug, got %+v", clearResp.Publish)
	}
	if recOldCustom := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/docs-ws/product-docs", nil)); recOldCustom.Code != http.StatusNotFound {
		t.Fatalf("old custom slug should return 404 after clear, got %d", recOldCustom.Code)
	}
	if recNewOpaque := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/docs-ws/"+clearResp.Publish.Slug, nil)); recNewOpaque.Code != http.StatusOK {
		t.Fatalf("new opaque slug should return 200, got %d", recNewOpaque.Code)
	}
}

func TestSitesPublishedSubtreeACLPruningLinksAndMedia(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "sites-tree@example.com", "Tree Owner", "StrongPass!1234")
	peer, _, _ := loginTestUser(t, env, "sites-peer@example.com", "Tree Peer", "StrongPass!1234")
	ws, err := env.store.CreateWorkspaceWithKind(ctx, "handbook", "Handbook", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	peerMem, err := env.store.UpsertWorkspaceMembership(ctx, ws.ID, peer.ID, "member", owner.ID, env.now)
	if err != nil {
		t.Fatal(err)
	}

	rootPg, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Root Guide", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	childA, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &rootPg.ID, Kind: "doc", Title: "Getting Started", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	grandA1, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &childA.ID, Kind: "doc", Title: "Install CLI", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	childRestricted, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &rootPg.ID, Kind: "doc", Title: "Secret Plans", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	tVal := true
	if _, err := env.store.UpdatePageShareSettings(ctx, ws.ID, childRestricted.ID, nil, false, &tVal, nil, env.now); err != nil {
		t.Fatal(err)
	}
	grandUnderRestricted, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &childRestricted.ID, Kind: "doc", Title: "Leaked Grandchild", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	childPrivatePeer, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &rootPg.ID, OwnerMemberID: &peerMem.ID, Kind: "doc", Title: "Peer Private", CreatedBy: peer.ID})
	if err != nil {
		t.Fatal(err)
	}
	childDeleted, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &rootPg.ID, Kind: "doc", Title: "Deleted Child", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.DeletePageSoft(ctx, ws.ID, childDeleted.ID, owner.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// Publish root with include_subpages: true and custom_slug: "guide"
	recPub := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+rootPg.ID+"/share", cookies, csrf, nil, []byte(`{
		"published": true,
		"allow_index": true,
		"include_subpages": true,
		"allow_duplicate": true,
		"custom_slug": "guide"
	}`))
	if recPub.Code != http.StatusOK {
		t.Fatalf("publish site failed: %d %s", recPub.Code, recPub.Body.String())
	}

	// Upload PNG on subpage childA and on restricted childRestricted
	pngBytes := makeValidPNGBytes(t)
	upA := doMultipartUpload(env, base+"/api/v1/files", cookies, csrf, "file", "diagram.png", "image/png", pngBytes, map[string]string{"page_id": childA.ID})
	if upA.Code != http.StatusCreated {
		t.Fatalf("upload A failed: %d %s", upA.Code, upA.Body.String())
	}
	var upAResp struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	_ = json.Unmarshal(upA.Body.Bytes(), &upAResp)

	upRestricted := doMultipartUpload(env, base+"/api/v1/files", cookies, csrf, "file", "secret.png", "image/png", pngBytes, map[string]string{"page_id": childRestricted.ID})
	if upRestricted.Code != http.StatusCreated {
		t.Fatalf("upload restricted failed: %d %s", upRestricted.Code, upRestricted.Body.String())
	}
	var upRResp struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	_ = json.Unmarshal(upRestricted.Body.Bytes(), &upRResp)

	// Add paragraph with internal links to childA and childRestricted, plus image on childA
	bRootID := ids.New()
	rootOps, _ := json.Marshal(map[string]any{
		"base_version": rootPg.Version,
		"atomic":       true,
		"client_id":    "test-root",
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": bRootID,
			"type":            "paragraph",
			"props": map[string]any{
				"text": []map[string]any{
					{"t": "text", "v": "Read "},
					{"t": "link", "v": "Getting Started", "href": "/w/handbook/p/" + childA.ID + "#intro"},
					{"t": "text", "v": " and "},
					{"t": "link", "v": "Secret", "href": "/w/handbook/p/" + childRestricted.ID},
				},
			},
		}},
	})
	if recOp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+rootPg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, rootOps); recOp.Code != http.StatusOK {
		t.Fatalf("root ops failed: %d %s", recOp.Code, recOp.Body.String())
	}

	bChildImgID := ids.New()
	childOps, _ := json.Marshal(map[string]any{
		"base_version": childA.Version,
		"atomic":       true,
		"client_id":    "test-child",
		"ops": []map[string]any{
			{
				"op_id":           ids.New(),
				"op":              "insert",
				"client_block_id": ids.New(),
				"type":            "paragraph",
				"props": map[string]any{
					"text": []map[string]any{{"t": "text", "v": "Step one overview for Metis Sites documentation."}},
				},
			},
			{
				"op_id":           ids.New(),
				"op":              "insert",
				"client_block_id": bChildImgID,
				"type":            "image",
				"props": map[string]any{
					"file_id": upAResp.File.ID,
					"alt":     "Diagram",
				},
			},
		},
	})
	if recOp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+childA.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, childOps); recOp.Code != http.StatusOK {
		t.Fatalf("child ops failed: %d %s", recOp.Code, recOp.Body.String())
	}

	sl, _, err := env.store.GetPublishedPageByWorkspaceAndSlug(ctx, ws.Slug, "guide", env.now)
	if err != nil {
		t.Fatal(err)
	}
	ownerMem, _ := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)

	// 1. Subtree pruning unit check
	subtree, err := env.server.buildPublishedSubtree(ctx, ws, sl, rootPg, &ownerMem)
	if err != nil {
		t.Fatal(err)
	}
	gotIDs := make([]string, 0, len(subtree))
	for _, p := range subtree {
		gotIDs = append(gotIDs, p.ID)
	}
	wantOrder := rootPg.ID + "," + childA.ID + "," + grandA1.ID
	if strings.Join(gotIDs, ",") != wantOrder {
		t.Fatalf("subtree IDs = %v, want [%s]", gotIDs, wantOrder)
	}
	if env.server.isPageInPublishedSubtree(ctx, sl, childRestricted.ID) ||
		env.server.isPageInPublishedSubtree(ctx, sl, grandUnderRestricted.ID) ||
		env.server.isPageInPublishedSubtree(ctx, sl, childPrivatePeer.ID) ||
		env.server.isPageInPublishedSubtree(ctx, sl, childDeleted.ID) {
		t.Fatal("restricted, private, or deleted page leaked into published subtree")
	}

	// 2. Link rewriting check on rendered root HTML
	recRootHTML := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/handbook/guide", nil))
	if recRootHTML.Code != http.StatusOK {
		t.Fatalf("GET root public page = %d", recRootHTML.Code)
	}
	rootBody := recRootHTML.Body.String()
	wantRewritten := `/pub/handbook/guide/` + childA.ID + `#intro`
	if !strings.Contains(rootBody, wantRewritten) {
		t.Fatalf("expected rewritten subpage link %q in root HTML, got:\n%s", wantRewritten, rootBody)
	}
	if strings.Contains(rootBody, `/pub/handbook/guide/`+childRestricted.ID) {
		t.Fatal("restricted child link must NOT be rewritten to /pub/")
	}

	// 3. Direct subpage handler checks (200 on allowed, 404 on restricted/descendant/private/deleted, 301 on root ID)
	serveSub := func(subID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, base+"/pub/handbook/guide/"+subID, nil)
		req.SetPathValue("ws", "handbook")
		req.SetPathValue("slug", "guide")
		req.SetPathValue("subPageID", subID)
		rec := httptest.NewRecorder()
		env.server.handlePublicSiteSubpageGet(rec, req)
		return rec
	}

	for _, allowedID := range []string{childA.ID, grandA1.ID} {
		rec := serveSub(allowedID)
		if rec.Code != http.StatusOK {
			t.Fatalf("subpage %s = %d, want 200", allowedID, rec.Code)
		}
	}
	if recRootSub := serveSub(rootPg.ID); recRootSub.Code != http.StatusMovedPermanently {
		t.Fatalf("subpage == root ID = %d, want 301 redirect", recRootSub.Code)
	}
	for _, deniedID := range []string{childRestricted.ID, grandUnderRestricted.ID, childPrivatePeer.ID, childDeleted.ID, ids.New()} {
		rec := serveSub(deniedID)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("denied subpage %s = %d, want 404", deniedID, rec.Code)
		}
	}

	// 4. ?st= media token scoped to subpage A vs restricted page
	tokA, err := env.server.signShareMediaToken(shareMediaTokenClaims{
		WorkspaceID: ws.ID,
		PageID:      childA.ID,
		ShareLinkID: sl.ID,
		FileID:      upAResp.File.ID,
		ExpiresAt:   env.now.Add(10 * 60e9),
	})
	if err != nil {
		t.Fatal(err)
	}
	if recFileA := env.serve(httptest.NewRequest(http.MethodGet, base+"/f/"+upAResp.File.ID+"?st="+url.QueryEscape(tokA), nil)); recFileA.Code != http.StatusOK {
		t.Fatalf("subpage media GET /f/%s?st=... = %d, want 200", upAResp.File.ID, recFileA.Code)
	}

	tokRestricted, _ := env.server.signShareMediaToken(shareMediaTokenClaims{
		WorkspaceID: ws.ID,
		PageID:      childRestricted.ID,
		ShareLinkID: sl.ID,
		FileID:      upRResp.File.ID,
		ExpiresAt:   env.now.Add(10 * 60e9),
	})
	if recFileR := env.serve(httptest.NewRequest(http.MethodGet, base+"/f/"+upRResp.File.ID+"?st="+url.QueryEscape(tokRestricted), nil)); recFileR.Code != http.StatusForbidden {
		t.Fatalf("restricted subpage media GET = %d, want 403", recFileR.Code)
	}

	// 5. Turning include_subpages=false blocks both subpage route AND subpage ?st= media
	if recOff := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+rootPg.ID+"/share", cookies, csrf, nil, []byte(`{"include_subpages":false}`)); recOff.Code != http.StatusOK {
		t.Fatalf("disable include_subpages failed: %d", recOff.Code)
	}
	if recSubOff := serveSub(childA.ID); recSubOff.Code != http.StatusNotFound {
		t.Fatalf("subpage when include_subpages=false = %d, want 404", recSubOff.Code)
	}
	if recFileOff := env.serve(httptest.NewRequest(http.MethodGet, base+"/f/"+upAResp.File.ID+"?st="+url.QueryEscape(tokA), nil)); recFileOff.Code != http.StatusForbidden {
		t.Fatalf("subpage media when include_subpages=false = %d, want 403", recFileOff.Code)
	}

	// 6. Creator attenuation: if a site creator loses workspace membership, both root and subpages return 404
	_, peerCookies, peerCSRF := loginTestUser(t, env, "sites-attenuate@example.com", "Attenuate Peer", "StrongPass!1234")
	// Re-login peer as a member we can remove via workspace governance endpoint
	attPeer, attCookies, attCSRF := loginTestUser(t, env, "sites-attenuate2@example.com", "Attenuate Two", "StrongPass!1234")
	attMem, err := env.store.UpsertWorkspaceMembership(ctx, ws.ID, attPeer.ID, "member", owner.ID, env.now)
	if err != nil {
		t.Fatal(err)
	}
	_ = peerCookies
	_ = peerCSRF
	attRoot, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Peer Site", CreatedBy: attPeer.ID})
	if err != nil {
		t.Fatal(err)
	}
	attChild, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &attRoot.ID, Kind: "doc", Title: "Peer Child", CreatedBy: attPeer.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, attRoot.ID, attPeer.ID, "full", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}
	if recP := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+attRoot.ID+"/share", attCookies, attCSRF, nil, []byte(`{"published":true,"include_subpages":true,"custom_slug":"peer-site"}`)); recP.Code != http.StatusOK {
		t.Fatalf("peer publish failed: %d %s", recP.Code, recP.Body.String())
	}
	// Remove attPeer from workspace -> both /pub/handbook/peer-site and subpage must return 404
	if recDel := doAuthedJSONWithHeaders(env, http.MethodDelete, base+"/api/v1/workspaces/"+ws.ID+"/members/"+attMem.ID, cookies, csrf, nil, nil); recDel.Code != http.StatusNoContent && recDel.Code != http.StatusOK {
		t.Fatalf("remove member failed: %d %s", recDel.Code, recDel.Body.String())
	}
	if recAttRoot := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/handbook/peer-site", nil)); recAttRoot.Code != http.StatusNotFound {
		t.Fatalf("root after creator removal = %d, want 404", recAttRoot.Code)
	}
	reqAttSub := httptest.NewRequest(http.MethodGet, base+"/pub/handbook/peer-site/"+attChild.ID, nil)
	reqAttSub.SetPathValue("ws", "handbook")
	reqAttSub.SetPathValue("slug", "peer-site")
	reqAttSub.SetPathValue("subPageID", attChild.ID)
	recAttSub := httptest.NewRecorder()
	env.server.handlePublicSiteSubpageGet(recAttSub, reqAttSub)
	if recAttSub.Code != http.StatusNotFound {
		t.Fatalf("subpage after creator removal = %d, want 404", recAttSub.Code)
	}
}

func TestSitesOpenGraphRobotsAndSitemap(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "sites-seo@example.com", "SEO Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspaceWithKind(ctx, "acme-docs", "Acme Docs", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	rootPg, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Acme Handbook", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	childAllowed, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &rootPg.ID, Kind: "doc", Title: "Onboarding", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	childRestricted, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &rootPg.ID, Kind: "doc", Title: "Private Salary Band", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	tVal := true
	if _, err := env.store.UpdatePageShareSettings(ctx, ws.ID, childRestricted.ID, nil, false, &tVal, nil, env.now); err != nil {
		t.Fatal(err)
	}
	noIndexPg, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Unlisted Page", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Upload an image block on rootPg and add paragraph text > 160 chars
	upRec := doMultipartUpload(env, base+"/api/v1/files", cookies, csrf, "file", "hero.png", "image/png", makeValidPNGBytes(t), map[string]string{"page_id": rootPg.ID})
	if upRec.Code != http.StatusCreated {
		t.Fatalf("upload hero failed: %d %s", upRec.Code, upRec.Body.String())
	}
	var upOut struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	_ = json.Unmarshal(upRec.Body.Bytes(), &upOut)

	longText := strings.Repeat("Metis Sites delivers local-first documentation with full privacy controls. ", 4)
	opsPayload, _ := json.Marshal(map[string]any{
		"base_version": rootPg.Version,
		"atomic":       true,
		"client_id":    "seo-test",
		"ops": []map[string]any{
			{
				"op_id":           ids.New(),
				"op":              "insert",
				"client_block_id": ids.New(),
				"type":            "paragraph",
				"props":           map[string]any{"text": []map[string]any{{"t": "text", "v": longText}}},
			},
			{
				"op_id":           ids.New(),
				"op":              "insert",
				"client_block_id": ids.New(),
				"type":            "image",
				"props":           map[string]any{"file_id": upOut.File.ID, "alt": "Hero"},
			},
		},
	})
	if recOp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+rootPg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, opsPayload); recOp.Code != http.StatusOK {
		t.Fatalf("ops failed: %d %s", recOp.Code, recOp.Body.String())
	}

	// Publish rootPg (indexable, include_subpages, allow_duplicate, custom_slug) and noIndexPg (allow_index: false)
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+rootPg.ID+"/share", cookies, csrf, nil, []byte(`{
		"published": true,
		"allow_index": true,
		"include_subpages": true,
		"allow_duplicate": true,
		"custom_slug": "handbook"
	}`)); rec.Code != http.StatusOK {
		t.Fatalf("publish root failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+noIndexPg.ID+"/share", cookies, csrf, nil, []byte(`{
		"published": true,
		"allow_index": false,
		"custom_slug": "unlisted"
	}`)); rec.Code != http.StatusOK {
		t.Fatalf("publish unlisted failed: %d %s", rec.Code, rec.Body.String())
	}

	// 1. Verify OpenGraph / SEO / SiteNav / IsAuthed helpers & ViewModel population
	sl, refreshedRoot, err := env.store.GetPublishedPageByWorkspaceAndSlug(ctx, ws.Slug, "handbook", env.now)
	if err != nil {
		t.Fatal(err)
	}
	tree, rawBlocks, err := env.server.buildReadOnlyPublicBlockTreeWithRaw(ctx, sl, sl.WorkspaceID, refreshedRoot.ID, sl.ID, "", "/pub/acme-docs/handbook")
	if err != nil {
		t.Fatal(err)
	}
	desc := extractPublicOGDescription(rawBlocks)
	if len([]rune(desc)) != 160 || !strings.HasSuffix(desc, "…") {
		t.Fatalf("OGDescription len=%d val=%q, want 160-rune excerpt ending with ellipsis", len([]rune(desc)), desc)
	}
	firstImg := findFirstPublicImageURL(tree)
	if !strings.HasPrefix(firstImg, "/f/"+upOut.File.ID+"?st=") {
		t.Fatalf("firstImg = %q, want /f/%s?st=...", firstImg, upOut.File.ID)
	}

	// Check hasAuthenticatedSession on unauthed vs authed request
	anonReq := httptest.NewRequest(http.MethodGet, base+"/pub/acme-docs/handbook", nil)
	if env.server.hasAuthenticatedSession(anonReq) {
		t.Fatal("expected anon request hasAuthenticatedSession = false")
	}
	authReq := httptest.NewRequest(http.MethodGet, base+"/pub/acme-docs/handbook", nil)
	for _, c := range cookies {
		authReq.AddCookie(c)
	}
	if !env.server.hasAuthenticatedSession(authReq) {
		t.Fatal("expected authenticated cookie request hasAuthenticatedSession = true")
	}

	// Check HTML rewrite helper on table & list items too
	sampleNodes := []view.BlockView{
		{
			Type:     "paragraph",
			RichHTML: template.HTML(`<a href="/w/acme-docs/p/` + childAllowed.ID + `?view=v1">Go</a>`),
			ListItems: []view.ListItemView{
				{RichHTML: template.HTML(`<a href="/w/acme-docs/p/` + rootPg.ID + `">Home</a>`)},
			},
		},
	}
	rewritePublicSiteLinks(sampleNodes, map[string]string{
		strings.ToLower(rootPg.ID):       "/pub/acme-docs/handbook",
		strings.ToLower(childAllowed.ID): "/pub/acme-docs/handbook/" + childAllowed.ID,
	})
	if !strings.Contains(string(sampleNodes[0].RichHTML), `href="/pub/acme-docs/handbook/`+childAllowed.ID+`?view=v1"`) {
		t.Fatalf("expected rewritten paragraph href, got %s", sampleNodes[0].RichHTML)
	}
	if !strings.Contains(string(sampleNodes[0].ListItems[0].RichHTML), `href="/pub/acme-docs/handbook"`) {
		t.Fatalf("expected rewritten list item href, got %s", sampleNodes[0].ListItems[0].RichHTML)
	}

	// 2. Verify /robots.txt
	robotsRec := httptest.NewRecorder()
	env.server.handleRobotsTxt(robotsRec, httptest.NewRequest(http.MethodGet, base+"/robots.txt", nil))
	if robotsRec.Code != http.StatusOK {
		t.Fatalf("robots.txt status = %d", robotsRec.Code)
	}
	if ct := robotsRec.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Fatalf("robots.txt Content-Type = %q", ct)
	}
	robotsBody := robotsRec.Body.String()
	for _, want := range []string{"Allow: /pub/", "Disallow: /api/", "Disallow: /w/", "Disallow: /r/", "Disallow: /s/", "Disallow: /auth/", "Disallow: /oauth/", "Sitemap: https://metis.example.com/sitemap.xml"} {
		if !strings.Contains(robotsBody, want) {
			t.Fatalf("robots.txt missing %q:\n%s", want, robotsBody)
		}
	}

	// 3. Verify /sitemap.xml
	smRec := httptest.NewRecorder()
	env.server.handleSitemapXML(smRec, httptest.NewRequest(http.MethodGet, base+"/sitemap.xml", nil))
	if smRec.Code != http.StatusOK {
		t.Fatalf("sitemap.xml status = %d body=%s", smRec.Code, smRec.Body.String())
	}
	if ct := smRec.Header().Get("Content-Type"); !strings.Contains(ct, "application/xml") {
		t.Fatalf("sitemap.xml Content-Type = %q", ct)
	}
	var parsed sitemapURLSet
	if err := xml.Unmarshal(smRec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal sitemap.xml: %v\n%s", err, smRec.Body.String())
	}
	locs := make(map[string]bool, len(parsed.URLs))
	for _, u := range parsed.URLs {
		locs[u.Loc] = true
		if u.LastMod == "" {
			t.Fatalf("sitemap URL %q missing lastmod", u.Loc)
		}
	}
	if !locs[base+"/pub/acme-docs/handbook"] {
		t.Fatalf("sitemap missing root page, got %+v", locs)
	}
	if !locs[base+"/pub/acme-docs/handbook/"+childAllowed.ID] {
		t.Fatalf("sitemap missing allowed subpage, got %+v", locs)
	}
	if locs[base+"/pub/acme-docs/handbook/"+childRestricted.ID] {
		t.Fatalf("sitemap leaked restricted subpage, got %+v", locs)
	}
	if locs[base+"/pub/acme-docs/unlisted"] {
		t.Fatalf("sitemap leaked allow_index=false page, got %+v", locs)
	}

	_ = block.SpanText
	_ = auth.SessionCookieName
}
