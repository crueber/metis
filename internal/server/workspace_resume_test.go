package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/store"
)

func newResumeTestStandaloneApp(t *testing.T, allowPrivate bool) (*app.App, string) {
	t.Helper()
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeStandalone
	cfg.DataDir = tmpDir
	cfg.DBURL = filepath.Join(tmpDir, "metis.db")
	cfg.FederationAllowPrivateNetwork = allowPrivate

	application, err := app.NewStandaloneApp(context.Background(), cfg, app.Options{
		Build:       "test-build",
		Commit:      "test-commit",
		Mailer:      mailer.NewNoopMailer(),
		NoScheduler: true,
	})
	if err != nil {
		t.Fatalf("NewStandaloneApp failed: %v", err)
	}
	t.Cleanup(func() {
		_ = application.Close(context.Background())
	})
	return application, cfg.DBPath()
}

func extractStandaloneCSRF(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200; body=%s", path, rec.Code, rec.Body.String())
	}
	const pfx = `<meta name="csrf-token" content="`
	body := rec.Body.String()
	idx := strings.Index(body, pfx)
	if idx < 0 {
		t.Fatalf("GET %s missing csrf-token meta tag", path)
	}
	rest := body[idx+len(pfx):]
	q := strings.IndexByte(rest, '"')
	if q <= 0 {
		t.Fatalf("GET %s malformed csrf-token meta tag", path)
	}
	return rest[:q]
}

func assertRedirectLocation(t *testing.T, h http.Handler, path, wantLoc string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET %s status = %d, want 303; body=%s", path, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != wantLoc {
		t.Fatalf("GET %s Location = %q, want %q", path, got, wantLoc)
	}
}

func TestWorkspaceResumeLocalSwitchAndFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	application, _ := newResumeTestStandaloneApp(t, false)
	h := application.Handler()
	owner := application.OwnerPrincipal()

	// Initial state: GET / and ResumeHomePath resolve to default /w/local/home.
	assertRedirectLocation(t, h, "/", "/w/local/home")
	if got := application.ResumeHomePath(ctx); got != "/w/local/home" {
		t.Fatalf("initial ResumeHomePath() = %q, want /w/local/home", got)
	}

	// Create a second local workspace "work".
	workWS, err := application.Store().CreateWorkspaceWithKind(ctx, "work", "Work", owner.UserID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspaceWithKind(work): %v", err)
	}

	// Visiting /w/work/home records "work" as the last workspace.
	recWork := httptest.NewRecorder()
	h.ServeHTTP(recWork, httptest.NewRequest(http.MethodGet, "/w/work/home", nil))
	if recWork.Code != http.StatusOK {
		t.Fatalf("GET /w/work/home = %d, want 200; body=%s", recWork.Code, recWork.Body.String())
	}
	assertRedirectLocation(t, h, "/", "/w/work/home")
	if got := application.ResumeHomePath(ctx); got != "/w/work/home" {
		t.Fatalf("after visiting work ResumeHomePath() = %q, want /w/work/home", got)
	}

	// Patching unrelated preferences preserves last_workspace_slug.
	if _, err := application.Store().PatchUserPreferences(ctx, owner.UserID, map[string]any{"theme": "dark"}); err != nil {
		t.Fatalf("PatchUserPreferences(theme): %v", err)
	}
	prefs, err := application.Store().GetUserPreferences(ctx, owner.UserID)
	if err != nil {
		t.Fatalf("GetUserPreferences: %v", err)
	}
	if prefs.Theme != "dark" || prefs.LastWorkspaceSlug != "work" {
		t.Fatalf("prefs after theme patch = %+v, want theme=dark and last_workspace_slug=work", prefs)
	}

	// Toggle back to /w/local/home and verify resume follows.
	recLocal := httptest.NewRecorder()
	h.ServeHTTP(recLocal, httptest.NewRequest(http.MethodGet, "/w/local/home", nil))
	if recLocal.Code != http.StatusOK {
		t.Fatalf("GET /w/local/home = %d, want 200", recLocal.Code)
	}
	assertRedirectLocation(t, h, "/", "/w/local/home")
	if got := application.ResumeHomePath(ctx); got != "/w/local/home" {
		t.Fatalf("after toggling back ResumeHomePath() = %q, want /w/local/home", got)
	}
	prefs, err = application.Store().GetUserPreferences(ctx, owner.UserID)
	if err != nil {
		t.Fatalf("GetUserPreferences: %v", err)
	}
	if prefs.Theme != "dark" {
		t.Fatalf("theme after SetLastWorkspace = %q, want dark", prefs.Theme)
	}

	// Switch back to work, then soft-delete work -> graceful fallback to /w/local/home.
	recWork2 := httptest.NewRecorder()
	h.ServeHTTP(recWork2, httptest.NewRequest(http.MethodGet, "/w/work/home", nil))
	if recWork2.Code != http.StatusOK {
		t.Fatalf("second GET /w/work/home = %d, want 200", recWork2.Code)
	}
	assertRedirectLocation(t, h, "/", "/w/work/home")

	if err := application.Store().DeleteWorkspaceSoft(ctx, workWS.ID, time.Now().UTC()); err != nil {
		t.Fatalf("DeleteWorkspaceSoft: %v", err)
	}
	assertRedirectLocation(t, h, "/", "/w/local/home")
	if got := application.ResumeHomePath(ctx); got != "/w/local/home" {
		t.Fatalf("after deleting work ResumeHomePath() = %q, want /w/local/home", got)
	}
}

