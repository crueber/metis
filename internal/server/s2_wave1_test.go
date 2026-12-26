package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

// TestS2Wave1LeaseAndVersionInvariants verifies RUN-07, BE-16, and BE-17:
// - same-user second tab omitting lease_id is rejected with 409 lease_held
// - merge against a leased block without lease_id is rejected with 409 lease_held
// - block_version: 0 on existing blocks is rejected with 409 text_conflict
// - SweepRealtime emits FrameLease{State:"expired"} when leases expire
func TestS2Wave1LeaseAndVersionInvariants(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	owner, cookies, csrf := loginTestUser(t, env, "s2w1-lease@example.com", "Lease Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "s2w1-lease", "S2W1 Lease WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Lease Test Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	b1, b2 := ids.New(), ids.New()
	rec := doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"ops": []map[string]any{
			{"op_id": ids.New(), "op": "insert", "client_block_id": b1, "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Alpha"}}}},
			{"op_id": ids.New(), "op": "insert", "client_block_id": b2, "after_id": b1, "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Beta"}}}},
		},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("insert blocks: %d %s", rec.Code, rec.Body.String())
	}

	// Acquire lease from Tab 1.
	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/leases", cookies, csrf, nil, mustJSON(t, map[string]any{
		"block_id": b1,
		"field":    "text",
		"conn_id":  "tab-1",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("acquire lease: %d %s", rec.Code, rec.Body.String())
	}
	var leaseResp struct {
		Lease struct {
			ID string `json:"id"`
		} `json:"lease"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &leaseResp); err != nil {
		t.Fatal(err)
	}
	leaseID := leaseResp.Lease.ID

	// 1. Same user, second tab omitting lease_id -> 409 lease_held.
	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": 2,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_text",
			"block_id":      b1,
			"block_version": 1,
			"props":         map[string]any{"text": []map[string]any{{"t": "text", "v": "Hijack"}}},
		}},
	}))
	if rec.Code != http.StatusConflict {
		t.Fatalf("same-user second tab without lease_id expected 409, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Merge into leased block without lease_id -> 409 lease_held.
	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": 2,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":    ids.New(),
			"op":       "merge",
			"block_id": b2,
			"into_id":  b1,
		}},
	}))
	if rec.Code != http.StatusConflict {
		t.Fatalf("merge without lease_id expected 409, got %d %s", rec.Code, rec.Body.String())
	}

	// 3. block_version: 0 on existing block must be rejected with 409 across update_props, split, convert.
	for _, tc := range []struct {
		name string
		op   map[string]any
	}{
		{"update_props", map[string]any{"op_id": ids.New(), "op": "update_props", "block_id": b1, "block_version": 0, "lease_id": leaseID, "patch": map[string]any{"checked": true}}},
		{"split", map[string]any{"op_id": ids.New(), "op": "split", "block_id": b1, "block_version": 0, "into_id": ids.New(), "offset": 2, "lease_id": leaseID}},
		{"convert", map[string]any{"op_id": ids.New(), "op": "convert", "block_id": b1, "block_version": 0, "type": "heading", "lease_id": leaseID}},
	} {
		rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
			"base_version": 2,
			"atomic":       true,
			"ops":          []map[string]any{tc.op},
		}))
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s with block_version=0 expected 409, got %d %s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 4. Advance clock past 15s TTL and sweep -> must emit FrameLease{State:"expired"} on hub.
	var expiredFrames []realtime.Frame
	unsub := env.server.Hub().RegisterLocalSink(ws.ID, owner.ID, func(_ string, payload any) {
		if f, ok := payload.(realtime.Frame); ok && f.Type == realtime.FrameLease && f.State == "expired" {
			expiredFrames = append(expiredFrames, f)
		}
	})
	defer unsub()

	env.nowMu.Lock()
	env.now = env.now.Add(20 * time.Second)
	env.nowMu.Unlock()
	env.server.SweepRealtime(ctx)
	if len(expiredFrames) != 1 || expiredFrames[0].BlockID != b1 {
		t.Fatalf("expected 1 expired lease frame for %s, got %+v", b1, expiredFrames)
	}
}

// TestS2Wave1TrashRestoreFTSAndCollectionMove verifies BE-07/08 & RUN-05/06:
// - deleting a parent soft-deletes children; restoring the parent restores children and rebuilds block_fts
// - moving a collection under a shared workspace parent cascades owner changes to its row pages and enforces target ACLs
func TestS2Wave1TrashRestoreFTSAndCollectionMove(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "s2w1-trash@example.com", "Trash Owner", "StrongPass!1234")
	editor, editorCookies, _ := loginTestUser(t, env, "s2w1-editor@example.com", "WS Editor", "StrongPass!1234")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "s2w1-trash", "S2W1 Trash WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	addMemberToWS(t, env, ws.ID, editor.ID, "member")
	ownerMem, err := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	parent, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Parent Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &parent.ID,
		Title:        "Child Spec",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+child.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": child.Version,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": ids.New(),
			"type":            "paragraph",
			"props":           map[string]any{"text": []map[string]any{{"t": "text", "v": "QuantumPlatypusUniqueToken"}}},
		}},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("insert child block: %d %s", rec.Code, rec.Body.String())
	}

	// Delete parent -> child is hidden and not searchable.
	rec = doAuthedJSONWithHeaders(env, http.MethodDelete, "https://metis.example.com/api/v1/pages/"+parent.ID, ownerCookies, ownerCSRF, nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete parent: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAuthedForm(env, http.MethodGet, "https://metis.example.com/api/v1/search?q=QuantumPlatypusUniqueToken&workspace_id="+ws.ID, ownerCookies, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "QuantumPlatypusUniqueToken") {
		t.Fatalf("deleted child block should not appear in search: %d %s", rec.Code, rec.Body.String())
	}

	// Restore parent -> child must also be restored AND FTS rebuilt so search finds it again.
	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+parent.ID+"/restore", ownerCookies, ownerCSRF, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore parent: %d %s", rec.Code, rec.Body.String())
	}
	restoredChild, err := env.store.GetPageByID(ctx, ws.ID, child.ID)
	if err != nil || restoredChild.DeletedAt != nil {
		t.Fatalf("expected child restored alongside parent, got err=%v deleted_at=%v", err, restoredChild.DeletedAt)
	}
	rec = doAuthedForm(env, http.MethodGet, "https://metis.example.com/api/v1/search?q=QuantumPlatypusUniqueToken&workspace_id="+ws.ID, ownerCookies, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), child.ID) {
		t.Fatalf("restored child block should be searchable again: %d %s", rec.Code, rec.Body.String())
	}

	// Create a private collection with a row (owned privately by owner), then move it under shared parent.
	privColl, collHostPg, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Private Tracker",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("create private collection: %v", err)
	}
	// Ensure private ownership (in shared workspace owner_member_id isolates page to ownerMem)
	if _, err := env.store.Writer().ExecContext(ctx, `UPDATE page SET owner_member_id = ? WHERE workspace_id = ? AND id = ?;`, ownerMem.ID, ws.ID, collHostPg.ID); err != nil {
		t.Fatal(err)
	}

	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/collections/"+privColl.ID+"/rows", ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
		"title": "Secret Row",
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create row: %d %s", rec.Code, rec.Body.String())
	}
	var rowResp struct {
		Row struct {
			PageID string `json:"page_id"`
		} `json:"row"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rowResp); err != nil {
		t.Fatal(err)
	}

	// Before move, editor cannot view the private row (404 per B6).
	rec = doAuthedForm(env, http.MethodGet, "https://metis.example.com/api/v1/pages/"+rowResp.Row.PageID+"/snapshot", editorCookies, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("editor should get 404 on private row before move, got %d", rec.Code)
	}

	// Owner moves collection under shared parent page.
	rec = doAuthedJSONWithHeaders(env, http.MethodPatch, "https://metis.example.com/api/v1/pages/"+collHostPg.ID, ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
		"parent_page_id": parent.ID,
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("move collection: %d %s", rec.Code, rec.Body.String())
	}

	// After move, row clears owner_member_id and editor can access it.
	movedRow, err := env.store.GetPageByID(ctx, ws.ID, rowResp.Row.PageID)
	if err != nil || movedRow.OwnerMemberID != nil {
		t.Fatalf("row did not inherit moved collection container: %+v err=%v", movedRow, err)
	}
	rec = doAuthedForm(env, http.MethodGet, "https://metis.example.com/api/v1/pages/"+rowResp.Row.PageID+"/snapshot", editorCookies, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("editor should access row after collection moved under shared parent, got %d %s", rec.Code, rec.Body.String())
	}
}

