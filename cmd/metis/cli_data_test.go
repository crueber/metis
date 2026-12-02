package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/store"
)

func TestCLISkillFlag(t *testing.T) {
	for _, arg := range []string{"--skill", "-skill", "skill"} {
		var out, errBuf bytes.Buffer
		code := run([]string{arg}, &out, &errBuf, func(string) string { return "" })
		if code != 0 {
			t.Fatalf("%s exited %d: stderr=%s", arg, code, errBuf.String())
		}
		txt := out.String()
		for _, want := range []string{
			"name: metis",
			"metis auth login",
			"metis workspaces --json",
			"metis pages create",
			"metis pages append",
			"metis search",
			"metis db add-row",
			"metis comment add",
			"--body-stdin",
			"--token-stdin",
		} {
			if !strings.Contains(txt, want) {
				t.Errorf("%s output missing %q", arg, want)
			}
		}
	}
}

func TestCLILocalModeEndToEnd(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "metis.db")
	ctx := context.Background()

	// Simulate an active running metis-desktop process holding metis.lock!
	desktopStore, err := store.Open(ctx, tmpDir, dbPath, store.Options{})
	if err != nil {
		t.Fatalf("open desktop store: %v", err)
	}
	defer desktopStore.Close()
	if _, _, err := desktopStore.EnsureStandaloneOwner(ctx, "local@metis.local", "", "Local Owner"); err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}

	env := func(k string) string {
		switch k {
		case "METIS_CLI_CONFIG":
			return filepath.Join(tmpDir, "cli.json")
		default:
			return ""
		}
	}

	execCLI := func(stdin string, args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := runWithIO(args, strings.NewReader(stdin), &out, &errBuf, env)
		if code != 0 {
			t.Fatalf("metis %v failed (code=%d):\nstdout=%s\nstderr=%s", args, code, out.String(), errBuf.String())
		}
		return out.String()
	}

	// 1. auth status
	statusJSON := execCLI("", "auth", "status", "--data-dir", tmpDir, "--json")
	var status struct {
		OK         bool           `json:"ok"`
		Mode       string         `json:"mode"`
		Actor      string         `json:"actor"`
		Workspaces []cliWorkspace `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(statusJSON), &status); err != nil {
		t.Fatalf("decode status: %v (%s)", err, statusJSON)
	}
	if !status.OK || status.Mode != "local" || status.Actor != "local@metis.local" || len(status.Workspaces) == 0 {
		t.Fatalf("unexpected local status: %+v", status)
	}

	// 2. workspaces
	wsJSON := execCLI("", "workspaces", "--data-dir", tmpDir, "--json")
	if !strings.Contains(wsJSON, status.Workspaces[0].Slug) {
		t.Fatalf("workspaces missing slug: %s", wsJSON)
	}

	// 3. pages create with rich Markdown via --body-stdin
	mdBody := "## Overview\n\nLocal CLI works alongside desktop.\n\n- [ ] Verify search\n- [x] Verify WAL\n\n> Important note\n\n```go\nfmt.Println(\"hi\")\n```\n\n---\n\n| Key | Value |\n| --- | --- |\n| Mode | Local |\n"
	createJSON := execCLI(mdBody, "pages", "create", "--data-dir", tmpDir, "--teamspace", "general", "--title", "Agent Runbook", "--body-stdin", "--json")
	var created struct {
		Page cliPageSummary `json:"page"`
	}
	if err := json.Unmarshal([]byte(createJSON), &created); err != nil || created.Page.ID == "" {
		t.Fatalf("decode created page: %v (%s)", err, createJSON)
	}

	// 4. pages create with --template meeting
	tplJSON := execCLI("", "pages", "create", "--data-dir", tmpDir, "--template", "meeting", "--json")
	var tplCreated struct {
		Page cliPageSummary `json:"page"`
	}
	if err := json.Unmarshal([]byte(tplJSON), &tplCreated); err != nil || tplCreated.Page.Title != "Meeting Notes" {
		t.Fatalf("template create failed: %v (%s)", err, tplJSON)
	}

	// 5. pages get by slug & check Markdown rendering
	getJSON := execCLI("", "pages", "get", created.Page.Slug, "--data-dir", tmpDir, "--json")
	var detail cliPageDetail
	if err := json.Unmarshal([]byte(getJSON), &detail); err != nil {
		t.Fatalf("decode page detail: %v", err)
	}
	for _, want := range []string{"## Overview", "- [ ] Verify search", "- [x] Verify WAL", "> Important note", "```go", "---", "| Key | Value |"} {
		if !strings.Contains(detail.Markdown, want) {
			t.Errorf("page markdown missing %q:\n%s", want, detail.Markdown)
		}
	}

	// 6. pages append
	appJSON := execCLI("", "pages", "append", created.Page.ID, "--data-dir", tmpDir, "--body", "## Addendum\nAdded via CLI append.", "--json")
	var appRes cliAppendResult
	if err := json.Unmarshal([]byte(appJSON), &appRes); err != nil || appRes.BlocksAdded != 2 {
		t.Fatalf("append failed: %v (%s)", err, appJSON)
	}

	// 7. pages update
	updJSON := execCLI("", "pages", "update", created.Page.ID, "--data-dir", tmpDir, "--title", "Agent Runbook v2", "--icon", "🦉", "--json")
	if !strings.Contains(updJSON, "Agent Runbook v2") {
		t.Fatalf("update failed: %s", updJSON)
	}

	// 8. search (FTS5)
	searchJSON := execCLI("", "search", "Addendum", "--data-dir", tmpDir, "--json")
	var sRes cliSearchResult
	if err := json.Unmarshal([]byte(searchJSON), &sRes); err != nil || len(sRes.Results) == 0 {
		t.Fatalf("search failed: %v (%s)", err, searchJSON)
	}
	if sRes.Results[0].PageID != created.Page.ID {
		t.Errorf("expected search hit for %s, got %+v", created.Page.ID, sRes.Results)
	}

	// 9. db ls + add-row + rows
	dbLSJSON := execCLI("", "db", "ls", "--data-dir", tmpDir, "--json")
	var dbList struct {
		Collections []cliCollection `json:"collections"`
	}
	if err := json.Unmarshal([]byte(dbLSJSON), &dbList); err != nil || len(dbList.Collections) == 0 {
		t.Fatalf("db ls failed: %v (%s)", err, dbLSJSON)
	}
	collID := dbList.Collections[0].ID

	addRowJSON := execCLI("", "db", "add-row", collID, "--data-dir", tmpDir, "--title", "Automate nightly backup", "--prop", "Status=In Progress", "--json")
	var rowCreated struct {
		Row cliRowCreated `json:"row"`
	}
	if err := json.Unmarshal([]byte(addRowJSON), &rowCreated); err != nil || rowCreated.Row.PageID == "" {
		t.Fatalf("db add-row failed: %v (%s)", err, addRowJSON)
	}

	rowsJSON := execCLI("", "db", "rows", collID, "--data-dir", tmpDir, "--filter", "nightly", "--json")
	var rowsRes cliRowsResult
	if err := json.Unmarshal([]byte(rowsJSON), &rowsRes); err != nil || len(rowsRes.Rows) != 1 {
		t.Fatalf("db rows failed: %v (%s)", err, rowsJSON)
	}
	if rowsRes.Rows[0].Title != "Automate nightly backup" || rowsRes.Rows[0].Status != "In Progress" {
		t.Errorf("unexpected row: %+v", rowsRes.Rows[0])
	}

	// 10. comment add + ls
	cAddJSON := execCLI("", "comment", "add", created.Page.ID, "--data-dir", tmpDir, "--body", "Verified locally by agent.", "--json")
	if !strings.Contains(cAddJSON, "Verified locally by agent.") {
		t.Fatalf("comment add failed: %s", cAddJSON)
	}
	cLSJSON := execCLI("", "comment", "ls", created.Page.ID, "--data-dir", tmpDir, "--json")
	if !strings.Contains(cLSJSON, "Verified locally by agent.") {
		t.Fatalf("comment ls failed: %s", cLSJSON)
	}

	// 11. pages delete
	delJSON := execCLI("", "pages", "delete", created.Page.ID, "--data-dir", tmpDir, "--json")
	if !strings.Contains(delJSON, `"deleted": true`) {
		t.Fatalf("pages delete failed: %s", delJSON)
	}
}

func TestCLIRemoteWebModeEndToEnd(t *testing.T) {
	tmpDir := t.TempDir()
	serverDir := filepath.Join(tmpDir, "srv")
	cliConfigPath := filepath.Join(tmpDir, "cli.json")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeServer
	cfg.Dev = true
	cfg.DataDir = serverDir
	cfg.DBURL = filepath.Join(serverDir, "metis.db")
	cfg.SecretKey = "0123456789abcdef0123456789abcdef"
	cfg.BaseURL = "http://" + ln.Addr().String()
	cfg.Mailer = "noop"

	ctx := context.Background()
	srvApp, err := app.NewServerApp(ctx, cfg, app.Options{
		Build:  "test",
		Commit: "test",
	})
	if err != nil {
		_ = ln.Close()
		t.Fatalf("NewServerApp: %v", err)
	}
	defer srvApp.Close(context.Background())

	// Seed an OIDC user, workspace, and OAuth 2.1 Bearer token on the remote server.
	u, err := srvApp.Store().UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:      "https://passage.example.com",
		Subject:     "agent-sub-1",
		Email:       "agent@example.com",
		DisplayName: "Agent User",
		Tier:        "metis_admin",
	})
	if err != nil {
		t.Fatalf("UpsertOIDCUser: %v", err)
	}
	ws, err := srvApp.Store().CreateWorkspaceWithKind(ctx, "team-kb", "Team KB", u.ID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspaceWithKind: %v", err)
	}
	if _, err := srvApp.Store().CreateOAuthClient(ctx, store.OAuthClient{
		ClientID:     "cli-test-client",
		ClientName:   "CLI Test",
		RedirectURIs: `["http://127.0.0.1/cb"]`,
	}); err != nil {
		t.Fatalf("CreateOAuthClient: %v", err)
	}
	rawToken := "mts_at_clitest_secret_token_42"
	if err := srvApp.Store().CreateOAuthToken(ctx, store.OAuthToken{
		ClientID:        "cli-test-client",
		UserID:          u.ID,
		AccessTokenHash: auth.HashToken(rawToken),
		Scope:           "mcp metis:read metis:write",
		AccessExpiresAt: time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatalf("CreateOAuthToken: %v", err)
	}

	ts := httptest.NewUnstartedServer(srvApp.Handler())
	ts.Listener = ln
	ts.Start()
	defer ts.Close()

	env := func(k string) string {
		if k == "METIS_CLI_CONFIG" {
			return cliConfigPath
		}
		return ""
	}

	execCLI := func(stdin string, args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := runWithIO(args, strings.NewReader(stdin), &out, &errBuf, env)
		if code != 0 {
			t.Fatalf("metis %v failed (code=%d):\nstdout=%s\nstderr=%s", args, code, out.String(), errBuf.String())
		}
		return out.String()
	}

	// 1. auth login via --token-stdin
	loginJSON := execCLI(rawToken+"\n", "auth", "login", "--url", ts.URL, "--token-stdin", "--workspace", ws.Slug, "--json")
	if strings.Contains(loginJSON, rawToken) || strings.Contains(loginJSON, "access_token") {
		t.Fatalf("login output must never leak bearer token: %s", loginJSON)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(cliConfigPath)
		if err != nil {
			t.Fatalf("stat cli.json: %v", err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("cli.json perms = %o, want 0600", info.Mode().Perm())
		}
	}

	// 2. auth status (auto-selects remote mode from saved profile!)
	statusJSON := execCLI("", "auth", "status", "--json")
	if !strings.Contains(statusJSON, `"mode": "remote"`) || !strings.Contains(statusJSON, ws.Slug) {
		t.Fatalf("unexpected remote status: %s", statusJSON)
	}

	// 3. pages ls
	lsJSON := execCLI("", "pages", "ls", "--json")
	var list cliPageList
	if err := json.Unmarshal([]byte(lsJSON), &list); err != nil || len(list.Pages) == 0 {
		t.Fatalf("remote pages ls failed: %v (%s)", err, lsJSON)
	}

	// 4. pages create with Markdown body
	createJSON := execCLI("## Remote Spec\nCreated over HTTP API.\n\n- [ ] Ship web CLI\n", "pages", "create", "--teamspace", "general", "--title", "Remote Spec", "--body-stdin", "--json")
	var created struct {
		Page cliPageSummary `json:"page"`
	}
	if err := json.Unmarshal([]byte(createJSON), &created); err != nil || created.Page.ID == "" {
		t.Fatalf("remote pages create failed: %v (%s)", err, createJSON)
	}

	// 5. pages get by slug
	getJSON := execCLI("", "pages", "get", created.Page.Slug, "--json")
	var detail cliPageDetail
	if err := json.Unmarshal([]byte(getJSON), &detail); err != nil {
		t.Fatalf("remote pages get failed: %v", err)
	}
	if !strings.Contains(detail.Markdown, "## Remote Spec") || !strings.Contains(detail.Markdown, "- [ ] Ship web CLI") {
		t.Errorf("remote markdown mismatch:\n%s", detail.Markdown)
	}

	// 6. pages append + update
	execCLI("", "pages", "append", created.Page.ID, "--body", "UniqueRemoteSearchToken99", "--json")
	execCLI("", "pages", "update", created.Page.ID, "--title", "Remote Spec Updated", "--json")

	// 7. search
	searchJSON := execCLI("", "search", "UniqueRemoteSearchToken99", "--json")
	var sRes cliSearchResult
	if err := json.Unmarshal([]byte(searchJSON), &sRes); err != nil || len(sRes.Results) == 0 {
		t.Fatalf("remote search failed: %v (%s)", err, searchJSON)
	}

	// 8. db ls + add-row + rows
	dbLSJSON := execCLI("", "db", "ls", "--json")
	var dbList struct {
		Collections []cliCollection `json:"collections"`
	}
	if err := json.Unmarshal([]byte(dbLSJSON), &dbList); err != nil || len(dbList.Collections) == 0 {
		t.Fatalf("remote db ls failed: %v (%s)", err, dbLSJSON)
	}
	collID := dbList.Collections[0].ID

	execCLI("", "db", "add-row", collID, "--title", "Remote Agent Task", "--prop", "Status=Done", "--json")
	rowsJSON := execCLI("", "db", "rows", collID, "--filter", "Remote Agent Task", "--json")
	var rowsRes cliRowsResult
	if err := json.Unmarshal([]byte(rowsJSON), &rowsRes); err != nil || len(rowsRes.Rows) != 1 {
		t.Fatalf("remote db rows failed: %v (%s)", err, rowsJSON)
	}
	if rowsRes.Rows[0].Status != "Done" {
		t.Errorf("expected Status=Done, got %+v", rowsRes.Rows[0])
	}

	// 9. comment add + ls
	execCLI("", "comment", "add", created.Page.ID, "--body", "Reviewed over HTTPS.", "--json")
	cLSJSON := execCLI("", "comment", "ls", created.Page.ID, "--json")
	if !strings.Contains(cLSJSON, "Reviewed over HTTPS.") {
		t.Fatalf("remote comment ls failed: %s", cLSJSON)
	}

	// 10. pages delete
	execCLI("", "pages", "delete", created.Page.ID, "--json")

	// 10b. Plaintext http:// for non-loopback host MUST be rejected!
	{
		var out, errBuf bytes.Buffer
		code := runWithIO([]string{"auth", "login", "--url", "http://notes.example.com", "--token-stdin"}, strings.NewReader(rawToken+"\n"), &out, &errBuf, env)
		if code == 0 || !strings.Contains(errBuf.String(), "https://") {
			t.Fatalf("expected non-loopback http:// login to be rejected, code=%d stderr=%s", code, errBuf.String())
		}
	}

	// Capture saved profile before logout to verify server-side token revocation.
	savedProf, _, err := loadCLIProfile(env)
	if err != nil || savedProf == nil || savedProf.AccessToken == "" {
		t.Fatalf("loadCLIProfile before logout: %v", err)
	}

	// 11. auth logout MUST revoke server-side session AND remove cli.json.
	logoutJSON := execCLI("", "auth", "logout", "--json")
	if !strings.Contains(logoutJSON, `"revoked_remote": true`) {
		t.Fatalf("expected revoked_remote=true on logout, got: %s", logoutJSON)
	}
	if _, err := os.Stat(cliConfigPath); !os.IsNotExist(err) {
		t.Errorf("expected cli.json to be removed after logout")
	}
	staleBackend := newRemoteBackend(*savedProf)
	if _, err := staleBackend.ListWorkspaces(ctx); err == nil {
		t.Fatalf("expected stale session cookie to be rejected after auth logout")
	}
}
