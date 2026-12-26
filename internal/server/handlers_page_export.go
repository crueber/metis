package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/store"
)

type pageExportAsset struct {
	fileID  string
	rec     store.FileRecord
	zipPath string // e.g. "assets/01ab23cd-diagram.png"
}

type pageExportNode struct {
	page    store.Page
	relPath string // e.g. "pages/guide.md" or "pages/guide/subpage.md"
}

const (
	maxHTMLInlineFileBytes  = 2 << 20  // 2 MiB per inlined image
	maxHTMLInlineTotalBytes = 10 << 20 // 10 MiB total inline budget per single-page HTML export
)

var pageExportHTMLTemplate = template.Must(template.New("page_export_html").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
:root{--bg:#fbfaf7;--ink:#1b1d21;--muted:#5b6068;--line:#e3dfd5;--paper:#ffffff;--accent:#234e70;--code-bg:#f3f1eb;--callout:#f6f3ec;}
*{box-sizing:border-box;}
body{margin:0;background:var(--bg);color:var(--ink);font-family:Georgia,"Iowan Old Style","Times New Roman",serif;line-height:1.65;-webkit-font-smoothing:antialiased;}
main.doc{max-width:740px;margin:0 auto;padding:48px 24px 72px;}
header.doc-head{margin-bottom:28px;padding-bottom:18px;border-bottom:1px solid var(--line);}
.doc-icon{font-size:28px;margin-bottom:8px;display:block;}
h1.doc-title{margin:0;font-size:2.1rem;line-height:1.2;letter-spacing:-0.02em;font-weight:700;}
h2,h3,h4{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;line-height:1.3;margin:1.5em 0 0.5em;color:var(--ink);}
h2{font-size:1.45rem;} h3{font-size:1.2rem;} h4{font-size:1.05rem;}
p{margin:0 0 1em;}
a{color:var(--accent);text-decoration:underline;text-underline-offset:2px;}
blockquote{margin:1.2em 0;padding:4px 0 4px 16px;border-left:3px solid var(--accent);color:var(--muted);}
aside.callout{margin:1.2em 0;padding:12px 16px;background:var(--callout);border:1px solid var(--line);border-radius:6px;}
aside.callout.tone-warning{border-left:4px solid #b45309;}
aside.callout.tone-danger{border-left:4px solid #b91c1c;}
aside.callout.tone-success{border-left:4px solid #15803d;}
aside.callout.tone-info{border-left:4px solid var(--accent);}
pre{margin:1.2em 0;padding:14px 16px;background:var(--code-bg);border:1px solid var(--line);border-radius:6px;overflow-x:auto;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:0.88rem;line-height:1.5;}
code{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:0.88em;background:var(--code-bg);padding:1px 4px;border-radius:3px;}
pre code{background:none;padding:0;}
hr{border:0;border-top:1px solid var(--line);margin:2em 0;}
ul,ol{margin:0 0 1em;padding-left:1.5em;}
ul.todo-list{list-style:none;padding-left:0.2em;}
li{margin:0.25em 0;}
details.toggle{margin:0.8em 0;padding:8px 12px;border:1px solid var(--line);border-radius:6px;background:var(--paper);}
details.toggle summary{cursor:pointer;font-weight:600;}
figure.img{margin:1.4em 0;}
figure.img img,.export-figure img{max-width:100%;height:auto;border-radius:6px;border:1px solid var(--line);}
figure.img figcaption,.export-figure figcaption{margin-top:6px;font-size:0.88rem;color:var(--muted);}
.export-figure{margin:1.4em 0;}
pre.mermaid{margin:0.6em 0 0;}
.file-card,.bookmark-card,.export-attachment{display:block;margin:1em 0;padding:12px 14px;border:1px solid var(--line);border-radius:6px;background:var(--paper);text-decoration:none;color:var(--ink);font-family:system-ui,-apple-system,"Segoe UI",sans-serif;}
.export-attachment-name{font-weight:600;font-size:0.95rem;color:var(--ink);}
.export-attachment-meta{font-size:0.84rem;color:var(--muted);margin-top:3px;}
.bookmark-title{font-weight:600;color:var(--accent);}
.bookmark-desc{font-size:0.9rem;color:var(--muted);margin-top:4px;}
.bookmark-url{font-size:0.8rem;color:var(--muted);margin-top:4px;word-break:break-all;}
table{width:100%;border-collapse:collapse;margin:1.4em 0;font-family:system-ui,-apple-system,"Segoe UI",sans-serif;font-size:0.92rem;background:var(--paper);}
th,td{border:1px solid var(--line);padding:8px 10px;text-align:left;vertical-align:top;}
th{background:var(--code-bg);font-weight:600;}
.math-block{margin:1.2em 0;padding:12px 16px;background:var(--paper);border:1px solid var(--line);border-radius:6px;text-align:center;overflow-x:auto;}
.m-frac{display:inline-flex;flex-direction:column;align-items:center;vertical-align:middle;margin:0 2px;}
.m-num{border-bottom:1px solid currentColor;padding:0 3px;}
.m-den{padding:0 3px;}
.columns{display:grid;grid-template-columns:repeat(auto-fit,minmax(200px,1fr));gap:16px;margin:1.2em 0;}
.toc{margin:1.2em 0;padding:12px 16px;background:var(--paper);border:1px solid var(--line);border-radius:6px;font-family:system-ui,-apple-system,"Segoe UI",sans-serif;font-size:0.9rem;}
.toc ul{margin:6px 0 0;}
.children{margin-left:18px;border-left:2px solid var(--line);padding-left:14px;}
.txt-muted{color:#5b6068;} .txt-accent{color:#234e70;} .txt-red{color:#b91c1c;} .txt-orange{color:#c2410c;} .txt-yellow{color:#a16207;} .txt-green{color:#15803d;} .txt-blue{color:#1d4ed8;} .txt-purple{color:#6d28d9;} .txt-pink{color:#be185d;} .txt-amber{color:#b45309;}
.bg-muted{background:#f1f5f9;} .bg-red{background:#fee2e2;} .bg-orange{background:#ffedd5;} .bg-yellow{background:#fef9c3;} .bg-green{background:#dcfce7;} .bg-blue{background:#dbeafe;} .bg-purple{background:#f3e8ff;} .bg-pink{background:#fce7f3;} .bg-amber{background:#fef3c7;} .bg-slate{background:#f1f5f9;}
</style>
</head>
<body>
<main class="doc">
<header class="doc-head">
{{if .Icon}}<span class="doc-icon">{{.Icon}}</span>{{end}}
<h1 class="doc-title">{{.Title}}</h1>
</header>
{{.Body}}
</main>
</body>
</html>
`))

// GET /api/v1/pages/{pageID}/export
func (s *Server) handleAPIPageExport(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))

	ws, mem, rootPg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || rootPg.DeletedAt != nil || !s.canViewPageACL(r.Context(), w, r, ws, mem, rootPg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "md"
	}
	if format != "md" && format != "html" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "format must be md or html.", false, []FieldError{{Field: "format", Code: "invalid"}})
		return
	}

	includeSubpages := parseBoolParam(r.URL.Query().Get("include_subpages"), false)
	safeSlug := sanitizePageExportFilename(rootPg.Slug, rootPg.Title, rootPg.ID)

	if !includeSubpages {
		var payload []byte
		var warnings []string
		var rerr error
		if format == "md" {
			payload, rerr = s.renderPageMarkdownExport(r.Context(), ws, mem, p.UserID, rootPg, nil, "")
		} else {
			payload, warnings, rerr = s.renderPageHTMLExport(r.Context(), ws, mem, p.UserID, rootPg, nil, "")
		}
		if rerr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to render page export.", true, nil)
			return
		}
		if format == "md" {
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.md"`, safeSlug))
		} else {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.html"`, safeSlug))
			if len(warnings) > 0 {
				w.Header().Set("X-Metis-Export-Warning", strings.Join(warnings, "; "))
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
		return
	}

	// Subtree ZIP export: walk visible descendants ACL-safely.
	extendTransferDeadlines(w, transferHTTPTimeout)
	nodes, err := s.collectExportSubtreeNodes(r.Context(), ws, mem, p.UserID, rootPg, format)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to collect page subtree.", true, nil)
		return
	}

	assets := make(map[string]pageExportAsset)
	usedAssetNames := make(map[string]bool)
	registerFile := func(fileID string) {
		if fileID == "" {
			return
		}
		if _, exists := assets[fileID]; exists {
			return
		}
		rec, ferr := s.deps.Store.GetFileByID(r.Context(), ws.ID, fileID)
		if ferr != nil || rec.DeletedAt != nil || rec.Status != "ready" {
			return
		}
		if rec.PageID != nil && *rec.PageID != "" {
			if fpg, perr := s.deps.Store.GetPageByID(r.Context(), ws.ID, *rec.PageID); perr != nil || fpg.DeletedAt != nil || !s.canViewPageACL(r.Context(), nil, nil, ws, mem, fpg) {
				return
			}
		}
		assetName := uniqueExportAssetName(rec.Name, rec.ID, usedAssetNames)
		assets[fileID] = pageExportAsset{
			fileID:  fileID,
			rec:     rec,
			zipPath: "assets/" + assetName,
		}
	}

	// Pre-scan blocks for referenced media IDs so all pages get accurate relative asset links.
	for _, nd := range nodes {
		blocks, berr := s.deps.Store.ListLiveBlocksByPage(r.Context(), nd.page.ID)
		if berr == nil {
			for _, b := range blocks {
				for _, fid := range block.ExtractFileIDs(b.Type, json.RawMessage(b.Props)) {
					registerFile(fid)
				}
			}
		}
		if nd.page.Cover != nil {
			if pc, ok := store.ParsePageCover(*nd.page.Cover); ok && pc.Kind == "image" && pc.FileID != "" {
				registerFile(pc.FileID)
			}
		}
	}

	tmpFile, err := os.CreateTemp("", "metis-page-export-*.zip")
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to stage export archive.", true, nil)
		return
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	lw := &limitedExportWriter{w: tmpFile, limit: s.exportSizeCap()}
	zw := zip.NewWriter(lw)

	for _, nd := range nodes {
		var rendered []byte
		var rerr error
		if format == "md" {
			rendered, rerr = s.renderPageMarkdownExport(r.Context(), ws, mem, p.UserID, nd.page, assets, nd.relPath)
		} else {
			rendered, _, rerr = s.renderPageHTMLExport(r.Context(), ws, mem, p.UserID, nd.page, assets, nd.relPath)
		}
		if rerr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to render exported subpage.", true, nil)
			return
		}
		pw, cerr := zw.Create(nd.relPath)
		if cerr != nil {
			if errors.Is(cerr, errExportTooLarge) {
				writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Page export exceeds maximum archive size limit.", false, nil)
				return
			}
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to write page entry to archive.", true, nil)
			return
		}
		if _, werr := pw.Write(rendered); werr != nil {
			if errors.Is(werr, errExportTooLarge) {
				writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Page export exceeds maximum archive size limit.", false, nil)
				return
			}
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to write page content to archive.", true, nil)
			return
		}
	}

	if s.blobSvc != nil && s.blobSvc.Store() != nil && len(assets) > 0 {
		assetList := make([]pageExportAsset, 0, len(assets))
		for _, a := range assets {
			assetList = append(assetList, a)
		}
		sort.Slice(assetList, func(i, j int) bool { return assetList[i].zipPath < assetList[j].zipPath })
		for _, a := range assetList {
			rc, _, oerr := s.blobSvc.OpenStream(r.Context(), a.rec.SHA256)
			if oerr != nil {
				continue
			}
			aw, cerr := zw.CreateHeader(&zip.FileHeader{
				Name:   a.zipPath,
				Method: zip.Store,
			})
			if cerr != nil {
				_ = rc.Close()
				if errors.Is(cerr, errExportTooLarge) {
					writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Page export exceeds maximum archive size limit.", false, nil)
					return
				}
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to write asset to archive.", true, nil)
				return
			}
			_, copyErr := io.Copy(aw, rc)
			_ = rc.Close()
			if copyErr != nil {
				if errors.Is(copyErr, errExportTooLarge) {
					writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Page export exceeds maximum archive size limit.", false, nil)
					return
				}
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to stream asset into archive.", true, nil)
				return
			}
		}
	}

	if err := zw.Close(); err != nil {
		if errors.Is(err, errExportTooLarge) {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "export_too_large", "Payload Too Large", "Page export exceeds maximum archive size limit.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to finalize export archive.", true, nil)
		return
	}
	if err := tmpFile.Close(); err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to finalize export archive.", true, nil)
		return
	}

	// #nosec G304 -- tmpPath is created by os.CreateTemp above
	f, err := os.Open(tmpPath)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to open export archive.", true, nil)
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, safeSlug))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func (s *Server) collectExportSubtreeNodes(
	ctx context.Context,
	ws store.Workspace,
	mem store.Membership,
	userID string,
	rootPg store.Page,
	ext string,
) ([]pageExportNode, error) {
	sidebarPages, err := s.deps.Store.ListSidebarPages(ctx, ws.ID, userID)
	if err != nil {
		return nil, err
	}
	childrenByParent := make(map[string][]store.Page)
	for _, pg := range sidebarPages {
		if pg.ParentPageID != nil && *pg.ParentPageID != "" {
			childrenByParent[*pg.ParentPageID] = append(childrenByParent[*pg.ParentPageID], pg)
		}
	}

	var nodes []pageExportNode
	var walk func(pg store.Page, dirRel string, usedNames map[string]bool)
	walk = func(pg store.Page, dirRel string, usedNames map[string]bool) {
		if len(nodes) >= maxImportPages {
			return
		}
		base := sanitizePageExportFilename(pg.Slug, pg.Title, pg.ID)
		stem := base
		for n := 2; usedNames[strings.ToLower(stem)]; n++ {
			stem = fmt.Sprintf("%s-%d", base, n)
		}
		usedNames[strings.ToLower(stem)] = true

		fileRel := path.Join(dirRel, stem+"."+ext)
		nodes = append(nodes, pageExportNode{
			page:    pg,
			relPath: fileRel,
		})

		kids := childrenByParent[pg.ID]
		if len(kids) == 0 {
			return
		}
		childDir := path.Join(dirRel, stem)
		childUsed := make(map[string]bool)
		for _, ch := range kids {
			if ch.DeletedAt != nil || !s.canViewPageACL(ctx, nil, nil, ws, mem, ch) {
				// Prune inaccessible/deleted children and all their descendants.
				continue
			}
			walk(ch, childDir, childUsed)
		}
	}

	walk(rootPg, "pages", make(map[string]bool))
	return nodes, nil
}

