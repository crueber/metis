package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/store"
)

func doAuthedJSONWithHeaders(env *testEnv, method, targetURL string, cookies []*http.Cookie, csrfTok string, headers map[string]string, rawBody []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, targetURL, bytes.NewReader(rawBody))
	req.Header.Set("Origin", "https://metis.example.com")
	req.Header.Set("Accept", "application/json")
	if len(rawBody) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrfTok != "" {
		req.Header.Set("X-CSRF-Token", csrfTok)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return env.serve(req)
}

func TestD2EditorOpsIdempotencyLeasesSnapshotAndXSSRejection(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "d2-owner@example.com", "Maya Editor", "strong-d2-owner-pass-123")
	colleague, colleagueCookies, colleagueCSRF := loginTestUser(t, env, "d2-colleague@example.com", "Sam Editor", "strong-d2-colleague-pass-123")

	ws, err := env.store.CreateWorkspace(ctx, "d2-acme", "D2 Acme", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, colleague.ID)
	if err != nil {
		t.Fatal(err)
	}

	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
		Title:       "D2 Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	blockID := ids.New()
	idemKey1 := ids.New()
	connA := "tab-owner-1"
	connB := "tab-colleague-1"

	// 1. Insert block via A6 (POST /api/v1/pages/{pageID}/ops)
	insertBody, _ := json.Marshal(map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"client_id":    connA,
		"ops": []map[string]any{
			{
				"op_id":    ids.New(),
				"kind":     "insert_block",
				"block_id": blockID,
				"type":     block.TypeParagraph,
				"props": map[string]any{
					"text": []map[string]any{{"t": "text", "v": "Initial paragraph"}},
				},
			},
		},
	})
	recInsert := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{
		"Idempotency-Key": idemKey1,
	}, insertBody)
	if recInsert.Code != http.StatusOK {
		t.Fatalf("insert op: got %d body=%s", recInsert.Code, recInsert.Body.String())
	}
	if recInsert.Header().Get("Idempotent-Replayed") != "" {
		t.Fatal("first request must not set Idempotent-Replayed")
	}
	var insertResp page.BatchResponse
	_ = json.Unmarshal(recInsert.Body.Bytes(), &insertResp)
	if insertResp.PageVersion != 2 || len(insertResp.Applied) != 1 || insertResp.Applied[0].BlockVersion != 1 {
		t.Fatalf("unexpected insert response: %+v", insertResp)
	}

	// 2. Idempotent replay with same key + same body -> 200 + Idempotent-Replayed: true
	recReplay := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{
		"Idempotency-Key": idemKey1,
	}, insertBody)
	if recReplay.Code != http.StatusOK || recReplay.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("idempotent replay: code=%d header=%q", recReplay.Code, recReplay.Header().Get("Idempotent-Replayed"))
	}

	// Same key + different body -> 409 idempotency_key_reused
	diffBody, _ := json.Marshal(map[string]any{
		"base_version": 2,
		"atomic":       true,
		"ops": []map[string]any{
			{"op_id": ids.New(), "kind": "insert_block", "block_id": ids.New(), "type": "divider", "props": map[string]any{}},
		},
	})
	recReuseDiff := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{
		"Idempotency-Key": idemKey1,
	}, diffBody)
	if recReuseDiff.Code != http.StatusConflict {
		t.Fatalf("reused idempotency key different body: got %d, want 409", recReuseDiff.Code)
	}

	// Missing/unflushed block_id on lease acquire -> 404 not_found (never 500 FK failure)
	missingLeaseReq, _ := json.Marshal(map[string]any{"block_id": ids.New(), "field": "text", "conn_id": connA})
	recMissingLease := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", ownerCookies, ownerCSRF, nil, missingLeaseReq)
	if recMissingLease.Code != http.StatusNotFound {
		t.Fatalf("acquire lease on missing block: got %d, want 404; body=%s", recMissingLease.Code, recMissingLease.Body.String())
	}

	// 3. Lease acquisition (A7), conflict on second user / second tab, expiry + 3s grace takeover, release (A8)
	leaseReq, _ := json.Marshal(map[string]any{"block_id": blockID, "field": "text", "conn_id": connA})
	recLease := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", ownerCookies, ownerCSRF, nil, leaseReq)
	if recLease.Code != http.StatusOK {
		t.Fatalf("acquire lease: got %d body=%s", recLease.Code, recLease.Body.String())
	}
	var leaseResp struct {
		Lease page.Lease `json:"lease"`
	}
	_ = json.Unmarshal(recLease.Body.Bytes(), &leaseResp)

	// Another user attempting to acquire lease on live block -> 409 lease_held
	leaseReqB, _ := json.Marshal(map[string]any{"block_id": blockID, "field": "text", "conn_id": connB})
	recLeaseConflict := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", colleagueCookies, colleagueCSRF, nil, leaseReqB)
	if recLeaseConflict.Code != http.StatusConflict {
		t.Fatalf("colleague lease acquire while held: got %d, want 409", recLeaseConflict.Code)
	}

	// Same user, different tab -> 409 lease_held
	leaseReqTab2, _ := json.Marshal(map[string]any{"block_id": blockID, "field": "text", "conn_id": "tab-owner-2"})
	recTab2 := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", ownerCookies, ownerCSRF, nil, leaseReqTab2)
	if recTab2.Code != http.StatusConflict {
		t.Fatalf("same user second tab lease acquire: got %d, want 409", recTab2.Code)
	}

	// Update text with valid lease -> succeeds, increments block_version & page_version
	updateBody, _ := json.Marshal(map[string]any{
		"base_version": 2,
		"atomic":       true,
		"client_id":    connA,
		"ops": []map[string]any{
			{
				"op_id":         ids.New(),
				"kind":          "update_text",
				"block_id":      blockID,
				"block_version": 1,
				"field":         "text",
				"lease_id":      leaseResp.Lease.ID,
				"spans": []map[string]any{
					{"t": "text", "v": "Updated <script>alert(1)</script> text"},
				},
			},
		},
	})
	recUpdate := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{
		"Idempotency-Key": ids.New(),
	}, updateBody)
	if recUpdate.Code != http.StatusOK {
		t.Fatalf("update_text with lease: got %d body=%s", recUpdate.Code, recUpdate.Body.String())
	}
	var updateResp page.BatchResponse
	_ = json.Unmarshal(recUpdate.Body.Bytes(), &updateResp)
	if updateResp.PageVersion != 3 || updateResp.Applied[0].BlockVersion != 2 {
		t.Fatalf("unexpected update response: %+v", updateResp)
	}

	// Stale structural batch (base_version=1 != current 3) -> 409 stale_page
	staleBody, _ := json.Marshal(map[string]any{
		"base_version": 1,
		"atomic":       true,
		"ops":          []map[string]any{{"op_id": ids.New(), "kind": "insert_block", "block_id": ids.New(), "type": "divider", "props": map[string]any{}}},
	})
	recStale := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{
		"Idempotency-Key": ids.New(),
	}, staleBody)
	if recStale.Code != http.StatusConflict {
		t.Fatalf("stale structural batch: got %d, want 409", recStale.Code)
	}

	// Unsafe javascript: link href rejected with 422 validation_failed
	badLinkBody, _ := json.Marshal(map[string]any{
		"base_version": 3,
		"atomic":       true,
		"ops": []map[string]any{
			{
				"op_id":         ids.New(),
				"kind":          "update_text",
				"block_id":      blockID,
				"block_version": 2,
				"lease_id":      leaseResp.Lease.ID,
				"spans":         []map[string]any{{"t": "link", "v": "Click", "href": "javascript:alert(1)"}},
			},
		},
	})
	recBadLink := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{
		"Idempotency-Key": ids.New(),
	}, badLinkBody)
	if recBadLink.Code != http.StatusUnprocessableEntity {
		t.Fatalf("javascript: link href: got %d, want 422; body=%s", recBadLink.Code, recBadLink.Body.String())
	}

	// 4. H7 page render shows escaped text, active lease in #page-bootstrap, islands/editor.js, and ETag "p3"
	recPage := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg.ID, ownerCookies, nil)
	if recPage.Code != http.StatusOK {
		t.Fatalf("H7 GET page: got %d body=%s", recPage.Code, recPage.Body.String())
	}
	if recPage.Header().Get("ETag") != `"p3"` {
		t.Fatalf("expected ETag \"p3\", got %q", recPage.Header().Get("ETag"))
	}
	html := recPage.Body.String()
	if strings.Contains(html, "<script>alert(1)</script>") || !strings.Contains(html, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("XSS escaping failed on H7 block render:\n%s", html)
	}
	if !strings.Contains(html, "islands/editor.js") || !strings.Contains(html, leaseResp.Lease.ID) {
		t.Fatalf("expected editor.js and active lease in H7 page HTML")
	}
	if strings.Contains(html, "is editing") {
		t.Fatalf("own active lease must not render self-lock pill in SSR HTML")
	}
	recColleaguePage := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg.ID, colleagueCookies, nil)
	if recColleaguePage.Code != http.StatusOK || !strings.Contains(recColleaguePage.Body.String(), "Maya Editor is editing") {
		t.Fatalf("expected colleague GET page to render remote holder lease pill, got %d", recColleaguePage.Code)
	}

	// 5. Advance 16s (past 15s TTL, inside 3s grace) -> takeover still denied; advance +3s -> colleague acquires!
	env.advance(16 * time.Second)
	recGrace := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", colleagueCookies, colleagueCSRF, nil, leaseReqB)
	if recGrace.Code != http.StatusConflict {
		t.Fatalf("lease takeover during 3s grace: got %d, want 409", recGrace.Code)
	}
	env.advance(3 * time.Second)
	recTakeover := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", colleagueCookies, colleagueCSRF, nil, leaseReqB)
	if recTakeover.Code != http.StatusOK {
		t.Fatalf("lease takeover after TTL+grace: got %d body=%s", recTakeover.Code, recTakeover.Body.String())
	}

	// Colleague releases lease via A8 (DELETE /api/v1/pages/{pageID}/leases/{blockID})
	recRelease := doAuthedJSONWithHeaders(env, http.MethodDelete, base+"/api/v1/pages/"+pg.ID+"/leases/"+blockID+"?field=text&conn_id="+connB, colleagueCookies, colleagueCSRF, nil, nil)
	if recRelease.Code != http.StatusNoContent {
		t.Fatalf("DELETE lease: got %d body=%s", recRelease.Code, recRelease.Body.String())
	}

	// 6. A5 Snapshot: full, ?since=2 delta, and ?ids= filter
	recSnapFull := doAuthedForm(env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/snapshot", ownerCookies, nil)
	if recSnapFull.Code != http.StatusOK {
		t.Fatalf("GET snapshot: got %d", recSnapFull.Code)
	}
	var snapFull page.Snapshot
	_ = json.Unmarshal(recSnapFull.Body.Bytes(), &snapFull)
	if snapFull.PageVersion != 3 || len(snapFull.Blocks) != 1 {
		t.Fatalf("unexpected full snapshot: %+v", snapFull)
	}

	recSnapSince := doAuthedForm(env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/snapshot?since=2", ownerCookies, nil)
	if recSnapSince.Code != http.StatusOK {
		t.Fatalf("GET snapshot?since=2: got %d", recSnapSince.Code)
	}
	var snapSince page.Snapshot
	_ = json.Unmarshal(recSnapSince.Body.Bytes(), &snapSince)
	if len(snapSince.Blocks) != 1 || snapSince.Blocks[0].Version != 2 {
		t.Fatalf("unexpected since=2 snapshot: %+v", snapSince)
	}

	recSnapIDs := doAuthedForm(env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/snapshot?ids="+blockID, ownerCookies, nil)
	if recSnapIDs.Code != http.StatusOK {
		t.Fatalf("GET snapshot?ids=: got %d", recSnapIDs.Code)
	}
}

func TestD2StandaloneZeroPortOpsAndWindowPagination(t *testing.T) {
	env := newTestEnv(t, false, true)
	ctx := context.Background()

	// Find standalone local workspace and welcome page
	ws, err := env.store.GetWorkspaceBySlug(ctx, "local")
	if err != nil {
		t.Fatal(err)
	}
	pages, err := env.store.ListSidebarPages(ctx, ws.ID, env.server.deps.StandaloneOwner.UserID)
	if err != nil || len(pages) == 0 {
		t.Fatalf("ListSidebarPages: %v", err)
	}
	pg := pages[0]

	// Seed 505 blocks (5 root blocks + 500 nested children across those 5 parents, <= 200 per parent)
	// to verify H7 initial 500 cap + HasMoreBlocks + A5 200-block window.
	rootIDs := make([]string, 5)
	for i := range rootIDs {
		rootIDs[i] = ids.New()
	}
	rootOps := make([]map[string]any, 0, len(rootIDs))
	for i, rid := range rootIDs {
		rootOps = append(rootOps, map[string]any{
			"op_id":    ids.New(),
			"kind":     "insert_block",
			"block_id": rid,
			"type":     "paragraph",
			"props": map[string]any{
				"text": []map[string]any{{"t": "text", "v": fmt.Sprintf("Root %d", i)}},
			},
		})
	}
	rootBody, _ := json.Marshal(map[string]any{
		"base_version": int64(pg.Version),
		"atomic":       true,
		"ops":          rootOps,
	})
	reqRoots := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/pages/"+pg.ID+"/ops", bytes.NewReader(rootBody))
	reqRoots.Header.Set("Content-Type", "application/json")
	reqRoots.Header.Set("Idempotency-Key", ids.New())
	if rec := env.serve(reqRoots); rec.Code != http.StatusOK {
		t.Fatalf("standalone root batch: got %d body=%s", rec.Code, rec.Body.String())
	}

	batchOps := make([]map[string]any, 0, 100)
	for batchIdx := 0; batchIdx < 5; batchIdx++ {
		batchOps = batchOps[:0]
		parentID := rootIDs[batchIdx]
		for i := 0; i < 100; i++ {
			batchOps = append(batchOps, map[string]any{
				"op_id":     ids.New(),
				"kind":      "insert_block",
				"block_id":  ids.New(),
				"parent_id": parentID,
				"type":      "paragraph",
				"props": map[string]any{
					"text": []map[string]any{{"t": "text", "v": fmt.Sprintf("Child %d-%d", batchIdx, i)}},
				},
			})
		}
		body, _ := json.Marshal(map[string]any{
			"base_version": int64(pg.Version + 1 + batchIdx),
			"atomic":       true,
			"ops":          batchOps,
		})
		req := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/pages/"+pg.ID+"/ops", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", ids.New())
		rec := env.serve(req)
		if rec.Code != http.StatusOK {
			t.Fatalf("standalone batch %d: got %d body=%s", batchIdx, rec.Code, rec.Body.String())
		}
	}

	recPage := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost/w/local/p/"+pg.ID, nil))
	if recPage.Code != http.StatusOK {
		t.Fatalf("standalone GET page with 505 blocks: got %d", recPage.Code)
	}
	html := recPage.Body.String()
	if !strings.Contains(html, "load-more-blocks") || recPage.Header().Get("ETag") != `"p7"` {
		t.Fatalf("expected load-more-blocks button and ETag \"p7\", etag=%q", recPage.Header().Get("ETag"))
	}

	// Fetch remaining 5 blocks via A5 200-block window
	recWin := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost/api/v1/pages/"+pg.ID+"/snapshot?limit=200&offset=500", nil))
	if recWin.Code != http.StatusOK {
		t.Fatalf("standalone window snapshot: got %d body=%s", recWin.Code, recWin.Body.String())
	}
	var snapWin page.Snapshot
	_ = json.Unmarshal(recWin.Body.Bytes(), &snapWin)
	if len(snapWin.Blocks) != 5 {
		t.Fatalf("expected 5 remaining blocks in window offset=500, got %d", len(snapWin.Blocks))
	}
}
