package server

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/store"
)

var (
	extNotionTrailingUUIDRe = regexp.MustCompile(`^(.*\S)\s+([0-9a-fA-F]{32})$`)
	extNotionOnlyUUIDRe     = regexp.MustCompile(`^([0-9a-fA-F]{32})$`)
)

type extNoteEntry struct {
	relPath    string // cleaned slash-separated path inside zip, e.g. "Folder/Note abc...md"
	dirPath    string // parent directory inside zip, "" for root
	baseName   string // filename with extension
	stem       string // filename without .md
	cleanTitle string // title from frontmatter/H1 or stripped stem
	notionUUID string // optional 32-hex UUID from filename
	doc        block.ParsedMarkdownDoc
	isVirtual  bool
	isDirIndex bool // true if this note represents dirPath (e.g. dir/dir.md)
	depth      int
	pageID     string
	pageVer    int64
}

type extCSVEntry struct {
	relPath    string
	dirPath    string
	baseName   string
	cleanTitle string
	notionUUID string
	data       []byte
	parsed     dbview.ParsedCSV
	hostPageID string
	collID     string
	depth      int
}

type extMediaEntry struct {
	relPath   string
	baseName  string
	fileName  string
	zf        *zip.File
	ingested  blob.StoredBlob
	ingestOK  bool
	skipError bool
}

type extImportPreviewPage struct {
	Title      string `json:"title"`
	Path       string `json:"path"`
	ParentPath string `json:"parent_path,omitempty"`
	Depth      int    `json:"depth"`
	Blocks     int    `json:"blocks"`
	Virtual    bool   `json:"virtual,omitempty"`
}

type extImportPreviewDB struct {
	Title   string `json:"title"`
	Path    string `json:"path"`
	Rows    int    `json:"rows"`
	Columns int    `json:"columns"`
}

// POST /api/v1/workspaces/{workspaceID}/import/notion
func (s *Server) handleAPIWorkspaceImportNotion(w http.ResponseWriter, r *http.Request) {
	s.handleAPIWorkspaceImportExternal(w, r, true)
}

// POST /api/v1/workspaces/{workspaceID}/import/markdown
func (s *Server) handleAPIWorkspaceImportMarkdown(w http.ResponseWriter, r *http.Request) {
	s.handleAPIWorkspaceImportExternal(w, r, false)
}

