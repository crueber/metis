package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
)

// TestS2Wave2OpIDDedupeConvertAndCellValidation verifies BE-19/29 and RUN-11/12:
// - retrying the same op_id across batches with a new Idempotency-Key is idempotent
// - convert with partial props preserves existing block text
// - set_row_value validates cell values through dbview.ValidateCellValue (invalid -> 422)
func TestS2Wave2OpIDDedupeConvertAndCellValidation(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "s2w2-ops@example.com", "Ops Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "s2w2-ops", "S2W2 Ops WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
		Title:       "Dedupe & Convert Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	b1 := ids.New()
	rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": b1,
			"type":            "paragraph",
			"props":           map[string]any{"text": []map[string]any{{"t": "text", "v": "Hello World"}}},
		}},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("insert block: %d %s", rec.Code, rec.Body.String())
	}

	// Acquire lease and execute a split op.
	recLease := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", cookies, csrf, nil, mustJSON(t, map[string]any{
		"block_id": b1, "field": "text", "conn_id": "c1",
	}))
	var leaseResp struct {
		Lease struct {
			ID string `json:"id"`
		} `json:"lease"`
	}
	_ = json.Unmarshal(recLease.Body.Bytes(), &leaseResp)

	splitOpID := ids.New()
	splitIntoID := ids.New()
	splitPayload := mustJSON(t, map[string]any{
		"base_version": 2,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":         splitOpID,
			"op":            "split",
			"block_id":      b1,
			"block_version": 1,
			"into_id":       splitIntoID,
			"offset":        5,
			"lease_id":      leaseResp.Lease.ID,
		}},
	})
	recSplit1 := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, splitPayload)
	if recSplit1.Code != http.StatusOK {
		t.Fatalf("split 1: %d %s", recSplit1.Code, recSplit1.Body.String())
	}

	// Retry the exact same split op_id in a NEW batch with a DIFFERENT Idempotency-Key -> idempotent replay, still 2 blocks!
	recSplit2 := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, splitPayload)
	if recSplit2.Code != http.StatusOK {
		t.Fatalf("cross-batch split retry expected 200 idempotent replay, got %d %s", recSplit2.Code, recSplit2.Body.String())
	}
	if recSplit2.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("expected Idempotent-Replayed: true on cross-batch op_id retry")
	}
	blocks, err := env.store.ListLiveBlocksWindow(ctx, pg.ID, 50, 0)
	if err != nil || len(blocks) != 2 {
		t.Fatalf("expected exactly 2 blocks after retried split, got %d err=%v", len(blocks), err)
	}

	// Convert b1 to heading with partial props {"level": 1} (no text key) -> MUST preserve "Hello"!
	recConv := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": 3,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "convert",
			"block_id":      b1,
			"block_version": 2,
			"type":          "heading",
			"props":         map[string]any{"level": 1},
			"lease_id":      leaseResp.Lease.ID,
		}},
	}))
	if recConv.Code != http.StatusOK {
		t.Fatalf("convert block: %d %s", recConv.Code, recConv.Body.String())
	}
	blocksAfter, _ := env.store.ListLiveBlocksWindow(ctx, pg.ID, 50, 0)
	foundHello := false
	for _, b := range blocksAfter {
		if b.ID == b1 && b.Type == "heading" && b.PlainText == "Hello" && strings.Contains(b.Props, `"level":1`) {
			foundHello = true
		}
	}
	if !foundHello {
		t.Fatalf("convert dropped text or level: %+v", blocksAfter)
	}

	// Create collection with number property and test set_row_value validation (invalid string -> 422).
	recColl := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections", cookies, csrf, nil, mustJSON(t, map[string]any{
		"workspace_id": ws.ID,
		"name":         "Typed DB",
	}))
	var collResp struct {
		Collection struct {
			ID     string `json:"id"`
			PageID string `json:"page_id"`
		} `json:"collection"`
	}
	_ = json.Unmarshal(recColl.Body.Bytes(), &collResp)
	recProp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+collResp.Collection.ID+"/properties", cookies, csrf, nil, mustJSON(t, map[string]any{
		"name": "Score",
		"type": "number",
	}))
	if recProp.Code != http.StatusCreated {
		t.Fatalf("create number property: %d %s", recProp.Code, recProp.Body.String())
	}
	var propResp struct {
		Property struct {
			ID string `json:"id"`
		} `json:"property"`
	}
	_ = json.Unmarshal(recProp.Body.Bytes(), &propResp)
	recRow := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections/"+collResp.Collection.ID+"/rows", cookies, csrf, nil, mustJSON(t, map[string]any{
		"title": "Item 1",
	}))
	var rowResp struct {
		Row struct {
			PageID string `json:"page_id"`
		} `json:"row"`
	}
	_ = json.Unmarshal(recRow.Body.Bytes(), &rowResp)

	// Invalid number value ("not-a-number") via set_row_value -> 422!
	recBadCell := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+rowResp.Row.PageID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": 1,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":       ids.New(),
			"op":          "set_row_value",
			"row_page_id": rowResp.Row.PageID,
			"property_id": propResp.Property.ID,
			"value":       "not-a-number",
		}},
	}))
	if recBadCell.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid set_row_value expected 422, got %d %s", recBadCell.Code, recBadCell.Body.String())
	}
}

