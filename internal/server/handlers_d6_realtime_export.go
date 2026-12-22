package server

import (
	"archive/zip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	exportDownloadTTL     = 24 * time.Hour
	defaultMaxExportBytes = int64(256 << 20) // 256 MiB disk-backed export cap
	maxConcurrentExports  = int32(2)
	exportBlobReadTimeout = 30 * time.Second
)

var errExportTooLarge = errors.New("workspace export exceeds maximum allowed size")

type storedExport struct {
	WorkspaceID string
	UserID      string
	Slug        string
	FilePath    string
	SizeBytes   int64
	ExpiresAt   time.Time
}

type exportTokenClaims struct {
	ExportID    string    `json:"eid"`
	WorkspaceID string    `json:"ws"`
	UserID      string    `json:"uid"`
	Slug        string    `json:"slug,omitempty"`
	ExpiresAt   time.Time `json:"exp"`
}

func (s *Server) useSharedBlobExports(isStandalone bool) bool {
	if isStandalone || s.blobSvc == nil || s.blobSvc.Store() == nil {
		return false
	}
	backend := s.blobSvc.Store().Backend()
	if backend == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(s.deps.Config.BlobBackend), "s3") {
		return true
	}
	_, isLocal := backend.(*blob.LocalFSBackend)
	return !isLocal
}

func (s *Server) authorizeRealtimeTopic(ctx context.Context, userID, workspaceID, topic string) bool {
	s.ensureClusterHooks()
	if userID == "" || workspaceID == "" || topic == "" {
		return false
	}
	u, err := s.deps.Store.GetUserByID(ctx, userID)
	if err != nil || u.DeactivatedAt != nil {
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
		if targetWS == "" || targetWS != workspaceID {
			return false
		}
		if s.hub != nil && !s.hub.AllowWorkspacePresence(workspaceID) {
			return false
		}
		return true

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
		return s.deps.Store.GetPageVersion(ctx, pageID)
	case strings.HasPrefix(topic, "tree:"):
		wsID := strings.TrimPrefix(topic, "tree:")
		if wsID == "" {
			return 0
		}
		return s.deps.Store.GetWorkspaceTreeVersion(ctx, wsID)
	case strings.HasPrefix(topic, "inbox:"):
		uid := strings.TrimPrefix(topic, "inbox:")
		if uid == "" {
			return 0
		}
		return s.deps.Store.CountUnreadNotificationsForUser(ctx, uid)
	default:
		return 0
	}
}

func (s *Server) validateRealtimeSession(ctx context.Context, sessionID, userID string) bool {
	s.ensureClusterHooks()
	if sessionID == "" || userID == "" {
		return false
	}
	return s.deps.Store.IsSessionActive(ctx, sessionID, userID, s.nowFn().UTC())
}

func (s *Server) publishPageACLChanged(ctx context.Context, wsID, pageID string) {
	s.ensureClusterHooks()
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
	s.ensureClusterHooks()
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
	s.ensureClusterHooks()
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

type limitedExportWriter struct {
	w       io.Writer
	limit   int64
	written int64
}

func (l *limitedExportWriter) Write(p []byte) (int, error) {
	if l.limit > 0 && l.written+int64(len(p)) > l.limit {
		return 0, errExportTooLarge
	}
	n, err := l.w.Write(p)
	l.written += int64(n)
	return n, err
}

func (s *Server) exportDir() string {
	base := s.deps.Store.DataDir()
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "exports")
}

func (s *Server) exportSizeCap() int64 {
	if s.maxExportBytes > 0 {
		return s.maxExportBytes
	}
	return defaultMaxExportBytes
}

// CleanupExpiredExports deletes expired export archives from both memory and disk.
func (s *Server) CleanupExpiredExports(now time.Time) {
	now = now.UTC()
	s.exportsMu.Lock()
	for id, item := range s.exports {
		if !now.Before(item.ExpiresAt) {
			if item.FilePath != "" {
				_ = os.Remove(item.FilePath)
			}
			delete(s.exports, id)
		}
	}
	s.exportsMu.Unlock()

	// Also sweep any orphaned on-disk export files whose mtime is older than exportDownloadTTL.
	if entries, err := os.ReadDir(s.exportDir()); err == nil {
		cutoff := now.Add(-exportDownloadTTL)
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), "export-") {
				continue
			}
			if info, ierr := entry.Info(); ierr == nil && info.ModTime().UTC().Before(cutoff) {
				_ = os.Remove(filepath.Join(s.exportDir(), entry.Name()))
			}
		}
	}
}

