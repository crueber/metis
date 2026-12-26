package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/store"
)

func TestD3CollectionsTableBoardListConcurrentRowsAndDetail(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, cookies, csrf := loginTestUser(t, env, "d3-owner@example.com", "Maya Tasks", "strong-d3-owner-pass-123")
	viewer, viewerCookies, viewerCSRF := loginTestUser(t, env, "d3-viewer@example.com", "Viewer User", "strong-d3-viewer-pass-123")

	ws, err := env.store.CreateWorkspace(ctx, "d3-acme", "D3 Acme", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, viewer.ID)
	if err != nil {
		t.Fatal(err)
	}

	coll, hostPage, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Task Tracker",
		RowIDPrefix: "MET",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, hostPage.ID, viewer.ID, "view", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// H10: GET /w/{ws}/d/{collectionSlug}?view=board -> 301 canonical /w/{ws}/p/{pageID}?view=board
	reqH10 := httptest.NewRequest(http.MethodGet, base+"/w/d3-acme/d/"+hostPage.Slug+"?view=board", nil)
	for _, c := range cookies {
		reqH10.AddCookie(c)
	}
	recH10 := env.serve(reqH10)
	if recH10.Code != http.StatusMovedPermanently {
		t.Fatalf("H10 status = %d, want 301 (%s)", recH10.Code, recH10.Body.String())
	}
	wantLoc := fmt.Sprintf("/w/%s/p/%s?view=board", ws.Slug, hostPage.ID)
	if got := recH10.Header().Get("Location"); got != wantLoc {
		t.Fatalf("H10 Location = %q, want %q", got, wantLoc)
	}

	props, err := env.server.dbViewSvc.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	var statusPropID, priorityPropID, ownerPropID, duePropID string
	for _, pr := range props {
		switch {
		case pr.Type == "status":
			statusPropID = pr.ID
		case pr.Type == "select" && strings.EqualFold(pr.Name, "Priority"):
			priorityPropID = pr.ID
		case pr.Type == "person":
			ownerPropID = pr.ID
		case pr.Type == "date":
			duePropID = pr.ID
		}
	}
	if statusPropID == "" || priorityPropID == "" || ownerPropID == "" || duePropID == "" {
		t.Fatalf("missing default properties: %+v", props)
	}

	// A15 concurrent row creation: 6 goroutines receive distinct sequential MET-001..MET-006
	const workers = 6
	var wg sync.WaitGroup
	codes := make(chan string, workers)
	rowIDs := make(chan string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			payload, _ := json.Marshal(map[string]any{
				"title": fmt.Sprintf("Task %d", idx+1),
			})
			rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+coll.ID+"/rows", cookies, csrf, nil, payload)
			if rec.Code != http.StatusCreated {
				t.Errorf("concurrent A15 status = %d: %s", rec.Code, rec.Body.String())
				return
			}
			var resp struct {
				Row struct {
					PageID  string `json:"page_id"`
					RowCode string `json:"row_code"`
				} `json:"row"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Errorf("decode A15: %v", err)
				return
			}
			codes <- resp.Row.RowCode
			rowIDs <- resp.Row.PageID
		}(i)
	}
	wg.Wait()
	close(codes)
	close(rowIDs)

	seenCodes := make(map[string]bool)
	var firstRowID, secondRowID string
	for c := range codes {
		if seenCodes[c] {
			t.Fatalf("duplicate row code %q", c)
		}
		seenCodes[c] = true
	}
	for id := range rowIDs {
		if firstRowID == "" {
			firstRowID = id
		} else if secondRowID == "" {
			secondRowID = id
		}
	}
	if len(seenCodes) != workers {
		t.Fatalf("created %d distinct codes, want %d: %+v", len(seenCodes), workers, seenCodes)
	}

	// A16: Patch first row -> In Progress + High + Owner + Due Date, check version increment & conflict & 422
	patchBody, _ := json.Marshal(map[string]any{
		"values": []map[string]any{
			{"property_id": statusPropID, "value": "In Progress"},
			{"property_id": priorityPropID, "value": "High"},
			{"property_id": ownerPropID, "value": owner.ID},
			{"property_id": duePropID, "value": "2026-12-05"},
		},
	})
	recPatch := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/rows/"+firstRowID+"/values", cookies, csrf, nil, patchBody)
	if recPatch.Code != http.StatusOK {
		t.Fatalf("A16 status = %d: %s", recPatch.Code, recPatch.Body.String())
	}

	// Patch second row -> Done
	patchDone, _ := json.Marshal(map[string]any{
		"values": []map[string]any{
			{"property_id": statusPropID, "value": "Done"},
		},
	})
	recDone := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/rows/"+secondRowID+"/values", cookies, csrf, nil, patchDone)
	if recDone.Code != http.StatusOK {
		t.Fatalf("A16 done status = %d: %s", recDone.Code, recDone.Body.String())
	}

	// Stale expected_version -> 409 Conflict
	staleBody, _ := json.Marshal(map[string]any{
		"values": []map[string]any{
			{"property_id": statusPropID, "value": "Done", "expected_version": 0},
		},
	})
	recStale := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/rows/"+firstRowID+"/values", cookies, csrf, nil, staleBody)
	if recStale.Code != http.StatusConflict {
		t.Fatalf("stale A16 status = %d, want 409: %s", recStale.Code, recStale.Body.String())
	}

	// Invalid person UUID -> 422 Unprocessable Entity
	badPersonBody, _ := json.Marshal(map[string]any{
		"values": []map[string]any{
			{"property_id": ownerPropID, "value": "not-a-uuid"},
		},
	})
	recBadPerson := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/rows/"+firstRowID+"/values", cookies, csrf, nil, badPersonBody)
	if recBadPerson.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad person A16 status = %d, want 422: %s", recBadPerson.Code, recBadPerson.Body.String())
	}

	// Read-only viewer cannot patch -> 403
	recViewer := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/rows/"+firstRowID+"/values", viewerCookies, viewerCSRF, nil, patchDone)
	if recViewer.Code != http.StatusForbidden {
		t.Fatalf("viewer A16 status = %d, want 403: %s", recViewer.Code, recViewer.Body.String())
	}

	// A14: GET /api/v1/collections/{id}/rows?filter=done
	recA14 := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/collections/"+coll.ID+"/rows?filter=done", cookies, "", nil, nil)
	if recA14.Code != http.StatusOK {
		t.Fatalf("A14 status = %d: %s", recA14.Code, recA14.Body.String())
	}
	var a14Resp struct {
		Rows []struct {
			PageID string `json:"page_id"`
			Status string `json:"status"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(recA14.Body.Bytes(), &a14Resp); err != nil {
		t.Fatal(err)
	}
	if len(a14Resp.Rows) != 1 || a14Resp.Rows[0].PageID != secondRowID {
		t.Fatalf("A14 filter=done got %+v, want only %s", a14Resp.Rows, secondRowID)
	}

	// H7 Table / Board / List SSR on collection host page
	for _, viewSlug := range []string{"table", "board", "list"} {
		reqView := httptest.NewRequest(http.MethodGet, base+"/w/d3-acme/p/"+hostPage.ID+"?view="+viewSlug, nil)
		for _, c := range cookies {
			reqView.AddCookie(c)
		}
		recView := env.serve(reqView)
		if recView.Code != http.StatusOK {
			t.Fatalf("H7 view=%s status = %d: %s", viewSlug, recView.Code, recView.Body.String())
		}
		html := recView.Body.String()
		if !strings.Contains(html, "dbview.js") {
			t.Fatalf("H7 view=%s missing dbview.js island script", viewSlug)
		}
		if !strings.Contains(html, "MET-001") {
			t.Fatalf("H7 view=%s missing MET-001", viewSlug)
		}
		if viewSlug == "board" && (!strings.Contains(html, "To Do") || !strings.Contains(html, "In Progress") || !strings.Contains(html, "Done")) {
			t.Fatalf("H7 board missing status columns")
		}
	}

	// Embedded collection block inside a regular doc page (FR-038)
	docPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Project Overview",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	embedOpBody, _ := json.Marshal(map[string]any{
		"base_version": docPage.Version,
		"atomic":       true,
		"client_id":    "d3-embed-test",
		"ops": []map[string]any{
			{
				"op_id":    ids.New(),
				"kind":     "insert_block",
				"block_id": ids.New(),
				"type":     "database",
				"props":    map[string]any{"collection_id": coll.ID},
			},
		},
	})
	recEmbedOp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+docPage.ID+"/ops", cookies, csrf, map[string]string{
		"Idempotency-Key": ids.New(),
	}, embedOpBody)
	if recEmbedOp.Code != http.StatusOK {
		t.Fatalf("embed op status = %d: %s", recEmbedOp.Code, recEmbedOp.Body.String())
	}
	reqDoc := httptest.NewRequest(http.MethodGet, base+"/w/d3-acme/p/"+docPage.ID, nil)
	for _, c := range cookies {
		reqDoc.AddCookie(c)
	}
	recDoc := env.serve(reqDoc)
	if recDoc.Code != http.StatusOK {
		t.Fatalf("doc embed H7 status = %d", recDoc.Code)
	}
	if !strings.Contains(recDoc.Body.String(), "MET-001") || !strings.Contains(recDoc.Body.String(), "db-section") {
		t.Fatalf("embedded collection block missing rendered rows")
	}

	// H7 on kind=row renders S10 row_detail + non-JS POST /values works
	reqRow := httptest.NewRequest(http.MethodGet, base+"/w/d3-acme/p/"+firstRowID, nil)
	for _, c := range cookies {
		reqRow.AddCookie(c)
	}
	recRow := env.serve(reqRow)
	if recRow.Code != http.StatusOK {
		t.Fatalf("row detail H7 status = %d: %s", recRow.Code, recRow.Body.String())
	}
	rowHTML := recRow.Body.String()
	if !strings.Contains(rowHTML, "Task Tracker") || !strings.Contains(rowHTML, "row-props-card") {
		t.Fatalf("row detail HTML missing collection link or properties grid")
	}

	form := url.Values{"csrf_token": {csrf}, "prop_" + duePropID: {"2026-12-10"}}
	reqRowPost := httptest.NewRequest(http.MethodPost, base+"/w/d3-acme/p/"+firstRowID+"/values", strings.NewReader(form.Encode()))
	reqRowPost.Header.Set("Origin", base)
	reqRowPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		reqRowPost.AddCookie(c)
	}
	recRowPost := env.serve(reqRowPost)
	if recRowPost.Code != http.StatusSeeOther {
		t.Fatalf("row values form POST status = %d, want 303: %s", recRowPost.Code, recRowPost.Body.String())
	}

	// H5 Home My Tasks includes assigned firstRowID
	reqHome := httptest.NewRequest(http.MethodGet, base+"/w/d3-acme/home", nil)
	for _, c := range cookies {
		reqHome.AddCookie(c)
	}
	recHome := env.serve(reqHome)
	if recHome.Code != http.StatusOK {
		t.Fatalf("H5 home status = %d", recHome.Code)
	}
	if !strings.Contains(recHome.Body.String(), firstRowID) || !strings.Contains(recHome.Body.String(), "Open Task Tracker") {
		t.Fatalf("Home My Tasks missing assigned row %s or Task Tracker link", firstRowID)
	}

	// A17 Create view + A18 Patch view (including version conflict)
	createViewBody, _ := json.Marshal(map[string]any{"name": "Sprint Board", "kind": "board"})
	recA17 := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+coll.ID+"/views", cookies, csrf, nil, createViewBody)
	if recA17.Code != http.StatusCreated {
		t.Fatalf("A17 status = %d: %s", recA17.Code, recA17.Body.String())
	}
	var a17Resp struct {
		View struct {
			ID      string `json:"id"`
			Version int    `json:"version"`
		} `json:"view"`
	}
	_ = json.Unmarshal(recA17.Body.Bytes(), &a17Resp)

	patchViewBody, _ := json.Marshal(map[string]any{
		"name":             "Sprint Kanban",
		"row_height":       "comfortable",
		"expected_version": a17Resp.View.Version,
	})
	recA18 := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/views/"+a17Resp.View.ID, cookies, csrf, nil, patchViewBody)
	if recA18.Code != http.StatusOK {
		t.Fatalf("A18 status = %d: %s", recA18.Code, recA18.Body.String())
	}

	// A19 Add property + A20 Update property with lossy conversion guard (FR-050)
	createPropBody, _ := json.Marshal(map[string]any{"name": "Estimate", "type": "number"})
	recA19 := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+coll.ID+"/properties", cookies, csrf, nil, createPropBody)
	if recA19.Code != http.StatusCreated {
		t.Fatalf("A19 status = %d: %s", recA19.Code, recA19.Body.String())
	}
	var a19Resp struct {
		Property struct {
			ID string `json:"id"`
		} `json:"property"`
	}
	_ = json.Unmarshal(recA19.Body.Bytes(), &a19Resp)

	// Text -> Number requires confirm_lossy=true; Number -> Text is lossless; first add a text property then try Number without confirm_lossy
	createTextPropBody, _ := json.Marshal(map[string]any{"name": "Notes", "type": "text"})
	recTextProp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+coll.ID+"/properties", cookies, csrf, nil, createTextPropBody)
	if recTextProp.Code != http.StatusCreated {
		t.Fatalf("A19 text prop status = %d: %s", recTextProp.Code, recTextProp.Body.String())
	}
	var textPropResp struct {
		Property struct {
			ID string `json:"id"`
		} `json:"property"`
	}
	_ = json.Unmarshal(recTextProp.Body.Bytes(), &textPropResp)

	lossyBody, _ := json.Marshal(map[string]any{"type": "number"})
	recLossy := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/properties/"+textPropResp.Property.ID, cookies, csrf, nil, lossyBody)
	if recLossy.Code != http.StatusConflict {
		t.Fatalf("A20 lossy without confirm status = %d, want 409: %s", recLossy.Code, recLossy.Body.String())
	}

	confirmLossyBody, _ := json.Marshal(map[string]any{"type": "number", "confirm_lossy": true})
	recConfirmed := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/properties/"+textPropResp.Property.ID, cookies, csrf, nil, confirmLossyBody)
	if recConfirmed.Code != http.StatusOK {
		t.Fatalf("A20 lossy confirmed status = %d: %s", recConfirmed.Code, recConfirmed.Body.String())
	}

	// Soft-delete property
	delPropBody, _ := json.Marshal(map[string]any{"delete": true})
	recDelProp := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/properties/"+a19Resp.Property.ID, cookies, csrf, nil, delPropBody)
	if recDelProp.Code != http.StatusOK {
		t.Fatalf("A20 delete status = %d: %s", recDelProp.Code, recDelProp.Body.String())
	}
}

