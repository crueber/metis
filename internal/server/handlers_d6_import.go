package server

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	maxImportArchiveBytes      = int64(50 << 20)
	maxImportUncompressedBytes = int64(100 << 20)
	maxImportJSONBytes         = int64(32 << 20)
	maxImportZipEntries        = 5000
	maxImportPages             = 2000
	maxImportBlocksPerBatch    = 50
)

var errImportTooLarge = errors.New("workspace import exceeds uncompressed size limit")

// POST /api/v1/workspaces/{workspaceID}/import
func (s *Server) handleAPIWorkspaceImport(w http.ResponseWriter, r *http.Request) {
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

	rateKey := p.SessionID
	if rateKey == "" {
		rateKey = p.UserID
	}
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyUploads, rateKey); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxImportArchiveBytes+256*1024)
	// #nosec G120 -- body is bounded immediately above via http.MaxBytesReader
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "Payload Too Large", "Workspace archive exceeds 50 MiB limit.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid multipart workspace archive upload.", false, nil)
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	fh, _, err := r.FormFile("file")
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "file field is required.", false, []FieldError{{Field: "file", Code: "required"}})
		return
	}
	defer fh.Close()

	tmpFile, err := os.CreateTemp("", "metis-import-*.zip")
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to stage uploaded archive.", true, nil)
		return
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	written, err := io.Copy(tmpFile, io.LimitReader(fh, maxImportArchiveBytes+1))
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Unable to read uploaded archive.", false, nil)
		return
	}
	if written > maxImportArchiveBytes {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "Payload Too Large", "Workspace archive exceeds 50 MiB limit.", false, nil)
		return
	}
	if err := tmpFile.Close(); err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to finalize uploaded archive.", true, nil)
		return
	}

	zr, err := zip.OpenReader(tmpPath)
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Uploaded file is not a valid ZIP archive.", false, nil)
		return
	}
	defer zr.Close()

	if len(zr.File) > maxImportZipEntries {
		writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Workspace archive contains too many entries.", false, nil)
		return
	}

	var wsJSONEntry *zip.File
	blobEntries := make(map[string]*zip.File)
	for _, zf := range zr.File {
		name := strings.ReplaceAll(strings.TrimSpace(zf.Name), "\\", "/")
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
			writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Workspace archive contains an invalid entry path.", false, nil)
			return
		}
		cleaned := path.Clean(name)
		if cleaned == "workspace.json" {
			wsJSONEntry = zf
			continue
		}
		if strings.HasPrefix(cleaned, "blobs/") && !zf.FileInfo().IsDir() {
			sha := strings.TrimPrefix(cleaned, "blobs/")
			if sha != "" && !strings.Contains(sha, "/") {
				blobEntries[sha] = zf
			}
		}
	}
	if wsJSONEntry == nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Archive is missing workspace.json.", false, nil)
		return
	}

	budget := maxImportUncompressedBytes
	rawJSON, err := readBoundedZipEntry(wsJSONEntry, minInt64(maxImportJSONBytes, budget))
	if err != nil {
		if errors.Is(err, errImportTooLarge) {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "import_too_large", "Payload Too Large", "Workspace archive uncompressed payload exceeds size limit.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Unable to read workspace.json from archive.", false, nil)
		return
	}
	budget -= int64(len(rawJSON))

	var exp store.WorkspaceExport
	if err := json.Unmarshal(rawJSON, &exp); err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Archive workspace.json is malformed.", false, nil)
		return
	}
	if len(exp.Pages) > maxImportPages {
		writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Workspace archive contains too many pages.", false, nil)
		return
	}

	summary, err := s.importWorkspaceExport(r.Context(), ws, mem, p.UserID, &exp, blobEntries, budget)
	if errors.Is(err, errImportTooLarge) {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "import_too_large", "Payload Too Large", "Workspace archive uncompressed blobs exceed size limit.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to import workspace archive.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_import", "workspace", ws.ID, "allow", ws.ID, map[string]any{
		"imported_pages":  summary.ImportedPages,
		"imported_blocks": summary.ImportedBlocks,
		"imported_files":  summary.ImportedFiles,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"imported_pages":  summary.ImportedPages,
		"imported_blocks": summary.ImportedBlocks,
		"imported_files":  summary.ImportedFiles,
		"first_page_id":   summary.FirstPageID,
		"workspace_slug":  ws.Slug,
	})
}

type workspaceImportSummary struct {
	ImportedPages  int
	ImportedBlocks int
	ImportedFiles  int
	FirstPageID    string
}