type orderedBlockNode struct {
	block    store.Block
	children []*orderedBlockNode
}

func orderPageBlocksTree(blocks []store.Block) []*orderedBlockNode {
	byID := make(map[string]*orderedBlockNode, len(blocks))
	ordered := make([]*orderedBlockNode, len(blocks))
	for i := range blocks {
		nd := &orderedBlockNode{block: blocks[i]}
		byID[blocks[i].ID] = nd
		ordered[i] = nd
	}
	var roots []*orderedBlockNode
	for _, nd := range ordered {
		if nd.block.ParentBlockID != nil && *nd.block.ParentBlockID != "" {
			if parent, ok := byID[*nd.block.ParentBlockID]; ok {
				parent.children = append(parent.children, nd)
				continue
			}
		}
		roots = append(roots, nd)
	}
	return roots
}

func (s *Server) projectCollectionForExport(
	ctx context.Context,
	ws store.Workspace,
	mem store.Membership,
	userID, collID, viewID string,
) (dbview.ProjectedView, bool) {
	if s.dbViewSvc == nil || collID == "" {
		return dbview.ProjectedView{}, false
	}
	coll, err := s.dbViewSvc.GetCollection(ctx, ws.ID, collID)
	if err != nil {
		return dbview.ProjectedView{}, false
	}
	hostPg, err := s.deps.Store.GetPageByID(ctx, ws.ID, coll.PageID)
	if err != nil || hostPg.DeletedAt != nil || !s.canViewPageACL(ctx, nil, nil, ws, mem, hostPg) {
		return dbview.ProjectedView{}, false
	}
	in := dbview.ProjectViewInput{
		WorkspaceID:  ws.ID,
		CollectionID: collID,
		ViewID:       viewID,
		ViewerUserID: userID,
		Limit:        500,
		CanViewRow: func(rp store.Page) bool {
			return s.canViewPageACL(ctx, nil, nil, ws, mem, rp)
		},
	}
	proj, err := s.dbViewSvc.ProjectView(ctx, in)
	if err != nil && viewID != "" {
		in.ViewID = ""
		proj, err = s.dbViewSvc.ProjectView(ctx, in)
	}
	if err != nil {
		return dbview.ProjectedView{}, false
	}
	return proj, true
}

