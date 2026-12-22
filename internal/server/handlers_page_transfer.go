package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	maxSubtreePages                  = 5000
	maxSubtreeBundleBytes            = int64(250 << 20)
	maxSubtreeImportUncompressedByte = int64(500 << 20)
	maxSubtreeImportJSONBytes        = int64(64 << 20)
	maxSubtreeZipEntries             = 50000
	transferHTTPTimeout              = 5 * time.Minute
)

func extendTransferDeadlines(w http.ResponseWriter, d time.Duration) {
	if w == nil || d <= 0 {
		return
	}
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(d)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
}

func isTransferTimeoutErr(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

type transferResponse struct {
	Mode                string                `json:"mode"`
	PageID              string                `json:"page_id"`
	FirstPageID         string                `json:"first_page_id"`
	WorkspaceID         string                `json:"workspace_id"`
	WorkspaceSlug       string                `json:"workspace_slug"`
	TargetConnID        string                `json:"target_conn_id,omitempty"`
	SourceDeleted       bool                  `json:"source_deleted"`
	SourceDeleteWarning string                `json:"source_delete_warning,omitempty"`
	ImportedPages       int                   `json:"imported_pages"`
	ImportedRows        int                   `json:"imported_rows"`
	ImportedCollections int                   `json:"imported_collections"`
	ImportedBlocks      int                   `json:"imported_blocks"`
	ImportedFiles       int                   `json:"imported_files"`
	ImportedThreads     int                   `json:"imported_threads"`
	ImportedComments    int                   `json:"imported_comments"`
	Warnings            []store.ImportWarning `json:"warnings"`
}

func parseBoolParam(raw string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	case "0", "false", "no":
		return false
	default:
		return def
	}
}

func (s *Server) verifySubtreeExportReadable(ctx context.Context, w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, rootID string, exp store.WorkspaceExport) bool {
	for _, ep := range exp.Pages {
		if ep.ID == rootID || ep.Kind == "row" {
			continue
		}
		if !ep.Restricted && ep.OwnerMemberID == nil {
			continue
		}
		dpg, err := s.deps.Store.GetPageByID(ctx, ws.ID, ep.ID)
		if err != nil || !s.canViewPageACL(ctx, w, r, ws, mem, dpg) {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to transfer restricted descendant pages.", false, nil)
			return false
		}
	}
	return true
}

func (s *Server) writeSubtreeZipToTempFile(ctx context.Context, exp store.WorkspaceExport) (string, error) {
	tmp, err := os.CreateTemp("", "metis-page-bundle-*.zip")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	lw := &limitedExportWriter{w: tmp, limit: maxSubtreeBundleBytes}
	zw := zip.NewWriter(lw)

	wJSON, err := zw.Create("workspace.json")
	if err != nil {
		return "", err
	}
	enc := json.NewEncoder(wJSON)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(exp); err != nil {
		return "", err
	}

	if s.blobSvc != nil && s.blobSvc.Store() != nil && len(exp.Files) > 0 {
		seen := make(map[string]bool, len(exp.Files))
		files := append([]store.ExportFileRef(nil), exp.Files...)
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
				if errors.Is(oerr, blob.ErrBlobNotFound) || errors.Is(oerr, os.ErrNotExist) {
					if s.logger != nil {
						s.logger.Warn("page bundle skipping missing blob", "sha256", fl.SHA256, "err", oerr)
					}
					continue
				}
				return "", fmt.Errorf("read export blob %s: %w", fl.SHA256, oerr)
			}
			bw, cerr := zw.CreateHeader(&zip.FileHeader{
				Name:   "blobs/" + fl.SHA256,
				Method: zip.Store,
			})
			if cerr != nil {
				_ = rc.Close()
				cancel()
				return "", cerr
			}
			_, copyErr := io.Copy(bw, rc)
			_ = rc.Close()
			cancel()
			if copyErr != nil {
				return "", copyErr
			}
		}
	}

	if err := zw.Close(); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	cleanup = false
	return tmpPath, nil
}

