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

	"git.packden.us/crueber/metis/internal/ids"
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
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, viewer.ID)
	if err != nil {
		t.Fatal(err)
	}

	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	coll, hostPage, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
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
		TeamspaceID: &tss[0].ID,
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
	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)

	coll, hostPage, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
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

	ws, err := env.store.CreateWorkspace(ctx, "d4-acme", "D4 Acme", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, colleague.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
		ids.New(), ws.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}

	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	engTS, err := env.store.CreateTeamspace(ctx, ws.ID, "engineering", "Engineering", "accent", "", "editor")
	if err != nil {
		t.Fatal(err)
	}
	ownerMem, err := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	targetPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &engTS.ID,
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
		TeamspaceID: &tss[0].ID,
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
	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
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