func (s *Server) renderPageMarkdownExport(
	ctx context.Context,
	ws store.Workspace,
	mem store.Membership,
	userID string,
	pg store.Page,
	assets map[string]pageExportAsset,
	pageRelPath string,
) ([]byte, error) {
	blocks, err := s.deps.Store.ListLiveBlocksByPage(ctx, pg.ID)
	if err != nil {
		return nil, err
	}
	var md strings.Builder
	md.WriteString("# ")
	md.WriteString(fallbackTitle(pg.Title))
	md.WriteString("\n\n")

	renderDatabaseMD := func(collID, viewID string) {
		proj, ok := s.projectCollectionForExport(ctx, ws, mem, userID, collID, viewID)
		if !ok || len(proj.Properties) == 0 {
			return
		}
		md.WriteByte('|')
		for _, prop := range proj.Properties {
			md.WriteByte(' ')
			md.WriteString(escapeMarkdownTableCell(prop.Name))
			md.WriteString(" |")
		}
		md.WriteByte('\n')
		md.WriteByte('|')
		for range proj.Properties {
			md.WriteString(" --- |")
		}
		md.WriteByte('\n')
		for _, row := range proj.Rows {
			md.WriteByte('|')
			for _, prop := range proj.Properties {
				val := ""
				if prop.Type == dbview.PropTitle {
					val = row.Title
				} else if cell, okCell := row.Cells[prop.ID]; okCell {
					val = cell.Display
				}
				md.WriteByte(' ')
				md.WriteString(escapeMarkdownTableCell(val))
				md.WriteString(" |")
			}
			md.WriteByte('\n')
		}
		md.WriteByte('\n')
	}

	var writeNode func(nd *orderedBlockNode)
	writeNode = func(nd *orderedBlockNode) {
		b := nd.block
		if b.Type == block.TypeDatabase {
			var dp block.DatabaseProps
			if json.Unmarshal([]byte(b.Props), &dp) == nil && dp.CollectionID != "" {
				renderDatabaseMD(dp.CollectionID, dp.ViewID)
			}
		} else {
			rendered := block.ExportMarkdown(b.Type, json.RawMessage(b.Props), b.PlainText, b.Depth)
			if len(assets) > 0 && pageRelPath != "" && (b.Type == block.TypeImage || b.Type == block.TypeFile) {
				for _, fid := range block.ExtractFileIDs(b.Type, json.RawMessage(b.Props)) {
					if a, okA := assets[fid]; okA {
						relAsset := relativeAssetHref(pageRelPath, a.zipPath)
						rendered = strings.ReplaceAll(rendered, "/f/"+fid, relAsset)
					}
				}
			}
			if strings.TrimSpace(rendered) != "" {
				md.WriteString(rendered)
				if !strings.HasSuffix(rendered, "\n\n") {
					if strings.HasSuffix(rendered, "\n") {
						md.WriteByte('\n')
					} else {
						md.WriteString("\n\n")
					}
				}
			}
		}
		for _, ch := range nd.children {
			writeNode(ch)
		}
	}

	roots := orderPageBlocksTree(blocks)
	for _, r := range roots {
		writeNode(r)
	}

	if pg.Kind == "collection" && s.dbViewSvc != nil {
		hasDBBlock := false
		for _, b := range blocks {
			if b.Type == block.TypeDatabase {
				hasDBBlock = true
				break
			}
		}
		if !hasDBBlock {
			if coll, cerr := s.dbViewSvc.GetCollectionByPageID(ctx, ws.ID, pg.ID); cerr == nil {
				renderDatabaseMD(coll.ID, "")
			}
		}
	}

	return []byte(md.String()), nil
}

