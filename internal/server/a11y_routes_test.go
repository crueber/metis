package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func TestUnmatchedRoutesReturnStyledHTML404AndProblemJSON(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"

	// 1. Unauthenticated browser request to unmatched path returns styled HTML 404 (not plain text).
	reqAnon := httptest.NewRequest(http.MethodGet, base+"/no-such-route", nil)
	recAnon := env.serve(reqAnon)
	if recAnon.Code != http.StatusNotFound {
		t.Fatalf("GET /no-such-route status=%d, want 404", recAnon.Code)
	}
	if ct := recAnon.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET /no-such-route Content-Type=%q, want text/html", ct)
	}
	bodyAnon := recAnon.Body.String()
	for _, want := range []string{
		`<html lang="en"`,
		`<title>404 Not Found — Metis</title>`,
		`<div class="error-code">404</div>`,
		`<h1 class="error-title">Not Found</h1>`,
	} {
		if !strings.Contains(bodyAnon, want) {
			t.Errorf("styled 404 body missing %q", want)
		}
	}
	if strings.Contains(bodyAnon, "404 page not found") {
		t.Errorf("unexpected plain-text Go default 404 in body")
	}

	// 2. Authenticated browser request to unmatched workspace sub-route returns styled HTML 404.
	owner, cookies, _ := loginTestUser(t, env, "a11y-404@example.com", "A11y 404", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(context.Background(), "a11y-ws", "A11y WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	recAuth := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/unknown-screen", cookies, "", "")
	if recAuth.Code != http.StatusNotFound {
		t.Fatalf("authed unmatched route status=%d, want 404", recAuth.Code)
	}
	if ct := recAuth.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("authed unmatched route Content-Type=%q, want text/html", ct)
	}
	if !strings.Contains(recAuth.Body.String(), `<title>404 Not Found — Metis</title>`) {
		t.Fatalf("authed unmatched route missing ErrorPage title")
	}

	// 3. API / JSON callers still receive RFC 7807 application/problem+json 404.
	reqAPI := httptest.NewRequest(http.MethodGet, base+"/api/v1/no-such-endpoint", nil)
	recAPI := env.serve(reqAPI)
	if recAPI.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/no-such-endpoint status=%d, want 404", recAPI.Code)
	}
	if ct := recAPI.Header().Get("Content-Type"); !strings.Contains(ct, "application/problem+json") {
		t.Fatalf("GET /api/v1/no-such-endpoint Content-Type=%q, want application/problem+json", ct)
	}

	// 4. Wrong method on a registered route preserves 405 Method Not Allowed.
	reqMethod := httptest.NewRequest(http.MethodPost, base+"/healthz", nil)
	recMethod := env.serve(reqMethod)
	if recMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /healthz status=%d, want 405", recMethod.Code)
	}
}