func TestD3StandaloneZeroPortCollectionAndRowDetail(t *testing.T) {
	env := newTestEnv(t, true, true)
	ctx := context.Background()

	ownerID := env.server.deps.StandaloneOwner.UserID
	wsID := env.server.deps.StandaloneOwner.WorkspaceID
	ws, err := env.store.GetWorkspaceByID(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	coll, hostPage, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Roadmap",
		RowIDPrefix: "RDM",
		CreatedBy:   ownerID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create a row via A15 in-process zero-port
	createBody, _ := json.Marshal(map[string]any{"title": "Ship Offline Sync"})
	reqCreate := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/collections/"+coll.ID+"/rows", strings.NewReader(string(createBody)))
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.Header.Set("Accept", "application/json")
	recCreate := env.serve(reqCreate)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("standalone A15 status = %d: %s", recCreate.Code, recCreate.Body.String())
	}
	var resp struct {
		Row struct {
			PageID  string `json:"page_id"`
			RowCode string `json:"row_code"`
		} `json:"row"`
	}
	_ = json.Unmarshal(recCreate.Body.Bytes(), &resp)
	if resp.Row.RowCode != "RDM-001" {
		t.Fatalf("standalone row code = %q, want RDM-001", resp.Row.RowCode)
	}

	// Render collection page and row detail zero-port
	recColl := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost/w/"+ws.Slug+"/p/"+hostPage.ID+"?view=board", nil))
	if recColl.Code != http.StatusOK || !strings.Contains(recColl.Body.String(), "RDM-001") {
		t.Fatalf("standalone collection board failed: code=%d", recColl.Code)
	}
	recRow := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost/w/"+ws.Slug+"/p/"+resp.Row.PageID, nil))
	if recRow.Code != http.StatusOK || !strings.Contains(recRow.Body.String(), "Ship Offline Sync") {
		t.Fatalf("standalone row detail failed: code=%d", recRow.Code)
	}
}

