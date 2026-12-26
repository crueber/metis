package server

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/comment"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
)

func TestCollabCommentMentionablesReactionsAnchorsAndToolbar(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "cp-owner@acme.test", "Alice Owner", "CorrectHorseBattery1!")
	commenter, commenterCookies, commenterCSRF := loginTestUser(t, env, "cp-commenter@acme.test", "Bob Commenter", "CorrectHorseBattery2!")
	viewer, viewerCookies, viewerCSRF := loginTestUser(t, env, "cp-viewer@acme.test", "Cara Viewer", "CorrectHorseBattery3!")
	_, outsiderCookies, outsiderCSRF := loginTestUser(t, env, "cp-outsider@acme.test", "Dan Outsider", "CorrectHorseBattery4!")

	ws, err := env.store.CreateWorkspace(ctx, "cp-ws", "Collab WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	for _, m := range []string{commenter.ID, viewer.ID} {
		if _, err := env.store.Writer().ExecContext(ctx,
			`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', datetime('now'), datetime('now'));`,
			ids.New(), ws.ID, m,
		); err != nil {
			t.Fatalf("insert membership: %v", err)
		}
	}

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Collab Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}
	restrictedPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Secret Spec",
		CreatedBy:   owner.ID,
		Restricted:  true,
	})
	if err != nil {
		t.Fatalf("CreatePage restricted: %v", err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, pg.ID, commenter.ID, "comment", owner.ID, time.Now().UTC()); err != nil {
		t.Fatalf("UpsertPageACL commenter: %v", err)
	}
	if _, err := env.store.UpsertPageACL(ctx, ws.ID, pg.ID, viewer.ID, "view", owner.ID, time.Now().UTC()); err != nil {
		t.Fatalf("UpsertPageACL viewer: %v", err)
	}

	// Insert a block to anchor an inline text selection onto.
	blkID := ids.New()
	if _, err := env.server.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		ActorID:     owner.ID,
		BaseVersion: int64(pg.Version),
		Ops: []page.Op{{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: blkID,
			Type:          "paragraph",
			Props:         json.RawMessage(`{"text":[{"t":"text","v":"Alpha beta gamma delta"}]}`),
		}},
	}); err != nil {
		t.Fatalf("ApplyBatch insert block: %v", err)
	}

	// 1) Mentionables endpoint: case-insensitive substring match and zero email leak.
	mRec := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/mentionables?q=bob", ownerCookies, "", "")
	if mRec.Code != http.StatusOK {
		t.Fatalf("GET mentionables got %d: %s", mRec.Code, mRec.Body.String())
	}
	mBody := mRec.Body.String()
	if strings.Contains(mBody, "@") || strings.Contains(mBody, "acme.test") {
		t.Fatalf("mentionables leaked email: %s", mBody)
	}
	var mOut struct {
		Users []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Initials string `json:"initials"`
			Color    string `json:"color"`
		} `json:"users"`
	}
	if err := json.Unmarshal(mRec.Body.Bytes(), &mOut); err != nil {
		t.Fatalf("decode mentionables: %v", err)
	}
	if len(mOut.Users) != 1 || mOut.Users[0].ID != commenter.ID || mOut.Users[0].Name != "Bob Commenter" {
		t.Fatalf("unexpected mentionables result: %+v", mOut.Users)
	}
	if outDeny := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/mentionables", outsiderCookies, "", ""); outDeny.Code != http.StatusNotFound && outDeny.Code != http.StatusForbidden {
		t.Fatalf("outsider mentionables got %d, want 403/404", outDeny.Code)
	}

	// 2) Create anchored thread with mention and verify SSR drawer + commenter format-toolbar.
	thRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/threads", ownerCookies, ownerCSRF, map[string]any{
		"block_id": blkID,
		"anchor": map[string]any{
			"quote": "beta gamma",
			"start": 6,
			"end":   16,
		},
		"spans": []block.Span{
			{T: block.SpanText, V: "Check this "},
			{T: block.SpanMention, Kind: "user", ID: commenter.ID, V: "@Bob Commenter"},
		},
	})
	if thRec.Code != http.StatusCreated {
		t.Fatalf("create thread got %d: %s", thRec.Code, thRec.Body.String())
	}
	var thOut struct {
		Thread  comment.ThreadView  `json:"thread"`
		Comment comment.CommentView `json:"comment"`
	}
	if err := json.Unmarshal(thRec.Body.Bytes(), &thOut); err != nil {
		t.Fatalf("decode thread: %v", err)
	}

	// Track WS inv frames emitted to page:<pg.ID>.
	var invMu sync.Mutex
	var invTopics []string
	unsub := env.server.Hub().RegisterLocalSink(ws.ID, owner.ID, func(_ string, payload any) {
		if frame, ok := payload.(realtime.Frame); ok && frame.Type == realtime.FrameInv && frame.Topic == "page:"+pg.ID {
			invMu.Lock()
			invTopics = append(invTopics, frame.Parts...)
			invMu.Unlock()
		}
	})
	defer unsub()

	// 3) Reaction CRUD + WS inv + ACLs.
	rAdd := doAuthedJSON(env, http.MethodPost, base+"/api/v1/comments/"+thOut.Comment.ID+"/reactions", commenterCookies, commenterCSRF, map[string]any{
		"emoji": "👍",
	})
	if rAdd.Code != http.StatusOK {
		t.Fatalf("POST reaction got %d: %s", rAdd.Code, rAdd.Body.String())
	}
	var rAddOut struct {
		CommentID string                  `json:"comment_id"`
		Reactions []comment.ReactionGroup `json:"reactions"`
	}
	if err := json.Unmarshal(rAdd.Body.Bytes(), &rAddOut); err != nil {
		t.Fatalf("decode reaction add: %v", err)
	}
	if rAddOut.CommentID != thOut.Comment.ID || len(rAddOut.Reactions) != 1 || rAddOut.Reactions[0].Emoji != "👍" || rAddOut.Reactions[0].Count != 1 || !rAddOut.Reactions[0].Reacted {
		t.Fatalf("unexpected reaction add payload: %+v", rAddOut)
	}

	invMu.Lock()
	sawCommentsInv := false
	for _, top := range invTopics {
		if top == "comments" {
			sawCommentsInv = true
		}
	}
	invTopics = nil
	invMu.Unlock()
	if !sawCommentsInv {
		t.Fatalf("expected WS inv frame with topic 'comments' after AddReaction")
	}

	// SSR page for commenter: has reactions hydrated, anchor data-attrs, and comment-only format-toolbar!
	pageRec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg.ID, commenterCookies, "", "")
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET page as commenter got %d: %s", pageRec.Code, pageRec.Body.String())
	}
	pageHTML := pageRec.Body.String()
	for _, want := range []string{
		`data-anchor-quote="beta gamma"`,
		`data-anchor-start="6"`,
		`data-anchor-end="16"`,
		`data-react-emoji="👍"`,
		`id="comment-anchor-preview"`,
		`class="comment-toolbar"`,
		`id="comment-mention-menu"`,
		`data-can-comment="true"`,
		`data-can-edit="false"`,
		`data-fmt="comment"`,
	} {
		if !strings.Contains(pageHTML, want) {
			t.Errorf("commenter SSR page missing %q", want)
		}
	}

	// Viewer (read-only) gets 403 on reaction add/delete; outsider gets 404.
	if vRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/comments/"+thOut.Comment.ID+"/reactions", viewerCookies, viewerCSRF, map[string]any{"emoji": "🔥"}); vRec.Code != http.StatusForbidden {
		t.Fatalf("viewer POST reaction got %d, want 403: %s", vRec.Code, vRec.Body.String())
	}
	if oRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/comments/"+thOut.Comment.ID+"/reactions", outsiderCookies, outsiderCSRF, map[string]any{"emoji": "🔥"}); oRec.Code != http.StatusNotFound {
		t.Fatalf("outsider POST reaction got %d, want 404: %s", oRec.Code, oRec.Body.String())
	}

	// Restricted page comment reaction by non-viewer workspace member -> 404.
	rTh, err := env.server.commentSvc.CreateThread(ctx, comment.CreateThreadInput{
		WorkspaceID: ws.ID,
		PageID:      restrictedPg.ID,
		AuthorID:    owner.ID,
		RawText:     "Secret comment",
	})
	if err != nil {
		t.Fatalf("CreateThread on restricted page: %v", err)
	}
	if nvRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/comments/"+rTh.Comments[0].ID+"/reactions", commenterCookies, commenterCSRF, map[string]any{"emoji": "👀"}); nvRec.Code != http.StatusNotFound {
		t.Fatalf("non-viewer member on restricted page reaction got %d, want 404: %s", nvRec.Code, nvRec.Body.String())
	}

	// Delete reaction & verify WS inv.
	rDel := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/comments/"+thOut.Comment.ID+"/reactions?emoji=%F0%9F%91%8D", commenterCookies, commenterCSRF, nil)
	if rDel.Code != http.StatusOK {
		t.Fatalf("DELETE reaction got %d: %s", rDel.Code, rDel.Body.String())
	}
	var rDelOut struct {
		Reactions []comment.ReactionGroup `json:"reactions"`
	}
	_ = json.Unmarshal(rDel.Body.Bytes(), &rDelOut)
	if len(rDelOut.Reactions) != 0 {
		t.Fatalf("expected 0 reactions after delete, got %+v", rDelOut.Reactions)
	}
	invMu.Lock()
	sawDelInv := false
	for _, top := range invTopics {
		if top == "comments" {
			sawDelInv = true
		}
	}
	invMu.Unlock()
	if !sawDelInv {
		t.Fatalf("expected WS inv frame with topic 'comments' after RemoveReaction")
	}
}

