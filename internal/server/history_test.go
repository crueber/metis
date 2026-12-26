package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestPageVersionHistoryAPIAndACL(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "hist-alice@acme.test", "Alice Hist", "CorrectHorseBattery1!")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "hist-bob@acme.test", "Bob Viewer", "CorrectHorseBattery2!")

	ws, err := env.store.CreateWorkspace(ctx, "hist-ws", "Hist WS", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', datetime('now'), datetime('now'));`,
		ids.New(), ws.ID, bob.ID,
	); err != nil {
		t.Fatalf("insert member membership: %v", err)
	}

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "History Spec",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, pg.ID, bob.ID, "view", alice.ID, time.Now().UTC()); err != nil {
		t.Fatalf("UpsertPageACL: %v", err)
	}

	// Commit batch 1: insert block b1
	b1 := ids.New()
	sendOps := func(baseVer int, ops []map[string]any) int {
		body, _ := json.Marshal(map[string]any{
			"base_version": baseVer,
			"atomic":       true,
			"client_id":    "hist-c1",
			"ops":          ops,
		})
		req := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Origin", base)
		req.Header.Set("X-CSRF-Token", aliceCSRF)
		req.Header.Set("Idempotency-Key", ids.New())
		for _, c := range aliceCookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("ops batch failed (%d): %s", rec.Code, rec.Body.String())
		}
		var out struct {
			PageVersion int `json:"page_version"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.PageVersion
	}

	v2 := sendOps(pg.Version, []map[string]any{{
		"op_id":           ids.New(),
		"op":              "insert",
		"client_block_id": b1,
		"type":            "paragraph",
		"props":           map[string]any{"text": []map[string]any{{"t": "text", "v": "Original paragraph"}}},
	}})
	v3 := sendOps(v2, []map[string]any{{
		"op_id":    ids.New(),
		"op":       "delete",
		"block_id": b1,
	}})

	// 1) F6: Viewer Bob CANNOT list history, preview versions, or restore (all 403).
	reqListDeny := httptest.NewRequest(http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/history", nil)
	reqListDeny.Header.Set("Accept", "application/json")
	for _, c := range bobCookies {
		reqListDeny.AddCookie(c)
	}
	recListDeny := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recListDeny, reqListDeny)
	if recListDeny.Code != http.StatusForbidden {
		t.Fatalf("F6: viewer GET /history got %d, want 403: %s", recListDeny.Code, recListDeny.Body.String())
	}

	reqPrevDeny := httptest.NewRequest(http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/history/2", nil)
	reqPrevDeny.Header.Set("Accept", "application/json")
	for _, c := range bobCookies {
		reqPrevDeny.AddCookie(c)
	}
	recPrevDeny := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recPrevDeny, reqPrevDeny)
	if recPrevDeny.Code != http.StatusForbidden {
		t.Fatalf("F6: viewer GET /history/2 got %d, want 403: %s", recPrevDeny.Code, recPrevDeny.Body.String())
	}

	reqDeny := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/history/2/restore", nil)
	reqDeny.Header.Set("Accept", "application/json")
	reqDeny.Header.Set("Origin", base)
	reqDeny.Header.Set("X-CSRF-Token", bobCSRF)
	for _, c := range bobCookies {
		reqDeny.AddCookie(c)
	}
	recDeny := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recDeny, reqDeny)
	if recDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer restore, got %d: %s", recDeny.Code, recDeny.Body.String())
	}

	// 2) Editor/Owner Alice CAN list history, preview v2, and restore v2 -> 200.
	reqList := httptest.NewRequest(http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/history", nil)
	reqList.Header.Set("Accept", "application/json")
	for _, c := range aliceCookies {
		reqList.AddCookie(c)
	}
	recList := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("owner GET /history got %d: %s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		CurrentVersion int  `json:"current_version"`
		CanEdit        bool `json:"can_edit"`
		Sessions       []struct {
			Version        int   `json:"version"`
			EndPageVersion int64 `json:"end_page_version"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal history: %v", err)
	}
	if listResp.CurrentVersion != v3 || !listResp.CanEdit || len(listResp.Sessions) < 1 {
		t.Fatalf("unexpected owner history response: %+v", listResp)
	}

	reqPrev := httptest.NewRequest(http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/history/2", nil)
	reqPrev.Header.Set("Accept", "application/json")
	for _, c := range aliceCookies {
		reqPrev.AddCookie(c)
	}
	recPrev := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recPrev, reqPrev)
	if recPrev.Code != http.StatusOK {
		t.Fatalf("owner GET /history/2 got %d: %s", recPrev.Code, recPrev.Body.String())
	}
	if !bytes.Contains(recPrev.Body.Bytes(), []byte("Original paragraph")) {
		t.Fatalf("expected reconstructed preview text, got %s", recPrev.Body.String())
	}

	reqRes := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/history/2/restore", nil)
	reqRes.Header.Set("Accept", "application/json")
	reqRes.Header.Set("Origin", base)
	reqRes.Header.Set("X-CSRF-Token", aliceCSRF)
	for _, c := range aliceCookies {
		reqRes.AddCookie(c)
	}
	recRes := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recRes, reqRes)
	if recRes.Code != http.StatusOK {
		t.Fatalf("owner POST /history/2/restore got %d: %s", recRes.Code, recRes.Body.String())
	}

	blocks, err := env.store.ListLiveBlocksByPage(ctx, pg.ID)
	if err != nil || len(blocks) != 1 || blocks[0].PlainText != "Original paragraph" {
		t.Fatalf("expected restored live block 'Original paragraph', got blocks=%+v err=%v", blocks, err)
	}
}