func TestD4CommentsThreadsBacklinksSearchAndACL(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "d4-owner@example.com", "Maya Comments", "strong-d4-owner-pass-123")
	colleague, collCookies, collCSRF := loginTestUser(t, env, "d4-colleague@example.com", "Alex Member", "strong-d4-coll-pass-123")
	viewer, viewerCookies, viewerCSRF := loginTestUser(t, env, "d4-viewer@example.com", "Sam Viewer", "strong-d4-viewer-pass-123")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "d4-acme", "D4 Acme", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, colleague.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}

	ownerMem, err := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	targetPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Sync Architecture",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, targetPage.ID, viewer.ID, "view", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}
	sourcePage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Q4 Runbook",
		CreatedBy:   colleague.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	privatePage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   ws.ID,
		OwnerMemberID: &ownerMem.ID,
		Title:         "Confidential Compensation Notes",
		CreatedBy:     owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Insert a block on targetPage, a backlink+FTS block on sourcePage, and a secret block on privatePage.
	anchorBlockID := ids.New()
	opTarget, _ := json.Marshal(map[string]any{
		"base_version": targetPage.Version,
		"atomic":       true,
		"client_id":    "d4-c1",
		"ops": []map[string]any{
			{"op_id": ids.New(), "kind": "insert_block", "block_id": anchorBlockID, "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "WAL checkpoint interval tuning notes."}}}},
		},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+targetPage.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, opTarget); rec.Code != http.StatusOK {
		t.Fatalf("insert target block: %d %s", rec.Code, rec.Body.String())
	}

	opSource, _ := json.Marshal(map[string]any{
		"base_version": sourcePage.Version,
		"atomic":       true,
		"client_id":    "d4-c2",
		"ops": []map[string]any{
			{"op_id": ids.New(), "kind": "insert_block", "block_id": ids.New(), "type": "paragraph", "props": map[string]any{"text": []map[string]any{
				{"t": "text", "v": "See "},
				{"t": "link", "v": "Sync Architecture", "href": fmt.Sprintf("/w/%s/p/%s", ws.Slug, targetPage.ID)},
				{"t": "text", "v": " for quartzbridge diagnostics."},
			}}},
		},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+sourcePage.ID+"/ops", collCookies, collCSRF, map[string]string{"Idempotency-Key": ids.New()}, opSource); rec.Code != http.StatusOK {
		t.Fatalf("insert source block: %d %s", rec.Code, rec.Body.String())
	}

	opPriv, _ := json.Marshal(map[string]any{
		"base_version": privatePage.Version,
		"atomic":       true,
		"client_id":    "d4-c3",
		"ops": []map[string]any{
			{"op_id": ids.New(), "kind": "insert_block", "block_id": ids.New(), "type": "paragraph", "props": map[string]any{"text": []map[string]any{
				{"t": "text", "v": "Private link to "},
				{"t": "link", "v": "Sync Architecture", "href": fmt.Sprintf("/w/%s/p/%s", ws.Slug, targetPage.ID)},
				{"t": "text", "v": " with quartzbridge secret."},
			}}},
		},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+privatePage.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, opPriv); rec.Code != http.StatusOK {
		t.Fatalf("insert private block: %d %s", rec.Code, rec.Body.String())
	}

	// A10: Create block-anchored thread
	thReqBody, _ := json.Marshal(map[string]any{
		"block_id":     anchorBlockID,
		"body":         []map[string]any{{"t": "text", "v": "Check WAL size limit"}},
		"client_op_id": ids.New(),
	})
	recA10 := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+targetPage.ID+"/threads", ownerCookies, ownerCSRF, nil, thReqBody)
	if recA10.Code != http.StatusCreated {
		t.Fatalf("A10 status = %d: %s", recA10.Code, recA10.Body.String())
	}
	var a10Resp struct {
		Thread struct {
			ID          string `json:"id"`
			AnchorLabel string `json:"anchor_label"`
		} `json:"thread"`
	}
	_ = json.Unmarshal(recA10.Body.Bytes(), &a10Resp)
	if a10Resp.Thread.ID == "" || !strings.Contains(a10Resp.Thread.AnchorLabel, anchorBlockID) {
		t.Fatalf("unexpected A10 thread: %+v", a10Resp.Thread)
	}

	// FR-057: Viewer cannot create thread, reply, or resolve (403)
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+targetPage.ID+"/threads", viewerCookies, viewerCSRF, nil, thReqBody); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer A10 got %d, want 403", rec.Code)
	}

	// FR-054: Whitespace-only reply rejected with 422
	emptyReply, _ := json.Marshal(map[string]any{"body": "   \t\n  "})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/threads/"+a10Resp.Thread.ID+"/comments", collCookies, collCSRF, nil, emptyReply); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("whitespace A11 got %d, want 422: %s", rec.Code, rec.Body.String())
	}

	// A11: Reply with client_op_id -> 201, replay -> 200 + Idempotent-Replayed: true
	replyOpID := ids.New()
	replyBody, _ := json.Marshal(map[string]any{
		"body":         []map[string]any{{"t": "text", "v": "Confirmed 64 MB threshold."}},
		"client_op_id": replyOpID,
	})
	recA11 := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/threads/"+a10Resp.Thread.ID+"/comments", collCookies, collCSRF, nil, replyBody)
	if recA11.Code != http.StatusCreated {
		t.Fatalf("A11 status = %d: %s", recA11.Code, recA11.Body.String())
	}
	var a11Resp struct {
		Comment struct {
			ID string `json:"id"`
		} `json:"comment"`
	}
	_ = json.Unmarshal(recA11.Body.Bytes(), &a11Resp)

	recA11Replay := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/threads/"+a10Resp.Thread.ID+"/comments", collCookies, collCSRF, nil, replyBody)
	if recA11Replay.Code != http.StatusOK || recA11Replay.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("A11 replay got %d header=%q", recA11Replay.Code, recA11Replay.Header().Get("Idempotent-Replayed"))
	}

	// A13: Another non-admin member cannot edit colleague's comment? No, owner IS workspace admin so owner can delete; let viewer/another non-author fail, first let colleague edit own comment
	editBody, _ := json.Marshal(map[string]any{"body": "Confirmed 128 MB threshold."})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/comments/"+a11Resp.Comment.ID, collCookies, collCSRF, nil, editBody); rec.Code != http.StatusOK {
		t.Fatalf("author A13 edit got %d: %s", rec.Code, rec.Body.String())
	}
	// Owner (workspace admin) deletes colleague's comment -> tombstone "deleted" (FR-058)
	delBody, _ := json.Marshal(map[string]any{"action": "delete"})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/comments/"+a11Resp.Comment.ID, ownerCookies, ownerCSRF, nil, delBody); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted"`) {
		t.Fatalf("admin A13 delete got %d: %s", rec.Code, rec.Body.String())
	}

	// A12: Resolve & Reopen thread, check A9 open_count
	resolveBody, _ := json.Marshal(map[string]any{"status": "resolved"})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/threads/"+a10Resp.Thread.ID, ownerCookies, ownerCSRF, nil, resolveBody); rec.Code != http.StatusOK {
		t.Fatalf("A12 resolve got %d: %s", rec.Code, rec.Body.String())
	}
	recA9Resolved := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+targetPage.ID+"/threads", ownerCookies, "", nil, nil)
	if recA9Resolved.Code != http.StatusOK || !strings.Contains(recA9Resolved.Body.String(), `"open_count":0`) {
		t.Fatalf("A9 after resolve got %d: %s", recA9Resolved.Code, recA9Resolved.Body.String())
	}
	reopenBody, _ := json.Marshal(map[string]any{"status": "open"})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/threads/"+a10Resp.Thread.ID, ownerCookies, ownerCSRF, nil, reopenBody); rec.Code != http.StatusOK {
		t.Fatalf("A12 reopen got %d: %s", rec.Code, rec.Body.String())
	}

	// Delete anchor block -> H8 shows "Anchor removed"
	delAnchorBody, _ := json.Marshal(map[string]any{
		"base_version": targetPage.Version + 1,
		"atomic":       true,
		"client_id":    "d4-c1",
		"ops":          []map[string]any{{"op_id": ids.New(), "kind": "delete_block", "block_id": anchorBlockID}},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+targetPage.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, delAnchorBody); rec.Code != http.StatusOK {
		t.Fatalf("delete anchor block got %d: %s", rec.Code, rec.Body.String())
	}
	reqH8 := httptest.NewRequest(http.MethodGet, base+"/w/d4-acme/p/"+targetPage.ID+"/comments", nil)
	for _, c := range ownerCookies {
		reqH8.AddCookie(c)
	}
	recH8 := env.serve(reqH8)
	if recH8.Code != http.StatusOK || !strings.Contains(recH8.Body.String(), "Anchor removed") {
		t.Fatalf("H8 comments drawer failed: code=%d body=%s", recH8.Code, recH8.Body.String())
	}

	// H9 Backlinks ACL filter: colleague must see sourcePage backlink, MUST NOT see owner's privatePage backlink!
	reqH9Coll := httptest.NewRequest(http.MethodGet, base+"/w/d4-acme/p/"+targetPage.ID+"/backlinks", nil)
	for _, c := range collCookies {
		reqH9Coll.AddCookie(c)
	}
	recH9Coll := env.serve(reqH9Coll)
	if recH9Coll.Code != http.StatusOK {
		t.Fatalf("H9 backlinks failed: code=%d", recH9Coll.Code)
	}
	h9Body := recH9Coll.Body.String()
	if !strings.Contains(h9Body, "Q4 Runbook") || strings.Contains(h9Body, "Confidential Compensation") {
		t.Fatalf("H9 ACL leak or missing backlink: %s", h9Body)
	}

	// A21 Search ACL filter & chip filtering (FR-069..FR-074)
	recSearchColl := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/search?workspace_id="+ws.ID+"&q=quartzbridge", collCookies, "", nil, nil)
	if recSearchColl.Code != http.StatusOK {
		t.Fatalf("A21 colleague search got %d: %s", recSearchColl.Code, recSearchColl.Body.String())
	}
	var searchAPIResp struct {
		Results []struct {
			PageID  string `json:"page_id"`
			Snippet string `json:"snippet"`
		} `json:"results"`
	}
	if err := json.Unmarshal(recSearchColl.Body.Bytes(), &searchAPIResp); err != nil {
		t.Fatal(err)
	}
	if len(searchAPIResp.Results) != 1 || searchAPIResp.Results[0].PageID != sourcePage.ID || !strings.Contains(searchAPIResp.Results[0].Snippet, "<mark>") {
		t.Fatalf("A21 ACL or highlight failed: %+v", searchAPIResp.Results)
	}

	// A21 filter chips: scope=title + in=engineering + by=owner.ID + since=30d
	recTitleChip := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/search?workspace_id="+ws.ID+"&q=Architecture&scope=title&in=engineering&by="+owner.ID+"&since=30d", collCookies, "", nil, nil)
	if recTitleChip.Code != http.StatusOK || !strings.Contains(recTitleChip.Body.String(), targetPage.ID) || strings.Contains(recTitleChip.Body.String(), sourcePage.ID) {
		t.Fatalf("A21 filter chips failed: code=%d body=%s", recTitleChip.Code, recTitleChip.Body.String())
	}

	// A21 mention/person autocomplete: ?type=person
	recPersonAll := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/search?type=person&limit=5&workspace_id="+ws.ID, collCookies, "", nil, nil)
	if recPersonAll.Code != http.StatusOK {
		t.Fatalf("A21 person search got %d: %s", recPersonAll.Code, recPersonAll.Body.String())
	}
	var personResp struct {
		Results []struct {
			UserID string `json:"user_id"`
			ID     string `json:"id"`
			Name   string `json:"name"`
			Title  string `json:"title"`
			Email  string `json:"email"`
		} `json:"results"`
	}
	if err := json.Unmarshal(recPersonAll.Body.Bytes(), &personResp); err != nil {
		t.Fatal(err)
	}
	if len(personResp.Results) < 2 {
		t.Fatalf("expected >=2 workspace members from person search, got %+v", personResp.Results)
	}
	recPersonFiltered := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/search?type=person&q="+url.QueryEscape(owner.DisplayName)+"&workspace_id="+ws.ID, collCookies, "", nil, nil)
	if recPersonFiltered.Code != http.StatusOK || !strings.Contains(recPersonFiltered.Body.String(), owner.ID) || strings.Contains(recPersonFiltered.Body.String(), colleague.ID) {
		t.Fatalf("filtered person search mismatch: code=%d body=%s", recPersonFiltered.Code, recPersonFiltered.Body.String())
	}

	// H11 Full search page renders matches & took_ms
	reqH11 := httptest.NewRequest(http.MethodGet, base+"/w/d4-acme/search?q=quartzbridge", nil)
	for _, c := range collCookies {
		reqH11.AddCookie(c)
	}
	recH11 := env.serve(reqH11)
	if recH11.Code != http.StatusOK || !strings.Contains(recH11.Body.String(), "Q4 Runbook") || strings.Contains(recH11.Body.String(), "Confidential Compensation") {
		t.Fatalf("H11 search page failed: code=%d", recH11.Code)
	}

	// A21 rate limit: 60/min/session burst 20 -> rapid burst exhausts bucket and returns 429 + Retry-After
	hit429 := false
	for i := 0; i < 30; i++ {
		recRL := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/search?workspace_id="+ws.ID+"&q=quartzbridge", viewerCookies, "", nil, nil)
		if recRL.Code == http.StatusTooManyRequests {
			if recRL.Header().Get("Retry-After") == "" {
				t.Fatalf("A21 429 missing Retry-After header")
			}
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatal("expected A21 rate limit 429 after burst exhaustion")
	}
}

func TestD4StandaloneZeroPortCommentsAndSearch(t *testing.T) {
	env := newTestEnv(t, true, true)
	ctx := context.Background()

	ownerID := env.server.deps.StandaloneOwner.UserID
	wsID := env.server.deps.StandaloneOwner.WorkspaceID
	ws, err := env.store.GetWorkspaceByID(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Desktop Handbook",
		CreatedBy:   ownerID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create comment thread zero-port
	body, _ := json.Marshal(map[string]any{"body": "Offline comment check"})
	reqCreate := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/pages/"+pg.ID+"/threads", strings.NewReader(string(body)))
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.Header.Set("Accept", "application/json")
	recCreate := env.serve(reqCreate)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("standalone A10 got %d: %s", recCreate.Code, recCreate.Body.String())
	}

	// Search zero-port via A21 and H11
	reqSearchAPI := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/api/v1/search?q=Handbook", nil)
	reqSearchAPI.Header.Set("Accept", "application/json")
	recSearchAPI := env.serve(reqSearchAPI)
	if recSearchAPI.Code != http.StatusOK || !strings.Contains(recSearchAPI.Body.String(), pg.ID) {
		t.Fatalf("standalone A21 failed: code=%d body=%s", recSearchAPI.Code, recSearchAPI.Body.String())
	}

	recSearchPage := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost/w/"+ws.Slug+"/search?q=Handbook", nil))
	if recSearchPage.Code != http.StatusOK || !strings.Contains(recSearchPage.Body.String(), "Desktop Handbook") {
		t.Fatalf("standalone H11 failed: code=%d", recSearchPage.Code)
	}
}

func TestDeepUXDatabaseEmbedMediaAndOrdering(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, cookies, csrf := loginTestUser(t, env, "deepux-owner@example.com", "Deep UX Owner", "strong-deepux-pass-123")
	ws, err := env.store.CreateWorkspace(ctx, "deepux-ws", "Deep UX Workspace", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	docPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Embedded Dogfood Doc",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. POST /api/v1/pages with kind:"collection" returns collection + default_view_id + slug
	createCollBody, _ := json.Marshal(map[string]any{
		"workspace_id": ws.ID,
		"kind":         "collection",
		"title":        "Sprint Tracker",
	})
	recColl := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages", cookies, csrf, nil, createCollBody)
	if recColl.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/pages collection got %d: %s", recColl.Code, recColl.Body.String())
	}
	var collResp struct {
		Page struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
			Kind string `json:"kind"`
		} `json:"page"`
		Collection struct {
			ID            string `json:"id"`
			PageID        string `json:"page_id"`
			Name          string `json:"name"`
			Slug          string `json:"slug"`
			DefaultViewID string `json:"default_view_id"`
		} `json:"collection"`
	}
	if err := json.Unmarshal(recColl.Body.Bytes(), &collResp); err != nil {
		t.Fatal(err)
	}
	if collResp.Collection.ID == "" || collResp.Collection.DefaultViewID == "" || collResp.Collection.Slug == "" {
		t.Fatalf("collection response missing default_view_id or slug: %+v", collResp)
	}

	// 2. Create additional properties (select, checkbox, text, number, date, person) and verify PATCH /api/v1/rows/{id}/values across all 8 types
	addProp := func(name, ptype string, cfg map[string]any) string {
		payload := map[string]any{"name": name, "type": ptype}
		if cfg != nil {
			payload["config"] = cfg
		}
		b, _ := json.Marshal(payload)
		rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+collResp.Collection.ID+"/properties", cookies, csrf, nil, b)
		if rec.Code != http.StatusCreated {
			t.Fatalf("add prop %s (%s) got %d: %s", name, ptype, rec.Code, rec.Body.String())
		}
		var out struct {
			Property struct {
				ID string `json:"id"`
			} `json:"property"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Property.ID
	}
	notesPropID := addProp("Notes", "text", nil)
	pointsPropID := addProp("Points", "number", nil)
	donePropID := addProp("Shipped", "checkbox", nil)
	tagPropID := addProp("Area", "select", map[string]any{"options": []map[string]any{{"id": "editor", "label": "Editor", "color": "blue"}}})

	rowCreateBody, _ := json.Marshal(map[string]any{"title": "Persist embedded database"})
	recRowCreate := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+collResp.Collection.ID+"/rows", cookies, csrf, nil, rowCreateBody)
	if recRowCreate.Code != http.StatusCreated {
		t.Fatalf("create row got %d: %s", recRowCreate.Code, recRowCreate.Body.String())
	}
	var rowOut struct {
		Row struct {
			PageID  string `json:"page_id"`
			RowCode string `json:"row_code"`
		} `json:"row"`
	}
	_ = json.Unmarshal(recRowCreate.Body.Bytes(), &rowOut)

	collRowsRec := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/collections/"+collResp.Collection.ID+"/rows", cookies, "", nil, nil)
	var rowsList struct {
		Properties []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(collRowsRec.Body.Bytes(), &rowsList)
	propByType := map[string]string{}
	for _, pr := range rowsList.Properties {
		if _, ok := propByType[pr.Type]; !ok {
			propByType[pr.Type] = pr.ID
		}
	}
	allTypePatchBody, _ := json.Marshal(map[string]any{
		"values": []map[string]any{
			{"property_id": propByType["title"], "value": "Shipped embedded database"},
			{"property_id": propByType["status"], "value": "In Progress"},
			{"property_id": propByType["person"], "value": owner.ID},
			{"property_id": propByType["date"], "value": "2026-12-15"},
			{"property_id": notesPropID, "value": "All 8 property types verified"},
			{"property_id": pointsPropID, "value": 8},
			{"property_id": donePropID, "value": true},
			{"property_id": tagPropID, "value": "Editor"},
		},
	})
	recPatchAll := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/rows/"+rowOut.Row.PageID+"/values", cookies, csrf, nil, allTypePatchBody)
	if recPatchAll.Code != http.StatusOK {
		t.Fatalf("PATCH 8 property types got %d: %s", recPatchAll.Code, recPatchAll.Body.String())
	}

	// 3. GET /api/v1/collections/{id}/fragment?view_id=...&page_id=... renders embedded HTML fragment
	recFrag := doAuthedForm(env, http.MethodGet, base+"/api/v1/collections/"+collResp.Collection.ID+"/fragment?view_id="+collResp.Collection.DefaultViewID+"&page_id="+docPage.ID, cookies, nil)
	if recFrag.Code != http.StatusOK || !strings.Contains(recFrag.Body.String(), `data-island="dbview"`) || !strings.Contains(recFrag.Body.String(), "Shipped embedded database") {
		t.Fatalf("fragment render failed: code=%d body=%s", recFrag.Code, recFrag.Body.String())
	}

	// 4. Upload PNG image and .txt file (with application/octet-stream browser Content-Type) and serve via GET /f/{id}
	recImgUp := doMultipartUpload(env, base+"/api/v1/files", cookies, csrf, "file", "diagram.png", "image/png", makeValidPNGBytes(t), map[string]string{"page_id": docPage.ID})
	if recImgUp.Code != http.StatusCreated {
		t.Fatalf("upload PNG got %d: %s", recImgUp.Code, recImgUp.Body.String())
	}
	var imgUpResp struct {
		File struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"file"`
	}
	_ = json.Unmarshal(recImgUp.Body.Bytes(), &imgUpResp)
	if imgUpResp.File.URL != "/f/"+imgUpResp.File.ID {
		t.Fatalf("unexpected image file URL: %+v", imgUpResp.File)
	}

	recTxtUp := doMultipartUpload(env, base+"/api/v1/files", cookies, csrf, "file", "notes.txt", "application/octet-stream", []byte("hello metis file\n"), map[string]string{"page_id": docPage.ID})
	if recTxtUp.Code != http.StatusCreated {
		t.Fatalf("upload .txt (octet-stream) got %d: %s", recTxtUp.Code, recTxtUp.Body.String())
	}
	var txtUpResp struct {
		File struct {
			ID        string `json:"id"`
			URL       string `json:"url"`
			MIME      string `json:"mime"`
			SizeBytes int64  `json:"size_bytes"`
		} `json:"file"`
	}
	_ = json.Unmarshal(recTxtUp.Body.Bytes(), &txtUpResp)
	if txtUpResp.File.MIME != "text/plain" {
		t.Fatalf("expected sniffed text/plain for .txt, got %q", txtUpResp.File.MIME)
	}

	recServeImg := doAuthedForm(env, http.MethodGet, base+imgUpResp.File.URL, cookies, nil)
	if recServeImg.Code != http.StatusOK || recServeImg.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("GET %s failed: code=%d ct=%q", imgUpResp.File.URL, recServeImg.Code, recServeImg.Header().Get("Content-Type"))
	}
	recServeTxt := doAuthedForm(env, http.MethodGet, base+txtUpResp.File.URL, cookies, nil)
	if recServeTxt.Code != http.StatusOK || !strings.Contains(recServeTxt.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("GET %s failed: code=%d cd=%q", txtUpResp.File.URL, recServeTxt.Code, recServeTxt.Header().Get("Content-Disposition"))
	}

	// 5. Insert [p1, p2, table, image, file, database] in one batch, verify order across H7 reload & view_id switch via PATCH /ops
	p1ID, p2ID, tblID, imgBlkID, fileBlkID, dbBlkID := ids.New(), ids.New(), ids.New(), ids.New(), ids.New(), ids.New()
	insertBatch, _ := json.Marshal(map[string]any{
		"base_version": docPage.Version,
		"atomic":       true,
		"ops": []map[string]any{
			{"op_id": ids.New(), "kind": "insert_block", "block_id": p1ID, "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "First paragraph"}}}},
			{"op_id": ids.New(), "kind": "insert_block", "block_id": p2ID, "after_id": p1ID, "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Second paragraph"}}}},
			{"op_id": ids.New(), "kind": "insert_block", "block_id": tblID, "after_id": p2ID, "type": "table", "props": map[string]any{
				"header":       true,
				"rows":         [][]any{{[]map[string]any{{"t": "text", "v": "Col A"}}}, {[]map[string]any{{"t": "text", "v": "Val A"}}}},
				"row_versions": []int{1, 1},
			}},
			{"op_id": ids.New(), "kind": "insert_block", "block_id": imgBlkID, "after_id": tblID, "type": "image", "props": map[string]any{"file_id": imgUpResp.File.ID, "alt": "Architecture diagram", "caption": "Fig 1", "width": 4, "height": 4}},
			{"op_id": ids.New(), "kind": "insert_block", "block_id": fileBlkID, "after_id": imgBlkID, "type": "file", "props": map[string]any{"file_id": txtUpResp.File.ID, "name": "notes.txt", "mime": "text/plain", "size_bytes": txtUpResp.File.SizeBytes}},
			{"op_id": ids.New(), "kind": "insert_block", "block_id": dbBlkID, "after_id": fileBlkID, "type": "database", "props": map[string]any{"collection_id": collResp.Collection.ID, "view_id": collResp.Collection.DefaultViewID}},
		},
	})
	recBatch := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+docPage.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, insertBatch)
	if recBatch.Code != http.StatusOK {
		t.Fatalf("insert multi-block batch got %d: %s", recBatch.Code, recBatch.Body.String())
	}

	// Switch embedded database block view_id to Board view via PATCH /api/v1/pages/{id}/ops
	views, err := env.store.ListViews(ctx, ws.ID, collResp.Collection.ID)
	if err != nil {
		t.Fatal(err)
	}
	var boardViewID string
	for _, v := range views {
		if v.Kind == "board" {
			boardViewID = v.ID
			break
		}
	}
	if boardViewID == "" {
		t.Fatal("expected seeded board view on collection")
	}
	switchViewBatch, _ := json.Marshal(map[string]any{
		"base_version": docPage.Version + 1,
		"atomic":       true,
		"ops": []map[string]any{
			{
				"op_id":         ids.New(),
				"kind":          "update_props",
				"block_id":      dbBlkID,
				"block_version": 1,
				"patch":         map[string]any{"collection_id": collResp.Collection.ID, "view_id": boardViewID},
			},
		},
	})
	recSwitch := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+docPage.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, switchViewBatch)
	if recSwitch.Code != http.StatusOK {
		t.Fatalf("PATCH /ops update_props view_id got %d: %s", recSwitch.Code, recSwitch.Body.String())
	}

	// Verify exact persisted order on snapshot (table stays at index 2, never floats to top)
	recSnap := doAuthedForm(env, http.MethodGet, base+"/api/v1/pages/"+docPage.ID+"/snapshot", cookies, nil)
	var snap page.Snapshot
	if err := json.Unmarshal(recSnap.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{p1ID, p2ID, tblID, imgBlkID, fileBlkID, dbBlkID}
	if len(snap.Blocks) != len(wantOrder) {
		t.Fatalf("snapshot block count = %d, want %d", len(snap.Blocks), len(wantOrder))
	}
	for i, wantID := range wantOrder {
		if snap.Blocks[i].ID != wantID {
			t.Fatalf("snapshot block[%d] = %s (%s), want %s", i, snap.Blocks[i].ID, snap.Blocks[i].Type, wantID)
		}
	}

	// Reload H7 doc page: verify IncludeDBViewScript, embedded Board view + live row, image & file URLs
	recDoc := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+docPage.ID, cookies, nil)
	if recDoc.Code != http.StatusOK {
		t.Fatalf("GET doc page got %d: %s", recDoc.Code, recDoc.Body.String())
	}
	docHTML := recDoc.Body.String()
	for _, want := range []string{
		"islands/dbview.js",
		"Shipped embedded database",
		`data-view-kind="board"`,
		imgUpResp.File.URL,
		txtUpResp.File.URL,
		"Architecture diagram",
	} {
		if !strings.Contains(docHTML, want) {
			t.Fatalf("H7 doc HTML missing %q", want)
		}
	}
}

func TestD3DatabaseParityHTTPPublicAndACL(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "dbp-owner@example.com", "Owner Parity", "strong-dbp-owner-123")
	viewer, viewerCookies, viewerCSRF := loginTestUser(t, env, "dbp-viewer@example.com", "Viewer Parity", "strong-dbp-viewer-123")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "dbp-ws", "DBP Workspace", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}

	// Create target "Tasks" collection (restricted to owner only initially) + public "Projects" collection.
	tasksColl, tasksHost, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID, Name: "Tasks", RowIDPrefix: "TSK", Template: "blank", CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	restrictTrue := true
	if _, err := env.store.UpdatePageShareSettings(ctx, ws.ID, tasksHost.ID, nil, false, &restrictTrue, nil, env.now); err != nil {
		t.Fatal(err)
	}

	projColl, projHost, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID, Name: "Projects", RowIDPrefix: "PRJ", CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, projHost.ID, viewer.ID, "edit", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// Viewer cannot create relation targeting restricted tasksColl -> 404
	relAttempt, _ := json.Marshal(map[string]any{
		"name":   "Tasks",
		"type":   "relation",
		"config": map[string]any{"target_collection_id": tasksColl.ID, "two_way": true},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+projColl.ID+"/properties", viewerCookies, viewerCSRF, nil, relAttempt); rec.Code != http.StatusNotFound {
		t.Fatalf("relation to unreadable target: got %d, want 404 (%s)", rec.Code, rec.Body.String())
	}

	// Grant viewer read-only on tasksHost -> two_way=true must fail 403
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, tasksHost.ID, viewer.ID, "view", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+projColl.ID+"/properties", viewerCookies, viewerCSRF, nil, relAttempt); rec.Code != http.StatusForbidden {
		t.Fatalf("two-way relation to read-only target: got %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// Owner creates 2-way relation + rich properties (multi_select, url, email, phone, files, number bar, created_by, rollup, formula)
	addProp := func(collID, name, ptype string, cfg map[string]any) string {
		payload := map[string]any{"name": name, "type": ptype}
		if cfg != nil {
			payload["config"] = cfg
		}
		b, _ := json.Marshal(payload)
		rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+collID+"/properties", ownerCookies, ownerCSRF, nil, b)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create prop %s (%s) got %d: %s", name, ptype, rec.Code, rec.Body.String())
		}
		var out struct {
			Property struct {
				ID string `json:"id"`
			} `json:"property"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Property.ID
	}

	ptsPropID := addProp(tasksColl.ID, "Points", "number", nil)
	relPropID := addProp(projColl.ID, "Tasks", "relation", map[string]any{"target_collection_id": tasksColl.ID, "two_way": true})
	tagsPropID := addProp(projColl.ID, "Tags", "multi_select", map[string]any{
		"options": []map[string]any{{"id": "core", "label": "Core", "color": "blue"}, {"id": "ui", "label": "UI", "color": "sage"}},
	})
	urlPropID := addProp(projColl.ID, "Homepage", "url", nil)
	emailPropID := addProp(projColl.ID, "Email", "email", nil)
	phonePropID := addProp(projColl.ID, "Phone", "phone", nil)
	filesPropID := addProp(projColl.ID, "Assets", "files", nil)
	barPropID := addProp(projColl.ID, "Completion", "number", map[string]any{"number_format": "bar", "bar_max": 100})
	addProp(projColl.ID, "Author", "created_by", nil)
	rollupPropID := addProp(projColl.ID, "Total Points", "rollup", map[string]any{
		"relation_property_id": relPropID, "target_property_id": ptsPropID, "aggregation": "sum",
	})
	formulaPropID := addProp(projColl.ID, "Score", "formula", map[string]any{"expression": `prop("Total Points") * 10`})

	// Create tasks (one restricted so public/viewer cannot see it).
	tVis, err := env.server.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
		WorkspaceID: ws.ID, CollectionID: tasksColl.ID, Title: "Visible Task", ActorID: owner.ID,
		InitialValues: map[string]json.RawMessage{ptsPropID: json.RawMessage(`4`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	tSec, err := env.server.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
		WorkspaceID: ws.ID, CollectionID: tasksColl.ID, Title: "Secret Restricted Task", ActorID: owner.ID,
		InitialValues: map[string]json.RawMessage{ptsPropID: json.RawMessage(`50`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpdatePageShareSettings(ctx, ws.ID, tSec.Page.ID, nil, false, &restrictTrue, nil, env.now); err != nil {
		t.Fatal(err)
	}

	// Upload a file to projHost for gallery cover / files property.
	upRec := doMultipartUpload(env, base+"/api/v1/files", ownerCookies, ownerCSRF, "file", "cover.png", "image/png", makeValidPNGBytes(t), map[string]string{"page_id": projHost.ID})
	if upRec.Code != http.StatusCreated {
		t.Fatalf("upload cover.png: %d %s", upRec.Code, upRec.Body.String())
	}
	var upResp struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	_ = json.Unmarshal(upRec.Body.Bytes(), &upResp)

	// Template CRUD + create row from template
	tplBody, _ := json.Marshal(map[string]any{
		"name":           "Launch Template",
		"icon":           "rocket",
		"is_default":     true,
		"default_values": map[string]any{barPropID: 75, tagsPropID: []string{"core"}},
		"blocks_json":    []map[string]any{{"type": "paragraph", "text": "Starter checklist"}},
	})
	recTpl := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+projColl.ID+"/templates", ownerCookies, ownerCSRF, nil, tplBody)
	if recTpl.Code != http.StatusCreated {
		t.Fatalf("create template: %d %s", recTpl.Code, recTpl.Body.String())
	}
	var tplOut struct {
		Template struct {
			ID string `json:"id"`
		} `json:"template"`
	}
	_ = json.Unmarshal(recTpl.Body.Bytes(), &tplOut)

	recTplList := doAuthedForm(env, http.MethodGet, base+"/api/v1/collections/"+projColl.ID+"/templates", ownerCookies, nil)
	if recTplList.Code != http.StatusOK || !strings.Contains(recTplList.Body.String(), "Launch Template") {
		t.Fatalf("list templates: %d %s", recTplList.Code, recTplList.Body.String())
	}

	// Find Due & Title property IDs on Projects
	projProps, _ := env.server.dbViewSvc.ListProperties(ctx, ws.ID, projColl.ID)
	var duePropID, titlePropID string
	for _, pr := range projProps {
		if pr.Type == "date" {
			duePropID = pr.ID
		} else if pr.Type == "title" {
			titlePropID = pr.ID
		}
	}

	rowBody, _ := json.Marshal(map[string]any{
		"title":                "Apollo Launch",
		"use_default_template": true,
		"values": map[string]any{
			relPropID:   []string{tVis.Page.ID, tSec.Page.ID},
			urlPropID:   "https://apollo.example",
			emailPropID: "apollo@secret.example",
			phonePropID: "+1 555 0199",
			filesPropID: []map[string]any{{"file_id": upResp.File.ID, "name": "cover.png", "mime": "image/png", "size_bytes": 120}},
			duePropID:   map[string]any{"start": "2026-08-01", "end": "2026-08-10"},
		},
	})
	recRow := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+projColl.ID+"/rows", ownerCookies, ownerCSRF, nil, rowBody)
	if recRow.Code != http.StatusCreated {
		t.Fatalf("create row with template: %d %s", recRow.Code, recRow.Body.String())
	}
	var rowOut struct {
		Row struct {
			PageID string `json:"page_id"`
		} `json:"row"`
	}
	_ = json.Unmarshal(recRow.Body.Bytes(), &rowOut)

	// Formula preview endpoint
	prevBody, _ := json.Marshal(map[string]any{"expression": `prop("Total Points") + 6`, "sample_row_id": rowOut.Row.PageID})
	recPrev := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+projColl.ID+"/formula-preview", ownerCookies, ownerCSRF, nil, prevBody)
	if recPrev.Code != http.StatusOK || !strings.Contains(recPrev.Body.String(), `"display":"60"`) {
		t.Fatalf("formula preview: %d %s", recPrev.Code, recPrev.Body.String())
	}

	// Rows search (?q=Apollo)
	recSearchRows := doAuthedForm(env, http.MethodGet, base+"/api/v1/collections/"+projColl.ID+"/rows?q=Apollo", ownerCookies, nil)
	if recSearchRows.Code != http.StatusOK || !strings.Contains(recSearchRows.Body.String(), "Apollo Launch") {
		t.Fatalf("rows ?q=Apollo: %d %s", recSearchRows.Code, recSearchRows.Body.String())
	}

	// Create Calendar, Gallery, Timeline views and configure Table aggregations + compound filter.
	createView := func(name, kind string) string {
		b, _ := json.Marshal(map[string]any{"name": name, "kind": kind})
		rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+projColl.ID+"/views", ownerCookies, ownerCSRF, nil, b)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create view %s: %d %s", kind, rec.Code, rec.Body.String())
		}
		var vResp struct {
			View struct {
				ID string `json:"id"`
			} `json:"view"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &vResp)
		return vResp.View.ID
	}
	calViewID := createView("Calendar", "calendar")
	galViewID := createView("Gallery", "gallery")
	timeViewID := createView("Timeline", "timeline")

	viewsList, _ := env.server.dbViewSvc.ListViews(ctx, ws.ID, projColl.ID)
	tableViewID := viewsList[0].ID
	patchTbl, _ := json.Marshal(map[string]any{
		"filters":      map[string]any{"op": "and", "rules": []map[string]any{{"rule": map[string]any{"property_id": titlePropID, "op": "is_not_empty"}}}},
		"aggregations": map[string]string{titlePropID: "count_all", rollupPropID: "sum", formulaPropID: "avg"},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/views/"+tableViewID, ownerCookies, ownerCSRF, nil, patchTbl); rec.Code != http.StatusOK {
		t.Fatalf("patch table view: %d %s", rec.Code, rec.Body.String())
	}
	patchGal, _ := json.Marshal(map[string]any{"cover_property_id": filesPropID})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/views/"+galViewID, ownerCookies, ownerCSRF, nil, patchGal); rec.Code != http.StatusOK {
		t.Fatalf("patch gallery view: %d %s", rec.Code, rec.Body.String())
	}
	_, _ = calViewID, timeViewID

	// Render authenticated Table, Calendar, Gallery, Timeline & Row Detail; check zero inline style=.
	for _, slug := range []string{"table", "calendar", "gallery", "timeline"} {
		rec := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+projHost.ID+"?view="+slug, ownerCookies, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET view %s: %d", slug, rec.Code)
		}
		html := rec.Body.String()
		if strings.Contains(html, `style="`) || strings.Contains(html, `style='`) {
			t.Fatalf("view %s emitted forbidden inline style=", slug)
		}
		if !strings.Contains(html, "blocks/dbview/style.css") || !strings.Contains(html, "Apollo Launch") {
			t.Fatalf("view %s missing stylesheet or row", slug)
		}
		if slug == "table" && !strings.Contains(html, "db-agg-row") {
			t.Fatalf("table view missing footer aggregation row")
		}
	}

	recDetail := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+rowOut.Row.PageID, ownerCookies, nil)
	if recDetail.Code != http.StatusOK {
		t.Fatalf("row detail: %d", recDetail.Code)
	}
	detailHTML := recDetail.Body.String()
	if strings.Contains(detailHTML, `style="`) || !strings.Contains(detailHTML, "Starter checklist") || !strings.Contains(detailHTML, "https://apollo.example") {
		t.Fatalf("row detail missing starter block/url or had inline style")
	}

	// CSV export & CSV import round-trip
	recExp := doAuthedForm(env, http.MethodGet, base+"/api/v1/collections/"+projColl.ID+"/export.csv?view=table", viewerCookies, nil)
	if recExp.Code != http.StatusOK || !strings.Contains(recExp.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("CSV export: %d ct=%s", recExp.Code, recExp.Header().Get("Content-Type"))
	}
	if strings.Contains(recExp.Body.String(), "Secret Restricted Task") {
		t.Fatalf("CSV export leaked restricted relation target!")
	}

	impPayload, _ := json.Marshal(map[string]any{
		"workspace_id": ws.ID,
		"title":        "Imported CSV DB",
		"csv":          "Name,Count\nRowA,10\nRowB,20\n",
	})
	recImp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/import-csv", ownerCookies, ownerCSRF, nil, impPayload)
	if recImp.Code != http.StatusCreated || !strings.Contains(recImp.Body.String(), `"imported_rows":2`) {
		t.Fatalf("CSV import: %d %s", recImp.Code, recImp.Body.String())
	}

	// Publish projHost and verify /pub/{ws}/{slug} renders Calendar/Gallery/Timeline/Table SSR without dbview.js/editor.js or PII leaks!
	pubRec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+projHost.ID+"/share", ownerCookies, ownerCSRF, nil, []byte(`{"published":true}`))
	if pubRec.Code != http.StatusOK {
		t.Fatalf("publish projects: %d %s", pubRec.Code, pubRec.Body.String())
	}
	var pubResp struct {
		Publish struct {
			Slug string `json:"slug"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(pubRec.Body.Bytes(), &pubResp)

	for _, slug := range []string{"table", "calendar", "gallery", "timeline"} {
		recPub := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+ws.Slug+"/"+pubResp.Publish.Slug+"?view="+slug, nil))
		if recPub.Code != http.StatusOK {
			t.Fatalf("GET /pub view=%s: %d %s", slug, recPub.Code, recPub.Body.String())
		}
		pubHTML := recPub.Body.String()
		if strings.Contains(pubHTML, `style="`) || strings.Contains(pubHTML, `style='`) {
			t.Fatalf("/pub view=%s emitted inline style=", slug)
		}
		if strings.Contains(pubHTML, "dbview.js") || strings.Contains(pubHTML, "editor.js") {
			t.Fatalf("/pub view=%s must not include dbview.js or editor.js", slug)
		}
		if strings.Contains(pubHTML, "apollo@secret.example") || strings.Contains(pubHTML, "+1 555 0199") || strings.Contains(pubHTML, "Secret Restricted Task") {
			t.Fatalf("/pub view=%s leaked PII or restricted relation target", slug)
		}
		if slug == "table" && (!strings.Contains(pubHTML, "https://apollo.example") || !strings.Contains(pubHTML, "Visible Task") || strings.Contains(pubHTML, "/w/"+ws.Slug+"/p/")) {
			t.Fatalf("/pub table mismatch: expected url & non-restricted relation title without internal /w/ links")
		}
	}

	// Clean up template via PATCH & DELETE
	patchTpl, _ := json.Marshal(map[string]any{"name": "Updated Launch"})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/collections/"+projColl.ID+"/templates/"+tplOut.Template.ID, ownerCookies, ownerCSRF, nil, patchTpl); rec.Code != http.StatusOK {
		t.Fatalf("patch template: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAuthedJSONWithHeaders(env, http.MethodDelete, base+"/api/v1/collections/"+projColl.ID+"/templates/"+tplOut.Template.ID, ownerCookies, ownerCSRF, nil, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete template: %d %s", rec.Code, rec.Body.String())
	}
}

