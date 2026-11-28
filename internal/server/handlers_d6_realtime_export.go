package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const exportDownloadTTL = 24 * time.Hour

type storedExport struct {
	WorkspaceID string
	UserID      string
	Slug        string
	ZipBytes    []byte
	ExpiresAt   time.Time
}

type exportTokenClaims struct {
	ExportID    string    `json:"eid"`
	WorkspaceID string    `json:"ws"`
	UserID      string    `json:"uid"`
	ExpiresAt   time.Time `json:"exp"`
}

func (s *Server) authorizeRealtimeTopic(ctx context.Context, userID, workspaceID, topic string) bool {
	if userID == "" || workspaceID == "" || topic == "" {
		return false
	}
	ws, err := s.deps.Store.GetWorkspaceByID(ctx, workspaceID)
	if err != nil || ws.DeletedAt != nil {
		return false
	}
	mem, err := s.deps.Store.GetWorkspaceMembership(ctx, workspaceID, userID)
	if err != nil {
		return false
	}

	switch {
	case strings.HasPrefix(topic, "page:"):
		pageID := strings.TrimPrefix(topic, "page:")
		if pageID == "" {
			return false
		}
		pg, err := s.deps.Store.GetPageByID(ctx, workspaceID, pageID)
		if err != nil || pg.DeletedAt != nil {
			return false
		}
		return s.canViewPageACL(ctx, nil, nil, ws, mem, pg)

	case strings.HasPrefix(topic, "inbox:"):
		targetUser := strings.TrimPrefix(topic, "inbox:")
		return targetUser != "" && targetUser == userID

	case strings.HasPrefix(topic, "tree:"):
		targetWS := strings.TrimPrefix(topic, "tree:")
		return targetWS != "" && targetWS == workspaceID

	case strings.HasPrefix(topic, "presence:"):
		targetWS := strings.TrimPrefix(topic, "presence:")
		return targetWS != "" && targetWS == workspaceID

	default:
		return false
	}
}

