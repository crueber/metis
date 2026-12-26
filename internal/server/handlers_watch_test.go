package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
)

func TestWatchAPIACLCSRFAndCRUD(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "watch-owner@acme.test", "Owner Watch", "StrongPass!12345")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "watch-member@acme.test", "Member Watch", "StrongPass!12345")
	_, outsiderCookies, outsiderCSRF := loginTestUser(t, env, "watch-outsider@acme.test", "Outsider Watch", "StrongPass!12345")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "watch-ws", "Watch WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-12-03T12:00:00.000Z', '2026-12-03T12:00:00.000Z');`,
		ids.New(), ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}

	ownerMem, err := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Private page owned by owner; member has no view access initially.
	privatePg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   ws.ID,
		OwnerMemberID: &ownerMem.ID,
		Title:         "Private Watch Page",
		CreatedBy:     owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	sharedPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Shared Watch Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unauthenticated -> 401.
	reqUnauth := httptest.NewRequest(http.MethodGet, base+"/api/v1/pages/"+sharedPg.ID+"/watch", nil)
	reqUnauth.Header.Set("Accept", "application/json")
	if rec := env.serve(reqUnauth); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET watch: got %d, want 401", rec.Code)
	}

	// 2. Outsider -> 404.
	if rec := doAuthedJSON(env, http.MethodPut, base+"/api/v1/pages/"+sharedPg.ID+"/watch", outsiderCookies, outsiderCSRF, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("outsider PUT watch: got %d, want 404", rec.Code)
	}

	// 3. Unauthorized workspace member on private page -> 404 (B6 non-existence boundary).
	if rec := doAuthedJSON(env, http.MethodGet, base+"/api/v1/pages/"+privatePg.ID+"/watch", memberCookies, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("member GET private watch: got %d, want 404", rec.Code)
	}
	if rec := doAuthedJSON(env, http.MethodPut, base+"/api/v1/pages/"+privatePg.ID+"/watch", memberCookies, memberCSRF, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("member PUT private watch: got %d, want 404", rec.Code)
	}

	// 4. Missing/bad CSRF on PUT and DELETE -> 403.
	if rec := doAuthedJSON(env, http.MethodPut, base+"/api/v1/pages/"+sharedPg.ID+"/watch", memberCookies, "bad-csrf", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF PUT watch: got %d, want 403", rec.Code)
	}
	if rec := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/pages/"+sharedPg.ID+"/watch", memberCookies, "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF DELETE watch: got %d, want 403", rec.Code)
	}

	// 5. Authorized GET -> PUT -> GET -> DELETE -> GET lifecycle.
	type watchResp struct {
		Watching    bool   `json:"watching"`
		PageID      string `json:"page_id"`
		WorkspaceID string `json:"workspace_id"`
	}
	checkWatch := func(method string, cookies []*http.Cookie, csrf string, wantWatching bool) {
		t.Helper()
		rec := doAuthedJSON(env, method, base+"/api/v1/pages/"+sharedPg.ID+"/watch", cookies, csrf, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s watch: got %d body=%s", method, rec.Code, rec.Body.String())
		}
		var out watchResp
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode watch response: %v", err)
		}
		if out.Watching != wantWatching || out.PageID != sharedPg.ID || out.WorkspaceID != ws.ID {
			t.Fatalf("%s watch unexpected payload: %+v (want watching=%v)", method, out, wantWatching)
		}
	}

	checkWatch(http.MethodGet, memberCookies, "", false)
	checkWatch(http.MethodPut, memberCookies, memberCSRF, true)
	checkWatch(http.MethodGet, memberCookies, "", true)
	checkWatch(http.MethodDelete, memberCookies, memberCSRF, false)
	checkWatch(http.MethodGet, memberCookies, "", false)

	// 6. Soft-deleted page returns 410 Gone.
	if rec := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/pages/"+sharedPg.ID, ownerCookies, ownerCSRF, nil); rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("soft-delete page: got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doAuthedJSON(env, http.MethodPut, base+"/api/v1/pages/"+sharedPg.ID+"/watch", memberCookies, memberCSRF, nil); rec.Code != http.StatusGone {
		t.Fatalf("PUT watch on deleted page: got %d, want 410", rec.Code)
	}
}