func (s *Server) handleAPIWorkspaceImportExternal(w http.ResponseWriter, r *http.Request, notionMode bool) {
	extendTransferDeadlines(w, transferHTTPTimeout)
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := strings.TrimSpace(r.PathValue("workspaceID"))
	ws, err := s.deps.Store.GetWorkspaceByID(r.Context(), wsID)
	if errors.Is(err, store.ErrNotFound) || ws.DeletedAt != nil {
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

	dryRunQuery := parseBoolParam(r.URL.Query().Get("dry_run"), false)
	ratePolicy := auth.PolicyUploads
	if dryRunQuery {
		ratePolicy = auth.PolicySearch
	}
	rateKey := p.SessionID
	if rateKey == "" {
		rateKey = p.UserID
	}
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(ratePolicy, rateKey); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxImportArchiveBytes+256*1024)
	// #nosec G120 -- body is bounded immediately above via http.MaxBytesReader
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "Payload Too Large", "Import archive exceeds 50 MiB limit.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid multipart archive upload.", false, nil)
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	dryRun := dryRunQuery || parseBoolParam(r.FormValue("dry_run"), false)

	fh, _, err := r.FormFile("file")
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "file field is required.", false, []FieldError{{Field: "file", Code: "required"}})
		return
	}
	defer fh.Close()

	tmpFile, err := os.CreateTemp("", "metis-ext-import-*.zip")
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
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "Payload Too Large", "Import archive exceeds 50 MiB limit.", false, nil)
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
		writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Archive contains too many entries.", false, nil)
		return
	}

	sourceName := "markdown"
	if notionMode {
		sourceName = "notion"
	}

	remainingBudget := maxImportUncompressedBytes
	var warnings []store.ImportWarning
	var notes []*extNoteEntry
	var csvs []*extCSVEntry
	var media []*extMediaEntry

	for _, zf := range zr.File {
		cleaned, okPath, skip := normalizeExternalZipPath(zf.Name)
		if !okPath {
			writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Archive contains an invalid entry path.", false, nil)
			return
		}
		if skip || zf.FileInfo().IsDir() || strings.HasSuffix(strings.TrimSpace(zf.Name), "/") {
			continue
		}

		dirPath := path.Dir(cleaned)
		if dirPath == "." {
			dirPath = ""
		}
		baseName := path.Base(cleaned)
		lowerBase := strings.ToLower(baseName)

		switch {
		case strings.HasSuffix(lowerBase, ".md"):
			rawMD, rerr := readBoundedZipEntry(zf, remainingBudget)
			if rerr != nil {
				if errors.Is(rerr, errImportTooLarge) {
					writeProblem(w, r, http.StatusRequestEntityTooLarge, "import_too_large", "Payload Too Large", "Archive uncompressed contents exceed 100 MiB limit.", false, nil)
					return
				}
				writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", "Unable to read markdown entry from archive.", false, nil)
				return
			}
			remainingBudget -= int64(len(rawMD))

			doc := block.ParseMarkdownDocument(string(rawMD))
			stem := strings.TrimSuffix(baseName, path.Ext(baseName))
			notionUUID := ""
			cleanStem := stem
			if notionMode {
				cleanStem, notionUUID = splitNotionStemUUID(stem)
			}
			title := strings.TrimSpace(doc.Title)
			if title == "" {
				title = cleanStem
			}
			if title == "" {
				title = "Untitled"
			}
			notes = append(notes, &extNoteEntry{
				relPath:    cleaned,
				dirPath:    dirPath,
				baseName:   baseName,
				stem:       stem,
				cleanTitle: title,
				notionUUID: notionUUID,
				doc:        doc,
			})

		case strings.HasSuffix(lowerBase, ".csv"):
			if zf.UncompressedSize64 > uint64(dbview.MaxCSVImportBytes) {
				warnings = append(warnings, store.ImportWarning{
					Code:    "csv_too_large",
					Message: fmt.Sprintf("Skipped CSV %s: exceeds 2 MiB CSV import limit.", cleaned),
				})
				continue
			}
			csvLimit := minInt64(dbview.MaxCSVImportBytes, remainingBudget)
			rawCSV, rerr := readBoundedZipEntry(zf, csvLimit)
			if rerr != nil {
				if errors.Is(rerr, errImportTooLarge) {
					if int64(dbview.MaxCSVImportBytes) > remainingBudget {
						writeProblem(w, r, http.StatusRequestEntityTooLarge, "import_too_large", "Payload Too Large", "Archive uncompressed contents exceed 100 MiB limit.", false, nil)
						return
					}
					warnings = append(warnings, store.ImportWarning{
						Code:    "csv_too_large",
						Message: fmt.Sprintf("Skipped CSV %s: exceeds 2 MiB CSV import limit.", cleaned),
					})
					continue
				}
				warnings = append(warnings, store.ImportWarning{
					Code:    "csv_invalid",
					Message: fmt.Sprintf("Skipped unreadable CSV %s.", cleaned),
				})
				continue
			}
			remainingBudget -= int64(len(rawCSV))

			parsedCSV, perr := dbview.ParseAndInferCSV(bytes.NewReader(rawCSV), dbview.MaxCSVImportBytes, dbview.MaxCSVImportRows, dbview.MaxCSVImportCols)
			if perr != nil {
				warnings = append(warnings, store.ImportWarning{
					Code:    "csv_invalid",
					Message: fmt.Sprintf("Skipped CSV %s: %v.", cleaned, perr),
				})
				continue
			}

			stem := strings.TrimSuffix(baseName, path.Ext(baseName))
			notionUUID := ""
			cleanTitle := stem
			if notionMode {
				cleanTitle, notionUUID = splitNotionStemUUID(stem)
			}
			if cleanTitle == "" {
				cleanTitle = "Imported Database"
			}
			csvs = append(csvs, &extCSVEntry{
				relPath:    cleaned,
				dirPath:    dirPath,
				baseName:   baseName,
				cleanTitle: cleanTitle,
				notionUUID: notionUUID,
				data:       rawCSV,
				parsed:     parsedCSV,
			})

		default:
			if zf.UncompressedSize64 == 0 {
				warnings = append(warnings, store.ImportWarning{
					Code:    "empty_media_skipped",
					Message: fmt.Sprintf("Skipped empty file %s.", cleaned),
				})
				continue
			}
			if zf.UncompressedSize64 > uint64(remainingBudget) {
				writeProblem(w, r, http.StatusRequestEntityTooLarge, "import_too_large", "Payload Too Large", "Archive uncompressed contents exceed 100 MiB limit.", false, nil)
				return
			}
			media = append(media, &extMediaEntry{
				relPath:  cleaned,
				baseName: baseName,
				fileName: baseName,
				zf:       zf,
			})
		}
	}

	// Build folder hierarchy: map directory paths to explicit parent notes/CSVs or virtual folder pages.
	notesByRel := make(map[string]*extNoteEntry, len(notes))
	notesByNoExt := make(map[string]*extNoteEntry, len(notes))
	for _, n := range notes {
		notesByRel[strings.ToLower(n.relPath)] = n
		noExt := strings.TrimSuffix(n.relPath, path.Ext(n.relPath))
		notesByNoExt[strings.ToLower(noExt)] = n
	}

	csvsByNoExt := make(map[string]*extCSVEntry, len(csvs))
	for _, c := range csvs {
		noExt := strings.TrimSuffix(c.relPath, path.Ext(c.relPath))
		csvsByNoExt[strings.ToLower(noExt)] = c
	}

	// Collect every directory path that contains at least one note or CSV.
	neededDirs := make(map[string]bool)
	addAncestors := func(d string) {
		for d != "" && d != "." {
			neededDirs[d] = true
			parent := path.Dir(d)
			if parent == "." {
				break
			}
			d = parent
		}
	}
	for _, n := range notes {
		addAncestors(n.dirPath)
	}
	for _, c := range csvs {
		addAncestors(c.dirPath)
	}

	dirList := make([]string, 0, len(neededDirs))
	for d := range neededDirs {
		dirList = append(dirList, d)
	}
	sort.Slice(dirList, func(i, j int) bool {
		di := strings.Count(dirList[i], "/")
		dj := strings.Count(dirList[j], "/")
		if di != dj {
			return di < dj
		}
		return dirList[i] < dirList[j]
	})

	// Map each directory path -> representing note or CSV host page (if one exists) or virtual folder note.
	dirNoteOwner := make(map[string]*extNoteEntry, len(dirList))
	dirCSVOwner := make(map[string]*extCSVEntry, len(dirList))
	var virtualNotes []*extNoteEntry

	for _, d := range dirList {
		lowerD := strings.ToLower(d)
		// 1) Sibling <dir>.md (Notion parent page matching sibling <dir>/ folder or Markdown folder note).
		if n, ok := notesByNoExt[lowerD]; ok {
			n.isDirIndex = true
			dirNoteOwner[d] = n
			continue
		}
		// 2) Index <dir>/<dirBase>.md inside folder.
		dirBase := path.Base(d)
		insideCandidate := strings.ToLower(path.Join(d, dirBase))
		if n, ok := notesByNoExt[insideCandidate]; ok {
			n.isDirIndex = true
			dirNoteOwner[d] = n
			continue
		}
		if notionMode {
			cleanDirBase := block.StripNotionUUID(dirBase)
			if cleanDirBase != "" && !strings.EqualFold(cleanDirBase, dirBase) {
				if n, ok := notesByNoExt[strings.ToLower(path.Join(d, cleanDirBase))]; ok {
					n.isDirIndex = true
					dirNoteOwner[d] = n
					continue
				}
			}
		}
		// 3) Sibling <dir>.csv (Notion database export alongside <dir>/ row pages).
		if c, ok := csvsByNoExt[lowerD]; ok {
			dirCSVOwner[d] = c
			continue
		}
		// 4) Virtual folder parent page.
		vTitle := dirBase
		if notionMode {
			if stripped := block.StripNotionUUID(dirBase); stripped != "" {
				vTitle = stripped
			}
		}
		if vTitle == "" {
			vTitle = "Folder"
		}
		parentDir := path.Dir(d)
		if parentDir == "." {
			parentDir = ""
		}
		vn := &extNoteEntry{
			relPath:    d + "/_folder.md",
			dirPath:    parentDir,
			baseName:   dirBase,
			cleanTitle: vTitle,
			isVirtual:  true,
			isDirIndex: true,
		}
		virtualNotes = append(virtualNotes, vn)
		dirNoteOwner[d] = vn
	}

	allNotes := make([]*extNoteEntry, 0, len(notes)+len(virtualNotes))
	allNotes = append(allNotes, virtualNotes...)
	allNotes = append(allNotes, notes...)

	totalPlannedPages := len(allNotes) + len(csvs)
	if totalPlannedPages > maxImportPages {
		writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_archive", "Unprocessable Entity", fmt.Sprintf("Import archive contains %d pages, exceeding the %d page limit.", totalPlannedPages, maxImportPages), false, nil)
		return
	}

	// Determine parent relationships cleanly (avoiding cycles on dir/dir.md).
	parentDirOfNote := func(n *extNoteEntry) string {
		if n.isDirIndex && dirNoteOwner[n.dirPath] == n {
			pDir := path.Dir(n.dirPath)
			if pDir == "." {
				return ""
			}
			return pDir
		}
		return n.dirPath
	}

	// Sort allNotes and csvs by nesting depth so parents are always processed before children.
	computeDepth := func(d string) int {
		if d == "" {
			return 0
		}
		return strings.Count(d, "/") + 1
	}
	for _, n := range allNotes {
		pDir := parentDirOfNote(n)
		if pDir == "" {
			n.depth = 0
		} else {
			n.depth = computeDepth(pDir)
		}
	}
	for _, c := range csvs {
		c.depth = computeDepth(c.dirPath)
	}

	sort.Slice(allNotes, func(i, j int) bool {
		if allNotes[i].depth != allNotes[j].depth {
			return allNotes[i].depth < allNotes[j].depth
		}
		if allNotes[i].isVirtual != allNotes[j].isVirtual {
			return allNotes[i].isVirtual
		}
		return allNotes[i].relPath < allNotes[j].relPath
	})
	sort.Slice(csvs, func(i, j int) bool {
		if csvs[i].depth != csvs[j].depth {
			return csvs[i].depth < csvs[j].depth
		}
		return csvs[i].relPath < csvs[j].relPath
	})

	// Roll back newly ingested blobs if non-dry-run import fails before completion.
	var ingestedSHAs []string
	committed := false
	defer func() {
		if committed || dryRun || s.blobSvc == nil {
			return
		}
		for _, sha := range ingestedSHAs {
			_ = s.blobSvc.DeleteUnreferencedBlob(context.Background(), sha)
		}
	}()

	// Ingest media files in non-dry-run mode (or verify budget in dry-run).
	if !dryRun && s.blobSvc != nil && s.blobSvc.Store() != nil && len(media) > 0 {
		usedBytes, uerr := s.deps.Store.WorkspaceBlobUsageBytes(r.Context(), ws.ID)
		if uerr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to inspect workspace storage usage.", true, nil)
			return
		}
		for _, m := range media {
			if remainingBudget <= 0 {
				writeProblem(w, r, http.StatusRequestEntityTooLarge, "import_too_large", "Payload Too Large", "Archive uncompressed contents exceed 100 MiB limit.", false, nil)
				return
			}
			rc, oerr := m.zf.Open()
			if oerr != nil {
				m.skipError = true
				warnings = append(warnings, store.ImportWarning{
					Code:    "media_ingest_skipped",
					Message: fmt.Sprintf("Skipped unreadable media entry %s.", m.relPath),
				})
				continue
			}
			cr := &countingReader{r: io.LimitReader(rc, remainingBudget+1)}
			stored, ierr := s.blobSvc.Store().Ingest(cr, "", usedBytes)
			_ = rc.Close()
			if cr.n > remainingBudget {
				writeProblem(w, r, http.StatusRequestEntityTooLarge, "import_too_large", "Payload Too Large", "Archive uncompressed contents exceed 100 MiB limit.", false, nil)
				return
			}
			remainingBudget -= cr.n
			if ierr != nil {
				m.skipError = true
				warnings = append(warnings, store.ImportWarning{
					Code:    "media_ingest_skipped",
					Message: fmt.Sprintf("Skipped unsupported or over-quota media %s.", m.relPath),
				})
				continue
			}
			if cr.n == 0 {
				m.skipError = true
				warnings = append(warnings, store.ImportWarning{
					Code:    "empty_media_skipped",
					Message: fmt.Sprintf("Skipped empty media file %s.", m.relPath),
				})
				continue
			}
			usedBytes += stored.SizeBytes
			m.ingested = stored
			m.ingestOK = true
			ingestedSHAs = append(ingestedSHAs, stored.SHA256)
		}
	}

	// Track created parent page IDs and depths to respect store.MaxPageDepth.
	pageDepthByID := make(map[string]int, totalPlannedPages)
	resolveParentForDir := func(pDir string) *string {
		cur := pDir
		for cur != "" {
			var candID string
			if ownerNote, ok := dirNoteOwner[cur]; ok && ownerNote.pageID != "" {
				candID = ownerNote.pageID
			} else if ownerCSV, ok := dirCSVOwner[cur]; ok && ownerCSV.hostPageID != "" {
				candID = ownerCSV.hostPageID
			}
			if candID != "" {
				if pageDepthByID[candID] < store.MaxPageDepth {
					idCopy := candID
					return &idCopy
				}
				// Clamp to deepest valid ancestor if folder depth exceeds MaxPageDepth.
				warnings = append(warnings, store.ImportWarning{
					Code:    "max_depth_flattened",
					Message: fmt.Sprintf("Flattened nested folder %s to respect maximum page nesting depth.", cur),
				})
			}
			parent := path.Dir(cur)
			if parent == "." || parent == cur {
				break
			}
			cur = parent
		}
		return nil
	}

	// Step A: Create parent notes & CSV collections in depth order.
	// Interleave notes & csvs by depth so dirCSVOwner / dirNoteOwner parents always exist!
	type createItem struct {
		depth int
		order string
		note  *extNoteEntry
		csv   *extCSVEntry
	}
	items := make([]createItem, 0, len(allNotes)+len(csvs))
	for _, n := range allNotes {
		items = append(items, createItem{depth: n.depth, order: "0:" + n.relPath, note: n})
	}
	for _, c := range csvs {
		items = append(items, createItem{depth: c.depth, order: "1:" + c.relPath, csv: c})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].depth != items[j].depth {
			return items[i].depth < items[j].depth
		}
		return items[i].order < items[j].order
	})

	importedPages := 0
	importedDBs := 0
	importedRows := 0
	firstPageID := ""

	for _, it := range items {
		if it.note != nil {
			n := it.note
			parentID := resolveParentForDir(parentDirOfNote(n))
			if dryRun {
				n.pageID = ids.New()
				n.pageVer = 1
				d := 0
				if parentID != nil {
					d = pageDepthByID[*parentID] + 1
				}
				pageDepthByID[n.pageID] = d
				continue
			}

			var iconPtr *string
			if strings.TrimSpace(n.doc.Icon) != "" {
				ic := strings.TrimSpace(n.doc.Icon)
				if validIC, okIC := validatePageIconInput(&ic); okIC {
					iconPtr = validIC
				}
			}
			var coverPtr *string
			if strings.TrimSpace(n.doc.Cover) != "" {
				if pc, ok := store.ParsePageCover(n.doc.Cover); ok && pc.Kind != "image" {
					cStr := n.doc.Cover
					coverPtr = &cStr
				}
			}
			pg, cerr := s.deps.Store.CreatePage(r.Context(), store.CreatePageInput{
				WorkspaceID:  ws.ID,
				ParentPageID: parentID,
				Kind:         "doc",
				Title:        n.cleanTitle,
				Icon:         iconPtr,
				Cover:        coverPtr,
				CreatedBy:    p.UserID,
			})
			if cerr != nil {
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to create imported page.", true, nil)
				return
			}
			n.pageID = pg.ID
			n.pageVer = int64(pg.Version)
			pageDepthByID[pg.ID] = pg.Depth
			importedPages++
			if firstPageID == "" {
				firstPageID = pg.ID
			}
			continue
		}

		c := it.csv
		parentID := resolveParentForDir(c.dirPath)
		if dryRun {
			c.hostPageID = ids.New()
			d := 0
			if parentID != nil {
				d = pageDepthByID[*parentID] + 1
			}
			pageDepthByID[c.hostPageID] = d
			continue
		}

		res, cerr := s.dbViewSvc.ImportCollectionCSV(r.Context(), dbview.ImportCSVInput{
			WorkspaceID:  ws.ID,
			ParentPageID: parentID,
			Title:        c.cleanTitle,
			ActorID:      p.UserID,
			CSVData:      c.data,
		})
		if cerr != nil {
			warnings = append(warnings, store.ImportWarning{
				Code:    "csv_import_failed",
				Message: fmt.Sprintf("Failed to import CSV database %s: %v.", c.relPath, cerr),
			})
			continue
		}
		c.hostPageID = res.HostPage.ID
		c.collID = res.Collection.ID
		pageDepthByID[res.HostPage.ID] = res.HostPage.Depth
		importedDBs++
		importedRows += res.ImportedRows
		if firstPageID == "" {
			firstPageID = res.HostPage.ID
		}
	}

	// Step B: Build link & media lookup indexes for cross-page and attachment resolution.
	type linkTarget struct {
		pageID string
		title  string
	}
	linkByRel := make(map[string]linkTarget)
	linkByNoExt := make(map[string]linkTarget)
	linkByUUID := make(map[string]linkTarget)
	linkByStem := make(map[string]linkTarget)
	linkByTitle := make(map[string]linkTarget)

	registerTarget := func(relPath, stem, notionUUID, title, pageID string) {
		if pageID == "" {
			return
		}
		lt := linkTarget{pageID: pageID, title: title}
		lowRel := strings.ToLower(relPath)
		linkByRel[lowRel] = lt
		noExt := strings.ToLower(strings.TrimSuffix(relPath, path.Ext(relPath)))
		linkByNoExt[noExt] = lt
		if notionUUID != "" {
			linkByUUID[strings.ToLower(notionUUID)] = lt
		}
		if stem != "" {
			lowStem := strings.ToLower(stem)
			if _, exists := linkByStem[lowStem]; !exists {
				linkByStem[lowStem] = lt
			}
			strippedStem := strings.ToLower(block.StripNotionUUID(stem))
			if strippedStem != "" {
				if _, exists := linkByStem[strippedStem]; !exists {
					linkByStem[strippedStem] = lt
				}
			}
		}
		if title != "" {
			lowTitle := strings.ToLower(strings.TrimSpace(title))
			if _, exists := linkByTitle[lowTitle]; !exists {
				linkByTitle[lowTitle] = lt
			}
		}
	}

	for _, n := range notes {
		registerTarget(n.relPath, n.stem, n.notionUUID, n.cleanTitle, n.pageID)
	}
	for _, c := range csvs {
		stem := strings.TrimSuffix(c.baseName, path.Ext(c.baseName))
		registerTarget(c.relPath, stem, c.notionUUID, c.cleanTitle, c.hostPageID)
	}

	mediaByRel := make(map[string]*extMediaEntry, len(media))
	mediaByBase := make(map[string]*extMediaEntry, len(media))
	for _, m := range media {
		if m.skipError {
			continue
		}
		mediaByRel[strings.ToLower(m.relPath)] = m
		lowBase := strings.ToLower(m.baseName)
		if _, exists := mediaByBase[lowBase]; !exists {
			mediaByBase[lowBase] = m
		}
	}

	// Step C: Resolve blocks and apply batches (or gather preview stats in dry_run mode).
	resolvedLinks := 0
	unresolvedLinks := 0
	importedBlocks := 0
	importedFiles := 0

	usedBlobSHAs := make(map[string]bool)
	previewPages := make([]extImportPreviewPage, 0, len(allNotes))

	for _, n := range allNotes {
		if n.isVirtual {
			if dryRun {
				pDir := parentDirOfNote(n)
				previewPages = append(previewPages, extImportPreviewPage{
					Title:      n.cleanTitle,
					Path:       n.dirPath,
					ParentPath: pDir,
					Depth:      n.depth,
					Blocks:     0,
					Virtual:    true,
				})
			}
			continue
		}

		currentDir := n.dirPath
		resolveLink := func(target string) (href, pageID, label string, ok bool) {
			cleanTgt := strings.TrimSpace(strings.ReplaceAll(target, "\\", "/"))
			if cleanTgt == "" {
				unresolvedLinks++
				return "", "", "", false
			}
			candidates := []string{}
			if !strings.HasPrefix(cleanTgt, "/") && currentDir != "" {
				candidates = append(candidates, path.Clean(path.Join(currentDir, cleanTgt)))
			}
			candidates = append(candidates, path.Clean(strings.TrimPrefix(cleanTgt, "/")))

			var hit linkTarget
			found := false
			for _, cand := range candidates {
				if cand == "." || strings.HasPrefix(cand, "../") {
					continue
				}
				low := strings.ToLower(cand)
				if lt, okRel := linkByRel[low]; okRel {
					hit, found = lt, true
					break
				}
				if lt, okNoExt := linkByNoExt[low]; okNoExt {
					hit, found = lt, true
					break
				}
				if lt, okMD := linkByRel[low+".md"]; okMD {
					hit, found = lt, true
					break
				}
				if lt, okCSV := linkByRel[low+".csv"]; okCSV {
					hit, found = lt, true
					break
				}
			}
			if !found && notionMode {
				_, u := splitNotionStemUUID(strings.TrimSuffix(path.Base(cleanTgt), path.Ext(cleanTgt)))
				if u != "" {
					if lt, okU := linkByUUID[strings.ToLower(u)]; okU {
						hit, found = lt, true
					}
				}
			}
			if !found {
				base := strings.TrimSuffix(path.Base(cleanTgt), path.Ext(cleanTgt))
				lowBase := strings.ToLower(base)
				if lt, okStem := linkByStem[lowBase]; okStem {
					hit, found = lt, true
				} else if notionMode {
					if stripped := strings.ToLower(block.StripNotionUUID(base)); stripped != "" {
						if lt, okStripped := linkByStem[stripped]; okStripped {
							hit, found = lt, true
						}
					}
				}
			}
			if !found {
				if lt, okTitle := linkByTitle[strings.ToLower(strings.TrimSpace(cleanTgt))]; okTitle {
					hit, found = lt, true
				}
			}
			if !found {
				unresolvedLinks++
				return "", "", "", false
			}
			resolvedLinks++
			return fmt.Sprintf("/w/%s/p/%s", ws.Slug, hit.pageID), hit.pageID, hit.title, true
		}

		type pendingMediaRef struct {
			fileID string
			entry  *extMediaEntry
		}
		pendingByFileID := make(map[string]pendingMediaRef)
		resolveMedia := func(ref string) (fileID, mime, name string, ok bool) {
			cleanRef := strings.TrimSpace(strings.ReplaceAll(ref, "\\", "/"))
			if cleanRef == "" {
				return "", "", "", false
			}
			var matched *extMediaEntry
			if !strings.HasPrefix(cleanRef, "/") && currentDir != "" {
				relCand := strings.ToLower(path.Clean(path.Join(currentDir, cleanRef)))
				if m, okRel := mediaByRel[relCand]; okRel {
					matched = m
				}
			}
			if matched == nil {
				rootCand := strings.ToLower(path.Clean(strings.TrimPrefix(cleanRef, "/")))
				if m, okRoot := mediaByRel[rootCand]; okRoot {
					matched = m
				}
			}
			if matched == nil {
				lowBase := strings.ToLower(path.Base(cleanRef))
				if m, okBase := mediaByBase[lowBase]; okBase {
					matched = m
				}
			}
			if matched == nil {
				return "", "", "", false
			}
			if dryRun {
				fid := ids.New()
				ext := strings.ToLower(path.Ext(matched.fileName))
				mType := "application/octet-stream"
				switch ext {
				case ".png":
					mType = "image/png"
				case ".jpg", ".jpeg":
					mType = "image/jpeg"
				case ".gif":
					mType = "image/gif"
				case ".webp":
					mType = "image/webp"
				}
				return fid, mType, matched.fileName, true
			}
			if !matched.ingestOK {
				return "", "", "", false
			}
			fid := ids.New()
			pendingByFileID[fid] = pendingMediaRef{fileID: fid, entry: matched}
			return fid, matched.ingested.MIME, matched.fileName, true
		}

		resolvedBlocks := block.ResolveMarkdownBlocks(n.doc, resolveLink, resolveMedia)
		if dryRun {
			if maxImportedBlockDepth(resolvedBlocks, 0) > page.MaxBlockDepth {
				warnings = append(warnings, store.ImportWarning{
					Code:    "toggle_depth_exceeded",
					Message: fmt.Sprintf("Page %q has nested toggles exceeding maximum depth (%d levels); deeper blocks will be flattened.", n.cleanTitle, page.MaxBlockDepth+1),
				})
			}
			pDir := parentDirOfNote(n)
			previewPages = append(previewPages, extImportPreviewPage{
				Title:      n.cleanTitle,
				Path:       n.relPath,
				ParentPath: pDir,
				Depth:      n.depth,
				Blocks:     countImportedBlocks(resolvedBlocks),
			})
			continue
		}

		if len(resolvedBlocks) > 0 && s.pageSvc != nil {
			ops := make([]page.Op, 0, countImportedBlocks(resolvedBlocks))
			blockFiles := make([]struct {
				blockID string
				fileID  string
			}, 0)
			truncatedWarned := false
			depthWarned := false
			prependFalse := false

			var appendImportedOps func(blocks []block.ImportedBlock, parentChain [page.MaxBlockDepth + 1]*string, depth int)
			appendImportedOps = func(blocks []block.ImportedBlock, parentChain [page.MaxBlockDepth + 1]*string, depth int) {
				for _, ib := range blocks {
					if len(ops) >= page.MaxLiveBlocksPerPage {
						if !truncatedWarned {
							truncatedWarned = true
							warnings = append(warnings, store.ImportWarning{
								Code:    "page_blocks_truncated",
								Message: fmt.Sprintf("Truncated page %q at %d blocks limit.", n.cleanTitle, page.MaxLiveBlocksPerPage),
								PageID:  n.pageID,
							})
						}
						return
					}
					effDepth := depth
					if effDepth > page.MaxBlockDepth {
						effDepth = page.MaxBlockDepth
						if !depthWarned {
							depthWarned = true
							warnings = append(warnings, store.ImportWarning{
								Code:    "toggle_depth_exceeded",
								Message: fmt.Sprintf("Page %q has nested toggles exceeding maximum depth (%d levels); deeper blocks were flattened.", n.cleanTitle, page.MaxBlockDepth+1),
								PageID:  n.pageID,
							})
						}
					}
					var parentID *string
					if effDepth > 0 {
						parentID = parentChain[effDepth-1]
					}
					bid := ids.New()
					ops = append(ops, page.Op{
						OpID:          ids.New(),
						Kind:          "insert_block",
						ClientBlockID: bid,
						ParentID:      parentID,
						Prepend:       &prependFalse,
						Type:          ib.Type,
						Props:         ib.Props,
					})
					for _, fid := range block.ExtractFileIDs(ib.Type, ib.Props) {
						if _, exists := pendingByFileID[fid]; exists {
							blockFiles = append(blockFiles, struct {
								blockID string
								fileID  string
							}{blockID: bid, fileID: fid})
						}
					}
					if len(ib.Children) > 0 {
						nextChain := parentChain
						nextChain[effDepth] = &bid
						appendImportedOps(ib.Children, nextChain, depth+1)
					}
				}
			}
			appendImportedOps(resolvedBlocks, [page.MaxBlockDepth + 1]*string{}, 0)

			if _, berr := applyImportBlocksBatched(r.Context(), s.pageSvc, ws.ID, n.pageID, p.UserID, n.pageVer, ops); berr != nil {
				warnings = append(warnings, store.ImportWarning{
					Code:    "page_blocks_failed",
					Message: fmt.Sprintf("Some blocks failed to import on %q: %v.", n.cleanTitle, berr),
					PageID:  n.pageID,
				})
			} else {
				importedBlocks += len(ops)
				createdFiles := make(map[string]bool)
				nowUTC := s.nowFn().UTC()
				for _, bf := range blockFiles {
					if createdFiles[bf.fileID] {
						continue
					}
					pm, okPM := pendingByFileID[bf.fileID]
					if !okPM {
						continue
					}
					bidCopy := bf.blockID
					pgIDCopy := n.pageID
					if _, ferr := s.deps.Store.CreateFileRecord(r.Context(), store.FileRecord{
						ID:          pm.fileID,
						WorkspaceID: ws.ID,
						PageID:      &pgIDCopy,
						BlockID:     &bidCopy,
						UploaderID:  p.UserID,
						Name:        pm.entry.fileName,
						MIME:        pm.entry.ingested.MIME,
						SizeBytes:   pm.entry.ingested.SizeBytes,
						SHA256:      pm.entry.ingested.SHA256,
						StorageKey:  pm.entry.ingested.StorageKey,
						Width:       pm.entry.ingested.Width,
						Height:      pm.entry.ingested.Height,
						Status:      "ready",
						CreatedAt:   nowUTC,
					}); ferr == nil {
						createdFiles[bf.fileID] = true
						usedBlobSHAs[pm.entry.ingested.SHA256] = true
						importedFiles++
					}
				}
			}
		}
	}

	if warnings == nil {
		warnings = []store.ImportWarning{}
	}

	if dryRun {
		previewDBs := make([]extImportPreviewDB, 0, len(csvs))
		for _, c := range csvs {
			previewDBs = append(previewDBs, extImportPreviewDB{
				Title:   c.cleanTitle,
				Path:    c.relPath,
				Rows:    c.parsed.TotalRows,
				Columns: len(c.parsed.Columns),
			})
		}
		mediaCount := 0
		for _, m := range media {
			if !m.skipError {
				mediaCount++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"preview":          true,
			"source":           sourceName,
			"pages":            previewPages,
			"databases":        previewDBs,
			"media_count":      mediaCount,
			"resolved_links":   resolvedLinks,
			"unresolved_links": unresolvedLinks,
			"warnings":         warnings,
		})
		return
	}

	committed = true
	// Clean up any ingested blobs that were not referenced by any imported block.
	if s.blobSvc != nil {
		for _, sha := range ingestedSHAs {
			if !usedBlobSHAs[sha] {
				_ = s.blobSvc.DeleteUnreferencedBlob(r.Context(), sha)
			}
		}
	}

	s.publishTreeInv(r.Context(), ws.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_import_external", "workspace", ws.ID, "allow", ws.ID, map[string]any{
		"source":             sourceName,
		"imported_pages":     importedPages,
		"imported_databases": importedDBs,
		"imported_rows":      importedRows,
		"imported_blocks":    importedBlocks,
		"imported_files":     importedFiles,
		"resolved_links":     resolvedLinks,
		"unresolved_links":   unresolvedLinks,
		"warning_count":      len(warnings),
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"preview":            false,
		"source":             sourceName,
		"imported_pages":     importedPages,
		"imported_databases": importedDBs,
		"imported_rows":      importedRows,
		"imported_blocks":    importedBlocks,
		"imported_files":     importedFiles,
		"resolved_links":     resolvedLinks,
		"unresolved_links":   unresolvedLinks,
		"first_page_id":      firstPageID,
		"workspace_slug":     ws.Slug,
		"warnings":           warnings,
	})
}