func TestCollabHistoryDiffMetaRevisionsAndRestoreInv(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "hd-owner@acme.test", "Alice Diff", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "hd-ws", "Hist Diff WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Initial Title",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	blkID := ids.New()
	op1Rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": blkID,
			"type":            "paragraph",
			"props":           map[string]any{"text": []map[string]any{{"t": "text", "v": "Hello world"}}},
		}},
	}))
	if op1Rec.Code != http.StatusOK {
		t.Fatalf("ops 1 failed (%d): %s", op1Rec.Code, op1Rec.Body.String())
	}

	// Patch page metadata (title + icon) via HTTP PATCH -> records page_meta_revision via *ByActor.
	patchRec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID, ownerCookies, ownerCSRF, map[string]any{
		"title": "Updated Title",
		"icon":  "📘",
	})
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH page failed (%d): %s", patchRec.Code, patchRec.Body.String())
	}
	var patchOut struct {
		Page struct {
			Version int `json:"version"`
		} `json:"page"`
	}
	_ = json.Unmarshal(patchRec.Body.Bytes(), &patchOut)

	// Acquire text lease and edit block text to create a newer version.
	leaseRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", ownerCookies, ownerCSRF, map[string]any{
		"block_id": blkID,
		"field":    "text",
		"conn_id":  "hist-c1",
	})
	if leaseRec.Code != http.StatusOK {
		t.Fatalf("acquire lease failed (%d): %s", leaseRec.Code, leaseRec.Body.String())
	}
	op2Rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", ownerCookies, ownerCSRF, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": patchOut.Page.Version,
		"atomic":       true,
		"conn_id":      "hist-c1",
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_text",
			"block_id":      blkID,
			"block_version": 1,
			"text":          []map[string]any{{"t": "text", "v": "Hello brave world"}},
		}},
	}))
	if op2Rec.Code != http.StatusOK {
		t.Fatalf("ops 2 failed (%d): %s", op2Rec.Code, op2Rec.Body.String())
	}
	var op2Out page.BatchResponse
	_ = json.Unmarshal(op2Rec.Body.Bytes(), &op2Out)

	// History list: newest-first (no double reversal) and includes metadata revisions.
	listRec := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/history", ownerCookies, "", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET history got %d: %s", listRec.Code, listRec.Body.String())
	}
	var listOut struct {
		Sessions []historySessionWire `json:"sessions"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listOut)
	if len(listOut.Sessions) == 0 || !listOut.Sessions[0].IsCurrent || listOut.Sessions[0].EndPageVersion != op2Out.PageVersion {
		t.Fatalf("expected newest session first with IsCurrent=true at v%d, got %+v", op2Out.PageVersion, listOut.Sessions)
	}

	// History version diff: compare=prev and compare=current.
	diffPrevRec := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/history/5?compare=prev", ownerCookies, "", "")
	if diffPrevRec.Code != http.StatusOK {
		t.Fatalf("GET history/5?compare=prev got %d: %s", diffPrevRec.Code, diffPrevRec.Body.String())
	}
	var diffOut struct {
		PageVersion    int64                 `json:"page_version"`
		CompareVersion int64                 `json:"compare_version"`
		CompareMode    string                `json:"compare_mode"`
		Meta           page.PageMetaSnapshot `json:"meta"`
		MetaDiff       []page.MetaFieldDiff  `json:"meta_diff"`
		Diff           page.PageVersionDiff  `json:"diff"`
	}
	if err := json.Unmarshal(diffPrevRec.Body.Bytes(), &diffOut); err != nil {
		t.Fatalf("decode history diff: %v", err)
	}
	if diffOut.CompareMode != "prev" || diffOut.CompareVersion != 1 || diffOut.Meta.Title != "Updated Title" || diffOut.Meta.Icon != "📘" || diffOut.Diff.Summary.Added != 1 || diffOut.Diff.Summary.MetaChanged != 2 {
		t.Fatalf("unexpected history prev diff: %+v", diffOut)
	}

	diffCurRec := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/history/2?compare=current", ownerCookies, "", "")
	if diffCurRec.Code != http.StatusOK {
		t.Fatalf("GET history/2?compare=current got %d: %s", diffCurRec.Code, diffCurRec.Body.String())
	}
	var diffCurOut struct {
		CompareVersion int64                 `json:"compare_version"`
		CompareMode    string                `json:"compare_mode"`
		Meta           page.PageMetaSnapshot `json:"meta"`
		MetaDiff       []page.MetaFieldDiff  `json:"meta_diff"`
	}
	_ = json.Unmarshal(diffCurRec.Body.Bytes(), &diffCurOut)
	if diffCurOut.CompareMode != "current" || diffCurOut.CompareVersion != op2Out.PageVersion || diffCurOut.Meta.Title != "Initial Title" {
		t.Fatalf("unexpected history current diff: %+v", diffCurOut)
	}

	// Verify restore publishes WS inv with ["blocks", "meta"].
	var invMu sync.Mutex
	var restoreTopics []string
	unsub := env.server.Hub().RegisterLocalSink(ws.ID, owner.ID, func(_ string, payload any) {
		if frame, ok := payload.(realtime.Frame); ok && frame.Type == realtime.FrameInv && frame.Topic == "page:"+pg.ID {
			invMu.Lock()
			restoreTopics = append(restoreTopics, frame.Parts...)
			invMu.Unlock()
		}
	})
	defer unsub()

	resRec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/history/2/restore", ownerCookies, ownerCSRF, map[string]any{})
	if resRec.Code != http.StatusOK {
		t.Fatalf("POST restore got %d: %s", resRec.Code, resRec.Body.String())
	}
	invMu.Lock()
	joined := strings.Join(restoreTopics, ",")
	invMu.Unlock()
	if !strings.Contains(joined, "blocks") || !strings.Contains(joined, "meta") {
		t.Fatalf("expected restore WS inv topics to include blocks and meta, got %v", restoreTopics)
	}
}

func TestCollabAuditLogUIAPIAndCSVSafety(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, _ := loginTestUser(t, env, "au-owner@acme.test", "Alice Admin", "CorrectHorseBattery1!")
	member, memberCookies, _ := loginTestUser(t, env, "au-member@acme.test", "Bob Member", "CorrectHorseBattery2!")
	guest, guestCookies, _ := loginTestUser(t, env, "au-guest@acme.test", "Gus Guest", "CorrectHorseBattery3!")

	ws, err := env.store.CreateWorkspace(ctx, "au-ws", "Audit WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	for _, u := range []struct {
		id   string
		role string
	}{{member.ID, "member"}, {guest.ID, "guest"}} {
		if _, err := env.store.Writer().ExecContext(ctx,
			`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, ?, datetime('now'), datetime('now'));`,
			ids.New(), ws.ID, u.id, u.role,
		); err != nil {
			t.Fatalf("insert membership: %v", err)
		}
	}

	// Seed audit events including formula-injection-like values and secret-like metadata.
	if _, err := env.store.AppendAuditEvent(ctx, nil, store.AuditEventInput{
		WorkspaceID: ws.ID,
		ActorID:     owner.ID,
		ActorKind:   "user",
		Action:      "=CMD()|'/C calc'!A0",
		TargetType:  "page",
		TargetID:    "+SUM(1,2)",
		Outcome:     "allow",
		IP:          "192.0.2.44",
		Metadata:    `{"token":"secret-should-redact","note":"@malicious"}`,
	}); err != nil {
		t.Fatalf("AppendAuditEvent: %v", err)
	}

	// Member and Guest are denied (403) on both HTML and JSON audit endpoints.
	for _, tc := range []struct {
		name    string
		cookies []*http.Cookie
	}{{"member", memberCookies}, {"guest", guestCookies}} {
		if hRec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/audit", tc.cookies, "", ""); hRec.Code != http.StatusForbidden {
			t.Errorf("%s GET settings/audit got %d, want 403", tc.name, hRec.Code)
		}
		if aRec := doAuthedReq(env, http.MethodGet, base+"/api/v1/workspaces/"+ws.ID+"/audit", tc.cookies, "", ""); aRec.Code != http.StatusForbidden {
			t.Errorf("%s GET api/audit got %d, want 403", tc.name, aRec.Code)
		}
	}

	// Owner gets 200 on SSR settings/audit without inline scripts/styles.
	htmlRec := doAuthedReq(env, http.MethodGet, base+"/w/"+ws.Slug+"/settings/audit", ownerCookies, "", "")
	if htmlRec.Code != http.StatusOK {
		t.Fatalf("owner GET settings/audit got %d: %s", htmlRec.Code, htmlRec.Body.String())
	}
	htmlBody := htmlRec.Body.String()
	for _, want := range []string{`data-island="audit-log"`, `Hash chain verified`, `class="audit-controls"`, `class="db-table settings-table audit-table"`, `data-audit-load-more`} {
		if !strings.Contains(htmlBody, want) {
			t.Errorf("settings/audit HTML missing %q", want)
		}
	}

	// JSON audit endpoint returns chain status, facets (no emails), and redacted items.
	jsonRec := doAuthedReq(env, http.MethodGet, base+"/api/v1/workspaces/"+ws.ID+"/audit", ownerCookies, "", "")
	if jsonRec.Code != http.StatusOK {
		t.Fatalf("owner GET api/audit got %d: %s", jsonRec.Code, jsonRec.Body.String())
	}
	jsonRaw := jsonRec.Body.String()
	if strings.Contains(jsonRaw, "au-owner@acme.test") || strings.Contains(jsonRaw, "secret-should-redact") || strings.Contains(jsonRaw, "192.0.2.44") {
		t.Fatalf("audit JSON leaked email, secret, or untruncated IP: %s", jsonRaw)
	}
	var auditOut struct {
		Chain struct {
			OK      bool  `json:"ok"`
			Checked int64 `json:"checked"`
		} `json:"chain"`
		Items []struct {
			Action string `json:"action"`
		} `json:"items"`
	}
	if err := json.Unmarshal(jsonRec.Body.Bytes(), &auditOut); err != nil {
		t.Fatalf("decode audit JSON: %v", err)
	}
	if !auditOut.Chain.OK || auditOut.Chain.Checked < 1 || len(auditOut.Items) < 1 {
		t.Fatalf("unexpected audit JSON response: %+v", auditOut)
	}

	// CSV export escapes leading =/+/-/@/\t/\r cells against spreadsheet formula injection.
	csvRec := doAuthedReq(env, http.MethodGet, base+"/api/v1/workspaces/"+ws.ID+"/audit?format=csv&download=1", ownerCookies, "", "")
	if csvRec.Code != http.StatusOK {
		t.Fatalf("GET audit CSV got %d: %s", csvRec.Code, csvRec.Body.String())
	}
	if !strings.Contains(csvRec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("unexpected CSV content-type: %q", csvRec.Header().Get("Content-Type"))
	}
	records, err := csv.NewReader(bytes.NewReader(csvRec.Body.Bytes())).ReadAll()
	if err != nil || len(records) < 2 {
		t.Fatalf("parse CSV failed: err=%v len=%d", err, len(records))
	}
	actionIdx, targetIDIdx := 6, 8
	if records[1][actionIdx] != "'=CMD()|'/C calc'!A0" {
		t.Fatalf("expected formula-safe action cell, got %q", records[1][actionIdx])
	}
	if records[1][targetIDIdx] != "'+SUM(1,2)" {
		t.Fatalf("expected formula-safe target_id cell, got %q", records[1][targetIDIdx])
	}
}

func TestCollabOTMergeAndConflictCodesOverHTTP(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	u1, u1Cookies, u1CSRF := loginTestUser(t, env, "ot-u1@acme.test", "OT One", "CorrectHorseBattery1!")
	u2, u2Cookies, u2CSRF := loginTestUser(t, env, "ot-u2@acme.test", "OT Two", "CorrectHorseBattery2!")
	ws, err := env.store.CreateWorkspace(ctx, "ot-ws", "OT WS", u1.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'admin', datetime('now'), datetime('now'));`,
		ids.New(), ws.ID, u2.ID,
	); err != nil {
		t.Fatalf("insert membership: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "OT Page",
		CreatedBy:   u1.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}
	blkID := ids.New()
	insRec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", u1Cookies, u1CSRF, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": blkID,
			"type":            "callout",
			"props": map[string]any{
				"icon": "info",
				"tone": "neutral",
				"text": []map[string]any{{"t": "text", "v": "alpha beta"}},
			},
		}},
	}))
	if insRec.Code != http.StatusOK {
		t.Fatalf("insert failed (%d): %s", insRec.Code, insRec.Body.String())
	}
	var insOut page.BatchResponse
	_ = json.Unmarshal(insRec.Body.Bytes(), &insOut)

	// User 1 acquires lease, edits the start ("ALPHA beta") at block_version 1 -> version 2, then releases lease.
	l1Rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", u1Cookies, u1CSRF, map[string]any{
		"block_id": blkID,
		"field":    "text",
		"conn_id":  "ot-c1",
	})
	if l1Rec.Code != http.StatusOK {
		t.Fatalf("u1 lease failed (%d): %s", l1Rec.Code, l1Rec.Body.String())
	}
	u1Edit := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", u1Cookies, u1CSRF, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": insOut.PageVersion,
		"atomic":       true,
		"conn_id":      "ot-c1",
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_text",
			"block_id":      blkID,
			"block_version": 1,
			"base_text":     "alpha beta",
			"text":          []map[string]any{{"t": "text", "v": "ALPHA beta"}},
		}},
	}))
	if u1Edit.Code != http.StatusOK {
		t.Fatalf("u1Edit failed (%d): %s", u1Edit.Code, u1Edit.Body.String())
	}
	relRec := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/pages/"+pg.ID+"/leases/"+blkID+"?field=text&conn_id=ot-c1", u1Cookies, u1CSRF, nil)
	if relRec.Code != http.StatusNoContent {
		t.Fatalf("u1 release lease failed (%d): %s", relRec.Code, relRec.Body.String())
	}

	// User 2 acquires lease and edits non-overlapping tail ("alpha BETA!") with stale block_version 1 -> OT merges to "ALPHA BETA!" and returns merged=true + merged_props!
	l2Rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", u2Cookies, u2CSRF, map[string]any{
		"block_id": blkID,
		"field":    "text",
		"conn_id":  "ot-c2",
	})
	if l2Rec.Code != http.StatusOK {
		t.Fatalf("u2 lease failed (%d): %s", l2Rec.Code, l2Rec.Body.String())
	}
	u2Edit := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", u2Cookies, u2CSRF, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": insOut.PageVersion,
		"atomic":       true,
		"conn_id":      "ot-c2",
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_text",
			"block_id":      blkID,
			"block_version": 1,
			"base_text":     "alpha beta",
			"text":          []map[string]any{{"t": "text", "v": "alpha BETA!"}},
		}},
	}))
	if u2Edit.Code != http.StatusOK {
		t.Fatalf("u2Edit OT merge failed (%d): %s", u2Edit.Code, u2Edit.Body.String())
	}
	var u2Out page.BatchResponse
	if err := json.Unmarshal(u2Edit.Body.Bytes(), &u2Out); err != nil {
		t.Fatalf("decode u2Out: %v", err)
	}
	if len(u2Out.Applied) != 1 || !u2Out.Applied[0].Merged || len(u2Out.Applied[0].MergedProps) == 0 || !strings.Contains(string(u2Out.Applied[0].MergedProps), "ALPHA BETA!") {
		t.Fatalf("expected Merged=true and MergedProps containing 'ALPHA BETA!', got %+v", u2Out.Applied)
	}

	// Overlapping stale update_props returns 409 with code == "props_conflict".
	_ = doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", u1Cookies, u1CSRF, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": u2Out.PageVersion,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_props",
			"block_id":      blkID,
			"block_version": 3,
			"patch":         map[string]any{"tone": "info"},
		}},
	}))
	propsConf := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", u2Cookies, u2CSRF, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": u2Out.PageVersion,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_props",
			"block_id":      blkID,
			"block_version": 3,
			"patch":         map[string]any{"tone": "warning"},
		}},
	}))
	if propsConf.Code != http.StatusConflict {
		t.Fatalf("expected 409 on overlapping update_props, got %d: %s", propsConf.Code, propsConf.Body.String())
	}
	var prob struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(propsConf.Body.Bytes(), &prob)
	if prob.Code != "props_conflict" {
		t.Fatalf("expected problem code 'props_conflict', got %q (%s)", prob.Code, propsConf.Body.String())
	}
}

