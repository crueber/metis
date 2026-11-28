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

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
)

// RUN-01: 3rd and 4th accounts on a fresh instance must not collide on personal-<uuidv7-prefix> slug.
func TestS1OnboardingFourUsersUniquePersonalSlugs(t *testing.T) {
	env := newTestEnv(t, false, false)
	seenSlugs := make(map[string]bool)

	for i := 1; i <= 4; i++ {
		email := fmt.Sprintf("user%d@example.com", i)
		_, cookies, _ := loginTestUser(t, env, email, fmt.Sprintf("User %d", i), "StrongPass!1234")

		rec := doAuthedForm(env, http.MethodGet, "https://metis.example.com/", cookies, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("user %d GET / expected 303 redirect, got %d body=%s", i, rec.Code, rec.Body.String())
		}
		loc := rec.Header().Get("Location")
		if !strings.HasPrefix(loc, "/w/") || !strings.HasSuffix(loc, "/home") {
			t.Fatalf("user %d unexpected redirect location: %q", i, loc)
		}
		slug := strings.TrimSuffix(strings.TrimPrefix(loc, "/w/"), "/home")
		if seenSlugs[slug] {
			t.Fatalf("user %d got duplicate workspace slug %q", i, slug)
		}
		seenSlugs[slug] = true

		recHome := doAuthedForm(env, http.MethodGet, "https://metis.example.com"+loc, cookies, nil)
		if recHome.Code != http.StatusOK {
			t.Fatalf("user %d GET %s expected 200, got %d", i, loc, recHome.Code)
		}
	}
}

// BE-01 / RUN-03: /snapshot must emit lowercase snake_case wire JSON with props as a JSON object,
// plus has_more and total for windowed pagination.
func TestS1SnapshotWireContractJSON(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	owner, cookies, csrf := loginTestUser(t, env, "snap-owner@example.com", "Snap Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "snap-ws", "Snap WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	tss, err := env.store.ListTeamspaces(ctx, ws.ID, false)
	if err != nil || len(tss) == 0 {
		t.Fatalf("ListTeamspaces: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
		Title:       "Wire Contract Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	b1, b2 := ids.New(), ids.New()
	batchBody, _ := json.Marshal(map[string]any{
		"base_version": pg.Version,
		"atomic":       true,
		"ops": []map[string]any{
			{"op_id": ids.New(), "op": "insert", "client_block_id": b1, "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Hello wire"}}}},
			{"op_id": ids.New(), "op": "insert", "client_block_id": b2, "after_id": b1, "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "Second block"}}}},
		},
	})
	recOps := doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, batchBody)
	if recOps.Code != http.StatusOK {
		t.Fatalf("POST ops got %d: %s", recOps.Code, recOps.Body.String())
	}

	recSnap := doAuthedForm(env, http.MethodGet, "https://metis.example.com/api/v1/pages/"+pg.ID+"/snapshot", cookies, nil)
	if recSnap.Code != http.StatusOK {
		t.Fatalf("GET snapshot got %d: %s", recSnap.Code, recSnap.Body.String())
	}

	var raw map[string]any
	if err := json.Unmarshal(recSnap.Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal raw snapshot: %v", err)
	}
	pageObj, ok := raw["page"].(map[string]any)
	if !ok {
		t.Fatalf("expected page object, got %#v", raw["page"])
	}
	if _, bad := pageObj["ID"]; bad {
		t.Fatalf("snapshot page leaked PascalCase ID: %s", recSnap.Body.String())
	}
	if pageObj["id"] != pg.ID || pageObj["title"] != "Wire Contract Page" {
		t.Fatalf("unexpected page wire fields: %#v", pageObj)
	}
	if int(raw["total"].(float64)) != 2 || raw["has_more"].(bool) {
		t.Fatalf("expected total=2 has_more=false, got total=%v has_more=%v", raw["total"], raw["has_more"])
	}
	blocksSlice, ok := raw["blocks"].([]any)
	if !ok || len(blocksSlice) != 2 {
		t.Fatalf("expected 2 blocks, got %#v", raw["blocks"])
	}
	blk0 := blocksSlice[0].(map[string]any)
	if _, bad := blk0["ID"]; bad {
		t.Fatalf("snapshot block leaked PascalCase ID: %s", recSnap.Body.String())
	}
	if blk0["id"] != b1 || blk0["type"] != "paragraph" {
		t.Fatalf("unexpected block[0]: %#v", blk0)
	}
	propsObj, ok := blk0["props"].(map[string]any)
	if !ok {
		t.Fatalf("expected block.props to be JSON object, got %T (%#v)", blk0["props"], blk0["props"])
	}
	textSpans, ok := propsObj["text"].([]any)
	if !ok || len(textSpans) != 1 || textSpans[0].(map[string]any)["v"] != "Hello wire" {
		t.Fatalf("unexpected block.props.text: %#v", propsObj["text"])
	}

	// Windowed request with limit=1&offset=0 must report has_more=true, total=2.
	recWin := doAuthedForm(env, http.MethodGet, "https://metis.example.com/api/v1/pages/"+pg.ID+"/snapshot?limit=1&offset=0", cookies, nil)
	if recWin.Code != http.StatusOK {
		t.Fatalf("GET windowed snapshot got %d: %s", recWin.Code, recWin.Body.String())
	}
	var winRaw map[string]any
	if err := json.Unmarshal(recWin.Body.Bytes(), &winRaw); err != nil {
		t.Fatal(err)
	}
	if !winRaw["has_more"].(bool) || int(winRaw["total"].(float64)) != 2 {
		t.Fatalf("expected windowed has_more=true total=2, got has_more=%v total=%v", winRaw["has_more"], winRaw["total"])
	}
}