// GET /api/v1/pages/{pageID}/bundle?include_subpages=1|0
func (s *Server) handleAPIPageBundle(w http.ResponseWriter, r *http.Request) {
	extendTransferDeadlines(w, transferHTTPTimeout)
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, page, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		s.logger.Error("page bundle load failed", "request_id", RequestIDFromContext(r.Context()), "page_id", pageID, "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	if page.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, page) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if page.Kind == "row" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Database rows cannot be transferred independently.", false, []FieldError{{Field: "page_id", Code: "invalid_kind"}})
		return
	}

	includeSubpages := parseBoolParam(r.URL.Query().Get("include_subpages"), true)
	exp, err := s.deps.Store.ExportPageSubtreeSnapshot(r.Context(), store.ExportPageSubtreeInput{
		WorkspaceID:     ws.ID,
		RootPageID:      page.ID,
		IncludeSubpages: includeSubpages,
		MaxPages:        maxSubtreePages,
	})
	if errors.Is(err, store.ErrExportTooLarge) {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Page subtree exceeds the maximum page count limit.", false, nil)
		return
	}
	if errors.Is(err, store.ErrInvalidMove) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
		return
	}
	if err != nil {
		s.logger.Error("page bundle snapshot failed", "request_id", RequestIDFromContext(r.Context()), "workspace_id", ws.ID, "page_id", page.ID, "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to export page subtree.", true, nil)
		return
	}
	if !s.verifySubtreeExportReadable(r.Context(), w, r, ws, mem, page.ID, exp) {
		return
	}

	tmpPath, err := s.writeSubtreeZipToTempFile(r.Context(), exp)
	if errors.Is(err, errExportTooLarge) {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Page bundle exceeds 250 MiB limit.", false, nil)
		return
	}
	if err != nil {
		s.logger.Error("page bundle archive failed", "request_id", RequestIDFromContext(r.Context()), "workspace_id", ws.ID, "page_id", page.ID, "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to build page bundle archive.", true, nil)
		return
	}
	defer func() { _ = os.Remove(tmpPath) }()

	// #nosec G304 -- tmpPath is created by os.CreateTemp in writeSubtreeZipToTempFile
	f, err := os.Open(tmpPath)
	if err != nil {
		s.logger.Error("page bundle open failed", "request_id", RequestIDFromContext(r.Context()), "workspace_id", ws.ID, "page_id", page.ID, "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to read page bundle archive.", true, nil)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		s.logger.Error("page bundle stat failed", "request_id", RequestIDFromContext(r.Context()), "workspace_id", ws.ID, "page_id", page.ID, "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to stat page bundle archive.", true, nil)
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="page-bundle.zip"`)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size()))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

// POST /api/v1/workspaces/{workspaceID}/pages/import
func (s *Server) handleAPIPageSubtreeImport(w http.ResponseWriter, r *http.Request) {
	extendTransferDeadlines(w, transferHTTPTimeout)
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
		s.logger.Error("page subtree import workspace load failed", "request_id", RequestIDFromContext(r.Context()), "workspace_id", wsID, "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load workspace.", true, nil)
		return
	}
	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace membership required.", false, nil)
		return
	}

	rateKey := p.SessionID
	if rateKey == "" {
		rateKey = p.UserID
	}
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyUploads, rateKey); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxSubtreeBundleBytes+(1<<20))
	// #nosec G120 -- bounded via http.MaxBytesReader above
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "Payload Too Large", "Page bundle exceeds 250 MiB limit.", false, nil)
			return
		}
		s.logger.Error("page subtree import multipart parse failed", "request_id", RequestIDFromContext(r.Context()), "workspace_id", ws.ID, "err", err)
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid multipart page bundle upload.", false, nil)
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	targetParentID := strings.TrimSpace(r.URL.Query().Get("target_parent_page_id"))
	if targetParentID == "" {
		targetParentID = strings.TrimSpace(r.FormValue("target_parent_page_id"))
	}
	var targetParentPtr *string
	if targetParentID != "" {
		if !ids.IsValid(targetParentID) {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid target_parent_page_id.", false, []FieldError{{Field: "target_parent_page_id", Code: "invalid"}})
			return
		}
		targetParentPtr = &targetParentID
	}
	if !s.canCreatePageInContainer(r.Context(), w, r, ws, mem, targetParentPtr) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to import pages into this destination.", false, nil)
		return
	}

	fh, _, err := r.FormFile("file")
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "file field is required.", false, []FieldError{{Field: "file", Code: "required"}})
		return
	}
	defer fh.Close()

	tmpFile, err := os.CreateTemp("", "metis-page-import-*.zip")
	if err != nil {
		s.logger.Error("page subtree import temp file failed", "request_id", RequestIDFromContext(r.Context()), "workspace_id", ws.ID, "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to stage uploaded archive.", true, nil)
		return
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	written, err := io.Copy(tmpFile, io.LimitReader(fh, maxSubtreeBundleBytes+1))
	if err != nil {
		s.logger.Error("page subtree import upload read failed", "request_id", RequestIDFromContext(r.Context()), "workspace_id", ws.ID, "err", err)
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Unable to read uploaded page bundle.", false, nil)
		return
	}
	if written > maxSubtreeBundleBytes {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "Payload Too Large", "Page bundle exceeds 250 MiB limit.", false, nil)
		return
	}
	if err := tmpFile.Close(); err != nil {
		s.logger.Error("page subtree import temp close failed", "request_id", RequestIDFromContext(r.Context()), "workspace_id", ws.ID, "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to finalize uploaded page bundle.", true, nil)
		return
	}

	zr, err := zip.OpenReader(tmpPath)
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Uploaded file is not a valid ZIP archive.", false, nil)
		return
	}
	defer zr.Close()

	if len(zr.File) > maxSubtreeZipEntries {
		writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Page bundle contains too many entries.", false, nil)
		return
	}

	exp, blobEntries, budget, pCode, pMsg, pStatus, err := scanImportZip(&zr.Reader, maxSubtreeImportUncompressedByte, maxSubtreeImportJSONBytes, maxSubtreePages)
	if err != nil {
		title := "Unprocessable Entity"
		if pStatus == http.StatusRequestEntityTooLarge {
			title = "Payload Too Large"
		}
		writeProblem(w, r, pStatus, pCode, title, pMsg, false, nil)
		return
	}

	summary, err := s.importWorkspaceExportWithOptions(r.Context(), ws, mem, p.UserID, exp, zipBlobOpener(blobEntries), budget, importArchiveOptions{
		TargetParentPageID: targetParentPtr,
		StripPrivacy:       true,
	})
	if errors.Is(err, errImportTooLarge) {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "import_too_large", "Payload Too Large", "Page bundle uncompressed blobs exceed size limit.", false, nil)
		return
	}
	if errors.Is(err, store.ErrInvalidMove) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Destination parent page not found.", false, nil)
		return
	}
	if errors.Is(err, store.ErrForbidden) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Forbidden.", false, nil)
		return
	}
	if err != nil {
		s.logger.Error("page subtree import commit failed", "request_id", RequestIDFromContext(r.Context()), "workspace_id", ws.ID, "pages", len(exp.Pages), "blocks", len(exp.Blocks), "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to import page bundle.", true, nil)
		return
	}

	s.publishTreeInv(r.Context(), ws.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "page_subtree_import", "workspace", ws.ID, "allow", ws.ID, map[string]any{
		"first_page_id":  summary.FirstPageID,
		"imported_pages": summary.ImportedPages,
		"imported_files": summary.ImportedFiles,
	})
	warnings := summary.Warnings
	if warnings == nil {
		warnings = []store.ImportWarning{}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"workspace_id":         ws.ID,
		"workspace_slug":       ws.Slug,
		"first_page_id":        summary.FirstPageID,
		"imported_pages":       summary.ImportedPages,
		"imported_rows":        summary.ImportedRows,
		"imported_collections": summary.ImportedCollections,
		"imported_blocks":      summary.ImportedBlocks,
		"imported_files":       summary.ImportedFiles,
		"imported_threads":     summary.ImportedThreads,
		"imported_comments":    summary.ImportedComments,
		"warnings":             warnings,
	})
}

type transferRequest struct {
	Mode                  string  `json:"mode"`
	IncludeSubpages       *bool   `json:"include_subpages,omitempty"`
	SourceConnID          string  `json:"source_conn_id,omitempty"`
	SourceWorkspaceID     string  `json:"source_workspace_id,omitempty"`
	SourcePageID          string  `json:"source_page_id"`
	TargetConnID          string  `json:"target_conn_id,omitempty"`
	TargetWorkspaceID     string  `json:"target_workspace_id"`
	TargetParentPageID    *string `json:"target_parent_page_id,omitempty"`
	ConfirmRestrictedMove bool    `json:"confirm_restricted_move,omitempty"`
}

// POST /api/v1/transfer
func (s *Server) handleAPIPageTransfer(w http.ResponseWriter, r *http.Request) {
	extendTransferDeadlines(w, transferHTTPTimeout)
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())

	var req transferRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid transfer request JSON.", false, nil)
		return
	}

	req.Mode = strings.ToLower(strings.TrimSpace(req.Mode))
	if req.Mode != "move" && req.Mode != "copy" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "mode must be 'move' or 'copy'.", false, []FieldError{{Field: "mode", Code: "invalid"}})
		return
	}
	includeSubpages := true
	if req.IncludeSubpages != nil {
		includeSubpages = *req.IncludeSubpages
	}
	if req.Mode == "move" && !includeSubpages {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Move always moves the page and all of its subpages.", false, []FieldError{{Field: "include_subpages", Code: "conflict"}})
		return
	}

	req.SourceConnID = strings.TrimSpace(req.SourceConnID)
	req.SourceWorkspaceID = strings.TrimSpace(req.SourceWorkspaceID)
	req.SourcePageID = strings.TrimSpace(req.SourcePageID)
	req.TargetConnID = strings.TrimSpace(req.TargetConnID)
	req.TargetWorkspaceID = strings.TrimSpace(req.TargetWorkspaceID)

	if !ids.IsValid(req.SourcePageID) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "source_page_id must be a valid ID.", false, []FieldError{{Field: "source_page_id", Code: "invalid"}})
		return
	}
	if !ids.IsValid(req.TargetWorkspaceID) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "target_workspace_id must be a valid ID.", false, []FieldError{{Field: "target_workspace_id", Code: "invalid"}})
		return
	}
	if req.SourceConnID != "" && !ids.IsValid(req.SourceConnID) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "source_conn_id is invalid.", false, []FieldError{{Field: "source_conn_id", Code: "invalid"}})
		return
	}
	if req.TargetConnID != "" && !ids.IsValid(req.TargetConnID) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "target_conn_id is invalid.", false, []FieldError{{Field: "target_conn_id", Code: "invalid"}})
		return
	}

	var targetParentPtr *string
	if req.TargetParentPageID != nil && strings.TrimSpace(*req.TargetParentPageID) != "" {
		tp := strings.TrimSpace(*req.TargetParentPageID)
		if !ids.IsValid(tp) {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "target_parent_page_id is invalid.", false, []FieldError{{Field: "target_parent_page_id", Code: "invalid"}})
			return
		}
		targetParentPtr = &tp
	}

	// Same-host local <-> local fast paths (atomic DB move or in-memory copy).
	if req.SourceConnID == "" && req.TargetConnID == "" {
		s.handleLocalPageTransfer(w, r, p.UserID, req, includeSubpages, targetParentPtr)
		return
	}

	// Same remote server move fast path when parent stays null or workspace matches.
	if req.SourceConnID != "" && req.SourceConnID == req.TargetConnID && req.Mode == "move" &&
		(targetParentPtr == nil || req.TargetWorkspaceID == req.SourceWorkspaceID) {
		s.handleSameRemoteMove(w, r, p.UserID, req, targetParentPtr)
		return
	}

	// Cross-host (or remote copy) bundle flow: validate local pre-conditions fail-closed before I/O.
	if req.SourceConnID == "" {
		srcWS, srcMem, srcPage, ok := s.validateLocalTransferSource(w, r, p.UserID, req.SourcePageID, req.Mode == "move")
		if !ok {
			return
		}
		_ = srcWS
		_ = srcMem
		_ = srcPage
	}
	if req.TargetConnID == "" {
		if _, _, ok := s.validateLocalTransferTarget(w, r, p.UserID, req.TargetWorkspaceID, targetParentPtr); !ok {
			return
		}
	}

	zipPath, err := s.obtainTransferBundle(r.Context(), w, r, p.UserID, req.SourceConnID, req.SourcePageID, includeSubpages, req.Mode == "move")
	if err != nil {
		return
	}
	defer func() { _ = os.Remove(zipPath) }() // #nosec G703 -- zipPath returned by writeSubtreeZipToTempFile's os.CreateTemp / download temp helper

	out, err := s.deliverTransferBundle(r.Context(), w, r, p.UserID, req.TargetConnID, req.TargetWorkspaceID, targetParentPtr, zipPath)
	if err != nil {
		return
	}
	if out.FirstPageID == "" || out.ImportedPages < 1 {
		writeProblem(w, r, http.StatusBadGateway, "transfer_incomplete", "Bad Gateway", "Destination import completed without a root page.", true, nil)
		return
	}
	out.Mode = req.Mode
	out.PageID = out.FirstPageID
	out.TargetConnID = req.TargetConnID

	status := http.StatusCreated
	if req.Mode == "move" {
		status = http.StatusOK
		if derr := s.softDeleteTransferSource(r.Context(), p.UserID, req.SourceConnID, req.SourcePageID); derr != nil {
			s.logger.Warn("transfer source cleanup failed after delivery", "request_id", RequestIDFromContext(r.Context()), "source_conn_id", req.SourceConnID, "source_page_id", req.SourcePageID, "err", derr)
			out.SourceDeleted = false
			out.SourceDeleteWarning = "Transferred to destination, but failed to move source page to trash: " + derr.Error()
		} else {
			out.SourceDeleted = true
		}
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "page_transfer", "page", req.SourcePageID, "allow", req.TargetWorkspaceID, map[string]any{
		"mode":             req.Mode,
		"include_subpages": includeSubpages,
		"source_conn_id":   req.SourceConnID,
		"target_conn_id":   req.TargetConnID,
		"target_page_id":   out.FirstPageID,
		"source_deleted":   out.SourceDeleted,
	})
	if out.Warnings == nil {
		out.Warnings = []store.ImportWarning{}
	}
	writeJSON(w, status, out)
}

func (s *Server) validateLocalTransferSource(w http.ResponseWriter, r *http.Request, userID, pageID string, requireDelete bool) (store.Workspace, store.Membership, store.Page, bool) {
	ws, mem, page, err := s.resolveAccessiblePage(r.Context(), userID, pageID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Source page not found.", false, nil)
		return ws, mem, page, false
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load source page.", true, nil)
		return ws, mem, page, false
	}
	if page.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "Source page was moved to trash.", false, nil)
		return ws, mem, page, false
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, page) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Source page not found.", false, nil)
		return ws, mem, page, false
	}
	if page.Kind == "row" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Database rows cannot be transferred independently.", false, nil)
		return ws, mem, page, false
	}
	if requireDelete && !s.canDeletePageACL(r.Context(), w, r, ws, mem, page) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to move this page.", false, nil)
		return ws, mem, page, false
	}
	return ws, mem, page, true
}

func (s *Server) validateLocalTransferTarget(w http.ResponseWriter, r *http.Request, userID, wsID string, targetParent *string) (store.Workspace, store.Membership, bool) {
	ws, err := s.deps.Store.GetWorkspaceByID(r.Context(), wsID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target workspace not found.", false, nil)
		return ws, store.Membership{}, false
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load target workspace.", true, nil)
		return ws, store.Membership{}, false
	}
	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, userID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target workspace not found.", false, nil)
		return ws, store.Membership{}, false
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to verify target workspace access.", true, nil)
		return ws, store.Membership{}, false
	}
	if !s.canCreatePageInContainer(r.Context(), w, r, ws, mem, targetParent) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to write to the target workspace.", false, nil)
		return ws, mem, false
	}
	return ws, mem, true
}

func (s *Server) handleLocalPageTransfer(w http.ResponseWriter, r *http.Request, userID string, req transferRequest, includeSubpages bool, targetParentPtr *string) {
	srcWS, srcMem, srcPage, ok := s.validateLocalTransferSource(w, r, userID, req.SourcePageID, req.Mode == "move")
	if !ok {
		return
	}
	targetWS, targetMem, ok := s.validateLocalTransferTarget(w, r, userID, req.TargetWorkspaceID, targetParentPtr)
	if !ok {
		return
	}

	if req.Mode == "move" {
		if !s.canEditPageACL(r.Context(), w, r, srcWS, srcMem, srcPage) {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to move this page.", false, nil)
			return
		}
		now := s.nowFn().UTC()
		if targetWS.ID == srcWS.ID {
			if !s.checkLeaveRestrictedAncestor(r.Context(), w, r, srcWS, srcMem, srcPage, userID, targetParentPtr, req.ConfirmRestrictedMove) {
				return
			}
			moved, err := s.deps.Store.MovePage(r.Context(), srcWS.ID, srcPage.ID, targetParentPtr, nil, userID, now)
			if errors.Is(err, store.ErrInvalidMove) {
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
				return
			}
			if errors.Is(err, store.ErrNotFound) {
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target parent page not found.", false, nil)
				return
			}
			if err != nil {
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to move page.", true, nil)
				return
			}
			s.publishTreeInv(r.Context(), srcWS.ID)
			writeJSON(w, http.StatusOK, transferResponse{
				Mode:          "move",
				PageID:        moved.ID,
				FirstPageID:   moved.ID,
				WorkspaceID:   targetWS.ID,
				WorkspaceSlug: targetWS.Slug,
				SourceDeleted: false,
				ImportedPages: 1,
				Warnings:      []store.ImportWarning{},
			})
			return
		}

		if targetParentPtr != nil {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Cross-workspace move places the page at target workspace root.", false, []FieldError{{Field: "target_parent_page_id", Code: "conflict"}})
			return
		}
		if !s.canSharePageACL(r.Context(), w, r, srcWS, srcMem, srcPage) {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Moving a page to another workspace requires share permission.", false, nil)
			return
		}
		if !s.checkLeaveRestrictedAncestor(r.Context(), w, r, srcWS, srcMem, srcPage, userID, nil, req.ConfirmRestrictedMove) {
			return
		}
		if verr := s.deps.Store.ValidateMovePageToWorkspace(r.Context(), srcWS.ID, targetWS.ID, srcPage.ID, userID); verr != nil {
			switch {
			case errors.Is(verr, store.ErrForbidden):
				writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to move restricted or shared descendant pages into another workspace.", false, nil)
			case errors.Is(verr, store.ErrInvalidMove):
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", verr.Error(), false, nil)
			case errors.Is(verr, store.ErrNotFound):
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page or target workspace not found.", false, nil)
			default:
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to validate page move.", true, nil)
			}
			return
		}
		hasSharedEmbedded, serr := s.deps.Store.HasSharedEmbeddedCollection(r.Context(), srcWS.ID, srcPage.ID)
		if serr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to inspect embedded collections for move.", true, nil)
			return
		}
		if !hasSharedEmbedded {
			moved, merr := s.deps.Store.MovePageToWorkspace(r.Context(), srcWS.ID, targetWS.ID, srcPage.ID, userID, now)
			if merr != nil {
				if errors.Is(merr, store.ErrInvalidMove) {
					writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", merr.Error(), false, nil)
					return
				}
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to move page to target workspace.", true, nil)
				return
			}
			s.publishTreeInv(r.Context(), srcWS.ID)
			s.publishTreeInv(r.Context(), targetWS.ID)
			writeJSON(w, http.StatusOK, transferResponse{
				Mode:          "move",
				PageID:        moved.ID,
				FirstPageID:   moved.ID,
				WorkspaceID:   targetWS.ID,
				WorkspaceSlug: targetWS.Slug,
				SourceDeleted: false,
				ImportedPages: 1,
				Warnings:      []store.ImportWarning{},
			})
			return
		}
		// If an embedded database is also referenced outside the moved subtree in srcWS, copy its snapshot
		// into targetWS and soft-delete the moved source doc page so unmoved pages keep their database.
		includeSubpages = true
	}

	// Copy locally in-memory without temp ZIP serialization (or move fallback with shared embedded collections).
	exp, err := s.deps.Store.ExportPageSubtreeSnapshot(r.Context(), store.ExportPageSubtreeInput{
		WorkspaceID:     srcWS.ID,
		RootPageID:      srcPage.ID,
		IncludeSubpages: includeSubpages,
		MaxPages:        maxSubtreePages,
	})
	if errors.Is(err, store.ErrExportTooLarge) {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Page subtree exceeds the maximum page count limit.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to prepare page transfer.", true, nil)
		return
	}
	if !s.verifySubtreeExportReadable(r.Context(), w, r, srcWS, srcMem, srcPage.ID, exp) {
		return
	}

	var localBlobOpener blobOpenerFunc
	if s.blobSvc != nil {
		localBlobOpener = func(sha string) (io.ReadCloser, error) {
			rc, _, oerr := s.blobSvc.OpenStream(r.Context(), sha)
			return rc, oerr
		}
	}
	summary, err := s.importWorkspaceExportWithOptions(r.Context(), targetWS, targetMem, userID, &exp, localBlobOpener, maxSubtreeImportUncompressedByte, importArchiveOptions{
		TargetParentPageID: targetParentPtr,
		StripPrivacy:       true,
	})
	if errors.Is(err, store.ErrInvalidMove) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target parent page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to transfer page.", true, nil)
		return
	}

	sourceDeleted := false
	sourceDeleteWarning := ""
	statusCode := http.StatusCreated
	if req.Mode == "move" {
		statusCode = http.StatusOK
		if summary.FirstPageID != "" && summary.ImportedPages >= 1 {
			if derr := s.softDeleteTransferSource(r.Context(), userID, "", srcPage.ID); derr != nil {
				sourceDeleteWarning = "Transferred to destination, but failed to move source page to trash: " + derr.Error()
			} else {
				sourceDeleted = true
			}
		}
	}

	s.publishTreeInv(r.Context(), targetWS.ID)
	warnings := summary.Warnings
	if warnings == nil {
		warnings = []store.ImportWarning{}
	}
	writeJSON(w, statusCode, transferResponse{
		Mode:                req.Mode,
		PageID:              summary.FirstPageID,
		FirstPageID:         summary.FirstPageID,
		WorkspaceID:         targetWS.ID,
		WorkspaceSlug:       targetWS.Slug,
		SourceDeleted:       sourceDeleted,
		SourceDeleteWarning: sourceDeleteWarning,
		ImportedPages:       summary.ImportedPages,
		ImportedRows:        summary.ImportedRows,
		ImportedCollections: summary.ImportedCollections,
		ImportedBlocks:      summary.ImportedBlocks,
		ImportedFiles:       summary.ImportedFiles,
		ImportedThreads:     summary.ImportedThreads,
		ImportedComments:    summary.ImportedComments,
		Warnings:            warnings,
	})
}

func (s *Server) handleSameRemoteMove(w http.ResponseWriter, r *http.Request, userID string, req transferRequest, targetParentPtr *string) {
	rc, target, tok, ok := s.loadValidatedRemoteConnection(w, r, userID, req.TargetConnID)
	if !ok {
		return
	}
	_ = rc

	payload := map[string]any{}
	if targetParentPtr != nil {
		payload["parent_page_id"] = *targetParentPtr
	} else {
		payload["parent_page_id"] = nil
	}
	if req.TargetWorkspaceID != "" && req.TargetWorkspaceID != req.SourceWorkspaceID {
		payload["workspace_id"] = req.TargetWorkspaceID
	}
	if req.ConfirmRestrictedMove {
		payload["confirm_restricted_move"] = true
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to encode remote move request.", true, nil)
		return
	}

	endpoint := target.NormURL + "/api/v1/pages/" + url.PathEscape(req.SourcePageID)
	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPatch, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Unable to build remote request.", false, nil)
		return
	}
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	client := federationTransferHTTPClientForTarget(target)
	defer client.CloseIdleConnections()
	resp, err := client.Do(httpReq)
	if err != nil {
		writeProblem(w, r, http.StatusBadGateway, "remote_unreachable", "Bad Gateway", "Unable to reach remote server.", true, nil)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		s.forwardRemoteProblem(w, r, resp)
		return
	}

	var patchResp struct {
		ID            string `json:"id"`
		WorkspaceID   string `json:"workspace_id"`
		WorkspaceSlug string `json:"workspace_slug"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&patchResp); err != nil {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Invalid response from remote server.", true, nil)
		return
	}
	pid := patchResp.ID
	if pid == "" {
		pid = req.SourcePageID
	}
	wsID := patchResp.WorkspaceID
	if wsID == "" {
		wsID = req.TargetWorkspaceID
	}
	writeJSON(w, http.StatusOK, transferResponse{
		Mode:          "move",
		PageID:        pid,
		FirstPageID:   pid,
		WorkspaceID:   wsID,
		WorkspaceSlug: patchResp.WorkspaceSlug,
		TargetConnID:  req.TargetConnID,
		SourceDeleted: false,
		ImportedPages: 1,
		Warnings:      []store.ImportWarning{},
	})
}

