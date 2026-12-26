package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/comment"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/search"
	"git.packden.us/crueber/metis/internal/store"
)

type cliOptions struct {
	JSON      bool
	URL       string
	DataDir   string
	DBPath    string
	Workspace string
	AsEmail   string
}

type cliProfile struct {
	URL               string `json:"url"`
	Email             string `json:"email"`
	Workspace         string `json:"workspace,omitempty"`
	AccessToken       string `json:"access_token,omitempty"`
	SessionCookieName string `json:"session_cookie_name,omitempty"`
	SessionCookie     string `json:"session_cookie,omitempty"`
	CSRFCookieName    string `json:"csrf_cookie_name,omitempty"`
	CSRFToken         string `json:"csrf_token,omitempty"`
}

type cliWorkspace struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
	Plan string `json:"plan,omitempty"`
}

type cliPageSummary struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Slug         string    `json:"slug"`
	Kind         string    `json:"kind,omitempty"`
	Icon         string    `json:"icon,omitempty"`
	ParentPageID *string   `json:"parent_page_id,omitempty"`
	Depth        int       `json:"depth,omitempty"`
	Version      int       `json:"version,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitempty"`
}

type cliPageList struct {
	Workspace cliWorkspace     `json:"workspace"`
	Pages     []cliPageSummary `json:"pages"`
}

type cliPageDetail struct {
	Page        cliPageSummary `json:"page"`
	Markdown    string         `json:"markdown"`
	Blocks      []store.Block  `json:"blocks"`
	PageVersion int64          `json:"page_version"`
}

type cliCreatePageInput struct {
	Title    string
	ParentID string
	Template string
	Icon     string
	BodyMD   string
}

type cliUpdatePageInput struct {
	Title    *string
	Icon     *string
	ParentID *string
}

type cliAppendResult struct {
	PageID      string `json:"page_id"`
	PageVersion int64  `json:"page_version"`
	BlocksAdded int    `json:"blocks_added"`
}

type cliSearchInput struct {
	Query string
	Scope string
	Type  string
	Limit int
}

type cliSearchHit struct {
	PageID    string `json:"page_id"`
	BlockID   string `json:"block_id,omitempty"`
	Title     string `json:"title"`
	Kind      string `json:"kind,omitempty"`
	Path      string `json:"path,omitempty"`
	Snippet   string `json:"snippet,omitempty"`
	MatchKind string `json:"match_kind,omitempty"`
}

type cliSearchResult struct {
	Query   string         `json:"query"`
	Results []cliSearchHit `json:"results"`
	HasMore bool           `json:"has_more"`
	TookMS  int64          `json:"took_ms"`
}

type cliCollection struct {
	ID            string `json:"id"`
	PageID        string `json:"page_id"`
	Name          string `json:"name"`
	Slug          string `json:"slug"`
	DefaultViewID string `json:"default_view_id,omitempty"`
}

type cliProperty struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Options []string `json:"options,omitempty"`
}

type cliRow struct {
	PageID   string            `json:"page_id"`
	RowCode  string            `json:"row_code"`
	Title    string            `json:"title"`
	Status   string            `json:"status,omitempty"`
	Priority string            `json:"priority,omitempty"`
	Values   map[string]string `json:"values,omitempty"`
}

type cliRowsResult struct {
	Collection cliCollection `json:"collection"`
	Properties []cliProperty `json:"properties"`
	TotalCount int           `json:"total_count"`
	Rows       []cliRow      `json:"rows"`
	HasMore    bool          `json:"has_more"`
}

type cliRowCreated struct {
	PageID  string `json:"page_id"`
	RowCode string `json:"row_code"`
	Title   string `json:"title"`
	Version int    `json:"version"`
}

type cliRowUpdated struct {
	PageID  string            `json:"page_id"`
	RowCode string            `json:"row_code,omitempty"`
	Title   string            `json:"title"`
	Version int               `json:"version"`
	Values  map[string]string `json:"values,omitempty"`
}

type cliCSVImportResult struct {
	Collection   cliCollection  `json:"collection"`
	HostPage     cliPageSummary `json:"host_page"`
	CreatedProps int            `json:"created_props"`
	ImportedRows int            `json:"imported_rows"`
	SkippedRows  int            `json:"skipped_rows"`
	Href         string         `json:"href,omitempty"`
}

type cliBackend interface {
	Close() error
	Mode() string
	Target() string
	Actor() string
	ListWorkspaces(ctx context.Context) ([]cliWorkspace, error)
	ListPages(ctx context.Context, wsRef, kind string) (cliPageList, error)
	GetPage(ctx context.Context, wsRef, pageRef string) (cliPageDetail, error)
	CreatePage(ctx context.Context, wsRef string, in cliCreatePageInput) (cliPageSummary, error)
	AppendPage(ctx context.Context, wsRef, pageRef, bodyMD string) (cliAppendResult, error)
	UpdatePage(ctx context.Context, wsRef, pageRef string, in cliUpdatePageInput) (cliPageSummary, error)
	DeletePage(ctx context.Context, wsRef, pageRef string) error
	Search(ctx context.Context, wsRef string, in cliSearchInput) (cliSearchResult, error)
	ListDatabases(ctx context.Context, wsRef string) ([]cliCollection, error)
	ListDatabaseRows(ctx context.Context, wsRef, collRef, filter, sortBy, sortDir string, limit int) (cliRowsResult, error)
	AddDatabaseRow(ctx context.Context, wsRef, collRef, title string, props map[string]string) (cliRowCreated, error)
	UpdateDatabaseRow(ctx context.Context, wsRef, collRef, rowRef string, title *string, props map[string]string) (cliRowUpdated, error)
	ExportCollectionCSV(ctx context.Context, wsRef, collRef, viewRef string) ([]byte, string, error)
	ImportCollectionCSV(ctx context.Context, wsRef, collRef, title string, csvData []byte) (cliCSVImportResult, error)
	ListComments(ctx context.Context, wsRef, pageRef string) (comment.ThreadListResult, error)
	AddComment(ctx context.Context, wsRef, pageRef, blockID, body string) (comment.ThreadView, error)
}

func cliProfilePath(getenv func(string) string) (string, error) {
	if getenv != nil {
		if p := strings.TrimSpace(getenv("METIS_CLI_CONFIG")); p != "" {
			return p, nil
		}
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(base, "Metis", "cli.json"), nil
}

func loadCLIProfile(getenv func(string) string) (*cliProfile, string, error) {
	path, err := cliProfilePath(getenv)
	if err != nil {
		return nil, "", err
	}
	// #nosec G304 -- CLI profile path is the per-user config dir (or METIS_CLI_CONFIG override)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, path, nil
	}
	if err != nil {
		return nil, path, err
	}
	var p cliProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, path, fmt.Errorf("parse CLI profile %s: %w", path, err)
	}
	return &p, path, nil
}

func saveCLIProfile(getenv func(string) string, p cliProfile) (string, error) {
	path, err := cliProfilePath(getenv)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", fmt.Errorf("create config dir: %w", err)
	}
	b, err := json.MarshalIndent(p, "", "  ") // #nosec G117 -- CLI profile intentionally stores user OAuth credentials in 0600 local config file
	if err != nil {
		return "", err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return path, nil
}

func removeCLIProfile(getenv func(string) string) (string, error) {
	path, err := cliProfilePath(getenv)
	if err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return path, err
	}
	return path, nil
}

