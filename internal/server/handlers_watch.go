package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
)

const watchNotifyCooldown = 30 * time.Second

func (s *Server) resolveWatchPage(w http.ResponseWriter, r *http.Request) (auth.Principal, store.Workspace, store.Page, bool) {
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	if pageID == "" {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return p, store.Workspace{}, store.Page{}, false
	}

	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return p, store.Workspace{}, store.Page{}, false
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return p, store.Workspace{}, store.Page{}, false
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return p, store.Workspace{}, store.Page{}, false
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		_ = s.deps.Store.UnwatchPage(r.Context(), ws.ID, pg.ID, p.UserID)
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageView)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have access to this page.", false, nil)
		return p, store.Workspace{}, store.Page{}, false
	}
	return p, ws, pg, true
}

func (s *Server) handleAPIPageWatchGet(w http.ResponseWriter, r *http.Request) {
	p, ws, pg, ok := s.resolveWatchPage(w, r)
	if !ok {
		return
	}
	watching, err := s.deps.Store.IsWatchingPage(r.Context(), ws.ID, pg.ID, p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to check page watch status.", true, nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"watching":     watching,
		"page_id":      pg.ID,
		"workspace_id": ws.ID,
	})
}

func (s *Server) handleAPIPageWatchPut(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, ws, pg, ok := s.resolveWatchPage(w, r)
	if !ok {
		return
	}
	if err := s.deps.Store.WatchPage(r.Context(), ws.ID, pg.ID, p.UserID, s.nowFn().UTC()); err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to watch page.", true, nil)
		return
	}
	s.invalidatePageRender(pg.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"watching":     true,
		"page_id":      pg.ID,
		"workspace_id": ws.ID,
	})
}

func (s *Server) handleAPIPageWatchDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, ws, pg, ok := s.resolveWatchPage(w, r)
	if !ok {
		return
	}
	if err := s.deps.Store.UnwatchPage(r.Context(), ws.ID, pg.ID, p.UserID); err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to unwatch page.", true, nil)
		return
	}
	s.invalidatePageRender(pg.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"watching":     false,
		"page_id":      pg.ID,
		"workspace_id": ws.ID,
	})
}

func (s *Server) notifyPageWatchers(ctx context.Context, workspaceID, pageID, pageTitle string, rev int64, actorID, actorName string) {
	if s == nil || s.hub == nil || s.deps.Store == nil || workspaceID == "" || pageID == "" {
		return
	}
	watchers, err := s.deps.Store.ListPageWatchers(ctx, workspaceID, pageID)
	if err != nil || len(watchers) == 0 {
		return
	}
	ws, werr := s.deps.Store.GetWorkspaceByID(ctx, workspaceID)
	if werr != nil || ws.DeletedAt != nil {
		return
	}
	pg, perr := s.deps.Store.GetPageByID(ctx, workspaceID, pageID)
	if perr != nil || pg.DeletedAt != nil {
		return
	}
	if strings.TrimSpace(actorName) == "" {
		actorName = "Someone"
	}
	var staleWatchers []string
	for _, watcherID := range watchers {
		if watcherID == "" || watcherID == actorID {
			continue
		}
		mem, merr := s.deps.Store.GetWorkspaceMembership(ctx, workspaceID, watcherID)
		if merr != nil || !s.canViewPageACL(ctx, nil, nil, ws, mem, pg) {
			staleWatchers = append(staleWatchers, watcherID)
			continue
		}
		allowed, err := s.hub.AllowWatchNotify(ctx, pageID, watcherID, watchNotifyCooldown)
		if err != nil || !allowed {
			continue
		}
		topic := "inbox:" + watcherID
		s.hub.PublishFrame(workspaceID, topic, realtime.Frame{
			Type:        realtime.FramePageEdited,
			Kind:        realtime.FramePageEdited,
			Topic:       topic,
			PageID:      pageID,
			WorkspaceID: workspaceID,
			Rev:         rev,
			Changed:     []string{"watch", pageTitle},
			UpdatedBy:   actorName,
		})
	}
	if len(staleWatchers) > 0 {
		_ = s.deps.Store.DeletePageWatches(ctx, workspaceID, pageID, staleWatchers)
	}
}