func (s *Server) renderPageHTMLExport(
	ctx context.Context,
	ws store.Workspace,
	mem store.Membership,
	userID string,
	pg store.Page,
	assets map[string]pageExportAsset,
	pageRelPath string,
) ([]byte, []string, error) {
	blocks, err := s.deps.Store.ListLiveBlocksByPage(ctx, pg.ID)
	if err != nil {
		return nil, nil, err
	}
	roots := orderPageBlocksTree(blocks)

	isSinglePageHTML := assets == nil && pageRelPath == ""
	inlineBudget := int64(maxHTMLInlineTotalBytes)
	var warnings []string
	seenWarnings := make(map[string]bool)
	addWarning := func(msg string) {
		if msg == "" || seenWarnings[msg] {
			return
		}
		seenWarnings[msg] = true
		warnings = append(warnings, msg)
	}

	var body strings.Builder
	var renderNode func(nd *orderedBlockNode)
	renderDatabaseHTML := func(collID, viewID string) {
		proj, ok := s.projectCollectionForExport(ctx, ws, mem, userID, collID, viewID)
		if !ok || len(proj.Properties) == 0 {
			return
		}
		body.WriteString("<table><thead><tr>")
		for _, prop := range proj.Properties {
			body.WriteString("<th>")
			body.WriteString(template.HTMLEscapeString(prop.Name))
			body.WriteString("</th>")
		}
		body.WriteString("</tr></thead><tbody>")
		for _, row := range proj.Rows {
			body.WriteString("<tr>")
			for _, prop := range proj.Properties {
				val := ""
				if prop.Type == dbview.PropTitle {
					val = row.Title
				} else if cell, okCell := row.Cells[prop.ID]; okCell {
					val = cell.Display
				}
				body.WriteString("<td>")
				body.WriteString(template.HTMLEscapeString(val))
				body.WriteString("</td>")
			}
			body.WriteString("</tr>")
		}
		body.WriteString("</tbody></table>\n")
	}

	resolveMediaURL := func(fid string) (string, bool) {
		if len(assets) > 0 && pageRelPath != "" {
			if a, ok := assets[fid]; ok {
				return relativeAssetHref(pageRelPath, a.zipPath), true
			}
		}
		return "", false
	}

	resolveAccessibleFile := func(fid string) (store.FileRecord, bool) {
		if fid == "" || s.deps.Store == nil {
			return store.FileRecord{}, false
		}
		rec, ferr := s.deps.Store.GetFileByID(ctx, ws.ID, fid)
		if ferr != nil || rec.DeletedAt != nil || rec.Status != "ready" {
			return store.FileRecord{}, false
		}
		if rec.PageID != nil && *rec.PageID != "" {
			if fpg, perr := s.deps.Store.GetPageByID(ctx, ws.ID, *rec.PageID); perr != nil || fpg.DeletedAt != nil || !s.canViewPageACL(ctx, nil, nil, ws, mem, fpg) {
				return store.FileRecord{}, false
			}
		}
		return rec, true
	}

	resolveInlineImage := func(fid string) (dataURI string, rec store.FileRecord, okFile bool) {
		var ok bool
		rec, ok = resolveAccessibleFile(fid)
		if !ok {
			return "", store.FileRecord{}, false
		}
		mimeType := normalizeExportImageMIME(rec.MIME)
		if mimeType == "" {
			return "", rec, true
		}
		if rec.SizeBytes > maxHTMLInlineFileBytes || rec.SizeBytes > inlineBudget {
			addWarning("One or more images exceeded the inline size cap and were rendered as attachment cards")
			return "", rec, true
		}
		if s.blobSvc == nil || s.blobSvc.Store() == nil {
			return "", rec, true
		}
		rc, _, oerr := s.blobSvc.OpenStream(ctx, rec.SHA256)
		if oerr != nil {
			return "", rec, true
		}
		data, rerr := io.ReadAll(io.LimitReader(rc, maxHTMLInlineFileBytes+1))
		_ = rc.Close()
		if rerr != nil {
			return "", rec, true
		}
		if int64(len(data)) > maxHTMLInlineFileBytes || int64(len(data)) > inlineBudget {
			addWarning("One or more images exceeded the inline size cap and were rendered as attachment cards")
			return "", rec, true
		}
		inlineBudget -= int64(len(data))
		return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data), rec, true
	}

	writeAttachmentCard := func(name string, sizeBytes int64, mimeType, note string) {
		cleanName := strings.TrimSpace(name)
		if cleanName == "" {
			cleanName = "Attachment"
		}
		var metaParts []string
		if sizeBytes > 0 {
			metaParts = append(metaParts, formatExportByteSize(sizeBytes))
		}
		if strings.TrimSpace(mimeType) != "" {
			metaParts = append(metaParts, strings.TrimSpace(mimeType))
		}
		if strings.TrimSpace(note) != "" {
			metaParts = append(metaParts, strings.TrimSpace(note))
		}
		body.WriteString(`<div class="export-attachment"><div class="export-attachment-name">`)
		body.WriteString(template.HTMLEscapeString(cleanName))
		body.WriteString(`</div>`)
		if len(metaParts) > 0 {
			body.WriteString(`<div class="export-attachment-meta">`)
			body.WriteString(template.HTMLEscapeString(strings.Join(metaParts, " · ")))
			body.WriteString(`</div>`)
		}
		body.WriteString("</div>\n")
	}

	renderNode = func(nd *orderedBlockNode) {
		b := nd.block
		raw := json.RawMessage(b.Props)
		parsed, perr := block.ParseProps(b.Type, raw)
		if perr != nil {
			if b.PlainText != "" {
				body.WriteString("<p>")
				body.WriteString(template.HTMLEscapeString(b.PlainText))
				body.WriteString("</p>\n")
			}
			for _, ch := range nd.children {
				renderNode(ch)
			}
			return
		}

		switch p := parsed.(type) {
		case block.ParagraphProps:
			body.WriteString("<p>")
			body.WriteString(string(block.RenderSpansHTML(p.Text)))
			body.WriteString("</p>\n")
		case block.HeadingProps:
			tag := "h2"
			switch p.Level {
			case 1:
				tag = "h2"
			case 2:
				tag = "h3"
			case 3:
				tag = "h4"
			}
			body.WriteString("<" + tag + ">")
			body.WriteString(string(block.RenderSpansHTML(p.Text)))
			body.WriteString("</" + tag + ">\n")
		case block.BulletListProps:
			body.WriteString("<ul>")
			for _, it := range p.Items {
				body.WriteString("<li>")
				body.WriteString(string(block.RenderSpansHTML(it.Text)))
				body.WriteString("</li>")
			}
			body.WriteString("</ul>\n")
		case block.NumberedListProps:
			if p.Start > 1 {
				body.WriteString(fmt.Sprintf(`<ol start="%d">`, p.Start))
			} else {
				body.WriteString("<ol>")
			}
			for _, it := range p.Items {
				body.WriteString("<li>")
				body.WriteString(string(block.RenderSpansHTML(it.Text)))
				body.WriteString("</li>")
			}
			body.WriteString("</ol>\n")
		case block.TodoProps:
			body.WriteString(`<ul class="todo-list">`)
			for _, it := range p.NormalizedItems() {
				checkedAttr := ""
				if it.Checked {
					checkedAttr = " checked"
				}
				body.WriteString(`<li><label><input type="checkbox" disabled` + checkedAttr + `> `)
				body.WriteString(string(block.RenderSpansHTML(it.Text)))
				body.WriteString(`</label></li>`)
			}
			body.WriteString("</ul>\n")
		case block.CalloutProps:
			tone := template.HTMLEscapeString(p.Tone)
			body.WriteString(`<aside class="callout tone-` + tone + `">`)
			body.WriteString(string(block.RenderSpansHTML(p.Text)))
			body.WriteString("</aside>\n")
		case block.BlockquoteProps:
			body.WriteString("<blockquote>")
			body.WriteString(string(block.RenderSpansHTML(p.Text)))
			body.WriteString("</blockquote>\n")
		case block.ToggleProps:
			openAttr := ""
			if p.Open {
				openAttr = " open"
			}
			body.WriteString(`<details class="toggle"` + openAttr + `><summary>`)
			body.WriteString(string(block.RenderSpansHTML(p.Text)))
			body.WriteString("</summary>\n")
			for _, ch := range nd.children {
				renderNode(ch)
			}
			body.WriteString("</details>\n")
			return
		case block.ColumnListProps:
			body.WriteString(`<div class="columns">`)
			for _, ch := range nd.children {
				renderNode(ch)
			}
			body.WriteString("</div>\n")
			return
		case block.ColumnProps:
			body.WriteString(`<div class="column">`)
			for _, ch := range nd.children {
				renderNode(ch)
			}
			body.WriteString("</div>\n")
			return
		case block.CodeProps:
			body.WriteString("<pre><code>")
			body.WriteString(template.HTMLEscapeString(p.Code))
			body.WriteString("</code></pre>\n")
		case block.EquationProps:
			body.WriteString(`<div class="math-block">`)
			body.WriteString(block.RenderMathHTML(p.Expression, true))
			body.WriteString("</div>\n")
		case block.DividerProps:
			body.WriteString("<hr>\n")
		case block.TOCProps:
			body.WriteString(`<nav class="toc"><strong>Table of Contents</strong><ul>`)
			for _, hb := range blocks {
				if hb.Type == block.TypeHeading {
					var hp block.HeadingProps
					if json.Unmarshal([]byte(hb.Props), &hp) == nil {
						body.WriteString("<li>")
						body.WriteString(template.HTMLEscapeString(block.PlainText(hp.Text)))
						body.WriteString("</li>")
					}
				}
			}
			body.WriteString("</ul></nav>\n")
		case block.BookmarkProps:
			if block.ValidateLinkHref(p.URL) == nil {
				title := p.Title
				if title == "" {
					title = p.URL
				}
				body.WriteString(`<a class="bookmark-card" href="` + template.HTMLEscapeString(p.URL) + `" rel="noopener noreferrer nofollow ugc">`)
				body.WriteString(`<div class="bookmark-title">` + template.HTMLEscapeString(title) + `</div>`)
				if p.Description != "" {
					body.WriteString(`<div class="bookmark-desc">` + template.HTMLEscapeString(p.Description) + `</div>`)
				}
				body.WriteString(`<div class="bookmark-url">` + template.HTMLEscapeString(p.URL) + `</div></a>` + "\n")
			}
		case block.ImageProps:
			if p.FileID != "" {
				alt := p.Alt
				if alt == "" {
					alt = p.Caption
				}
				if !isSinglePageHTML {
					if src, okSrc := resolveMediaURL(p.FileID); okSrc {
						body.WriteString(`<figure class="img"><img src="` + template.HTMLEscapeString(src) + `" alt="` + template.HTMLEscapeString(alt) + `">`)
						if p.Caption != "" {
							body.WriteString(`<figcaption>` + template.HTMLEscapeString(p.Caption) + `</figcaption>`)
						}
						body.WriteString("</figure>\n")
					} else {
						writeAttachmentCard(alt, 0, "", "Image unavailable")
					}
				} else {
					dataURI, rec, okFile := resolveInlineImage(p.FileID)
					if dataURI != "" {
						body.WriteString(`<figure class="img"><img src="` + template.HTMLEscapeString(dataURI) + `" alt="` + template.HTMLEscapeString(alt) + `">`)
						if p.Caption != "" {
							body.WriteString(`<figcaption>` + template.HTMLEscapeString(p.Caption) + `</figcaption>`)
						}
						body.WriteString("</figure>\n")
					} else if okFile {
						name := rec.Name
						if name == "" {
							name = alt
						}
						note := "Image not embedded (exceeded inline size cap)"
						if normalizeExportImageMIME(rec.MIME) == "" {
							note = "Image attachment"
						}
						writeAttachmentCard(name, rec.SizeBytes, rec.MIME, note)
					} else {
						writeAttachmentCard(alt, 0, "", "Image unavailable")
					}
				}
			}
		case block.FileProps:
			if p.FileID != "" {
				name := p.Name
				if name == "" {
					name = "Attachment"
				}
				if !isSinglePageHTML {
					if href, okHref := resolveMediaURL(p.FileID); okHref {
						body.WriteString(`<a class="file-card" href="` + template.HTMLEscapeString(href) + `" download>` + template.HTMLEscapeString(name) + `</a>` + "\n")
					} else {
						writeAttachmentCard(name, p.SizeBytes, p.Mime, "Attachment unavailable")
					}
				} else {
					rec, okFile := resolveAccessibleFile(p.FileID)
					if okFile {
						if rec.Name != "" {
							name = rec.Name
						}
						writeAttachmentCard(name, rec.SizeBytes, rec.MIME, "File attachment (not embedded in standalone HTML)")
					} else {
						writeAttachmentCard(name, p.SizeBytes, p.Mime, "Attachment unavailable")
					}
				}
			}
		case block.DatabaseProps:
			if p.CollectionID != "" {
				renderDatabaseHTML(p.CollectionID, p.ViewID)
			}
		case block.TableProps:
			if len(p.Rows) > 0 {
				body.WriteString("<table>")
				for ri, row := range p.Rows {
					if ri == 0 && p.Header {
						body.WriteString("<thead><tr>")
					} else {
						if ri == 0 || (ri == 1 && p.Header) {
							body.WriteString("<tbody>")
						}
						body.WriteString("<tr>")
					}
					for _, cell := range row {
						tag := "td"
						if ri == 0 && p.Header {
							tag = "th"
						}
						body.WriteString("<" + tag + ">")
						body.WriteString(string(block.RenderSpansHTML(cell)))
						body.WriteString("</" + tag + ">")
					}
					body.WriteString("</tr>")
					if ri == 0 && p.Header {
						body.WriteString("</thead>")
					}
				}
				if !p.Header || len(p.Rows) > 1 {
					body.WriteString("</tbody>")
				}
				body.WriteString("</table>\n")
			}
		case block.UnknownProps:
			var rawMeta struct {
				Source    string `json:"source"`
				Caption   string `json:"caption"`
				Name      string `json:"name"`
				Title     string `json:"title"`
				FileID    string `json:"file_id"`
				SizeBytes int64  `json:"size_bytes"`
			}
			if len(p.Raw) > 0 {
				_ = json.Unmarshal(p.Raw, &rawMeta)
			}
			switch b.Type {
			case "diagram", "whiteboard":
				capText := strings.TrimSpace(rawMeta.Caption)
				altText := capText
				if altText == "" {
					if b.Type == "diagram" {
						altText = "Diagram"
					} else {
						altText = "Whiteboard"
					}
				}
				renderedPreview := false
				if p.Envelope.PreviewFileID != "" {
					if !isSinglePageHTML {
						if src, okSrc := resolveMediaURL(p.Envelope.PreviewFileID); okSrc {
							body.WriteString(`<figure class="export-figure"><img src="` + template.HTMLEscapeString(src) + `" alt="` + template.HTMLEscapeString(altText) + `">`)
							if capText != "" {
								body.WriteString(`<figcaption>` + template.HTMLEscapeString(capText) + `</figcaption>`)
							}
							body.WriteString("</figure>\n")
							renderedPreview = true
						}
					} else if dataURI, _, okFile := resolveInlineImage(p.Envelope.PreviewFileID); okFile && dataURI != "" {
						body.WriteString(`<figure class="export-figure"><img src="` + template.HTMLEscapeString(dataURI) + `" alt="` + template.HTMLEscapeString(altText) + `">`)
						if capText != "" {
							body.WriteString(`<figcaption>` + template.HTMLEscapeString(capText) + `</figcaption>`)
						}
						body.WriteString("</figure>\n")
						renderedPreview = true
					}
				}
				if !renderedPreview {
					if b.Type == "diagram" {
						mermaidSrc := extractExportMermaidSource(rawMeta.Source, p.Envelope.Markdown)
						if mermaidSrc != "" {
							figCap := "Diagram (Mermaid source)"
							if capText != "" {
								figCap += " — " + capText
							}
							body.WriteString(`<figure class="export-figure"><figcaption>` + template.HTMLEscapeString(figCap) + `</figcaption><pre class="mermaid"><code>`)
							body.WriteString(template.HTMLEscapeString(mermaidSrc))
							body.WriteString("</code></pre></figure>\n")
						} else if p.Envelope.SearchText != "" {
							body.WriteString("<p>")
							body.WriteString(template.HTMLEscapeString(p.Envelope.SearchText))
							body.WriteString("</p>\n")
						}
					} else {
						writeAttachmentCard(altText, 0, "", "Whiteboard preview unavailable")
					}
				}
			case "pdf":
				fid := strings.TrimSpace(rawMeta.FileID)
				if fid == "" && len(p.Envelope.FileIDs) > 0 {
					fid = p.Envelope.FileIDs[0]
				}
				pdfName := firstNonEmptyTrimmed(rawMeta.Name, rawMeta.Title, extractExportMarkdownLinkLabel(p.Envelope.Markdown), rawMeta.Caption, "document.pdf")
				if !isSinglePageHTML && fid != "" {
					if href, okHref := resolveMediaURL(fid); okHref {
						body.WriteString(`<a class="file-card export-attachment" href="` + template.HTMLEscapeString(href) + `" download><div class="export-attachment-name">` + template.HTMLEscapeString(pdfName) + `</div>`)
						if rawMeta.SizeBytes > 0 {
							body.WriteString(`<div class="export-attachment-meta">` + template.HTMLEscapeString(formatExportByteSize(rawMeta.SizeBytes)+" · application/pdf") + `</div>`)
						}
						body.WriteString("</a>\n")
					} else {
						writeAttachmentCard(pdfName, rawMeta.SizeBytes, "application/pdf", "PDF attachment unavailable")
					}
				} else {
					var sz int64 = rawMeta.SizeBytes
					if fid != "" {
						if rec, okFile := resolveAccessibleFile(fid); okFile {
							if rec.Name != "" && rawMeta.Name == "" {
								pdfName = rec.Name
							}
							if rec.SizeBytes > 0 {
								sz = rec.SizeBytes
							}
						}
					}
					writeAttachmentCard(pdfName, sz, "application/pdf", "PDF attachment (not embedded in standalone HTML)")
				}
			default:
				if p.Envelope.Markdown != "" {
					body.WriteString("<pre><code>")
					body.WriteString(template.HTMLEscapeString(p.Envelope.Markdown))
					body.WriteString("</code></pre>\n")
				} else if p.Envelope.SearchText != "" {
					body.WriteString("<p>")
					body.WriteString(template.HTMLEscapeString(p.Envelope.SearchText))
					body.WriteString("</p>\n")
				}
			}
		}

		if len(nd.children) > 0 {
			body.WriteString(`<div class="children">`)
			for _, ch := range nd.children {
				renderNode(ch)
			}
			body.WriteString("</div>\n")
		}
	}

	for _, r := range roots {
		renderNode(r)
	}

	if pg.Kind == "collection" && s.dbViewSvc != nil {
		hasDBBlock := false
		for _, b := range blocks {
			if b.Type == block.TypeDatabase {
				hasDBBlock = true
				break
			}
		}
		if !hasDBBlock {
			if coll, cerr := s.dbViewSvc.GetCollectionByPageID(ctx, ws.ID, pg.ID); cerr == nil {
				renderDatabaseHTML(coll.ID, "")
			}
		}
	}

	var out bytes.Buffer
	// #nosec G203 -- body contains strictly RenderSpansHTML, RenderMathHTML, and template.HTMLEscapeString output
	if err := pageExportHTMLTemplate.Execute(&out, struct {
		Title string
		Icon  string
		Body  template.HTML
	}{
		Title: fallbackTitle(pg.Title),
		Icon:  ptrString(pg.Icon),
		Body:  template.HTML(body.String()),
	}); err != nil {
		return nil, warnings, err
	}
	return out.Bytes(), warnings, nil
}