func resolveLocalPaths(opts cliOptions, getenv func(string) string) (string, string, error) {
	if opts.DBPath != "" {
		dbPath := opts.DBPath
		dir := opts.DataDir
		if dir == "" {
			dir = filepath.Dir(dbPath)
		}
		return dir, dbPath, nil
	}
	if opts.DataDir != "" {
		return opts.DataDir, filepath.Join(opts.DataDir, "metis.db"), nil
	}
	if getenv != nil {
		if db := strings.TrimSpace(getenv("METIS_DB_URL")); db != "" {
			dir := strings.TrimSpace(getenv("METIS_DATA_DIR"))
			if dir == "" {
				dir = filepath.Dir(db)
			}
			return dir, db, nil
		}
		if dir := strings.TrimSpace(getenv("METIS_DATA_DIR")); dir != "" {
			return dir, filepath.Join(dir, "metis.db"), nil
		}
	}

	// Auto-discover desktop standalone DB first, then ~/.metis/metis.db.
	if cfgBase, err := os.UserConfigDir(); err == nil {
		desktopDir := filepath.Join(cfgBase, "Metis")
		desktopDB := filepath.Join(desktopDir, "metis.db")
		if _, err := os.Stat(desktopDB); err == nil {
			return desktopDir, desktopDB, nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		legacyDir := filepath.Join(home, ".metis")
		legacyDB := filepath.Join(legacyDir, "metis.db")
		if _, err := os.Stat(legacyDB); err == nil {
			return legacyDir, legacyDB, nil
		}
	}
	if cfgBase, err := os.UserConfigDir(); err == nil {
		desktopDir := filepath.Join(cfgBase, "Metis")
		return desktopDir, filepath.Join(desktopDir, "metis.db"), nil
	}
	return "", "", errors.New("could not determine local Metis data directory; pass --data-dir, --db, or --url")
}

func openCLIBackend(ctx context.Context, opts cliOptions, getenv func(string) string) (cliBackend, error) {
	if opts.Workspace == "" && getenv != nil {
		opts.Workspace = strings.TrimSpace(getenv("METIS_WORKSPACE"))
	}
	if opts.AsEmail == "" && getenv != nil {
		opts.AsEmail = strings.TrimSpace(getenv("METIS_USER"))
	}

	explicitLocal := opts.DataDir != "" || opts.DBPath != ""
	remoteURL := strings.TrimSpace(opts.URL)
	if remoteURL == "" && !explicitLocal && getenv != nil {
		remoteURL = strings.TrimSpace(getenv("METIS_URL"))
	}

	prof, _, _ := loadCLIProfile(getenv)
	if !explicitLocal && (remoteURL != "" || (prof != nil && prof.URL != "" && (prof.AccessToken != "" || prof.SessionCookie != ""))) {
		if remoteURL == "" {
			remoteURL = prof.URL
		}
		if _, _, err := validateRemoteURL(remoteURL); err != nil {
			return nil, err
		}
		if prof == nil || (prof.AccessToken == "" && prof.SessionCookie == "") {
			return nil, fmt.Errorf("not logged in to %s; run: metis auth login --url %s --token-stdin", remoteURL, remoteURL)
		}
		if strings.TrimRight(prof.URL, "/") != strings.TrimRight(remoteURL, "/") {
			return nil, fmt.Errorf("saved session is for %s, not %s; run: metis auth login --url %s --token-stdin", prof.URL, remoteURL, remoteURL)
		}
		return newRemoteBackend(*prof), nil
	}

	dataDir, dbPath, err := resolveLocalPaths(opts, getenv)
	if err != nil {
		return nil, err
	}
	return openLocalBackend(ctx, dataDir, dbPath, opts.AsEmail)
}

// =========================================================================
// LOCAL SQLITE WAL BACKEND (works offline & concurrently with metis-desktop)
// =========================================================================

type localBackend struct {
	st         *store.Store
	pageSvc    *page.Service
	dbViewSvc  *dbview.Service
	searchSvc  *search.Service
	commentSvc *comment.Service
	user       store.User
	dbPath     string
}

func openLocalBackend(ctx context.Context, dataDir, dbPath, asEmail string) (*localBackend, error) {
	st, err := store.Open(ctx, dataDir, dbPath, store.Options{NoLock: true})
	if err != nil {
		return nil, fmt.Errorf("open local store (%s): %w", dbPath, err)
	}
	var u store.User
	if asEmail != "" {
		u, err = st.GetUserByEmail(ctx, asEmail)
		if err != nil {
			_ = st.Close()
			return nil, fmt.Errorf("find local user %q: %w", asEmail, err)
		}
	} else {
		u, err = st.GetUserByEmail(ctx, "local@metis.local")
		if err != nil {
			users, lerr := st.ListUsers(ctx, 5)
			if lerr != nil {
				_ = st.Close()
				return nil, fmt.Errorf("list local users: %w", lerr)
			}
			if len(users) > 0 {
				u = users[0]
			} else {
				u, _, err = st.EnsureStandaloneOwner(ctx, "local@metis.local", "", "Local Owner")
				if err != nil {
					_ = st.Close()
					return nil, fmt.Errorf("initialize standalone owner: %w", err)
				}
			}
		}
	}
	return &localBackend{
		st:         st,
		pageSvc:    page.NewService(st, page.NewLeaseManager(st, time.Now)),
		dbViewSvc:  dbview.NewService(st),
		searchSvc:  search.NewService(st),
		commentSvc: comment.NewService(st),
		user:       u,
		dbPath:     dbPath,
	}, nil
}

func (b *localBackend) Close() error   { return b.st.Close() }
func (b *localBackend) Mode() string   { return "local" }
func (b *localBackend) Target() string { return b.dbPath }
func (b *localBackend) Actor() string  { return b.user.Email }

func (b *localBackend) resolveWorkspace(ctx context.Context, wsRef string) (store.Workspace, error) {
	workspaces, err := b.st.ListUserWorkspaces(ctx, b.user.ID)
	if err != nil {
		return store.Workspace{}, err
	}
	if len(workspaces) == 0 {
		ws, err := b.st.CreateWorkspace(ctx, "personal", "Personal", b.user.ID)
		if err != nil {
			return store.Workspace{}, err
		}
		return ws, nil
	}
	wsRef = strings.TrimSpace(wsRef)
	if wsRef == "" {
		return workspaces[0], nil
	}
	for _, ws := range workspaces {
		if ws.ID == wsRef || strings.EqualFold(ws.Slug, wsRef) || strings.EqualFold(ws.Name, wsRef) {
			return ws, nil
		}
	}
	return store.Workspace{}, fmt.Errorf("workspace %q not found", wsRef)
}

func (b *localBackend) resolvePage(ctx context.Context, wsID, pageRef string) (store.Page, error) {
	pageRef = strings.TrimSpace(pageRef)
	if pageRef == "" {
		return store.Page{}, errors.New("page id or slug is required")
	}
	if ids.IsValid(pageRef) {
		pg, err := b.st.GetPageByID(ctx, wsID, pageRef)
		if err == nil && pg.DeletedAt == nil {
			return pg, nil
		}
	}
	res, err := b.st.GetPageBySlugOrAlias(ctx, wsID, pageRef, time.Now().UTC())
	if err == nil && res.Page.DeletedAt == nil {
		return res.Page, nil
	}
	pages, lerr := b.st.ListSidebarPages(ctx, wsID, b.user.ID)
	if lerr == nil {
		for _, p := range pages {
			if p.DeletedAt == nil && strings.EqualFold(p.Title, pageRef) {
				return p, nil
			}
		}
	}
	return store.Page{}, fmt.Errorf("page %q not found", pageRef)
}

func (b *localBackend) resolveCollection(ctx context.Context, wsID, collRef string) (store.Collection, error) {
	collRef = strings.TrimSpace(collRef)
	if collRef == "" {
		return store.Collection{}, errors.New("collection id or slug is required")
	}
	if ids.IsValid(collRef) {
		if c, err := b.dbViewSvc.GetCollection(ctx, wsID, collRef); err == nil {
			return c, nil
		}
		if c, err := b.dbViewSvc.GetCollectionByPageID(ctx, wsID, collRef); err == nil {
			return c, nil
		}
	}
	if c, _, err := b.dbViewSvc.GetCollectionBySlug(ctx, wsID, collRef); err == nil {
		return c, nil
	}
	colls, err := b.st.ListCollections(ctx, wsID)
	if err != nil {
		return store.Collection{}, err
	}
	for _, c := range colls {
		if strings.EqualFold(c.Name, collRef) {
			return c, nil
		}
	}
	return store.Collection{}, fmt.Errorf("database collection %q not found", collRef)
}

func (b *localBackend) ListWorkspaces(ctx context.Context) ([]cliWorkspace, error) {
	list, err := b.st.ListUserWorkspaces(ctx, b.user.ID)
	if err != nil {
		return nil, err
	}
	out := make([]cliWorkspace, 0, len(list))
	for _, ws := range list {
		out = append(out, cliWorkspace{ID: ws.ID, Slug: ws.Slug, Name: ws.Name, Plan: ws.Plan})
	}
	return out, nil
}

func (b *localBackend) ListPages(ctx context.Context, wsRef, kind string) (cliPageList, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return cliPageList{}, err
	}
	pages, err := b.st.ListSidebarPages(ctx, ws.ID, b.user.ID)
	if err != nil {
		return cliPageList{}, err
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	outPages := make([]cliPageSummary, 0, len(pages))
	for _, pg := range pages {
		if pg.DeletedAt != nil {
			continue
		}
		if kind != "" && pg.Kind != kind {
			continue
		}
		outPages = append(outPages, pageSummaryFromStore(pg))
	}
	return cliPageList{
		Workspace: cliWorkspace{ID: ws.ID, Slug: ws.Slug, Name: ws.Name, Plan: ws.Plan},
		Pages:     outPages,
	}, nil
}

func (b *localBackend) GetPage(ctx context.Context, wsRef, pageRef string) (cliPageDetail, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return cliPageDetail{}, err
	}
	pg, err := b.resolvePage(ctx, ws.ID, pageRef)
	if err != nil {
		return cliPageDetail{}, err
	}
	snap, err := b.pageSvc.GetSnapshot(ctx, ws.ID, pg.ID, 0, nil)
	if err != nil {
		return cliPageDetail{}, err
	}
	return cliPageDetail{
		Page:        pageSummaryFromStore(snap.Page),
		Markdown:    blocksToMarkdown(snap.Blocks),
		Blocks:      snap.Blocks,
		PageVersion: snap.PageVersion,
	}, nil
}

func (b *localBackend) CreatePage(ctx context.Context, wsRef string, in cliCreatePageInput) (cliPageSummary, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return cliPageSummary{}, err
	}
	var parentID *string
	if pRef := strings.TrimSpace(in.ParentID); pRef != "" {
		pp, err := b.resolvePage(ctx, ws.ID, pRef)
		if err != nil {
			return cliPageSummary{}, fmt.Errorf("parent page: %w", err)
		}
		id := pp.ID
		parentID = &id
	}

	title := strings.TrimSpace(in.Title)
	var icon *string
	if strings.TrimSpace(in.Icon) != "" {
		ic := strings.TrimSpace(in.Icon)
		icon = &ic
	}
	tplTitle, tplIcon, tplOps := cliDocTemplate(in.Template)
	if title == "" && tplTitle != "" {
		title = tplTitle
	}
	if icon == nil && tplIcon != "" {
		ic := tplIcon
		icon = &ic
	}

	created, err := b.st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: parentID,
		Kind:         "doc",
		Title:        title,
		Icon:         icon,
		CreatedBy:    b.user.ID,
	})
	if err != nil {
		return cliPageSummary{}, err
	}

	ops := append([]page.Op{}, tplOps...)
	if strings.TrimSpace(in.BodyMD) != "" {
		ops = append(ops, markdownToOps(in.BodyMD, nil)...)
	}
	if len(ops) > 0 {
		resp, err := b.applyOpsChunked(ctx, ws.ID, created.ID, int64(created.Version), ops)
		if err != nil {
			return cliPageSummary{}, err
		}
		created.Version = int(resp)
	}
	return pageSummaryFromStore(created), nil
}

