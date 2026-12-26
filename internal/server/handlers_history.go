package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/store"
)

type historySessionWire struct {
	Version          int       `json:"version"`
	StartPageVersion int64     `json:"start_page_version"`
	EndPageVersion   int64     `json:"end_page_version"`
	ActorID          string    `json:"actor_id"`
	ActorName        string    `json:"actor_name"`
	ActorInitials    string    `json:"actor_initials"`
	ActorColor       string    `json:"actor_color"`
	StartedAt        time.Time `json:"started_at"`
	EndedAt          time.Time `json:"ended_at"`
	TimeLabel        string    `json:"time_label"`
	OpCount          int       `json:"op_count"`
	BlockCount       int       `json:"block_count"`
	IsCurrent        bool      `json:"is_current"`
}

type historyPreviewBlockWire struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Depth     int    `json:"depth"`
	PlainText string `json:"plain_text"`
}

// GET /api/v1/pages/{pageID}/history
func (s *Server) handleAPIPageHistoryList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	if pageID == "" {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}

	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageEdit)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Edit permission is required to view page history.", false, nil)
		return
	}
	canEdit := true

	sessions, err := s.pageSvc.ListRevisionSessions(r.Context(), ws.ID, pg.ID, page.DefaultRevisionSessionGap)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page history.", true, nil)
		return
	}

	actorNames := make(map[string]string)
	actorColors := make(map[string]string)
	for _, sess := range sessions {
		if sess.ActorID == "" {
			continue
		}
		if _, seen := actorNames[sess.ActorID]; seen {
			continue
		}
		if u, uerr := s.deps.Store.GetUserByID(r.Context(), sess.ActorID); uerr == nil {
			actorNames[sess.ActorID] = strings.TrimSpace(u.DisplayName)
			actorColors[sess.ActorID] = u.AvatarColor
		}
	}

	now := time.Now().UTC()
	out := make([]historySessionWire, 0, len(sessions))
	// ListRevisionSessions already returns sessions ordered newest-first.
	for i, sess := range sessions {
		name := actorNames[sess.ActorID]
		if name == "" {
			name = "Workspace member"
		}
		out = append(out, historySessionWire{
			Version:          sess.Version,
			StartPageVersion: sess.StartPageVersion,
			EndPageVersion:   sess.EndPageVersion,
			ActorID:          sess.ActorID,
			ActorName:        name,
			ActorInitials:    initialsOf(name),
			ActorColor:       actorColors[sess.ActorID],
			StartedAt:        sess.StartedAt,
			EndedAt:          sess.EndedAt,
			TimeLabel:        formatRelativeTime(now, sess.EndedAt),
			OpCount:          sess.OpCount,
			BlockCount:       len(sess.BlockIDs),
			IsCurrent:        i == 0,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"page_id":         pg.ID,
		"current_version": pg.Version,
		"can_edit":        canEdit,
		"sessions":        out,
	})
}

