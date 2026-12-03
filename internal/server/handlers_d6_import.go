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
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	maxImportArchiveBytes      = int64(50 << 20)
	maxImportUncompressedBytes = int64(100 << 20)
	maxImportJSONBytes         = int64(32 << 20)
	maxImportZipEntries        = 5000
	maxImportPages             = 2000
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

	s.publishTreeInv(r.Context(), ws.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_import", "workspace", ws.ID, "allow", ws.ID, map[string]any{
		"imported_pages":       summary.ImportedPages,
		"imported_rows":        summary.ImportedRows,
		"imported_collections": summary.ImportedCollections,
		"imported_blocks":      summary.ImportedBlocks,
		"imported_files":       summary.ImportedFiles,
		"imported_threads":     summary.ImportedThreads,
		"imported_comments":    summary.ImportedComments,
		"imported_acls":        summary.ImportedACLs,
		"warning_count":        len(summary.Warnings),
	})
	warnings := summary.Warnings
	if warnings == nil {
		warnings = []store.ImportWarning{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"imported_pages":       summary.ImportedPages,
		"imported_rows":        summary.ImportedRows,
		"imported_collections": summary.ImportedCollections,
		"imported_blocks":      summary.ImportedBlocks,
		"imported_files":       summary.ImportedFiles,
		"imported_threads":     summary.ImportedThreads,
		"imported_comments":    summary.ImportedComments,
		"imported_acls":        summary.ImportedACLs,
		"first_page_id":        summary.FirstPageID,
		"workspace_slug":       ws.Slug,
		"warnings":             warnings,
	})
}

type workspaceImportSummary struct {
	ImportedPages       int
	ImportedRows        int
	ImportedCollections int
	ImportedBlocks      int
	ImportedFiles       int
	ImportedThreads     int
	ImportedComments    int
	ImportedACLs        int
	FirstPageID         string
	Warnings            []store.ImportWarning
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
	return s.importWorkspaceExportWithHooks(ctx, ws, mem, actorID, exp, blobEntries, remainingBudget, nil)
}

