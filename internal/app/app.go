package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/server"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
	"github.com/coder/websocket"
)

type Options struct {
	Build       string
	Commit      string
	NoMigrate   bool
	NoLock      bool
	NoScheduler bool
	Logger      *slog.Logger
	Mailer      mailer.Mailer // Optional override (primarily for tests)
}

// App owns the initialized runtime services for either standalone desktop or sharing server mode.
type App struct {
	cfg             config.Config
	store           *store.Store
	auth            *auth.Service
	audit           *audit.Service
	mailer          mailer.Mailer
	jobs            *jobs.Runner
	view            *view.Renderer
	server          *server.Server
	metrics         *metrics.Registry
	logger          *slog.Logger
	ownerPrincipal  *auth.Principal
	ownerWorkspace  *store.Workspace
	defaultHomePath string

	jobsCancel context.CancelFunc
	closeOnce  sync.Once
}

// NewStandaloneApp boots Metis in zero-port in-process standalone mode, auto-bootstrapping
// the local Owner + workspace and exposing an http.Handler without opening any TCP ports.
func NewStandaloneApp(ctx context.Context, cfg config.Config, opts Options) (*App, error) {
	cfg.Mode = config.ModeStandalone
	if cfg.SecretKey == "" && cfg.DataDir != "" {
		k, err := ensureLocalSecretKey(cfg.DataDir)
		if err != nil {
			return nil, fmt.Errorf("local secret key: %w", err)
		}
		cfg.SecretKey = k
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid standalone config: %w", err)
	}
	return newApp(ctx, cfg, opts, true)
}

func ensureLocalSecretKey(dataDir string) (string, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(filepath.Clean(dataDir), "secret.key")
	if b, err := os.ReadFile(path); err == nil { // #nosec G304 -- secret.key lives inside operator/desktop configured dataDir
		if key := strings.TrimSpace(string(b)); len(key) >= 32 {
			return key, nil
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	key := hex.EncodeToString(buf)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- secret.key lives inside operator/desktop configured dataDir
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			if b, rerr := os.ReadFile(path); rerr == nil { // #nosec G304 -- secret.key lives inside operator/desktop configured dataDir
				if existing := strings.TrimSpace(string(b)); len(existing) >= 32 {
					return existing, nil
				}
			}
		}
		return "", err
	}
	_, werr := f.WriteString(key + "\n")
	cerr := f.Close()
	if werr != nil {
		return "", werr
	}
	if cerr != nil {
		return "", cerr
	}
	return key, nil
}

// NewServerApp boots Metis in multi-user sharing server mode.
func NewServerApp(ctx context.Context, cfg config.Config, opts Options) (*App, error) {
	cfg.Mode = config.ModeServer
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid server config: %w", err)
	}
	return newApp(ctx, cfg, opts, false)
}