func (b *localBackend) applyOpsChunked(ctx context.Context, wsID, pageID string, baseVer int64, ops []page.Op) (int64, error) {
	ver := baseVer
	for i := 0; i < len(ops); i += page.MaxBatchOps {
		end := i + page.MaxBatchOps
		if end > len(ops) {
			end = len(ops)
		}
		resp, err := b.pageSvc.ApplyBatch(ctx, page.BatchRequest{
			WorkspaceID: wsID,
			PageID:      pageID,
			ActorID:     b.user.ID,
			BaseVersion: ver,
			Ops:         ops[i:end],
		})
		if err != nil {
			return ver, err
		}
		ver = resp.PageVersion
	}
	return ver, nil
}

func (b *localBackend) AppendPage(ctx context.Context, wsRef, pageRef, bodyMD string) (cliAppendResult, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return cliAppendResult{}, err
	}
	pg, err := b.resolvePage(ctx, ws.ID, pageRef)
	if err != nil {
		return cliAppendResult{}, err
	}
	snap, err := b.pageSvc.GetSnapshot(ctx, ws.ID, pg.ID, 0, nil)
	if err != nil {
		return cliAppendResult{}, err
	}
	var afterID *string
	for i := len(snap.Blocks) - 1; i >= 0; i-- {
		if snap.Blocks[i].ParentBlockID == nil {
			id := snap.Blocks[i].ID
			afterID = &id
			break
		}
	}
	ops := markdownToOps(bodyMD, afterID)
	if len(ops) == 0 {
		return cliAppendResult{PageID: pg.ID, PageVersion: snap.PageVersion, BlocksAdded: 0}, nil
	}
	newVer, err := b.applyOpsChunked(ctx, ws.ID, pg.ID, snap.PageVersion, ops)
	if err != nil {
		return cliAppendResult{}, err
	}
	return cliAppendResult{PageID: pg.ID, PageVersion: newVer, BlocksAdded: len(ops)}, nil
}

func (b *localBackend) UpdatePage(ctx context.Context, wsRef, pageRef string, in cliUpdatePageInput) (cliPageSummary, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return cliPageSummary{}, err
	}
	pg, err := b.resolvePage(ctx, ws.ID, pageRef)
	if err != nil {
		return cliPageSummary{}, err
	}
	now := time.Now().UTC()
	if in.Title != nil {
		pg, err = b.st.RenamePage(ctx, ws.ID, pg.ID, *in.Title, b.user.ID, now)
		if err != nil {
			return cliPageSummary{}, err
		}
	}
	if in.Icon != nil {
		pg, err = b.st.UpdatePageIcon(ctx, ws.ID, pg.ID, in.Icon, b.user.ID, now)
		if err != nil {
			return cliPageSummary{}, err
		}
	}
	if in.ParentID != nil {
		var newParent *string
		if strings.TrimSpace(*in.ParentID) != "" {
			pp, err := b.resolvePage(ctx, ws.ID, *in.ParentID)
			if err != nil {
				return cliPageSummary{}, err
			}
			id := pp.ID
			newParent = &id
		}
		pg, err = b.st.MovePage(ctx, ws.ID, pg.ID, newParent, nil, b.user.ID, now)
		if err != nil {
			return cliPageSummary{}, err
		}
	}
	return pageSummaryFromStore(pg), nil
}

func (b *localBackend) DeletePage(ctx context.Context, wsRef, pageRef string) error {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return err
	}
	pg, err := b.resolvePage(ctx, ws.ID, pageRef)
	if err != nil {
		return err
	}
	return b.st.DeletePageSoft(ctx, ws.ID, pg.ID, b.user.ID, time.Now().UTC())
}

func (b *localBackend) Search(ctx context.Context, wsRef string, in cliSearchInput) (cliSearchResult, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return cliSearchResult{}, err
	}
	res, err := b.searchSvc.Search(ctx, search.Query{
		WorkspaceID: ws.ID,
		Q:           in.Query,
		TitleOnly:   strings.EqualFold(in.Scope, "title"),
		Kind:        in.Type,
		Limit:       in.Limit,
	}, func(string) bool { return true })
	if err != nil {
		return cliSearchResult{}, err
	}
	hits := make([]cliSearchHit, 0, len(res.Hits))
	for _, h := range res.Hits {
		hits = append(hits, cliSearchHit{
			PageID:    h.PageID,
			BlockID:   h.BlockID,
			Title:     h.Title,
			Kind:      h.Kind,
			Path:      ws.Name,
			Snippet:   stripMarkTags(h.Snippet),
			MatchKind: h.MatchKind,
		})
	}
	return cliSearchResult{
		Query:   in.Query,
		Results: hits,
		HasMore: res.HasMore,
		TookMS:  res.TookMS,
	}, nil
}

func (b *localBackend) ListDatabases(ctx context.Context, wsRef string) ([]cliCollection, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return nil, err
	}
	colls, err := b.st.ListCollections(ctx, ws.ID)
	if err != nil {
		return nil, err
	}
	out := make([]cliCollection, 0, len(colls))
	for _, c := range colls {
		hostPg, err := b.st.GetPageByID(ctx, ws.ID, c.PageID)
		if err != nil || hostPg.DeletedAt != nil {
			continue
		}
		defView := ""
		if views, verr := b.dbViewSvc.ListViews(ctx, ws.ID, c.ID); verr == nil && len(views) > 0 {
			defView = views[0].ID
		}
		name := strings.TrimSpace(hostPg.Title)
		if name == "" {
			name = c.Name
		}
		out = append(out, cliCollection{
			ID:            c.ID,
			PageID:        c.PageID,
			Name:          name,
			Slug:          hostPg.Slug,
			DefaultViewID: defView,
		})
	}
	return out, nil
}

func (b *localBackend) ListDatabaseRows(ctx context.Context, wsRef, collRef, filter, sortBy, sortDir string, limit int) (cliRowsResult, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return cliRowsResult{}, err
	}
	coll, err := b.resolveCollection(ctx, ws.ID, collRef)
	if err != nil {
		return cliRowsResult{}, err
	}
	if limit <= 0 {
		limit = 100
	}
	qf, textFilter := splitRowFilter(filter)
	proj, err := b.dbViewSvc.ProjectView(ctx, dbview.ProjectViewInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		QuickFilter:  qf,
		SortBy:       sortBy,
		SortDir:      sortDir,
		Limit:        limit,
	})
	if err != nil {
		return cliRowsResult{}, err
	}
	props := formatCLIProperties(proj.Properties)
	propNameByID := make(map[string]string, len(proj.Properties))
	for _, pr := range proj.Properties {
		propNameByID[pr.ID] = pr.Name
	}
	rowsOut := make([]cliRow, 0, len(proj.Rows))
	for _, r := range proj.Rows {
		vals := make(map[string]string, len(r.Cells))
		for pid, cell := range r.Cells {
			name := propNameByID[pid]
			if name == "" {
				name = pid
			}
			if cell.Display != "" {
				vals[name] = cell.Display
			}
		}
		cr := cliRow{
			PageID:   r.PageID,
			RowCode:  r.RowCode,
			Title:    r.Title,
			Status:   r.StatusLabel,
			Priority: r.Priority,
			Values:   vals,
		}
		if textFilter == "" || rowMatchesText(cr, textFilter) {
			rowsOut = append(rowsOut, cr)
		}
	}
	hostPg, _ := b.st.GetPageByID(ctx, ws.ID, coll.PageID)
	totalCount := proj.TotalCount
	if textFilter != "" {
		totalCount = len(rowsOut)
	}
	return cliRowsResult{
		Collection: cliCollection{ID: coll.ID, PageID: coll.PageID, Name: coll.Name, Slug: hostPg.Slug},
		Properties: props,
		TotalCount: totalCount,
		Rows:       rowsOut,
		HasMore:    proj.HasMore,
	}, nil
}

func (b *localBackend) AddDatabaseRow(ctx context.Context, wsRef, collRef, title string, props map[string]string) (cliRowCreated, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return cliRowCreated{}, err
	}
	coll, err := b.resolveCollection(ctx, ws.ID, collRef)
	if err != nil {
		return cliRowCreated{}, err
	}
	schemaProps, err := b.dbViewSvc.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		return cliRowCreated{}, err
	}
	vals, err := mapRowPropertyValues(schemaProps, props)
	if err != nil {
		return cliRowCreated{}, err
	}
	row, err := b.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
		WorkspaceID:   ws.ID,
		CollectionID:  coll.ID,
		Title:         title,
		ActorID:       b.user.ID,
		InitialValues: vals,
	})
	if err != nil {
		return cliRowCreated{}, err
	}
	return cliRowCreated{
		PageID:  row.Page.ID,
		RowCode: row.RowCode,
		Title:   row.Page.Title,
		Version: row.Page.Version,
	}, nil
}