func TestWatchNotifyOnBlockOpsDebouncedAndExcludesActor(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	actor, actorCookies, actorCSRF := loginTestUser(t, env, "watch-actor@acme.test", "Alice Actor", "StrongPass!12345")
	watcher, watcherCookies, watcherCSRF := loginTestUser(t, env, "watch-watcher@acme.test", "Bob Watcher", "StrongPass!12345")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "watch-notify-ws", "Watch Notify WS", actor.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', '2026-12-03T12:00:00.000Z', '2026-12-03T12:00:00.000Z');`,
		ids.New(), ws.ID, watcher.ID); err != nil {
		t.Fatal(err)
	}

	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Design Review",
		CreatedBy:   actor.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Both actor and watcher watch the page; actor must NEVER receive self-notifications.
	if rec := doAuthedJSON(env, http.MethodPut, base+"/api/v1/pages/"+pg.ID+"/watch", actorCookies, actorCSRF, nil); rec.Code != http.StatusOK {
		t.Fatalf("actor watch: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAuthedJSON(env, http.MethodPut, base+"/api/v1/pages/"+pg.ID+"/watch", watcherCookies, watcherCSRF, nil); rec.Code != http.StatusOK {
		t.Fatalf("watcher watch: %d %s", rec.Code, rec.Body.String())
	}

	// Track actor's inbox via local sink to assert actor is excluded.
	var actorMu sync.Mutex
	var actorWatchFrames []realtime.Frame
	unsubActorSink := env.server.Hub().RegisterLocalSink(ws.ID, actor.ID, func(_ string, payload any) {
		if f, ok := payload.(realtime.Frame); ok && f.Kind == realtime.FramePageEdited {
			actorMu.Lock()
			actorWatchFrames = append(actorWatchFrames, f)
			actorMu.Unlock()
		}
	})
	defer unsubActorSink()

	// Connect watcher over WebSocket subscribed to inbox:<watcher.ID>.
	ts := httptest.NewServer(env.server.Handler())
	defer ts.Close()
	wsURL := "ws" + ts.URL[len("http"):] + "/api/v1/ws"

	recTicket := doAuthedJSON(env, http.MethodPost, base+"/api/v1/ws-ticket", watcherCookies, watcherCSRF, map[string]any{
		"workspace_id": ws.ID,
	})
	if recTicket.Code != http.StatusOK {
		t.Fatalf("ws-ticket: %d %s", recTicket.Code, recTicket.Body.String())
	}
	var ticketResp struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(recTicket.Body.Bytes(), &ticketResp)

	wsCtx, wsCancel := context.WithTimeout(ctx, 5*time.Second)
	defer wsCancel()
	conn, _, err := websocket.Dial(wsCtx, wsURL+"?ticket="+ticketResp.Ticket, &websocket.DialOptions{
		HTTPHeader:   http.Header{"Origin": []string{base}},
		Subprotocols: []string{realtime.Subprotocol},
	})
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	readWSFrame := func() realtime.Frame {
		t.Helper()
		_, raw, rerr := conn.Read(wsCtx)
		if rerr != nil {
			t.Fatalf("ws Read: %v", rerr)
		}
		var f realtime.Frame
		if uerr := json.Unmarshal(raw, &f); uerr != nil {
			t.Fatalf("unmarshal ws frame: %v", uerr)
		}
		return f
	}

	_ = readWSFrame() // hello
	subRaw, _ := json.Marshal(map[string]any{
		"type":   realtime.FrameSub,
		"topics": []string{"inbox:" + watcher.ID},
	})
	if err := conn.Write(wsCtx, websocket.MessageText, subRaw); err != nil {
		t.Fatal(err)
	}
	subAck := readWSFrame()
	if subAck.Type != realtime.FrameSubscribed || len(subAck.Denied) != 0 {
		t.Fatalf("unexpected subAck: %+v", subAck)
	}

	// First block edit op by actor -> watcher receives page_edited frame on inbox:<watcher.ID>.
	opBody1, _ := json.Marshal(map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"ops": []map[string]any{
			{
				"op_id":    ids.New(),
				"kind":     "insert_block",
				"block_id": ids.New(),
				"type":     block.TypeParagraph,
				"props": map[string]any{
					"text": []map[string]any{{"t": "text", "v": "First edit"}},
				},
			},
		},
	})
	recOp1 := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", actorCookies, actorCSRF, json.RawMessage(opBody1))
	if recOp1.Code != http.StatusOK {
		t.Fatalf("op1: %d %s", recOp1.Code, recOp1.Body.String())
	}

	wf := readWSFrame()
	if wf.Kind != realtime.FramePageEdited ||
		wf.Topic != "inbox:"+watcher.ID ||
		wf.PageID != pg.ID ||
		wf.WorkspaceID != ws.ID ||
		wf.Rev != 2 ||
		wf.UpdatedBy != "Alice Actor" ||
		!slices.Equal(wf.Changed, []string{"watch", "Design Review"}) {
		t.Fatalf("unexpected page_edited frame: %+v", wf)
	}

	// Second rapid block edit op within 30s -> debounced (no second page_edited frame!).
	opBody2, _ := json.Marshal(map[string]any{
		"base_version": 2,
		"atomic":       true,
		"ops": []map[string]any{
			{
				"op_id":    ids.New(),
				"kind":     "insert_block",
				"block_id": ids.New(),
				"type":     block.TypeParagraph,
				"props": map[string]any{
					"text": []map[string]any{{"t": "text", "v": "Second rapid edit"}},
				},
			},
		},
	})
	recOp2 := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", actorCookies, actorCSRF, json.RawMessage(opBody2))
	if recOp2.Code != http.StatusOK {
		t.Fatalf("op2: %d %s", recOp2.Code, recOp2.Body.String())
	}

	// Trigger a distinct inbox inv so any non-debounced page_edited would arrive before this sentinel.
	env.server.Hub().PublishInv(ws.ID, "inbox:"+watcher.ID, 999, []string{"inbox"}, "")
	sentinel := readWSFrame()
	if sentinel.Type != realtime.FrameInv || sentinel.Topic != "inbox:"+watcher.ID || sentinel.Version != 999 {
		t.Fatalf("expected sentinel inv without duplicate page_edited (debounce failed), got %+v", sentinel)
	}

	actorMu.Lock()
	actorGot := len(actorWatchFrames)
	actorMu.Unlock()
	if actorGot != 0 {
		t.Fatalf("expected actor NOT to be notified for own edit, got %d frames", actorGot)
	}
}