func newApp(ctx context.Context, cfg config.Config, opts Options, standalone bool) (*App, error) {
	logger := opts.Logger
	if logger == nil {
		level := slog.LevelInfo
		switch cfg.LogLevel {
		case "debug":
			level = slog.LevelDebug
		case "warn":
			level = slog.LevelWarn
		case "error":
			level = slog.LevelError
		}
		logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	}

	build := opts.Build
	if build == "" {
		build = "dev"
	}
	commit := opts.Commit
	if commit == "" {
		commit = "unknown"
	}

	reg := metrics.DefaultRegistry
	reg.SetGaugeWithLabels("metis_build_info", metrics.Labels{"version": build, "commit": commit}, 1)

	st, err := store.Open(ctx, cfg.DataDir, cfg.DBPath(), store.Options{NoMigrate: opts.NoMigrate, NoLock: opts.NoLock, ReadDBURL: cfg.DBReadURL})
	if err != nil {
		return nil, fmt.Errorf("store open: %w", err)
	}

	var hub *realtime.Hub
	cleanup := true
	defer func() {
		if cleanup {
			if hub != nil {
				_ = hub.Close()
				_ = hub.Broker().Close()
			}
			_ = st.Close()
		}
	}()

	if err := st.VerifyFTS5(ctx); err != nil {
		return nil, fmt.Errorf("fts5 check: %w", err)
	}

	m := opts.Mailer
	if m == nil {
		m, err = mailer.NewFromConfigWithTLS(cfg.Mailer, cfg.SMTPAddr, cfg.SMTPFrom, cfg.SMTPUsername, cfg.SMTPPassword, cfg.SMTPTLS)
		if err != nil {
			return nil, fmt.Errorf("mailer init: %w", err)
		}
	}

	auditSvc := audit.NewService(st)
	authSvc := auth.NewService(st, auth.Config{
		SecretKey:   []byte(cfg.SecretKey),
		BaseURL:     cfg.BaseURL,
		Dev:         cfg.Dev,
		AbsoluteTTL: cfg.SessionAbsolute,
		IdleTTL:     cfg.SessionIdle,
	})

	var blobSvc *blob.Service
	if cfg.DataDir != "" {
		var bs *blob.Store
		var berr error
		if cfg.BlobBackend == "s3" {
			s3b, s3err := blob.NewS3Backend(blob.S3Config{
				Endpoint:  cfg.BlobS3Endpoint,
				Bucket:    cfg.BlobS3Bucket,
				Region:    cfg.BlobS3Region,
				AccessKey: cfg.BlobS3AccessKey,
				SecretKey: cfg.BlobS3SecretKey,
				Prefix:    cfg.BlobS3Prefix,
				PathStyle: cfg.BlobS3PathStyle,
			})
			if s3err != nil {
				return nil, fmt.Errorf("s3 blob backend init: %w", s3err)
			}
			if berr := s3b.EnsureBucket(ctx); berr != nil {
				return nil, fmt.Errorf("s3 ensure bucket %q: %w", cfg.BlobS3Bucket, berr)
			}
			bs, berr = blob.NewStoreWithBackend(cfg.DataDir, s3b, cfg.MaxUploadBytes, cfg.WorkspaceQuotaBytes)
		} else {
			bs, berr = blob.NewStore(cfg.DataDir, cfg.MaxUploadBytes, cfg.WorkspaceQuotaBytes)
		}
		if berr != nil {
			return nil, fmt.Errorf("blob store init: %w", berr)
		}
		blobSvc = blob.NewService(st, bs, time.Now)
	}

	backupKey := cfg.BackupEncryptionKey
	if backupKey == "" {
		backupKey = cfg.SecretKey
	}
	jobOpts := jobs.Options{
		Workers:            jobs.DefaultWorkers,
		BackupDir:          filepath.Join(cfg.DataDir, "backups"),
		BackupTarget:       cfg.BackupTarget,
		BackupKey:          backupKey,
		BackupAgeRecipient: cfg.BackupAgeRecipient,
		ExportDir:          filepath.Join(cfg.DataDir, "exports"),
		SessionIdleTTL:     cfg.SessionIdle,
		Blobs:              blobSvc,
		EnableScheduler:    !opts.NoScheduler,
	}
	if standalone {
		policy := store.DesktopRetentionPolicy
		jobOpts.RetentionPolicy = &policy
		jobOpts.BackupInterval = 1 * time.Hour
	}
	runner := jobs.NewRunner(st, m, jobOpts)

	renderer, err := view.NewRenderer(build)
	if err != nil {
		return nil, fmt.Errorf("view renderer init: %w", err)
	}

	var standaloneOwner *auth.Principal
	var ownerWS *store.Workspace
	defaultHomePath := "/"
	if standalone {
		ownerUser, ws, err := st.EnsureStandaloneOwner(ctx, "local@metis.local", "", "Local Owner")
		if err != nil {
			return nil, fmt.Errorf("bootstrap standalone owner: %w", err)
		}
		p := auth.StandalonePrincipal(ownerUser.ID, ownerUser.Email, ownerUser.DisplayName, ws.ID)
		standaloneOwner = &p
		ownerWS = &ws
		if ws.Slug != "" {
			defaultHomePath = "/w/" + ws.Slug + "/home"
		}
	}

	if strings.TrimSpace(cfg.ValkeyAddr) != "" {
		vkBroker, berr := realtime.NewValkeyBroker(realtime.ValkeyConfig{
			Addr:     cfg.ValkeyAddr,
			Password: cfg.ValkeyPassword,
			DB:       cfg.ValkeyDB,
			TLS:      cfg.ValkeyTLS,
		})
		if berr != nil {
			return nil, fmt.Errorf("valkey broker init: %w", berr)
		}
		hub = realtime.NewHubWithOptions(realtime.HubOptions{
			Broker:  vkBroker,
			Metrics: reg,
		})
	}

	var pageSvc *page.Service
	if standalone {
		lm := page.NewLeaseManager(st, time.Now)
		lm.SetSkipSQLPersist(true)
		pageSvc = page.NewService(st, lm)
	}

	srv, err := server.New(server.Deps{
		Config:          cfg,
		Store:           st,
		Auth:            authSvc,
		Audit:           auditSvc,
		View:            renderer,
		Jobs:            runner,
		Mailer:          m,
		Metrics:         reg,
		Logger:          logger,
		Build:           build,
		Page:            pageSvc,
		Blob:            blobSvc,
		Hub:             hub,
		StandaloneOwner: standaloneOwner,
	})
	if err != nil {
		return nil, fmt.Errorf("server init: %w", err)
	}

	var jobsCancel context.CancelFunc
	if !opts.NoScheduler {
		var jobsCtx context.Context
		jobsCtx, jobsCancel = context.WithCancel(context.Background())
		runner.Start(jobsCtx)
		srv.StartVisitTracker(jobsCtx)
		go func() {
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-jobsCtx.Done():
					return
				case <-ticker.C:
					srv.SweepRealtime(jobsCtx)
				}
			}
		}()
	}

	cleanup = false
	return &App{
		cfg:             cfg,
		store:           st,
		auth:            authSvc,
		audit:           auditSvc,
		mailer:          m,
		jobs:            runner,
		view:            renderer,
		server:          srv,
		metrics:         reg,
		logger:          logger,
		ownerPrincipal:  standaloneOwner,
		ownerWorkspace:  ownerWS,
		defaultHomePath: defaultHomePath,
		jobsCancel:      jobsCancel,
	}, nil
}