func TestM3SearchCollectionACLDependenciesCSVAndETag(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "m3-owner@example.com", "M3 Owner", "strong-m3-owner-pass-123")
	member, memCookies, memCSRF := loginTestUser(t, env, "m3-member@example.com", "M3 Member", "strong-m3-member-pass-123")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "m3-shared", "M3 Shared", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}

	// B3: type=page filters kind='doc' while ?title_only=1 returns title hits across kinds without body noise.
	docPg, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Nebula Guide", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	docBodyOnly, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Other Page", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	bodyOp, _ := json.Marshal(map[string]any{
		"base_version": docBodyOnly.Version, "atomic": true, "client_id": "m3-b3",
		"ops": []map[string]any{
			{"op_id": ids.New(), "kind": "insert_block", "block_id": ids.New(), "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Mentions Nebula in body only"}}}},
		},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+docBodyOnly.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, bodyOp); rec.Code != http.StatusOK {
		t.Fatalf("insert body op: %d %s", rec.Code, rec.Body.String())
	}

	coll, hostPg, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID, Name: "Nebula DB", RowIDPrefix: "NEB", CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	recTypePage := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/search?workspace_id="+ws.ID+"&type=page&q=Nebula", ownerCookies, "", nil, nil)
	if recTypePage.Code != http.StatusOK {
		t.Fatalf("B3 search type=page: %d %s", recTypePage.Code, recTypePage.Body.String())
	}
	if !strings.Contains(recTypePage.Body.String(), docPg.ID) || strings.Contains(recTypePage.Body.String(), hostPg.ID) {
		t.Fatalf("B3 type=page must return doc pages and exclude collection host pages: %s", recTypePage.Body.String())
	}

	recTitleOnly := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/search?workspace_id="+ws.ID+"&title_only=1&q=Nebula", ownerCookies, "", nil, nil)
	if recTitleOnly.Code != http.StatusOK {
		t.Fatalf("B3 search title_only=1: %d %s", recTitleOnly.Code, recTitleOnly.Body.String())
	}
	if !strings.Contains(recTitleOnly.Body.String(), docPg.ID) || !strings.Contains(recTitleOnly.Body.String(), hostPg.ID) || strings.Contains(recTitleOnly.Body.String(), docBodyOnly.ID) {
		t.Fatalf("B3 title_only=1 mismatch: %s", recTitleOnly.Body.String())
	}

	// B6: Restricted collection returns 404 (not 403) across collection/property/template/CSV APIs.
	if rec := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+hostPg.ID+"/share", ownerCookies, ownerCSRF, nil, []byte(`{"restricted":true}`)); rec.Code != http.StatusOK {
		t.Fatalf("restrict collection: %d %s", rec.Code, rec.Body.String())
	}
	for _, ep := range []string{
		base + "/api/v1/collections/" + coll.ID + "/rows",
		base + "/api/v1/collections/" + coll.ID + "/fragment",
		base + "/api/v1/collections/" + coll.ID + "/templates",
		base + "/api/v1/collections/" + coll.ID + "/export.csv",
	} {
		rec := doAuthedJSONWithHeaders(env, http.MethodGet, ep, memCookies, "", nil, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("B6 GET %s for !canView got %d, want 404: %s", ep, rec.Code, rec.Body.String())
		}
	}

	// B8: Shared workspace CSV import with omitted workspace_id resolves collection_id's workspace cleanly (and 404s for unauthorized user).
	csvPayload, _ := json.Marshal(map[string]any{
		"collection_id": coll.ID,
		"csv":           "Title,Notes\nShared Row,Hello\nBadRow,123\n",
	})
	recImpDen := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/import-csv", memCookies, memCSRF, nil, csvPayload)
	if recImpDen.Code != http.StatusNotFound {
		t.Fatalf("B8 !canView CSV import got %d, want 404: %s", recImpDen.Code, recImpDen.Body.String())
	}
	recImpOK := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/import-csv", ownerCookies, ownerCSRF, nil, csvPayload)
	if recImpOK.Code != http.StatusOK || !strings.Contains(recImpOK.Body.String(), `"imported_rows":2`) {
		t.Fatalf("B8 CSV import got %d: %s", recImpOK.Code, recImpOK.Body.String())
	}

	// B9 + B32 + B13: Dependencies endpoint, formula rename rewrite, duplicate_property 409, percent/currency PATCH display + row_detail SSR.
	pctProp, err := env.server.dbViewSvc.CreateProperty(ctx, ws.ID, coll.ID, "Completion", dbview.PropNumber, `{"number_format":"percent"}`)
	if err != nil {
		t.Fatal(err)
	}
	dupBody, _ := json.Marshal(map[string]any{"name": "Completion", "type": "number"})
	recDup := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+coll.ID+"/properties", ownerCookies, ownerCSRF, nil, dupBody)
	if recDup.Code != http.StatusConflict || !strings.Contains(recDup.Body.String(), `"duplicate_property"`) {
		t.Fatalf("B32 duplicate property got %d: %s", recDup.Code, recDup.Body.String())
	}
	if _, err := env.server.dbViewSvc.CreateProperty(ctx, ws.ID, coll.ID, "Scaled", dbview.PropFormula, `{"expression":"prop(\"Completion\") * 100"}`); err != nil {
		t.Fatal(err)
	}
	recDeps := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/collections/"+coll.ID+"/properties/"+pctProp.ID+"/dependencies", ownerCookies, "", nil, nil)
	if recDeps.Code != http.StatusOK || !strings.Contains(recDeps.Body.String(), `"Scaled"`) {
		t.Fatalf("B9 dependencies got %d: %s", recDeps.Code, recDeps.Body.String())
	}
	renBody, _ := json.Marshal(map[string]any{"name": "Progress"})
	recRen := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/properties/"+pctProp.ID, ownerCookies, ownerCSRF, nil, renBody)
	if recRen.Code != http.StatusOK || !strings.Contains(recRen.Body.String(), `"updated_formulas":1`) {
		t.Fatalf("B9 rename got %d: %s", recRen.Code, recRen.Body.String())
	}

	// B13: PATCH cell returns display="75%" and row_detail renders scaled "75" with data-number-format="percent".
	row, err := env.server.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
		WorkspaceID: ws.ID, CollectionID: coll.ID, Title: "Pct Row", ActorID: owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	patchPct, _ := json.Marshal(map[string]any{"values": []map[string]any{{"property_id": pctProp.ID, "value": 0.75}}})
	recPct := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/rows/"+row.Page.ID+"/values", ownerCookies, ownerCSRF, nil, patchPct)
	if recPct.Code != http.StatusOK || !strings.Contains(recPct.Body.String(), `"display":"75%"`) {
		t.Fatalf("B13 PATCH cell display got %d: %s", recPct.Code, recPct.Body.String())
	}
	reqDetail := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+row.Page.ID, nil)
	for _, c := range ownerCookies {
		reqDetail.AddCookie(c)
	}
	recDetail := env.serve(reqDetail)
	if recDetail.Code != http.StatusOK || !strings.Contains(recDetail.Body.String(), `data-number-format="percent"`) || !strings.Contains(recDetail.Body.String(), `value="75"`) {
		t.Fatalf("B13 row_detail percent render mismatch: code=%d", recDetail.Code)
	}

	// B19: Collection ETag state includes collection_template mutations.
	etag1, err := env.store.GetCollectionETagState(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := env.server.dbViewSvc.CreateTemplate(ctx, dbview.CreateTemplateInput{
		WorkspaceID: ws.ID, CollectionID: coll.ID, Name: "Tpl ETag",
	})
	if err != nil {
		t.Fatal(err)
	}
	etag2, err := env.store.GetCollectionETagState(ctx, ws.ID, coll.ID)
	if err != nil || etag2 == etag1 {
		t.Fatalf("B19 ETag did not change on template create: %q vs %q (err=%v)", etag1, etag2, err)
	}
	if err := env.server.dbViewSvc.DeleteTemplate(ctx, ws.ID, tpl.ID); err != nil {
		t.Fatal(err)
	}
	etag3, err := env.store.GetCollectionETagState(ctx, ws.ID, coll.ID)
	if err != nil || etag3 == etag2 {
		t.Fatalf("B19 ETag did not change on template delete: %q vs %q (err=%v)", etag2, etag3, err)
	}
}
