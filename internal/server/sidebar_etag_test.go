package server

import (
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
	"git.packden.us/crueber/metis/internal/store"
)

func TestAPIPagesListParentPaginationAndACL(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	owner, _, _ := loginTestUser(t, env, "pag-owner@example.com", "Pagination Owner", "StrongPass!1234")
	member, memCookies, _ := loginTestUser(t, env, "pag-member@example.com", "Pagination Member", "StrongPass!1234")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "pag-ws", "Paginated WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, ws.ID, member.ID, "member", owner.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	parentOpen, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Open Parent",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := env.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  ws.ID,
			ParentPageID: &parentOpen.ID,
			Title:        fmt.Sprintf("Open Child %02d", i),
			CreatedBy:    owner.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &parentOpen.ID,
		Title:        "Secret Sibling Child",
		Restricted:   true,
		CreatedBy:    owner.ID,
	}); err != nil {
		t.Fatal(err)
	}

	secretParent, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Secret Parent",
		Restricted:  true,
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &secretParent.ID,
		Title:        "Nested Under Secret",
		CreatedBy:    owner.ID,
	}); err != nil {
		t.Fatal(err)
	}

	base := "https://metis.example.com"
	getAPI := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, base+path, nil)
		for _, c := range memCookies {
			req.AddCookie(c)
		}
		return env.serve(req)
	}

	// 1. Root listing with limit=2 reports has_more=true and marks Open Parent has_children=true.
	recRoots := getAPI("/api/v1/pages?workspace_id=" + ws.ID + "&parent_id=root&limit=2&offset=0")
	if recRoots.Code != http.StatusOK {
		t.Fatalf("GET root pages: got %d body=%s", recRoots.Code, recRoots.Body.String())
	}
	var rootResp struct {
		Pages []struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			HasChildren bool   `json:"has_children"`
		} `json:"pages"`
		HasMore    bool `json:"has_more"`
		NextOffset int  `json:"next_offset"`
	}
	if err := json.Unmarshal(recRoots.Body.Bytes(), &rootResp); err != nil {
		t.Fatal(err)
	}
	if len(rootResp.Pages) != 2 || !rootResp.HasMore || rootResp.NextOffset != 2 {
		t.Fatalf("unexpected rootResp pagination: len=%d hasMore=%v next=%d", len(rootResp.Pages), rootResp.HasMore, rootResp.NextOffset)
	}

	// Fetch remaining roots via offset and confirm Open Parent has_children=true and Secret Parent is omitted.
	foundOpen := false
	for off := 0; ; {
		r := getAPI(fmt.Sprintf("/api/v1/pages?workspace_id=%s&parent_id=root&limit=2&offset=%d", ws.ID, off))
		if r.Code != http.StatusOK {
			t.Fatalf("GET root offset=%d: got %d", off, r.Code)
		}
		var pageOut struct {
			Pages []struct {
				ID          string `json:"id"`
				Title       string `json:"title"`
				HasChildren bool   `json:"has_children"`
				ChildCount  int    `json:"child_count"`
			} `json:"pages"`
			HasMore    bool `json:"has_more"`
			NextOffset int  `json:"next_offset"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &pageOut); err != nil {
			t.Fatal(err)
		}
		for _, pg := range pageOut.Pages {
			if pg.ID == secretParent.ID {
				t.Fatalf("restricted secretParent leaked in root listing")
			}
			if pg.ID == parentOpen.ID {
				foundOpen = true
				if !pg.HasChildren || pg.ChildCount != 3 {
					t.Fatalf("expected Open Parent has_children=true child_count=3 (excluding restricted child), got has=%v count=%d", pg.HasChildren, pg.ChildCount)
				}
			}
		}
		if !pageOut.HasMore {
			break
		}
		off = pageOut.NextOffset
	}
	if !foundOpen {
		t.Fatalf("Open Parent missing across paginated root listing")
	}

	// 2. Listing children of Open Parent paginates cleanly and hides restricted child from member.
	recKids := getAPI("/api/v1/pages?workspace_id=" + ws.ID + "&parent_id=" + parentOpen.ID + "&limit=10&offset=0")
	if recKids.Code != http.StatusOK {
		t.Fatalf("GET open parent children: got %d body=%s", recKids.Code, recKids.Body.String())
	}
	var kidsResp struct {
		Pages []struct {
			Title string `json:"title"`
		} `json:"pages"`
	}
	if err := json.Unmarshal(recKids.Body.Bytes(), &kidsResp); err != nil {
		t.Fatal(err)
	}
	if len(kidsResp.Pages) != 3 {
		t.Fatalf("expected 3 visible children (secret omitted), got %d", len(kidsResp.Pages))
	}
	for _, k := range kidsResp.Pages {
		if k.Title == "Secret Sibling Child" {
			t.Fatalf("restricted child leaked to member")
		}
	}

	// 3. Listing children of inaccessible restricted parent returns 404.
	recDenied := getAPI("/api/v1/pages?workspace_id=" + ws.ID + "&parent_id=" + secretParent.ID)
	if recDenied.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for restricted parent_id, got %d", recDenied.Code)
	}
}

func TestLargeWorkspaceWindowedSidebarAndNarrowETag(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	owner, cookies, csrf := loginTestUser(t, env, "narrow-etag@example.com", "Narrow Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "narrow-ws", "Narrow WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	pageA, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Anchor Page A",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	pageB, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Sibling Page B",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	base := "https://metis.example.com"
	getPage := func(pageID, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pageID, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		return env.serve(req)
	}

	// 1. Narrower ETag: block edit on Page B does NOT invalidate Page A's ETag (304 Not Modified).
	recA1 := getPage(pageA.ID, "")
	if recA1.Code != http.StatusOK {
		t.Fatalf("GET Page A: got %d", recA1.Code)
	}
	etagA1 := recA1.Header().Get("ETag")
	if etagA1 == "" {
		t.Fatal("missing ETag on Page A")
	}

	opBody, _ := json.Marshal(map[string]any{
		"base_version": pageB.Version,
		"atomic":       true,
		"client_id":    "test-client",
		"ops": []map[string]any{{
			"op_id":    ids.New(),
			"kind":     "insert_block",
			"block_id": ids.New(),
			"type":     block.TypeParagraph,
			"props":    map[string]any{"text": []map[string]any{{"t": "text", "v": "Edit on B only"}}},
		}},
	})
	recOp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pageB.ID+"/ops", cookies, csrf, map[string]string{
		"Idempotency-Key": ids.New(),
	}, opBody)
	if recOp.Code != http.StatusOK {
		t.Fatalf("edit block on Page B: got %d body=%s", recOp.Code, recOp.Body.String())
	}

	if recA304 := getPage(pageA.ID, etagA1); recA304.Code != http.StatusNotModified {
		t.Fatalf("expected Page A ETag to remain valid (304) after Page B block edit, got %d (new ETag=%s old=%s)",
			recA304.Code, recA304.Header().Get("ETag"), etagA1)
	}

	// 2. Grow workspace past DefaultSidebarInlineLimit (200) using a collapsed branch under BranchX,
	// plus create a deep active chain BranchY -> ChildY -> GrandchildY.
	branchX, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Collapsed Branch X",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	branchXChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &branchX.ID,
		Title:        "Collapsed X Hidden Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 205; i++ {
		if _, err := env.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  ws.ID,
			ParentPageID: &branchXChild.ID,
			Title:        fmt.Sprintf("Hidden X Leaf %03d", i),
			CreatedBy:    owner.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}

	branchY, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Active Branch Y",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	childY, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &branchY.ID,
		Title:        "Active Child Y",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	grandchildY, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &childY.ID,
		Title:        "Active Grandchild Y",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Render deep page GrandchildY -> active ancestor chain is rendered, Collapsed Branch X shows lazy toggle,
	// and deep leaves inside Collapsed Branch X are NOT rendered inline.
	recY1 := getPage(grandchildY.ID, "")
	if recY1.Code != http.StatusOK {
		t.Fatalf("GET deep page Grandchild Y: got %d", recY1.Code)
	}
	htmlY := recY1.Body.String()
	for _, want := range []string{
		branchY.ID,
		childY.ID,
		grandchildY.ID,
		`data-lazy-expand="` + branchX.ID + `"`,
		`data-lazy-children="` + branchX.ID + `"`,
	} {
		if !strings.Contains(htmlY, want) {
			t.Fatalf("expected %q in windowed SSR page HTML", want)
		}
	}
	if strings.Contains(htmlY, "Hidden X Leaf 000") {
		t.Fatalf("did not expect deep leaf from collapsed Branch X in windowed SSR HTML")
	}
	etagY1 := recY1.Header().Get("ETag")

	// Creating a new leaf deep inside Collapsed Branch X must NOT invalidate Grandchild Y's ETag (304).
	if _, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &branchXChild.ID,
		Title:        "Another Deep X Leaf",
		CreatedBy:    owner.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if recY304 := getPage(grandchildY.ID, etagY1); recY304.Code != http.StatusNotModified {
		t.Fatalf("expected Grandchild Y ETag to stay valid (304) after deep edit in collapsed Branch X, got %d", recY304.Code)
	}

	// Renaming a visible root sibling (Collapsed Branch X) MUST invalidate Grandchild Y's ETag (200).
	recPatch := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+branchX.ID, cookies, csrf, map[string]any{
		"title": "Renamed Branch X",
	})
	if recPatch.Code != http.StatusOK {
		t.Fatalf("rename Branch X: got %d", recPatch.Code)
	}
	recY200 := getPage(grandchildY.ID, etagY1)
	if recY200.Code != http.StatusOK || !strings.Contains(recY200.Body.String(), "Renamed Branch X") {
		t.Fatalf("expected 200 and updated visible sidebar title after root rename, got %d", recY200.Code)
	}
}

func TestWindowedSidebarActiveBranchLoadMoreAndDisclosureDOM(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	owner, cookies, _ := loginTestUser(t, env, "psalms-ssr@example.com", "Psalms SSR", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "bible-ws", "Bible WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	psalms, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Psalms",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	var psalm150 store.Page
	for i := 1; i <= 150; i++ {
		pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  ws.ID,
			ParentPageID: &psalms.ID,
			Title:        fmt.Sprintf("Psalm %03d", i),
			CreatedBy:    owner.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if i == 150 {
			psalm150 = pg
		}
	}
	// Push workspace cleanly over DefaultSidebarInlineLimit (200) via an unrelated collapsed branch.
	notesRoot, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Field Notes",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		if _, err := env.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  ws.ID,
			ParentPageID: &notesRoot.ID,
			Title:        fmt.Sprintf("Note %03d", i),
			CreatedBy:    owner.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}

	base := "https://metis.example.com"

	// 1. Opening Psalms parent renders capped 100-child window + Load more button (offset=100).
	reqParent := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+psalms.ID, nil)
	for _, c := range cookies {
		reqParent.AddCookie(c)
	}
	recParent := env.serve(reqParent)
	if recParent.Code != http.StatusOK {
		t.Fatalf("GET active psalms parent: got %d", recParent.Code)
	}
	htmlParent := recParent.Body.String()
	for _, want := range []string{
		`data-windowed="1"`,
		`data-lazy-expand="` + psalms.ID + `"`,
		`aria-controls="nav-branch-` + psalms.ID + `"`,
		`data-lazy-more-parent="` + psalms.ID + `"`,
		`data-offset="100"`,
		`>150</span>`,
		`data-lazy-expand="` + notesRoot.ID + `"`,
	} {
		if !strings.Contains(htmlParent, want) {
			t.Fatalf("expected %q in parent SSR HTML", want)
		}
	}

	// 2. Opening Psalm 150 (past offset 100) auto-pages through all 150 chapters with no lingering Load more button.
	reqLeaf := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+psalm150.ID, nil)
	for _, c := range cookies {
		reqLeaf.AddCookie(c)
	}
	recLeaf := env.serve(reqLeaf)
	if recLeaf.Code != http.StatusOK {
		t.Fatalf("GET active psalm 150 page: got %d", recLeaf.Code)
	}
	htmlLeaf := recLeaf.Body.String()
	if !strings.Contains(htmlLeaf, "Psalm 150") {
		t.Fatalf("expected Psalm 150 in leaf SSR HTML")
	}
	if strings.Contains(htmlLeaf, `data-lazy-more-parent="`+psalms.ID+`"`) {
		t.Fatalf("did not expect lingering data-lazy-more-parent for Psalms when Psalm 150 already loaded all 150 children")
	}

	// 3. Verify offset=100 API returns the remaining 50 children (Psalm 101..150, has_more=false).
	apiReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v1/pages?workspace_id=%s&parent_id=%s&limit=100&offset=100", base, ws.ID, psalms.ID), nil)
	for _, c := range cookies {
		apiReq.AddCookie(c)
	}
	apiRec := env.serve(apiReq)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("GET remaining psalms offset=100: got %d body=%s", apiRec.Code, apiRec.Body.String())
	}
	var remResp struct {
		Pages []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"pages"`
		HasMore bool `json:"has_more"`
	}
	if err := json.Unmarshal(apiRec.Body.Bytes(), &remResp); err != nil {
		t.Fatal(err)
	}
	if len(remResp.Pages) != 50 || remResp.HasMore {
		t.Fatalf("expected 50 remaining pages and has_more=false, got len=%d hasMore=%v", len(remResp.Pages), remResp.HasMore)
	}
	if remResp.Pages[0].Title != "Psalm 101" || remResp.Pages[49].Title != "Psalm 150" {
		t.Fatalf("unexpected slice bounds: first=%q last=%q", remResp.Pages[0].Title, remResp.Pages[49].Title)
	}
}