func (a *App) Config() config.Config            { return a.cfg }
func (a *App) Store() *store.Store              { return a.store }
func (a *App) Auth() *auth.Service              { return a.auth }
func (a *App) Audit() *audit.Service            { return a.audit }
func (a *App) Jobs() *jobs.Runner               { return a.jobs }
func (a *App) Mailer() mailer.Mailer            { return a.mailer }
func (a *App) Metrics() *metrics.Registry       { return a.metrics }
func (a *App) Handler() http.Handler            { return a.server.Handler() }
func (a *App) AdminHandler() http.Handler       { return a.server.AdminHandler() }
func (a *App) Server() *server.Server           { return a.server }
func (a *App) Hub() *realtime.Hub               { return a.server.Hub() }
func (a *App) OwnerPrincipal() *auth.Principal  { return a.ownerPrincipal }
func (a *App) OwnerWorkspace() *store.Workspace { return a.ownerWorkspace }

// VerifyStandaloneCSRFToken verifies a desktop bridge CSRF token in standalone mode (zero cookie dependency).
func (a *App) VerifyStandaloneCSRFToken(token string) bool {
	if a == nil || a.server == nil || a.ownerPrincipal == nil || !a.ownerPrincipal.IsStandalone {
		return false
	}
	return a.server.VerifyStandaloneCSRFToken(a.ownerPrincipal.UserID, token)
}

// DialRemoteWS opens an authenticated WebSocket stream to a connected federated server
// on behalf of the standalone desktop owner.
func (a *App) DialRemoteWS(ctx context.Context, connID, workspaceID string, since int64) (*websocket.Conn, error) {
	if a == nil || a.server == nil || a.ownerPrincipal == nil || a.ownerPrincipal.UserID == "" {
		return nil, errors.New("standalone app is unavailable")
	}
	return a.server.DialRemoteWSForUser(ctx, a.ownerPrincipal.UserID, connID, workspaceID, since)
}

// DefaultHomePath returns the default workspace home route populated for standalone mode
// (e.g. "/w/<slug>/home"), or "/" when no standalone workspace is bootstrapped.
func (a *App) DefaultHomePath() string {
	if a == nil {
		return "/"
	}
	if a.ownerWorkspace != nil && a.ownerWorkspace.Slug != "" {
		return "/w/" + a.ownerWorkspace.Slug + "/home"
	}
	if a.defaultHomePath != "" {
		return a.defaultHomePath
	}
	return "/"
}