func (s *Server) importWorkspaceExportWithHooks(
	ctx context.Context,
	ws store.Workspace,
	_ store.Membership,
	actorID string,
	exp *store.WorkspaceExport,
	blobEntries map[string]*zip.File,
	remainingBudget int64,
	beforeCommit func() error,
) (workspaceImportSummary, error) {
	var summary workspaceImportSummary
	if exp == nil {
		return summary, errors.New("workspace export is nil")
	}

	// 1. Pre-assign IDs for non-row pages, collections, properties, views, and valid row pages.
	pageIDMap := make(map[string]string, len(exp.Pages))
	collectionHostPages := make(map[string]bool, len(exp.Pages))
	for _, p := range exp.Pages {
		if p.Kind == "row" || p.ID == "" {
			continue
		}
		pageIDMap[p.ID] = ids.New()
		if p.Kind == "collection" {
			collectionHostPages[p.ID] = true
		}
	}

	collIDMap := make(map[string]string, len(exp.Collections))
	for _, c := range exp.Collections {
		if c.ID == "" || !collectionHostPages[c.PageID] {
			continue
		}
		collIDMap[c.ID] = ids.New()
	}

	propIDMap := make(map[string]string, len(exp.Properties))
	for _, pr := range exp.Properties {
		if pr.ID == "" {
			continue
		}
		if _, ok := collIDMap[pr.CollectionID]; ok {
			propIDMap[pr.ID] = ids.New()
		}
	}

	viewIDMap := make(map[string]string, len(exp.Views))
	for _, v := range exp.Views {
		if v.ID == "" {
			continue
		}
		if _, ok := collIDMap[v.CollectionID]; ok {
			viewIDMap[v.ID] = ids.New()
		}
	}

	for _, p := range exp.Pages {
		if p.Kind != "row" || p.ID == "" || p.CollectionID == nil {
			continue
		}
		if _, ok := collIDMap[*p.CollectionID]; ok {
			pageIDMap[p.ID] = ids.New()
		}
	}

	// 2. Stage & sanitize blobs ONLY for files attached to an imported page (never page_id = NULL).
	// Track newly ingested blob SHAs so any failure rolls back disk/object blobs cleanly.
	var warnings []store.ImportWarning
	var ingestedSHAs []string
	committed := false
	defer func() {
		if committed || s.blobSvc == nil {
			return
		}
		for _, sha := range ingestedSHAs {
			_ = s.blobSvc.DeleteUnreferencedBlob(context.Background(), sha)
		}
	}()

	type stagedFile struct {
		srcBlockID *string
		rec        store.PreparedImportFile
	}
	var stagedFiles []stagedFile
	fileIDMap := make(map[string]string, len(exp.Files))

	if s.blobSvc != nil && s.blobSvc.Store() != nil && len(exp.Files) > 0 {
		usedBytes, err := s.deps.Store.WorkspaceBlobUsageBytes(ctx, ws.ID)
		if err != nil {
			return summary, err
		}
		for _, fl := range exp.Files {
			if fl.PageID == nil || *fl.PageID == "" {
				warnings = append(warnings, store.ImportWarning{
					Code:    "orphaned_media_skipped",
					Message: "Skipped orphaned media file with missing page_id.",
					FileID:  fl.ID,
				})
				continue
			}
			newPID, ok := pageIDMap[*fl.PageID]
			if !ok || newPID == "" {
				warnings = append(warnings, store.ImportWarning{
					Code:         "orphaned_media_skipped",
					Message:      "Skipped media file because its source page was not imported.",
					SourcePageID: *fl.PageID,
					FileID:       fl.ID,
				})
				continue
			}
			if fl.SHA256 == "" {
				warnings = append(warnings, store.ImportWarning{
					Code:         "missing_blob_skipped",
					Message:      "Skipped media file with missing content digest.",
					PageID:       newPID,
					SourcePageID: *fl.PageID,
					FileID:       fl.ID,
				})
				continue
			}
			zf, zok := blobEntries[fl.SHA256]
			if !zok {
				warnings = append(warnings, store.ImportWarning{
					Code:         "missing_blob_skipped",
					Message:      "Skipped media file missing from archive blobs/.",
					PageID:       newPID,
					SourcePageID: *fl.PageID,
					FileID:       fl.ID,
				})
				continue
			}
			if remainingBudget <= 0 {
				return summary, errImportTooLarge
			}
			rc, oerr := zf.Open()
			if oerr != nil {
				warnings = append(warnings, store.ImportWarning{
					Code:         "missing_blob_skipped",
					Message:      "Skipped unreadable media entry in archive.",
					PageID:       newPID,
					SourcePageID: *fl.PageID,
					FileID:       fl.ID,
				})
				continue
			}
			cr := &countingReader{r: io.LimitReader(rc, remainingBudget+1)}
			ingested, ierr := s.blobSvc.Store().Ingest(cr, fl.MIME, usedBytes)
			_ = rc.Close()
			if cr.n > remainingBudget {
				return summary, errImportTooLarge
			}
			remainingBudget -= cr.n
			if ierr != nil {
				warnings = append(warnings, store.ImportWarning{
					Code:         "media_ingest_skipped",
					Message:      "Skipped unsupported or over-quota media file.",
					PageID:       newPID,
					SourcePageID: *fl.PageID,
					FileID:       fl.ID,
				})
				continue
			}
			usedBytes += ingested.SizeBytes
			ingestedSHAs = append(ingestedSHAs, ingested.SHA256)

			newFID := ids.New()
			fileIDMap[fl.ID] = newFID
			name := strings.TrimSpace(fl.Name)
			if name == "" {
				name = "file"
			}
			stagedFiles = append(stagedFiles, stagedFile{
				srcBlockID: fl.BlockID,
				rec: store.PreparedImportFile{
					SourceID:   fl.ID,
					NewID:      newFID,
					NewPageID:  newPID,
					UploaderID: fl.UploaderID,
					Name:       name,
					MIME:       ingested.MIME,
					SizeBytes:  ingested.SizeBytes,
					SHA256:     ingested.SHA256,
					StorageKey: ingested.StorageKey,
					Width:      ingested.Width,
					Height:     ingested.Height,
					CreatedAt:  fl.CreatedAt,
				},
			})
		}
	}

	// 3. Rewrite props/links, validate blocks, and extract page_link edges.
	rewriteMaps := store.PropsRewriteMaps{
		SrcWorkspaceSlug: exp.Workspace.Slug,
		DstWorkspaceSlug: ws.Slug,
		FileIDMap:        fileIDMap,
		PageIDMap:        pageIDMap,
		CollectionIDMap:  collIDMap,
		ViewIDMap:        viewIDMap,
	}

	blocksByPage := make(map[string][]store.ExportBlock)
	for _, b := range exp.Blocks {
		if _, ok := pageIDMap[b.PageID]; ok {
			blocksByPage[b.PageID] = append(blocksByPage[b.PageID], b)
		}
	}

	pageKeys := make([]string, 0, len(blocksByPage))
	for srcPID := range blocksByPage {
		pageKeys = append(pageKeys, srcPID)
	}
	sort.Strings(pageKeys)

	blockIDMap := make(map[string]string, len(exp.Blocks))
	preparedBlocks := make([]store.PreparedImportBlock, 0, len(exp.Blocks))
	for _, srcPID := range pageKeys {
		newPID := pageIDMap[srcPID]
		srcBlocks := blocksByPage[srcPID]
		sort.Slice(srcBlocks, func(i, j int) bool {
			if srcBlocks[i].Depth != srcBlocks[j].Depth {
				return srcBlocks[i].Depth < srcBlocks[j].Depth
			}
			if srcBlocks[i].OrderKey != srcBlocks[j].OrderKey {
				return srcBlocks[i].OrderKey < srcBlocks[j].OrderKey
			}
			return srcBlocks[i].ID < srcBlocks[j].ID
		})
		for _, b := range srcBlocks {
			var parentPtr *string
			if b.ParentBlockID != nil && *b.ParentBlockID != "" {
				mappedParent, parentOK := blockIDMap[*b.ParentBlockID]
				if !parentOK {
					continue
				}
				parentPtr = &mappedParent
			}
			rwProps, _ := store.RewritePropsLinksAndIDs(b.Props, rewriteMaps)
			normProps, plainText, verr := block.Validate(b.Type, json.RawMessage(rwProps))
			if verr != nil {
				continue
			}
			links, _, _ := block.ExtractLinksAndMentions(b.Type, normProps)
			newBID := ids.New()
			blockIDMap[b.ID] = newBID
			preparedBlocks = append(preparedBlocks, store.PreparedImportBlock{
				SourceID:      b.ID,
				NewID:         newBID,
				NewPageID:     newPID,
				ParentBlockID: parentPtr,
				Depth:         b.Depth,
				OrderKey:      b.OrderKey,
				Type:          b.Type,
				Props:         string(normProps),
				PlainText:     plainText,
				Version:       b.Version,
				CreatedBy:     b.CreatedBy,
				CreatedAt:     b.CreatedAt,
				UpdatedAt:     b.UpdatedAt,
				PageLinks:     links,
			})
		}
	}

	preparedFiles := make([]store.PreparedImportFile, 0, len(stagedFiles))
	for _, sf := range stagedFiles {
		if sf.srcBlockID != nil && *sf.srcBlockID != "" {
			if nb, ok := blockIDMap[*sf.srcBlockID]; ok && nb != "" {
				nbCopy := nb
				sf.rec.NewBlockID = &nbCopy
			}
		}
		preparedFiles = append(preparedFiles, sf.rec)
	}

	commentBodies := make(map[string]string)
	for _, th := range exp.Threads {
		for _, cm := range th.Comments {
			if rwBody, changed := store.RewritePropsLinksAndIDs(cm.Body, rewriteMaps); changed {
				commentBodies[cm.ID] = rwBody
			}
		}
	}

	// 4. Execute entire DB import atomically in a single transaction.
	res, err := s.deps.Store.ImportWorkspaceSnapshotTx(ctx, store.ImportWorkspaceInput{
		WorkspaceID:     ws.ID,
		ActorID:         actorID,
		Export:          exp,
		PageIDMap:       pageIDMap,
		CollectionIDMap: collIDMap,
		PropertyIDMap:   propIDMap,
		ViewIDMap:       viewIDMap,
		BlockIDMap:      blockIDMap,
		Blocks:          preparedBlocks,
		Files:           preparedFiles,
		CommentBodies:   commentBodies,
		InitialWarnings: warnings,
		Now:             s.nowFn().UTC(),
		BeforeCommit:    beforeCommit,
	})
	if err != nil {
		return summary, err
	}
	committed = true

	summary = workspaceImportSummary{
		ImportedPages:       res.ImportedPages,
		ImportedRows:        res.ImportedRows,
		ImportedCollections: res.ImportedCollections,
		ImportedBlocks:      res.ImportedBlocks,
		ImportedFiles:       res.ImportedFiles,
		ImportedThreads:     res.ImportedThreads,
		ImportedComments:    res.ImportedComments,
		ImportedACLs:        res.ImportedACLs,
		FirstPageID:         res.FirstPageID,
		Warnings:            res.Warnings,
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

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