// BE-02: Presence frames are produced on subscribe & inbound presence, cleared on disconnect, and expired by sweeper.
func TestS1PresenceFramesLiveAndDisconnect(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "pres-alice@example.com", "Alice", "StrongPass!1234")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "pres-bob@example.com", "Bob", "StrongPass!1234")

	ws, err := env.store.CreateWorkspace(ctx, "pres-ws", "Presence WS", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	tsStr := env.now.UTC().Format(time.RFC3339)
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, NULL, ?, 'member', ?, ?);`,
		ids.New(), ws.ID, bob.ID, tsStr, tsStr,
	); err != nil {
		t.Fatal(err)
	}
	tss, err := env.store.ListTeamspaces(ctx, ws.ID, false)
	if err != nil || len(tss) == 0 {
		t.Fatalf("ListTeamspaces: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tss[0].ID,
		Title:       "Presence Page",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(env.server.Handler())
	defer ts.Close()
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http")

	mintTicket := func(cookies []*http.Cookie, csrf string) string {
		body, _ := json.Marshal(map[string]string{"workspace_id": ws.ID})
		rec := doAuthedJSONWithHeaders(env, http.MethodPost, "https://metis.example.com/api/v1/ws-ticket", cookies, csrf, nil, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("ws-ticket got %d: %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Ticket string `json:"ticket"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Ticket
	}

	dialWS := func(ticket string) *websocket.Conn {
		c, _, err := websocket.Dial(ctx, wsBase+"/api/v1/ws?ticket="+ticket, &websocket.DialOptions{
			Subprotocols: []string{realtime.Subprotocol},
			HTTPHeader:   http.Header{"Origin": []string{"https://metis.example.com"}},
		})
		if err != nil {
			t.Fatalf("websocket dial: %v", err)
		}
		return c
	}

	readUntilPresence := func(c *websocket.Conn, wantCount int) realtime.Frame {
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		for {
			_, raw, err := c.Read(rctx)
			if err != nil {
				t.Fatalf("waiting for presence count=%d: %v", wantCount, err)
			}
			var f realtime.Frame
			if err := json.Unmarshal(raw, &f); err != nil {
				continue
			}
			if f.Type == realtime.FramePresence && f.Topic == "page:"+pg.ID && len(f.Users) == wantCount {
				return f
			}
		}
	}

	connA := dialWS(mintTicket(aliceCookies, aliceCSRF))
	defer connA.CloseNow()
	subMsg, _ := json.Marshal(map[string]any{"type": "sub", "topics": []string{"page:" + pg.ID}})
	presMsg, _ := json.Marshal(map[string]any{"type": "presence", "topic": "page:" + pg.ID})
	if err := connA.Write(ctx, websocket.MessageText, subMsg); err != nil {
		t.Fatal(err)
	}
	if err := connA.Write(ctx, websocket.MessageText, presMsg); err != nil {
		t.Fatal(err)
	}
	f1 := readUntilPresence(connA, 1)
	if f1.Users[0].ID != alice.ID {
		t.Fatalf("expected Alice in presence, got %+v", f1.Users)
	}

	connB := dialWS(mintTicket(bobCookies, bobCSRF))
	if err := connB.Write(ctx, websocket.MessageText, subMsg); err != nil {
		t.Fatal(err)
	}
	if err := connB.Write(ctx, websocket.MessageText, presMsg); err != nil {
		t.Fatal(err)
	}
	f2 := readUntilPresence(connA, 2)
	if len(f2.Users) != 2 {
		t.Fatalf("expected 2 users in presence, got %+v", f2.Users)
	}

	// Explicit presence heartbeat with block_id
	hbMsg, _ := json.Marshal(map[string]any{"type": "presence", "topic": "page:" + pg.ID, "block_id": "blk-42"})
	if err := connB.Write(ctx, websocket.MessageText, hbMsg); err != nil {
		t.Fatal(err)
	}
	f3 := readUntilPresence(connA, 2)
	foundBlock := false
	for _, u := range f3.Users {
		if u.ID == bob.ID && u.BlockID == "blk-42" {
			foundBlock = true
		}
	}
	if !foundBlock {
		t.Fatalf("expected Bob block_id=blk-42 in presence frame, got %+v", f3.Users)
	}

	// Disconnect Bob -> Alice immediately receives presence with only 1 user.
	_ = connB.Close(websocket.StatusNormalClosure, "bye")
	f4 := readUntilPresence(connA, 1)
	if f4.Users[0].ID != alice.ID {
		t.Fatalf("expected only Alice after Bob disconnect, got %+v", f4.Users)
	}

	// Advance clock past PresenceTTL and run sweeper -> presence drops to 0.
	env.now = env.now.Add(realtime.PresenceTTL + time.Second)
	if removed := env.server.Hub().SweepExpiredPresence(); removed == 0 {
		t.Fatalf("expected SweepExpiredPresence to remove expired entry")
	}
	f5 := readUntilPresence(connA, 0)
	if len(f5.Users) != 0 {
		t.Fatalf("expected 0 users after TTL sweep, got %+v", f5.Users)
	}
}