func (b *localBackend) resolveCollectionRow(ctx context.Context, wsID string, coll store.Collection, rowRef string) (store.Page, string, error) {
	rowRef = strings.TrimSpace(rowRef)
	if rowRef == "" {
		return store.Page{}, "", errors.New("row page ID or code is required")
	}
	if ids.IsValid(rowRef) {
		pg, err := b.st.GetPageByID(ctx, wsID, rowRef)
		if err == nil && pg.DeletedAt == nil && pg.Kind == "row" && pg.CollectionID != nil && *pg.CollectionID == coll.ID {
			code := ""
			if pg.RowNumber != nil && coll.RowIDPrefix != "" {
				code = fmt.Sprintf("%s-%03d", coll.RowIDPrefix, *pg.RowNumber)
			}
			return pg, code, nil
		}
	}
	afterOK, afterID := "", ""
	for batchIdx := 0; batchIdx < 100; batchIdx++ {
		batch, more, nextCur, err := b.st.ListCollectionRows(ctx, wsID, coll.ID, afterOK, afterID, 200)
		if err != nil {
			return store.Page{}, "", err
		}
		for _, r := range batch {
			if strings.EqualFold(r.RowCode, rowRef) || strings.EqualFold(r.Page.Slug, rowRef) || strings.EqualFold(r.Page.Title, rowRef) {
				return r.Page, r.RowCode, nil
			}
		}
		if !more || nextCur == "" {
			break
		}
		ok, pid, derr := ids.DecodeCursor(nextCur)
		if derr != nil {
			break
		}
		afterOK, afterID = ok, pid
	}
	return store.Page{}, "", fmt.Errorf("database row %q not found", rowRef)
}

func formatUpdatedCellValues(schemaProps []store.Property, cells map[string]store.RowCellValue) map[string]string {
	if len(cells) == 0 {
		return nil
	}
	propNameByID := make(map[string]string, len(schemaProps))
	for _, pr := range schemaProps {
		propNameByID[pr.ID] = pr.Name
	}
	out := make(map[string]string, len(cells))
	for pid, cell := range cells {
		name := propNameByID[pid]
		if name == "" {
			name = pid
		}
		var s string
		if json.Unmarshal([]byte(cell.Value), &s) == nil {
			out[name] = s
		} else {
			out[name] = cell.Value
		}
	}
	return out
}

func (b *localBackend) UpdateDatabaseRow(ctx context.Context, wsRef, collRef, rowRef string, title *string, props map[string]string) (cliRowUpdated, error) {
	if title == nil && len(props) == 0 {
		return cliRowUpdated{}, errors.New("provide --title or at least one --prop")
	}
	if title != nil && strings.TrimSpace(*title) == "" {
		return cliRowUpdated{}, errors.New("row title cannot be empty")
	}
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return cliRowUpdated{}, err
	}
	coll, err := b.resolveCollection(ctx, ws.ID, collRef)
	if err != nil {
		return cliRowUpdated{}, err
	}
	rowPg, rowCode, err := b.resolveCollectionRow(ctx, ws.ID, coll, rowRef)
	if err != nil {
		return cliRowUpdated{}, err
	}

	var outVals map[string]string
	if len(props) > 0 {
		schemaProps, lerr := b.dbViewSvc.ListProperties(ctx, ws.ID, coll.ID)
		if lerr != nil {
			return cliRowUpdated{}, lerr
		}
		vals, merr := mapRowPropertyValues(schemaProps, props)
		if merr != nil {
			return cliRowUpdated{}, merr
		}
		keys := make([]string, 0, len(vals))
		for pid := range vals {
			keys = append(keys, pid)
		}
		sort.Strings(keys)
		patches := make([]dbview.CellPatch, 0, len(keys))
		for _, pid := range keys {
			patches = append(patches, dbview.CellPatch{
				PropertyID: pid,
				Value:      vals[pid],
			})
		}
		ver, cells, serr := b.dbViewSvc.SetRowValues(ctx, dbview.SetRowValuesInput{
			WorkspaceID: ws.ID,
			RowPageID:   rowPg.ID,
			ActorID:     b.user.ID,
			Patches:     patches,
		})
		if serr != nil {
			return cliRowUpdated{}, serr
		}
		outVals = formatUpdatedCellValues(schemaProps, cells)
		if refreshed, rerr := b.st.GetPageByID(ctx, ws.ID, rowPg.ID); rerr == nil {
			rowPg = refreshed
		} else {
			rowPg.Version = int(ver)
		}
	}

	if title != nil {
		rowPg, err = b.st.RenamePage(ctx, ws.ID, rowPg.ID, strings.TrimSpace(*title), b.user.ID, time.Now().UTC())
		if err != nil {
			return cliRowUpdated{}, err
		}
	}

	return cliRowUpdated{
		PageID:  rowPg.ID,
		RowCode: rowCode,
		Title:   rowPg.Title,
		Version: rowPg.Version,
		Values:  outVals,
	}, nil
}

func (b *localBackend) ExportCollectionCSV(ctx context.Context, wsRef, collRef, viewRef string) ([]byte, string, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return nil, "", err
	}
	coll, err := b.resolveCollection(ctx, ws.ID, collRef)
	if err != nil {
		return nil, "", err
	}
	return b.dbViewSvc.ExportCollectionCSV(ctx, ws.ID, coll.ID, strings.TrimSpace(viewRef), b.user.ID, "", nil)
}

func (b *localBackend) ImportCollectionCSV(ctx context.Context, wsRef, collRef, title string, csvData []byte) (cliCSVImportResult, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return cliCSVImportResult{}, err
	}
	collID := ""
	if strings.TrimSpace(collRef) != "" {
		coll, cerr := b.resolveCollection(ctx, ws.ID, collRef)
		if cerr != nil {
			return cliCSVImportResult{}, cerr
		}
		collID = coll.ID
	}
	res, err := b.dbViewSvc.ImportCollectionCSV(ctx, dbview.ImportCSVInput{
		WorkspaceID:  ws.ID,
		CollectionID: collID,
		Title:        strings.TrimSpace(title),
		ActorID:      b.user.ID,
		CSVData:      csvData,
	})
	if err != nil {
		return cliCSVImportResult{}, err
	}
	return cliCSVImportResult{
		Collection: cliCollection{
			ID:     res.Collection.ID,
			PageID: res.Collection.PageID,
			Name:   res.Collection.Name,
			Slug:   res.HostPage.Slug,
		},
		HostPage:     pageSummaryFromStore(res.HostPage),
		CreatedProps: res.CreatedProps,
		ImportedRows: res.ImportedRows,
		SkippedRows:  res.SkippedRows,
	}, nil
}

func (b *localBackend) ListComments(ctx context.Context, wsRef, pageRef string) (comment.ThreadListResult, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return comment.ThreadListResult{}, err
	}
	pg, err := b.resolvePage(ctx, ws.ID, pageRef)
	if err != nil {
		return comment.ThreadListResult{}, err
	}
	return b.commentSvc.ListThreads(ctx, ws.ID, pg.ID, "", comment.DefaultThreadLimit)
}

func (b *localBackend) AddComment(ctx context.Context, wsRef, pageRef, blockID, body string) (comment.ThreadView, error) {
	ws, err := b.resolveWorkspace(ctx, wsRef)
	if err != nil {
		return comment.ThreadView{}, err
	}
	pg, err := b.resolvePage(ctx, ws.ID, pageRef)
	if err != nil {
		return comment.ThreadView{}, err
	}
	var bid *string
	if strings.TrimSpace(blockID) != "" {
		v := strings.TrimSpace(blockID)
		bid = &v
	}
	return b.commentSvc.CreateThread(ctx, comment.CreateThreadInput{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		BlockID:     bid,
		RawText:     body,
		AuthorID:    b.user.ID,
	})
}

// =========================================================================
// REMOTE WEB HTTP/JSON BACKEND (talks to any hosted Metis server)
// =========================================================================

type remoteBackend struct {
	prof   cliProfile
	client *http.Client
}

