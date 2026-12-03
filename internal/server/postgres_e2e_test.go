package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func TestPostgresEndToEndOIDCHTTPJobsSearchAndReadyz(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("METIS_TEST_PG_DSN"))
	if baseDSN == "" {
		t.Skip("METIS_TEST_PG_DSN is not set")
	}

	ctx := context.Background()
	schemaName := "server_e2e_" + strings.ToLower(strings.ReplaceAll(ids.New()[:8], "-", ""))

	adminStore, err := store.Open(ctx, "", baseDSN, store.Options{NoMigrate: true})
	if err != nil {
		t.Fatalf("open pg admin store: %v", err)
	}
	defer adminStore.Close()
	if _, err := adminStore.Writer().ExecContext(ctx, "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE; CREATE SCHEMA "+schemaName+";"); err != nil {
		t.Fatalf("create isolated schema %s: %v", schemaName, err)
	}
	t.Cleanup(func() {
		_, _ = adminStore.Writer().ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE;")
	})

	parsed, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("parse pg dsn: %v", err)
	}
	q := parsed.Query()
	q.Set("search_path", schemaName)
	parsed.RawQuery = q.Encode()
	pgDSN := parsed.String()

	// 1. Concurrent store.Open across 4 goroutines must serialize migrations via pg_advisory_lock.
	var openWG sync.WaitGroup
	openErrs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		openWG.Add(1)
		go func() {
			defer openWG.Done()
			st, oerr := store.Open(ctx, "", pgDSN, store.Options{NoLock: true})
			if oerr != nil {
				openErrs <- oerr
				return
			}
			_ = st.Close()
		}()
	}
	openWG.Wait()
	close(openErrs)
	for oerr := range openErrs {
		t.Fatalf("concurrent store.Open on Postgres failed: %v", oerr)
	}

	st, err := store.Open(ctx, t.TempDir(), pgDSN, store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("store.Open Postgres: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	nowFn := func() time.Time { return now }
	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeServer
	cfg.DataDir = t.TempDir()
	cfg.DBURL = pgDSN
	cfg.BaseURL = "https://metis.example.com"
	cfg.SecretKey = "0123456789abcdef0123456789abcdef"
	cfg.Mailer = "console"

	authSvc := auth.NewService(st, auth.Config{
		SecretKey: []byte(cfg.SecretKey),
		BaseURL:   cfg.BaseURL,
		Now:       nowFn,
	})
	rend, err := view.NewRenderer("pg-e2e-test")
	if err != nil {
		t.Fatal(err)
	}
	logBuf := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cm := mailer.NewConsoleMailer()

	srv, err := New(Deps{
		Config:  cfg,
		Store:   st,
		Auth:    authSvc,
		Audit:   audit.NewService(st),
		View:    rend,
		Jobs:    jobs.NewPool(st, cm, jobs.Options{Clock: nowFn}),
		Mailer:  cm,
		Metrics: metrics.NewRegistry(),
		Logger:  logger,
		Build:   "pg-e2e-test",
		Now:     nowFn,
	})
	if err != nil {
		t.Fatalf("server.New Postgres: %v", err)
	}

	env := &testEnv{
		store:  st,
		auth:   authSvc,
		server: srv,
		logBuf: logBuf,
		logger: logger,
		now:    now,
	}

	// 2. Full OIDC login roundtrip -> UpsertOIDCUser -> ListUserWorkspaces -> CreateWorkspace -> CreateSession -> GetSessionAndUser.
	base := "https://metis.example.com"
	idp := newMockPassageDynamic(t)
	idp.configureEnv(t, env, base)
	idp.sub, idp.email, idp.name, idp.groups = "pg-oidc-sub-1", "pg-user@example.org", "PG User", []string{"metis_admin"}

	recOIDC := oidcRoundTrip(t, env, idp, base, "")
	if recOIDC.Code != http.StatusSeeOther || recOIDC.Header().Get("Location") != "/" {
		t.Fatalf("Postgres OIDC callback expected 303 /, got %d loc=%q body=%s logs=%s",
			recOIDC.Code, recOIDC.Header().Get("Location"), recOIDC.Body.String(), logBuf.String())
	}
	cookies := recOIDC.Result().Cookies()
	sessCookie := cookieByName(cookies, auth.SessionCookieName)
	csrfCookie := cookieByName(cookies, auth.CSRFCookieName)
	if sessCookie == nil || csrfCookie == nil {
		t.Fatalf("expected session and csrf cookies after Postgres OIDC login, got %+v", cookies)
	}

	// 3. Authenticated workspace home & page render on Postgres.
	reqRoot := httptest.NewRequest(http.MethodGet, base+"/", nil)
	reqRoot.AddCookie(sessCookie)
	recRoot := env.serve(reqRoot)
	if recRoot.Code != http.StatusSeeOther || !strings.Contains(recRoot.Header().Get("Location"), "/home") {
		t.Fatalf("GET / expected redirect to /w/<slug>/home, got %d loc=%q", recRoot.Code, recRoot.Header().Get("Location"))
	}
	homeLoc := recRoot.Header().Get("Location")
	reqHome := httptest.NewRequest(http.MethodGet, base+homeLoc, nil)
	reqHome.AddCookie(sessCookie)
	recHome := env.serve(reqHome)
	if recHome.Code != http.StatusOK {
		t.Fatalf("GET %s expected 200 on Postgres, got %d body=%s", homeLoc, recHome.Code, recHome.Body.String())
	}

	u, err := st.GetUserByOIDC(ctx, idp.srv.URL, "pg-oidc-sub-1")
	if err != nil {
		t.Fatalf("GetUserByOIDC: %v", err)
	}
	wss, err := st.ListUserWorkspaces(ctx, u.ID)
	if err != nil || len(wss) == 0 {
		t.Fatalf("ListUserWorkspaces: len=%d err=%v", len(wss), err)
	}
	ws := wss[0]

	// 4. Create page, write blocks, render page, query Postgres FTS search, create thread, verify audit chain.
	createPageBody, _ := json.Marshal(map[string]any{"workspace_id": ws.ID, "title": "PostgreSQL E2E Page"})
	recPage := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages", cookies, csrfCookie.Value, nil, createPageBody)
	if recPage.Code != http.StatusCreated {
		t.Fatalf("create page on Postgres got %d: %s", recPage.Code, recPage.Body.String())
	}
	var pageResp struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
		Page    struct {
			ID      string `json:"id"`
			Version int    `json:"version"`
		} `json:"page"`
	}
	_ = json.Unmarshal(recPage.Body.Bytes(), &pageResp)
	if pageResp.Page.ID == "" && pageResp.ID != "" {
		pageResp.Page.ID = pageResp.ID
		pageResp.Page.Version = pageResp.Version
	}
	if pageResp.Page.ID == "" {
		t.Fatalf("missing page ID in create page response: %s", recPage.Body.String())
	}

	blockID := ids.New()
	opBody, _ := json.Marshal(map[string]any{
		"base_version": pageResp.Page.Version,
		"atomic":       true,
		"client_id":    "pg-e2e",
		"ops": []map[string]any{
			{
				"op_id":    ids.New(),
				"kind":     "insert_block",
				"block_id": blockID,
				"type":     "paragraph",
				"props": map[string]any{
					"text": []map[string]any{
						{"t": "text", "v": "Distributed PostgreSQL Valkey observability"},
					},
				},
			},
		},
	})
	recOps := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pageResp.Page.ID+"/ops", cookies, csrfCookie.Value, map[string]string{"Idempotency-Key": ids.New()}, opBody)
	if recOps.Code != http.StatusOK {
		t.Fatalf("apply block ops on Postgres got %d: %s logs=%s", recOps.Code, recOps.Body.String(), logBuf.String())
	}

	reqPageView := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pageResp.Page.ID, nil)
	reqPageView.AddCookie(sessCookie)
	recPageView := env.serve(reqPageView)
	if recPageView.Code != http.StatusOK || !strings.Contains(recPageView.Body.String(), "PostgreSQL E2E Page") {
		t.Fatalf("GET page render on Postgres got %d", recPageView.Code)
	}

	searchResp, err := st.SearchWorkspaceFTS(ctx, store.SearchQuery{WorkspaceID: ws.ID, Query: "observability", Limit: 10})
	if err != nil || len(searchResp.Hits) == 0 {
		t.Fatalf("Postgres Search expected hit for 'observability', got len=%d err=%v", len(searchResp.Hits), err)
	}

	if _, err := st.CreateThread(ctx, ws.ID, pageResp.Page.ID, &blockID, `{}`, `[{"t":"text","v":"PG thread note"}]`, "PG thread note", u.ID, nil, now); err != nil {
		t.Fatalf("CreateThread on Postgres: %v", err)
	}
	if ok, err := st.VerifyAuditChain(ctx); err != nil || !ok {
		t.Fatalf("VerifyAuditChain on Postgres = (%t, %v), want (true, nil)", ok, err)
	}

	// 5. EnqueueSingletonJob deduplication + concurrent ClaimJob (FOR UPDATE SKIP LOCKED).
	_, created1, err := st.EnqueueSingletonJob(ctx, nil, jobs.KindPruneSessions, "{}", now, 3)
	if err != nil || !created1 {
		t.Fatalf("first EnqueueSingletonJob on PG = (%t, %v)", created1, err)
	}
	_, created2, err := st.EnqueueSingletonJob(ctx, nil, jobs.KindPruneSessions, "{}", now, 3)
	if err != nil || created2 {
		t.Fatalf("duplicate EnqueueSingletonJob on PG = (%t, %v), want (false, nil)", created2, err)
	}

	var claimWins atomic.Int32
	var claimWG sync.WaitGroup
	for i := 0; i < 2; i++ {
		claimWG.Add(1)
		workerName := "pg-worker-" + ids.New()[:6]
		go func() {
			defer claimWG.Done()
			if _, cerr := st.ClaimJob(ctx, workerName, jobs.KindPruneSessions, now, time.Minute); cerr == nil {
				claimWins.Add(1)
			}
		}()
	}
	claimWG.Wait()
	if claimWins.Load() != 1 {
		t.Fatalf("expected exactly 1 worker to claim singleton PG job via FOR UPDATE SKIP LOCKED, got %d", claimWins.Load())
	}

	// 6. DoctorVerify, Backup guard, and /readyz "search" probe on Postgres.
	doc, err := st.DoctorVerify(ctx)
	if err != nil || !doc.IntegrityOK || !doc.ChecksumsOK || !doc.FTS5OK || !doc.AuditChainOK {
		t.Fatalf("DoctorVerify on Postgres failed: doc=%+v err=%v", doc, err)
	}
	if _, err := st.Backup(ctx, t.TempDir()); !errors.Is(err, store.ErrBackupUnsupportedOnPostgres) {
		t.Fatalf("Store.Backup on Postgres = %v, want ErrBackupUnsupportedOnPostgres", err)
	}
	recReady := env.serve(httptest.NewRequest(http.MethodGet, base+"/readyz", nil))
	if recReady.Code != http.StatusOK {
		t.Fatalf("/readyz on Postgres got %d: %s", recReady.Code, recReady.Body.String())
	}
	var rz readyzResponse
	if err := json.Unmarshal(recReady.Body.Bytes(), &rz); err != nil {
		t.Fatal(err)
	}
	if rz.Checks["db"] != "ok" || rz.Checks["search"] != "ok" || rz.Checks["migrations"] != "ok" {
		t.Fatalf("unexpected Postgres /readyz checks: %+v", rz)
	}
}