func TestWorkspaceResumeFederatedRemoteAndFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	application, _ := newResumeTestStandaloneApp(t, true)
	h := application.Handler()

	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/workspaces":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"workspaces":[{"id":"ws-rem","slug":"team","name":"Team"}]}`))
		case "/w/team/home":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><body><h1>Remote Team</h1></body></html>`))
		case "/w/missing/home":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remoteSrv.Close)

	csrf := extractStandaloneCSRF(t, h, "/w/local/home")

	// Connect remote server via /api/v1/remotes.
	payload, _ := json.Marshal(map[string]any{
		"name":         "Remote Host",
		"server_url":   remoteSrv.URL,
		"access_token": "mts_at_test_token",
		"expires_in":   3600,
	})
	reqConn := httptest.NewRequest(http.MethodPost, "/api/v1/remotes", strings.NewReader(string(payload)))
	reqConn.Header.Set("Content-Type", "application/json")
	reqConn.Header.Set("X-CSRF-Token", csrf)
	recConn := httptest.NewRecorder()
	h.ServeHTTP(recConn, reqConn)
	if recConn.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/remotes = %d (%s)", recConn.Code, recConn.Body.String())
	}
	var connResp struct {
		Remote struct {
			ID string `json:"id"`
		} `json:"remote"`
	}
	if err := json.Unmarshal(recConn.Body.Bytes(), &connResp); err != nil || connResp.Remote.ID == "" {
		t.Fatalf("unmarshal remote connection response failed: err=%v body=%s", err, recConn.Body.String())
	}
	connID := connResp.Remote.ID

	// Non-2xx remote response must NOT record last workspace.
	recMissing := httptest.NewRecorder()
	h.ServeHTTP(recMissing, httptest.NewRequest(http.MethodGet, "/r/"+connID+"/w/missing/home", nil))
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("GET /r/%s/w/missing/home = %d, want 404", connID, recMissing.Code)
	}
	assertRedirectLocation(t, h, "/", "/w/local/home")

	// Successful 200 GET /r/<connID>/w/team/home records remote workspace resume target.
	recTeam := httptest.NewRecorder()
	h.ServeHTTP(recTeam, httptest.NewRequest(http.MethodGet, "/r/"+connID+"/w/team/home", nil))
	if recTeam.Code != http.StatusOK {
		t.Fatalf("GET /r/%s/w/team/home = %d, want 200; body=%s", connID, recTeam.Code, recTeam.Body.String())
	}
	wantRemoteHome := "/r/" + connID + "/w/team/home"
	assertRedirectLocation(t, h, "/", wantRemoteHome)
	if got := application.ResumeHomePath(ctx); got != wantRemoteHome {
		t.Fatalf("ResumeHomePath() = %q, want %q", got, wantRemoteHome)
	}

	// Fragment polling request with X-Metis-Fragment must not overwrite saved remote workspace.
	reqFrag := httptest.NewRequest(http.MethodGet, "/w/local/home", nil)
	reqFrag.Header.Set("X-Metis-Fragment", "1")
	recFrag := httptest.NewRecorder()
	h.ServeHTTP(recFrag, reqFrag)
	if recFrag.Code != http.StatusOK {
		t.Fatalf("fragment GET /w/local/home = %d, want 200", recFrag.Code)
	}
	assertRedirectLocation(t, h, "/", wantRemoteHome)

	// Deleting the remote connection triggers graceful fallback to /w/local/home.
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/v1/remotes/"+connID, nil)
	reqDel.Header.Set("X-CSRF-Token", csrf)
	recDel := httptest.NewRecorder()
	h.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/remotes/%s = %d (%s)", connID, recDel.Code, recDel.Body.String())
	}
	assertRedirectLocation(t, h, "/", "/w/local/home")
	if got := application.ResumeHomePath(ctx); got != "/w/local/home" {
		t.Fatalf("after remote delete ResumeHomePath() = %q, want /w/local/home", got)
	}
}

func TestSetLastWorkspaceValidationAndNoOp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	application, dbPath := newResumeTestStandaloneApp(t, false)
	st := application.Store()
	owner := application.OwnerPrincipal()

	badSlugs := []string{
		"",
		".",
		"..",
		"../evil",
		"a/b",
		"a\\b",
		"team?x=1",
		"team#frag",
		"with space",
		" local",
		strings.Repeat("a", 129),
	}
	for _, slug := range badSlugs {
		if store.IsValidWorkspaceSlugSegment(slug) {
			t.Errorf("IsValidWorkspaceSlugSegment(%q) = true, want false", slug)
		}
		if err := st.SetLastWorkspace(ctx, owner.UserID, "", slug); err == nil {
			t.Errorf("SetLastWorkspace(%q) expected error, got nil", slug)
		}
	}
	if err := st.SetLastWorkspace(ctx, owner.UserID, "not-a-uuid", "local"); err == nil {
		t.Fatal("SetLastWorkspace with invalid connID expected error, got nil")
	}

	validConnID := ids.New()
	if err := st.SetLastWorkspace(ctx, owner.UserID, validConnID, "team-1.prod_2"); err != nil {
		t.Fatalf("SetLastWorkspace valid failed: %v", err)
	}

	// Verify repeat calls with identical (connID, slug) perform zero DB writes.
	walPath := dbPath + "-wal"
	beforeInfo, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("stat WAL %s: %v", walPath, err)
	}
	for i := 0; i < 10; i++ {
		if err := st.SetLastWorkspace(ctx, owner.UserID, validConnID, "team-1.prod_2"); err != nil {
			t.Fatalf("repeat SetLastWorkspace #%d failed: %v", i, err)
		}
	}
	afterInfo, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("stat WAL %s after repeat calls: %v", walPath, err)
	}
	if afterInfo.Size() != beforeInfo.Size() {
		t.Fatalf("expected zero WAL growth on no-op SetLastWorkspace: before=%d after=%d", beforeInfo.Size(), afterInfo.Size())
	}

	// Verify changing slug actually writes.
	if err := st.SetLastWorkspace(ctx, owner.UserID, "", "local"); err != nil {
		t.Fatalf("SetLastWorkspace change failed: %v", err)
	}
	changedInfo, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("stat WAL %s after change: %v", walPath, err)
	}
	if changedInfo.Size() <= afterInfo.Size() {
		t.Fatalf("expected WAL growth when last workspace changed: before=%d after=%d", afterInfo.Size(), changedInfo.Size())
	}
}