// TestS2Wave2ShareLinkHardening verifies SEC-05/09/22 and RUN-09:
// - cross-origin POST /s/{token} returns 403
// - share-link comment uses distinct "Share visitor" author (not link creator or logged-in user)
// - share link expiry/max_uses/password policy enforced (422)
// - /pub/{slug} sets Cache-Control: no-store
func TestS2Wave2ShareLinkHardening(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "s2w2-share@example.com", "Share Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "s2w2-share", "S2W2 Share WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
		Title:       "Hardened Share Doc",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Expiry > 90 days -> 422; short password -> 422; invalid max_uses -> 422.
	for _, payload := range []map[string]any{
		{"role": "view", "expires_in_hours": 3000},
		{"role": "view", "password": "short"},
		{"role": "view", "max_uses": 0},
	} {
		rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/share/links", ownerCookies, ownerCSRF, nil, mustJSON(t, payload))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid share link payload %+v expected 422, got %d %s", payload, rec.Code, rec.Body.String())
		}
	}

	// Create valid commentable share link.
	recLink := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/share/links", ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
		"role":             "comment",
		"expires_in_hours": 24,
	}))
	if recLink.Code != http.StatusCreated {
		t.Fatalf("create share link: %d %s", recLink.Code, recLink.Body.String())
	}
	var linkResp struct {
		Link struct {
			Token string `json:"token"`
		} `json:"link"`
	}
	_ = json.Unmarshal(recLink.Body.Bytes(), &linkResp)

	// GET /s/{token} renders link-scoped CSRF token.
	recGet := env.serve(httptest.NewRequest(http.MethodGet, base+"/s/"+linkResp.Link.Token, nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET share link: %d", recGet.Code)
	}
	reCSRF := regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)
	m := reCSRF.FindStringSubmatch(recGet.Body.String())
	if len(m) < 2 {
		t.Fatalf("missing link-scoped csrf_token on share page")
	}
	shareCSRF := m[1]

	// Cross-origin POST -> 403!
	form := url.Values{"body": {"CSRF attempt"}, "csrf_token": {shareCSRF}}
	reqCross := httptest.NewRequest(http.MethodPost, base+"/s/"+linkResp.Link.Token, strings.NewReader(form.Encode()))
	reqCross.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqCross.Header.Set("Origin", "https://evil.example.net")
	if rec := env.serve(reqCross); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /s/{token} expected 403, got %d", rec.Code)
	}

	// Missing CSRF -> 403!
	reqNoCSRF := httptest.NewRequest(http.MethodPost, base+"/s/"+linkResp.Link.Token, strings.NewReader(url.Values{"body": {"No CSRF"}}.Encode()))
	reqNoCSRF.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqNoCSRF.Header.Set("Origin", base)
	if rec := env.serve(reqNoCSRF); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /s/{token} without csrf_token expected 403, got %d", rec.Code)
	}

	// Valid same-origin POST (even while carrying ownerCookies!) attributes comment to "Share visitor", NOT owner!
	reqOK := httptest.NewRequest(http.MethodPost, base+"/s/"+linkResp.Link.Token, strings.NewReader(url.Values{"body": {"Visitor note"}, "csrf_token": {shareCSRF}}.Encode()))
	reqOK.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqOK.Header.Set("Origin", base)
	for _, c := range ownerCookies {
		reqOK.AddCookie(c)
	}
	recOK := env.serve(reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("valid share comment POST got %d %s", recOK.Code, recOK.Body.String())
	}
	threads, err := env.store.ListThreadsByPage(ctx, ws.ID, pg.ID, nil, "", 10)
	if err != nil || len(threads.Threads) == 0 || len(threads.Threads[0].Comments) == 0 {
		t.Fatalf("expected share comment stored: %+v err=%v", threads, err)
	}
	cm := threads.Threads[0].Comments[0]
	if cm.AuthorID == owner.ID || cm.AuthorName != "Share visitor" {
		t.Fatalf("share comment must be attributed to Share visitor, got author_id=%s name=%q", cm.AuthorID, cm.AuthorName)
	}

	// Published page must send Cache-Control: no-store so revocation is never masked by cache.
	recPub := doAuthedJSONWithHeaders(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share", ownerCookies, ownerCSRF, nil, []byte(`{"published":true}`))
	var pubResp struct {
		Publish struct {
			Slug string `json:"slug"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(recPub.Body.Bytes(), &pubResp)
	recPubGet := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+pubResp.Publish.Slug, nil))
	if recPubGet.Code != http.StatusOK || !strings.Contains(recPubGet.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("GET /pub/{slug} expected Cache-Control no-store, got %d cc=%q", recPubGet.Code, recPubGet.Header().Get("Cache-Control"))
	}
}

// TestS2Wave2WebSocketRevocationAndReplay verifies SEC-06, BE-15, and RUN-17:
// - subscribed.versions is populated via TopicVersion
// - duplicate identical sub frame is ignored cleanly without rate_limited error
// - removing workspace membership closes live WS immediately
// - logout closes live WS bound to that session immediately
func TestS2Wave2WebSocketRevocationAndReplay(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	tsrv := httptest.NewServer(env.server.Handler())
	defer tsrv.Close()
	base := tsrv.URL
	wsBase := "ws" + strings.TrimPrefix(base, "http")

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "s2w2-ws-owner@example.com", "WS Owner", "StrongPass!1234")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "s2w2-ws-mem@example.com", "WS Member", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "s2w2-ws", "S2W2 WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	memRow := addMemberToWS(t, env, ws.ID, member.ID, "member")
	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
		Title:       "Realtime Doc",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	dialUser := func(cookies []*http.Cookie, csrf string) *websocket.Conn {
		t.Helper()
		origin := "https://metis.example.com"
		req := httptest.NewRequest(http.MethodPost, origin+"/api/v1/ws-ticket", strings.NewReader(`{"workspace_id":"`+ws.ID+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.Header.Set("X-CSRF-Token", csrf)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := env.serve(req)
		if rec.Code != http.StatusOK {
			t.Fatalf("ws-ticket got %d %s", rec.Code, rec.Body.String())
		}
		var tr struct {
			Ticket string `json:"ticket"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &tr)
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(cctx, wsBase+"/api/v1/ws?ticket="+url.QueryEscape(tr.Ticket), &websocket.DialOptions{
			Subprotocols: []string{realtime.Subprotocol},
			HTTPHeader:   http.Header{"Origin": {origin}},
		})
		if err != nil {
			t.Fatalf("websocket.Dial: %v", err)
		}
		return conn
	}
	readFrame := func(conn *websocket.Conn) (realtime.Frame, error) {
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, data, err := conn.Read(rctx)
		if err != nil {
			return realtime.Frame{}, err
		}
		var f realtime.Frame
		if uerr := json.Unmarshal(data, &f); uerr != nil {
			return realtime.Frame{}, uerr
		}
		return f, nil
	}

	memConn := dialUser(memberCookies, memberCSRF)
	defer memConn.CloseNow()

	hello, err := readFrame(memConn)
	if err != nil || hello.Type != realtime.FrameHello {
		t.Fatalf("expected hello frame, got %+v err=%v", hello, err)
	}
	subFrame, _ := json.Marshal(map[string]any{
		"type":   "sub",
		"topics": []string{"page:" + pg.ID, "tree:" + ws.ID, "inbox:" + member.ID},
	})
	_ = memConn.Write(ctx, websocket.MessageText, subFrame)
	subbed, err := readFrame(memConn)
	if err != nil || subbed.Type != realtime.FrameSubscribed {
		t.Fatalf("expected subscribed frame, got %+v err=%v", subbed, err)
	}
	if subbed.Versions["page:"+pg.ID] != int64(pg.Version) || subbed.Versions["tree:"+ws.ID] <= 0 {
		t.Fatalf("expected populated subscribed.versions, got %+v", subbed.Versions)
	}

	// Duplicate identical sub frame must be ignored cleanly (NO rate_limited error frame!).
	_ = memConn.Write(ctx, websocket.MessageText, subFrame)
	env.server.Hub().PublishInv(ws.ID, "page:"+pg.ID, 2, []string{"blocks"}, "")
	nextF, err := readFrame(memConn)
	if err != nil || nextF.Type != realtime.FrameInv {
		t.Fatalf("expected inv frame (not rate_limited error) after duplicate sub, got %+v err=%v", nextF, err)
	}

	// Removing member from workspace must close their live WS immediately!
	recRem := doAuthedJSONWithHeaders(env, http.MethodPatch, "https://metis.example.com/api/v1/memberships/"+memRow.ID, ownerCookies, ownerCSRF, nil, []byte(`{"role":null}`))
	if recRem.Code != http.StatusNoContent {
		t.Fatalf("remove membership got %d %s", recRem.Code, recRem.Body.String())
	}
	if _, rerr := readFrame(memConn); rerr == nil {
		t.Fatalf("expected removed member's WS connection to be closed")
	}

	// Logout must close owner's live WS bound to that session immediately!
	ownerConn := dialUser(ownerCookies, ownerCSRF)
	defer ownerConn.CloseNow()
	_, _ = readFrame(ownerConn) // hello
	recLogout := doAuthedForm(env, http.MethodPost, "https://metis.example.com/logout", ownerCookies, url.Values{"csrf_token": {ownerCSRF}})
	if recLogout.Code != http.StatusSeeOther {
		t.Fatalf("logout got %d", recLogout.Code)
	}
	if _, rerr := readFrame(ownerConn); rerr == nil {
		t.Fatalf("expected logged-out user's WS connection to be closed")
	}
}

// TestS2Wave2NotificationCorrectness verifies BE-10/11/12/31:
// - thread reply creates a real type='reply' notification row and pushes inbox invalidation
// - block-text mention pushes inbox:<uid> invalidation
// - access request notifies teamspace admin, pushes inbox invalidation, and lets teamspace admin approve
// - mark-all-read with filter="mentions" marks only mentions read, leaving other unread notifications intact
func TestS2Wave2NotificationCorrectness(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "s2w2-notif-owner@example.com", "Notif Owner", "StrongPass!1234")
	tsAdmin, tsAdminCookies, tsAdminCSRF := loginTestUser(t, env, "s2w2-notif-tsadmin@example.com", "TS Admin", "StrongPass!1234")
	requester, reqCookies, reqCSRF := loginTestUser(t, env, "s2w2-notif-req@example.com", "Requester", "StrongPass!1234")

	ws, err := env.store.CreateWorkspace(ctx, "s2w2-notif", "S2W2 Notif WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	addMemberToWS(t, env, ws.ID, tsAdmin.ID, "member")
	addMemberToWS(t, env, ws.ID, requester.ID, "member")

	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "eng-notif", "Engineering", "accent", "", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertTeamspaceMembership(ctx, ws.ID, ts.ID, tsAdmin.ID, "admin", &owner.ID, env.now); err != nil {
		t.Fatal(err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &ts.ID,
		Title:       "Teamspace Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	var inboxTopics []string
	unsub := env.server.Hub().RegisterLocalSink(ws.ID, owner.ID, func(_ string, payload any) {
		if f, ok := payload.(realtime.Frame); ok && f.Type == realtime.FrameInv && strings.HasPrefix(f.Topic, "inbox:") {
			inboxTopics = append(inboxTopics, f.Topic)
		}
	})
	defer unsub()
	var tsAdminInbox []string
	unsubTS := env.server.Hub().RegisterLocalSink(ws.ID, tsAdmin.ID, func(_ string, payload any) {
		if f, ok := payload.(realtime.Frame); ok && f.Type == realtime.FrameInv && f.Topic == "inbox:"+tsAdmin.ID {
			tsAdminInbox = append(tsAdminInbox, f.Topic)
		}
	})
	defer unsubTS()

	// 1. Thread reply creates real 'reply' notification row for thread creator (owner).
	recTh := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/threads", ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
		"text": "Owner starts thread",
	}))
	if recTh.Code != http.StatusCreated {
		t.Fatalf("create thread: %d %s", recTh.Code, recTh.Body.String())
	}
	var thResp struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	_ = json.Unmarshal(recTh.Body.Bytes(), &thResp)

	recReply := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/threads/"+thResp.Thread.ID+"/comments", tsAdminCookies, tsAdminCSRF, nil, mustJSON(t, map[string]any{
		"text": "TS Admin replies!",
	}))
	if recReply.Code != http.StatusCreated {
		t.Fatalf("reply comment: %d %s", recReply.Code, recReply.Body.String())
	}
	ownerNotifs, err := env.store.ListNotifications(ctx, ws.ID, owner.ID, "all", nil, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	hasReply := false
	for _, n := range ownerNotifs.Items {
		if n.Type == "reply" {
			hasReply = true
		}
	}
	if !hasReply {
		t.Fatalf("expected type='reply' notification row for thread creator, got %+v", ownerNotifs.Items)
	}

	// 2. Block-text mention pushes inbox:<owner.ID> invalidation AND creates unread mention notification.
	recMention := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", tsAdminCookies, tsAdminCSRF, map[string]string{"Idempotency-Key": ids.New()}, mustJSON(t, map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": ids.New(),
			"type":            "paragraph",
			"props": map[string]any{"text": []map[string]any{
				{"t": "text", "v": "Hey "},
				{"t": "mention", "v": "@Notif Owner", "id": owner.ID},
			}},
		}},
	}))
	if recMention.Code != http.StatusOK {
		t.Fatalf("insert mention block: %d %s", recMention.Code, recMention.Body.String())
	}
	mentionPushSeen := false
	for _, topic := range inboxTopics {
		if topic == "inbox:"+owner.ID {
			mentionPushSeen = true
		}
	}
	if !mentionPushSeen {
		t.Fatalf("expected inbox:%s invalidation push for block mention, got %v", owner.ID, inboxTopics)
	}

	// 3. Mark-all-read with filter="mentions" marks ONLY the mention read, keeping the reply unread!
	recReadMentions := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/notifications/read-all?workspace_id="+ws.ID, ownerCookies, ownerCSRF, nil, []byte(`{"filter":"mentions"}`))
	if recReadMentions.Code != http.StatusOK {
		t.Fatalf("read-all mentions got %d %s", recReadMentions.Code, recReadMentions.Body.String())
	}
	var readResp struct {
		Unread int `json:"unread"`
	}
	_ = json.Unmarshal(recReadMentions.Body.Bytes(), &readResp)
	if readResp.Unread != 1 {
		t.Fatalf("expected 1 remaining unread (reply) after marking mentions read, got %d body=%s", readResp.Unread, recReadMentions.Body.String())
	}

	// 4. Access request on restricted teamspace page notifies teamspace admin, pushes inbox:<tsAdmin>, and lets teamspace admin approve!
	restrTrue := true
	if _, err := env.store.UpdatePageShareSettings(ctx, ws.ID, pg.ID, nil, false, &restrTrue, nil, env.now); err != nil {
		t.Fatal(err)
	}
	recAR := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/access-requests", reqCookies, reqCSRF, nil, []byte(`{"desired_role":"edit"}`))
	if recAR.Code != http.StatusCreated {
		t.Fatalf("access request create: %d %s", recAR.Code, recAR.Body.String())
	}
	var arResp struct {
		AccessRequest struct {
			ID string `json:"id"`
		} `json:"access_request"`
	}
	_ = json.Unmarshal(recAR.Body.Bytes(), &arResp)

	tsAdminNotifs, err := env.store.ListNotifications(ctx, ws.ID, tsAdmin.ID, "all", nil, "", 20)
	if err != nil || len(tsAdminNotifs.Items) == 0 {
		t.Fatalf("expected teamspace admin to receive access_request notification, got %+v err=%v", tsAdminNotifs.Items, err)
	}
	if len(tsAdminInbox) == 0 {
		t.Fatalf("expected inbox invalidation pushed to teamspace admin on access request")
	}

	recDecide := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/access-requests/"+arResp.AccessRequest.ID+"/decide", tsAdminCookies, tsAdminCSRF, nil, []byte(`{"decision":"approve"}`))
	if recDecide.Code != http.StatusOK {
		t.Fatalf("teamspace admin decide access request expected 200, got %d %s", recDecide.Code, recDecide.Body.String())
	}
}