func TestPageVersionHistoryCompareUsesSessionStartMinusOne(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "hist2-alice@acme.test", "Alice Hist2", "CorrectHorseBattery1!")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "hist2-bob@acme.test", "Bob Editor", "CorrectHorseBattery2!")

	ws, err := env.store.CreateWorkspace(ctx, "hist2-ws", "Hist2 WS", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', datetime('now'), datetime('now'));`,
		ids.New(), ws.ID, bob.ID,
	); err != nil {
		t.Fatalf("insert member membership: %v", err)
	}

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Grouped History",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, pg.ID, bob.ID, "edit", alice.ID, time.Now().UTC()); err != nil {
		t.Fatalf("UpsertPageACL: %v", err)
	}

	sendOps := func(cookies []*http.Cookie, csrf string, baseVer int, ops []map[string]any) int {
		body, _ := json.Marshal(map[string]any{
			"base_version": baseVer,
			"atomic":       true,
			"client_id":    "hist-c2",
			"ops":          ops,
		})
		req := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Origin", base)
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Idempotency-Key", ids.New())
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("ops batch failed (%d): %s", rec.Code, rec.Body.String())
		}
		var out struct {
			PageVersion int `json:"page_version"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.PageVersion
	}

	b1 := ids.New()
	b2 := ids.New()
	b3 := ids.New()

	// Session 1 (Alice): v2 and v3
	v2 := sendOps(aliceCookies, aliceCSRF, pg.Version, []map[string]any{{
		"op_id": ids.New(), "op": "insert", "client_block_id": b1, "type": "paragraph",
		"props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Alice line 1"}}},
	}})
	v3 := sendOps(aliceCookies, aliceCSRF, v2, []map[string]any{{
		"op_id": ids.New(), "op": "insert", "client_block_id": b2, "after_id": b1, "type": "paragraph",
		"props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Alice line 2"}}},
	}})

	// Session 2 (Bob): v4 and v5 (distinct actor => distinct RevisionSession)
	v4 := sendOps(bobCookies, bobCSRF, v3, []map[string]any{{
		"op_id": ids.New(), "op": "insert", "client_block_id": b3, "after_id": b2, "type": "paragraph",
		"props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Bob line 3"}}},
	}})
	leaseBody, _ := json.Marshal(map[string]any{"block_id": b1, "field": "text", "conn_id": "hist-c2"})
	leaseReq := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", bytes.NewReader(leaseBody))
	leaseReq.Header.Set("Content-Type", "application/json")
	leaseReq.Header.Set("Accept", "application/json")
	leaseReq.Header.Set("Origin", base)
	leaseReq.Header.Set("X-CSRF-Token", bobCSRF)
	for _, c := range bobCookies {
		leaseReq.AddCookie(c)
	}
	leaseRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(leaseRec, leaseReq)
	if leaseRec.Code != http.StatusOK {
		t.Fatalf("acquire lease failed (%d): %s", leaseRec.Code, leaseRec.Body.String())
	}
	var leaseResp struct {
		Lease struct {
			ID string `json:"id"`
		} `json:"lease"`
	}
	_ = json.Unmarshal(leaseRec.Body.Bytes(), &leaseResp)
	v5 := sendOps(bobCookies, bobCSRF, v4, []map[string]any{{
		"op_id": ids.New(), "op": "update_text", "block_id": b1, "block_version": 1, "lease_id": leaseResp.Lease.ID,
		"text": []map[string]any{{"t": "text", "v": "Alice line 1 edited by Bob"}},
	}})

	// Compare Session 2 (end=v5, start=v4) with ?compare=prev -> must compare against v3 (4 - 1 = 3), not v4 (5 - 1)!
	req := httptest.NewRequest(http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/history/5?compare=prev", nil)
	req.Header.Set("Accept", "application/json")
	for _, c := range aliceCookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /history/5?compare=prev got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		PageVersion            int64 `json:"page_version"`
		SessionVersion         int   `json:"session_version"`
		CompareVersion         int64 `json:"compare_version"`
		BaselineVersion        int64 `json:"baseline_version"`
		BaselineSessionVersion int   `json:"baseline_session_version"`
		Diff                   struct {
			BaseVersion   int64 `json:"base_version"`
			TargetVersion int64 `json:"target_version"`
			Summary       struct {
				Added    int `json:"added"`
				Modified int `json:"modified"`
			} `json:"summary"`
		} `json:"diff"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal /history/5: %v", err)
	}
	if resp.CompareVersion != int64(v3) || resp.BaselineVersion != int64(v3) || resp.BaselineSessionVersion != v3 {
		t.Fatalf("expected compare/baseline version %d (session start %d - 1), got compare=%d baseline=%d baseSess=%d",
			v3, v4, resp.CompareVersion, resp.BaselineVersion, resp.BaselineSessionVersion)
	}
	if resp.Diff.Summary.Added != 1 || resp.Diff.Summary.Modified != 1 {
		t.Fatalf("expected both Bob edits in session diff (1 added, 1 modified), got %+v", resp.Diff.Summary)
	}

	// Verify v1 compare=prev returns baseline_version=0 cleanly without error.
	reqV1 := httptest.NewRequest(http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/history/1?compare=prev", nil)
	reqV1.Header.Set("Accept", "application/json")
	for _, c := range aliceCookies {
		reqV1.AddCookie(c)
	}
	recV1 := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recV1, reqV1)
	if recV1.Code != http.StatusOK {
		t.Fatalf("GET /history/1?compare=prev got %d: %s", recV1.Code, recV1.Body.String())
	}
	var respV1 struct {
		BaselineVersion int64 `json:"baseline_version"`
		CompareVersion  int64 `json:"compare_version"`
	}
	_ = json.Unmarshal(recV1.Body.Bytes(), &respV1)
	if respV1.BaselineVersion != 0 || respV1.CompareVersion != 0 {
		t.Fatalf("expected v1 baseline_version=0, got %+v", respV1)
	}
	_ = v5
}
