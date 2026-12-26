package server

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	maxOutboxAttempts = 12
)

// OutboxFlushResult summarizes one flush pass over a remote connection's outbox.
type OutboxFlushResult struct {
	Acked     int `json:"acked"`
	Conflicts int `json:"conflicts"`
	Retried   int `json:"retried"`
}

func parseRemotePageOpsSubPath(subPath string) (pageID string, ok bool) {
	if !strings.HasPrefix(subPath, "/api/v1/pages/") || !strings.HasSuffix(subPath, "/ops") {
		return "", false
	}
	mid := strings.TrimSuffix(strings.TrimPrefix(subPath, "/api/v1/pages/"), "/ops")
	if mid == "" || strings.Contains(mid, "/") {
		return "", false
	}
	return mid, true
}

func (s *Server) enqueueRemoteOutboxAndRespond(
	w http.ResponseWriter,
	r *http.Request,
	userID, connID, pageID, subPath, batchID string,
	baseVersion int64,
	pageTitle string,
	body []byte,
) {
	rawBody := strings.TrimSpace(string(body))
	if rawBody == "" {
		rawBody = "{}"
	}
	item, err := s.deps.Store.EnqueueRemoteOutbox(r.Context(), store.EnqueueOutboxInput{
		UserID:      userID,
		ConnID:      connID,
		BatchID:     batchID,
		PageID:      pageID,
		PageTitle:   strings.TrimSpace(pageTitle),
		Method:      http.MethodPost,
		Path:        subPath,
		BaseVersion: baseVersion,
		Body:        rawBody,
		Now:         s.nowFn().UTC(),
	})
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Unable to queue remote edit batch.", false, nil)
		return
	}
	counts, _ := s.deps.Store.CountRemoteOutboxStates(r.Context(), userID, connID)
	pendingCount := counts.Pending + counts.Sending
	writeJSON(w, http.StatusAccepted, map[string]any{
		"queued":        true,
		"device_seq":    item.DeviceSeq,
		"batch_id":      item.BatchID,
		"pending_count": pendingCount,
	})
}

// GET /api/v1/remotes/{connID}/outbox
func (s *Server) handleAPIRemoteOutboxList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	connID := strings.TrimSpace(r.PathValue("connID"))
	rc, err := s.deps.Store.GetRemoteConnection(r.Context(), p.UserID, connID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote connection not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load remote connection.", true, nil)
		return
	}

	items, err := s.deps.Store.ListRemoteOutbox(r.Context(), p.UserID, rc.ID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list outbox.", true, nil)
		return
	}
	if items == nil {
		items = []store.RemoteOutboxItem{}
	}
	counts, err := s.deps.Store.CountRemoteOutboxStates(r.Context(), p.UserID, rc.ID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to count outbox states.", true, nil)
		return
	}
	label := strings.TrimSpace(rc.Name)
	if label == "" {
		label = rc.ServerURL
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"conn_id":    rc.ID,
		"conn_label": label,
		"items":      items,
		"counts":     counts,
	})
}

// POST /api/v1/remotes/{connID}/outbox/flush
func (s *Server) handleAPIRemoteOutboxFlush(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	connID := strings.TrimSpace(r.PathValue("connID"))
	rc, err := s.deps.Store.GetRemoteConnection(r.Context(), p.UserID, connID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote connection not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load remote connection.", true, nil)
		return
	}

	res, err := s.FlushRemoteOutboxForConn(r.Context(), p.UserID, rc.ID)
	if err != nil {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Unable to flush remote outbox.", true, nil)
		return
	}
	items, _ := s.deps.Store.ListRemoteOutbox(r.Context(), p.UserID, rc.ID)
	if items == nil {
		items = []store.RemoteOutboxItem{}
	}
	counts, _ := s.deps.Store.CountRemoteOutboxStates(r.Context(), p.UserID, rc.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"conn_id":   rc.ID,
		"acked":     res.Acked,
		"conflicts": res.Conflicts,
		"retried":   res.Retried,
		"counts":    counts,
		"items":     items,
	})
}

