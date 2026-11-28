package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/store"
)

func TestWave4CollectionGlobalSortPaginationSavedViews(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "w4-coll@acme.test", "Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "w4-coll", "W4 Coll", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	coll, hostPg, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Global Sort DB",
		RowIDPrefix: "GS",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	numProp, err := env.server.dbViewSvc.CreateProperty(ctx, ws.ID, coll.ID, "Score", dbview.PropNumber, `{}`)
	if err != nil {
		t.Fatalf("CreateProperty: %v", err)
	}
	props, err := env.server.dbViewSvc.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	var statusProp store.Property
	for _, p := range props {
		if p.Type == dbview.PropStatus {
			statusProp = p
			break
		}
	}

	// Seed 6 rows in scrambled number + status order including one empty Score (RUN-08).
	seed := []struct {
		title  string
		score  *int
		status string
	}{
		{"EmptyScore", nil, "done"},
		{"Score5", intPtr(5), "todo"},
		{"Score2", intPtr(2), "doing"},
		{"Score1", intPtr(1), "todo"},
		{"Score4", intPtr(4), "done"},
		{"Score3", intPtr(3), "doing"},
	}
	for _, item := range seed {
		vals := map[string]json.RawMessage{
			statusProp.ID: json.RawMessage(fmt.Sprintf("%q", item.status)),
		}
		if item.score != nil {
			vals[numProp.ID] = json.RawMessage(fmt.Sprintf("%d", *item.score))
		}
		if _, err := env.server.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
			WorkspaceID:   ws.ID,
			CollectionID:  coll.ID,
			Title:         item.title,
			ActorID:       owner.ID,
			InitialValues: vals,
		}); err != nil {
			t.Fatalf("CreateRow %s: %v", item.title, err)
		}
	}

	// 1. Global ASC pagination across 3 pages of size 2 must be [Score1, Score2], [Score3, Score4], [Score5, EmptyScore].
	var gotTitles []string
	cursor := ""
	for pageIdx := 0; pageIdx < 3; pageIdx++ {
		u := fmt.Sprintf("%s/api/v1/collections/%s/rows?sort=%s&dir=asc&limit=2", base, coll.ID, numProp.ID)
		if cursor != "" {
			u += "&cursor=" + url.QueryEscape(cursor)
		}
		rec := doAuthedJSONWithHeaders(env, http.MethodGet, u, ownerCookies, ownerCSRF, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d status=%d body=%s", pageIdx, rec.Code, rec.Body.String())
		}
		var payload struct {
			TotalCount int    `json:"total_count"`
			HasMore    bool   `json:"has_more"`
			NextCursor string `json:"next_cursor"`
			Rows       []struct {
				Title string `json:"title"`
			} `json:"rows"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode page %d: %v", pageIdx, err)
		}
		if payload.TotalCount != 6 {
			t.Fatalf("page %d total_count = %d, want 6", pageIdx, payload.TotalCount)
		}
		if len(payload.Rows) != 2 {
			t.Fatalf("page %d row count = %d, want 2", pageIdx, len(payload.Rows))
		}
		for _, r := range payload.Rows {
			gotTitles = append(gotTitles, r.Title)
		}
		if pageIdx < 2 && (!payload.HasMore || payload.NextCursor == "") {
			t.Fatalf("page %d expected has_more=true and next_cursor", pageIdx)
		}
		if pageIdx == 2 && payload.HasMore {
			t.Fatalf("page 2 expected has_more=false")
		}
		cursor = payload.NextCursor
	}
	wantTitles := []string{"Score1", "Score2", "Score3", "Score4", "Score5", "EmptyScore"}
	if strings.Join(gotTitles, ",") != strings.Join(wantTitles, ",") {
		t.Fatalf("global paginated ASC order = %v, want %v", gotTitles, wantTitles)
	}

	// 2. Status sort uses option order (todo -> doing -> done), NOT alphabetical (done -> doing -> todo).
	statusProj, err := env.server.dbViewSvc.ProjectView(ctx, dbview.ProjectViewInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		SortBy:       "status",
		SortDir:      dbview.SortAsc,
		Limit:        2,
	})
	if err != nil {
		t.Fatalf("ProjectView status: %v", err)
	}
	if len(statusProj.Rows) != 2 || statusProj.Rows[0].StatusID != "todo" || statusProj.Rows[1].StatusID != "todo" {
		t.Fatalf("expected first 2 status-sorted rows to be todo, got %+v", statusProj.Rows)
	}

	// 3. Board view counts are global across all rows even when limit=2.
	boardProj, err := env.server.dbViewSvc.ProjectView(ctx, dbview.ProjectViewInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		ViewSlug:     "board",
		Limit:        2,
	})
	if err != nil {
		t.Fatalf("ProjectView board: %v", err)
	}
	if len(boardProj.BoardColumns) != 3 {
		t.Fatalf("expected 3 board columns, got %d", len(boardProj.BoardColumns))
	}
	for _, bc := range boardProj.BoardColumns {
		if bc.Count != 2 {
			t.Errorf("board column %s global count = %d, want 2", bc.Label, bc.Count)
		}
	}

	// 4. Saved view config (saved filter + saved sort) reproduces identically without query params.
	savedView, err := env.server.dbViewSvc.CreateView(ctx, ws.ID, coll.ID, "Doing By Score Desc", dbview.ViewList, owner.ID)
	if err != nil {
		t.Fatalf("CreateView: %v", err)
	}
	fJSON, _ := json.Marshal([]dbview.FilterRule{{PropertyID: statusProp.ID, Op: "eq", Value: "doing"}})
	sJSON, _ := json.Marshal([]dbview.SortRule{{PropertyID: numProp.ID, Dir: dbview.SortDesc}})
	fs, ss := string(fJSON), string(sJSON)
	if _, err := env.server.dbViewSvc.UpdateViewConfig(ctx, ws.ID, savedView.ID, store.UpdateViewConfigInput{
		Filters: &fs,
		Sorts:   &ss,
	}); err != nil {
		t.Fatalf("UpdateViewConfig: %v", err)
	}
	recSaved := doAuthedJSONWithHeaders(env, http.MethodGet, fmt.Sprintf("%s/api/v1/collections/%s/rows?view=%s", base, coll.ID, savedView.ID), ownerCookies, ownerCSRF, nil, nil)
	if recSaved.Code != http.StatusOK {
		t.Fatalf("saved view status=%d body=%s", recSaved.Code, recSaved.Body.String())
	}
	var savedPayload struct {
		SortBy  string `json:"sort_by"`
		SortDir string `json:"sort_dir"`
		Rows    []struct {
			Title string `json:"title"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(recSaved.Body.Bytes(), &savedPayload); err != nil {
		t.Fatal(err)
	}
	if savedPayload.SortBy != numProp.ID || savedPayload.SortDir != "desc" {
		t.Fatalf("saved view sort = %s/%s, want %s/desc", savedPayload.SortBy, savedPayload.SortDir, numProp.ID)
	}
	if len(savedPayload.Rows) != 2 || savedPayload.Rows[0].Title != "Score3" || savedPayload.Rows[1].Title != "Score2" {
		t.Fatalf("saved view rows = %+v, want [Score3, Score2]", savedPayload.Rows)
	}

	// Verify SSR page view tab links cleanly to ?view=<slug> without leaking ad-hoc params.
	reqSSR := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/w/%s/p/%s?sort=%s&filter=active", base, ws.Slug, hostPg.ID, numProp.ID), nil)
	for _, c := range ownerCookies {
		reqSSR.AddCookie(c)
	}
	recSSR := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recSSR, reqSSR)
	if recSSR.Code != http.StatusOK {
		t.Fatalf("SSR collection page status=%d", recSSR.Code)
	}
	if !strings.Contains(recSSR.Body.String(), fmt.Sprintf("/w/%s/p/%s?view=%s", ws.Slug, hostPg.ID, savedView.Slug)) {
		t.Errorf("expected saved view tab href to link cleanly to ?view=%s", savedView.Slug)
	}
}