func newRemoteBackend(prof cliProfile) *remoteBackend {
	prof.URL = strings.TrimRight(strings.TrimSpace(prof.URL), "/")
	return &remoteBackend{
		prof: prof,
		client: &http.Client{
			Timeout: 120 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (r *remoteBackend) Close() error   { return nil }
func (r *remoteBackend) Mode() string   { return "remote" }
func (r *remoteBackend) Target() string { return r.prof.URL }
func (r *remoteBackend) Actor() string  { return r.prof.Email }

func isLoopbackHost(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func validateRemoteURL(raw string) (string, *url.URL, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", nil, fmt.Errorf("invalid server URL %q (must start with https:// or loopback http://)", baseURL)
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return "", nil, fmt.Errorf("refusing insecure http:// URL %q for non-loopback host %q; use https://", baseURL, u.Hostname())
	}
	return baseURL, u, nil
}

func logoutRemote(ctx context.Context, prof cliProfile) error {
	baseURL, u, err := validateRemoteURL(prof.URL)
	if err != nil {
		return err
	}
	form := url.Values{}
	if prof.CSRFToken != "" {
		form.Set("csrf_token", prof.CSRFToken)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/logout", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", u.Scheme+"://"+u.Host)
	if prof.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+prof.AccessToken)
	}
	if prof.CSRFToken != "" {
		req.Header.Set("X-CSRF-Token", prof.CSRFToken)
	}
	var cookies []string
	if prof.SessionCookieName != "" && prof.SessionCookie != "" {
		cookies = append(cookies, prof.SessionCookieName+"="+prof.SessionCookie)
	}
	if prof.CSRFCookieName != "" && prof.CSRFToken != "" {
		cookies = append(cookies, prof.CSRFCookieName+"="+prof.CSRFToken)
	}
	if len(cookies) > 0 {
		req.Header.Set("Cookie", strings.Join(cookies, "; "))
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("server logout returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func loginRemoteWithToken(ctx context.Context, baseURL, token, workspace string) (cliProfile, error) {
	baseURL, _, err := validateRemoteURL(baseURL)
	if err != nil {
		return cliProfile{}, err
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return cliProfile{}, errors.New("bearer token is required")
	}
	prof := cliProfile{
		URL:         baseURL,
		Email:       "oauth-token",
		Workspace:   workspace,
		AccessToken: token,
	}
	be := newRemoteBackend(prof)
	if _, err := be.ListWorkspaces(ctx); err != nil {
		return cliProfile{}, fmt.Errorf("verify remote token on %s: %w", baseURL, err)
	}
	return prof, nil
}

func (r *remoteBackend) doRequest(ctx context.Context, method, path, accept string, payload any) ([]byte, http.Header, error) {
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.prof.URL+path, bodyReader)
	if err != nil {
		return nil, nil, err
	}
	u, _ := url.Parse(r.prof.URL)
	if accept == "" {
		accept = "application/json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Origin", u.Scheme+"://"+u.Host)
	if r.prof.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+r.prof.AccessToken)
	}
	cookies := []string{}
	if r.prof.SessionCookieName != "" && r.prof.SessionCookie != "" {
		cookies = append(cookies, r.prof.SessionCookieName+"="+r.prof.SessionCookie)
	}
	if r.prof.CSRFCookieName != "" && r.prof.CSRFToken != "" {
		cookies = append(cookies, r.prof.CSRFCookieName+"="+r.prof.CSRFToken)
	}
	if len(cookies) > 0 {
		req.Header.Set("Cookie", strings.Join(cookies, "; "))
	}
	if method != http.MethodGet && method != http.MethodHead {
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if r.prof.CSRFToken != "" {
			req.Header.Set("X-CSRF-Token", r.prof.CSRFToken)
		}
		req.Header.Set("Idempotency-Key", ids.New())
	}

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode >= 400 {
		var prob struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal(raw, &prob) == nil && (prob.Detail != "" || prob.Title != "") {
			return nil, resp.Header, fmt.Errorf("HTTP %d %s: %s", resp.StatusCode, prob.Title, prob.Detail)
		}
		return nil, resp.Header, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, resp.Header, nil
}

func (r *remoteBackend) doJSON(ctx context.Context, method, path string, payload any, out any) error {
	raw, _, err := r.doRequest(ctx, method, path, "application/json", payload)
	if err != nil {
		return err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode response from %s: %w", path, err)
		}
	}
	return nil
}

func (r *remoteBackend) effectiveWS(wsRef string) string {
	if strings.TrimSpace(wsRef) != "" {
		return strings.TrimSpace(wsRef)
	}
	return strings.TrimSpace(r.prof.Workspace)
}

func (r *remoteBackend) resolveWorkspaceID(ctx context.Context, wsRef string) (string, error) {
	wsRef = r.effectiveWS(wsRef)
	list, err := r.ListWorkspaces(ctx)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "", errors.New("no workspaces available for authenticated user")
	}
	if wsRef == "" {
		return list[0].ID, nil
	}
	for _, ws := range list {
		if ws.ID == wsRef || strings.EqualFold(ws.Slug, wsRef) || strings.EqualFold(ws.Name, wsRef) {
			return ws.ID, nil
		}
	}
	return "", fmt.Errorf("workspace %q not found", wsRef)
}

func (r *remoteBackend) resolvePageID(ctx context.Context, wsRef, pageRef string) (string, error) {
	pageRef = strings.TrimSpace(pageRef)
	if ids.IsValid(pageRef) {
		return pageRef, nil
	}
	list, err := r.ListPages(ctx, wsRef, "")
	if err != nil {
		return "", err
	}
	for _, p := range list.Pages {
		if strings.EqualFold(p.Slug, pageRef) || strings.EqualFold(p.Title, pageRef) {
			return p.ID, nil
		}
	}
	return "", fmt.Errorf("page %q not found", pageRef)
}

func (r *remoteBackend) resolveCollectionID(ctx context.Context, wsRef, collRef string) (string, error) {
	collRef = strings.TrimSpace(collRef)
	if ids.IsValid(collRef) {
		return collRef, nil
	}
	colls, err := r.ListDatabases(ctx, wsRef)
	if err != nil {
		return "", err
	}
	for _, c := range colls {
		if c.ID == collRef || c.PageID == collRef || strings.EqualFold(c.Slug, collRef) || strings.EqualFold(c.Name, collRef) {
			return c.ID, nil
		}
	}
	return "", fmt.Errorf("database collection %q not found", collRef)
}

func (r *remoteBackend) ListWorkspaces(ctx context.Context) ([]cliWorkspace, error) {
	var resp struct {
		Workspaces []cliWorkspace `json:"workspaces"`
	}
	if err := r.doJSON(ctx, http.MethodGet, "/api/v1/workspaces", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Workspaces, nil
}

func (r *remoteBackend) ListPages(ctx context.Context, wsRef, kind string) (cliPageList, error) {
	q := url.Values{}
	if ws := r.effectiveWS(wsRef); ws != "" {
		q.Set("workspace_id", ws)
	}
	if strings.TrimSpace(kind) != "" {
		q.Set("kind", strings.TrimSpace(kind))
	}
	path := "/api/v1/pages"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out cliPageList
	if err := r.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return cliPageList{}, err
	}
	return out, nil
}

func (r *remoteBackend) GetPage(ctx context.Context, wsRef, pageRef string) (cliPageDetail, error) {
	pageID, err := r.resolvePageID(ctx, wsRef, pageRef)
	if err != nil {
		return cliPageDetail{}, err
	}
	var snap page.Snapshot
	if err := r.doJSON(ctx, http.MethodGet, "/api/v1/pages/"+url.PathEscape(pageID)+"/snapshot", nil, &snap); err != nil {
		return cliPageDetail{}, err
	}
	return cliPageDetail{
		Page:        pageSummaryFromStore(snap.Page),
		Markdown:    blocksToMarkdown(snap.Blocks),
		Blocks:      snap.Blocks,
		PageVersion: snap.PageVersion,
	}, nil
}

func (r *remoteBackend) CreatePage(ctx context.Context, wsRef string, in cliCreatePageInput) (cliPageSummary, error) {
	wsID, err := r.resolveWorkspaceID(ctx, wsRef)
	if err != nil {
		return cliPageSummary{}, err
	}
	body := map[string]any{
		"workspace_id": wsID,
		"kind":         "doc",
	}
	if strings.TrimSpace(in.Title) != "" {
		body["title"] = strings.TrimSpace(in.Title)
	}
	if strings.TrimSpace(in.Template) != "" {
		body["template"] = strings.TrimSpace(in.Template)
	}
	if strings.TrimSpace(in.Icon) != "" {
		body["icon"] = strings.TrimSpace(in.Icon)
	}
	if strings.TrimSpace(in.ParentID) != "" {
		pid, err := r.resolvePageID(ctx, wsID, in.ParentID)
		if err != nil {
			return cliPageSummary{}, err
		}
		body["parent_page_id"] = pid
	}
	var resp struct {
		Page cliPageSummary `json:"page"`
	}
	if err := r.doJSON(ctx, http.MethodPost, "/api/v1/pages", body, &resp); err != nil {
		return cliPageSummary{}, err
	}
	if strings.TrimSpace(in.BodyMD) != "" {
		appRes, err := r.AppendPage(ctx, wsID, resp.Page.ID, in.BodyMD)
		if err != nil {
			return cliPageSummary{}, err
		}
		resp.Page.Version = int(appRes.PageVersion)
	}
	return resp.Page, nil
}

func (r *remoteBackend) AppendPage(ctx context.Context, wsRef, pageRef, bodyMD string) (cliAppendResult, error) {
	detail, err := r.GetPage(ctx, wsRef, pageRef)
	if err != nil {
		return cliAppendResult{}, err
	}
	var afterID *string
	for i := len(detail.Blocks) - 1; i >= 0; i-- {
		if detail.Blocks[i].ParentBlockID == nil {
			id := detail.Blocks[i].ID
			afterID = &id
			break
		}
	}
	ops := markdownToOps(bodyMD, afterID)
	if len(ops) == 0 {
		return cliAppendResult{PageID: detail.Page.ID, PageVersion: detail.PageVersion, BlocksAdded: 0}, nil
	}
	ver := detail.PageVersion
	for i := 0; i < len(ops); i += page.MaxBatchOps {
		end := i + page.MaxBatchOps
		if end > len(ops) {
			end = len(ops)
		}
		var out page.BatchResponse
		reqBody := map[string]any{
			"base_version": ver,
			"ops":          ops[i:end],
		}
		if err := r.doJSON(ctx, http.MethodPost, "/api/v1/pages/"+url.PathEscape(detail.Page.ID)+"/ops", reqBody, &out); err != nil {
			return cliAppendResult{}, err
		}
		ver = out.PageVersion
	}
	return cliAppendResult{PageID: detail.Page.ID, PageVersion: ver, BlocksAdded: len(ops)}, nil
}