// POST /api/v1/remotes/{connID}/outbox/{deviceSeq}/retry
func (s *Server) handleAPIRemoteOutboxRetry(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	connID := strings.TrimSpace(r.PathValue("connID"))
	rc, err := s.deps.Store.GetRemoteConnection(r.Context(), p.UserID, connID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote connection not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load remote connection.", true, nil)
		return
	}

	deviceSeq, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("deviceSeq")), 10, 64)
	if err != nil || deviceSeq <= 0 {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid device sequence.", false, []FieldError{{Field: "deviceSeq", Code: "invalid"}})
		return
	}

	var body struct {
		Body        json.RawMessage `json:"body"`
		BaseVersion int64           `json:"base_version"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		raw, ok := s.readLimitedJSON(w, r)
		if !ok {
			return
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
				return
			}
		}
	}

	if !s.userHasOutboxItem(r.Context(), p.UserID, rc.ID, deviceSeq) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Outbox item not found.", false, nil)
		return
	}

	newBody := strings.TrimSpace(string(body.Body))
	if newBody == "null" {
		newBody = ""
	}
	item, err := s.deps.Store.ResetOutboxItemForRetry(r.Context(), p.UserID, deviceSeq, newBody, body.BaseVersion)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Outbox item not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
		return
	}
	counts, _ := s.deps.Store.CountRemoteOutboxStates(r.Context(), p.UserID, rc.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"item":   item,
		"counts": counts,
	})
}

// DELETE /api/v1/remotes/{connID}/outbox/{deviceSeq}
func (s *Server) handleAPIRemoteOutboxDiscard(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	connID := strings.TrimSpace(r.PathValue("connID"))
	rc, err := s.deps.Store.GetRemoteConnection(r.Context(), p.UserID, connID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote connection not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load remote connection.", true, nil)
		return
	}

	deviceSeq, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("deviceSeq")), 10, 64)
	if err != nil || deviceSeq <= 0 {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid device sequence.", false, []FieldError{{Field: "deviceSeq", Code: "invalid"}})
		return
	}
	if !s.userHasOutboxItem(r.Context(), p.UserID, rc.ID, deviceSeq) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Outbox item not found.", false, nil)
		return
	}
	if err := s.deps.Store.DiscardOutboxItem(r.Context(), p.UserID, deviceSeq); errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Outbox item not found.", false, nil)
		return
	} else if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to discard outbox item.", true, nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) userHasOutboxItem(ctx context.Context, userID, connID string, deviceSeq int64) bool {
	items, err := s.deps.Store.ListRemoteOutbox(ctx, userID, connID)
	if err != nil {
		return false
	}
	for _, it := range items {
		if it.DeviceSeq == deviceSeq {
			return true
		}
	}
	return false
}

// FlushDueRemoteOutboxes replays all due remote outbox batches across connections with pending work.
func (s *Server) FlushDueRemoteOutboxes(ctx context.Context) error {
	if s == nil || s.deps.Store == nil {
		return nil
	}
	connIDs, err := s.deps.Store.ListDueOutboxConns(ctx, s.nowFn().UTC())
	if err != nil {
		return err
	}
	var firstErr error
	for _, connID := range connIDs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.deps.StandaloneOwner != nil && s.deps.StandaloneOwner.UserID != "" {
			if _, ferr := s.FlushRemoteOutboxForConn(ctx, s.deps.StandaloneOwner.UserID, connID); ferr != nil && firstErr == nil {
				firstErr = ferr
			}
			continue
		}
		firstItem, cerr := s.deps.Store.ClaimNextOutboxBatch(ctx, connID, s.nowFn().UTC())
		if errors.Is(cerr, store.ErrNotFound) {
			continue
		}
		if cerr != nil {
			if firstErr == nil {
				firstErr = cerr
			}
			continue
		}
		if _, ferr := s.flushConnFromInitialClaim(ctx, firstItem.UserID, connID, &firstItem); ferr != nil && firstErr == nil {
			firstErr = ferr
		}
	}
	return firstErr
}

// FlushRemoteOutboxForConn replays due pending batches FIFO per page for (userID, connID).
func (s *Server) FlushRemoteOutboxForConn(ctx context.Context, userID, connID string) (OutboxFlushResult, error) {
	return s.flushConnFromInitialClaim(ctx, userID, connID, nil)
}

func (s *Server) flushConnFromInitialClaim(ctx context.Context, userID, connID string, initial *store.RemoteOutboxItem) (OutboxFlushResult, error) {
	var res OutboxFlushResult
	rc, err := s.deps.Store.GetRemoteConnection(ctx, userID, connID)
	if err != nil {
		if initial != nil {
			_ = s.deps.Store.MarkOutboxRetry(ctx, initial.DeviceSeq, "remote connection unavailable", s.nowFn().UTC().Add(outboxRetryBackoff(initial.Attempts)), maxOutboxAttempts)
		}
		return res, err
	}
	target, err := resolveAndValidateRemoteURL(rc.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("outbox flush remote URL rejected", "conn_id", connID, "error", err)
		}
		if initial != nil {
			_ = s.deps.Store.MarkOutboxRetry(ctx, initial.DeviceSeq, "Invalid or disallowed remote server URL.", s.nowFn().UTC().Add(outboxRetryBackoff(initial.Attempts)), maxOutboxAttempts)
		}
		return res, err
	}
	tok, err := s.ensureValidRemoteToken(ctx, rc)
	if err != nil || tok == "" {
		if err == nil {
			err = errors.New("missing remote access token")
		}
		if s.logger != nil {
			s.logger.Warn("outbox flush remote token unavailable", "conn_id", connID, "error", err)
		}
		if initial != nil {
			_ = s.deps.Store.MarkOutboxRetry(ctx, initial.DeviceSeq, "Authentication expired or missing. Reconnect this server.", s.nowFn().UTC().Add(outboxRetryBackoff(initial.Attempts)), maxOutboxAttempts)
		}
		return res, err
	}

	client := federationHTTPClientForTarget(target)
	seen := make(map[int64]bool)

	process := func(item store.RemoteOutboxItem) {
		targetURL := target.NormURL + item.Path
		req, rerr := http.NewRequestWithContext(ctx, item.Method, targetURL, strings.NewReader(item.Body))
		if rerr != nil {
			if s.logger != nil {
				s.logger.Warn("outbox request build failed", "conn_id", connID, "device_seq", item.DeviceSeq, "error", rerr)
			}
			_ = s.deps.Store.MarkOutboxRetry(ctx, item.DeviceSeq, "Unable to prepare remote sync request.", s.nowFn().UTC().Add(outboxRetryBackoff(item.Attempts)), maxOutboxAttempts)
			res.Retried++
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Idempotency-Key", item.BatchID)
		req.Header.Set("Authorization", "Bearer "+tok)

		resp, derr := client.Do(req)
		if derr != nil {
			code, cleanMsg := sanitizeRemoteError(derr, 0)
			if s.logger != nil {
				s.logger.Warn("outbox delivery transport failed", "conn_id", connID, "device_seq", item.DeviceSeq, "error_code", code, "error", derr)
			}
			_ = s.deps.Store.MarkOutboxRetry(ctx, item.DeviceSeq, cleanMsg, s.nowFn().UTC().Add(outboxRetryBackoff(item.Attempts)), maxOutboxAttempts)
			res.Retried++
			return
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()

		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			if aerr := s.deps.Store.MarkOutboxAcked(ctx, item.DeviceSeq); aerr == nil {
				res.Acked++
			}
		case resp.StatusCode == http.StatusConflict:
			errMsg := extractOutboxErrorMessage(resp.StatusCode, respBody)
			snapJSON := s.fetchRemotePageSnapshotBestEffort(ctx, client, target.NormURL, tok, item.PageID)
			_ = s.deps.Store.MarkOutboxConflict(ctx, item.DeviceSeq, errMsg, snapJSON)
			res.Conflicts++
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			errMsg := extractOutboxErrorMessage(resp.StatusCode, respBody)
			_ = s.deps.Store.MarkOutboxRetry(ctx, item.DeviceSeq, errMsg, s.nowFn().UTC().Add(outboxRetryBackoff(item.Attempts)), maxOutboxAttempts)
			res.Retried++
		default:
			errMsg := extractOutboxErrorMessage(resp.StatusCode, respBody)
			_ = s.deps.Store.MarkOutboxRetry(ctx, item.DeviceSeq, errMsg, s.nowFn().UTC(), 1)
			res.Retried++
		}
	}

	if initial != nil {
		seen[initial.DeviceSeq] = true
		process(*initial)
	}

	for {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		item, cerr := s.deps.Store.ClaimNextOutboxBatch(ctx, rc.ID, s.nowFn().UTC())
		if errors.Is(cerr, store.ErrNotFound) {
			break
		}
		if cerr != nil {
			return res, cerr
		}
		if seen[item.DeviceSeq] {
			break
		}
		seen[item.DeviceSeq] = true
		process(item)
	}
	return res, nil
}

func (s *Server) fetchRemotePageSnapshotBestEffort(ctx context.Context, client *http.Client, normBase, tok, pageID string) string {
	if pageID == "" || client == nil {
		return ""
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, normBase+"/api/v1/pages/"+url.PathEscape(pageID)+"/snapshot", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || !json.Valid(raw) {
		return ""
	}
	return string(raw)
}

func extractOutboxErrorMessage(status int, body []byte) string {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return "Authentication expired or denied. Reconnect this server."
	}
	var prob struct {
		Detail string `json:"detail"`
		Title  string `json:"title"`
		Code   string `json:"code"`
	}
	if len(body) > 0 && json.Unmarshal(body, &prob) == nil {
		if d := strings.TrimSpace(prob.Detail); d != "" {
			return d
		}
		if t := strings.TrimSpace(prob.Title); t != "" {
			return t
		}
	}
	return fmt.Sprintf("Remote server returned HTTP %d.", status)
}

func outboxRetryBackoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	shift := attempts - 1
	if shift > 6 {
		shift = 6
	}
	base := time.Duration(1<<shift) * time.Second
	if base > 60*time.Second {
		base = 60 * time.Second
	}
	// Add 0..25% jitter using crypto/rand.
	var rb [4]byte
	if _, err := rand.Read(rb[:]); err == nil {
		jitterRange := base / 4
		if jitterRange > 0 {
			n := binary.LittleEndian.Uint32(rb[:])
			base += time.Duration(n) % jitterRange
		}
	}
	if base > 60*time.Second {
		base = 60 * time.Second
	}
	return base
}