func intPtr(v int) *int { return &v }

func TestWave4NewPageContextTeamspaceAdminAndSingleOwner(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "w4-owner@acme.test", "Owner", "CorrectHorseBattery1!")
	tsAdmin, tsAdminCookies, tsAdminCSRF := loginTestUser(t, env, "w4-tsadmin@acme.test", "TS Admin", "CorrectHorseBattery1!")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "w4-member@acme.test", "Regular Member", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "w4-ctx", "W4 Context", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	tsAdminMemID := ids.New()
	nowStr := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', ?, ?);`,
		tsAdminMemID, ws.ID, tsAdmin.ID, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', ?, ?);`,
		ids.New(), ws.ID, member.ID, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	tsAdminMem := store.Membership{ID: tsAdminMemID}

	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "eng", "Engineering", "accent", "", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertTeamspaceMembership(ctx, ws.ID, ts.ID, tsAdmin.ID, "admin", &owner.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	tsPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &ts.ID,
		Title:       "Eng Root",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. New-page context: viewing tsPage exposes active_teamspace_id & active_parent_page_id in bootstrap & form.
	reqPg := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/w/%s/p/%s", base, ws.Slug, tsPage.ID), nil)
	for _, c := range ownerCookies {
		reqPg.AddCookie(c)
	}
	recPg := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recPg, reqPg)
	if recPg.Code != http.StatusOK {
		t.Fatalf("GET tsPage status=%d", recPg.Code)
	}
	body := recPg.Body.String()
	if !strings.Contains(body, `"active_teamspace_id":"`+ts.ID+`"`) || !strings.Contains(body, `"active_parent_page_id":"`+tsPage.ID+`"`) {
		t.Fatalf("expected active_teamspace_id and active_parent_page_id in page bootstrap")
	}
	if !strings.Contains(body, `name="teamspace_id" value="`+ts.ID+`"`) || !strings.Contains(body, `name="parent_page_id" value="`+tsPage.ID+`"`) {
		t.Fatalf("expected teamspace_id and parent_page_id hidden inputs in #new-page-form")
	}

	// Creating page with that context lands inside the teamspace under tsPage.
	createBody, _ := json.Marshal(map[string]any{
		"workspace_id":   ws.ID,
		"teamspace_id":   ts.ID,
		"parent_page_id": tsPage.ID,
		"title":          "Contextual Child",
	})
	recCreate := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages", ownerCookies, ownerCSRF, nil, createBody)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create contextual page status=%d body=%s", recCreate.Code, recCreate.Body.String())
	}
	var createdResp struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	_ = json.Unmarshal(recCreate.Body.Bytes(), &createdResp)
	childPg, err := env.store.GetPageByID(ctx, ws.ID, createdResp.Page.ID)
	if err != nil {
		t.Fatal(err)
	}
	if childPg.TeamspaceID == nil || *childPg.TeamspaceID != ts.ID || childPg.ParentPageID == nil || *childPg.ParentPageID != tsPage.ID {
		t.Fatalf("expected child page in teamspace %s under %s, got ts=%v parent=%v", ts.ID, tsPage.ID, childPg.TeamspaceID, childPg.ParentPageID)
	}

	// 2. Teamspace admin can update teamspace settings and add a member; regular workspace member gets 403.
	updForm := url.Values{
		"csrf_token":     {tsAdminCSRF},
		"action":         {"update"},
		"name":           {"Platform Eng"},
		"color":          {"sage"},
		"default_access": {"comment"},
	}
	reqTSUpd := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/w/%s/settings/teamspaces/%s", base, ws.Slug, ts.ID), strings.NewReader(updForm.Encode()))
	reqTSUpd.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqTSUpd.Header.Set("Origin", base)
	for _, c := range tsAdminCookies {
		reqTSUpd.AddCookie(c)
	}
	recTSUpd := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recTSUpd, reqTSUpd)
	if recTSUpd.Code != http.StatusSeeOther {
		t.Fatalf("teamspace admin update status=%d body=%s", recTSUpd.Code, recTSUpd.Body.String())
	}
	updatedTS, err := env.store.GetTeamspaceByID(ctx, ws.ID, ts.ID)
	if err != nil || updatedTS.Name != "Platform Eng" || updatedTS.DefaultRole != "commenter" {
		t.Fatalf("teamspace not updated: %+v err=%v", updatedTS, err)
	}

	// Teamspace admin can add a teamspace member.
	addMemForm := url.Values{
		"csrf_token": {tsAdminCSRF},
		"action":     {"add_member"},
		"user_id":    {member.ID},
		"role":       {"editor"},
	}
	reqAddMem := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/w/%s/settings/teamspaces/%s", base, ws.Slug, ts.ID), strings.NewReader(addMemForm.Encode()))
	reqAddMem.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqAddMem.Header.Set("Origin", base)
	for _, c := range tsAdminCookies {
		reqAddMem.AddCookie(c)
	}
	recAddMem := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recAddMem, reqAddMem)
	if recAddMem.Code != http.StatusSeeOther {
		t.Fatalf("teamspace admin add_member status=%d body=%s", recAddMem.Code, recAddMem.Body.String())
	}

	// Non-admin member cannot modify teamspace settings.
	deniedForm := url.Values{
		"csrf_token":     {memberCSRF},
		"action":         {"update"},
		"name":           {"Hacked"},
		"color":          {"accent"},
		"default_access": {"edit"},
	}
	reqDenied := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/w/%s/settings/teamspaces/%s", base, ws.Slug, ts.ID), strings.NewReader(deniedForm.Encode()))
	reqDenied.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqDenied.Header.Set("Origin", base)
	for _, c := range memberCookies {
		reqDenied.AddCookie(c)
	}
	recDenied := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recDenied, reqDenied)
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("non-admin member teamspace update status=%d, want 403", recDenied.Code)
	}

	// 3. Single workspace owner invariant: promoting a second owner is rejected (409), atomic transfer succeeds.
	recDupOwner := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/memberships/"+tsAdminMem.ID, ownerCookies, ownerCSRF, nil, []byte(`{"role":"owner"}`))
	if recDupOwner.Code != http.StatusConflict {
		t.Fatalf("promoting second owner status=%d, want 409 body=%s", recDupOwner.Code, recDupOwner.Body.String())
	}

	xferForm := url.Values{
		"csrf_token":   {ownerCSRF},
		"action":       {"transfer_ownership"},
		"new_owner_id": {tsAdmin.ID},
	}
	reqXfer := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/w/%s/settings/workspace", base, ws.Slug), strings.NewReader(xferForm.Encode()))
	reqXfer.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqXfer.Header.Set("Origin", base)
	for _, c := range ownerCookies {
		reqXfer.AddCookie(c)
	}
	recXfer := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(recXfer, reqXfer)
	if recXfer.Code != http.StatusSeeOther {
		t.Fatalf("transfer_ownership status=%d body=%s", recXfer.Code, recXfer.Body.String())
	}

	memsAfter, err := env.store.ListWorkspaceMembers(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	owners := 0
	for _, m := range memsAfter {
		if m.Role == "owner" {
			owners++
			if m.UserID != tsAdmin.ID {
				t.Errorf("unexpected owner user_id=%s, want %s", m.UserID, tsAdmin.ID)
			}
		}
		if m.UserID == owner.ID && m.Role != "admin" {
			t.Errorf("prior owner role = %q, want admin", m.Role)
		}
	}
	if owners != 1 {
		t.Fatalf("expected exactly 1 workspace owner after transfer, got %d", owners)
	}
}