func (r *remoteBackend) UpdatePage(ctx context.Context, wsRef, pageRef string, in cliUpdatePageInput) (cliPageSummary, error) {
	pageID, err := r.resolvePageID(ctx, wsRef, pageRef)
	if err != nil {
		return cliPageSummary{}, err
	}
	body := map[string]any{}
	if in.Title != nil {
		body["title"] = *in.Title
	}
	if in.Icon != nil {
		body["icon"] = *in.Icon
	}
	if in.ParentID != nil {
		if strings.TrimSpace(*in.ParentID) == "" {
			body["parent_page_id"] = nil
		} else {
			pid, err := r.resolvePageID(ctx, wsRef, *in.ParentID)
			if err != nil {
				return cliPageSummary{}, err
			}
			body["parent_page_id"] = pid
		}
	}
	var resp struct {
		Page cliPageSummary `json:"page"`
	}
	if err := r.doJSON(ctx, http.MethodPatch, "/api/v1/pages/"+url.PathEscape(pageID), body, &resp); err != nil {
		return cliPageSummary{}, err
	}
	return resp.Page, nil
}

func (r *remoteBackend) DeletePage(ctx context.Context, wsRef, pageRef string) error {
	pageID, err := r.resolvePageID(ctx, wsRef, pageRef)
	if err != nil {
		return err
	}
	return r.doJSON(ctx, http.MethodDelete, "/api/v1/pages/"+url.PathEscape(pageID), nil, nil)
}

func (r *remoteBackend) Search(ctx context.Context, wsRef string, in cliSearchInput) (cliSearchResult, error) {
	q := url.Values{}
	q.Set("q", in.Query)
	if ws := r.effectiveWS(wsRef); ws != "" {
		q.Set("workspace_id", ws)
	}
	if strings.EqualFold(in.Scope, "title") {
		q.Set("scope", "title")
	}
	if strings.TrimSpace(in.Type) != "" {
		q.Set("type", strings.TrimSpace(in.Type))
	}
	if in.Limit > 0 {
		q.Set("limit", strconv.Itoa(in.Limit))
	}
	var resp struct {
		Results []cliSearchHit `json:"results"`
		HasMore bool           `json:"has_more"`
		TookMS  int64          `json:"took_ms"`
	}
	if err := r.doJSON(ctx, http.MethodGet, "/api/v1/search?"+q.Encode(), nil, &resp); err != nil {
		return cliSearchResult{}, err
	}
	for i := range resp.Results {
		resp.Results[i].Snippet = stripMarkTags(resp.Results[i].Snippet)
	}
	return cliSearchResult{
		Query:   in.Query,
		Results: resp.Results,
		HasMore: resp.HasMore,
		TookMS:  resp.TookMS,
	}, nil
}

func (r *remoteBackend) ListDatabases(ctx context.Context, wsRef string) ([]cliCollection, error) {
	q := url.Values{}
	if ws := r.effectiveWS(wsRef); ws != "" {
		q.Set("workspace_id", ws)
	}
	path := "/api/v1/collections"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var resp struct {
		Collections []cliCollection `json:"collections"`
	}
	if err := r.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Collections, nil
}

func (r *remoteBackend) ListDatabaseRows(ctx context.Context, wsRef, collRef, filter, sortBy, sortDir string, limit int) (cliRowsResult, error) {
	collID, err := r.resolveCollectionID(ctx, wsRef, collRef)
	if err != nil {
		return cliRowsResult{}, err
	}
	qf, textFilter := splitRowFilter(filter)
	q := url.Values{}
	if qf != "" {
		q.Set("filter", qf)
	}
	if sortBy != "" {
		q.Set("sort", sortBy)
	}
	if sortDir != "" {
		q.Set("dir", sortDir)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/v1/collections/" + url.PathEscape(collID) + "/rows"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var raw struct {
		Collection store.Collection `json:"collection"`
		Properties []store.Property `json:"properties"`
		TotalCount int              `json:"total_count"`
		HasMore    bool             `json:"has_more"`
		Rows       []struct {
			PageID   string                          `json:"page_id"`
			RowCode  string                          `json:"row_code"`
			Title    string                          `json:"title"`
			Status   string                          `json:"status"`
			Priority string                          `json:"priority"`
			Values   map[string]dbview.ProjectedCell `json:"values"`
		} `json:"rows"`
	}
	if err := r.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return cliRowsResult{}, err
	}
	propNameByID := make(map[string]string, len(raw.Properties))
	for _, pr := range raw.Properties {
		propNameByID[pr.ID] = pr.Name
	}
	rowsOut := make([]cliRow, 0, len(raw.Rows))
	for _, row := range raw.Rows {
		vals := make(map[string]string, len(row.Values))
		for pid, cell := range row.Values {
			name := propNameByID[pid]
			if name == "" {
				name = pid
			}
			if cell.Display != "" {
				vals[name] = cell.Display
			}
		}
		cr := cliRow{
			PageID:   row.PageID,
			RowCode:  row.RowCode,
			Title:    row.Title,
			Status:   row.Status,
			Priority: row.Priority,
			Values:   vals,
		}
		if textFilter == "" || rowMatchesText(cr, textFilter) {
			rowsOut = append(rowsOut, cr)
		}
	}
	totalCount := raw.TotalCount
	if textFilter != "" {
		totalCount = len(rowsOut)
	}
	return cliRowsResult{
		Collection: cliCollection{ID: raw.Collection.ID, PageID: raw.Collection.PageID, Name: raw.Collection.Name},
		Properties: formatCLIProperties(raw.Properties),
		TotalCount: totalCount,
		Rows:       rowsOut,
		HasMore:    raw.HasMore,
	}, nil
}

func (r *remoteBackend) AddDatabaseRow(ctx context.Context, wsRef, collRef, title string, props map[string]string) (cliRowCreated, error) {
	collID, err := r.resolveCollectionID(ctx, wsRef, collRef)
	if err != nil {
		return cliRowCreated{}, err
	}
	var values map[string]json.RawMessage
	if len(props) > 0 {
		// Fetch schema properties so names and select/status option labels resolve cleanly.
		var raw struct {
			Properties []store.Property `json:"properties"`
		}
		if err := r.doJSON(ctx, http.MethodGet, "/api/v1/collections/"+url.PathEscape(collID)+"/rows?limit=1", nil, &raw); err != nil {
			return cliRowCreated{}, err
		}
		values, err = mapRowPropertyValues(raw.Properties, props)
		if err != nil {
			return cliRowCreated{}, err
		}
	}
	var resp struct {
		Row cliRowCreated `json:"row"`
	}
	if err := r.doJSON(ctx, http.MethodPost, "/api/v1/collections/"+url.PathEscape(collID)+"/rows", map[string]any{
		"title":  title,
		"values": values,
	}, &resp); err != nil {
		return cliRowCreated{}, err
	}
	return resp.Row, nil
}

func (r *remoteBackend) UpdateDatabaseRow(ctx context.Context, wsRef, collRef, rowRef string, title *string, props map[string]string) (cliRowUpdated, error) {
	if title == nil && len(props) == 0 {
		return cliRowUpdated{}, errors.New("provide --title or at least one --prop")
	}
	if title != nil && strings.TrimSpace(*title) == "" {
		return cliRowUpdated{}, errors.New("row title cannot be empty")
	}
	collID, err := r.resolveCollectionID(ctx, wsRef, collRef)
	if err != nil {
		return cliRowUpdated{}, err
	}
	rowRef = strings.TrimSpace(rowRef)
	if rowRef == "" {
		return cliRowUpdated{}, errors.New("row page ID or code is required")
	}

	var schemaProps []store.Property
	rowPageID := ""
	rowCode := ""
	rowTitle := ""
	if ids.IsValid(rowRef) {
		rowPageID = rowRef
	}

	if len(props) > 0 || rowPageID == "" {
		cursor := ""
		for batchIdx := 0; batchIdx < 100; batchIdx++ {
			q := url.Values{}
			q.Set("limit", "200")
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			var raw struct {
				Properties []store.Property `json:"properties"`
				HasMore    bool             `json:"has_more"`
				NextCursor string           `json:"next_cursor"`
				Rows       []struct {
					PageID  string `json:"page_id"`
					RowCode string `json:"row_code"`
					Title   string `json:"title"`
				} `json:"rows"`
			}
			if err := r.doJSON(ctx, http.MethodGet, "/api/v1/collections/"+url.PathEscape(collID)+"/rows?"+q.Encode(), nil, &raw); err != nil {
				return cliRowUpdated{}, err
			}
			if len(schemaProps) == 0 {
				schemaProps = raw.Properties
			}
			for _, row := range raw.Rows {
				if row.PageID == rowRef || strings.EqualFold(row.RowCode, rowRef) || strings.EqualFold(row.Title, rowRef) {
					rowPageID = row.PageID
					rowCode = row.RowCode
					rowTitle = row.Title
					break
				}
			}
			if rowPageID != "" && (batchIdx > 0 || rowTitle != "" || len(props) == 0) {
				break
			}
			if rowPageID != "" && rowTitle == "" {
				// Valid UUID passed directly; schemaProps already populated on first batch.
				break
			}
			if !raw.HasMore || raw.NextCursor == "" {
				break
			}
			cursor = raw.NextCursor
		}
	}
	if rowPageID == "" {
		return cliRowUpdated{}, fmt.Errorf("database row %q not found", rowRef)
	}

	var outVals map[string]string
	var version int
	if len(props) > 0 {
		vals, merr := mapRowPropertyValues(schemaProps, props)
		if merr != nil {
			return cliRowUpdated{}, merr
		}
		keys := make([]string, 0, len(vals))
		for pid := range vals {
			keys = append(keys, pid)
		}
		sort.Strings(keys)
		patches := make([]map[string]any, 0, len(keys))
		for _, pid := range keys {
			patches = append(patches, map[string]any{
				"property_id": pid,
				"value":       vals[pid],
			})
		}
		var patchResp struct {
			Row struct {
				PageID  string                        `json:"page_id"`
				Version int                           `json:"version"`
				Values  map[string]store.RowCellValue `json:"values"`
			} `json:"row"`
		}
		if err := r.doJSON(ctx, http.MethodPatch, "/api/v1/rows/"+url.PathEscape(rowPageID)+"/values", map[string]any{"values": patches}, &patchResp); err != nil {
			return cliRowUpdated{}, err
		}
		version = patchResp.Row.Version
		outVals = formatUpdatedCellValues(schemaProps, patchResp.Row.Values)
	}

	if title != nil {
		trimmed := strings.TrimSpace(*title)
		var pgResp struct {
			Page cliPageSummary `json:"page"`
		}
		if err := r.doJSON(ctx, http.MethodPatch, "/api/v1/pages/"+url.PathEscape(rowPageID), map[string]any{"title": trimmed}, &pgResp); err != nil {
			return cliRowUpdated{}, err
		}
		rowTitle = pgResp.Page.Title
		version = pgResp.Page.Version
	}

	return cliRowUpdated{
		PageID:  rowPageID,
		RowCode: rowCode,
		Title:   rowTitle,
		Version: version,
		Values:  outVals,
	}, nil
}

