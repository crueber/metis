package server

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/updater"
	"git.packden.us/crueber/metis/internal/view"
)

// UpdaterConfig configures the local-only software updater routes on Server.
type UpdaterConfig struct {
	Kind             updater.Kind
	CurrentVersion   string
	ExePath          string
	APIBaseURL       string
	PubKeyOverride   string
	Getenv           func(string) string
	GOOS             string
	GOARCH           string
	AllowLoopbackFor bool
}

type updaterRuntime struct {
	mu            sync.Mutex
	applying      bool
	cfg           UpdaterConfig
	lastCheck     *updater.ReleaseInfo
	lastCheckedAt *time.Time
	applied       *updater.ApplyResult
}

var (
	updaterStatesMu sync.Mutex
	updaterStates   = make(map[*Server]*updaterRuntime)
)

func (s *Server) updaterState() *updaterRuntime {
	updaterStatesMu.Lock()
	defer updaterStatesMu.Unlock()
	st, ok := updaterStates[s]
	if !ok {
		st = &updaterRuntime{}
		updaterStates[s] = st
	}
	return st
}

// SetUpdaterConfig overrides updater options (such as desktop kind or test endpoints) for this Server.
func (s *Server) SetUpdaterConfig(cfg UpdaterConfig) {
	if s == nil {
		return
	}
	st := s.updaterState()
	st.mu.Lock()
	st.cfg = cfg
	st.mu.Unlock()
}

// RegisterUpdaterRoutes registers local-only software update endpoints on mux.
// In hosted ModeServer, all update endpoints fail closed with 403 Forbidden.
func (s *Server) RegisterUpdaterRoutes(mux *http.ServeMux) {
	if s == nil {
		return
	}
	routes := []struct {
		pattern string
		fn      http.HandlerFunc
	}{
		{"GET /api/v1/updates/status", s.handleAPIUpdatesStatus},
		{"POST /api/v1/updates/check", s.handleAPIUpdatesCheck},
		{"POST /api/v1/updates/apply", s.handleAPIUpdatesApply},
	}
	if mux == nil || mux == s.mux {
		for _, rt := range routes {
			already := false
			for _, existing := range s.routes {
				if existing.pattern == rt.pattern {
					already = true
					break
				}
			}
			if already {
				continue
			}
			_ = s.handleFunc(rt.pattern, CapSession, rt.fn)
		}
		return
	}
	for _, rt := range routes {
		mux.Handle(rt.pattern, s.wrapUpdaterCapability(rt.pattern, CapSession, rt.fn))
	}
}

func (s *Server) wrapUpdaterCapability(pattern string, cap routeCapability, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setRouteLabel(r.Context(), pattern)
		view.WriteSecurityHeaders(w, false, s.deps.Config.Dev)

		nextReq, allowed := s.authorizeCapability(w, r, pattern, cap)
		if !allowed {
			return
		}
		if !s.enforceAPIBodyLimits(w, nextReq, pattern, cap) {
			return
		}
		h.ServeHTTP(w, nextReq)
	})
}

func (s *Server) requireStandaloneUpdater(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" && sfs != "same-origin" && sfs != "none" {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Cross-site requests to software update endpoints are forbidden.", false, nil)
		return auth.Principal{}, false
	}
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || p.Kind != auth.PrincipalUser || p.UserID == "" {
		writeProblem(w, r, http.StatusUnauthorized, "unauthorized", "Unauthorized", "Authentication required.", false, nil)
		return auth.Principal{}, false
	}
	if s.deps.Config.Mode != config.ModeStandalone || s.deps.StandaloneOwner == nil || !p.IsStandalone {
		writeProblem(w, r, http.StatusForbidden, "updates_disabled", "Forbidden", "In-app updates are only available in standalone desktop installs.", false, nil)
		return auth.Principal{}, false
	}
	return p, true
}

