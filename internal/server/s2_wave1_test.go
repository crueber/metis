package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	tss, err := env.store.ListTeamspaces(ctx, ws.ID, false)
	if err != nil || len(tss) == 0 {
		t.Fatalf("ListTeamspaces: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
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
// - moving a collection cascades teamspace/owner changes to its row pages and enforces target ACLs
func TestS2Wave1TrashRestoreFTSAndCollectionMove(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "s2w1-trash@example.com", "Trash Owner", "StrongPass!1234")
	editor, editorCookies, _ := loginTestUser(t, env, "s2w1-editor@example.com", "TS Editor", "StrongPass!1234")

	ws, err := env.store.CreateWorkspace(ctx, "s2w1-trash", "S2W1 Trash WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	addMemberToWS(t, env, ws.ID, editor.ID, "member")
	teamspace, err := env.store.CreateTeamspace(ctx, ws.ID, "engineering", "Engineering", "accent", "", "viewer")
	if err != nil {
		t.Fatalf("create teamspace: %v", err)
	}
	if _, err := env.store.UpsertTeamspaceMembership(ctx, ws.ID, teamspace.ID, editor.ID, "editor", &owner.ID, env.now); err != nil {
		t.Fatalf("add teamspace editor: %v", err)
	}

	parent, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &teamspace.ID,
		Title:       "Parent Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		TeamspaceID:  &teamspace.ID,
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

	// Create a private collection with a row, then move the collection into Engineering teamspace.
	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/collections", ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
		"workspace_id": ws.ID,
		"name":         "Private Tracker",
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create private collection: %d %s", rec.Code, rec.Body.String())
	}
	var collResp struct {
		Collection struct {
			ID     string `json:"id"`
			PageID string `json:"page_id"`
		} `json:"collection"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &collResp); err != nil {
		t.Fatal(err)
	}

	rec = doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/collections/"+collResp.Collection.ID+"/rows", ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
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

	// Before move, teamspace editor cannot view the private row.
	rec = doAuthedForm(env, http.MethodGet, "https://metis.example.com/api/v1/pages/"+rowResp.Row.PageID+"/snapshot", editorCookies, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("editor should get 403 on private row before move, got %d", rec.Code)
	}

	// Owner moves collection into Engineering teamspace.
	rec = doAuthedJSONWithHeaders(env, http.MethodPatch, "https://metis.example.com/api/v1/pages/"+collResp.Collection.PageID, ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
		"teamspace_id": teamspace.ID,
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("move collection: %d %s", rec.Code, rec.Body.String())
	}

	// After move, row inherits teamspace_id and clears owner_member_id -> teamspace editor can access it.
	movedRow, err := env.store.GetPageByID(ctx, ws.ID, rowResp.Row.PageID)
	if err != nil || movedRow.TeamspaceID == nil || *movedRow.TeamspaceID != teamspace.ID || movedRow.OwnerMemberID != nil {
		t.Fatalf("row did not inherit moved collection container: %+v err=%v", movedRow, err)
	}
	rec = doAuthedForm(env, http.MethodGet, "https://metis.example.com/api/v1/pages/"+rowResp.Row.PageID+"/snapshot", editorCookies, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("editor should access row after collection moved into teamspace, got %d %s", rec.Code, rec.Body.String())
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