func (s *Server) writeExportZipToDisk(ctx context.Context, exportID, workspaceID string) (string, int64, error) {
	dir := s.exportDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", 0, err
	}
	destPath := filepath.Join(dir, "export-"+exportID+".zip")
	// #nosec G304 -- destPath is exportDir() plus a server-generated export ID
	f, err := os.OpenFile(destPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", 0, err
	}
	cleanup := true
	defer func() {
		_ = f.Close()
		if cleanup {
			_ = os.Remove(destPath)
		}
	}()

	lw := &limitedExportWriter{w: f, limit: s.exportSizeCap()}
	zw := zip.NewWriter(lw)

	wJSON, err := zw.Create("workspace.json")
	if err != nil {
		return "", 0, err
	}
	pages, files, err := s.deps.Store.StreamWorkspaceExportJSON(ctx, workspaceID, wJSON, 250_000)
	if err != nil {
		if errors.Is(err, store.ErrExportTooLarge) {
			return "", 0, errExportTooLarge
		}
		return "", 0, err
	}

	for _, pg := range pages {
		slug := strings.TrimSpace(pg.Slug)
		if slug == "" {
			slug = pg.ID
		}
		slug = strings.ReplaceAll(slug, "/", "-")
		slug = strings.ReplaceAll(slug, "..", "")
		name := fmt.Sprintf("pages/%s-%s.md", slug, pg.ID)
		pw, err := zw.Create(name)
		if err != nil {
			return "", 0, err
		}
		var md strings.Builder
		md.WriteString("# ")
		md.WriteString(fallbackTitle(pg.Title))
		md.WriteString("\n\n")
		pgBlocks, _ := s.deps.Store.ListLiveBlocksByPage(ctx, pg.ID)
		for _, b := range pgBlocks {
			rendered := block.ExportMarkdown(b.Type, json.RawMessage(b.Props), b.PlainText, b.Depth)
			if strings.TrimSpace(rendered) == "" {
				continue
			}
			md.WriteString(rendered)
			if !strings.HasSuffix(rendered, "\n\n") {
				if strings.HasSuffix(rendered, "\n") {
					md.WriteByte('\n')
				} else {
					md.WriteString("\n\n")
				}
			}
		}
		if _, err := io.WriteString(pw, md.String()); err != nil {
			return "", 0, err
		}
	}

	if s.blobSvc != nil && s.blobSvc.Store() != nil {
		seen := make(map[string]bool)
		sort.Slice(files, func(i, j int) bool { return files[i].SHA256 < files[j].SHA256 })
		for _, fl := range files {
			if fl.SHA256 == "" || seen[fl.SHA256] {
				continue
			}
			seen[fl.SHA256] = true
			blobCtx, cancel := context.WithTimeout(ctx, exportBlobReadTimeout)
			rc, _, oerr := s.blobSvc.OpenStream(blobCtx, fl.SHA256)
			if oerr != nil {
				cancel()
				return "", 0, fmt.Errorf("read export blob %s: %w", fl.SHA256, oerr)
			}
			bw, cerr := zw.CreateHeader(&zip.FileHeader{
				Name:   "blobs/" + fl.SHA256,
				Method: zip.Store,
			})
			if cerr != nil {
				_ = rc.Close()
				cancel()
				return "", 0, cerr
			}
			_, copyErr := io.Copy(bw, rc)
			_ = rc.Close()
			cancel()
			if copyErr != nil {
				return "", 0, copyErr
			}
		}
	}

	if err := zw.Close(); err != nil {
		return "", 0, err
	}
	if err := f.Sync(); err != nil {
		return "", 0, err
	}
	cleanup = false
	return destPath, lw.written, nil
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

	if cur := atomic.AddInt32(&s.activeExports, 1); cur > maxConcurrentExports {
		atomic.AddInt32(&s.activeExports, -1)
		writeProblem(w, r, http.StatusTooManyRequests, "export_busy", "Too Many Requests", "Too many concurrent workspace exports in progress.", true, nil)
		return
	}
	defer atomic.AddInt32(&s.activeExports, -1)

	now := s.nowFn().UTC()
	s.CleanupExpiredExports(now)

	exportID := ids.New()
	filePath, sizeBytes, err := s.writeExportZipToDisk(r.Context(), exportID, ws.ID)
	if errors.Is(err, errExportTooLarge) {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Workspace export exceeds the maximum archive size limit.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to build export archive.", true, nil)
		return
	}

	expAt := now.Add(exportDownloadTTL)
	tok, err := s.signExportToken(exportTokenClaims{
		ExportID:    exportID,
		WorkspaceID: ws.ID,
		UserID:      p.UserID,
		Slug:        ws.Slug,
		ExpiresAt:   expAt,
	})
	if err != nil {
		_ = os.Remove(filePath)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to sign export token.", true, nil)
		return
	}

	if s.useSharedBlobExports(p.IsStandalone) {
		// #nosec G304 -- filePath is built in writeExportZipToDisk from s.exportDir() and server-generated exportID
		f, ferr := os.Open(filePath)
		if ferr != nil {
			_ = os.Remove(filePath)
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to stage export archive.", true, nil)
			return
		}
		_, putErr := s.blobSvc.Store().Backend().Put(r.Context(), "exports/"+exportID+".zip", f)
		_ = f.Close()
		_ = os.Remove(filePath)
		if putErr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to store export archive.", true, nil)
			return
		}
	} else {
		s.exportsMu.Lock()
		s.exports[exportID] = storedExport{
			WorkspaceID: ws.ID,
			UserID:      p.UserID,
			Slug:        ws.Slug,
			FilePath:    filePath,
			SizeBytes:   sizeBytes,
			ExpiresAt:   expAt,
		}
		s.exportsMu.Unlock()
	}

	downloadURL := fmt.Sprintf("/api/v1/exports/%s", exportID)
	secureCookie := auth.ShouldUseSecureCookie(r, s.deps.Config.BaseURL, s.deps.Config.Dev)
	// #nosec G124 -- Secure computed via ShouldUseSecureCookie; HttpOnly and SameSite=Strict set explicitly
	http.SetCookie(w, &http.Cookie{
		Name:     "metis_export_tok",
		Value:    tok,
		Path:     downloadURL,
		HttpOnly: true,
		Secure:   secureCookie,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(exportDownloadTTL.Seconds()),
	})
	s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_export_create", "workspace", ws.ID, "allow", ws.ID, map[string]any{"export_id": exportID, "size_bytes": sizeBytes})
	writeJSON(w, http.StatusCreated, map[string]any{
		"export_id":    exportID,
		"download_url": downloadURL,
		"expires_at":   expAt.Format(time.RFC3339),
		"size_bytes":   sizeBytes,
	})
}

