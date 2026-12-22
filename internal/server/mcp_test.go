package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectMCPHTTPClient(t *testing.T, ctx context.Context, endpoint, bearerTok string) *mcp.ClientSession {
	t.Helper()
	httpClient := &http.Client{
		Transport: bearerRoundTripper{token: bearerTok},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "metis-test-agent", Version: "1.0"}, nil)
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("mcp connect %s: %v", endpoint, err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func decodeStructured[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res == nil {
		t.Fatal("nil CallToolResult")
	}
	if res.IsError {
		cb, _ := json.Marshal(res.Content)
		t.Fatalf("unexpected tool error: content=%s", string(cb))
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal structured content: %v (%s)", err, string(b))
	}
	return out
}

func TestMCPAuthAndFullToolsetWithACLAndFederation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Start Primary Server A
	env := newTestEnv(t, true, false)
	env.server.deps.Config.FederationAllowPrivateNetwork = true
	srv := httptest.NewServer(env.server.Handler())
	t.Cleanup(srv.Close)
	env.server.deps.Config.BaseURL = srv.URL

	// 1. Unauthenticated request -> 401 + RFC 9728 WWW-Authenticate
	reqUnauth, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	reqUnauth.Header.Set("Content-Type", "application/json")
	respUnauth, err := http.DefaultClient.Do(reqUnauth)
	if err != nil {
		t.Fatal(err)
	}
	respUnauth.Body.Close()
	if respUnauth.StatusCode != http.StatusUnauthorized || !strings.Contains(respUnauth.Header.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource") {
		t.Fatalf("expected 401 + WWW-Authenticate on /mcp, got %d hdr=%q", respUnauth.StatusCode, respUnauth.Header.Get("WWW-Authenticate"))
	}

	// Provision Owner, Manager, User, Guest users + OAuth Bearer tokens
	idp := newMockPassageDynamic(t)
	idp.configureEnv(t, env, srv.URL)

	mkBearer := func(sub, email, name string, groups []string) (*http.Cookie, string, string, store.User) {
		idp.sub, idp.email, idp.name, idp.groups = sub, email, name, groups
		rec := oidcRoundTrip(t, env, idp, srv.URL, "/")
		cookies, csrf := sessionCookiesWithCSRF(t, env, rec)
		toks := issueOAuthTokensForUser(t, env, srv.URL, cookies[0], "http://127.0.0.1:41000/cb")
		u, uerr := env.store.GetUserByEmail(ctx, email)
		if uerr != nil {
			t.Fatal(uerr)
		}
		return cookies[0], csrf, toks.AccessToken, u
	}

	ownCookie, ownCSRF, ownBearer, ownUser := mkBearer("sub-mcp-own", "mcp-own@example.org", "MCP Owner", []string{"metis_user"})
	mgrCookie, _, mgrBearer, mgrUser := mkBearer("sub-mcp-mgr", "mcp-mgr@example.org", "MCP Manager", []string{"metis_user"})
	_, _, usrBearer, usrUser := mkBearer("sub-mcp-usr", "mcp-usr@example.org", "MCP User", []string{"metis_user"})
	_, _, gstBearer, gstUser := mkBearer("sub-mcp-gst", "mcp-gst@example.org", "MCP Guest", []string{"metis_guest"})
	_ = ownUser

	ownCookies := []*http.Cookie{ownCookie, {Name: auth.DevCSRFCookieName, Value: ownCSRF}}
	ownCookies[1].Value = ownCSRF
	// Create CSRF cookie bound to own session
	ownSess, _, _ := env.auth.ValidateSession(ctx, ownCookie.Value)
	ownCSRFTok, _ := auth.GenerateCSRFToken(env.server.secretKey, ownSess.ID)
	ownCookies = []*http.Cookie{
		ownCookie,
		{Name: auth.CSRFCookieName, Value: ownCSRFTok},
		{Name: auth.DevCSRFCookieName, Value: ownCSRFTok},
	}

	// Owner creates a shared workspace and assigns Manager, User, Guest
	createWS := httptest.NewRequest(http.MethodPost, srv.URL+"/api/v1/workspaces", strings.NewReader(`{"name":"MCP Shared Space","kind":"shared"}`))
	addCookies(createWS, ownCookies)
	createWS.Header.Set("Content-Type", "application/json")
	createWS.Header.Set("X-CSRF-Token", ownCSRFTok)
	recWS := env.serve(createWS)
	if recWS.Code != http.StatusCreated {
		t.Fatalf("create shared workspace failed: %d (%s)", recWS.Code, recWS.Body.String())
	}
	var wsResp struct {
		Workspace struct {
			ID string `json:"id"`
		} `json:"workspace"`
	}
	_ = json.Unmarshal(recWS.Body.Bytes(), &wsResp)
	wsID := wsResp.Workspace.ID

	for _, grant := range []struct {
		uid  string
		role string
	}{
		{mgrUser.ID, "manager"},
		{usrUser.ID, "user"},
		{gstUser.ID, "guest"},
	} {
		b, _ := json.Marshal(map[string]string{"user_id": grant.uid, "role": grant.role})
		reqGrant := httptest.NewRequest(http.MethodPost, srv.URL+"/api/v1/workspaces/"+wsID+"/members", strings.NewReader(string(b)))
		addCookies(reqGrant, ownCookies)
		reqGrant.Header.Set("Content-Type", "application/json")
		reqGrant.Header.Set("X-CSRF-Token", ownCSRFTok)
		if rec := env.serve(reqGrant); rec.Code != http.StatusOK {
			t.Fatalf("grant %s failed: %d (%s)", grant.role, rec.Code, rec.Body.String())
		}
	}

	// Also create a database collection inside shared workspace for DB tool tests
	coll, _, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: wsID,
		Name:        "Roadmap Tasks",
		CreatedBy:   ownUser.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}

	// 2. Owner MCP client exercises all 18 content tools
	ownMCP := connectMCPHTTPClient(t, ctx, srv.URL+"/mcp", ownBearer)

	// Confirm zero workspace-management or member-management tools are registered
	toolsList, err := ownMCP.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range toolsList.Tools {
		if strings.Contains(tl.Name, "member") || (strings.Contains(tl.Name, "workspace") && tl.Name != "metis_list_workspaces") {
			t.Fatalf("unexpected management tool exposed via MCP: %s", tl.Name)
		}
	}

	// Create page via MCP
	resCreatePg, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_create_page",
		Arguments: map[string]any{"workspace_id": wsID, "title": "MCP Architecture"},
	})
	if err != nil {
		t.Fatal(err)
	}
	pgOut := decodeStructured[struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}](t, resCreatePg)
	if pgOut.ID == "" || pgOut.Title != "MCP Architecture" {
		t.Fatalf("unexpected create_page output: %+v", pgOut)
	}

	// Update + Get + List pages
	if _, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_update_page",
		Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "title": "MCP Architecture v2", "icon": "📐"},
	}); err != nil {
		t.Fatal(err)
	}
	resGetPg, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_get_page",
		Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID},
	})
	if err != nil || resGetPg.IsError {
		t.Fatalf("get_page failed: %v", err)
	}
	resListPg, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_list_pages",
		Arguments: map[string]any{"workspace_id": wsID},
	})
	if err != nil || resListPg.IsError {
		t.Fatalf("list_pages failed: %v", err)
	}

	// Upload attachment
	resUp, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name: "metis_upload_attachment",
		Arguments: map[string]any{
			"workspace_id":   wsID,
			"page_id":        pgOut.ID,
			"filename":       "diagram-spec.txt",
			"mime_type":      "text/plain",
			"content_base64": base64.StdEncoding.EncodeToString([]byte("mermaid source spec")),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	upOut := decodeStructured[struct {
		FileID string `json:"file_id"`
		URL    string `json:"url"`
	}](t, resUp)
	if upOut.FileID == "" {
		t.Fatalf("missing file_id from attachment upload")
	}

	// Create paragraph, diagram, whiteboard, and file blocks
	createBlk := func(typ string, props map[string]any) string {
		res, cerr := ownMCP.CallTool(ctx, &mcp.CallToolParams{
			Name:      "metis_create_block",
			Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "type": typ, "props": props},
		})
		if cerr != nil {
			t.Fatal(cerr)
		}
		out := decodeStructured[struct {
			Block struct {
				ID string `json:"id"`
			} `json:"block"`
		}](t, res)
		return out.Block.ID
	}
	paraID := createBlk("paragraph", map[string]any{"text": []map[string]any{{"t": "text", "v": "Agent architecture overview"}}})
	diaID := createBlk("diagram", map[string]any{"source": "flowchart LR\nA-->B", "_search_text": "flowchart diagram"})
	wbID := createBlk("whiteboard", map[string]any{"scene": map[string]any{"strokes": []any{}}, "_search_text": "whiteboard sketch"})
	_ = createBlk("file", map[string]any{"file_id": upOut.FileID, "name": "diagram-spec.txt"})

	// Update block, List blocks, Search
	resUpdBlk, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_update_block",
		Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "block_id": diaID, "props": map[string]any{"source": "flowchart LR\nA-->C"}},
	})
	if err != nil || resUpdBlk.IsError {
		t.Fatalf("update_block failed: %v err=%v", resUpdBlk, err)
	}
	resListBlks, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_list_blocks",
		Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID},
	})
	if err != nil || resListBlks.IsError {
		t.Fatalf("list_blocks failed: %v", err)
	}
	resSearch, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_search",
		Arguments: map[string]any{"workspace_id": wsID, "query": "Architecture"},
	})
	if err != nil || resSearch.IsError {
		t.Fatalf("search failed: %v", err)
	}

	// Comments + Databases
	resAddCmt, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_add_comment",
		Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "block_id": paraID, "body": "Looks solid"},
	})
	if err != nil || resAddCmt.IsError {
		t.Fatalf("add_comment failed: %v", err)
	}
	resListCmts, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_list_comments",
		Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID},
	})
	if err != nil || resListCmts.IsError {
		t.Fatalf("list_comments failed: %v", err)
	}
	resListDBs, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_list_databases",
		Arguments: map[string]any{"workspace_id": wsID},
	})
	if err != nil || resListDBs.IsError {
		t.Fatalf("list_databases failed: %v", err)
	}
	resAddRow, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_add_database_row",
		Arguments: map[string]any{"workspace_id": wsID, "collection_id": coll.ID, "title": "Verify OAuth MCP"},
	})
	if err != nil || resAddRow.IsError {
		t.Fatalf("add_database_row failed: %v", err)
	}
	row1Out := decodeStructured[struct {
		RowPageID string `json:"row_page_id"`
	}](t, resAddRow)
	resAddRow2, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_add_database_row",
		Arguments: map[string]any{"workspace_id": wsID, "collection_id": coll.ID, "title": "Second Paginated Row"},
	})
	if err != nil || resAddRow2.IsError {
		t.Fatalf("add_database_row 2 failed: %v", err)
	}

	// Query initial rows (template seeds rows + 2 new rows) and verify pagination with limit=1 + cursor
	resQueryDB, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_query_database",
		Arguments: map[string]any{"workspace_id": wsID, "collection_id": coll.ID, "limit": 1},
	})
	if err != nil || resQueryDB.IsError {
		t.Fatalf("query_database failed: %v", err)
	}
	qPage1 := decodeStructured[struct {
		TotalCount int    `json:"total_count"`
		HasMore    bool   `json:"has_more"`
		NextCursor string `json:"next_cursor"`
		Properties []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"properties"`
		Rows []struct {
			PageID string `json:"page_id"`
			Title  string `json:"title"`
		} `json:"rows"`
	}](t, resQueryDB)
	if qPage1.TotalCount < 2 || !qPage1.HasMore || qPage1.NextCursor == "" || len(qPage1.Rows) != 1 {
		t.Fatalf("expected paginated metis_query_database page 1, got %+v", qPage1)
	}
	resQueryDB2, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_query_database",
		Arguments: map[string]any{"workspace_id": wsID, "collection_id": coll.ID, "limit": 1, "cursor": qPage1.NextCursor},
	})
	if err != nil || resQueryDB2.IsError {
		t.Fatalf("query_database page 2 failed: %v", err)
	}
	qPage2 := decodeStructured[struct {
		TotalCount int `json:"total_count"`
		Rows       []struct {
			PageID string `json:"page_id"`
		} `json:"rows"`
	}](t, resQueryDB2)
	if len(qPage2.Rows) != 1 || qPage2.Rows[0].PageID == qPage1.Rows[0].PageID {
		t.Fatalf("expected distinct row on page 2, p1=%+v p2=%+v", qPage1.Rows, qPage2.Rows)
	}

	// Update database row title & property via metis_update_database_row
	var statusPropID string
	for _, pr := range qPage1.Properties {
		if pr.Type == "status" {
			statusPropID = pr.ID
			break
		}
	}
	updRowArgs := map[string]any{
		"workspace_id":  wsID,
		"collection_id": coll.ID,
		"row_page_id":   row1Out.RowPageID,
		"title":         "Verify OAuth MCP v2",
	}
	if statusPropID != "" {
		updRowArgs["values"] = map[string]any{statusPropID: "done"}
	}
	resUpdRow, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_update_database_row",
		Arguments: updRowArgs,
	})
	if err != nil || resUpdRow.IsError {
		t.Fatalf("update_database_row failed: res=%+v err=%v", resUpdRow, err)
	}
	updRowOut := decodeStructured[struct {
		RowPageID string `json:"row_page_id"`
		Title     string `json:"title"`
	}](t, resUpdRow)
	if updRowOut.RowPageID != row1Out.RowPageID || updRowOut.Title != "Verify OAuth MCP v2" {
		t.Fatalf("unexpected update_database_row output: %+v", updRowOut)
	}

	// 3. Enforce ACL & page edit protection across Guest, User, Manager, Owner
	gstMCP := connectMCPHTTPClient(t, ctx, srv.URL+"/mcp", gstBearer)
	usrMCP := connectMCPHTTPClient(t, ctx, srv.URL+"/mcp", usrBearer)
	mgrMCP := connectMCPHTTPClient(t, ctx, srv.URL+"/mcp", mgrBearer)

	// Guest: can read, CANNOT write or comment
	if res, err := gstMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_list_blocks", Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID}}); err != nil || res.IsError {
		t.Fatalf("guest list_blocks expected allowed, got res=%+v err=%v", res, err)
	}
	if res, err := gstMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_create_block", Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "type": "paragraph", "props": map[string]any{}}}); err != nil || !res.IsError {
		t.Fatalf("guest create_block expected IsError denial, got res=%+v err=%v", res, err)
	}
	if res, err := gstMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_add_comment", Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "block_id": paraID, "body": "no"}}); err != nil || !res.IsError {
		t.Fatalf("guest add_comment expected IsError denial, got res=%+v err=%v", res, err)
	}
	if res, err := gstMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_update_database_row", Arguments: map[string]any{"workspace_id": wsID, "collection_id": coll.ID, "row_page_id": row1Out.RowPageID, "title": "Guest Hijack"}}); err != nil || !res.IsError {
		t.Fatalf("guest update_database_row expected IsError denial, got res=%+v err=%v", res, err)
	}

	// Row edit protection: edit_protected=true, protect_managers=false -> User denied, Manager allowed
	reqRowProt := httptest.NewRequest(http.MethodPatch, srv.URL+"/api/v1/pages/"+row1Out.RowPageID+"/protection", strings.NewReader(`{"edit_protected":true,"protect_managers":false}`))
	addCookies(reqRowProt, ownCookies)
	reqRowProt.Header.Set("Content-Type", "application/json")
	reqRowProt.Header.Set("X-CSRF-Token", ownCSRFTok)
	if rec := env.serve(reqRowProt); rec.Code != http.StatusOK {
		t.Fatalf("row protection patch failed: %d (%s)", rec.Code, rec.Body.String())
	}
	if res, err := usrMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_update_database_row", Arguments: map[string]any{"workspace_id": wsID, "collection_id": coll.ID, "row_page_id": row1Out.RowPageID, "title": "User Blocked"}}); err != nil || !res.IsError {
		t.Fatalf("user update_database_row on edit_protected row expected IsError, got res=%+v err=%v", res, err)
	}
	if res, err := mgrMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_update_database_row", Arguments: map[string]any{"workspace_id": wsID, "collection_id": coll.ID, "row_page_id": row1Out.RowPageID, "title": "Manager Allowed"}}); err != nil || res.IsError {
		t.Fatalf("manager update_database_row expected allowed, got res=%+v err=%v", res, err)
	}

	// Owner enables edit_protected=true, protect_managers=false -> User denied, Manager allowed
	reqProt1 := httptest.NewRequest(http.MethodPatch, srv.URL+"/api/v1/pages/"+pgOut.ID+"/protection", strings.NewReader(`{"edit_protected":true,"protect_managers":false}`))
	addCookies(reqProt1, ownCookies)
	reqProt1.Header.Set("Content-Type", "application/json")
	reqProt1.Header.Set("X-CSRF-Token", ownCSRFTok)
	if rec := env.serve(reqProt1); rec.Code != http.StatusOK {
		t.Fatalf("protection patch 1 failed: %d (%s)", rec.Code, rec.Body.String())
	}
	if res, err := usrMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_create_block", Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "type": "paragraph", "props": map[string]any{}}}); err != nil || !res.IsError {
		t.Fatalf("user create_block on edit_protected page expected IsError, got res=%+v err=%v", res, err)
	}
	if res, err := mgrMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_create_block", Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "type": "paragraph", "props": map[string]any{}}}); err != nil || res.IsError {
		t.Fatalf("manager create_block with protect_managers=false expected allowed, got res=%+v err=%v", res, err)
	}

	// Owner enables protect_managers=true -> Manager denied too, Owner still succeeds
	_ = mgrCookie
	reqProt2 := httptest.NewRequest(http.MethodPatch, srv.URL+"/api/v1/pages/"+pgOut.ID+"/protection", strings.NewReader(`{"edit_protected":true,"protect_managers":true}`))
	addCookies(reqProt2, ownCookies)
	reqProt2.Header.Set("Content-Type", "application/json")
	reqProt2.Header.Set("X-CSRF-Token", ownCSRFTok)
	if rec := env.serve(reqProt2); rec.Code != http.StatusOK {
		t.Fatalf("protection patch 2 failed: %d (%s)", rec.Code, rec.Body.String())
	}
	if res, err := mgrMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_create_block", Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "type": "paragraph", "props": map[string]any{}}}); err != nil || !res.IsError {
		t.Fatalf("manager create_block with protect_managers=true expected IsError, got res=%+v err=%v", res, err)
	}

	// Owner delete_block + delete_page
	if res, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_delete_block", Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "block_id": wbID}}); err != nil || res.IsError {
		t.Fatalf("owner delete_block failed: res=%+v err=%v", res, err)
	}
	if res, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_delete_page", Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID}}); err != nil || res.IsError {
		t.Fatalf("owner delete_page failed: res=%+v err=%v", res, err)
	}

	// 4. Cross-host MCP forwarding: Server B connected from Server A under Owner
	remoteEnv := newTestEnv(t, true, false)
	remoteSrv := httptest.NewServer(remoteEnv.server.Handler())
	t.Cleanup(remoteSrv.Close)
	remoteEnv.server.deps.Config.BaseURL = remoteSrv.URL
	idpRem := newMockPassageDynamic(t)
	idpRem.sub, idpRem.email, idpRem.name, idpRem.groups = "sub-rem-mcp", "rem-mcp@example.org", "Remote MCP", []string{"metis_user"}
	idpRem.configureEnv(t, remoteEnv, remoteSrv.URL)
	remRec := oidcRoundTrip(t, remoteEnv, idpRem, remoteSrv.URL, "/")
	remCookies, _ := sessionCookiesWithCSRF(t, remoteEnv, remRec)
	remToks := issueOAuthTokensForUser(t, remoteEnv, remoteSrv.URL, remCookies[0], "http://127.0.0.1:41001/cb")

	connPayload, _ := json.Marshal(map[string]any{
		"name":          "Remote Docs",
		"server_url":    remoteSrv.URL,
		"access_token":  remToks.AccessToken,
		"refresh_token": remToks.RefreshToken,
		"client_id":     remToks.ClientID,
		"expires_in":    3600,
	})
	reqConnect := httptest.NewRequest(http.MethodPost, srv.URL+"/api/v1/remotes", strings.NewReader(string(connPayload)))
	addCookies(reqConnect, ownCookies)
	reqConnect.Header.Set("Content-Type", "application/json")
	reqConnect.Header.Set("X-CSRF-Token", ownCSRFTok)
	if rec := env.serve(reqConnect); rec.Code != http.StatusCreated {
		t.Fatalf("connect remote failed: %d (%s)", rec.Code, rec.Body.String())
	}

	// Owner lists workspaces on Server A -> sees local + remote:<connID>:<remWSID>
	resListWS, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{Name: "metis_list_workspaces"})
	if err != nil {
		t.Fatal(err)
	}
	wsListOut := decodeStructured[struct {
		Workspaces []struct {
			ID       string `json:"id"`
			RemoteID string `json:"remote_id"`
		} `json:"workspaces"`
	}](t, resListWS)
	remotePrefixedWSID := ""
	for _, w := range wsListOut.Workspaces {
		if strings.HasPrefix(w.ID, "remote:") && w.RemoteID != "" {
			remotePrefixedWSID = w.ID
			break
		}
	}
	if remotePrefixedWSID == "" {
		t.Fatalf("expected remote:<connID>:<wsID> workspace in %+v", wsListOut.Workspaces)
	}

	// Create a page on remote Server B transparently through Server A's /mcp!
	resRemCreate, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_create_page",
		Arguments: map[string]any{"workspace_id": remotePrefixedWSID, "title": "Federated via MCP"},
	})
	if err != nil {
		t.Fatal(err)
	}
	remPgOut := decodeStructured[struct {
		ID string `json:"id"`
	}](t, resRemCreate)
	resRemBlk, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_create_block",
		Arguments: map[string]any{"workspace_id": remotePrefixedWSID, "page_id": remPgOut.ID, "type": "diagram", "props": map[string]any{"source": "sequenceDiagram\nA->>B: Hi"}},
	})
	if err != nil || resRemBlk.IsError {
		t.Fatalf("remote create_block failed: res=%+v err=%v", resRemBlk, err)
	}
	resRemList, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_list_blocks",
		Arguments: map[string]any{"workspace_id": remotePrefixedWSID, "page_id": remPgOut.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	remBlksOut := decodeStructured[struct {
		Blocks []struct {
			Type string `json:"type"`
		} `json:"blocks"`
	}](t, resRemList)
	if len(remBlksOut.Blocks) != 1 || remBlksOut.Blocks[0].Type != "diagram" {
		t.Fatalf("expected remote diagram block persisted on Server B, got %+v", remBlksOut.Blocks)
	}
}

func TestSettingsMCPHostedAndStandalone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Hosted server: OIDC owner + shared workspace + guest member
	env := newTestEnv(t, true, false)
	base := "https://metis.example.com"
	env.server.deps.Config.BaseURL = base

	idp := newMockPassageDynamic(t)
	idp.configureEnv(t, env, base)

	idp.sub, idp.email, idp.name, idp.groups = "sub-smcp-own", "smcp-own@example.org", "SMCP Owner", []string{"metis_user"}
	ownRec := oidcRoundTrip(t, env, idp, base, "/")
	rawOwnCookies, _ := sessionCookiesWithCSRF(t, env, ownRec)
	ownSess, _, _ := env.auth.ValidateSession(ctx, rawOwnCookies[0].Value)
	ownCSRF, _ := auth.GenerateCSRFToken(env.server.secretKey, ownSess.ID)
	ownCookies := []*http.Cookie{
		rawOwnCookies[0],
		{Name: auth.CSRFCookieName, Value: ownCSRF},
		{Name: auth.DevCSRFCookieName, Value: ownCSRF},
	}

	idp.sub, idp.email, idp.name, idp.groups = "sub-smcp-gst", "smcp-gst@example.org", "SMCP Guest", []string{"metis_guest"}
	gstRec := oidcRoundTrip(t, env, idp, base, "/")
	gstCookies, _ := sessionCookiesWithCSRF(t, env, gstRec)
	gstUser, err := env.store.GetUserByEmail(ctx, "smcp-gst@example.org")
	if err != nil {
		t.Fatal(err)
	}

	recWS := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces", ownCookies, ownCSRF, map[string]any{
		"name": "Settings MCP WS",
		"kind": "shared",
	})
	if recWS.Code != http.StatusCreated {
		t.Fatalf("create workspace: got %d (%s)", recWS.Code, recWS.Body.String())
	}
	var wsResp struct {
		Workspace struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"workspace"`
	}
	if err := json.Unmarshal(recWS.Body.Bytes(), &wsResp); err != nil {
		t.Fatal(err)
	}

	recGrant := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces/"+wsResp.Workspace.ID+"/members", ownCookies, ownCSRF, map[string]any{
		"user_id": gstUser.ID,
		"role":    "guest",
	})
	if recGrant.Code != http.StatusOK {
		t.Fatalf("grant guest: got %d (%s)", recGrant.Code, recGrant.Body.String())
	}

	// Unauthenticated request -> 303 /login
	recUnauth := env.serve(httptest.NewRequest(http.MethodGet, base+"/w/"+wsResp.Workspace.Slug+"/settings/mcp", nil))
	if recUnauth.Code != http.StatusSeeOther || !strings.HasPrefix(recUnauth.Header().Get("Location"), "/login") {
		t.Fatalf("unauthenticated GET /settings/mcp: got %d loc=%q", recUnauth.Code, recUnauth.Header().Get("Location"))
	}

	// Authenticated owner sees hosted MCP details and zero server DataDir leakage
	recOwnMCP := doAuthedForm(env, http.MethodGet, base+"/w/"+wsResp.Workspace.Slug+"/settings/mcp", ownCookies, nil)
	if recOwnMCP.Code != http.StatusOK {
		t.Fatalf("owner GET /settings/mcp: got %d body=%s", recOwnMCP.Code, recOwnMCP.Body.String())
	}
	ownBody := recOwnMCP.Body.String()
	for _, want := range []string{
		"MCP is available on this hosted server.",
		base + "/mcp",
		base + "/.well-known/oauth-protected-resource",
		base + "/.well-known/oauth-authorization-server",
		wsResp.Workspace.ID,
		"Read &amp; write (respects page edit protection)",
		"metis_list_workspaces",
		"metis_update_database_row",
		"metis_add_comment",
	} {
		if !strings.Contains(ownBody, want) {
			t.Fatalf("hosted owner /settings/mcp missing %q", want)
		}
	}
	if env.server.deps.Config.DataDir != "" && strings.Contains(ownBody, env.server.deps.Config.DataDir) {
		t.Fatalf("hosted /settings/mcp leaked server DataDir %q", env.server.deps.Config.DataDir)
	}

	// Authenticated guest gets 200 and read-only indicator
	recGstMCP := doAuthedForm(env, http.MethodGet, base+"/w/"+wsResp.Workspace.Slug+"/settings/mcp", gstCookies, nil)
	if recGstMCP.Code != http.StatusOK || !strings.Contains(recGstMCP.Body.String(), "Read-only (Guest)") {
		t.Fatalf("guest GET /settings/mcp: got %d body=%s", recGstMCP.Code, recGstMCP.Body.String())
	}

	// 2. Standalone local workspace: reports local stdio & DataDir
	localEnv := newTestEnv(t, false, true)
	recLocalMCP := localEnv.serve(httptest.NewRequest(http.MethodGet, "/w/local/settings/mcp", nil))
	if recLocalMCP.Code != http.StatusOK {
		t.Fatalf("standalone GET /w/local/settings/mcp: got %d body=%s", recLocalMCP.Code, recLocalMCP.Body.String())
	}
	localBody := recLocalMCP.Body.String()
	for _, want := range []string{
		"Available locally",
		"Local stdio · Zero ports",
		"metis mcp",
		localEnv.server.deps.Config.DataDir,
		"/settings/servers",
	} {
		if !strings.Contains(localBody, want) {
			t.Fatalf("standalone /settings/mcp missing %q", want)
		}
	}
	if strings.Contains(localBody, "MCP is available on this hosted server.") {
		t.Fatalf("standalone /settings/mcp rendered hosted availability banner")
	}
}

