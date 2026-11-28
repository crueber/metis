package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestAuditRecheckALeaseGuardsAndPrivateMentionRedaction(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "rechecka-alice@acme.test", "Alice A", "CorrectHorseBattery1!")
	bob, bobCookies, _ := loginTestUser(t, env, "rechecka-bob@acme.test", "Bob A", "CorrectHorseBattery1!")

	ws, err := env.store.CreateWorkspace(ctx, "rechecka-ws", "Recheck A", alice.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', datetime('now'), datetime('now'));`,
		ids.New(), ws.ID, bob.ID); err != nil {
		t.Fatalf("insert bob membership: %v", err)
	}

	// Private page owned by Alice (Bob gets 403)
	privTitle := "Top Secret Compensation Plan"
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       privTitle,
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	postOps := func(body map[string]any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", base)
		req.Header.Set("X-CSRF-Token", aliceCSRF)
		req.Header.Set("Idempotency-Key", ids.New())
		for _, c := range aliceCookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		env.server.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Insert a paragraph mentioning Bob + a code block
	paraID := ids.New()
	codeID := ids.New()
	recIns := postOps(map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"client_id":    "tab-1",
		"ops": []map[string]any{
			{
				"op_id":           ids.New(),
				"op":              "insert",
				"client_block_id": paraID,
				"type":            "paragraph",
				"props": map[string]any{"text": []map[string]any{
					{"t": "text", "v": "Secret note for "},
					{"t": "mention", "id": bob.ID, "v": "@Bob A"},
				}},
			},
			{
				"op_id":           ids.New(),
				"op":              "insert",
				"client_block_id": codeID,
				"type":            "code",
				"props":           map[string]any{"language": "go", "code": "package main"},
			},
		},
	})
	if recIns.Code != http.StatusOK {
		t.Fatalf("insert blocks got %d: %s", recIns.Code, recIns.Body.String())
	}
	var insResp struct {
		PageVersion int64 `json:"page_version"`
	}
	_ = json.Unmarshal(recIns.Body.Bytes(), &insResp)

	// 1. S2 Lease guard: second tab without lease CANNOT overwrite text via update_props
	recUpdPropsText := postOps(map[string]any{
		"base_version": insResp.PageVersion,
		"atomic":       true,
		"client_id":    "tab-2",
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_props",
			"block_id":      paraID,
			"block_version": 1,
			"patch":         map[string]any{"text": []map[string]any{{"t": "text", "v": "hijacked"}}},
		}},
	})
	if recUpdPropsText.Code != http.StatusConflict {
		t.Fatalf("update_props with text without lease should return 409, got %d: %s", recUpdPropsText.Code, recUpdPropsText.Body.String())
	}

	// 2. S2 Lease guard: second tab without lease CANNOT overwrite code via update_props
	recUpdPropsCode := postOps(map[string]any{
		"base_version": insResp.PageVersion,
		"atomic":       true,
		"client_id":    "tab-2",
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_props",
			"block_id":      codeID,
			"block_version": 1,
			"patch":         map[string]any{"code": "hijacked()"},
		}},
	})
	if recUpdPropsCode.Code != http.StatusConflict {
		t.Fatalf("update_props with code without lease should return 409, got %d: %s", recUpdPropsCode.Code, recUpdPropsCode.Body.String())
	}

	// 3. S2 Lease guard: second tab without lease CANNOT override text via convert
	recConv := postOps(map[string]any{
		"base_version": insResp.PageVersion,
		"atomic":       true,
		"client_id":    "tab-2",
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "convert",
			"block_id":      paraID,
			"block_version": 1,
			"type":          "heading",
			"props":         map[string]any{"level": 2, "text": []map[string]any{{"t": "text", "v": "hijacked heading"}}},
		}},
	})
	if recConv.Code != http.StatusConflict {
		t.Fatalf("convert with text override without lease should return 409, got %d: %s", recConv.Code, recConv.Body.String())
	}

	// 4. RUN-10: Bob gets 403 on the private page and his notifications must NOT leak privTitle
	reqNotif := httptest.NewRequest(http.MethodGet, base+"/api/v1/notifications?workspace_id="+ws.ID, nil)
	for _, c := range bobCookies {
		reqNotif.AddCookie(c)
	}
	recNotif := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recNotif, reqNotif)
	if recNotif.Code != http.StatusOK {
		t.Fatalf("GET notifications got %d", recNotif.Code)
	}
	if strings.Contains(recNotif.Body.String(), privTitle) {
		t.Fatalf("RUN-10 regression: private page title %q leaked in notifications JSON: %s", privTitle, recNotif.Body.String())
	}

	reqInbox := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/inbox", nil)
	for _, c := range bobCookies {
		reqInbox.AddCookie(c)
	}
	recInbox := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recInbox, reqInbox)
	if strings.Contains(recInbox.Body.String(), privTitle) {
		t.Fatalf("RUN-10 regression: private page title %q leaked in inbox HTML", privTitle)
	}
}