// GET /api/v1/exports/{exportID}
func (s *Server) handleAPIWorkspaceExportDownload(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	exportID := strings.TrimSpace(r.PathValue("exportID"))
	if r.URL.Query().Get("token") != "" {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Export tokens must not be passed in the URL query string.", false, nil)
		return
	}

	var item storedExport
	var exists bool
	if p.IsStandalone {
		// In zero-port standalone desktop mode, internal /_desktop/open-file sub-requests run in-process
		// without path-scoped Secure cookies; bind authorization directly to the standalone local owner.
		s.exportsMu.Lock()
		peek, ok := s.exports[exportID]
		s.exportsMu.Unlock()
		if !ok || !s.nowFn().UTC().Before(peek.ExpiresAt) || peek.FilePath == "" {
			if ok && peek.FilePath != "" {
				s.exportsMu.Lock()
				delete(s.exports, exportID)
				s.exportsMu.Unlock()
				_ = os.Remove(peek.FilePath)
			}
			writeProblem(w, r, http.StatusGone, "export_expired", "Gone", "Export archive is no longer available.", false, nil)
			return
		}
		if peek.UserID != p.UserID {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Export token belongs to another user.", false, nil)
			return
		}
		mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), peek.WorkspaceID, p.UserID)
		if err != nil || !isWorkspaceAdmin(mem.Role) {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace owner or admin access required.", false, nil)
			return
		}
		s.exportsMu.Lock()
		item, exists = s.exports[exportID]
		if exists {
			delete(s.exports, exportID)
		}
		s.exportsMu.Unlock()
	} else {
		var tok string
		if c, err := r.Cookie("metis_export_tok"); err == nil {
			tok = strings.TrimSpace(c.Value)
		}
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

		if s.useSharedBlobExports(false) {
			secureCookie := auth.ShouldUseSecureCookie(r, s.deps.Config.BaseURL, s.deps.Config.Dev)
			// #nosec G124 -- Secure computed via ShouldUseSecureCookie; HttpOnly and SameSite=Strict set explicitly
			http.SetCookie(w, &http.Cookie{
				Name:     "metis_export_tok",
				Value:    "",
				Path:     fmt.Sprintf("/api/v1/exports/%s", exportID),
				HttpOnly: true,
				Secure:   secureCookie,
				SameSite: http.SameSiteStrictMode,
				MaxAge:   -1,
			})

			if s.hub != nil && s.hub.Broker() != nil {
				ttlRemaining := claims.ExpiresAt.Sub(s.nowFn().UTC())
				if ttlRemaining < time.Second {
					ttlRemaining = time.Second
				}
				claimed, berr := s.hub.Broker().ConsumeTicket(r.Context(), "export:"+exportID, ttlRemaining)
				if berr != nil || !claimed {
					writeProblem(w, r, http.StatusGone, "export_expired", "Gone", "Export archive is no longer available.", false, nil)
					return
				}
			}

			key := "exports/" + exportID + ".zip"
			backend := s.blobSvc.Store().Backend()
			rc, _, oerr := backend.Open(r.Context(), key)
			if oerr != nil || errors.Is(oerr, blob.ErrBlobNotFound) {
				writeProblem(w, r, http.StatusGone, "export_expired", "Gone", "Export archive is no longer available.", false, nil)
				return
			}
			defer func() {
				_ = rc.Close()
				_ = backend.Delete(context.Background(), key)
			}()

			slug := strings.TrimSpace(claims.Slug)
			if slug == "" {
				slug = claims.WorkspaceID
			}
			s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_export_download", "workspace", claims.WorkspaceID, "allow", claims.WorkspaceID, map[string]any{"export_id": exportID})
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="metis-export-%s.zip"`, slug))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "private, no-store")
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, rc)
			return
		}

		// Consume the export one-time atomically to prevent token replay (F13).
		s.exportsMu.Lock()
		item, exists = s.exports[exportID]
		if exists {
			delete(s.exports, exportID)
		}
		s.exportsMu.Unlock()
	}

	secureCookie := auth.ShouldUseSecureCookie(r, s.deps.Config.BaseURL, s.deps.Config.Dev)
	// #nosec G124 -- Secure computed via ShouldUseSecureCookie; HttpOnly and SameSite=Strict set explicitly
	http.SetCookie(w, &http.Cookie{
		Name:     "metis_export_tok",
		Value:    "",
		Path:     fmt.Sprintf("/api/v1/exports/%s", exportID),
		HttpOnly: true,
		Secure:   secureCookie,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	if !exists || !s.nowFn().UTC().Before(item.ExpiresAt) || item.FilePath == "" {
		if item.FilePath != "" {
			_ = os.Remove(item.FilePath)
		}
		writeProblem(w, r, http.StatusGone, "export_expired", "Gone", "Export archive is no longer available.", false, nil)
		return
	}

	f, err := os.Open(item.FilePath)
	if err != nil {
		writeProblem(w, r, http.StatusGone, "export_expired", "Gone", "Export archive is no longer available.", false, nil)
		return
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(item.FilePath)
	}()

	s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_export_download", "workspace", item.WorkspaceID, "allow", item.WorkspaceID, map[string]any{"export_id": exportID})
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="metis-export-%s.zip"`, item.Slug))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}