func countImportedBlocks(blocks []block.ImportedBlock) int {
	total := 0
	for _, b := range blocks {
		total++
		total += countImportedBlocks(b.Children)
	}
	return total
}

func maxImportedBlockDepth(blocks []block.ImportedBlock, curDepth int) int {
	maxD := -1
	for _, b := range blocks {
		if curDepth > maxD {
			maxD = curDepth
		}
		if len(b.Children) > 0 {
			if childMax := maxImportedBlockDepth(b.Children, curDepth+1); childMax > maxD {
				maxD = childMax
			}
		}
	}
	return maxD
}

func normalizeExternalZipPath(raw string) (cleaned string, ok bool, skip bool) {
	name := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if name == "" || strings.HasPrefix(name, "/") {
		return "", false, false
	}
	if len(name) >= 2 && ((name[0] >= 'A' && name[0] <= 'Z') || (name[0] >= 'a' && name[0] <= 'z')) && name[1] == ':' {
		return "", false, false
	}
	parts := strings.Split(strings.TrimSuffix(name, "/"), "/")
	for _, seg := range parts {
		if seg == ".." {
			return "", false, false
		}
		if seg == "__MACOSX" || seg == ".obsidian" || seg == ".git" || seg == ".trash" || strings.EqualFold(seg, ".ds_store") || strings.HasPrefix(seg, "._") {
			return "", true, true
		}
	}
	cleaned = path.Clean(name)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", false, false
	}
	return cleaned, true, false
}