func TestNormalizedAvatarClassesAcrossCommentInboxAndDBViewPayloads(t *testing.T) {
	t.Parallel()

	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	// Default DB user avatar_color is "#5B6068", which must resolve to "av-l" (matching SSR avatarClass).
	owner, cookies, csrf := loginTestUser(t, env, "av-owner@example.com", "Avatar Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspaceWithKind(ctx, "av-ws", "Avatar WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}

	doc, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Avatar Doc",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Comments API payloads normalize author_color to .av-* class.
	createThreadRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+doc.ID+"/threads", cookies, csrf, map[string]any{
		"text": "Hello contrast!",
	})
	if createThreadRec.Code != http.StatusCreated {
		t.Fatalf("create thread: %d (%s)", createThreadRec.Code, createThreadRec.Body.String())
	}
	var createThreadOut struct {
		Thread struct {
			ID       string `json:"id"`
			Comments []struct {
				ID          string `json:"id"`
				AuthorColor string `json:"author_color"`
			} `json:"comments"`
		} `json:"thread"`
		Comment struct {
			ID          string `json:"id"`
			AuthorColor string `json:"author_color"`
		} `json:"comment"`
	}
	if err := json.Unmarshal(createThreadRec.Body.Bytes(), &createThreadOut); err != nil {
		t.Fatal(err)
	}
	if createThreadOut.Comment.AuthorColor != "av-l" {
		t.Fatalf("POST thread comment.author_color=%q, want av-l", createThreadOut.Comment.AuthorColor)
	}
	if len(createThreadOut.Thread.Comments) != 1 || createThreadOut.Thread.Comments[0].AuthorColor != "av-l" {
		t.Fatalf("POST thread thread.comments[0].author_color=%+v, want av-l", createThreadOut.Thread.Comments)
	}

	listThreadsRec := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+doc.ID+"/threads", cookies, "", "")
	if listThreadsRec.Code != http.StatusOK {
		t.Fatalf("list threads: %d", listThreadsRec.Code)
	}
	var listThreadsOut struct {
		Threads []struct {
			Comments []struct {
				AuthorColor string `json:"author_color"`
			} `json:"comments"`
		} `json:"threads"`
	}
	if err := json.Unmarshal(listThreadsRec.Body.Bytes(), &listThreadsOut); err != nil {
		t.Fatal(err)
	}
	if len(listThreadsOut.Threads) != 1 || len(listThreadsOut.Threads[0].Comments) != 1 || listThreadsOut.Threads[0].Comments[0].AuthorColor != "av-l" {
		t.Fatalf("GET threads author_color=%+v, want av-l", listThreadsOut.Threads)
	}

	replyRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/threads/"+createThreadOut.Thread.ID+"/comments", cookies, csrf, map[string]any{
		"text": "Reply check",
	})
	if replyRec.Code != http.StatusCreated {
		t.Fatalf("reply comment: %d (%s)", replyRec.Code, replyRec.Body.String())
	}
	var replyOut struct {
		Comment struct {
			AuthorColor string `json:"author_color"`
		} `json:"comment"`
	}
	if err := json.Unmarshal(replyRec.Body.Bytes(), &replyOut); err != nil {
		t.Fatal(err)
	}
	if replyOut.Comment.AuthorColor != "av-l" {
		t.Fatalf("POST reply author_color=%q, want av-l", replyOut.Comment.AuthorColor)
	}

	// 2. Inbox notifications API normalizes actor_color to .av-* class.
	member, memCookies, memCSRF := loginTestUser(t, env, "av-member@example.com", "Avatar Member", "StrongPass!1234")
	if _, err := env.store.UpsertWorkspaceMembership(ctx, ws.ID, member.ID, "member", owner.ID, env.now); err != nil {
		t.Fatal(err)
	}
	memReplyRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/threads/"+createThreadOut.Thread.ID+"/comments", memCookies, memCSRF, map[string]any{
		"text": "Notifying owner",
	})
	if memReplyRec.Code != http.StatusCreated {
		t.Fatalf("create member reply: %d (%s)", memReplyRec.Code, memReplyRec.Body.String())
	}
	inboxRec := doAuthedReq(env, http.MethodGet, base+"/api/v1/notifications?workspace_id="+ws.ID, cookies, "", "")
	if inboxRec.Code != http.StatusOK {
		t.Fatalf("GET notifications: %d (%s)", inboxRec.Code, inboxRec.Body.String())
	}
	var inboxOut struct {
		Items []struct {
			ActorColor string `json:"actor_color"`
		} `json:"items"`
	}
	if err := json.Unmarshal(inboxRec.Body.Bytes(), &inboxOut); err != nil {
		t.Fatal(err)
	}
	if len(inboxOut.Items) == 0 || inboxOut.Items[0].ActorColor != "av-l" {
		t.Fatalf("GET notifications actor_color=%+v, want av-l", inboxOut.Items)
	}

	// 3. DBView boot JSON and rows API normalize members[].color and owner_color to .av-* class.
	coll, collPage, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Avatar Tasks",
		Template:    "tasks",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	props, err := env.server.dbViewSvc.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	initVals := map[string]json.RawMessage{}
	for _, pr := range props {
		if pr.Type == "person" {
			b, _ := json.Marshal(owner.ID)
			initVals[pr.ID] = b
			break
		}
	}
	if _, err := env.server.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
		WorkspaceID:   ws.ID,
		CollectionID:  coll.ID,
		Title:         "Contrast Row",
		ActorID:       owner.ID,
		InitialValues: initVals,
	}); err != nil {
		t.Fatal(err)
	}

	rowsRec := doAuthedReq(env, http.MethodGet, base+"/api/v1/collections/"+coll.ID+"/rows", cookies, "", "")
	if rowsRec.Code != http.StatusOK {
		t.Fatalf("GET collection rows: %d (%s)", rowsRec.Code, rowsRec.Body.String())
	}
	var rowsOut struct {
		Rows []struct {
			ViewRow struct {
				OwnerColor string `json:"owner_color"`
				Cells      []struct {
					PropertyType string `json:"property_type"`
					AvatarColor  string `json:"avatar_color"`
				} `json:"cells"`
			} `json:"view_row"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(rowsRec.Body.Bytes(), &rowsOut); err != nil {
		t.Fatal(err)
	}
	if len(rowsOut.Rows) != 1 || rowsOut.Rows[0].ViewRow.OwnerColor != "av-l" {
		t.Fatalf("GET rows owner_color=%+v, want av-l", rowsOut.Rows)
	}

	collHTMLRec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+collPage.ID, cookies, "", "")
	if collHTMLRec.Code != http.StatusOK {
		t.Fatalf("GET collection page: %d", collHTMLRec.Code)
	}
	reBoot := regexp.MustCompile(`<script type="application/json" class="db-bootstrap">([\s\S]*?)</script>`)
	m := reBoot.FindStringSubmatch(collHTMLRec.Body.String())
	if len(m) != 2 {
		t.Fatalf("missing .db-bootstrap JSON in collection page HTML")
	}
	var bootDB struct {
		Members []struct {
			Color string `json:"color"`
		} `json:"members"`
		Rows []struct {
			OwnerColor string `json:"owner_color"`
		} `json:"rows"`
	}
	if err := json.Unmarshal([]byte(m[1]), &bootDB); err != nil {
		t.Fatalf("parse db-bootstrap JSON: %v", err)
	}
	if len(bootDB.Members) == 0 || bootDB.Members[0].Color != "av-l" {
		t.Fatalf("db-bootstrap members[0].color=%+v, want av-l", bootDB.Members)
	}
	if len(bootDB.Rows) == 0 || bootDB.Rows[0].OwnerColor != "av-l" {
		t.Fatalf("db-bootstrap rows[0].owner_color=%+v, want av-l", bootDB.Rows)
	}

	// 4. Verify view.AvatarClass resolves all supported color aliases consistently.
	for raw, want := range map[string]string{
		"#5B6068": "av-l",
		"":        "av-l",
		"av-l":    "av-l",
		"slate":   "av-e",
		"blue":    "av-e",
		"av-e":    "av-e",
		"sage":    "av-h",
		"green":   "av-h",
		"av-h":    "av-h",
		"plum":    "av-m",
		"purple":  "av-m",
		"av-m":    "av-m",
	} {
		if got := view.AvatarClass(raw); got != want {
			t.Errorf("view.AvatarClass(%q) = %q, want %q", raw, got, want)
		}
	}
}
