package app

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/store"
)

func TestStandaloneAppInProcessZeroPort(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()

	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeStandalone
	cfg.DataDir = tmpDir
	cfg.DBURL = filepath.Join(tmpDir, "metis.db")

	application, err := NewStandaloneApp(ctx, cfg, Options{
		Build:  "test-build",
		Commit: "deadbeef",
		Mailer: mailer.NewNoopMailer(),
	})
	if err != nil {
		t.Fatalf("NewStandaloneApp failed: %v", err)
	}
	defer application.Close(context.Background())

	if application.OwnerPrincipal() == nil || !application.OwnerPrincipal().IsStandalone {
		t.Fatalf("expected non-nil standalone owner principal, got %+v", application.OwnerPrincipal())
	}
	if application.OwnerWorkspace() == nil || application.OwnerWorkspace().Slug != "local" {
		t.Fatalf("expected bootstrapped local workspace, got %+v", application.OwnerWorkspace())
	}
	if got := application.DefaultHomePath(); got != "/w/local/home" {
		t.Fatalf("DefaultHomePath() = %q, want /w/local/home", got)
	}
	var nilApp *App
	if nilApp.VerifyStandaloneCSRFToken("anything") || application.VerifyStandaloneCSRFToken("") || application.VerifyStandaloneCSRFToken("forged") {
		t.Fatal("VerifyStandaloneCSRFToken accepted invalid/nil token")
	}

	h := application.Handler()
	homeRec := httptest.NewRecorder()
	h.ServeHTTP(homeRec, httptest.NewRequest(http.MethodGet, application.DefaultHomePath(), nil))
	if homeRec.Code == http.StatusOK {
		const pfx = `<meta name="csrf-token" content="`
		body := homeRec.Body.String()
		if idx := strings.Index(body, pfx); idx >= 0 {
			rest := body[idx+len(pfx):]
			if q := strings.IndexByte(rest, '"'); q > 0 {
				if !application.VerifyStandaloneCSRFToken(rest[:q]) {
					t.Fatal("VerifyStandaloneCSRFToken rejected valid standalone meta CSRF token")
				}
			}
		}
	}

	// Verify /healthz in-process
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("GET /healthz: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Verify /readyz in-process
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/readyz", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("GET /readyz: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Verify authenticated GET / works immediately with zero cookies
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusSeeOther {
		t.Errorf("GET /: expected 200 or 303 in standalone mode, got %d (%s)", rec.Code, rec.Body.String())
	}

	if application.Hub() == nil {
		t.Fatal("expected non-nil realtime Hub on standalone app")
	}

	// Verify Run() must refuse to open TCP listeners in standalone mode
	if err := application.Run(ctx); err == nil {
		t.Error("expected Run() to refuse binding TCP listeners in standalone mode")
	}
}

func TestServerAppLifecycleAndShutdown(t *testing.T) {
	tmpDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	appLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	adminLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		appLn.Close()
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeServer
	cfg.BaseURL = "http://" + appLn.Addr().String()
	cfg.DataDir = tmpDir
	cfg.DBURL = filepath.Join(tmpDir, "metis.db")
	cfg.SecretKey = "0123456789abcdef0123456789abcdef"
	cfg.Mailer = "console"
	cfg.Dev = true

	application, err := NewServerApp(ctx, cfg, Options{
		Build:  "test-server",
		Commit: "cafebabe",
	})
	if err != nil {
		appLn.Close()
		adminLn.Close()
		t.Fatalf("NewServerApp failed: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- application.ServeListeners(ctx, appLn, adminLn)
	}()

	// Probe /healthz on app listener
	resp, err := http.Get("http://" + appLn.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 from /healthz, got %d", resp.StatusCode)
	}

	// Probe /metrics on admin listener
	resp, err = http.Get("http://" + adminLn.Addr().String() + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics failed: %v", err)
	}
	var buf [4096]byte
	n, _ := resp.Body.Read(buf[:])
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(buf[:n]), "metis_build_info") {
		t.Errorf("expected metis_build_info in /metrics, status=%d body=%q", resp.StatusCode, string(buf[:n]))
	}

	// Cancel context and assert graceful shutdown completes promptly
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("ServeListeners returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for graceful server shutdown")
	}
}

func TestStandaloneSecretKeyPersistenceAndConcurrentNoLock(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()

	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeStandalone
	cfg.DataDir = tmpDir
	cfg.DBURL = filepath.Join(tmpDir, "metis.db")
	cfg.Mailer = "noop"

	app1, err := NewStandaloneApp(ctx, cfg, Options{
		Build:  "test-1",
		Mailer: mailer.NewNoopMailer(),
	})
	if err != nil {
		t.Fatalf("app1 NewStandaloneApp: %v", err)
	}
	defer app1.Close(context.Background())

	key1 := app1.Config().SecretKey
	if len(key1) < 32 {
		t.Fatalf("expected persisted local secret key, got len=%d", len(key1))
	}
	keyPath := filepath.Join(tmpDir, "secret.key")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat secret.key: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("secret.key permissions = %o, want 0600", perm)
	}

	// Open second concurrent standalone instance (as used by `metis mcp`) while app1 holds lock.
	app2, err := NewStandaloneApp(ctx, cfg, Options{
		Build:       "test-2",
		NoLock:      true,
		NoScheduler: true,
		Mailer:      mailer.NewNoopMailer(),
	})
	if err != nil {
		t.Fatalf("app2 NewStandaloneApp with NoLock/NoScheduler: %v", err)
	}
	defer app2.Close(context.Background())

	if got := app2.Config().SecretKey; got != key1 {
		t.Fatalf("app2 secret key mismatch: got %q, want %q", got, key1)
	}
	if app2.Server() == nil {
		t.Fatal("expected non-nil Server() on app2")
	}
}