func (r *remoteBackend) ExportCollectionCSV(ctx context.Context, wsRef, collRef, viewRef string) ([]byte, string, error) {
	collID, err := r.resolveCollectionID(ctx, wsRef, collRef)
	if err != nil {
		return nil, "", err
	}
	path := "/api/v1/collections/" + url.PathEscape(collID) + "/export.csv"
	if strings.TrimSpace(viewRef) != "" {
		path += "?view=" + url.QueryEscape(strings.TrimSpace(viewRef))
	}
	raw, hdr, err := r.doRequest(ctx, http.MethodGet, path, "text/csv, application/json", nil)
	if err != nil {
		return nil, "", err
	}
	filename := "collection.csv"
	if cd := hdr.Get("Content-Disposition"); cd != "" {
		if _, params, perr := mime.ParseMediaType(cd); perr == nil && strings.TrimSpace(params["filename"]) != "" {
			filename = strings.TrimSpace(params["filename"])
		}
	}
	return raw, filename, nil
}

func (r *remoteBackend) ImportCollectionCSV(ctx context.Context, wsRef, collRef, title string, csvData []byte) (cliCSVImportResult, error) {
	wsID, err := r.resolveWorkspaceID(ctx, wsRef)
	if err != nil {
		return cliCSVImportResult{}, err
	}
	payload := map[string]any{
		"workspace_id": wsID,
		"csv":          string(csvData),
	}
	if strings.TrimSpace(collRef) != "" {
		collID, cerr := r.resolveCollectionID(ctx, wsID, collRef)
		if cerr != nil {
			return cliCSVImportResult{}, cerr
		}
		payload["collection_id"] = collID
	}
	if strings.TrimSpace(title) != "" {
		payload["title"] = strings.TrimSpace(title)
	}
	var res cliCSVImportResult
	if err := r.doJSON(ctx, http.MethodPost, "/api/v1/collections/import-csv", payload, &res); err != nil {
		return cliCSVImportResult{}, err
	}
	if res.Collection.Slug == "" {
		res.Collection.Slug = res.HostPage.Slug
	}
	return res, nil
}

func (r *remoteBackend) ListComments(ctx context.Context, wsRef, pageRef string) (comment.ThreadListResult, error) {
	pageID, err := r.resolvePageID(ctx, wsRef, pageRef)
	if err != nil {
		return comment.ThreadListResult{}, err
	}
	var res comment.ThreadListResult
	if err := r.doJSON(ctx, http.MethodGet, "/api/v1/pages/"+url.PathEscape(pageID)+"/threads", nil, &res); err != nil {
		return comment.ThreadListResult{}, err
	}
	return res, nil
}

func (r *remoteBackend) AddComment(ctx context.Context, wsRef, pageRef, blockID, body string) (comment.ThreadView, error) {
	pageID, err := r.resolvePageID(ctx, wsRef, pageRef)
	if err != nil {
		return comment.ThreadView{}, err
	}
	reqBody := map[string]any{"text": body}
	if strings.TrimSpace(blockID) != "" {
		reqBody["block_id"] = strings.TrimSpace(blockID)
	}
	var resp struct {
		Thread comment.ThreadView `json:"thread"`
	}
	if err := r.doJSON(ctx, http.MethodPost, "/api/v1/pages/"+url.PathEscape(pageID)+"/threads", reqBody, &resp); err != nil {
		return comment.ThreadView{}, err
	}
	return resp.Thread, nil
}

// =========================================================================
// SHARED HELPERS: Markdown <-> Blocks, Templates, Property Value Mapping
// =========================================================================

func pageSummaryFromStore(pg store.Page) cliPageSummary {
	icon := ""
	if pg.Icon != nil {
		icon = *pg.Icon
	}
	return cliPageSummary{
		ID:           pg.ID,
		Title:        pg.Title,
		Slug:         pg.Slug,
		Kind:         pg.Kind,
		Icon:         icon,
		ParentPageID: pg.ParentPageID,
		Depth:        pg.Depth,
		Version:      pg.Version,
		UpdatedAt:    pg.UpdatedAt,
	}
}

func stripMarkTags(s string) string {
	s = strings.ReplaceAll(s, "<mark>", "")
	return strings.ReplaceAll(s, "</mark>", "")
}

func splitRowFilter(filter string) (quickFilter, textFilter string) {
	f := strings.TrimSpace(filter)
	switch strings.ToLower(f) {
	case "":
		return "", ""
	case dbview.FilterAll, dbview.FilterActive, dbview.FilterDone:
		return strings.ToLower(f), ""
	default:
		return "", strings.ToLower(f)
	}
}

func rowMatchesText(r cliRow, needle string) bool {
	if strings.Contains(strings.ToLower(r.Title), needle) ||
		strings.Contains(strings.ToLower(r.RowCode), needle) ||
		strings.Contains(strings.ToLower(r.Status), needle) ||
		strings.Contains(strings.ToLower(r.Priority), needle) {
		return true
	}
	for _, v := range r.Values {
		if strings.Contains(strings.ToLower(v), needle) {
			return true
		}
	}
	return false
}

func formatCLIProperties(props []store.Property) []cliProperty {
	out := make([]cliProperty, 0, len(props))
	for _, pr := range props {
		cp := cliProperty{ID: pr.ID, Name: pr.Name, Type: pr.Type}
		if cfg, err := dbview.ParsePropertyConfig(pr.Config); err == nil && len(cfg.Options) > 0 {
			for _, o := range cfg.Options {
				cp.Options = append(cp.Options, o.Label)
			}
		}
		out = append(out, cp)
	}
	return out
}

func mapRowPropertyValues(schemaProps []store.Property, kv map[string]string) (map[string]json.RawMessage, error) {
	if len(kv) == 0 {
		return nil, nil
	}
	out := make(map[string]json.RawMessage, len(kv))
	for k, v := range kv {
		var matched *store.Property
		for i := range schemaProps {
			if schemaProps[i].ID == k || strings.EqualFold(schemaProps[i].Name, k) {
				matched = &schemaProps[i]
				break
			}
		}
		if matched == nil {
			return nil, fmt.Errorf("unknown database property %q", k)
		}
		val, err := coercePropertyValue(*matched, v)
		if err != nil {
			return nil, fmt.Errorf("property %q: %w", matched.Name, err)
		}
		out[matched.ID] = val
	}
	return out, nil
}

func coercePropertyValue(prop store.Property, raw string) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(raw)
	switch prop.Type {
	case dbview.PropNumber:
		if trimmed == "" {
			return json.RawMessage("null"), nil
		}
		f, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return nil, fmt.Errorf("expected number, got %q", raw)
		}
		return json.Marshal(f)
	case dbview.PropCheckbox:
		switch strings.ToLower(trimmed) {
		case "true", "1", "yes", "y", "on":
			return json.RawMessage("true"), nil
		case "false", "0", "no", "n", "off", "":
			return json.RawMessage("false"), nil
		default:
			return nil, fmt.Errorf("expected boolean, got %q", raw)
		}
	case dbview.PropStatus, dbview.PropSelect:
		if trimmed == "" {
			return json.RawMessage("null"), nil
		}
		resolved := trimmed
		if cfg, err := dbview.ParsePropertyConfig(prop.Config); err == nil {
			for _, opt := range cfg.Options {
				if strings.EqualFold(opt.ID, trimmed) || strings.EqualFold(opt.Label, trimmed) {
					resolved = opt.ID
					break
				}
			}
		}
		return json.Marshal(resolved)
	default:
		return json.Marshal(raw)
	}
}

