package server

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/comment"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/mcpserver"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/notify"
	"git.packden.us/crueber/metis/internal/oidc"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/search"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

// Deps holds all dependencies required to construct a Server.
type Deps struct {
	Config   config.Config
	Store    *store.Store
	Auth     *auth.Service
	Audit    *audit.Service
	View     *view.Renderer
	Jobs     *jobs.Pool
	Mailer   mailer.Mailer
	Metrics  *metrics.Registry
	Logger   *slog.Logger
	Build    string
	Now      func() time.Time
	Page     *page.Service
	DBView   *dbview.Service
	Comment  *comment.Service
	Search   *search.Service
	Blob     *blob.Service
	Notify   *notify.Service
	ACLCache *acl.Cache
	Hub      *realtime.Hub
	OIDC     *oidc.Provider
	// StandaloneOwner is non-nil ONLY when constructed by cmd/metis-desktop (zero-port Wails v3 in-process mode).
	StandaloneOwner *auth.Principal
}

// Server serves the Metis HTTP application and isolated admin metrics/pprof endpoints.
type Server struct {
	deps           Deps
	mux            *http.ServeMux
	handler        http.Handler
	adminHandler   http.Handler
	routes         []registeredRoute
	static         map[string]staticAsset
	plugins        []block.PluginManifest
	pluginsByType  map[string]block.PluginManifest
	pluginDirs     map[string]string
	secretKey      []byte
	metrics        *metrics.Registry
	logger         *slog.Logger
	build          string
	nowFn          func() time.Time
	pageSvc        *page.Service
	dbViewSvc      *dbview.Service
	commentSvc     *comment.Service
	searchSvc      *search.Service
	blobSvc        *blob.Service
	notifySvc      *notify.Service
	aclCache       *acl.Cache
	hub            *realtime.Hub
	mcpSrv         *mcpserver.Server
	mcpHTTP        http.Handler
	oidcMu         sync.Mutex
	oidcProv       *oidc.Provider
	exportsMu      sync.Mutex
	exports        map[string]storedExport
	maxExportBytes int64
	activeExports  int32
	renderRevMu    sync.RWMutex
	renderRev      map[string]uint64
	visitTracker   *visitTracker
}

