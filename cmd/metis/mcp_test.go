package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func decodeMCPResult[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res == nil {
		t.Fatal("nil MCP tool result")
	}
	if res.IsError {
		cb, _ := json.Marshal(res.Content)
		t.Fatalf("unexpected MCP error: %s", string(cb))
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal StructuredContent: %v", err)
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal StructuredContent: %v", err)
	}
	return out
}

func TestMCPStdioLocalAndFederated(t *testing.T) {
	ctx := context.Background()

	// 1. Start hosted Metis sharing server in dev mode and seed an OIDC user + shared workspace + OAuth Bearer token.
	hostedDir := t.TempDir()
	hostedCfg := config.DefaultConfig()
	hostedCfg.Mode = config.ModeServer
	hostedCfg.DataDir = hostedDir
	hostedCfg.DBURL = filepath.Join(hostedDir, "metis.db")
	hostedCfg.SecretKey = "hosted-secret-key-0123456789abcdef012345"
	hostedCfg.Mailer = "noop"
	hostedCfg.Dev = true

	hostedApp, err := app.NewServerApp(ctx, hostedCfg, app.Options{
		Build:       "test-hosted",
		NoScheduler: true,
		Mailer:      mailer.NewNoopMailer(),
	})
	if err != nil {
		t.Fatalf("hosted NewServerApp: %v", err)
	}
	defer func() { _ = hostedApp.Close(context.Background()) }()

	hostedSrv := httptest.NewServer(hostedApp.Handler())
	defer hostedSrv.Close()

	remUser, err := hostedApp.Store().UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:      "https://passage.example.org",
		Subject:     "sub-stdio-rem",
		Email:       "rem-user@example.org",
		DisplayName: "Remote User",
		Tier:        "metis_user",
	})
	if err != nil {
		t.Fatalf("UpsertOIDCUser: %v", err)
	}
	remWS, err := hostedApp.Store().CreateWorkspaceWithKind(ctx, "hosted-eng", "Hosted Eng", remUser.ID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspaceWithKind remote: %v", err)
	}
	if _, err := hostedApp.Store().CreateOAuthClient(ctx, store.OAuthClient{
		ClientID:   "cli-stdio-test",
		ClientName: "Desktop Client",
	}); err != nil {
		t.Fatalf("CreateOAuthClient: %v", err)
	}
	rawBearer := "mts_at_stdio_federated_token_0123456789abcdef"
	if err := hostedApp.Store().CreateOAuthToken(ctx, store.OAuthToken{
		ClientID:         "cli-stdio-test",
		UserID:           remUser.ID,
		AccessTokenHash:  auth.HashToken(rawBearer),
		Scope:            "mcp metis:read metis:write",
		AccessExpiresAt:  time.Now().UTC().Add(1 * time.Hour),
		RefreshExpiresAt: nil,
	}); err != nil {
		t.Fatalf("CreateOAuthToken: %v", err)
	}

	// 2. Start local standalone desktop App (holds lock & persists DataDir/secret.key, zero OIDC needed).
	localDir := t.TempDir()
	localCfg := config.DefaultConfig()
	localCfg.Mode = config.ModeStandalone
	localCfg.DataDir = localDir
	localCfg.DBURL = filepath.Join(localDir, "metis.db")
	localCfg.Mailer = "noop"
	localCfg.FederationAllowPrivateNetwork = true

	localApp, err := app.NewStandaloneApp(ctx, localCfg, app.Options{
		Build:       "test-desktop",
		NoScheduler: true,
		Mailer:      mailer.NewNoopMailer(),
	})
	if err != nil {
		t.Fatalf("local NewStandaloneApp: %v", err)
	}
	defer func() { _ = localApp.Close(context.Background()) }()

	// Desktop saves remote connection encrypted via persistent local secret.key.
	connBody, _ := json.Marshal(map[string]any{
		"name":         "Prod Cluster",
		"server_url":   hostedSrv.URL,
		"access_token": rawBearer,
		"expires_in":   3600,
	})
	reqConn := httptest.NewRequest(http.MethodPost, "/api/v1/remotes", bytes.NewReader(connBody))
	reqConn.Header.Set("Content-Type", "application/json")
	recConn := httptest.NewRecorder()
	localApp.Handler().ServeHTTP(recConn, reqConn)
	if recConn.Code != http.StatusCreated {
		t.Fatalf("save remote connection failed: %d (%s)", recConn.Code, recConn.Body.String())
	}

	// 3. Connect `metis mcp` over stdio pipes while desktop App stays running concurrently.
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var stderrBuf bytes.Buffer
	exitCh := make(chan int, 1)

	go func() {
		exitCh <- runWithIO(
			[]string{"mcp", "--data-dir", localDir, "--allow-private-network"},
			c2sR,
			s2cW,
			&stderrBuf,
			emptyEnv,
		)
		_ = s2cW.Close()
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "local-agent", Version: "1.0"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		t.Fatalf("stdio mcp client.Connect: %v (stderr=%s)", err, stderrBuf.String())
	}

	// List workspaces -> sees BOTH local workspace and remote:<connID>:<remWS.ID>
	resWS, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "metis_list_workspaces"})
	if err != nil {
		t.Fatalf("metis_list_workspaces: %v", err)
	}
	wsOut := decodeMCPResult[struct {
		Workspaces []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			RemoteID string `json:"remote_id"`
		} `json:"workspaces"`
	}](t, resWS)

	var localWSID, remoteTargetID string
	for _, ws := range wsOut.Workspaces {
		if ws.RemoteID == "" && localWSID == "" {
			localWSID = ws.ID
		}
		if strings.HasPrefix(ws.ID, "remote:") && strings.HasSuffix(ws.ID, ":"+remWS.ID) {
			remoteTargetID = ws.ID
		}
	}
	if localWSID == "" || remoteTargetID == "" {
		t.Fatalf("expected both local and remote workspace, got %+v", wsOut.Workspaces)
	}

	// Local page + whiteboard creation via stdio MCP
	resLocPg, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_create_page",
		Arguments: map[string]any{"workspace_id": localWSID, "title": "Offline Desktop Note"},
	})
	if err != nil {
		t.Fatal(err)
	}
	locPg := decodeMCPResult[struct {
		ID string `json:"id"`
	}](t, resLocPg)
	resLocBlk, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_create_block",
		Arguments: map[string]any{"workspace_id": localWSID, "page_id": locPg.ID, "type": "whiteboard", "props": map[string]any{"scene": map[string]any{"strokes": []any{}}}},
	})
	if err != nil || resLocBlk.IsError {
		t.Fatalf("local whiteboard block failed: res=%+v err=%v", resLocBlk, err)
	}

	// Remote hosted page + diagram creation routed transparently through local stdio -> hosted /mcp
	resRemPg, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_create_page",
		Arguments: map[string]any{"workspace_id": remoteTargetID, "title": "Created From Local Stdio MCP"},
	})
	if err != nil {
		t.Fatal(err)
	}
	remPg := decodeMCPResult[struct {
		ID string `json:"id"`
	}](t, resRemPg)
	resRemBlk, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "metis_create_block",
		Arguments: map[string]any{"workspace_id": remoteTargetID, "page_id": remPg.ID, "type": "diagram", "props": map[string]any{"source": "graph TD\nLocal-->Hosted"}},
	})
	if err != nil || resRemBlk.IsError {
		t.Fatalf("remote diagram block failed: res=%+v err=%v", resRemBlk, err)
	}

	// Verify the remote page and diagram block exist in hosted server SQLite!
	blocksOnHost, err := hostedApp.Store().ListLiveBlocksByPage(ctx, remPg.ID)
	if err != nil || len(blocksOnHost) != 1 || blocksOnHost[0].Type != "diagram" {
		t.Fatalf("expected diagram block stored on hosted server, got %+v err=%v", blocksOnHost, err)
	}

	_ = session.Close()
	_ = c2sW.Close()
	_ = s2cR.Close()

	select {
	case code := <-exitCh:
		if code != 0 {
			t.Fatalf("metis mcp exited %d, stderr=%s", code, stderrBuf.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for metis mcp to exit after stdin closed")
	}
}