func normalizeExportImageMIME(raw string) string {
	mt := strings.ToLower(strings.TrimSpace(raw))
	if semi := strings.IndexByte(mt, ';'); semi >= 0 {
		mt = strings.TrimSpace(mt[:semi])
	}
	switch mt {
	case "image/png", "image/jpeg", "image/webp", "image/gif", "image/svg+xml":
		return mt
	case "image/jpg":
		return "image/jpeg"
	default:
		return ""
	}
}

func formatExportByteSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024.0)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024.0*1024.0))
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/(1024.0*1024.0*1024.0))
	}
}

func extractExportMermaidSource(rawSource, md string) string {
	if s := strings.TrimSpace(rawSource); s != "" {
		return s
	}
	s := strings.TrimSpace(md)
	if !strings.HasPrefix(s, "```") {
		return ""
	}
	nl := strings.IndexByte(s, '\n')
	if nl < 0 {
		return ""
	}
	body := s[nl+1:]
	if end := strings.Index(body, "\n```"); end >= 0 {
		body = body[:end]
	} else {
		body = strings.TrimSuffix(body, "```")
	}
	return strings.TrimSpace(body)
}

func extractExportMarkdownLinkLabel(md string) string {
	s := strings.TrimSpace(md)
	if !strings.HasPrefix(s, "[") {
		return ""
	}
	endLabel := strings.Index(s, "](")
	if endLabel <= 1 {
		return ""
	}
	if strings.IndexByte(s[endLabel+2:], ')') < 0 {
		return ""
	}
	return strings.TrimSpace(s[1:endLabel])
}

