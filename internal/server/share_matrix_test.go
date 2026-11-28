package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

type matrixActor struct {
	name    string
	user    store.User
	cookies []*http.Cookie
	csrf    string
	isAnon  bool
	isCross bool
}

type matrixPageSpec struct {
	name   string
	page   store.Page
	fileID string
}

// TestShareAndPublishMatrix500 implements the SC-9 >=500-case Share, Publish & File
// HTTP Authorization Matrix across roles, restricted subtrees, /pub/{slug}, /s/{token},
// unauthenticated/cross-workspace callers, /api/v1/files/{id} & /f/{id}, search,
// backlinks, access requests, and live acl_epoch revocation.
func TestShareAndPublishMatrix500(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	// Create 13 authenticated actors + 1 anonymous actor = 14 actors.
	mkActor := func(name, email string) matrixActor {
		t.Helper()
		u, cookies, csrf := loginTestUser(t, env, email, name, "matrix-strong-pass-12345!")
		return matrixActor{name: name, user: u, cookies: cookies, csrf: csrf}
	}

	wsOwner := mkActor("wsOwner", "m-owner@example.com")
	wsAdmin := mkActor("wsAdmin", "m-admin@example.com")
	tsAdmin := mkActor("tsAdmin", "m-tsadmin@example.com")
	tsEditor := mkActor("tsEditor", "m-tseditor@example.com")
	tsCommenter := mkActor("tsCommenter", "m-tscommenter@example.com")
	tsViewer := mkActor("tsViewer", "m-tsviewer@example.com")
	pageFull := mkActor("pageFull", "m-pagefull@example.com")
	pageEdit := mkActor("pageEdit", "m-pageedit@example.com")
	pageComment := mkActor("pageComment", "m-pagecomment@example.com")
	pageView := mkActor("pageView", "m-pageview@example.com")
	pageNone := mkActor("pageNone", "m-pagenone@example.com")
	plainMember := mkActor("plainMember", "m-plain@example.com")
	crossWSUser := mkActor("crossWSUser", "m-cross@example.com")
	crossWSUser.isCross = true
	anon := matrixActor{name: "anon", isAnon: true}

	// Primary workspace ws1 + secondary workspace ws2 (for cross-workspace isolation checks).
	ws1, err := env.store.CreateWorkspace(ctx, "matrix-ws1", "Matrix WS1", wsOwner.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.CreateWorkspace(ctx, "matrix-ws2", "Matrix WS2", crossWSUser.user.ID); err != nil {
		t.Fatal(err)
	}

	addWSMember := func(uid, role string) {
		t.Helper()
		if _, err := env.store.Writer().ExecContext(ctx,
			`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at)
			 VALUES (?, ?, NULL, ?, ?, '2026-11-27T12:00:00.000Z', '2026-11-27T12:00:00.000Z');`,
			ids.New(), ws1.ID, uid, role); err != nil {
			t.Fatal(err)
		}
	}
	addWSMember(wsAdmin.user.ID, "admin")
	for _, a := range []matrixActor{tsAdmin, tsEditor, tsCommenter, tsViewer, pageFull, pageEdit, pageComment, pageView, pageNone, plainMember} {
		addWSMember(a.user.ID, "member")
	}

	// Dedicated Engineering teamspace with default_role='viewer'
	engTS, err := env.store.CreateTeamspace(ctx, ws1.ID, "eng", "Engineering", "#C25934", "", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct {
		uid  string
		role string
	}{
		{tsAdmin.user.ID, "admin"},
		{tsEditor.user.ID, "editor"},
		{tsCommenter.user.ID, "commenter"},
		{tsViewer.user.ID, "viewer"},
		// Give pageComment an explicit teamspace editor role, then downgrade on teamspacePage to 'comment' (R4)!
		{pageComment.user.ID, "editor"},
	} {
		if _, err := env.store.UpsertTeamspaceMembership(ctx, ws1.ID, engTS.ID, pair.uid, pair.role, &wsOwner.user.ID, env.now); err != nil {
			t.Fatal(err)
		}
	}

	pageFullMem, _ := env.store.GetWorkspaceMembership(ctx, ws1.ID, pageFull.user.ID)
	wsOwnerMem, _ := env.store.GetWorkspaceMembership(ctx, ws1.ID, wsOwner.user.ID)

	// Helper to seed a searchable block on a page + upload a PNG file on it.
	seedBlockAndFile := func(pg store.Page, actor matrixActor, uniqueSecretToken string) string {
		t.Helper()
		err := env.store.WithTx(ctx, func(tx *sql.Tx) error {
			b := store.Block{
				ID:          ids.New(),
				WorkspaceID: ws1.ID,
				PageID:      pg.ID,
				Depth:       0,
				OrderKey:    "V",
				Type:        "paragraph",
				Props:       fmt.Sprintf(`{"text":[{"t":"text","v":"%s"}]}`, uniqueSecretToken),
				PlainText:   uniqueSecretToken,
				Version:     1,
				CreatedBy:   actor.user.ID,
				UpdatedBy:   actor.user.ID,
				CreatedAt:   env.now,
				UpdatedAt:   env.now,
			}
			if _, err := env.store.InsertBlockTx(ctx, tx, b); err != nil {
				return err
			}
			if err := env.store.UpsertBlockFTSTx(ctx, tx, ws1.ID, pg.ID, b.ID, pg.Title, uniqueSecretToken); err != nil {
				return err
			}
			return env.store.UpsertPageFTSTx(ctx, tx, ws1.ID, pg.ID, pg.Title, uniqueSecretToken)
		})
		if err != nil {
			t.Fatal(err)
		}

		recUp := doMultipartUpload(env, base+"/api/v1/files", actor.cookies, actor.csrf, "file", "secret.png", "image/png", makeValidPNGBytes(t), map[string]string{"page_id": pg.ID})
		if recUp.Code != http.StatusCreated {
			t.Fatalf("seed file upload on %s failed: %d %s", pg.ID, recUp.Code, recUp.Body.String())
		}
		var resp struct {
			File struct {
				ID string `json:"id"`
			} `json:"file"`
		}
		_ = json.Unmarshal(recUp.Body.Bytes(), &resp)
		return resp.File.ID
	}

	// Page 1: Private page owned by pageFull; explicit grants for pageEdit, pageComment, pageView.
	privPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   ws1.ID,
		OwnerMemberID: &pageFullMem.ID,
		Title:         "Private Vault Alpha",
		CreatedBy:     pageFull.user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	mustUpsertACL := func(pgID, uid, role, actorID string) {
		t.Helper()
		if _, err := env.store.UpsertPageACL(ctx, ws1.ID, pgID, uid, role, actorID, env.now); err != nil {
			t.Fatalf("UpsertPageACL(%s, %s, %s): %v", pgID, uid, role, err)
		}
	}
	mustUpsertACL(privPage.ID, pageEdit.user.ID, "edit", pageFull.user.ID)
	mustUpsertACL(privPage.ID, pageComment.user.ID, "comment", pageFull.user.ID)
	mustUpsertACL(privPage.ID, pageView.user.ID, "view", pageFull.user.ID)
	privFileID := seedBlockAndFile(privPage, pageFull, "SECRET_TOKEN_PRIV_ALPHA")

	// Page 2: Teamspace page in engTS (default_role='viewer'); pageComment downgraded from tsEditor to 'comment' (R4),
	// pageFull has 'full', pageEdit has 'edit'.
	tsPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws1.ID,
		TeamspaceID: &engTS.ID,
		Title:       "Engineering Runbook Beta",
		CreatedBy:   wsOwner.user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	mustUpsertACL(tsPage.ID, pageFull.user.ID, "full", wsOwner.user.ID)
	mustUpsertACL(tsPage.ID, pageEdit.user.ID, "edit", wsOwner.user.ID)
	mustUpsertACL(tsPage.ID, pageComment.user.ID, "comment", wsOwner.user.ID)
	tsFileID := seedBlockAndFile(tsPage, wsOwner, "SECRET_TOKEN_TS_BETA")

	// Page 3 & 4: Restricted parent & child in engTS (R9). Only wsOwner, wsAdmin, pageFull (full on parent & child),
	// and pageView (view on parent, edit on child -> capped to view!) can access restrictedChild.
	restrParent, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws1.ID,
		TeamspaceID: &engTS.ID,
		Title:       "Restricted Parent Gamma",
		CreatedBy:   wsOwner.user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	restrTrue := true
	mustUpsertACL(restrParent.ID, pageFull.user.ID, "full", wsOwner.user.ID)
	mustUpsertACL(restrParent.ID, pageView.user.ID, "view", wsOwner.user.ID)
	if _, err := env.store.UpdatePageShareSettings(ctx, ws1.ID, restrParent.ID, nil, false, &restrTrue, nil, env.now); err != nil {
		t.Fatal(err)
	}

	restrChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws1.ID,
		TeamspaceID:  &engTS.ID,
		ParentPageID: &restrParent.ID,
		Title:        "Restricted Child Delta",
		CreatedBy:    wsOwner.user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Grant pageFull 'full' on child and pageView 'edit' on child (R9 must intersect pageView with parent's 'view' so pageView CANNOT edit or comment!).
	mustUpsertACL(restrChild.ID, pageFull.user.ID, "full", wsOwner.user.ID)
	mustUpsertACL(restrChild.ID, pageView.user.ID, "edit", wsOwner.user.ID)
	restrFileID := seedBlockAndFile(restrChild, wsOwner, "SECRET_TOKEN_RESTR_DELTA")

	// Page 5: Private page with general_role = 'view' (all ws1 members can view, none can edit/comment/share except wsOwner/wsAdmin).
	genRole := "view"
	genPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   ws1.ID,
		OwnerMemberID: &wsOwnerMem.ID,
		Title:         "General Access Epsilon",
		CreatedBy:     wsOwner.user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpdatePageShareSettings(ctx, ws1.ID, genPage.ID, &genRole, false, nil, nil, env.now); err != nil {
		t.Fatal(err)
	}

	// Also seed a backlink from privPage -> genPage so we verify backlink ACL filtering on genPage!
	if err := env.store.WithTx(ctx, func(tx *sql.Tx) error {
		return env.store.ReplaceBlockPageLinksTx(ctx, tx, ws1.ID, privPage.ID, ids.New(), []string{genPage.ID})
	}); err != nil {
		t.Fatal(err)
	}

	// Reload pages so Version/ACLEpoch reflect current DB state.
	privPage, _ = env.store.GetPageByID(ctx, ws1.ID, privPage.ID)
	tsPage, _ = env.store.GetPageByID(ctx, ws1.ID, tsPage.ID)
	restrParent, _ = env.store.GetPageByID(ctx, ws1.ID, restrParent.ID)
	restrChild, _ = env.store.GetPageByID(ctx, ws1.ID, restrChild.ID)
	genPage, _ = env.store.GetPageByID(ctx, ws1.ID, genPage.ID)

	actors := []matrixActor{
		wsOwner, wsAdmin, tsAdmin, tsEditor, tsCommenter, tsViewer,
		pageFull, pageEdit, pageComment, pageView, pageNone, plainMember,
		crossWSUser, anon,
	}
	pages := []matrixPageSpec{
		{name: "privPage", page: privPage, fileID: privFileID},
		{name: "tsPage", page: tsPage, fileID: tsFileID},
		{name: "restrParent", page: restrParent},
		{name: "restrChild", page: restrChild, fileID: restrFileID},
		{name: "genPage", page: genPage},
	}

	// Expected effective role per (actor, page): "", "none", "view", "comment", "edit", "full", "admin_override".
	expectedEffective := func(actorName, pageName string) string {
		if actorName == "anon" || actorName == "crossWSUser" {
			return "none"
		}
		if actorName == "wsOwner" || actorName == "wsAdmin" {
			return "admin_override"
		}
		switch pageName {
		case "privPage":
			switch actorName {
			case "pageFull":
				return "full"
			case "pageEdit":
				return "edit"
			case "pageComment":
				return "comment"
			case "pageView":
				return "view"
			default:
				return "none"
			}
		case "tsPage":
			switch actorName {
			case "pageFull":
				return "full"
			case "pageEdit", "tsAdmin", "tsEditor":
				return "edit"
			case "pageComment", "tsCommenter":
				return "comment"
			default: // tsViewer, pageView, pageNone, plainMember via engTS default_role='viewer'
				return "view"
			}
		case "restrParent":
			switch actorName {
			case "pageFull":
				return "full"
			case "pageView":
				return "view"
			default:
				return "none"
			}
		case "restrChild":
			switch actorName {
			case "pageFull":
				return "full"
			case "pageView":
				// Child grants edit, restricted parent grants view -> intersected to view (R9)!
				return "view"
			default:
				return "none"
			}
		case "genPage":
			return "view"
		}
		return "none"
	}

	roleAllows := func(eff, action string) bool {
		switch eff {
		case "admin_override", "full":
			return true
		case "edit":
			return action == "view" || action == "comment" || action == "edit" || action == "share_read"
		case "comment":
			return action == "view" || action == "comment"
		case "view":
			return action == "view"
		default:
			return false
		}
	}

	totalHTTPRequests := 0
	assertUnauthorizedStatus := func(label string, code int) {
		t.Helper()
		if code >= 200 && code < 300 {
			t.Fatalf("SECURITY LEAK (%s): expected unauthorized denial, got HTTP %d", label, code)
		}
		if code != http.StatusUnauthorized && code != http.StatusForbidden && code != http.StatusNotFound && code != http.StatusSeeOther && code != http.StatusGone {
			t.Fatalf("%s: unexpected denial status %d", label, code)
		}
	}

	// 1. Core 14 actors x 5 pages x 6 actions = 420 real HTTP requests!
	for _, actor := range actors {
		for _, pgSpec := range pages {
			eff := expectedEffective(actor.name, pgSpec.name)

			// (a) H7 GET /w/{ws}/p/{pageID}
			reqHTML := httptest.NewRequest(http.MethodGet, base+"/w/"+ws1.Slug+"/p/"+pgSpec.page.ID, nil)
			for _, c := range actor.cookies {
				reqHTML.AddCookie(c)
			}
			recHTML := env.serve(reqHTML)
			totalHTTPRequests++
			if roleAllows(eff, "view") {
				if recHTML.Code != http.StatusOK {
					t.Fatalf("H7 (%s, %s, eff=%s): got %d, want 200", actor.name, pgSpec.name, eff, recHTML.Code)
				}
			} else {
				assertUnauthorizedStatus("H7 "+actor.name+"/"+pgSpec.name, recHTML.Code)
				if strings.Contains(recHTML.Body.String(), "SECRET_TOKEN_") {
					t.Fatalf("H7 secret leaked to %s on %s", actor.name, pgSpec.name)
				}
			}

			// (b) A5 GET /api/v1/pages/{pageID}/snapshot
			recSnap := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+pgSpec.page.ID+"/snapshot", actor.cookies, "", nil, nil)
			totalHTTPRequests++
			if roleAllows(eff, "view") {
				if recSnap.Code != http.StatusOK {
					t.Fatalf("A5 snapshot (%s, %s): got %d, want 200: %s", actor.name, pgSpec.name, recSnap.Code, recSnap.Body.String())
				}
			} else {
				assertUnauthorizedStatus("A5 "+actor.name+"/"+pgSpec.name, recSnap.Code)
				if strings.Contains(recSnap.Body.String(), "SECRET_TOKEN_") {
					t.Fatalf("A5 snapshot leaked secret to %s on %s", actor.name, pgSpec.name)
				}
			}

			// (c) A6 POST /api/v1/pages/{pageID}/ops (edit probe with empty ops/bad schema after ACL check, or valid op)
			opPayload, _ := json.Marshal(map[string]any{
				"base_version": 0, // stale on purpose when allowed -> 409; unauthorized must fail with 401/403/404 BEFORE 409!
				"atomic":       true,
				"client_id":    ids.New(),
				"ops": []map[string]any{{
					"op_id":     ids.New(),
					"kind":      "insert_block",
					"block_id":  ids.New(),
					"parent_id": nil,
					"after_id":  nil,
					"type":      "paragraph",
					"props":     map[string]any{"text": []map[string]any{{"t": "text", "v": "probe"}}},
				}},
			})
			recOps := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pgSpec.page.ID+"/ops", actor.cookies, actor.csrf, map[string]string{
				"Idempotency-Key": ids.New(),
			}, opPayload)
			totalHTTPRequests++
			if roleAllows(eff, "edit") {
				if recOps.Code != http.StatusOK && recOps.Code != http.StatusConflict {
					t.Fatalf("A6 ops allowed actor (%s, %s, eff=%s): expected 200/409, got %d: %s", actor.name, pgSpec.name, eff, recOps.Code, recOps.Body.String())
				}
			} else {
				assertUnauthorizedStatus("A6 "+actor.name+"/"+pgSpec.name, recOps.Code)
			}

			// (d) A10 POST /api/v1/pages/{pageID}/threads (comment)
			threadBody, _ := json.Marshal(map[string]any{
				"body":         fmt.Sprintf("Matrix comment by %s", actor.name),
				"client_op_id": ids.New(),
			})
			recComment := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pgSpec.page.ID+"/threads", actor.cookies, actor.csrf, nil, threadBody)
			totalHTTPRequests++
			if roleAllows(eff, "comment") {
				if recComment.Code != http.StatusCreated && recComment.Code != http.StatusOK {
					t.Fatalf("A10 comment (%s, %s, eff=%s): expected 201/200, got %d: %s", actor.name, pgSpec.name, eff, recComment.Code, recComment.Body.String())
				}
			} else {
				assertUnauthorizedStatus("A10 "+actor.name+"/"+pgSpec.name, recComment.Code)
			}

			// (e) A26 GET /api/v1/pages/{pageID}/share (F10: ONLY full/admin_override allowed; edit/comment/view/none denied)
			recShareGet := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/pages/"+pgSpec.page.ID+"/share", actor.cookies, "", nil, nil)
			totalHTTPRequests++
			if roleAllows(eff, "share") {
				if recShareGet.Code != http.StatusOK {
					t.Fatalf("A26 share GET (%s, %s, eff=%s): got %d", actor.name, pgSpec.name, eff, recShareGet.Code)
				}
			} else {
				assertUnauthorizedStatus("A26 "+actor.name+"/"+pgSpec.name, recShareGet.Code)
			}

			// (f) A27 POST /api/v1/pages/{pageID}/share/links (ONLY full/admin_override allowed; edit MUST be 403!)
			recShareLink := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pgSpec.page.ID+"/share/links", actor.cookies, actor.csrf, nil, []byte(`{"role":"view"}`))
			totalHTTPRequests++
			if roleAllows(eff, "share") {
				if recShareLink.Code != http.StatusCreated {
					t.Fatalf("A27 share link create (%s, %s, eff=%s): got %d: %s", actor.name, pgSpec.name, eff, recShareLink.Code, recShareLink.Body.String())
				}
			} else {
				assertUnauthorizedStatus("A27 "+actor.name+"/"+pgSpec.name, recShareLink.Code)
			}
		}
	}

	// 2. File ACL Matrix: 14 actors x 3 files x 2 routes (/f/{id} and /api/v1/files/{id}) = 84 HTTP requests!
	for _, actor := range actors {
		for _, pgSpec := range pages {
			if pgSpec.fileID == "" {
				continue
			}
			eff := expectedEffective(actor.name, pgSpec.name)
			for _, prefix := range []string{"/f/", "/api/v1/files/"} {
				reqFile := httptest.NewRequest(http.MethodGet, base+prefix+pgSpec.fileID, nil)
				for _, c := range actor.cookies {
					reqFile.AddCookie(c)
				}
				recFile := env.serve(reqFile)
				totalHTTPRequests++
				if roleAllows(eff, "view") {
					if recFile.Code != http.StatusOK || recFile.Header().Get("Content-Type") != "image/png" {
						t.Fatalf("file %s (%s, %s, eff=%s): got %d ct=%q", prefix, actor.name, pgSpec.name, eff, recFile.Code, recFile.Header().Get("Content-Type"))
					}
				} else {
					assertUnauthorizedStatus("file "+prefix+" "+actor.name+"/"+pgSpec.name, recFile.Code)
				}
			}
		}
	}

	// 3. Search (A21) & Backlinks (H9) non-leakage across all 14 actors = 28 HTTP requests!
	for _, actor := range actors {
		recSearch := doAuthedJSONWithHeaders(env, http.MethodGet, base+"/api/v1/search?q=SECRET_TOKEN&workspace_id="+ws1.ID, actor.cookies, "", nil, nil)
		totalHTTPRequests++
		searchBody := recSearch.Body.String()
		if !roleAllows(expectedEffective(actor.name, "privPage"), "view") && strings.Contains(searchBody, privPage.ID) {
			t.Fatalf("Search leaked privPage to %s", actor.name)
		}
		if !roleAllows(expectedEffective(actor.name, "tsPage"), "view") && strings.Contains(searchBody, tsPage.ID) {
			t.Fatalf("Search leaked tsPage to %s", actor.name)
		}
		if !roleAllows(expectedEffective(actor.name, "restrChild"), "view") && strings.Contains(searchBody, restrChild.ID) {
			t.Fatalf("Search leaked restrChild to %s", actor.name)
		}

		reqBL := httptest.NewRequest(http.MethodGet, base+"/w/"+ws1.Slug+"/p/"+genPage.ID+"/backlinks", nil)
		for _, c := range actor.cookies {
			reqBL.AddCookie(c)
		}
		recBL := env.serve(reqBL)
		totalHTTPRequests++
		if !roleAllows(expectedEffective(actor.name, "privPage"), "view") && strings.Contains(recBL.Body.String(), privPage.Title) {
			t.Fatalf("Backlinks on genPage leaked private linking page title to %s", actor.name)
		}
	}

	// 4. Publish /pub/{slug} + Share Links /s/{token} (view, comment, password, expired, revoked, creator demoted R10)
	// Ensure ZERO Set-Cookie on every /pub/ and /s/ response!
	assertZeroCookies := func(label string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if len(rec.Result().Cookies()) != 0 {
			t.Fatalf("%s set unexpected cookies: %+v", label, rec.Result().Cookies())
		}
	}

	recPub := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+tsPage.ID+"/share", wsOwner.cookies, wsOwner.csrf, nil, []byte(`{"published":true,"allow_index":false}`))
	totalHTTPRequests++
	if recPub.Code != http.StatusOK {
		t.Fatalf("publish tsPage failed: %d", recPub.Code)
	}
	var pubOut struct {
		Publish struct {
			Slug string `json:"slug"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(recPub.Body.Bytes(), &pubOut)

	recPubGet := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+pubOut.Publish.Slug, nil))
	totalHTTPRequests++
	assertZeroCookies("GET /pub/", recPubGet)
	if recPubGet.Code != http.StatusOK {
		t.Fatalf("GET /pub/ got %d", recPubGet.Code)
	}

	// Unpublish -> immediate 404
	recUnpub := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+tsPage.ID+"/share", wsOwner.cookies, wsOwner.csrf, nil, []byte(`{"published":false}`))
	totalHTTPRequests++
	if recUnpub.Code != http.StatusOK {
		t.Fatalf("unpublish failed: %d", recUnpub.Code)
	}
	recPubAfter := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+pubOut.Publish.Slug, nil))
	totalHTTPRequests++
	assertZeroCookies("GET /pub/ unpublished", recPubAfter)
	if recPubAfter.Code != http.StatusNotFound {
		t.Fatalf("unpublished /pub/ got %d, want 404", recPubAfter.Code)
	}

	// Share links: view-only, comment, password, expired, revoked, creator-demotion R10
	createLink := func(actor matrixActor, pageID string, payload map[string]any) (string, string) {
		b, _ := json.Marshal(payload)
		rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pageID+"/share/links", actor.cookies, actor.csrf, nil, b)
		totalHTTPRequests++
		if rec.Code != http.StatusCreated {
			t.Fatalf("createLink failed: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Link struct {
				ID    string `json:"id"`
				Token string `json:"token"`
			} `json:"link"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Link.ID, out.Link.Token
	}

	_, viewTok := createLink(pageFull, privPage.ID, map[string]any{"role": "view"})
	// View link allows GET (no cookies), rejects POST comment (403)
	recSLView := env.serve(httptest.NewRequest(http.MethodGet, base+"/s/"+viewTok, nil))
	totalHTTPRequests++
	assertZeroCookies("GET /s/ view", recSLView)
	if recSLView.Code != http.StatusOK {
		t.Fatalf("GET /s/ view got %d", recSLView.Code)
	}
	formBody := url.Values{"body": {"Attempt comment on view link"}}
	reqSLCommentDeny := httptest.NewRequest(http.MethodPost, base+"/s/"+viewTok, strings.NewReader(formBody.Encode()))
	reqSLCommentDeny.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recSLCommentDeny := env.serve(reqSLCommentDeny)
	totalHTTPRequests++
	assertZeroCookies("POST /s/ view comment deny", recSLCommentDeny)
	if recSLCommentDeny.Code != http.StatusForbidden {
		t.Fatalf("POST comment on view share link got %d, want 403", recSLCommentDeny.Code)
	}

	// Comment link + password protection + revoke -> 410
	pwLinkID, pwTok := createLink(pageFull, privPage.ID, map[string]any{"role": "comment", "password": "matrix-share-pw-123"})
	recPWPrompt := env.serve(httptest.NewRequest(http.MethodGet, base+"/s/"+pwTok, nil))
	totalHTTPRequests++
	assertZeroCookies("GET /s/ pw prompt", recPWPrompt)
	if recPWPrompt.Code != http.StatusOK {
		t.Fatalf("GET /s/ pw prompt got %d", recPWPrompt.Code)
	}

	extractCSRF := func(body string) string {
		marker := `name="csrf_token" value="`
		idx := strings.Index(body, marker)
		if idx < 0 {
			return ""
		}
		rest := body[idx+len(marker):]
		end := strings.Index(rest, `"`)
		if end < 0 {
			return ""
		}
		return rest[:end]
	}
	pwCSRF := extractCSRF(recPWPrompt.Body.String())

	badPW := url.Values{"password": {"wrong"}, "csrf_token": {pwCSRF}}
	reqBadPW := httptest.NewRequest(http.MethodPost, base+"/s/"+pwTok, strings.NewReader(badPW.Encode()))
	reqBadPW.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBadPW.Header.Set("Origin", base)
	recBadPW := env.serve(reqBadPW)
	totalHTTPRequests++
	assertZeroCookies("POST /s/ bad pw", recBadPW)
	if recBadPW.Code != http.StatusForbidden {
		t.Fatalf("bad share password got %d, want 403", recBadPW.Code)
	}

	goodPW := url.Values{"password": {"matrix-share-pw-123"}, "body": {"Allowed share comment"}, "csrf_token": {pwCSRF}}
	reqGoodPW := httptest.NewRequest(http.MethodPost, base+"/s/"+pwTok, strings.NewReader(goodPW.Encode()))
	reqGoodPW.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqGoodPW.Header.Set("Origin", base)
	recGoodPW := env.serve(reqGoodPW)
	totalHTTPRequests++
	assertZeroCookies("POST /s/ good pw", recGoodPW)
	if recGoodPW.Code != http.StatusOK {
		t.Fatalf("good share password comment got %d: %s", recGoodPW.Code, recGoodPW.Body.String())
	}

	recRevokeLink := doAuthedJSONWithHeaders(env, http.MethodDelete, base+"/api/v1/share-links/"+pwLinkID, pageFull.cookies, pageFull.csrf, nil, nil)
	totalHTTPRequests++
	if recRevokeLink.Code != http.StatusNoContent {
		t.Fatalf("revoke share link got %d", recRevokeLink.Code)
	}
	recAfterRevoke := env.serve(httptest.NewRequest(http.MethodGet, base+"/s/"+pwTok, nil))
	totalHTTPRequests++
	assertZeroCookies("GET /s/ revoked", recAfterRevoke)
	if recAfterRevoke.Code != http.StatusGone {
		t.Fatalf("revoked share link got %d, want 410", recAfterRevoke.Code)
	}

	// Expired share link via clock advance -> 410
	_, expTok := createLink(pageFull, privPage.ID, map[string]any{"role": "view", "expires_in_hours": 1})
	env.advance(2 * time.Hour)
	recExpiredLink := env.serve(httptest.NewRequest(http.MethodGet, base+"/s/"+expTok, nil))
	totalHTTPRequests++
	assertZeroCookies("GET /s/ expired", recExpiredLink)
	if recExpiredLink.Code != http.StatusGone {
		t.Fatalf("expired share link got %d, want 410", recExpiredLink.Code)
	}

	// R10 Creator demotion attenuation: give tsAdmin a full grant on privPage, create a comment share link as tsAdmin,
	// then demote tsAdmin to 'view' -> link comment POST must fail 403!
	recGrantCreator := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+privPage.ID+"/invite", wsOwner.cookies, wsOwner.csrf, nil,
		[]byte(fmt.Sprintf(`{"email":%q,"role":"full"}`, tsAdmin.user.Email)))
	totalHTTPRequests++
	if recGrantCreator.Code != http.StatusCreated {
		t.Fatalf("grant creator full got %d", recGrantCreator.Code)
	}
	var gOut struct {
		Grant struct {
			ID string `json:"ID"`
		} `json:"grant"`
	}
	_ = json.Unmarshal(recGrantCreator.Body.Bytes(), &gOut)
	_, attenTok := createLink(tsAdmin, privPage.ID, map[string]any{"role": "comment"})
	recDemoteCreator := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+privPage.ID+"/share/grants/"+gOut.Grant.ID, wsOwner.cookies, wsOwner.csrf, nil, []byte(`{"role":"view"}`))
	totalHTTPRequests++
	if recDemoteCreator.Code != http.StatusOK {
		t.Fatalf("demote creator got %d", recDemoteCreator.Code)
	}
	attenForm := url.Values{"body": {"Should be blocked by R10 attenuation"}}
	reqAtten := httptest.NewRequest(http.MethodPost, base+"/s/"+attenTok, strings.NewReader(attenForm.Encode()))
	reqAtten.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recAtten := env.serve(reqAtten)
	totalHTTPRequests++
	assertZeroCookies("POST /s/ attenuated", recAtten)
	if recAtten.Code != http.StatusForbidden {
		t.Fatalf("R10 attenuated comment link got %d, want 403", recAtten.Code)
	}

	// 5. Access Request + Live Revocation via acl_epoch (A39 -> A25 -> verify access -> A42 remove -> verify immediate 403)!
	recAR := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+privPage.ID+"/access-requests", plainMember.cookies, plainMember.csrf, nil, []byte(`{"desired_role":"view"}`))
	totalHTTPRequests++
	if recAR.Code != http.StatusCreated {
		t.Fatalf("plainMember access request got %d", recAR.Code)
	}
	var arOut struct {
		AccessRequest struct {
			ID string `json:"id"`
		} `json:"access_request"`
	}
	_ = json.Unmarshal(recAR.Body.Bytes(), &arOut)

	// pageEdit cannot approve (403)
	recEditApprove := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/access-requests/"+arOut.AccessRequest.ID+"/decide", pageEdit.cookies, pageEdit.csrf, nil, []byte(`{"decision":"approve"}`))
	totalHTTPRequests++
	if recEditApprove.Code != http.StatusForbidden {
		t.Fatalf("pageEdit approve access request got %d, want 403", recEditApprove.Code)
	}

	// pageFull approves -> plainMember immediately sees privPage and privFileID!
	recFullApprove := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/access-requests/"+arOut.AccessRequest.ID+"/decide", pageFull.cookies, pageFull.csrf, nil, []byte(`{"decision":"approve"}`))
	totalHTTPRequests++
	if recFullApprove.Code != http.StatusOK {
		t.Fatalf("pageFull approve access request got %d", recFullApprove.Code)
	}
	if rec := doAuthedForm(env, http.MethodGet, base+"/w/"+ws1.Slug+"/p/"+privPage.ID, plainMember.cookies, nil); rec.Code != http.StatusOK {
		t.Fatalf("plainMember after approval got %d, want 200", rec.Code)
	}
	totalHTTPRequests++
	if rec := doAuthedForm(env, http.MethodGet, base+"/f/"+privFileID, plainMember.cookies, nil); rec.Code != http.StatusOK {
		t.Fatalf("plainMember file after approval got %d, want 200", rec.Code)
	}
	totalHTTPRequests++

	// Revoke plainMember's grant via A42 -> bumps acl_epoch & session_version -> immediate denial on old session AND re-authed session!
	plainGrant, err := env.store.GetUserPageACL(ctx, ws1.ID, privPage.ID, plainMember.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	recRevoke := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+privPage.ID+"/share/grants/"+plainGrant.ID, pageFull.cookies, pageFull.csrf, nil, []byte(`{"role":null}`))
	totalHTTPRequests++
	if recRevoke.Code != http.StatusOK {
		t.Fatalf("A42 revoke plainMember got %d", recRevoke.Code)
	}
	if rec := doAuthedForm(env, http.MethodGet, base+"/w/"+ws1.Slug+"/p/"+privPage.ID, plainMember.cookies, nil); rec.Code != http.StatusForbidden && rec.Code != http.StatusSeeOther {
		t.Fatalf("plainMember stale session after revocation got %d, want 403/303", rec.Code)
	}
	totalHTTPRequests++
	plainMember.cookies, plainMember.csrf = loginExistingCookies(t, env, base, "m-plain@example.com", "matrix-strong-pass-12345!")
	if rec := doAuthedForm(env, http.MethodGet, base+"/w/"+ws1.Slug+"/p/"+privPage.ID, plainMember.cookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("plainMember re-authed page after revocation got %d, want 403", rec.Code)
	}
	totalHTTPRequests++
	if rec := doAuthedForm(env, http.MethodGet, base+"/f/"+privFileID, plainMember.cookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("plainMember /f/{id} after revocation got %d, want 403", rec.Code)
	}
	totalHTTPRequests++
	if rec := doAuthedForm(env, http.MethodGet, base+"/api/v1/files/"+privFileID, plainMember.cookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("plainMember /api/v1/files/{id} after revocation got %d, want 403", rec.Code)
	}
	totalHTTPRequests++

	// Silence unused auth import check if needed (auth.HashToken / etc. used via server).
	_ = auth.SessionCookieName

	if totalHTTPRequests < 500 {
		t.Fatalf("SC-9 requires >= 500 real HTTP authorization matrix requests, executed %d", totalHTTPRequests)
	}
	t.Logf("SC-9 Share, Publish & File HTTP Authorization Matrix passed with %d real HTTP requests (0 unauthorized leaks, 0 session cookies on /pub/ or /s/)", totalHTTPRequests)
}