func (s *Server) realtimeTopicVersion(ctx context.Context, topic string) int64 {
	switch {
	case strings.HasPrefix(topic, "page:"):
		pageID := strings.TrimPrefix(topic, "page:")
		if pageID == "" {
			return 0
		}
		var ver int64
		_ = s.deps.Store.Reader().QueryRowContext(ctx, `SELECT version FROM page WHERE id = ? AND deleted_at IS NULL;`, pageID).Scan(&ver)
		return ver
	case strings.HasPrefix(topic, "tree:"):
		wsID := strings.TrimPrefix(topic, "tree:")
		if wsID == "" {
			return 0
		}
		var ver int64
		_ = s.deps.Store.Reader().QueryRowContext(ctx, `SELECT tree_version FROM workspace WHERE id = ? AND deleted_at IS NULL;`, wsID).Scan(&ver)
		return ver
	case strings.HasPrefix(topic, "inbox:"):
		uid := strings.TrimPrefix(topic, "inbox:")
		if uid == "" {
			return 0
		}
		var cnt int64
		_ = s.deps.Store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE user_id = ? AND read_at IS NULL;`, uid).Scan(&cnt)
		return cnt
	default:
		return 0
	}
}

func (s *Server) validateRealtimeSession(ctx context.Context, sessionID, userID string) bool {
	if sessionID == "" || userID == "" {
		return false
	}
	nowStr := s.nowFn().UTC().Format("2006-01-02T15:04:05.000Z")
	var valid int
	err := s.deps.Store.Reader().QueryRowContext(ctx, `
		SELECT 1
		FROM session s
		JOIN app_user u ON u.id = s.user_id
		WHERE s.id = ? AND s.user_id = ? AND s.revoked_at IS NULL
			AND s.expires_at > ? AND u.deactivated_at IS NULL
			AND s.session_version = u.session_version
		LIMIT 1;`, sessionID, userID, nowStr).Scan(&valid)
	return err == nil && valid == 1
}

func (s *Server) publishPageACLChanged(ctx context.Context, wsID, pageID string) {
	if s.aclCache != nil {
		s.aclCache.Clear()
	}
	if s.hub == nil {
		return
	}
	var epoch int
	if ws, err := s.deps.Store.GetWorkspaceByID(ctx, wsID); err == nil {
		epoch = ws.ACLEpoch
	}
	if pageID != "" {
		if pg, err := s.deps.Store.GetPageByID(ctx, wsID, pageID); err == nil && pg.ACLEpoch > epoch {
			epoch = pg.ACLEpoch
		}
	}
	s.hub.PublishACLChanged(ctx, wsID, pageID, int64(epoch))
}

func (s *Server) publishTreeInv(ctx context.Context, wsID string) {
	if s.hub == nil {
		return
	}
	var ver int64
	if ws, err := s.deps.Store.GetWorkspaceByID(ctx, wsID); err == nil {
		ver = int64(ws.TreeVersion)
	}
	s.hub.PublishInv(wsID, "tree:"+wsID, ver, []string{"tree"}, "")
}

// A33: POST /api/v1/ws-ticket
func (s *Server) handleAPIWSTicketCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
			return
		}
	}

	ws, _, err := s.resolveAPIWorkspace(r.Context(), p.UserID, body.WorkspaceID, p.WorkspaceID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve workspace.", true, nil)
		return
	}

	sid := p.SessionID
	if sid == "" {
		sid = "standalone:" + p.UserID
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		origin = s.effectiveBaseURL(r)
	}

	ticket, exp, err := s.hub.Tickets().MintTicket(sid, p.UserID, ws.ID, origin)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to mint WebSocket ticket.", true, nil)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ticket":       ticket,
		"expires_at":   exp.UTC().Format(time.RFC3339),
		"workspace_id": ws.ID,
		"epoch":        s.hub.Epoch(),
	})
}

// A34: GET /api/v1/ws
func (s *Server) handleAPIWSConnect(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		http.Error(w, "realtime unavailable", http.StatusServiceUnavailable)
		return
	}
	s.hub.HandleWS(w, r)
}

func (s *Server) signExportToken(claims exportTokenClaims) (string, error) {
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, s.secretKey)
	_, _ = mac.Write([]byte("export:"))
	_, _ = mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig, nil
}

func (s *Server) verifyExportToken(token string) (exportTokenClaims, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return exportTokenClaims{}, false
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return exportTokenClaims{}, false
	}
	mac := hmac.New(sha256.New, s.secretKey)
	_, _ = mac.Write([]byte("export:"))
	_, _ = mac.Write([]byte(parts[0]))
	wantSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, wantSig) {
		return exportTokenClaims{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return exportTokenClaims{}, false
	}
	var claims exportTokenClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return exportTokenClaims{}, false
	}
	if !s.nowFn().UTC().Before(claims.ExpiresAt) {
		return exportTokenClaims{}, false
	}
	return claims, true
}

func (s *Server) buildExportZip(snap store.WorkspaceExport) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	snapBytes, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return nil, err
	}
	wJSON, err := zw.Create("workspace.json")
	if err != nil {
		return nil, err
	}
	if _, err := wJSON.Write(snapBytes); err != nil {
		return nil, err
	}

	blocksByPage := make(map[string][]store.ExportBlock)
	for _, b := range snap.Blocks {
		blocksByPage[b.PageID] = append(blocksByPage[b.PageID], b)
	}
	for _, pg := range snap.Pages {
		slug := strings.TrimSpace(pg.Slug)
		if slug == "" {
			slug = pg.ID
		}
		slug = strings.ReplaceAll(slug, "/", "-")
		slug = strings.ReplaceAll(slug, "..", "")
		name := fmt.Sprintf("pages/%s-%s.md", slug, pg.ID)
		pw, err := zw.Create(name)
		if err != nil {
			return nil, err
		}
		var md strings.Builder
		md.WriteString("# ")
		md.WriteString(fallbackTitle(pg.Title))
		md.WriteString("\n\n")
		for _, b := range blocksByPage[pg.ID] {
			if strings.TrimSpace(b.PlainText) == "" {
				continue
			}
			md.WriteString(b.PlainText)
			md.WriteString("\n\n")
		}
		if _, err := io.WriteString(pw, md.String()); err != nil {
			return nil, err
		}
	}

	if s.blobSvc != nil && s.blobSvc.Store() != nil {
		seen := make(map[string]bool)
		// Deterministic ordering
		files := make([]store.ExportFileRef, len(snap.Files))
		copy(files, snap.Files)
		sort.Slice(files, func(i, j int) bool { return files[i].SHA256 < files[j].SHA256 })
		for _, f := range files {
			if f.SHA256 == "" || seen[f.SHA256] {
				continue
			}
			seen[f.SHA256] = true
			rc, _, oerr := s.blobSvc.Store().Open(f.SHA256)
			if oerr != nil {
				continue
			}
			bw, cerr := zw.Create("blobs/" + f.SHA256)
			if cerr == nil {
				_, _ = io.Copy(bw, rc)
			}
			_ = rc.Close()
		}
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// POST /api/v1/workspaces/{workspaceID}/export
func (s *Server) handleAPIWorkspaceExportCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := strings.TrimSpace(r.PathValue("workspaceID"))
	ws, err := s.deps.Store.GetWorkspaceByID(r.Context(), wsID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load workspace.", true, nil)
		return
	}
	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID)
	if err != nil || !isWorkspaceAdmin(mem.Role) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace owner or admin access required.", false, nil)
		return
	}

	snap, err := s.deps.Store.ExportWorkspaceSnapshot(r.Context(), ws.ID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to export workspace snapshot.", true, nil)
		return
	}

	zipBytes, err := s.buildExportZip(snap)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to build export archive.", true, nil)
		return
	}

	now := s.nowFn().UTC()
	expAt := now.Add(exportDownloadTTL)
	exportID := ids.New()
	tok, err := s.signExportToken(exportTokenClaims{
		ExportID:    exportID,
		WorkspaceID: ws.ID,
		UserID:      p.UserID,
		ExpiresAt:   expAt,
	})
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to sign export token.", true, nil)
		return
	}

	s.exportsMu.Lock()
	for id, item := range s.exports {
		if !now.Before(item.ExpiresAt) {
			delete(s.exports, id)
		}
	}
	s.exports[exportID] = storedExport{
		WorkspaceID: ws.ID,
		UserID:      p.UserID,
		Slug:        ws.Slug,
		ZipBytes:    zipBytes,
		ExpiresAt:   expAt,
	}
	s.exportsMu.Unlock()

	downloadURL := fmt.Sprintf("/api/v1/exports/%s?token=%s", exportID, url.QueryEscape(tok))
	s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_export_create", "workspace", ws.ID, "allow", ws.ID, map[string]any{"export_id": exportID, "size_bytes": len(zipBytes)})
	writeJSON(w, http.StatusCreated, map[string]any{
		"export_id":    exportID,
		"download_url": downloadURL,
		"expires_at":   expAt.Format(time.RFC3339),
		"size_bytes":   len(zipBytes),
	})
}

// GET /api/v1/exports/{exportID}
func (s *Server) handleAPIWorkspaceExportDownload(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	exportID := strings.TrimSpace(r.PathValue("exportID"))
	tok := strings.TrimSpace(r.URL.Query().Get("token"))
	claims, ok := s.verifyExportToken(tok)
	if !ok || claims.ExportID != exportID {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Invalid or expired export token.", false, nil)
		return
	}
	if claims.UserID != p.UserID {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Export token belongs to another user.", false, nil)
		return
	}

	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), claims.WorkspaceID, p.UserID)
	if err != nil || !isWorkspaceAdmin(mem.Role) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace owner or admin access required.", false, nil)
		return
	}

	s.exportsMu.Lock()
	item, exists := s.exports[exportID]
	s.exportsMu.Unlock()
	if !exists || !s.nowFn().UTC().Before(item.ExpiresAt) {
		writeProblem(w, r, http.StatusGone, "export_expired", "Gone", "Export archive is no longer available.", false, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_export_download", "workspace", item.WorkspaceID, "allow", item.WorkspaceID, map[string]any{"export_id": exportID})
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="metis-export-%s.zip"`, item.Slug))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(item.ZipBytes)
}
