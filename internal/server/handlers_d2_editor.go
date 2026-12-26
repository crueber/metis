package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	initialPageBlockLimit = 500
	windowBlockPageLimit  = 200
)

var policyOpBatch = auth.RateLimitPolicy{
	Name:   "op_batch",
	Limit:  120,
	Window: time.Minute,
	Burst:  30,
}

func (s *Server) handleAPIPageSnapshot(w http.ResponseWriter, r *http.Request) {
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageView)})
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}

	var sinceVersion int64
	if rawSince := strings.TrimSpace(r.URL.Query().Get("since")); rawSince != "" {
		v, err := strconv.ParseInt(rawSince, 10, 64)
		if err != nil || v < 0 {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid since version.", false, []FieldError{{Field: "since", Code: "invalid"}})
			return
		}
		sinceVersion = v
	}

	var blockIDs []string
	if rawIDs := strings.TrimSpace(r.URL.Query().Get("ids")); rawIDs != "" {
		for _, part := range strings.Split(rawIDs, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				blockIDs = append(blockIDs, trimmed)
			}
		}
	}

	limit := 0
	offset := 0
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		l, err := strconv.Atoi(rawLimit)
		if err != nil || l <= 0 || l > windowBlockPageLimit {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid window limit (1..200).", false, []FieldError{{Field: "limit", Code: "invalid"}})
			return
		}
		limit = l
	}
	if rawOffset := strings.TrimSpace(r.URL.Query().Get("offset")); rawOffset != "" {
		o, err := strconv.Atoi(rawOffset)
		if err != nil || o < 0 {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid window offset.", false, []FieldError{{Field: "offset", Code: "invalid"}})
			return
		}
		offset = o
	}

	if limit > 0 && sinceVersion == 0 && len(blockIDs) == 0 {
		blocks, err := s.deps.Store.ListLiveBlocksWindow(r.Context(), pageID, limit, offset)
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load block window.", true, nil)
			return
		}
		totalLive, _ := s.deps.Store.CountLiveBlocksByPage(r.Context(), pageID)
		leases := s.pageSvc.Leases().ListActive(r.Context(), pageID)
		if leases == nil {
			leases = []page.Lease{}
		}
		writeJSON(w, http.StatusOK, page.Snapshot{
			Page:        pg,
			Blocks:      blocks,
			Leases:      leases,
			PageVersion: int64(pg.Version),
			HasMore:     offset+len(blocks) < totalLive,
			Total:       totalLive,
		})
		return
	}

	snap, err := s.pageSvc.GetSnapshot(r.Context(), ws.ID, pageID, sinceVersion, blockIDs)
	if err != nil {
		switch {
		case errors.Is(err, page.ErrNotFound):
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		case errors.Is(err, page.ErrPageDeleted):
			writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		default:
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page snapshot.", true, nil)
		}
		return
	}

	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleAPIPageOps(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	if pageID == "" {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}

	rateKey := pageID + ":" + p.UserID
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(policyOpBatch, rateKey); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageView)})
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageEdit)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this page.", false, nil)
		return
	}

	var req page.BatchRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON op batch.", false, nil)
			return
		}
	}
	req.RawBody = raw
	req.WorkspaceID = ws.ID
	req.PageID = pg.ID
	req.ActorID = p.UserID
	req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if req.ConnID == "" {
		req.ConnID = req.ClientID
	}
	for _, op := range req.Ops {
		kind := strings.ToLower(strings.TrimSpace(op.Kind))
		if kind == "" {
			kind = strings.ToLower(strings.TrimSpace(op.OpAlias))
		}
		if kind == "set_row_value" {
			if op.RowPageID != "" && op.RowPageID != pg.ID {
				rowPg, rerr := s.deps.Store.GetPageByID(r.Context(), ws.ID, op.RowPageID)
				if rerr != nil || rowPg.DeletedAt != nil || !s.canEditPageACL(r.Context(), w, r, ws, mem, rowPg) {
					writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit that row.", false, nil)
					return
				}
			}
		}
		// BE-03 / SEC-02: embedding or pointing a database block at a collection requires CapView on the collection host page.
		if kind == "insert" || kind == "insert_block" || kind == "update_props" || kind == "convert" {
			for _, rawProps := range []json.RawMessage{op.Props, op.Patch} {
				if len(rawProps) == 0 {
					continue
				}
				var dbRef struct {
					CollectionID string `json:"collection_id"`
				}
				if json.Unmarshal(rawProps, &dbRef) == nil && strings.TrimSpace(dbRef.CollectionID) != "" {
					coll, cerr := s.dbViewSvc.GetCollection(r.Context(), ws.ID, strings.TrimSpace(dbRef.CollectionID))
					if cerr != nil {
						writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have access to that collection.", false, nil)
						return
					}
					hostPg, herr := s.deps.Store.GetPageByID(r.Context(), ws.ID, coll.PageID)
					if herr != nil || hostPg.DeletedAt != nil || !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPg) {
						writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have access to that collection.", false, nil)
						return
					}
				}
			}
		}
	}

	// Large atomic batches (hundreds of ops) can take several seconds on slow
	// or loaded hardware; keep a bounded deadline without turning a valid batch
	// into a retryable 500.
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	resp, err := s.pageSvc.ApplyBatch(ctx, req)
	if err != nil {
		s.writeBatchError(w, r, resp, err)
		return
	}

	if resp.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	} else {
		s.metrics.IncCounterWithLabels("metis_edit_batches_total", metrics.Labels{"result": "ok"})
		s.metrics.AddCounterWithLabels("metis_edit_ops_total", metrics.Labels{"result": "applied"}, int64(len(resp.Applied)))
		if s.hub != nil {
			s.hub.PublishInv(ws.ID, "page:"+pg.ID, int64(resp.PageVersion), []string{"blocks"}, req.ConnID)
			for _, uid := range resp.NotifiedUserIDs {
				s.hub.PublishInv(ws.ID, "inbox:"+uid, s.nowFn().UTC().UnixMilli(), []string{"inbox"}, "")
			}
			actorName := strings.TrimSpace(p.DisplayName)
			if actorName == "" {
				actorName = p.Email
			}
			s.notifyPageWatchers(ctx, ws.ID, pg.ID, pg.Title, int64(resp.PageVersion), p.UserID, actorName)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) writeBatchError(w http.ResponseWriter, r *http.Request, resp page.BatchResponse, err error) {
	fieldErrs := make([]FieldError, 0, len(resp.Rejected))
	for _, rj := range resp.Rejected {
		fieldErrs = append(fieldErrs, FieldError{
			Field:   rj.BlockID,
			Code:    rj.Code,
			Message: rj.Message,
		})
	}
	detail := err.Error()
	if len(resp.Rejected) > 0 && resp.Rejected[0].Message != "" {
		detail = resp.Rejected[0].Message
	}

	switch {
	case errors.Is(err, page.ErrPayloadTooLarge):
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "Payload Too Large", detail, false, fieldErrs)
	case errors.Is(err, page.ErrValidation), errors.Is(err, page.ErrInvalidMove), errors.Is(err, page.ErrCapacityExceeded):
		s.metrics.IncCounterWithLabels("metis_edit_batches_total", metrics.Labels{"result": "validation_error"})
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", detail, false, fieldErrs)
	case errors.Is(err, page.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", detail, false, fieldErrs)
	case errors.Is(err, page.ErrPageDeleted):
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", detail, false, fieldErrs)
	case errors.Is(err, page.ErrIdempotencyReused):
		s.metrics.IncCounterWithLabels("metis_edit_batches_total", metrics.Labels{"result": "conflict"})
		writeProblem(w, r, http.StatusConflict, "idempotency_key_reused", "Idempotency Key Reused", detail, false, fieldErrs)
	case errors.Is(err, page.ErrStalePage), errors.Is(err, store.ErrConflict):
		s.metrics.IncCounterWithLabels("metis_edit_batches_total", metrics.Labels{"result": "conflict"})
		writeProblem(w, r, http.StatusConflict, "stale_page", "Page Version Stale", detail, false, fieldErrs)
	case errors.Is(err, page.ErrTextConflict):
		s.metrics.IncCounterWithLabels("metis_edit_batches_total", metrics.Labels{"result": "conflict"})
		writeProblem(w, r, http.StatusConflict, "text_conflict", "Block Version Conflict", detail, false, fieldErrs)
	case errors.Is(err, page.ErrPropsConflict):
		s.metrics.IncCounterWithLabels("metis_edit_batches_total", metrics.Labels{"result": "conflict"})
		writeProblem(w, r, http.StatusConflict, "props_conflict", "Property Version Conflict", detail, false, fieldErrs)
	case errors.Is(err, page.ErrLeaseHeld):
		s.metrics.IncCounterWithLabels("metis_edit_batches_total", metrics.Labels{"result": "lease_conflict"})
		writeProblem(w, r, http.StatusConflict, "lease_held", "Lease Held", detail, true, fieldErrs)
	case errors.Is(err, page.ErrLeaseRequired):
		s.metrics.IncCounterWithLabels("metis_edit_batches_total", metrics.Labels{"result": "lease_required"})
		writeProblem(w, r, http.StatusConflict, "lease_required", "Lease Required", detail, true, fieldErrs)
	case errors.Is(err, page.ErrBatchRejected):
		s.metrics.IncCounterWithLabels("metis_edit_batches_total", metrics.Labels{"result": "conflict"})
		writeProblem(w, r, http.StatusConflict, "conflict", "Batch Rejected", detail, false, fieldErrs)
	default:
		if s.logger != nil {
			s.logger.Error("apply batch internal error", "error", err)
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to apply edit batch.", true, nil)
	}
}

func (s *Server) handleAPILeaseAcquire(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	if pageID == "" {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		BlockID string `json:"block_id"`
		Field   string `json:"field"`
		ConnID  string `json:"conn_id"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageView)})
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageEdit)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this page.", false, nil)
		return
	}

	blockID := strings.TrimSpace(body.BlockID)
	if blockID != "" {
		blocks, berr := s.deps.Store.GetBlocksByIDs(r.Context(), pg.ID, []string{blockID})
		if berr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to verify block.", true, nil)
			return
		}
		if len(blocks) == 0 {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Block not found on this page.", false, nil)
			return
		}
	}

	lease, err := s.pageSvc.Leases().AcquireOrRenew(r.Context(), ws.ID, pg.ID, blockID, strings.TrimSpace(body.Field), p.UserID, p.DisplayName, strings.TrimSpace(body.ConnID))
	if err != nil {
		switch {
		case errors.Is(err, page.ErrLeaseHeld):
			s.metrics.IncCounterWithLabels("metis_lease_acquire_total", metrics.Labels{"result": "conflict"})
			writeProblem(w, r, http.StatusConflict, "lease_held", "Lease Held", err.Error(), true, nil)
		case errors.Is(err, page.ErrValidation):
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
		case errors.Is(err, store.ErrNotFound), strings.Contains(strings.ToLower(err.Error()), "foreign key"):
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Block not found on this page.", false, nil)
		default:
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to acquire lease.", true, nil)
		}
		return
	}

	s.metrics.IncCounterWithLabels("metis_lease_acquire_total", metrics.Labels{"result": "ok"})
	if s.hub != nil && !s.pageSvc.Leases().Disabled() {
		s.hub.PublishLeaseForConn(ws.ID, "page:"+pg.ID, lease.BlockID, lease.Field, realtime.UserRef{ID: p.UserID, Name: p.DisplayName}, lease.ConnID, lease.ExpiresAt, "granted")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"lease": lease,
	})
}

func (s *Server) handleAPILeaseRelease(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	blockID := strings.TrimSpace(r.PathValue("blockID"))
	if pageID == "" || blockID == "" {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page or block not found.", false, nil)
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageView)})
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageEdit)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to release leases on this page.", false, nil)
		return
	}

	field := strings.TrimSpace(r.URL.Query().Get("field"))
	if field == "" {
		field = "text"
	}
	connID := strings.TrimSpace(r.URL.Query().Get("conn_id"))
	leaseID := strings.TrimSpace(r.URL.Query().Get("lease_id"))
	released, err := s.pageSvc.Leases().ReleaseLease(r.Context(), pg.ID, blockID, field, p.UserID, connID, leaseID)
	if err != nil {
		if errors.Is(err, page.ErrLeaseHeld) {
			writeProblem(w, r, http.StatusConflict, "lease_held", "Lease Held", err.Error(), false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to release lease.", true, nil)
		return
	}
	if released && s.hub != nil {
		s.hub.PublishLeaseForConn(ws.ID, "page:"+pg.ID, blockID, field, realtime.UserRef{ID: p.UserID, Name: p.DisplayName}, connID, s.nowFn().UTC(), "released")
	}

	w.WriteHeader(http.StatusNoContent)
}