func firstNonEmptyTrimmed(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func sanitizePageExportFilename(slug, title, fallbackID string) string {
	for _, cand := range []string{slug, title, fallbackID} {
		var b strings.Builder
		for _, r := range strings.ToLower(strings.TrimSpace(cand)) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				b.WriteRune(r)
			} else if r == ' ' {
				b.WriteByte('-')
			}
		}
		clean := strings.Trim(b.String(), "-_")
		if clean != "" {
			if len(clean) > 64 {
				clean = clean[:64]
			}
			return clean
		}
	}
	return "page"
}

func uniqueExportAssetName(origName, fileID string, used map[string]bool) string {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(origName)))
	if len(ext) > 12 || strings.ContainsAny(ext, `/\ `) {
		ext = ""
	}
	stem := strings.TrimSuffix(path.Base(strings.TrimSpace(origName)), path.Ext(strings.TrimSpace(origName)))
	var b strings.Builder
	for _, r := range strings.TrimSpace(stem) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteByte('-')
		}
	}
	cleanStem := strings.Trim(b.String(), "-_")
	if cleanStem == "" {
		cleanStem = "asset"
	}
	if len(cleanStem) > 48 {
		cleanStem = cleanStem[:48]
	}
	prefix := strings.ReplaceAll(fileID, "-", "")
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}
	cand := fmt.Sprintf("%s-%s%s", prefix, cleanStem, ext)
	for n := 2; used[strings.ToLower(cand)]; n++ {
		cand = fmt.Sprintf("%s-%s-%d%s", prefix, cleanStem, n, ext)
	}
	used[strings.ToLower(cand)] = true
	return cand
}

func relativeAssetHref(pageZipPath, assetZipPath string) string {
	dir := path.Dir(pageZipPath)
	if dir == "." || dir == "" {
		return assetZipPath
	}
	depth := strings.Count(dir, "/") + 1
	return strings.Repeat("../", depth) + assetZipPath
}

func escapeMarkdownTableCell(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", "\\|")
	return strings.TrimSpace(s)
}