// ResumeHomePath returns the last visited local or federated workspace home route
// for the standalone desktop owner, falling back to DefaultHomePath when unset or invalid.
func (a *App) ResumeHomePath(ctx context.Context) string {
	if a == nil {
		return "/"
	}
	if a.ownerPrincipal != nil && a.store != nil && a.ownerPrincipal.UserID != "" {
		if ctx == nil {
			ctx = context.Background()
		}
		prefs, err := a.store.GetUserPreferences(ctx, a.ownerPrincipal.UserID)
		if err == nil {
			if prefs.LastWorkspaceConnID != "" {
				if ids.IsValid(prefs.LastWorkspaceConnID) && store.IsValidWorkspaceSlugSegment(prefs.LastWorkspaceSlug) {
					if _, rerr := a.store.GetRemoteConnection(ctx, a.ownerPrincipal.UserID, prefs.LastWorkspaceConnID); rerr == nil {
						return "/r/" + prefs.LastWorkspaceConnID + "/w/" + prefs.LastWorkspaceSlug + "/home"
					}
				}
				return a.DefaultHomePath()
			}
			if prefs.LastWorkspaceSlug != "" && store.IsValidWorkspaceSlugSegment(prefs.LastWorkspaceSlug) {
				if workspaces, werr := a.store.ListUserWorkspaces(ctx, a.ownerPrincipal.UserID); werr == nil {
					for _, ws := range workspaces {
						if ws.Slug == prefs.LastWorkspaceSlug {
							return "/w/" + ws.Slug + "/home"
						}
					}
				}
			}
		}
	}
	return a.DefaultHomePath()
}

// RegisterLocalRealtimeSink attaches an in-process event callback (e.g. Wails v3 app.Event.Emit)
// delivering all realtime frames on the "metis:realtime" event channel with zero TCP ports.
func (a *App) RegisterLocalRealtimeSink(emit func(event string, payload any)) func() {
	if a.server == nil || a.server.Hub() == nil || emit == nil {
		return func() {}
	}
	wsID, userID := "", ""
	if a.ownerWorkspace != nil {
		wsID = a.ownerWorkspace.ID
	}
	if a.ownerPrincipal != nil {
		userID = a.ownerPrincipal.UserID
	}
	return a.server.Hub().RegisterLocalSink(wsID, userID, func(_ string, payload any) {
		emit("metis:realtime", payload)
	})
}

// Close gracefully closes the realtime hub, stops background job workers,
// checkpoints the WAL, and closes the store.
func (a *App) Close(ctx context.Context) error {
	var closeErr error
	a.closeOnce.Do(func() {
		if a.server != nil && a.server.Hub() != nil {
			_ = a.server.Hub().Close()
			if b := a.server.Hub().Broker(); b != nil {
				_ = b.Close()
			}
		}
		if a.jobsCancel != nil {
			a.jobsCancel()
		}
		if a.jobs != nil {
			a.jobs.Stop()
		}
		if a.server != nil {
			_ = a.server.Close(ctx)
		}
		if a.store != nil {
			_ = a.store.CheckpointWAL(ctx)
			closeErr = a.store.Close()
		}
	})
	return closeErr
}

// Run starts the HTTP and admin listeners for server mode, blocks until ctx is canceled,
// and performs a graceful 10s HTTP drain followed by job shutdown and WAL checkpoint.
func (a *App) Run(ctx context.Context) error {
	if a.cfg.Mode == config.ModeStandalone {
		return errors.New("standalone app does not bind TCP listeners; use Handler() in-process")
	}

	appLn, err := net.Listen("tcp", a.cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen app addr %s: %w", a.cfg.Addr, err)
	}
	adminLn, err := net.Listen("tcp", a.cfg.AdminAddr)
	if err != nil {
		_ = appLn.Close()
		return fmt.Errorf("listen admin addr %s: %w", a.cfg.AdminAddr, err)
	}

	return a.ServeListeners(ctx, appLn, adminLn)
}

// ServeListeners serves HTTP on pre-bound app and admin listeners until ctx is canceled.
func (a *App) ServeListeners(ctx context.Context, appLn, adminLn net.Listener) error {
	appSrv := &http.Server{
		Handler:           a.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	adminSrv := &http.Server{
		Handler:           a.AdminHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		a.logger.Info("metis server listening", "addr", appLn.Addr().String(), "mode", a.cfg.Mode)
		if err := appSrv.Serve(appLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("app server: %w", err)
		}
	}()
	go func() {
		a.logger.Info("metis admin listening", "addr", adminLn.Addr().String())
		if err := adminSrv.Serve(adminLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("admin server: %w", err)
		}
	}()

	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-errCh:
		serveErr = err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_ = appSrv.Shutdown(shutdownCtx)
	_ = adminSrv.Shutdown(shutdownCtx)

	if err := a.Close(shutdownCtx); err != nil && serveErr == nil {
		serveErr = err
	}
	return serveErr
}