func TestServerAppS3EnsureBucketStartup(t *testing.T) {
	ctx := context.Background()
	var headSeen, putSeen bool
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metis-test-bucket" {
			t.Fatalf("unexpected S3 request path: %s %s", r.Method, r.URL.Path)
		}
		switch r.Method {
		case http.MethodHead:
			headSeen = true
			w.WriteHeader(http.StatusNotFound)
		case http.MethodPut:
			putSeen = true
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer s3Srv.Close()

	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeServer
	cfg.BaseURL = "https://metis.example.com"
	cfg.DataDir = dir
	cfg.DBURL = filepath.Join(dir, "metis.db")
	cfg.SecretKey = "0123456789abcdef0123456789abcdef"
	cfg.Mailer = "console"
	cfg.Dev = true
	cfg.BlobBackend = "s3"
	cfg.BlobS3Endpoint = s3Srv.URL
	cfg.BlobS3Bucket = "metis-test-bucket"
	cfg.BlobS3Region = "us-east-1"
	cfg.BlobS3AccessKey = "ak"
	cfg.BlobS3SecretKey = "sk"
	cfg.BlobS3PathStyle = true

	application, err := NewServerApp(ctx, cfg, Options{NoScheduler: true})
	if err != nil {
		t.Fatalf("NewServerApp with S3 EnsureBucket failed: %v", err)
	}
	defer application.Close(context.Background())

	if !headSeen || !putSeen {
		t.Fatalf("expected HEAD and PUT bucket creation on startup, head=%v put=%v", headSeen, putSeen)
	}
}

func TestAppResumeHomePath(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	var nilApp *App
	if got := nilApp.ResumeHomePath(ctx); got != "/" {
		t.Fatalf("nilApp.ResumeHomePath() = %q, want /", got)
	}

	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeStandalone
	cfg.DataDir = tmpDir
	cfg.DBURL = filepath.Join(tmpDir, "metis.db")

	application, err := NewStandaloneApp(ctx, cfg, Options{
		Build:       "test-build",
		Commit:      "deadbeef",
		Mailer:      mailer.NewNoopMailer(),
		NoScheduler: true,
	})
	if err != nil {
		t.Fatalf("NewStandaloneApp failed: %v", err)
	}
	defer application.Close(context.Background())

	owner := application.OwnerPrincipal()
	st := application.Store()

	if got := application.ResumeHomePath(ctx); got != "/w/local/home" {
		t.Fatalf("initial ResumeHomePath() = %q, want /w/local/home", got)
	}

	if _, err := st.CreateWorkspaceWithKind(ctx, "work", "Work", owner.UserID, "shared"); err != nil {
		t.Fatalf("CreateWorkspaceWithKind(work): %v", err)
	}
	if err := st.SetLastWorkspace(ctx, owner.UserID, "", "work"); err != nil {
		t.Fatalf("SetLastWorkspace(local work): %v", err)
	}
	if got := application.ResumeHomePath(ctx); got != "/w/work/home" {
		t.Fatalf("local ResumeHomePath() = %q, want /w/work/home", got)
	}

	exp := time.Now().UTC().Add(time.Hour)
	conn, err := st.CreateRemoteConnection(ctx, store.RemoteConnection{
		UserID:         owner.UserID,
		Name:           "Team",
		ServerURL:      "https://notes.example.com",
		ClientID:       "cli-1",
		AccessTokenEnc: []byte("enc-acc"),
		ExpiresAt:      &exp,
	})
	if err != nil {
		t.Fatalf("CreateRemoteConnection: %v", err)
	}
	if err := st.SetLastWorkspace(ctx, owner.UserID, conn.ID, "team"); err != nil {
		t.Fatalf("SetLastWorkspace(remote): %v", err)
	}
	wantRemote := "/r/" + conn.ID + "/w/team/home"
	if got := application.ResumeHomePath(ctx); got != wantRemote {
		t.Fatalf("remote ResumeHomePath() = %q, want %q", got, wantRemote)
	}

	if err := st.DeleteRemoteConnection(ctx, owner.UserID, conn.ID); err != nil {
		t.Fatalf("DeleteRemoteConnection: %v", err)
	}
	if got := application.ResumeHomePath(ctx); got != "/w/local/home" {
		t.Fatalf("after deleting remote connection ResumeHomePath() = %q, want /w/local/home", got)
	}
}