// GET /api/v1/pages/{pageID}/history/{version}
func (s *Server) handleAPIPageHistoryVersionGet(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	rawVer := strings.TrimSpace(r.PathValue("version"))
	ver, err := strconv.ParseInt(rawVer, 10, 64)
	if pageID == "" || err != nil || ver < 1 {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid page version.", false, []FieldError{{Field: "version", Code: "invalid"}})
		return
	}

	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageEdit)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Edit permission is required to view page history.", false, nil)
		return
	}

	compareMode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("compare")))
	if compareMode != "current" {
		compareMode = "prev"
	}

	blocks, err := s.pageSvc.ReconstructBlocksAtVersion(r.Context(), ws.ID, pg.ID, ver)
	if err != nil {
		if errors.Is(err, page.ErrNotFound) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Version not found.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to reconstruct version.", true, nil)
		return
	}
	meta, err := s.pageSvc.ReconstructPageMetaAtVersion(r.Context(), ws.ID, pg.ID, ver)
	if err != nil {
		if errors.Is(err, page.ErrNotFound) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Version not found.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to reconstruct version metadata.", true, nil)
		return
	}

	sessions, err := s.pageSvc.ListRevisionSessions(r.Context(), ws.ID, pg.ID, page.DefaultRevisionSessionGap)
	if err != nil {
		if errors.Is(err, page.ErrNotFound) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page history.", true, nil)
		return
	}

	var matchedSess *page.RevisionSession
	for i := range sessions {
		if sessions[i].StartPageVersion <= ver && ver <= sessions[i].EndPageVersion {
			matchedSess = &sessions[i]
			break
		}
	}

	sessionVer := int(ver)
	if matchedSess != nil {
		sessionVer = matchedSess.Version
	}

	compareVer := ver - 1
	baselineSessionVer := 0
	if compareMode == "current" {
		compareVer = int64(pg.Version)
		if len(sessions) > 0 {
			baselineSessionVer = sessions[0].Version
		}
	} else {
		if matchedSess != nil {
			compareVer = matchedSess.StartPageVersion - 1
		}
		if compareVer < 0 {
			compareVer = 0
		}
		if compareVer > 0 {
			for i := range sessions {
				if sessions[i].StartPageVersion <= compareVer && compareVer <= sessions[i].EndPageVersion {
					baselineSessionVer = sessions[i].Version
					break
				}
			}
			if baselineSessionVer == 0 {
				for i := range sessions {
					if sessions[i].EndPageVersion <= compareVer {
						baselineSessionVer = sessions[i].Version
						break
					}
				}
			}
		}
	}

	var diffRes page.PageVersionDiff
	if compareVer == 0 {
		diffRes = buildInitialVersionDiff(meta, blocks, ver)
	} else {
		diffRes, err = s.pageSvc.DiffPageVersions(r.Context(), ws.ID, pg.ID, compareVer, ver)
		if err != nil {
			if errors.Is(err, page.ErrNotFound) {
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Version not found.", false, nil)
				return
			}
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to compute version diff.", true, nil)
			return
		}
	}

	wireBlocks := make([]historyPreviewBlockWire, 0, len(blocks))
	for _, b := range blocks {
		wireBlocks = append(wireBlocks, historyPreviewBlockWire{
			ID:        b.ID,
			Type:      b.Type,
			Depth:     b.Depth,
			PlainText: b.PlainText,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"page_id":                  pg.ID,
		"page_version":             ver,
		"session_version":          sessionVer,
		"compare_version":          compareVer,
		"baseline_version":         compareVer,
		"baseline_session_version": baselineSessionVer,
		"compare_mode":             compareMode,
		"meta":                     meta,
		"meta_diff":                diffRes.MetaDiff,
		"diff":                     diffRes,
		"blocks":                   wireBlocks,
	})
}

func buildInitialVersionDiff(meta page.PageMetaSnapshot, blocks []store.Block, targetVer int64) page.PageVersionDiff {
	metaDiff := []page.MetaFieldDiff{
		{Field: "title", Before: "", After: meta.Title, Changed: meta.Title != ""},
		{Field: "icon", Before: "", After: meta.Icon, Changed: meta.Icon != ""},
		{Field: "cover", Before: "", After: meta.Cover, Changed: meta.Cover != ""},
	}
	var summary page.DiffSummary
	for _, mf := range metaDiff {
		if mf.Changed {
			summary.MetaChanged++
		}
	}
	items := make([]page.BlockDiffItem, 0, len(blocks))
	for _, b := range blocks {
		var segs []page.WordDiffSegment
		if b.PlainText != "" {
			segs = []page.WordDiffSegment{{Kind: "add", Text: b.PlainText}}
		}
		items = append(items, page.BlockDiffItem{
			ID:        b.ID,
			Type:      b.Type,
			Kind:      "added",
			Depth:     b.Depth,
			AfterText: b.PlainText,
			Segments:  segs,
		})
		summary.Added++
	}
	return page.PageVersionDiff{
		BaseVersion:   0,
		TargetVersion: targetVer,
		MetaDiff:      metaDiff,
		Blocks:        items,
		Summary:       summary,
	}
}

// POST /api/v1/pages/{pageID}/history/{version}/restore
func (s *Server) handleAPIPageHistoryVersionRestore(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	rawVer := strings.TrimSpace(r.PathValue("version"))
	ver, err := strconv.ParseInt(rawVer, 10, 64)
	if pageID == "" || err != nil || ver < 1 {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid page version.", false, []FieldError{{Field: "version", Code: "invalid"}})
		return
	}

	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageEdit)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to restore versions of this page.", false, nil)
		return
	}

	newVer, err := s.pageSvc.RestoreToVersion(r.Context(), ws.ID, pg.ID, ver, p.UserID)
	if err != nil {
		if errors.Is(err, page.ErrNotFound) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Version not found.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to restore version.", true, nil)
		return
	}

	s.invalidatePageRender(pg.ID)
	if s.hub != nil {
		s.hub.PublishInv(ws.ID, "page:"+pg.ID, newVer, []string{"blocks", "meta"}, "")
	}
	s.publishTreeInv(r.Context(), ws.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "page_version_restore", "page", pg.ID, "allow", ws.ID, map[string]any{
		"restored_from_version": ver,
		"new_page_version":      newVer,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"page_id":               pg.ID,
		"restored_from_version": ver,
		"page_version":          newVer,
	})
}