func (s *Server) importWorkspaceExport(
	ctx context.Context,
	ws store.Workspace,
	mem store.Membership,
	actorID string,
	exp *store.WorkspaceExport,
	blobEntries map[string]*zip.File,
	remainingBudget int64,
) (workspaceImportSummary, error) {
	var summary workspaceImportSummary

	var defaultTeamspaceID *string
	var defaultOwnerMemberID *string
	if ws.Kind == "shared" {
		if tss, err := s.deps.Store.ListTeamspaces(ctx, ws.ID, false); err == nil && len(tss) > 0 {
			tsID := tss[0].ID
			defaultTeamspaceID = &tsID
		}
	}
	if defaultTeamspaceID == nil {
		memID := mem.ID
		defaultOwnerMemberID = &memID
	}

	sortedPages := append([]store.ExportPage(nil), exp.Pages...)
	sort.Slice(sortedPages, func(i, j int) bool {
		if sortedPages[i].Depth != sortedPages[j].Depth {
			return sortedPages[i].Depth < sortedPages[j].Depth
		}
		if sortedPages[i].OrderKey != sortedPages[j].OrderKey {
			return sortedPages[i].OrderKey < sortedPages[j].OrderKey
		}
		return sortedPages[i].ID < sortedPages[j].ID
	})

	pageIDMap := make(map[string]string, len(sortedPages))
	pageVersions := make(map[string]int64, len(sortedPages))
	for _, srcPage := range sortedPages {
		if srcPage.Kind == "row" {
			continue
		}
		in := store.CreatePageInput{
			WorkspaceID: ws.ID,
			Kind:        "doc",
			Title:       srcPage.Title,
			Icon:        srcPage.Icon,
			CreatedBy:   actorID,
		}
		if srcPage.ParentPageID != nil && *srcPage.ParentPageID != "" {
			if newParent, ok := pageIDMap[*srcPage.ParentPageID]; ok {
				in.ParentPageID = &newParent
			}
		}
		if in.ParentPageID == nil {
			in.TeamspaceID = defaultTeamspaceID
			in.OwnerMemberID = defaultOwnerMemberID
		}

		created, err := s.deps.Store.CreatePage(ctx, in)
		if err != nil {
			return summary, err
		}
		pageIDMap[srcPage.ID] = created.ID
		pageVersions[created.ID] = int64(created.Version)
		if summary.FirstPageID == "" {
			summary.FirstPageID = created.ID
		}
		summary.ImportedPages++
	}

	fileIDMap := make(map[string]string, len(exp.Files))
	if s.blobSvc != nil {
		for _, fl := range exp.Files {
			if fl.SHA256 == "" {
				continue
			}
			zf, ok := blobEntries[fl.SHA256]
			if !ok {
				continue
			}
			if remainingBudget <= 0 {
				return summary, errImportTooLarge
			}
			rc, err := zf.Open()
			if err != nil {
				continue
			}
			cr := &countingReader{r: io.LimitReader(rc, remainingBudget+1)}
			var mappedPageID *string
			if fl.PageID != nil && *fl.PageID != "" {
				if newPID, ok := pageIDMap[*fl.PageID]; ok {
					mappedPageID = &newPID
				}
			}
			rec, uerr := s.blobSvc.Upload(ctx, blob.UploadInput{
				WorkspaceID:  ws.ID,
				PageID:       mappedPageID,
				UploaderID:   actorID,
				Filename:     fl.Name,
				DeclaredMIME: fl.MIME,
				Body:         cr,
			})
			_ = rc.Close()
			if cr.n > remainingBudget {
				return summary, errImportTooLarge
			}
			remainingBudget -= cr.n
			if uerr == nil && rec.ID != "" {
				fileIDMap[fl.ID] = rec.ID
				summary.ImportedFiles++
			}
		}
	}

	blocksByPage := make(map[string][]store.ExportBlock)
	for _, b := range exp.Blocks {
		if _, ok := pageIDMap[b.PageID]; ok {
			blocksByPage[b.PageID] = append(blocksByPage[b.PageID], b)
		}
	}

	for _, srcPage := range sortedPages {
		newPageID, ok := pageIDMap[srcPage.ID]
		if !ok {
			continue
		}
		srcBlocks := blocksByPage[srcPage.ID]
		if len(srcBlocks) == 0 {
			continue
		}
		sort.Slice(srcBlocks, func(i, j int) bool {
			if srcBlocks[i].Depth != srcBlocks[j].Depth {
				return srcBlocks[i].Depth < srcBlocks[j].Depth
			}
			if srcBlocks[i].OrderKey != srcBlocks[j].OrderKey {
				return srcBlocks[i].OrderKey < srcBlocks[j].OrderKey
			}
			return srcBlocks[i].ID < srcBlocks[j].ID
		})

		blockIDMap := make(map[string]string, len(srcBlocks))
		ops := make([]page.Op, 0, len(srcBlocks))
		for _, b := range srcBlocks {
			var parentPtr *string
			if b.ParentBlockID != nil && *b.ParentBlockID != "" {
				mappedParent, parentOK := blockIDMap[*b.ParentBlockID]
				if !parentOK {
					continue
				}
				parentPtr = &mappedParent
			}
			props := remapImportedProps(b.Props, fileIDMap, pageIDMap)
			normProps, _, verr := block.Validate(b.Type, props)
			if verr != nil {
				continue
			}
			newBID := ids.New()
			blockIDMap[b.ID] = newBID
			ops = append(ops, page.Op{
				OpID:     ids.New(),
				Kind:     "insert_block",
				BlockID:  newBID,
				ParentID: parentPtr,
				Type:     b.Type,
				Props:    normProps,
			})
		}

		curVersion := pageVersions[newPageID]
		for start := 0; start < len(ops); start += maxImportBlocksPerBatch {
			end := start + maxImportBlocksPerBatch
			if end > len(ops) {
				end = len(ops)
			}
			resp, err := s.pageSvc.ApplyBatch(ctx, page.BatchRequest{
				WorkspaceID: ws.ID,
				PageID:      newPageID,
				ActorID:     actorID,
				BaseVersion: curVersion,
				Ops:         ops[start:end],
			})
			if err != nil {
				return summary, err
			}
			curVersion = resp.PageVersion
			summary.ImportedBlocks += len(resp.Applied)
		}
	}

	return summary, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func readBoundedZipEntry(zf *zip.File, limit int64) ([]byte, error) {
	if limit < 0 {
		limit = 0
	}
	if zf.UncompressedSize64 > uint64(limit) {
		return nil, errImportTooLarge
	}
	rc, err := zf.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	// #nosec G110 -- bounded strictly by io.LimitReader against limit and checked for overflow
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errImportTooLarge
	}
	return data, nil
}