func TestWave4PageRenderUnderSixSQLQueries(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, _ := loginTestUser(t, env, "w4-perf@acme.test", "Perf Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "w4-perf", "W4 Perf", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "docs", "Docs", "accent", "", "editor")
	if err != nil {
		t.Fatal(err)
	}

	// Create 24 pages across teamspace + private space to catch any N+1 ACL evaluation!
	var targetPage store.Page
	for i := 0; i < 24; i++ {
		var tsPtr *string
		if i%2 == 0 {
			tsPtr = &ts.ID
		}
		pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID: ws.ID,
			TeamspaceID: tsPtr,
			Title:       fmt.Sprintf("Sidebar Page %02d", i),
			CreatedBy:   owner.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			targetPage = pg
		}
	}

	// Clear ACL cache to prove cold-cache page render still runs < 6 SQL queries!
	env.server.aclCache.Clear()
	env.store.ResetQueryCount()

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/w/%s/p/%s", base, ws.Slug, targetPage.ID), nil)
	for _, c := range ownerCookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(rec, req)
	qCount := env.store.QueryCount()

	if rec.Code != http.StatusOK {
		t.Fatalf("GET page status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Sidebar Page 23") {
		t.Fatalf("expected all 24 sidebar pages to render")
	}
	if qCount >= 6 {
		t.Fatalf("24-page sidebar render executed %d SQL queries, want < 6", qCount)
	}
	t.Logf("24-page sidebar cold-cache render executed %d SQL queries (gate: < 6)", qCount)
}

func TestWave4FileBlobLifecycleAndCappedDiskExport(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "w4-files@acme.test", "Files Owner", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "w4-files", "W4 Files", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	pgA, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Page A", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	pgB, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Page B", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Upload two distinct text files via blob service.
	fA, err := env.server.blobSvc.Upload(ctx, blob.UploadInput{
		WorkspaceID:  ws.ID,
		PageID:       &pgA.ID,
		UploaderID:   owner.ID,
		Filename:     "doc-a.txt",
		DeclaredMIME: "text/plain",
		Body:         strings.NewReader("alpha-payload-unique-content"),
	})
	if err != nil {
		t.Fatalf("upload A: %v", err)
	}
	fB1, err := env.server.blobSvc.Upload(ctx, blob.UploadInput{
		WorkspaceID:  ws.ID,
		PageID:       &pgB.ID,
		UploaderID:   owner.ID,
		Filename:     "doc-b1.txt",
		DeclaredMIME: "text/plain",
		Body:         strings.NewReader("beta-first-unique-content"),
	})
	if err != nil {
		t.Fatalf("upload B1: %v", err)
	}
	fB2, err := env.server.blobSvc.Upload(ctx, blob.UploadInput{
		WorkspaceID:  ws.ID,
		PageID:       &pgB.ID,
		UploaderID:   owner.ID,
		Filename:     "doc-b2.txt",
		DeclaredMIME: "text/plain",
		Body:         strings.NewReader("beta-replacement-unique-content"),
	})
	if err != nil {
		t.Fatalf("upload B2: %v", err)
	}

	usageInitial, err := env.store.WorkspaceBlobUsageBytes(ctx, ws.ID)
	if err != nil || usageInitial != fA.SizeBytes+fB1.SizeBytes+fB2.SizeBytes {
		t.Fatalf("initial usage = %d, want %d (err=%v)", usageInitial, fA.SizeBytes+fB1.SizeBytes+fB2.SizeBytes, err)
	}

	// Attach fB1 to a file block on pgB, then replace its file_id with fB2 -> fB1 must be soft-deleted and quota must drop!
	resIns, err := env.server.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pgB.ID,
		BaseVersion: int64(pgB.Version),
		ActorID:     owner.ID,
		Ops: []page.Op{{
			OpID:    ids.New(),
			Kind:    "insert",
			BlockID: ids.New(),
			Type:    "file",
			Props:   json.RawMessage(fmt.Sprintf(`{"file_id":%q,"name":"doc-b1.txt","size":%d,"mime":"text/plain"}`, fB1.ID, fB1.SizeBytes)),
		}},
	})
	if err != nil {
		t.Fatalf("insert file block: %v", err)
	}
	blkID := resIns.Applied[0].BlockID
	if _, err := env.server.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pgB.ID,
		BaseVersion: resIns.PageVersion,
		ActorID:     owner.ID,
		Ops: []page.Op{{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      blkID,
			BlockVersion: 1,
			Patch:        json.RawMessage(fmt.Sprintf(`{"file_id":%q,"name":"doc-b2.txt"}`, fB2.ID)),
		}},
	}); err != nil {
		t.Fatalf("replace file_id: %v", err)
	}
	usageAfterReplace, err := env.store.WorkspaceBlobUsageBytes(ctx, ws.ID)
	if err != nil || usageAfterReplace != fA.SizeBytes+fB2.SizeBytes {
		t.Fatalf("usage after media replacement = %d, want %d", usageAfterReplace, fA.SizeBytes+fB2.SizeBytes)
	}

	// Soft-deleting pgA soft-deletes fA and drops quota immediately; restoring pgA brings fA & quota back.
	delTime := time.Now().UTC().Add(-40 * 24 * time.Hour)
	if err := env.store.DeletePageSoft(ctx, ws.ID, pgA.ID, owner.ID, delTime); err != nil {
		t.Fatalf("DeletePageSoft pgA: %v", err)
	}
	usageAfterDel, _ := env.store.WorkspaceBlobUsageBytes(ctx, ws.ID)
	if usageAfterDel != fB2.SizeBytes {
		t.Fatalf("usage after page soft-delete = %d, want %d", usageAfterDel, fB2.SizeBytes)
	}
	if _, err := env.store.RestorePage(ctx, ws.ID, pgA.ID, owner.ID, time.Now().UTC()); err != nil {
		t.Fatalf("RestorePage pgA: %v", err)
	}
	usageAfterRestore, _ := env.store.WorkspaceBlobUsageBytes(ctx, ws.ID)
	if usageAfterRestore != fA.SizeBytes+fB2.SizeBytes {
		t.Fatalf("usage after restore = %d, want %d", usageAfterRestore, fA.SizeBytes+fB2.SizeBytes)
	}

	// Soft-delete pgA again in the past and purge -> file row hard-deleted AND blob removed from disk!
	if err := env.store.DeletePageSoft(ctx, ws.ID, pgA.ID, owner.ID, delTime); err != nil {
		t.Fatalf("DeletePageSoft pgA 2: %v", err)
	}
	rep, err := env.store.PurgeExpiredTrash(ctx, time.Now().UTC().Add(-30*24*time.Hour))
	if err != nil {
		t.Fatalf("PurgeExpiredTrash: %v", err)
	}
	if rep.FilesPurged < 1 {
		t.Fatalf("expected >=1 file purged, got %+v", rep)
	}
	for _, sha := range rep.OrphanedSHA256 {
		if err := env.server.blobSvc.DeleteUnreferencedBlob(ctx, sha); err != nil {
			t.Fatalf("DeleteUnreferencedBlob: %v", err)
		}
	}
	blobAPath, _ := env.server.blobSvc.Store().BlobPath(fA.SHA256)
	if _, statErr := os.Stat(blobAPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected purged blob %s to be deleted from disk, stat err=%v", blobAPath, statErr)
	}

	// Disk-backed export streams cleanly and enforces maxExportBytes cap without OOM.
	recExp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/export", ownerCookies, ownerCSRF, nil, nil)
	if recExp.Code != http.StatusCreated {
		t.Fatalf("export create status=%d body=%s", recExp.Code, recExp.Body.String())
	}
	var expResp struct {
		ExportID    string `json:"export_id"`
		DownloadURL string `json:"download_url"`
		SizeBytes   int64  `json:"size_bytes"`
	}
	_ = json.Unmarshal(recExp.Body.Bytes(), &expResp)
	if expResp.ExportID == "" || expResp.SizeBytes <= 0 {
		t.Fatalf("invalid export response: %+v", expResp)
	}
	env.server.exportsMu.Lock()
	se := env.server.exports[expResp.ExportID]
	env.server.exportsMu.Unlock()
	if se.FilePath == "" {
		t.Fatalf("expected disk-backed FilePath in storedExport")
	}
	if _, err := os.Stat(se.FilePath); err != nil {
		t.Fatalf("expected export file on disk at %s: %v", se.FilePath, err)
	}
	dlCookies := append(append([]*http.Cookie{}, ownerCookies...), recExp.Result().Cookies()...)
	recDL := doAuthedJSONWithHeaders(env, http.MethodGet, base+expResp.DownloadURL, dlCookies, ownerCSRF, nil, nil)
	if recDL.Code != http.StatusOK {
		t.Fatalf("export download status=%d", recDL.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(recDL.Body.Bytes()), int64(recDL.Body.Len()))
	if err != nil || len(zr.File) == 0 {
		t.Fatalf("downloaded export is not a valid zip: err=%v files=%d", err, len(zr.File))
	}

	// Tight export cap returns 413 and removes any partial file.
	env.server.maxExportBytes = 64
	recTooBig := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/export", ownerCookies, ownerCSRF, nil, nil)
	if recTooBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 when export exceeds cap, got %d body=%s", recTooBig.Code, recTooBig.Body.String())
	}
}
