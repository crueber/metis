package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	StatePath        string
	CanRestart       bool
	DailyInterval    time.Duration
	ManagedBy        string
}

type updaterRuntime struct {
	mu                sync.Mutex
	checking          bool
	applying          bool
	cfg               UpdaterConfig
	lastCheck         *updater.ReleaseInfo
	lastCheckedAt     *time.Time
	snoozedUntil      *time.Time
	snoozedVersion    string
	autoCheckDisabled bool
	applied           *updater.ApplyResult
}

func (r *updaterRuntime) toPersistedStateLocked() updater.State {
	var lc *updater.ReleaseInfo
	if r.lastCheck != nil {
		cp := *r.lastCheck
		lc = &cp
	}
	var lca *time.Time
	if r.lastCheckedAt != nil {
		t := *r.lastCheckedAt
		lca = &t
	}
	var su *time.Time
	if r.snoozedUntil != nil {
		t := *r.snoozedUntil
		su = &t
	}
	return updater.State{
		LastCheckedAt:     lca,
		LastCheck:         lc,
		SnoozedUntil:      su,
		SnoozedVersion:    r.snoozedVersion,
		AutoCheckDisabled: r.autoCheckDisabled,
	}
}

func (r *updaterRuntime) applyPersistedStateLocked(st updater.State) {
	r.lastCheck = nil
	if st.LastCheck != nil {
		cp := *st.LastCheck
		r.lastCheck = &cp
	}
	r.lastCheckedAt = nil
	if st.LastCheckedAt != nil {
		t := *st.LastCheckedAt
		r.lastCheckedAt = &t
	}
	r.snoozedUntil = nil
	if st.SnoozedUntil != nil {
		t := *st.SnoozedUntil
		r.snoozedUntil = &t
	}
	r.snoozedVersion = st.SnoozedVersion
	r.autoCheckDisabled = st.AutoCheckDisabled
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
	opts, _ := s.resolveUpdaterOptions(cfg)
	var loaded updater.State
	hasStatePath := strings.TrimSpace(cfg.StatePath) != ""
	if hasStatePath {
		var err error
		loaded, err = updater.LoadState(cfg.StatePath)
		if err != nil {
			if s.logger != nil {
				s.logger.Warn("updater: failed to load persisted state", "path", cfg.StatePath, "err", err)
			}
			loaded = updater.State{}
		}
		updater.RecomputeAvailability(&loaded, opts.CurrentVersion)
	}

	st := s.updaterState()
	st.mu.Lock()
	st.cfg = cfg
	if hasStatePath {
		st.applyPersistedStateLocked(loaded)
	} else {
		persisted := st.toPersistedStateLocked()
		updater.RecomputeAvailability(&persisted, opts.CurrentVersion)
		st.applyPersistedStateLocked(persisted)
	}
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
		{"POST /api/v1/updates/snooze", s.handleAPIUpdatesSnooze},
		{"POST /api/v1/updates/preferences", s.handleAPIUpdatesPreferences},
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

func (s *Server) updaterManagedBy() string {
	if s == nil {
		return ""
	}
	st := s.updaterState()
	st.mu.Lock()
	managedBy := strings.TrimSpace(st.cfg.ManagedBy)
	st.mu.Unlock()
	return managedBy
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

// UpdateStatus describes the current local updater state, availability, snooze window, and restart capability.
type UpdateStatus struct {
	Enabled              bool                 `json:"enabled"`
	ManagedBy            string               `json:"managed_by,omitempty"`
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
	ShouldNotify         bool                 `json:"should_notify"`
	SnoozedUntil         *time.Time           `json:"snoozed_until,omitempty"`
	SnoozedVersion       string               `json:"snoozed_version,omitempty"`
	NextCheckAt          *time.Time           `json:"next_check_at,omitempty"`
	AutoCheckDisabled    bool                 `json:"auto_check_disabled"`
	CanRestart           bool                 `json:"can_restart"`
}

type updateStatusPayload = UpdateStatus

func (s *Server) persistUpdaterState(statePath string, st updater.State) error {
	if strings.TrimSpace(statePath) == "" {
		return nil
	}
	return updater.SaveState(statePath, st)
}

func (s *Server) buildUpdateStatus(st *updaterRuntime) UpdateStatus {
	st.mu.Lock()
	cfg := st.cfg
	persisted := st.toPersistedStateLocked()
	var applied *updater.ApplyResult
	if st.applied != nil {
		cp := *st.applied
		applied = &cp
	}
	st.mu.Unlock()

	opts, exePath := s.resolveUpdaterOptions(cfg)
	if managedBy := strings.TrimSpace(cfg.ManagedBy); managedBy != "" {
		return UpdateStatus{
			Enabled:           false,
			ManagedBy:         managedBy,
			CurrentVersion:    opts.CurrentVersion,
			Kind:              opts.Kind,
			GOOS:              opts.GOOS,
			GOARCH:            opts.GOARCH,
			AutoCheckDisabled: true,
		}
	}
	updater.RecomputeAvailability(&persisted, opts.CurrentVersion)
	now := s.nowFn().UTC()
	interval := cfg.DailyInterval
	if interval <= 0 {
		interval = updater.DefaultDailyInterval
	}
	shouldNotify := updater.ShouldNotify(persisted, opts.CurrentVersion, now)
	nextCheckAt := updater.NextDailyCheckAt(persisted, interval)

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

	return UpdateStatus{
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
		LastCheck:            persisted.LastCheck,
		LastCheckedAt:        persisted.LastCheckedAt,
		Applied:              applied,
		ShouldNotify:         shouldNotify,
		SnoozedUntil:         persisted.SnoozedUntil,
		SnoozedVersion:       persisted.SnoozedVersion,
		NextCheckAt:          nextCheckAt,
		AutoCheckDisabled:    persisted.AutoCheckDisabled,
		CanRestart:           cfg.CanRestart,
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
	if managedBy := s.updaterManagedBy(); managedBy != "" {
		writeProblem(w, r, http.StatusForbidden, "updates_managed_externally", "Forbidden", fmt.Sprintf("In-app updates are disabled because this installation is managed by %s.", managedBy), false, nil)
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
	// Manual check clears snooze so an available update is immediately re-surfaced.
	st.snoozedUntil = nil
	st.snoozedVersion = ""
	statePath := st.cfg.StatePath
	persisted := st.toPersistedStateLocked()
	st.mu.Unlock()

	if err := s.persistUpdaterState(statePath, persisted); err != nil && s.logger != nil {
		s.logger.Warn("updater: failed to persist check state", "path", statePath, "err", err)
	}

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
	if managedBy := s.updaterManagedBy(); managedBy != "" {
		writeProblem(w, r, http.StatusForbidden, "updates_managed_externally", "Forbidden", fmt.Sprintf("In-app updates are disabled because this installation is managed by %s.", managedBy), false, nil)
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
	st.snoozedUntil = nil
	st.snoozedVersion = ""
	st.applied = &cpRes
	statePath := st.cfg.StatePath
	persisted := st.toPersistedStateLocked()
	st.mu.Unlock()

	if err := s.persistUpdaterState(statePath, persisted); err != nil && s.logger != nil {
		s.logger.Warn("updater: failed to persist apply state", "path", statePath, "err", err)
	}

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

func (s *Server) handleAPIUpdatesSnooze(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireStandaloneUpdater(w, r)
	if !ok {
		return
	}
	if managedBy := s.updaterManagedBy(); managedBy != "" {
		writeProblem(w, r, http.StatusForbidden, "updates_managed_externally", "Forbidden", fmt.Sprintf("In-app updates are disabled because this installation is managed by %s.", managedBy), false, nil)
		return
	}

	var reqBody struct {
		Version string `json:"version"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Unable to read snooze request body.", false, nil)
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
	now := s.nowFn().UTC()

	st.mu.Lock()
	cfg := st.cfg
	opts, _ := s.resolveUpdaterOptions(cfg)
	persisted := st.toPersistedStateLocked()
	updater.RecomputeAvailability(&persisted, opts.CurrentVersion)

	ver := strings.TrimSpace(reqBody.Version)
	if ver == "" && persisted.LastCheck != nil && persisted.LastCheck.UpdateAvailable {
		ver = strings.TrimSpace(persisted.LastCheck.TagName)
	}
	if ver == "" {
		st.mu.Unlock()
		writeProblem(w, r, http.StatusConflict, "no_update_available", "Conflict", "No pending update is available to snooze.", false, nil)
		return
	}

	until := updater.Snooze(&persisted, ver, now, cfg.DailyInterval)
	st.applyPersistedStateLocked(persisted)
	statePath := cfg.StatePath
	st.mu.Unlock()

	if err := s.persistUpdaterState(statePath, persisted); err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "update_state_save_failed", "Internal Server Error", "Unable to persist updater snooze state.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "update_snooze", "application", string(opts.Kind), "allow", p.WorkspaceID, map[string]any{
		"version":       ver,
		"snoozed_until": until.Format(time.RFC3339),
	})
	writeJSON(w, http.StatusOK, s.buildUpdateStatus(st))
}

func (s *Server) handleAPIUpdatesPreferences(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireStandaloneUpdater(w, r)
	if !ok {
		return
	}
	if managedBy := s.updaterManagedBy(); managedBy != "" {
		writeProblem(w, r, http.StatusForbidden, "updates_managed_externally", "Forbidden", fmt.Sprintf("In-app updates are disabled because this installation is managed by %s.", managedBy), false, nil)
		return
	}

	var reqBody struct {
		AutoCheckDisabled *bool `json:"auto_check_disabled"`
	}
	if r.Body == nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Missing preferences payload.", false, nil)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Unable to read preferences request body.", false, nil)
		return
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Missing preferences payload.", false, nil)
		return
	}
	if err := json.Unmarshal(raw, &reqBody); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_json", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	if reqBody.AutoCheckDisabled == nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "auto_check_disabled is required.", false, nil)
		return
	}

	st := s.updaterState()
	st.mu.Lock()
	st.autoCheckDisabled = *reqBody.AutoCheckDisabled
	cfg := st.cfg
	persisted := st.toPersistedStateLocked()
	statePath := cfg.StatePath
	st.mu.Unlock()

	if err := s.persistUpdaterState(statePath, persisted); err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "update_state_save_failed", "Internal Server Error", "Unable to persist updater preferences.", true, nil)
		return
	}

	opts, _ := s.resolveUpdaterOptions(cfg)
	s.recordAudit(r.Context(), r, p.UserID, "user", "update_preferences", "application", string(opts.Kind), "allow", p.WorkspaceID, map[string]any{
		"auto_check_disabled": *reqBody.AutoCheckDisabled,
	})
	writeJSON(w, http.StatusOK, s.buildUpdateStatus(st))
}

// RunDailyUpdateCheck executes a single-flight once-per-day update check in standalone desktop mode.
// It returns the resulting UpdateStatus, whether the UI should notify the user, and any network check error.
func (s *Server) RunDailyUpdateCheck(ctx context.Context) (UpdateStatus, bool, error) {
	if s == nil || s.deps.Config.Mode != config.ModeStandalone || s.deps.StandaloneOwner == nil {
		return UpdateStatus{}, false, errors.New("updater: daily update check is only available in standalone desktop mode")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	st := s.updaterState()
	now := s.nowFn().UTC()

	st.mu.Lock()
	if st.checking || st.applying {
		st.mu.Unlock()
		return s.buildUpdateStatus(st), false, nil
	}
	cfg := st.cfg
	if strings.TrimSpace(cfg.ManagedBy) != "" {
		st.mu.Unlock()
		return s.buildUpdateStatus(st), false, nil
	}
	persisted := st.toPersistedStateLocked()
	if !updater.ShouldCheckDaily(persisted, now, cfg.DailyInterval) {
		st.mu.Unlock()
		return s.buildUpdateStatus(st), false, nil
	}
	st.checking = true
	st.mu.Unlock()

	defer func() {
		st.mu.Lock()
		st.checking = false
		st.mu.Unlock()
	}()

	opts, _ := s.resolveUpdaterOptions(cfg)
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	info, err := updater.Check(checkCtx, opts, "")
	if err != nil {
		if s.logger != nil {
			s.logger.Debug("updater: daily update check failed", "err", err)
		}
		return s.buildUpdateStatus(st), false, err
	}

	checkedAt := s.nowFn().UTC()
	st.mu.Lock()
	cp := info
	st.lastCheck = &cp
	st.lastCheckedAt = &checkedAt
	if info.TagName != "" && st.snoozedVersion != "" && info.TagName != st.snoozedVersion {
		if cmp, cerr := updater.CompareVersion(info.TagName, st.snoozedVersion); cerr == nil && cmp > 0 {
			st.snoozedUntil = nil
			st.snoozedVersion = ""
		}
	}
	statePath := st.cfg.StatePath
	persisted = st.toPersistedStateLocked()
	st.mu.Unlock()

	if err := s.persistUpdaterState(statePath, persisted); err != nil && s.logger != nil {
		s.logger.Warn("updater: failed to persist daily check state", "path", statePath, "err", err)
	}

	status := s.buildUpdateStatus(st)
	return status, status.ShouldNotify, nil
}