// TestS2Wave1SnapshotHasMoreAndETagInvalidation verifies BE-23 and BE-24:
// - page with >500 blocks reports true total count and has_more:true
// - resolving a comment thread or patching a collection view changes the page ETag (200, not stale 304)
func TestS2Wave1SnapshotHasMoreAndETagInvalidation(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	owner, cookies, csrf := loginTestUser(t, env, "s2w1-etag@example.com", "ETag Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "s2w1-etag", "S2W1 ETag WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	rec := doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/collections", cookies, csrf, nil, mustJSON(t, map[string]any{
		"workspace_id": ws.ID,
		"name":         "ETag Tracker",
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create collection: %d %s", rec.Code, rec.Body.String())
	}
	var collResp struct {
		Collection struct {
			ID            string `json:"id"`
			PageID        string `json:"page_id"`
			DefaultViewID string `json:"default_view_id"`
		} `json:"collection"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &collResp); err != nil {
		t.Fatal(err)
	}
	pageID := collResp.Collection.PageID

	// Seed 505 blocks directly via store to verify >500 window pagination + true total count.
	now := env.now
	err = env.store.WithTx(ctx, func(tx *sql.Tx) error {
		for i := 0; i < 505; i++ {
			b := store.Block{
				ID:          ids.New(),
				WorkspaceID: ws.ID,
				PageID:      pageID,
				Type:        "paragraph",
				OrderKey:    fmt.Sprintf("a%04d", i),
				Depth:       0,
				Props:       `{"text":[{"t":"text","v":"line"}]}`,
				PlainText:   "line",
				Version:     1,
				CreatedBy:   owner.ID,
				UpdatedBy:   owner.ID,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			if _, err := env.store.InsertBlockTx(ctx, tx, b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed 505 blocks: %v", err)
	}

	// Windowed snapshot must report has_more:true and total:505.
	rec = doAuthedForm(env, http.MethodGet, "https://metis.example.com/api/v1/pages/"+pageID+"/snapshot?limit=100&offset=0", cookies, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("window snapshot: %d %s", rec.Code, rec.Body.String())
	}
	var snap struct {
		HasMore bool              `json:"has_more"`
		Total   int               `json:"total"`
		Blocks  []json.RawMessage `json:"blocks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if !snap.HasMore || snap.Total != 505 || len(snap.Blocks) != 100 {
		t.Fatalf("unexpected windowed snapshot metadata: has_more=%v total=%d len=%d", snap.HasMore, snap.Total, len(snap.Blocks))
	}

	// SSR page must include total_blocks:505 and return an ETag.
	pageURL := fmt.Sprintf("https://metis.example.com/w/%s/p/%s", ws.Slug, pageID)
	getPageWithETag := func(ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, pageURL, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		r := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(r, req)
		return r
	}

	rec = getPageWithETag("")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET page: %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"total_blocks":505`) {
		t.Fatalf("expected SSR bootstrap total_blocks=505")
	}
	etag1 := rec.Header().Get("ETag")
	if etag1 == "" {
		t.Fatalf("expected non-empty ETag on SSR page")
	}

	// Create and resolve a comment thread -> ETag must change (no stale 304).
	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pageID+"/threads", cookies, csrf, nil, mustJSON(t, map[string]any{
		"text": "First comment",
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create thread: %d %s", rec.Code, rec.Body.String())
	}
	var thResp struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &thResp); err != nil {
		t.Fatal(err)
	}

	rec = getPageWithETag(etag1)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after thread create (ETag invalidated), got %d", rec.Code)
	}
	etag2 := rec.Header().Get("ETag")
	if etag2 == etag1 {
		t.Fatalf("ETag did not change after thread create: %q", etag2)
	}

	rec = doAuthedJSONWithHeaders(env, http.MethodPatch, "https://metis.example.com/api/v1/threads/"+thResp.Thread.ID, cookies, csrf, nil, mustJSON(t, map[string]any{
		"status": "resolved",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve thread: %d %s", rec.Code, rec.Body.String())
	}
	rec = getPageWithETag(etag2)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after thread resolve, got %d", rec.Code)
	}
	etag3 := rec.Header().Get("ETag")
	if etag3 == etag2 {
		t.Fatalf("ETag did not change after thread resolve: %q", etag3)
	}

	// Patch collection view -> ETag must change again.
	rec = doAuthedJSONWithHeaders(env, http.MethodPatch, "https://metis.example.com/api/v1/views/"+collResp.Collection.DefaultViewID, cookies, csrf, nil, mustJSON(t, map[string]any{
		"name": "Updated View Name",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("patch view: %d %s", rec.Code, rec.Body.String())
	}
	rec = getPageWithETag(etag3)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after view patch, got %d", rec.Code)
	}
	etag4 := rec.Header().Get("ETag")
	if etag4 == etag3 {
		t.Fatalf("ETag did not change after view patch: %q", etag4)
	}
}

func TestLeaseStaleDeleteAndHubDisconnectRelease(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "lease-dc-owner@example.com", "Lease DC Owner", "StrongPass!1234")
	colleague, colleagueCookies, colleagueCSRF := loginTestUser(t, env, "lease-dc-colleague@example.com", "Lease DC Colleague", "StrongPass!1234")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "lease-dc-ws", "Lease DC WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	addMemberToWS(t, env, ws.ID, colleague.ID, "member")

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Lease Stale & Disconnect",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	b1, b2 := ids.New(), ids.New()
	rec := doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"ops": []map[string]any{
			{"op_id": ids.New(), "op": "insert", "client_block_id": b1, "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Block 1"}}}},
			{"op_id": ids.New(), "op": "insert", "client_block_id": b2, "after_id": b1, "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Block 2"}}}},
		},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("insert blocks: %d %s", rec.Code, rec.Body.String())
	}

	var mu sync.Mutex
	var leaseFrames []realtime.Frame
	unsub := env.server.Hub().RegisterLocalSink(ws.ID, colleague.ID, func(_ string, payload any) {
		if f, ok := payload.(realtime.Frame); ok && f.Type == realtime.FrameLease {
			mu.Lock()
			leaseFrames = append(leaseFrames, f)
			mu.Unlock()
		}
	})
	defer unsub()

	// 1. Acquire lOld on tab-1, release it, acquire lNew on tab-2, then replay stale DELETE?lease_id=lOld.ID.
	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/leases", ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
		"block_id": b1, "field": "text", "conn_id": "tab-1",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("acquire lOld: %d %s", rec.Code, rec.Body.String())
	}
	var oldResp struct {
		Lease struct {
			ID string `json:"id"`
		} `json:"lease"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &oldResp); err != nil {
		t.Fatal(err)
	}
	oldLeaseID := oldResp.Lease.ID

	rec = doAuthedJSONWithHeaders(env, http.MethodDelete, "https://metis.example.com/api/v1/pages/"+pg.ID+"/leases/"+b1+"?field=text&conn_id=tab-1&lease_id="+oldLeaseID, ownerCookies, ownerCSRF, nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("release lOld: %d %s", rec.Code, rec.Body.String())
	}

	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/leases", ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
		"block_id": b1, "field": "text", "conn_id": "tab-2",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("acquire lNew: %d %s", rec.Code, rec.Body.String())
	}
	var newResp struct {
		Lease struct {
			ID string `json:"id"`
		} `json:"lease"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &newResp); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	leaseFrames = nil
	mu.Unlock()

	rec = doAuthedJSONWithHeaders(env, http.MethodDelete, "https://metis.example.com/api/v1/pages/"+pg.ID+"/leases/"+b1+"?field=text&conn_id=tab-1&lease_id="+oldLeaseID, ownerCookies, ownerCSRF, nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("stale DELETE lease expected 204, got %d %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	gotAfterStale := append([]realtime.Frame(nil), leaseFrames...)
	mu.Unlock()
	if len(gotAfterStale) != 0 {
		t.Fatalf("stale DELETE must not broadcast released frame, got %+v", gotAfterStale)
	}

	// lNew must still be active and block colleague.
	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/leases", colleagueCookies, colleagueCSRF, nil, mustJSON(t, map[string]any{
		"block_id": b1, "field": "text", "conn_id": "tab-colleague",
	}))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected lNew to still block colleague (409), got %d %s", rec.Code, rec.Body.String())
	}
	if active := env.server.pageSvc.Leases().ListActive(ctx, pg.ID); len(active) != 1 || active[0].ID != newResp.Lease.ID {
		t.Fatalf("expected active lease %s, got %+v", newResp.Lease.ID, active)
	}

	// 2. Hub OnDisconnect immediately releases leases held by the disconnected WebSocket client_id.
	ts := httptest.NewServer(env.server.Handler())
	defer ts.Close()
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http")

	ticketRec := doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/ws-ticket", ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]string{"workspace_id": ws.ID}))
	if ticketRec.Code != http.StatusOK {
		t.Fatalf("ws-ticket: %d %s", ticketRec.Code, ticketRec.Body.String())
	}
	var ticketOut struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(ticketRec.Body.Bytes(), &ticketOut)

	wsConn, _, err := websocket.Dial(ctx, wsBase+"/api/v1/ws?ticket="+ticketOut.Ticket, &websocket.DialOptions{
		Subprotocols: []string{realtime.Subprotocol},
		HTTPHeader:   http.Header{"Origin": []string{"https://metis.example.com"}},
	})
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer wsConn.CloseNow()

	readWSFrame := func() realtime.Frame {
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, raw, rerr := wsConn.Read(rctx)
		if rerr != nil {
			t.Fatalf("wsConn.Read: %v", rerr)
		}
		var f realtime.Frame
		if jerr := json.Unmarshal(raw, &f); jerr != nil {
			t.Fatalf("unmarshal ws frame: %v", jerr)
		}
		return f
	}
	if hello := readWSFrame(); hello.Type != realtime.FrameHello {
		t.Fatalf("expected hello frame, got %+v", hello)
	}
	subRaw, _ := json.Marshal(map[string]any{
		"type":      realtime.FrameSub,
		"client_id": "tab-ws-1",
		"topics":    []string{"page:" + pg.ID},
	})
	if err := wsConn.Write(ctx, websocket.MessageText, subRaw); err != nil {
		t.Fatalf("wsConn.Write sub: %v", err)
	}
	if subAck := readWSFrame(); subAck.Type != realtime.FrameSubscribed {
		t.Fatalf("expected subscribed frame, got %+v", subAck)
	}

	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/leases", ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
		"block_id": b2, "field": "text", "conn_id": "tab-ws-1",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("acquire lease on b2: %d %s", rec.Code, rec.Body.String())
	}

	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/leases", colleagueCookies, colleagueCSRF, nil, mustJSON(t, map[string]any{
		"block_id": b2, "field": "text", "conn_id": "tab-colleague",
	}))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected b2 lease to block colleague (409), got %d %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	leaseFrames = nil
	mu.Unlock()

	// Disconnect WS -> OnDisconnect must immediately release b2 and broadcast "released".
	_ = wsConn.Close(websocket.StatusNormalClosure, "tab closed")

	deadline := time.Now().Add(2 * time.Second)
	var releasedFrame *realtime.Frame
	for time.Now().Before(deadline) {
		mu.Lock()
		for i := range leaseFrames {
			if leaseFrames[i].BlockID == b2 && leaseFrames[i].State == "released" {
				f := leaseFrames[i]
				releasedFrame = &f
				break
			}
		}
		mu.Unlock()
		if releasedFrame != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if releasedFrame == nil || releasedFrame.OriginConn != "tab-ws-1" {
		t.Fatalf("expected released lease frame for b2 originConn=tab-ws-1 after WS disconnect, got %+v", releasedFrame)
	}

	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/leases", colleagueCookies, colleagueCSRF, nil, mustJSON(t, map[string]any{
		"block_id": b2, "field": "text", "conn_id": "tab-colleague",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected colleague to acquire b2 immediately after WS disconnect, got %d %s", rec.Code, rec.Body.String())
	}
}