func (s *Server) obtainTransferBundle(ctx context.Context, w http.ResponseWriter, r *http.Request, userID, connID, pageID string, includeSubpages, requireDelete bool) (string, error) {
	if connID == "" {
		ws, mem, page, ok := s.validateLocalTransferSource(w, r, userID, pageID, requireDelete)
		if !ok {
			return "", errors.New("source validation failed")
		}
		exp, err := s.deps.Store.ExportPageSubtreeSnapshot(ctx, store.ExportPageSubtreeInput{
			WorkspaceID:     ws.ID,
			RootPageID:      page.ID,
			IncludeSubpages: includeSubpages,
			MaxPages:        maxSubtreePages,
		})
		if errors.Is(err, store.ErrExportTooLarge) {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Page subtree exceeds the maximum page count limit.", false, nil)
			return "", err
		}
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to export source subtree.", true, nil)
			return "", err
		}
		if !s.verifySubtreeExportReadable(ctx, w, r, ws, mem, page.ID, exp) {
			return "", errors.New("restricted descendant denied")
		}
		zipPath, err := s.writeSubtreeZipToTempFile(ctx, exp)
		if errors.Is(err, errExportTooLarge) {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Page bundle exceeds 250 MiB limit.", false, nil)
			return "", err
		}
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to build page bundle archive.", true, nil)
			return "", err
		}
		return zipPath, nil
	}

	_, target, tok, ok := s.loadValidatedRemoteConnection(w, r, userID, connID)
	if !ok {
		return "", errors.New("remote connection invalid")
	}

	incStr := "0"
	if includeSubpages {
		incStr = "1"
	}
	endpoint := target.NormURL + "/api/v1/pages/" + url.PathEscape(pageID) + "/bundle?include_subpages=" + incStr
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Unable to build remote bundle request.", false, nil)
		return "", err
	}
	httpReq.Header.Set("Authorization", "Bearer "+tok)

	client := federationTransferHTTPClientForTarget(target)
	defer client.CloseIdleConnections()
	resp, err := client.Do(httpReq)
	if err != nil {
		s.logger.Error("transfer source bundle fetch failed", "request_id", RequestIDFromContext(r.Context()), "source_conn_id", connID, "source_page_id", pageID, "err", err)
		if isTransferTimeoutErr(err) {
			writeProblem(w, r, http.StatusGatewayTimeout, "remote_timeout", "Gateway Timeout", "Transfer timed out while communicating with the remote server.", true, nil)
		} else {
			writeProblem(w, r, http.StatusBadGateway, "remote_unreachable", "Bad Gateway", "Unable to download page bundle from source server.", true, nil)
		}
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		s.logger.Error("transfer source bundle rejected", "request_id", RequestIDFromContext(r.Context()), "source_conn_id", connID, "source_page_id", pageID, "status", resp.StatusCode)
		s.forwardRemoteProblem(w, r, resp)
		return "", errors.New("remote bundle fetch failed")
	}

	tmp, err := os.CreateTemp("", "metis-remote-bundle-*.zip")
	if err != nil {
		s.logger.Error("transfer source bundle stage failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to stage remote bundle.", true, nil)
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := io.Copy(tmp, io.LimitReader(resp.Body, maxSubtreeBundleBytes+1))
	if err != nil {
		s.logger.Error("transfer source bundle stream failed", "request_id", RequestIDFromContext(r.Context()), "source_conn_id", connID, "source_page_id", pageID, "err", err)
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Interrupted reading page bundle from source server.", true, nil)
		return "", err
	}
	if written > maxSubtreeBundleBytes {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Remote page bundle exceeds 250 MiB limit.", false, nil)
		return "", errExportTooLarge
	}
	if err := tmp.Close(); err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to close remote bundle file.", true, nil)
		return "", err
	}
	cleanup = false
	return tmpPath, nil
}