func remapImportedProps(raw string, fileIDMap, pageIDMap map[string]string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return json.RawMessage(`{}`)
	}
	var val any
	if err := json.Unmarshal([]byte(trimmed), &val); err != nil {
		return json.RawMessage(trimmed)
	}
	rewritten := remapPropsValue("", val, fileIDMap, pageIDMap)
	out, err := json.Marshal(rewritten)
	if err != nil {
		return json.RawMessage(trimmed)
	}
	return out
}

func remapPropsValue(key string, val any, fileIDMap, pageIDMap map[string]string) any {
	switch v := val.(type) {
	case map[string]any:
		for k, item := range v {
			v[k] = remapPropsValue(k, item, fileIDMap, pageIDMap)
		}
		return v
	case []any:
		for i, item := range v {
			if key == "_file_ids" {
				if s, ok := item.(string); ok {
					if mapped, exists := fileIDMap[s]; exists {
						v[i] = mapped
						continue
					}
				}
			}
			v[i] = remapPropsValue("", item, fileIDMap, pageIDMap)
		}
		return v
	case string:
		switch key {
		case "file_id", "scene_file_id", "_preview_file_id":
			if mapped, exists := fileIDMap[v]; exists {
				return mapped
			}
		case "page_id":
			if mapped, exists := pageIDMap[v]; exists {
				return mapped
			}
		}
		if strings.HasPrefix(v, "/f/") {
			idPart := strings.TrimPrefix(v, "/f/")
			suffix := ""
			if idx := strings.IndexAny(idPart, "?#"); idx >= 0 {
				suffix = idPart[idx:]
				idPart = idPart[:idx]
			}
			if mapped, exists := fileIDMap[idPart]; exists {
				return "/f/" + mapped + suffix
			}
		}
		if strings.HasPrefix(v, "/api/v1/files/") {
			idPart := strings.TrimPrefix(v, "/api/v1/files/")
			suffix := ""
			if idx := strings.IndexAny(idPart, "?#"); idx >= 0 {
				suffix = idPart[idx:]
				idPart = idPart[:idx]
			}
			if mapped, exists := fileIDMap[idPart]; exists {
				return "/api/v1/files/" + mapped + suffix
			}
		}
		return v
	default:
		return val
	}
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