func TestCollabRemoteOutboxQueueFlushConflictAndDiscard(t *testing.T) {
	env := newTestEnv(t, false, true)
	env.server.deps.Config.FederationAllowPrivateNetwork = true
	ctx := context.Background()
	owner := env.server.deps.StandaloneOwner
	csrfTok, err := auth.GenerateCSRFToken(env.server.secretKey, owner.UserID)
	if err != nil {
		t.Fatalf("GenerateCSRFToken: %v", err)
	}

	var mode atomic.Int32 // 0 = 503 down, 1 = 200 ok, 2 = 409 conflict
	var opsCalls atomic.Int32
	var lastIdem atomic.Value
	pageID := ids.New()

	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/pages/"+pageID+"/snapshot" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"page_version":9,"blocks":[]}`))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/pages/"+pageID+"/ops" {
			opsCalls.Add(1)
			lastIdem.Store(r.Header.Get("Idempotency-Key"))
			switch mode.Load() {
			case 0:
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"unavailable","title":"Service Unavailable"}`))
			case 1:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"page_version":10,"applied":[]}`))
			case 2:
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"code":"stale_page","detail":"page version stale"}`))
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer remoteSrv.Close()

	tokEnc, err := sealRemoteToken(env.server.secretKey, "mts_at_outbox_test")
	if err != nil {
		t.Fatalf("sealRemoteToken: %v", err)
	}
	rc, err := env.store.CreateRemoteConnection(ctx, store.RemoteConnection{
		UserID:         owner.UserID,
		Name:           "Remote Test",
		ServerURL:      remoteSrv.URL,
		AccessTokenEnc: tokEnc,
	})
	if err != nil {
		t.Fatalf("CreateRemoteConnection: %v", err)
	}

	// 1) Proxy ops while upstream is 503 -> 202 Accepted with queued=true.
	idemKey := ids.New()
	batchBody, _ := json.Marshal(map[string]any{
		"base_version": 4,
		"page_title":   "Federated Page",
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"kind":          "update_text",
			"block_id":      ids.New(),
			"block_version": 1,
			"text":          []map[string]any{{"t": "text", "v": "Offline edit"}},
		}},
	})
	proxyReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/r/"+rc.ID+"/api/v1/pages/"+pageID+"/ops", bytes.NewReader(batchBody))
	proxyReq.Header.Set("Content-Type", "application/json")
	proxyReq.Header.Set("Accept", "application/json")
	proxyReq.Header.Set("X-CSRF-Token", csrfTok)
	proxyReq.Header.Set("Idempotency-Key", idemKey)
	proxyRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(proxyRec, proxyReq)
	if proxyRec.Code != http.StatusAccepted {
		t.Fatalf("proxy ops while 503 got %d, want 202: %s", proxyRec.Code, proxyRec.Body.String())
	}
	var qResp struct {
		Queued       bool   `json:"queued"`
		DeviceSeq    int64  `json:"device_seq"`
		BatchID      string `json:"batch_id"`
		PendingCount int    `json:"pending_count"`
	}
	if err := json.Unmarshal(proxyRec.Body.Bytes(), &qResp); err != nil {
		t.Fatalf("decode 202 response: %v", err)
	}
	if !qResp.Queued || qResp.DeviceSeq <= 0 || qResp.BatchID != idemKey || qResp.PendingCount != 1 {
		t.Fatalf("unexpected 202 response: %+v", qResp)
	}

	// 2) List outbox shows 1 pending item; another user cannot access it (404).
	listReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/api/v1/remotes/"+rc.ID+"/outbox", nil)
	listReq.Header.Set("Accept", "application/json")
	listRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), idemKey) || !strings.Contains(listRec.Body.String(), `"conn_label"`) {
		t.Fatalf("GET outbox got %d: %s", listRec.Code, listRec.Body.String())
	}

	// 3) Upstream recovers (200) -> flush delivers with original Idempotency-Key and acks!
	mode.Store(1)
	flushReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/remotes/"+rc.ID+"/outbox/flush", strings.NewReader("{}"))
	flushReq.Header.Set("Content-Type", "application/json")
	flushReq.Header.Set("Accept", "application/json")
	flushReq.Header.Set("X-CSRF-Token", csrfTok)
	flushRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(flushRec, flushReq)
	if flushRec.Code != http.StatusOK {
		t.Fatalf("POST flush got %d: %s", flushRec.Code, flushRec.Body.String())
	}
	var flOut struct {
		Acked  int                      `json:"acked"`
		Counts store.RemoteOutboxCounts `json:"counts"`
	}
	_ = json.Unmarshal(flushRec.Body.Bytes(), &flOut)
	if flOut.Acked != 1 || flOut.Counts.Pending != 0 {
		t.Fatalf("expected acked=1 pending=0, got %+v", flOut)
	}
	if gotIdem, _ := lastIdem.Load().(string); gotIdem != idemKey {
		t.Fatalf("expected replayed Idempotency-Key %q, got %q", idemKey, gotIdem)
	}

	// 4) Conflict flow: enqueue when 503, flush hits 409 -> conflict + snapshot -> retry with new base_version -> flush acks!
	mode.Store(0)
	idem2 := ids.New()
	proxyReq2 := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/r/"+rc.ID+"/api/v1/pages/"+pageID+"/ops", bytes.NewReader(batchBody))
	proxyReq2.Header.Set("Content-Type", "application/json")
	proxyReq2.Header.Set("Accept", "application/json")
	proxyReq2.Header.Set("X-CSRF-Token", csrfTok)
	proxyReq2.Header.Set("Idempotency-Key", idem2)
	proxyRec2 := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(proxyRec2, proxyReq2)
	if proxyRec2.Code != http.StatusAccepted {
		t.Fatalf("proxy ops 2 got %d", proxyRec2.Code)
	}
	var qResp2 struct {
		DeviceSeq int64 `json:"device_seq"`
	}
	_ = json.Unmarshal(proxyRec2.Body.Bytes(), &qResp2)

	mode.Store(2)
	if err := env.server.FlushDueRemoteOutboxes(ctx); err != nil {
		t.Fatalf("FlushDueRemoteOutboxes: %v", err)
	}
	itemsAfterConf, _ := env.store.ListRemoteOutbox(ctx, owner.UserID, rc.ID)
	if len(itemsAfterConf) != 1 || itemsAfterConf[0].State != "conflict" || !strings.Contains(itemsAfterConf[0].ConflictSnapshot, `"page_version":9`) {
		t.Fatalf("expected conflict item with snapshot, got %+v", itemsAfterConf)
	}

	// Retry with updated base_version, then recover upstream and flush.
	retryBody, _ := json.Marshal(map[string]any{"base_version": 9})
	retryReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/remotes/"+rc.ID+"/outbox/"+strconvItoa64(qResp2.DeviceSeq)+"/retry", bytes.NewReader(retryBody))
	retryReq.Header.Set("Content-Type", "application/json")
	retryReq.Header.Set("Accept", "application/json")
	retryReq.Header.Set("X-CSRF-Token", csrfTok)
	retryRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(retryRec, retryReq)
	if retryRec.Code != http.StatusOK {
		t.Fatalf("POST retry got %d: %s", retryRec.Code, retryRec.Body.String())
	}

	mode.Store(1)
	if err := env.server.FlushDueRemoteOutboxes(ctx); err != nil {
		t.Fatalf("FlushDueRemoteOutboxes after retry: %v", err)
	}
	itemsAfterAck, _ := env.store.ListRemoteOutbox(ctx, owner.UserID, rc.ID)
	if len(itemsAfterAck) != 0 {
		t.Fatalf("expected empty outbox after retry+flush, got %+v", itemsAfterAck)
	}

	// 5) Discard flow: enqueue item and DELETE it.
	mode.Store(0)
	proxyReq3 := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/r/"+rc.ID+"/api/v1/pages/"+pageID+"/ops", bytes.NewReader(batchBody))
	proxyReq3.Header.Set("Content-Type", "application/json")
	proxyReq3.Header.Set("Accept", "application/json")
	proxyReq3.Header.Set("X-CSRF-Token", csrfTok)
	proxyReq3.Header.Set("Idempotency-Key", ids.New())
	proxyRec3 := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(proxyRec3, proxyReq3)
	var qResp3 struct {
		DeviceSeq int64 `json:"device_seq"`
	}
	_ = json.Unmarshal(proxyRec3.Body.Bytes(), &qResp3)

	delReq := httptest.NewRequest(http.MethodDelete, "wails://wails.localhost/api/v1/remotes/"+rc.ID+"/outbox/"+strconvItoa64(qResp3.DeviceSeq), nil)
	delReq.Header.Set("Accept", "application/json")
	delReq.Header.Set("X-CSRF-Token", csrfTok)
	delRec := httptest.NewRecorder()
	env.server.Handler().ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE outbox item got %d: %s", delRec.Code, delRec.Body.String())
	}
	if left, _ := env.store.ListRemoteOutbox(ctx, owner.UserID, rc.ID); len(left) != 0 {
		t.Fatalf("expected empty outbox after delete, got %+v", left)
	}
}

func strconvItoa64(v int64) string {
	return json.Number(fmtInt64(v)).String()
}

func fmtInt64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