func (s *Server) deliverTransferBundle(ctx context.Context, w http.ResponseWriter, r *http.Request, userID, targetConnID, targetWSID string, targetParentPtr *string, zipPath string) (transferResponse, error) {
	var out transferResponse

	if targetConnID == "" {
		ws, mem, ok := s.validateLocalTransferTarget(w, r, userID, targetWSID, targetParentPtr)
		if !ok {
			return out, errors.New("target validation failed")
		}
		zr, err := zip.OpenReader(zipPath)
		if err != nil {
			writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Transferred page bundle is not a valid ZIP archive.", false, nil)
			return out, err
		}
		defer zr.Close()
		if len(zr.File) > maxSubtreeZipEntries {
			writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Transferred page bundle has too many entries.", false, nil)
			return out, errors.New("too many zip entries")
		}
		exp, blobEntries, budget, pCode, pMsg, pStatus, err := scanImportZip(&zr.Reader, maxSubtreeImportUncompressedByte, maxSubtreeImportJSONBytes, maxSubtreePages)
		if err != nil {
			title := "Unprocessable Entity"
			if pStatus == http.StatusRequestEntityTooLarge {
				title = "Payload Too Large"
			}
			writeProblem(w, r, pStatus, pCode, title, pMsg, false, nil)
			return out, err
		}
		summary, err := s.importWorkspaceExportWithOptions(ctx, ws, mem, userID, exp, zipBlobOpener(blobEntries), budget, importArchiveOptions{
			TargetParentPageID: targetParentPtr,
			StripPrivacy:       true,
		})
		if err != nil {
			switch {
			case errors.Is(err, errImportTooLarge):
				writeProblem(w, r, http.StatusRequestEntityTooLarge, "import_too_large", "Payload Too Large", "Page bundle exceeds destination size limit.", false, nil)
			case errors.Is(err, store.ErrInvalidMove):
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
			case errors.Is(err, store.ErrNotFound):
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target parent page not found.", false, nil)
			default:
				s.logger.Error("transfer local delivery import failed", "request_id", RequestIDFromContext(r.Context()), "target_workspace_id", targetWSID, "pages", len(exp.Pages), "blocks", len(exp.Blocks), "err", err)
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to import page bundle locally.", true, nil)
			}
			return out, err
		}
		s.publishTreeInv(ctx, ws.ID)
		return transferResponse{
			FirstPageID:         summary.FirstPageID,
			WorkspaceID:         ws.ID,
			WorkspaceSlug:       ws.Slug,
			ImportedPages:       summary.ImportedPages,
			ImportedRows:        summary.ImportedRows,
			ImportedCollections: summary.ImportedCollections,
			ImportedBlocks:      summary.ImportedBlocks,
			ImportedFiles:       summary.ImportedFiles,
			ImportedThreads:     summary.ImportedThreads,
			ImportedComments:    summary.ImportedComments,
			Warnings:            summary.Warnings,
		}, nil
	}

	_, target, tok, ok := s.loadValidatedRemoteConnection(w, r, userID, targetConnID)
	if !ok {
		return out, errors.New("target connection invalid")
	}

	// #nosec G304,G703 -- zipPath is created by our own os.CreateTemp helper
	f, err := os.Open(zipPath)
	if err != nil {
		s.logger.Error("transfer staged bundle open failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to open staged page bundle.", true, nil)
		return out, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		s.logger.Error("transfer staged bundle stat failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to stat staged page bundle.", true, nil)
		return out, err
	}

	var prefix bytes.Buffer
	mw := multipart.NewWriter(&prefix)
	if targetParentPtr != nil && *targetParentPtr != "" {
		if err := mw.WriteField("target_parent_page_id", *targetParentPtr); err != nil {
			s.logger.Error("transfer multipart field failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to encode transfer destination.", true, nil)
			return out, err
		}
	}
	if _, err := mw.CreateFormFile("file", "page-bundle.zip"); err != nil {
		s.logger.Error("transfer multipart header failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to encode transfer archive header.", true, nil)
		return out, err
	}
	suffix := []byte("\r\n--" + mw.Boundary() + "--\r\n")
	bodyReader := io.MultiReader(bytes.NewReader(prefix.Bytes()), f, bytes.NewReader(suffix))

	endpoint := target.NormURL + "/api/v1/workspaces/" + url.PathEscape(targetWSID) + "/pages/import"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bodyReader)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Unable to build remote import request.", false, nil)
		return out, err
	}
	httpReq.ContentLength = int64(prefix.Len()) + info.Size() + int64(len(suffix))
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	httpReq.Header.Set("Accept", "application/json")

	client := federationTransferHTTPClientForTarget(target)
	defer client.CloseIdleConnections()
	// #nosec G704 -- target was validated by loadValidatedRemoteConnection via resolveAndValidateRemoteURL; transport is IP-pinned and redirects are disabled
	resp, err := client.Do(httpReq)
	if err != nil {
		s.logger.Error("transfer remote upload failed", "request_id", RequestIDFromContext(r.Context()), "target_conn_id", targetConnID, "target_workspace_id", targetWSID, "content_length", httpReq.ContentLength, "err", err)
		if isTransferTimeoutErr(err) {
			writeProblem(w, r, http.StatusGatewayTimeout, "remote_timeout", "Gateway Timeout", "Transfer timed out while communicating with the remote server.", true, nil)
		} else {
			writeProblem(w, r, http.StatusBadGateway, "remote_unreachable", "Bad Gateway", "Unable to upload page bundle to target server.", true, nil)
		}
		return out, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		s.logger.Error("transfer remote import rejected", "request_id", RequestIDFromContext(r.Context()), "target_conn_id", targetConnID, "target_workspace_id", targetWSID, "status", resp.StatusCode)
		s.forwardRemoteProblem(w, r, resp)
		return out, errors.New("remote import rejected")
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		s.logger.Error("transfer remote response decode failed", "request_id", RequestIDFromContext(r.Context()), "target_conn_id", targetConnID, "err", err)
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Invalid response from destination server.", true, nil)
		return out, err
	}
	return out, nil
}