func splitNotionStemUUID(stem string) (clean, uuid string) {
	s := strings.TrimSpace(stem)
	if m := extNotionOnlyUUIDRe.FindStringSubmatch(s); len(m) == 2 {
		return s, m[1]
	}
	if m := extNotionTrailingUUIDRe.FindStringSubmatch(s); len(m) == 3 {
		prefix := strings.TrimSpace(m[1])
		if prefix != "" {
			return prefix, m[2]
		}
	}
	return s, ""
}

func applyImportBlocksBatched(
	ctx context.Context,
	svc *page.Service,
	workspaceID, pageID, actorID string,
	baseVersion int64,
	ops []page.Op,
) (int64, error) {
	if svc == nil || len(ops) == 0 {
		return baseVersion, nil
	}
	const maxOpsChunk = 80
	const maxBytesChunk = 180 * 1024

	curVer := baseVersion
	for start := 0; start < len(ops); {
		end := start
		bytesUsed := 0
		for end < len(ops) && (end-start) < maxOpsChunk {
			opBytes := len(ops[end].Props) + 256
			if end > start && bytesUsed+opBytes > maxBytesChunk {
				break
			}
			bytesUsed += opBytes
			end++
		}
		chunk := ops[start:end]
		resp, err := svc.ApplyBatch(ctx, page.BatchRequest{
			WorkspaceID:         workspaceID,
			PageID:              pageID,
			ActorID:             actorID,
			BaseVersion:         curVer,
			Ops:                 chunk,
			SkipInsertRevisions: true,
		})
		if err != nil {
			return curVer, err
		}
		curVer = resp.PageVersion
		start = end
	}
	return curVer, nil
}