// New constructs a Server, registers all D0 routes through the deny-by-default capability guard,
// and prepares both Handler() and AdminHandler().
func New(deps Deps) (*Server, error) {
	if deps.Store == nil {
		return nil, errors.New("server: Store dependency is required")
	}
	if deps.Auth == nil {
		return nil, errors.New("server: Auth dependency is required")
	}
	if deps.View == nil {
		return nil, errors.New("server: View dependency is required")
	}

	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	reg := deps.Metrics
	if reg == nil {
		reg = metrics.DefaultRegistry
	}
	build := deps.Build
	if build == "" {
		build = "dev"
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	secretKey := []byte(deps.Config.SecretKey)
	if len(secretKey) == 0 {
		if deps.Config.Dev || deps.StandaloneOwner != nil {
			secretKey = make([]byte, 32)
			_, _ = rand.Read(secretKey)
		} else {
			return nil, errors.New("server: SecretKey is required in server mode")
		}
	}

	assets, err := loadStaticAssets()
	if err != nil {
		return nil, err
	}
	plugins, pluginsByType, pluginDirs := loadBlockPlugins(deps.Config.DataDir, logger)

	pageSvc := deps.Page
	if pageSvc == nil {
		lm := page.NewLeaseManager(deps.Store, nowFn)
		if deps.StandaloneOwner != nil {
			lm.SetSkipSQLPersist(true)
			lm.SetDisabled(true)
		}
		pageSvc = page.NewService(deps.Store, lm)
	}
	dbViewSvc := deps.DBView
	if dbViewSvc == nil {
		dbViewSvc = dbview.NewService(deps.Store)
		dbViewSvc.Now = nowFn
	}
	commentSvc := deps.Comment
	if commentSvc == nil {
		commentSvc = comment.NewService(deps.Store)
		commentSvc.Now = nowFn
	}
	searchSvc := deps.Search
	if searchSvc == nil {
		searchSvc = search.NewService(deps.Store)
		searchSvc.Now = nowFn
	}
	aclCache := deps.ACLCache
	if aclCache == nil {
		aclCache = acl.NewCache(acl.DefaultCacheCapacity, acl.DefaultCacheTTL, nowFn)
	}
	notifySvc := deps.Notify
	if notifySvc == nil {
		notifySvc = notify.NewService(deps.Store, nowFn)
	}
	blobSvc := deps.Blob
	if blobSvc == nil && deps.Config.DataDir != "" {
		bs, berr := blob.NewStore(deps.Config.DataDir, deps.Config.MaxUploadBytes, deps.Config.WorkspaceQuotaBytes)
		if berr != nil {
			return nil, berr
		}
		blobSvc = blob.NewService(deps.Store, bs, nowFn)
	}

	s := &Server{
		deps:          deps,
		mux:           http.NewServeMux(),
		static:        assets,
		plugins:       plugins,
		pluginsByType: pluginsByType,
		pluginDirs:    pluginDirs,
		secretKey:     secretKey,
		metrics:       reg,
		logger:        logger,
		build:         build,
		nowFn:         nowFn,
		pageSvc:       pageSvc,
		dbViewSvc:     dbViewSvc,
		commentSvc:    commentSvc,
		searchSvc:     searchSvc,
		blobSvc:       blobSvc,
		notifySvc:     notifySvc,
		aclCache:      aclCache,
		oidcProv:      deps.OIDC,
		exports:       make(map[string]storedExport),
		renderRev:     make(map[string]uint64),
		visitTracker:  newVisitTracker(deps.Store.RecordPageVisitsBatch, logger),
	}

	var allowedOrigins []string
	if deps.Config.BaseURL != "" {
		allowedOrigins = []string{deps.Config.BaseURL}
	}
	hubOpts := realtime.HubOptions{
		Tickets:         realtime.NewTicketManager(secretKey, nowFn),
		AllowedOrigins:  allowedOrigins,
		AuthorizeTopic:  s.authorizeRealtimeTopic,
		ValidateSession: s.validateRealtimeSession,
		TopicVersion:    s.realtimeTopicVersion,
		LookupUser: func(ctx context.Context, userID string) realtime.UserRef {
			u, err := deps.Store.GetUserByID(ctx, userID)
			if err != nil {
				return realtime.UserRef{ID: userID}
			}
			return realtime.UserRef{ID: u.ID, Name: u.DisplayName, Color: u.AvatarColor}
		},
		Now:     nowFn,
		Metrics: reg,
	}
	hub := deps.Hub
	if hub == nil {
		hub = realtime.NewHub(hubOpts)
	} else {
		hub.AttachServerDefaults(hubOpts)
	}
	s.hub = hub
	if s.commentSvc != nil && s.commentSvc.CanView == nil {
		s.commentSvc.CanView = s.canUserViewPage
	}
	if s.pageSvc != nil && s.pageSvc.Leases() != nil && s.hub != nil {
		if !s.pageSvc.Leases().Disabled() && s.hub.Broker() != nil {
			s.pageSvc.Leases().SetBrokerIfUnset(s.hub.Broker())
		}
		s.pageSvc.Leases().SetOnExpire(func(l page.Lease) {
			s.hub.PublishLeaseForConn(l.WorkspaceID, "page:"+l.PageID, l.BlockID, l.Field, realtime.UserRef{ID: l.HolderID, Name: l.HolderName}, l.ConnID, l.ExpiresAt, "expired")
		})
		s.hub.SetOnDisconnect(func(userID, clientID string) {
			if s.pageSvc == nil || s.pageSvc.Leases() == nil || s.pageSvc.Leases().Disabled() {
				return
			}
			released := s.pageSvc.Leases().ReleaseByConn(context.Background(), userID, clientID)
			for _, l := range released {
				s.hub.PublishLeaseForConn(l.WorkspaceID, "page:"+l.PageID, l.BlockID, l.Field, realtime.UserRef{ID: l.HolderID, Name: l.HolderName}, l.ConnID, s.nowFn().UTC(), "released")
			}
		})
	}

	reg.SetGaugeWithLabels("metis_build_info", metrics.Labels{"version": build}, 1)

	mcpSrv, err := mcpserver.New(&serverMCPBackend{s: s}, mcpserver.Config{Version: build})
	if err != nil {
		return nil, err
	}
	s.mcpSrv = mcpSrv
	s.mcpHTTP = mcpSrv.StreamableHTTPHandler()

	if err := s.registerRoutes(); err != nil {
		return nil, err
	}

	var core http.Handler = s.notFoundHandler(s.mux)
	if deps.StandaloneOwner != nil {
		core = auth.StandaloneMiddleware(*deps.StandaloneOwner)(core)
	} else {
		core = deps.Auth.SessionMiddleware(s.bearerAuthMiddleware(s.bearerScopeMiddleware(core)))
	}
	s.handler = s.withMiddleware(core)
	s.adminHandler = s.buildAdminHandler()
	return s, nil
}

// MCPServer exposes the configured ACL-enforced MCP server for stdio or custom transports.
func (s *Server) MCPServer() *mcpserver.Server {
	return s.mcpSrv
}

// invalidatePageRender bumps a page's ETag render generation without altering block OCC page.version.
func (s *Server) invalidatePageRender(pageID string) uint64 {
	if pageID == "" {
		return 0
	}
	s.renderRevMu.Lock()
	defer s.renderRevMu.Unlock()
	s.renderRev[pageID]++
	return s.renderRev[pageID]
}

// SweepRealtime expires stale block leases, presence entries, revoked WebSocket sessions, expired exports, and pending page visits.
func (s *Server) SweepRealtime(ctx context.Context) {
	if s.pageSvc != nil && s.pageSvc.Leases() != nil {
		s.pageSvc.Leases().SweepExpired(ctx)
	}
	if s.hub != nil {
		s.hub.SweepExpiredPresence()
		s.hub.ValidateActiveSessions(ctx)
	}
	s.CleanupExpiredExports(s.nowFn().UTC())
	if err := s.FlushPageVisits(ctx); err != nil && !errors.Is(err, context.Canceled) && s.logger != nil {
		s.logger.Warn("sweep page visits flush failed", "error", err)
	}
}

// StartVisitTracker launches periodic background flushing for coalesced page visits.
func (s *Server) StartVisitTracker(ctx context.Context) {
	if s == nil || s.visitTracker == nil {
		return
	}
	s.visitTracker.Start(ctx)
}

// FlushPageVisits flushes all currently buffered page visits to the store.
func (s *Server) FlushPageVisits(ctx context.Context) error {
	if s == nil || s.visitTracker == nil {
		return nil
	}
	return s.visitTracker.Flush(ctx)
}

// Close stops background server helpers and flushes pending page visits.
func (s *Server) Close(ctx context.Context) error {
	if s == nil || s.visitTracker == nil {
		return nil
	}
	return s.visitTracker.Close(ctx)
}

func (s *Server) recordPageVisitAsync(userID, workspaceID, pageID string, visitedAt time.Time) {
	if s == nil || s.visitTracker == nil {
		return
	}
	s.visitTracker.Record(store.PageVisit{
		UserID:      userID,
		WorkspaceID: workspaceID,
		PageID:      pageID,
		VisitedAt:   visitedAt,
	})
}

func (s *Server) flushUserPageVisits(ctx context.Context, userID string) error {
	if s == nil || s.visitTracker == nil {
		return nil
	}
	return s.visitTracker.FlushUser(ctx, userID)
}

// Hub returns the realtime Hub attached to this Server.
func (s *Server) Hub() *realtime.Hub {
	return s.hub
}

// Handler returns the main application http.Handler (used by both HTTP listener and Wails AssetOptions.Handler).
func (s *Server) Handler() http.Handler {
	return s.handler
}

// AdminHandler returns the isolated admin http.Handler exposing /metrics and /debug/pprof (127.0.0.1:9090 only).
func (s *Server) AdminHandler() http.Handler {
	return s.adminHandler
}

type notFoundInterceptWriter struct {
	w              http.ResponseWriter
	intercepted404 bool
	wroteHeader    bool
}

func (n *notFoundInterceptWriter) Header() http.Header {
	return n.w.Header()
}

func (n *notFoundInterceptWriter) WriteHeader(code int) {
	if n.wroteHeader {
		return
	}
	n.wroteHeader = true
	if code == http.StatusNotFound {
		n.intercepted404 = true
		return
	}
	n.w.WriteHeader(code)
}

func (n *notFoundInterceptWriter) Write(p []byte) (int, error) {
	if !n.wroteHeader {
		n.WriteHeader(http.StatusOK)
	}
	if n.intercepted404 {
		return len(p), nil
	}
	return n.w.Write(p)
}

func (s *Server) notFoundHandler(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		iw := &notFoundInterceptWriter{w: w}
		mux.ServeHTTP(iw, r)
		if iw.intercepted404 {
			w.Header().Del("Content-Type")
			s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "The requested page could not be found.", false)
		}
	})
}