func (s *Server) softDeleteTransferSource(ctx context.Context, userID, connID, pageID string) error {
	if connID == "" {
		ws, _, _, err := s.resolveAccessiblePage(ctx, userID, pageID)
		if err != nil {
			return err
		}
		if err := s.deps.Store.DeletePageSoft(ctx, ws.ID, pageID, userID, s.nowFn().UTC()); err != nil {
			return err
		}
		s.publishTreeInv(ctx, ws.ID)
		return nil
	}

	rc, err := s.deps.Store.GetRemoteConnection(ctx, userID, connID)
	if err != nil {
		return err
	}
	target, err := resolveAndValidateRemoteURL(rc.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		return err
	}
	tok, err := s.ensureValidRemoteToken(ctx, rc)
	if err != nil || tok == "" {
		return errors.New("missing remote access token")
	}
	endpoint := target.NormURL + "/api/v1/pages/" + url.PathEscape(pageID)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	client := federationHTTPClientForTarget(target)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("remote source delete returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func (s *Server) loadValidatedRemoteConnection(w http.ResponseWriter, r *http.Request, userID, connID string) (store.RemoteConnection, validatedRemoteTarget, string, bool) {
	rc, err := s.deps.Store.GetRemoteConnection(r.Context(), userID, connID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote server connection not found.", false, nil)
		return store.RemoteConnection{}, validatedRemoteTarget{}, "", false
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load remote server connection.", true, nil)
		return store.RemoteConnection{}, validatedRemoteTarget{}, "", false
	}
	target, err := resolveAndValidateRemoteURL(rc.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, "invalid_remote_url", "Bad Request", "Remote server URL failed network policy validation.", false, nil)
		return rc, validatedRemoteTarget{}, "", false
	}
	tok, err := s.ensureValidRemoteToken(r.Context(), rc)
	if err != nil || tok == "" {
		writeProblem(w, r, http.StatusUnauthorized, "remote_auth_required", "Unauthorized", "Remote server authentication expired or missing. Reconnect in Settings.", false, nil)
		return rc, target, "", false
	}
	return rc, target, tok, true
}

func (s *Server) forwardRemoteProblem(w http.ResponseWriter, r *http.Request, resp *http.Response) {
	var prob struct {
		Code      string       `json:"code"`
		Type      string       `json:"type"`
		Title     string       `json:"title"`
		Detail    string       `json:"detail"`
		Retryable bool         `json:"retryable"`
		Errors    []FieldError `json:"errors"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err := json.Unmarshal(raw, &prob); err == nil && (prob.Detail != "" || prob.Title != "") {
		title := prob.Title
		if title == "" {
			title = http.StatusText(resp.StatusCode)
		}
		code := prob.Code
		if code == "" {
			code = strings.TrimPrefix(prob.Type, "https://metis.example/errors/")
		}
		if code == "" {
			code = "remote_error"
		}
		writeProblem(w, r, resp.StatusCode, code, title, prob.Detail, prob.Retryable, prob.Errors)
		return
	}
	writeProblem(w, r, resp.StatusCode, "remote_error", http.StatusText(resp.StatusCode), fmt.Sprintf("Remote server returned HTTP %d.", resp.StatusCode), resp.StatusCode >= 500, nil)
}