func cliDocTemplate(name string) (string, string, []page.Op) {
	mk := func(typ string, props map[string]any) page.Op {
		raw, _ := json.Marshal(props)
		return page.Op{OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Type: typ, Props: raw}
	}
	txt := func(v string) []map[string]any {
		if v == "" {
			return []map[string]any{}
		}
		return []map[string]any{{"t": "text", "v": v}}
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "meeting":
		return "Meeting Notes", "📝", []page.Op{
			mk("callout", map[string]any{"icon": "note", "tone": "neutral", "text": txt("Date, attendees, and meeting goal.")}),
			mk("heading", map[string]any{"level": 2, "text": txt("Agenda")}),
			mk("paragraph", map[string]any{"text": txt("")}),
			mk("heading", map[string]any{"level": 2, "text": txt("Decisions & Notes")}),
			mk("paragraph", map[string]any{"text": txt("")}),
			mk("heading", map[string]any{"level": 2, "text": txt("Action Items")}),
			mk("todo", map[string]any{"checked": false, "text": txt("Follow up on next steps")}),
		}
	case "brief":
		return "Project Brief", "📐", []page.Op{
			mk("callout", map[string]any{"icon": "info", "tone": "info", "text": txt("One-sentence summary of what we are building and why.")}),
			mk("heading", map[string]any{"level": 2, "text": txt("Goals & Success Criteria")}),
			mk("paragraph", map[string]any{"text": txt("")}),
			mk("heading", map[string]any{"level": 2, "text": txt("Scope & Non-Goals")}),
			mk("paragraph", map[string]any{"text": txt("")}),
			mk("heading", map[string]any{"level": 2, "text": txt("Milestones")}),
			mk("todo", map[string]any{"checked": false, "text": txt("Define milestones and owners")}),
		}
	case "daily":
		return "Daily Note — " + time.Now().Format("2006-01-02"), "📅", []page.Op{
			mk("heading", map[string]any{"level": 2, "text": txt("Top Priorities")}),
			mk("todo", map[string]any{"checked": false, "text": txt("")}),
			mk("heading", map[string]any{"level": 2, "text": txt("Notes & Scratchpad")}),
			mk("paragraph", map[string]any{"text": txt("")}),
		}
	default:
		return "", "", nil
	}
}

func markdownToOps(md string, afterID *string) []page.Op {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var ops []page.Op
	prevID := afterID

	addOp := func(typ string, props map[string]any) {
		raw, _ := json.Marshal(props)
		bid := ids.New()
		op := page.Op{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: bid,
			AfterID:       prevID,
			Type:          typ,
			Props:         raw,
		}
		ops = append(ops, op)
		next := bid
		prevID = &next
	}
	spans := func(s string) []map[string]any {
		if s == "" {
			return []map[string]any{}
		}
		return []map[string]any{{"t": "text", "v": s}}
	}

	var paraBuf []string
	flushPara := func() {
		if len(paraBuf) == 0 {
			return
		}
		addOp(block.TypeParagraph, map[string]any{"text": spans(strings.Join(paraBuf, "\n"))})
		paraBuf = nil
	}

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		// Fenced code block
		if strings.HasPrefix(trimmed, "```") {
			flushPara()
			lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			if lang == "" {
				lang = "text"
			}
			var codeLines []string
			for i++; i < len(lines); i++ {
				if strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
					break
				}
				codeLines = append(codeLines, lines[i])
			}
			addOp(block.TypeCode, map[string]any{
				"language": lang,
				"code":     strings.Join(codeLines, "\n"),
			})
			continue
		}

		// Blank line separates paragraphs
		if trimmed == "" {
			flushPara()
			continue
		}

		// Horizontal rule / divider
		if trimmed == "---" || trimmed == "***" || trimmed == "___" {
			flushPara()
			addOp(block.TypeDivider, map[string]any{})
			continue
		}

		// Headings (# / ## / ###)
		if strings.HasPrefix(trimmed, "### ") {
			flushPara()
			addOp(block.TypeHeading, map[string]any{"level": 3, "text": spans(strings.TrimSpace(trimmed[4:]))})
			continue
		}
		if strings.HasPrefix(trimmed, "## ") {
			flushPara()
			addOp(block.TypeHeading, map[string]any{"level": 2, "text": spans(strings.TrimSpace(trimmed[3:]))})
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			flushPara()
			addOp(block.TypeHeading, map[string]any{"level": 1, "text": spans(strings.TrimSpace(trimmed[2:]))})
			continue
		}

		// Todos (- [ ] / - [x])
		if strings.HasPrefix(trimmed, "- [ ] ") || strings.HasPrefix(trimmed, "* [ ] ") {
			flushPara()
			addOp(block.TypeTodo, map[string]any{"checked": false, "text": spans(strings.TrimSpace(trimmed[6:]))})
			continue
		}
		if strings.HasPrefix(trimmed, "- [x] ") || strings.HasPrefix(trimmed, "- [X] ") ||
			strings.HasPrefix(trimmed, "* [x] ") || strings.HasPrefix(trimmed, "* [X] ") {
			flushPara()
			addOp(block.TypeTodo, map[string]any{"checked": true, "text": spans(strings.TrimSpace(trimmed[6:]))})
			continue
		}

		// Blockquote -> callout
		if strings.HasPrefix(trimmed, "> ") || trimmed == ">" {
			flushPara()
			var quoteLines []string
			for ; i < len(lines); i++ {
				t := strings.TrimSpace(lines[i])
				if strings.HasPrefix(t, "> ") {
					quoteLines = append(quoteLines, strings.TrimPrefix(t, "> "))
				} else if t == ">" {
					quoteLines = append(quoteLines, "")
				} else {
					i--
					break
				}
			}
			addOp(block.TypeCallout, map[string]any{
				"icon": "info",
				"tone": "info",
				"text": spans(strings.Join(quoteLines, "\n")),
			})
			continue
		}

		// Pipe table (| a | b |)
		if strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") && strings.Count(trimmed, "|") >= 2 {
			flushPara()
			var rawRows [][]string
			hasHeader := false
			for ; i < len(lines); i++ {
				t := strings.TrimSpace(lines[i])
				if !strings.HasPrefix(t, "|") || !strings.HasSuffix(t, "|") {
					i--
					break
				}
				inner := strings.TrimSuffix(strings.TrimPrefix(t, "|"), "|")
				cells := strings.Split(inner, "|")
				isSep := true
				for ci := range cells {
					cells[ci] = strings.TrimSpace(cells[ci])
					clean := strings.Trim(cells[ci], "-: ")
					if clean != "" || cells[ci] == "" {
						isSep = false
					}
				}
				if isSep && len(rawRows) == 1 {
					hasHeader = true
					continue
				}
				rawRows = append(rawRows, cells)
			}
			if len(rawRows) > 0 {
				cols := 0
				for _, r := range rawRows {
					if len(r) > cols {
						cols = len(r)
					}
				}
				tableRows := make([][][]map[string]any, len(rawRows))
				for ri, r := range rawRows {
					tableRows[ri] = make([][]map[string]any, cols)
					for ci := 0; ci < cols; ci++ {
						cellTxt := ""
						if ci < len(r) {
							cellTxt = r[ci]
						}
						tableRows[ri][ci] = spans(cellTxt)
					}
				}
				addOp(block.TypeTable, map[string]any{
					"header": hasHeader,
					"rows":   tableRows,
				})
			}
			continue
		}

		paraBuf = append(paraBuf, line)
	}
	flushPara()
	return ops
}

func blocksToMarkdown(blocks []store.Block) string {
	var parts []string
	for _, b := range blocks {
		parsed, err := block.ParseProps(b.Type, json.RawMessage(b.Props))
		if err != nil {
			if strings.TrimSpace(b.PlainText) != "" {
				parts = append(parts, b.PlainText)
			}
			continue
		}
		switch p := parsed.(type) {
		case block.HeadingProps:
			lvl := p.Level
			if lvl < 1 || lvl > 3 {
				lvl = 2
			}
			parts = append(parts, strings.Repeat("#", lvl)+" "+block.PlainText(p.Text))
		case block.ParagraphProps:
			parts = append(parts, block.PlainText(p.Text))
		case block.TodoProps:
			box := "[ ]"
			if p.Checked {
				box = "[x]"
			}
			parts = append(parts, "- "+box+" "+block.PlainText(p.Text))
		case block.CalloutProps:
			txt := block.PlainText(p.Text)
			var ql []string
			for _, l := range strings.Split(txt, "\n") {
				ql = append(ql, "> "+l)
			}
			parts = append(parts, strings.Join(ql, "\n"))
		case block.CodeProps:
			parts = append(parts, fmt.Sprintf("```%s\n%s\n```", p.Language, p.Code))
		case block.DividerProps:
			parts = append(parts, "---")
		case block.TableProps:
			var tLines []string
			for ri, row := range p.Rows {
				cells := make([]string, len(row))
				for ci, cell := range row {
					cells[ci] = strings.ReplaceAll(block.PlainText(cell), "|", "\\|")
				}
				tLines = append(tLines, "| "+strings.Join(cells, " | ")+" |")
				if ri == 0 && p.Header {
					seps := make([]string, len(row))
					for ci := range seps {
						seps[ci] = "---"
					}
					tLines = append(tLines, "| "+strings.Join(seps, " | ")+" |")
				}
			}
			if len(tLines) > 0 {
				parts = append(parts, strings.Join(tLines, "\n"))
			}
		case block.DatabaseProps:
			parts = append(parts, fmt.Sprintf("[Embedded Database: %s]", p.CollectionID))
		case block.ImageProps:
			alt := p.Alt
			if alt == "" {
				alt = p.Caption
			}
			parts = append(parts, fmt.Sprintf("![%s](file:%s)", alt, p.FileID))
		case block.FileProps:
			parts = append(parts, fmt.Sprintf("[%s](file:%s)", p.Name, p.FileID))
		default:
			if strings.TrimSpace(b.PlainText) != "" {
				parts = append(parts, b.PlainText)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}