func TestMCPUpdateBlockLeaseHostedAndStandalone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Hosted mode: UpdateBlock acquires & releases temporary lease for "text" and "code",
	//    and fails cleanly when an active human editor holds a lease on the target block.
	env := newTestEnv(t, true, false)
	srv := httptest.NewServer(env.server.Handler())
	t.Cleanup(srv.Close)
	env.server.deps.Config.BaseURL = srv.URL

	idp := newMockPassageDynamic(t)
	idp.configureEnv(t, env, srv.URL)

	mkUser := func(sub, email, name string) ([]*http.Cookie, string, string, store.User) {
		idp.sub, idp.email, idp.name, idp.groups = sub, email, name, []string{"metis_user"}
		rec := oidcRoundTrip(t, env, idp, srv.URL, "/")
		rawCookies, _ := sessionCookiesWithCSRF(t, env, rec)
		sess, _, _ := env.auth.ValidateSession(ctx, rawCookies[0].Value)
		csrfTok, _ := auth.GenerateCSRFToken(env.server.secretKey, sess.ID)
		cookies := []*http.Cookie{
			rawCookies[0],
			{Name: auth.CSRFCookieName, Value: csrfTok},
			{Name: auth.DevCSRFCookieName, Value: csrfTok},
		}
		toks := issueOAuthTokensForUser(t, env, srv.URL, rawCookies[0], "http://127.0.0.1:41005/cb")
		u, uerr := env.store.GetUserByEmail(ctx, email)
		if uerr != nil {
			t.Fatal(uerr)
		}
		return cookies, csrfTok, toks.AccessToken, u
	}

	ownCookies, ownCSRF, ownBearer, _ := mkUser("sub-lease-own", "lease-own@example.org", "MCP Lease Owner")
	colCookies, colCSRF, _, colUser := mkUser("sub-lease-col", "lease-col@example.org", "Human Editor")
	originHdr := map[string]string{"Origin": srv.URL}

	wsBody, _ := json.Marshal(map[string]any{
		"name": "MCP Lease Space",
		"kind": "shared",
	})
	recWS := doAuthedJSONWithHeaders(env, http.MethodPost, srv.URL+"/api/v1/workspaces", ownCookies, ownCSRF, originHdr, wsBody)
	if recWS.Code != http.StatusCreated {
		t.Fatalf("create workspace: %d (%s)", recWS.Code, recWS.Body.String())
	}
	var wsResp struct {
		Workspace struct {
			ID string `json:"id"`
		} `json:"workspace"`
	}
	_ = json.Unmarshal(recWS.Body.Bytes(), &wsResp)
	wsID := wsResp.Workspace.ID

	grantBody, _ := json.Marshal(map[string]any{
		"user_id": colUser.ID,
		"role":    "user",
	})
	recGrant := doAuthedJSONWithHeaders(env, http.MethodPost, srv.URL+"/api/v1/workspaces/"+wsID+"/members", ownCookies, ownCSRF, originHdr, grantBody)
	if recGrant.Code != http.StatusOK {
		t.Fatalf("grant colleague: %d (%s)", recGrant.Code, recGrant.Body.String())
	}

	ownMCP := connectMCPHTTPClient(t, ctx, srv.URL+"/mcp", ownBearer)

	resPg, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_create_page",
		Arguments: map[string]any{"workspace_id": wsID, "title": "MCP Lease Page"},
	})
	if err != nil {
		t.Fatal(err)
	}
	pgOut := decodeStructured[struct {
		ID string `json:"id"`
	}](t, resPg)

	createBlk := func(typ string, props map[string]any) string {
		res, cerr := ownMCP.CallTool(ctx, &mcp.CallToolParams{
			Name:      "metis_create_block",
			Arguments: map[string]any{"workspace_id": wsID, "page_id": pgOut.ID, "type": typ, "props": props},
		})
		if cerr != nil {
			t.Fatal(cerr)
		}
		out := decodeStructured[struct {
			Block struct {
				ID string `json:"id"`
			} `json:"block"`
		}](t, res)
		return out.Block.ID
	}

	paraID := createBlk("paragraph", map[string]any{"text": []map[string]any{{"t": "text", "v": "Initial text"}}})
	codeID := createBlk("code", map[string]any{"language": "go", "code": "fmt.Println(1)"})

	// Update paragraph "text" via MCP -> succeeds and releases temporary lease afterwards.
	resUpdPara, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name: "metis_update_block",
		Arguments: map[string]any{
			"workspace_id": wsID,
			"page_id":      pgOut.ID,
			"block_id":     paraID,
			"props":        map[string]any{"text": []map[string]any{{"t": "text", "v": "MCP updated text"}}},
		},
	})
	if err != nil || resUpdPara.IsError {
		t.Fatalf("hosted update paragraph failed: res=%+v err=%v", resUpdPara, err)
	}
	if active := env.server.pageSvc.Leases().ListActive(ctx, pgOut.ID); len(active) != 0 {
		t.Fatalf("expected temporary MCP lease released after paragraph update, got %+v", active)
	}

	// Update code block "code" via MCP -> succeeds and releases temporary lease afterwards.
	resUpdCode, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name: "metis_update_block",
		Arguments: map[string]any{
			"workspace_id": wsID,
			"page_id":      pgOut.ID,
			"block_id":     codeID,
			"props":        map[string]any{"code": "fmt.Println(2)"},
		},
	})
	if err != nil || resUpdCode.IsError {
		t.Fatalf("hosted update code failed: res=%+v err=%v", resUpdCode, err)
	}
	if active := env.server.pageSvc.Leases().ListActive(ctx, pgOut.ID); len(active) != 0 {
		t.Fatalf("expected temporary MCP lease released after code update, got %+v", active)
	}

	// Active human editor acquires a lease on paragraph and code blocks -> MCP updates must cleanly fail.
	for _, bid := range []string{paraID, codeID} {
		recLease := doAuthedJSONWithHeaders(env, http.MethodPost, srv.URL+"/api/v1/pages/"+pgOut.ID+"/leases", colCookies, colCSRF, originHdr, []byte(`{"block_id":"`+bid+`","field":"text","conn_id":"human-tab-1"}`))
		if recLease.Code != http.StatusOK {
			t.Fatalf("human lease acquire on %s failed: %d %s", bid, recLease.Code, recLease.Body.String())
		}
	}

	resLockedPara, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name: "metis_update_block",
		Arguments: map[string]any{
			"workspace_id": wsID,
			"page_id":      pgOut.ID,
			"block_id":     paraID,
			"props":        map[string]any{"text": []map[string]any{{"t": "text", "v": "Should fail"}}},
		},
	})
	if err != nil || !resLockedPara.IsError {
		t.Fatalf("expected MCP update on leased paragraph to return tool error, got res=%+v err=%v", resLockedPara, err)
	}
	lockedParaMsg, _ := json.Marshal(resLockedPara.Content)
	if !strings.Contains(string(lockedParaMsg), "block locked") {
		t.Fatalf("expected 'block locked' message for paragraph, got %s", string(lockedParaMsg))
	}

	resLockedCode, err := ownMCP.CallTool(ctx, &mcp.CallToolParams{
		Name: "metis_update_block",
		Arguments: map[string]any{
			"workspace_id": wsID,
			"page_id":      pgOut.ID,
			"block_id":     codeID,
			"props":        map[string]any{"code": "fmt.Println(3)"},
		},
	})
	if err != nil || !resLockedCode.IsError {
		t.Fatalf("expected MCP update on leased code block to return tool error, got res=%+v err=%v", resLockedCode, err)
	}
	lockedCodeMsg, _ := json.Marshal(resLockedCode.Content)
	if !strings.Contains(string(lockedCodeMsg), "block locked") {
		t.Fatalf("expected 'block locked' message for code block, got %s", string(lockedCodeMsg))
	}

	// 2. Standalone mode: leases are disabled and MCP updates succeed directly.
	localEnv := newTestEnv(t, false, true)
	if !localEnv.server.pageSvc.Leases().Disabled() {
		t.Fatalf("expected standalone leases disabled")
	}

	stTransport, ctTransport := mcp.NewInMemoryTransports()
	runCtx, cancelRun := context.WithCancel(auth.WithPrincipal(ctx, *localEnv.server.deps.StandaloneOwner))
	defer cancelRun()
	go func() {
		_ = localEnv.server.MCPServer().MCPServer().Run(runCtx, stTransport)
	}()

	localClient := mcp.NewClient(&mcp.Implementation{Name: "metis-standalone-mcp-test", Version: "1.0"}, nil)
	localMCP, err := localClient.Connect(ctx, ctTransport, nil)
	if err != nil {
		t.Fatalf("standalone mcp connect: %v", err)
	}
	defer func() { _ = localMCP.Close() }()

	localWSID := localEnv.server.deps.StandaloneOwner.WorkspaceID
	resLocalPg, err := localMCP.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_create_page",
		Arguments: map[string]any{"workspace_id": localWSID, "title": "Standalone MCP Page"},
	})
	if err != nil {
		t.Fatal(err)
	}
	localPgOut := decodeStructured[struct {
		ID string `json:"id"`
	}](t, resLocalPg)

	createLocalBlk := func(typ string, props map[string]any) string {
		res, cerr := localMCP.CallTool(ctx, &mcp.CallToolParams{
			Name:      "metis_create_block",
			Arguments: map[string]any{"workspace_id": localWSID, "page_id": localPgOut.ID, "type": typ, "props": props},
		})
		if cerr != nil {
			t.Fatal(cerr)
		}
		out := decodeStructured[struct {
			Block struct {
				ID string `json:"id"`
			} `json:"block"`
		}](t, res)
		return out.Block.ID
	}

	localParaID := createLocalBlk("paragraph", map[string]any{"text": []map[string]any{{"t": "text", "v": "Local text"}}})
	localCodeID := createLocalBlk("code", map[string]any{"language": "go", "code": "println(1)"})

	if res, err := localMCP.CallTool(ctx, &mcp.CallToolParams{
		Name: "metis_update_block",
		Arguments: map[string]any{
			"workspace_id": localWSID,
			"page_id":      localPgOut.ID,
			"block_id":     localParaID,
			"props":        map[string]any{"text": []map[string]any{{"t": "text", "v": "Local updated " + ids.New()}}},
		},
	}); err != nil || res.IsError {
		t.Fatalf("standalone update paragraph failed: res=%+v err=%v", res, err)
	}
	if res, err := localMCP.CallTool(ctx, &mcp.CallToolParams{
		Name: "metis_update_block",
		Arguments: map[string]any{
			"workspace_id": localWSID,
			"page_id":      localPgOut.ID,
			"block_id":     localCodeID,
			"props":        map[string]any{"code": "println(2)"},
		},
	}); err != nil || res.IsError {
		t.Fatalf("standalone update code failed: res=%+v err=%v", res, err)
	}
}