func (s *Server) resolveUpdaterOptions(cfg UpdaterConfig) (updater.Options, string) {
	kind := cfg.Kind
	if kind == "" {
		kind = updater.KindDesktop
	}
	curVer := strings.TrimSpace(cfg.CurrentVersion)
	if curVer == "" {
		curVer = strings.TrimSpace(s.build)
	}
	if curVer == "" {
		curVer = "dev"
	}
	goos := strings.TrimSpace(cfg.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(cfg.GOARCH)
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	getenv := cfg.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	exePath := strings.TrimSpace(cfg.ExePath)
	if exePath == "" {
		if p, err := os.Executable(); err == nil {
			exePath = p
		}
	}
	return updater.Options{
		APIBaseURL:       cfg.APIBaseURL,
		CurrentVersion:   curVer,
		Kind:             kind,
		GOOS:             goos,
		GOARCH:           goarch,
		PubKeyOverride:   cfg.PubKeyOverride,
		Getenv:           getenv,
		AllowLoopbackFor: cfg.AllowLoopbackFor,
	}, exePath
}

type updateStatusPayload struct {
	Enabled              bool                 `json:"enabled"`
	CurrentVersion       string               `json:"current_version"`
	Kind                 updater.Kind         `json:"kind"`
	GOOS                 string               `json:"goos"`
	GOARCH               string               `json:"goarch"`
	TargetPath           string               `json:"target_path,omitempty"`
	IsAppBundle          bool                 `json:"is_app_bundle"`
	Writable             bool                 `json:"writable"`
	WritableError        string               `json:"writable_error,omitempty"`
	SigningKeyConfigured bool                 `json:"signing_key_configured"`
	LastCheck            *updater.ReleaseInfo `json:"last_check,omitempty"`
	LastCheckedAt        *time.Time           `json:"last_checked_at,omitempty"`
	Applied              *updater.ApplyResult `json:"applied,omitempty"`
}

func (s *Server) buildUpdateStatus(st *updaterRuntime) updateStatusPayload {
	st.mu.Lock()
	cfg := st.cfg
	var lastCheck *updater.ReleaseInfo
	if st.lastCheck != nil {
		cp := *st.lastCheck
		lastCheck = &cp
	}
	var lastCheckedAt *time.Time
	if st.lastCheckedAt != nil {
		t := *st.lastCheckedAt
		lastCheckedAt = &t
	}
	var applied *updater.ApplyResult
	if st.applied != nil {
		cp := *st.applied
		applied = &cp
	}
	st.mu.Unlock()

	opts, exePath := s.resolveUpdaterOptions(cfg)
	_, _, pubErr := updater.ResolvePublicKey(opts.PubKeyOverride, opts.Getenv)

	var targetPath string
	var isBundle bool
	var writable bool
	var writableErr string
	if exePath != "" {
		if tp, ib, err := updater.DetectInstallTarget(exePath, opts.GOOS, opts.Kind); err != nil {
			writableErr = err.Error()
		} else {
			targetPath = tp
			isBundle = ib
			if werr := updater.CheckWritable(tp); werr != nil {
				writableErr = werr.Error()
			} else {
				writable = true
			}
		}
	}

	return updateStatusPayload{
		Enabled:              true,
		CurrentVersion:       opts.CurrentVersion,
		Kind:                 opts.Kind,
		GOOS:                 opts.GOOS,
		GOARCH:               opts.GOARCH,
		TargetPath:           targetPath,
		IsAppBundle:          isBundle,
		Writable:             writable,
		WritableError:        writableErr,
		SigningKeyConfigured: pubErr == nil,
		LastCheck:            lastCheck,
		LastCheckedAt:        lastCheckedAt,
		Applied:              applied,
	}
}

func (s *Server) handleAPIUpdatesStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireStandaloneUpdater(w, r); !ok {
		return
	}
	st := s.updaterState()
	writeJSON(w, http.StatusOK, s.buildUpdateStatus(st))
}

func (s *Server) handleAPIUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireStandaloneUpdater(w, r)
	if !ok {
		return
	}

	st := s.updaterState()
	st.mu.Lock()
	cfg := st.cfg
	st.mu.Unlock()

	opts, _ := s.resolveUpdaterOptions(cfg)
	info, err := updater.Check(r.Context(), opts, "")
	if err != nil {
		s.recordAudit(r.Context(), r, p.UserID, "user", "update_check", "application", string(opts.Kind), "error", p.WorkspaceID, map[string]any{"error": err.Error()})
		writeProblem(w, r, http.StatusBadGateway, "update_check_failed", "Update Check Failed", err.Error(), true, nil)
		return
	}

	now := s.nowFn().UTC()
	st.mu.Lock()
	cp := info
	st.lastCheck = &cp
	st.lastCheckedAt = &now
	st.mu.Unlock()

	s.recordAudit(r.Context(), r, p.UserID, "user", "update_check", "application", string(opts.Kind), "allow", p.WorkspaceID, map[string]any{
		"latest":           info.TagName,
		"update_available": info.UpdateAvailable,
	})
	writeJSON(w, http.StatusOK, s.buildUpdateStatus(st))
}

func (s *Server) handleAPIUpdatesApply(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireStandaloneUpdater(w, r)
	if !ok {
		return
	}

	var reqBody struct {
		Version string `json:"version"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Unable to read update request body.", false, nil)
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &reqBody); err != nil {
				writeProblem(w, r, http.StatusBadRequest, "bad_json", "Bad Request", "Invalid JSON payload.", false, nil)
				return
			}
		}
	}

	st := s.updaterState()
	st.mu.Lock()
	if st.applying {
		st.mu.Unlock()
		writeProblem(w, r, http.StatusConflict, "update_in_progress", "Conflict", "An update installation is already in progress.", true, nil)
		return
	}
	st.applying = true
	cfg := st.cfg
	st.mu.Unlock()
	defer func() {
		st.mu.Lock()
		st.applying = false
		st.mu.Unlock()
	}()

	opts, exePath := s.resolveUpdaterOptions(cfg)
	info, err := updater.Check(r.Context(), opts, strings.TrimSpace(reqBody.Version))
	if err != nil {
		writeProblem(w, r, http.StatusBadGateway, "update_check_failed", "Update Check Failed", err.Error(), true, nil)
		return
	}
	if !info.UpdateAvailable {
		writeJSON(w, http.StatusOK, map[string]any{
			"updated": false,
			"message": "Already running the latest version.",
			"status":  s.buildUpdateStatus(st),
		})
		return
	}

	res, err := updater.Apply(r.Context(), opts, info, exePath, false)
	if err != nil {
		s.recordAudit(r.Context(), r, p.UserID, "user", "update_apply", "application", string(opts.Kind), "deny", p.WorkspaceID, map[string]any{
			"target_version": info.TagName,
			"error":          err.Error(),
		})
		writeProblem(w, r, http.StatusUnprocessableEntity, "update_apply_failed", "Update Install Failed", err.Error(), false, nil)
		return
	}

	st.mu.Lock()
	cpInfo := info
	cpRes := res
	now := s.nowFn().UTC()
	st.lastCheck = &cpInfo
	st.lastCheckedAt = &now
	st.applied = &cpRes
	st.mu.Unlock()

	s.recordAudit(r.Context(), r, p.UserID, "user", "update_apply", "application", string(opts.Kind), "allow", p.WorkspaceID, map[string]any{
		"previous_version": res.PreviousVersion,
		"new_version":      res.NewVersion,
		"target_path":      res.TargetPath,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"updated": true,
		"result":  res,
		"status":  s.buildUpdateStatus(st),
	})
}
