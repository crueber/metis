package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func (s *Server) resolveAccessibleCollection(ctx context.Context, userID, collectionID string) (store.Workspace, store.Membership, store.Collection, store.Page, error) {
	workspaces, err := s.deps.Store.ListUserWorkspaces(ctx, userID)
	if err != nil {
		return store.Workspace{}, store.Membership{}, store.Collection{}, store.Page{}, err
	}
	for _, ws := range workspaces {
		coll, err := s.dbViewSvc.GetCollection(ctx, ws.ID, collectionID)
		if errors.Is(err, dbview.ErrNotFound) || errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Collection{}, store.Page{}, err
		}
		mem, err := s.deps.Store.GetWorkspaceMembership(ctx, ws.ID, userID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Collection{}, store.Page{}, err
		}
		hostPage, err := s.deps.Store.GetPageByID(ctx, ws.ID, coll.PageID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Collection{}, store.Page{}, err
		}
		if hostPage.DeletedAt != nil {
			return store.Workspace{}, store.Membership{}, store.Collection{}, store.Page{}, dbview.ErrNotFound
		}
		return ws, mem, coll, hostPage, nil
	}
	return store.Workspace{}, store.Membership{}, store.Collection{}, store.Page{}, dbview.ErrNotFound
}

func (s *Server) resolveAccessibleView(ctx context.Context, userID, viewID string) (store.Workspace, store.Membership, store.View, store.Page, error) {
	workspaces, err := s.deps.Store.ListUserWorkspaces(ctx, userID)
	if err != nil {
		return store.Workspace{}, store.Membership{}, store.View{}, store.Page{}, err
	}
	for _, ws := range workspaces {
		v, err := s.deps.Store.GetViewByID(ctx, ws.ID, viewID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.View{}, store.Page{}, err
		}
		mem, err := s.deps.Store.GetWorkspaceMembership(ctx, ws.ID, userID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.View{}, store.Page{}, err
		}
		coll, err := s.dbViewSvc.GetCollection(ctx, ws.ID, v.CollectionID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.View{}, store.Page{}, err
		}
		hostPage, err := s.deps.Store.GetPageByID(ctx, ws.ID, coll.PageID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.View{}, store.Page{}, err
		}
		return ws, mem, v, hostPage, nil
	}
	return store.Workspace{}, store.Membership{}, store.View{}, store.Page{}, dbview.ErrNotFound
}

func (s *Server) resolveAccessibleProperty(ctx context.Context, userID, propertyID string) (store.Workspace, store.Membership, store.Property, store.Page, error) {
	workspaces, err := s.deps.Store.ListUserWorkspaces(ctx, userID)
	if err != nil {
		return store.Workspace{}, store.Membership{}, store.Property{}, store.Page{}, err
	}
	for _, ws := range workspaces {
		prop, err := s.deps.Store.GetPropertyByID(ctx, ws.ID, propertyID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Property{}, store.Page{}, err
		}
		coll, err := s.dbViewSvc.GetCollection(ctx, ws.ID, prop.CollectionID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Property{}, store.Page{}, err
		}
		hostPage, err := s.deps.Store.GetPageByID(ctx, ws.ID, coll.PageID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Property{}, store.Page{}, err
		}
		mem, err := s.deps.Store.GetWorkspaceMembership(ctx, ws.ID, userID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Property{}, store.Page{}, err
		}
		return ws, mem, prop, hostPage, nil
	}
	return store.Workspace{}, store.Membership{}, store.Property{}, store.Page{}, dbview.ErrNotFound
}

func (s *Server) writeDBViewError(w http.ResponseWriter, r *http.Request, err error, fallbackDetail string) {
	switch {
	case errors.Is(err, dbview.ErrNotFound) || errors.Is(err, store.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Resource not found.", false, nil)
	case errors.Is(err, dbview.ErrLossyTypeChange):
		writeProblem(w, r, http.StatusConflict, "lossy_type_change", "Lossy Property Conversion", err.Error(), false, []FieldError{{Field: "type", Code: "lossy_conversion"}})
	case errors.Is(err, dbview.ErrConflict) || errors.Is(err, store.ErrConflict):
		writeProblem(w, r, http.StatusConflict, "conflict", "Conflict", err.Error(), false, nil)
	case errors.Is(err, dbview.ErrInvalidPropertyType) || errors.Is(err, dbview.ErrInvalidPropertyConfig) || errors.Is(err, dbview.ErrInvalidCellValue) || errors.Is(err, dbview.ErrInvalidView):
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
	default:
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", fallbackDetail, true, nil)
	}
}

// handleCollectionSlugRedirect implements H10: GET /w/{ws}/d/{collectionSlug}?view=... -> 301 canonical page URL.
func (s *Server) handleCollectionSlugRedirect(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	slug := strings.TrimSpace(r.PathValue("collectionSlug"))
	if slug == "" {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false)
		return
	}
	_, hostPage, err := s.dbViewSvc.GetCollectionBySlug(r.Context(), wctx.ws.ID, slug)
	if errors.Is(err, dbview.ErrNotFound) || errors.Is(err, store.ErrNotFound) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve collection.", true)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, wctx.ws, wctx.mem, hostPage) {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Access denied.", false)
		return
	}

	target := fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, hostPage.ID)
	if rawQ := r.URL.RawQuery; rawQ != "" {
		target += "?" + rawQ
	}
	// #nosec G710 -- target is a same-origin /w/{slug}/p/{pageID} path; raw query is appended
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

func statusClassFor(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "in progress", "in_progress":
		return "st-progress"
	case "done":
		return "st-done"
	default:
		return "st-todo"
	}
}

func priorityClassFor(priority string) string {
	switch strings.ToUpper(strings.TrimSpace(priority)) {
	case "P0", "HIGH":
		return "prio-p0"
	default:
		return ""
	}
}

func convertViewPropertyOptions(cfg dbview.PropertyConfig) []view.PropertyOption {
	if len(cfg.Options) == 0 {
		return nil
	}
	opts := make([]view.PropertyOption, 0, len(cfg.Options))
	for _, o := range cfg.Options {
		opts = append(opts, view.PropertyOption{ID: o.ID, Label: o.Label, Color: o.Color})
	}
	return opts
}

func buildMemberMap(members []store.WorkspaceMember) map[string]store.WorkspaceMember {
	out := make(map[string]store.WorkspaceMember, len(members))
	for _, m := range members {
		out[strings.ToLower(m.UserID)] = m
	}
	return out
}

func mapProjectedRowToView(wsSlug string, pr dbview.ProjectedRow, propOrder []store.Property, memberByID map[string]store.WorkspaceMember) view.DatabaseRow {
	ownerName, ownerInitials, ownerColor := "", "", ""
	if pr.OwnerID != "" {
		if m, ok := memberByID[strings.ToLower(pr.OwnerID)]; ok {
			ownerName = m.DisplayName
			ownerInitials = initialsOf(m.DisplayName)
			ownerColor = view.AvatarClass(m.AvatarColor)
		} else {
			ownerName = pr.OwnerID
			ownerInitials = initialsOf(pr.OwnerID)
			ownerColor = "av-l"
		}
	}
	status := pr.StatusLabel
	if status == "" {
		status = "To Do"
	}

	cells := make([]view.DatabaseCell, 0, len(propOrder))
	for _, prop := range propOrder {
		c := pr.Cells[prop.ID]
		display := c.Display
		var avatarInitials, avatarColor string
		if prop.Type == dbview.PropPerson && c.RawValue != "" && c.RawValue != "null" {
			var uid string
			if json.Unmarshal([]byte(c.RawValue), &uid) == nil && uid != "" {
				if m, ok := memberByID[strings.ToLower(uid)]; ok {
					display = m.DisplayName
					avatarInitials = initialsOf(m.DisplayName)
					avatarColor = view.AvatarClass(m.AvatarColor)
				}
			}
		}
		vc := view.DatabaseCell{
			PropertyID:     prop.ID,
			PropertyName:   prop.Name,
			PropertyType:   prop.Type,
			RawValue:       c.RawValue,
			DisplayText:    display,
			AvatarInitials: avatarInitials,
			AvatarColor:    avatarColor,
			Checked:        c.RawValue == "true",
			Version:        c.Version,
		}
		if prop.Type == dbview.PropStatus {
			vc.StatusClass = statusClassFor(display)
		} else if prop.Type == dbview.PropSelect && strings.EqualFold(prop.Name, "priority") {
			vc.PriorityClass = priorityClassFor(display)
		}
		cells = append(cells, vc)
	}

	return view.DatabaseRow{
		PageID:        pr.PageID,
		RowCode:       pr.RowCode,
		Title:         fallbackTitle(pr.Title),
		Href:          fmt.Sprintf("/w/%s/p/%s", wsSlug, pr.PageID),
		Status:        status,
		StatusClass:   statusClassFor(status),
		Priority:      pr.Priority,
		PriorityClass: priorityClassFor(pr.Priority),
		OwnerID:       pr.OwnerID,
		OwnerName:     ownerName,
		OwnerInitials: ownerInitials,
		OwnerColor:    ownerColor,
		DueLabel:      pr.DueDate,
		Cells:         cells,
		Version:       int64(pr.PageVersion),
	}
}

func (s *Server) buildDatabaseViewData(ctx context.Context, ws store.Workspace, mem store.Membership, pageHrefPath, collectionID, viewParam, filterParam, sortParam, dirParam string, canEdit bool) (view.DatabaseViewData, error) {
	aclCtx := ctx
	if aclBatchFromContext(aclCtx) == nil && mem.UserID != "" {
		if bundle, berr := s.deps.Store.ResolveWorkspaceBundle(aclCtx, mem.UserID, ws.Slug); berr == nil {
			pageByID := make(map[string]store.Page, len(bundle.SidebarPages))
			for _, sp := range bundle.SidebarPages {
				pageByID[sp.ID] = sp
			}
			snap := bundle.ACLSnapshot
			aclCtx = withACLBatchContext(aclCtx, &snap, pageByID)
		}
	}
	in := dbview.ProjectViewInput{
		WorkspaceID:  ws.ID,
		CollectionID: collectionID,
		QuickFilter:  filterParam,
		SortBy:       sortParam,
		SortDir:      dirParam,
	}
	if mem.UserID != "" {
		in.CanViewRow = func(rp store.Page) bool {
			return s.canViewPageACL(aclCtx, nil, nil, ws, mem, rp)
		}
	}
	if viewParam != "" {
		if ids.IsValid(viewParam) {
			in.ViewID = viewParam
		} else {
			in.ViewSlug = viewParam
		}
	}

	proj, err := s.dbViewSvc.ProjectView(aclCtx, in)
	if err != nil {
		return view.DatabaseViewData{}, err
	}

	members, err := s.deps.Store.ListWorkspaceMembers(ctx, ws.ID)
	if err != nil {
		members = nil
	}
	memberByID := buildMemberMap(members)

	tabs := make([]view.DatabaseViewTab, 0, len(proj.Views))
	for _, v := range proj.Views {
		q := url.Values{}
		q.Set("view", v.Slug)
		tabs = append(tabs, view.DatabaseViewTab{
			ID:       v.ID,
			Name:     v.Name,
			Slug:     v.Slug,
			Kind:     v.Kind,
			IsActive: v.ID == proj.View.ID,
			Href:     pageHrefPath + "?" + q.Encode(),
		})
	}

	props := make([]view.DatabaseProperty, 0, len(proj.Properties))
	for _, prop := range proj.Properties {
		cfg, _ := dbview.ParsePropertyConfig(prop.Config)
		props = append(props, view.DatabaseProperty{
			ID:      prop.ID,
			Name:    prop.Name,
			Type:    prop.Type,
			Options: convertViewPropertyOptions(cfg),
		})
	}

	rows := make([]view.DatabaseRow, 0, len(proj.Rows))
	for _, pr := range proj.Rows {
		rows = append(rows, mapProjectedRowToView(ws.Slug, pr, proj.Properties, memberByID))
	}

	boardCols := make([]view.BoardColumn, 0, len(proj.BoardColumns))
	boardCounts := make(map[string]int, len(proj.BoardColumns))
	for _, col := range proj.BoardColumns {
		colRows := make([]view.DatabaseRow, 0, len(col.Rows))
		for _, pr := range col.Rows {
			colRows = append(colRows, mapProjectedRowToView(ws.Slug, pr, proj.Properties, memberByID))
		}
		boardCounts[col.Label] = col.Count
		boardCols = append(boardCols, view.BoardColumn{
			Key:         col.Label,
			Label:       col.Label,
			StatusClass: statusClassFor(col.Label),
			Count:       col.Count,
			Rows:        colRows,
		})
	}

	dbMembers := make([]view.DatabaseMember, 0, len(members))
	for _, m := range members {
		dbMembers = append(dbMembers, view.DatabaseMember{
			ID:       m.UserID,
			Name:     m.DisplayName,
			Initials: initialsOf(m.DisplayName),
			Color:    view.AvatarClass(m.AvatarColor),
		})
	}

	var visiblePropIDs []string
	if strings.TrimSpace(proj.View.VisiblePropertyIDs) != "" && proj.View.VisiblePropertyIDs != "[]" {
		_ = json.Unmarshal([]byte(proj.View.VisiblePropertyIDs), &visiblePropIDs)
	}
	var savedFilters []view.DatabaseFilterRule
	if strings.TrimSpace(proj.View.Filters) != "" && proj.View.Filters != "[]" {
		_ = json.Unmarshal([]byte(proj.View.Filters), &savedFilters)
	}
	var savedSorts []view.DatabaseSortRule
	if strings.TrimSpace(proj.View.Sorts) != "" && proj.View.Sorts != "[]" {
		_ = json.Unmarshal([]byte(proj.View.Sorts), &savedSorts)
	}

	return view.DatabaseViewData{
		CollectionID:       proj.Collection.ID,
		PageID:             proj.Collection.PageID,
		WorkspaceSlug:      ws.Slug,
		Title:              proj.Collection.Name,
		ActiveViewID:       proj.View.ID,
		ActiveKind:         proj.View.Kind,
		ActiveFilter:       proj.QuickFilter,
		ActiveSort:         proj.SortBy,
		ActiveSortDir:      proj.SortDir,
		GroupByPropertyID:  ptrString(proj.View.GroupByPropertyID),
		SavedFilters:       savedFilters,
		SavedSorts:         savedSorts,
		CanEdit:            canEdit,
		TotalCount:         proj.TotalCount,
		BoardCounts:        boardCounts,
		HasMore:            proj.HasMore,
		NextCursor:         proj.NextCursor,
		Tabs:               tabs,
		Properties:         props,
		VisiblePropertyIDs: visiblePropIDs,
		Rows:               rows,
		Members:            dbMembers,
		BoardColumns:       boardCols,
	}, nil
}

func (s *Server) attachEmbeddedDatabases(ctx context.Context, wctx workspaceContext, pageID string, nodes []view.BlockView, qView, qFilter, qSort, qDir string, canEdit bool) bool {
	attached := false
	hrefPath := fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, pageID)
	for i := range nodes {
		if nodes[i].Type == "database" && nodes[i].CollectionID != "" {
			coll, cerr := s.dbViewSvc.GetCollection(ctx, wctx.ws.ID, nodes[i].CollectionID)
			if cerr != nil {
				continue
			}
			hostPg, herr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, coll.PageID)
			if herr != nil || hostPg.DeletedAt != nil || !s.canViewPageACL(ctx, nil, nil, wctx.ws, wctx.mem, hostPg) {
				continue
			}
			dbCanEdit := canEdit && s.canEditPageACL(ctx, nil, nil, wctx.ws, wctx.mem, hostPg) && hostPg.ArchivedAt == nil
			vParam := qView
			if vParam == "" {
				vParam = nodes[i].ViewID
			}
			dbData, err := s.buildDatabaseViewData(ctx, wctx.ws, wctx.mem, hrefPath, nodes[i].CollectionID, vParam, qFilter, qSort, qDir, dbCanEdit)
			if err != nil && vParam != "" && vParam != nodes[i].ViewID {
				dbData, err = s.buildDatabaseViewData(ctx, wctx.ws, wctx.mem, hrefPath, nodes[i].CollectionID, nodes[i].ViewID, qFilter, qSort, qDir, dbCanEdit)
			}
			if err != nil && (vParam != "" || nodes[i].ViewID != "") {
				dbData, err = s.buildDatabaseViewData(ctx, wctx.ws, wctx.mem, hrefPath, nodes[i].CollectionID, "", qFilter, qSort, qDir, dbCanEdit)
			}
			if err == nil {
				nodes[i].Database = &dbData
				nodes[i].CanEdit = dbCanEdit
				attached = true
			}
		}
		if len(nodes[i].Children) > 0 {
			if s.attachEmbeddedDatabases(ctx, wctx, pageID, nodes[i].Children, qView, qFilter, qSort, qDir, canEdit) {
				attached = true
			}
		}
	}
	return attached
}

func unquoteCellString(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return ""
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		return s
	}
	return raw
}

func (s *Server) renderRowDetailPage(
	w http.ResponseWriter,
	r *http.Request,
	wctx workspaceContext,
	page store.Page,
	detail view.PageDetail,
	crumbs []view.Breadcrumb,
	sidebarPages []store.Page,
	favSummaries []store.PageSummary,
	blockTree []view.BlockView,
	bootBlocks []view.BootstrapBlock,
	blockVersions map[string]int64,
	viewLeases []view.ActiveLease,
	hasMoreBlocks bool,
	totalBlocks int,
	notice, errMsg string,
) {
	ctx := r.Context()
	projRow, coll, props, err := s.dbViewSvc.ProjectRow(ctx, wctx.ws.ID, page.ID)
	if err != nil {
		w.Header().Del("ETag")
		w.Header().Set("Cache-Control", "no-store")
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load row properties.", true)
		return
	}

	members, err := s.deps.Store.ListWorkspaceMembers(ctx, wctx.ws.ID)
	if err != nil {
		members = nil
	}
	memberByID := buildMemberMap(members)

	collName := coll.Name
	if collPage, perr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, coll.PageID); perr == nil && strings.TrimSpace(collPage.Title) != "" {
		collName = collPage.Title
	}
	collHref := fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, coll.PageID)

	fields := make([]view.RowPropertyField, 0, len(props))
	for _, prop := range props {
		cell := projRow.Cells[prop.ID]
		cfg, _ := dbview.ParsePropertyConfig(prop.Config)
		val := unquoteCellString(cell.RawValue)
		display := cell.Display
		if prop.Type == dbview.PropNumber && cell.RawValue != "" && cell.RawValue != "null" {
			val = cell.RawValue
		} else if prop.Type == dbview.PropTitle && val == "" {
			val = detail.Title
			display = detail.Title
		} else if prop.Type == dbview.PropPerson && val != "" {
			if m, ok := memberByID[strings.ToLower(val)]; ok {
				display = m.DisplayName
			}
		}
		fields = append(fields, view.RowPropertyField{
			PropertyID:  prop.ID,
			Name:        prop.Name,
			Type:        prop.Type,
			Value:       val,
			DisplayText: display,
			Checked:     cell.RawValue == "true",
			Version:     cell.Version,
			Options:     convertViewPropertyOptions(cfg),
			Required:    prop.Type == dbview.PropTitle,
		})
	}

	dbMembers := make([]view.DatabaseMember, 0, len(members))
	for _, m := range members {
		dbMembers = append(dbMembers, view.DatabaseMember{
			ID:       m.UserID,
			Name:     m.DisplayName,
			Initials: initialsOf(m.DisplayName),
			Color:    view.AvatarClass(m.AvatarColor),
		})
	}
	if collName != "" && len(crumbs) >= 1 {
		collCrumb := view.Breadcrumb{Label: collName, Href: collHref}
		crumbs = append(crumbs[:len(crumbs)-1], collCrumb, crumbs[len(crumbs)-1])
	}
	shareModal := s.buildShareModalData(ctx, r, wctx, page, detail.CanShare)

	pageByID := make(map[string]store.Page, len(sidebarPages))
	for _, sp := range sidebarPages {
		pageByID[sp.ID] = sp
	}
	drawer := s.buildPageDrawerData(ctx, wctx, page, "comments", pageByID)

	editableCanvas := detail.CanEdit && !detail.IsArchived
	shell := s.buildShellData(ctx, w, r, wctx, "row_detail", detail.Title, page.ID, crumbs, &detail, sidebarPages, favSummaries)
	shell.IncludeEditorScript = true
	shell.IncludeDBViewScript = true
	shell.IncludeCommentsScript = true
	shell.PageCommentCount = drawer.OpenCount
	shell.RecentPages = s.buildRecentPagesForShell(ctx, wctx, pageByID)
	shell.Bootstrap.CanEdit = editableCanvas
	shell.Bootstrap.BlockVersions = blockVersions
	shell.Bootstrap.Blocks = bootBlocks
	shell.Bootstrap.Leases = viewLeases
	shell.Bootstrap.HasMoreBlocks = hasMoreBlocks
	shell.Bootstrap.TotalBlocks = totalBlocks
	shell.Bootstrap.Plugins = s.plugins

	drawer.CSRFToken = shell.CSRFToken
	rowData := view.RowDetailData{
		Shell:          shell,
		Page:           detail,
		RowCode:        projRow.RowCode,
		CollectionID:   coll.ID,
		CollectionName: collName,
		CollectionHref: collHref,
		Properties:     fields,
		Members:        dbMembers,
		BlockTree:      blockTree,
		SlashPlugins:   s.plugins,
		Drawer:         &drawer,
		ShareModal:     &shareModal,
		CanEdit:        editableCanvas,
		Notice:         notice,
		Error:          errMsg,
	}
	var renderErr error
	if isPartialRequest(r) {
		renderErr = s.deps.View.RenderPartial(w, http.StatusOK, "row_detail", rowData)
	} else {
		renderErr = s.deps.View.Render(w, http.StatusOK, "row_detail", rowData)
	}
	if renderErr != nil {
		s.logger.Error("row detail render error", "request_id", RequestIDFromContext(ctx), "error", renderErr)
	}
}

// handleWorkspaceRowValuesPost handles non-JS progressive form submission from S10 row_detail.html.
func (s *Server) handleWorkspaceRowValuesPost(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	page, err := s.deps.Store.GetPageByID(r.Context(), wctx.ws.ID, pageID)
	if errors.Is(err, store.ErrNotFound) || page.DeletedAt != nil || page.Kind != "row" || page.CollectionID == nil {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Row not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load row.", true)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, wctx.ws, wctx.mem, page) {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this row.", false)
		return
	}

	props, err := s.dbViewSvc.ListProperties(r.Context(), wctx.ws.ID, *page.CollectionID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load row schema.", true)
		return
	}

	patches := make([]dbview.CellPatch, 0, len(props))
	for _, prop := range props {
		fieldKey := "prop_" + prop.ID
		rawVal, present := r.PostForm[fieldKey]
		var valStr string
		if present && len(rawVal) > 0 {
			valStr = strings.TrimSpace(rawVal[0])
		}
		var jsonVal json.RawMessage
		switch prop.Type {
		case dbview.PropCheckbox:
			checked := present && (valStr == "on" || valStr == "true" || valStr == "1")
			if checked {
				jsonVal = json.RawMessage("true")
			} else {
				jsonVal = json.RawMessage("false")
			}
		case dbview.PropNumber:
			if !present || valStr == "" {
				jsonVal = json.RawMessage("null")
			} else {
				num, perr := strconv.ParseFloat(valStr, 64)
				if perr != nil {
					s.writeErrorResponse(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", fmt.Sprintf("Invalid number for %s.", prop.Name), false)
					return
				}
				b, _ := json.Marshal(num)
				jsonVal = b
			}
		default:
			if !present {
				continue
			}
			b, _ := json.Marshal(valStr)
			jsonVal = b
		}
		patches = append(patches, dbview.CellPatch{
			PropertyID: prop.ID,
			Value:      jsonVal,
		})
	}

	if len(patches) > 0 {
		if _, _, err := s.dbViewSvc.SetRowValues(r.Context(), dbview.SetRowValuesInput{
			WorkspaceID: wctx.ws.ID,
			RowPageID:   page.ID,
			ActorID:     wctx.principal.UserID,
			Patches:     patches,
		}); err != nil {
			s.writeDBViewError(w, r, err, "Unable to update row values.")
			return
		}
		s.invalidatePageRender(page.ID)
		if coll, cerr := s.dbViewSvc.GetCollection(r.Context(), wctx.ws.ID, *page.CollectionID); cerr == nil && coll.PageID != "" {
			s.invalidatePageRender(coll.PageID)
		}
	}

	http.Redirect(w, r, fmt.Sprintf("/w/%s/p/%s?saved=1", wctx.ws.Slug, page.ID), http.StatusSeeOther)
}

// GET /api/v1/collections?workspace_id=...
func (s *Server) handleAPICollectionList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := strings.TrimSpace(r.URL.Query().Get("workspace_id"))
	ws, mem, err := s.resolveAPIWorkspace(r.Context(), p.UserID, wsID, p.WorkspaceID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve workspace.", true, nil)
		return
	}
	colls, err := s.deps.Store.ListCollections(r.Context(), ws.ID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list collections.", true, nil)
		return
	}
	type collItem struct {
		ID            string `json:"id"`
		PageID        string `json:"page_id"`
		Name          string `json:"name"`
		Slug          string `json:"slug"`
		DefaultViewID string `json:"default_view_id"`
		Href          string `json:"href"`
	}
	items := make([]collItem, 0, len(colls))
	for _, c := range colls {
		hostPg, perr := s.deps.Store.GetPageByID(r.Context(), ws.ID, c.PageID)
		if perr != nil || hostPg.DeletedAt != nil || !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPg) {
			continue
		}
		defView := ""
		if views, verr := s.dbViewSvc.ListViews(r.Context(), ws.ID, c.ID); verr == nil && len(views) > 0 {
			defView = views[0].ID
		}
		name := strings.TrimSpace(hostPg.Title)
		if name == "" {
			name = c.Name
		}
		items = append(items, collItem{
			ID:            c.ID,
			PageID:        c.PageID,
			Name:          fallbackTitle(name),
			Slug:          hostPg.Slug,
			DefaultViewID: defView,
			Href:          fmt.Sprintf("/w/%s/p/%s", ws.Slug, hostPg.ID),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"collections": items})
}

// POST /api/v1/collections
func (s *Server) handleAPICollectionCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		WorkspaceID  string  `json:"workspace_id"`
		ParentPageID *string `json:"parent_page_id"`
		Name         string  `json:"name"`
		Title        string  `json:"title"`
		RowIDPrefix  string  `json:"row_id_prefix"`
		Template     string  `json:"template"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
			return
		}
	}
	ws, mem, err := s.resolveAPIWorkspace(r.Context(), p.UserID, body.WorkspaceID, p.WorkspaceID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve workspace.", true, nil)
		return
	}
	if !s.canCreatePageInContainer(r.Context(), w, r, ws, mem, body.ParentPageID) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to create collections here.", false, nil)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = strings.TrimSpace(body.Title)
	}
	if len([]rune(name)) > 255 {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Collection name must be 255 characters or fewer.", false, []FieldError{{Field: "name", Code: "max_length"}})
		return
	}
	coll, page, err := s.dbViewSvc.CreateCollection(r.Context(), store.CreateCollectionInput{
		WorkspaceID:  ws.ID,
		ParentPageID: body.ParentPageID,
		Name:         name,
		RowIDPrefix:  body.RowIDPrefix,
		Template:     body.Template,
		CreatedBy:    p.UserID,
	})
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to create collection.")
		return
	}
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_create", "page", page.ID, "allow", ws.ID, map[string]any{"collection_id": coll.ID})
	s.publishTreeInv(r.Context(), ws.ID)
	s.writeCollectionCreatedResponse(r.Context(), w, ws, coll, page)
}

func (s *Server) writeCollectionCreatedResponse(ctx context.Context, w http.ResponseWriter, ws store.Workspace, coll store.Collection, page store.Page) {
	defaultViewID := ""
	if views, err := s.dbViewSvc.ListViews(ctx, ws.ID, coll.ID); err == nil && len(views) > 0 {
		defaultViewID = views[0].ID
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"collection": map[string]any{
			"id":              coll.ID,
			"page_id":         coll.PageID,
			"name":            coll.Name,
			"slug":            page.Slug,
			"default_view_id": defaultViewID,
			"row_id_prefix":   coll.RowIDPrefix,
		},
		"page": map[string]any{
			"id":      page.ID,
			"version": page.Version,
			"slug":    page.Slug,
			"title":   page.Title,
			"kind":    page.Kind,
			"href":    fmt.Sprintf("/w/%s/p/%s", ws.Slug, page.ID),
		},
	})
}

// GET /api/v1/collections/{collectionID}/fragment?view_id=...&page_id=...
func (s *Server) handleAPICollectionFragment(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	collectionID := strings.TrimSpace(r.PathValue("collectionID"))
	ws, mem, coll, hostPage, err := s.resolveAccessibleCollection(r.Context(), p.UserID, collectionID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load collection.")
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have access to this collection.", false, nil)
		return
	}
	s.renderCollectionFragment(w, r, ws, mem, coll, hostPage)
}

func (s *Server) renderCollectionFragment(w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, coll store.Collection, hostPage store.Page) {
	ctx := r.Context()
	q := r.URL.Query()
	vParam := strings.TrimSpace(q.Get("view_id"))
	if vParam == "" {
		vParam = strings.TrimSpace(q.Get("view"))
	}
	hrefPageID := hostPage.ID
	if targetPageID := strings.TrimSpace(q.Get("page_id")); targetPageID != "" {
		if targetPg, perr := s.deps.Store.GetPageByID(ctx, ws.ID, targetPageID); perr == nil && targetPg.DeletedAt == nil {
			hrefPageID = targetPg.ID
		}
	}
	hrefPath := fmt.Sprintf("/w/%s/p/%s", ws.Slug, hrefPageID)
	canEdit := s.canEditPageACL(ctx, w, r, ws, mem, hostPage) && hostPage.ArchivedAt == nil

	dbData, err := s.buildDatabaseViewData(ctx, ws, mem, hrefPath, coll.ID, vParam, strings.TrimSpace(q.Get("filter")), strings.TrimSpace(q.Get("sort")), strings.TrimSpace(q.Get("dir")), canEdit)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to render collection fragment.")
		return
	}
	bv := view.BlockView{
		ID:           strings.TrimSpace(q.Get("block_id")),
		Type:         "database",
		TemplateName: "blocks/database.html",
		AriaLabel:    "Embedded database",
		CollectionID: coll.ID,
		ViewID:       dbData.ActiveViewID,
		CanEdit:      canEdit,
		Database:     &dbData,
	}
	if err := s.deps.View.RenderFragment(w, http.StatusOK, "blocks/database.html", bv); err != nil {
		s.logger.Error("collection fragment render error", "request_id", RequestIDFromContext(ctx), "collection_id", coll.ID, "error", err)
	}
}

// A14: GET /api/v1/collections/{collectionID}/rows
func (s *Server) handleAPICollectionRowsList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	collectionID := strings.TrimSpace(r.PathValue("collectionID"))
	ws, mem, coll, hostPage, err := s.resolveAccessibleCollection(r.Context(), p.UserID, collectionID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load collection.")
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have access to this collection.", false, nil)
		return
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html") {
		s.renderCollectionFragment(w, r, ws, mem, coll, hostPage)
		return
	}

	q := r.URL.Query()
	limit := 200
	if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
		if n, perr := strconv.Atoi(rawLim); perr == nil && n > 0 {
			limit = n
		}
	}
	aclCtx := r.Context()
	if bundle, berr := s.deps.Store.ResolveWorkspaceBundle(aclCtx, p.UserID, ws.Slug); berr == nil {
		pageByID := make(map[string]store.Page, len(bundle.SidebarPages))
		for _, sp := range bundle.SidebarPages {
			pageByID[sp.ID] = sp
		}
		snap := bundle.ACLSnapshot
		aclCtx = withACLBatchContext(aclCtx, &snap, pageByID)
	}
	viewParam := strings.TrimSpace(q.Get("view"))
	in := dbview.ProjectViewInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		QuickFilter:  strings.TrimSpace(q.Get("filter")),
		SortBy:       strings.TrimSpace(q.Get("sort")),
		SortDir:      strings.TrimSpace(q.Get("dir")),
		Limit:        limit,
		Cursor:       strings.TrimSpace(q.Get("cursor")),
		CanViewRow: func(rp store.Page) bool {
			return s.canViewPageACL(aclCtx, nil, nil, ws, mem, rp)
		},
	}
	if viewParam != "" {
		if ids.IsValid(viewParam) {
			in.ViewID = viewParam
		} else {
			in.ViewSlug = viewParam
		}
	}

	proj, err := s.dbViewSvc.ProjectView(aclCtx, in)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to project collection view.")
		return
	}

	members, err := s.deps.Store.ListWorkspaceMembers(r.Context(), ws.ID)
	if err != nil {
		members = nil
	}
	memberByID := buildMemberMap(members)

	type apiRow struct {
		Page     map[string]any                  `json:"page"`
		PageID   string                          `json:"page_id"`
		RowCode  string                          `json:"row_code"`
		Title    string                          `json:"title"`
		Href     string                          `json:"href"`
		Status   string                          `json:"status"`
		Priority string                          `json:"priority"`
		Values   map[string]dbview.ProjectedCell `json:"values"`
		ViewRow  view.DatabaseRow                `json:"view_row"`
	}
	rowsOut := make([]apiRow, 0, len(proj.Rows))
	for _, pr := range proj.Rows {
		vr := mapProjectedRowToView(ws.Slug, pr, proj.Properties, memberByID)
		rowsOut = append(rowsOut, apiRow{
			Page: map[string]any{
				"id":       pr.PageID,
				"title":    pr.Title,
				"slug":     pr.Slug,
				"version":  pr.PageVersion,
				"row_code": pr.RowCode,
			},
			PageID:   pr.PageID,
			RowCode:  pr.RowCode,
			Title:    vr.Title,
			Href:     vr.Href,
			Status:   vr.Status,
			Priority: vr.Priority,
			Values:   pr.Cells,
			ViewRow:  vr,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"collection":    proj.Collection,
		"view":          proj.View,
		"properties":    proj.Properties,
		"quick_filter":  proj.QuickFilter,
		"sort_by":       proj.SortBy,
		"sort_dir":      proj.SortDir,
		"total_count":   proj.TotalCount,
		"rows":          rowsOut,
		"board_columns": proj.BoardColumns,
		"has_more":      proj.HasMore,
		"next_cursor":   proj.NextCursor,
	})
}

// A15: POST /api/v1/collections/{collectionID}/rows
func (s *Server) handleAPICollectionRowCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	collectionID := strings.TrimSpace(r.PathValue("collectionID"))
	ws, mem, coll, hostPage, err := s.resolveAccessibleCollection(r.Context(), p.UserID, collectionID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load collection.")
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this collection.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Title  string                     `json:"title"`
		Values map[string]json.RawMessage `json:"values"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
			return
		}
	}

	if len([]rune(strings.TrimSpace(body.Title))) > 255 {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Row title must be 255 characters or fewer.", false, []FieldError{{Field: "title", Code: "max_length"}})
		return
	}
	if body.Values == nil {
		body.Values = map[string]json.RawMessage{}
	}
	if props, pErr := s.dbViewSvc.ListProperties(r.Context(), ws.ID, coll.ID); pErr == nil {
		for _, pr := range props {
			if pr.Type == dbview.PropStatus {
				if _, exists := body.Values[pr.ID]; !exists {
					if cfg, cErr := dbview.ParsePropertyConfig(pr.Config); cErr == nil && len(cfg.Options) > 0 {
						if b, mErr := json.Marshal(cfg.Options[0].ID); mErr == nil {
							body.Values[pr.ID] = b
						}
					}
				}
				break
			}
		}
	}

	row, err := s.dbViewSvc.CreateRow(r.Context(), dbview.CreateRowInput{
		WorkspaceID:   ws.ID,
		CollectionID:  coll.ID,
		Title:         body.Title,
		ActorID:       p.UserID,
		InitialValues: body.Values,
	})
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to create row.")
		return
	}

	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_row_create", "page", row.Page.ID, "allow", ws.ID, map[string]any{"collection_id": coll.ID, "row_code": row.RowCode})
	writeJSON(w, http.StatusCreated, map[string]any{
		"row": map[string]any{
			"page_id":  row.Page.ID,
			"row_code": row.RowCode,
			"title":    row.Page.Title,
			"version":  row.Page.Version,
			"href":     fmt.Sprintf("/w/%s/p/%s", ws.Slug, row.Page.ID),
			"values":   row.Values,
		},
	})
}

// A16: PATCH /api/v1/rows/{pageID}/values
func (s *Server) handleAPIRowValuesPatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, page, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load row.")
		return
	}
	if page.Kind != "row" || page.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Row not found.", false, nil)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, page) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this row.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	type patchItem struct {
		PropertyID      string          `json:"property_id"`
		Value           json.RawMessage `json:"value"`
		Version         *int64          `json:"version"`
		ExpectedVersion *int64          `json:"expected_version"`
	}
	var body struct {
		Values  []patchItem `json:"values"`
		Patches []patchItem `json:"patches"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	items := body.Values
	if len(items) == 0 {
		items = body.Patches
	}
	patches := make([]dbview.CellPatch, 0, len(items))
	for _, it := range items {
		exp := it.ExpectedVersion
		if exp == nil {
			exp = it.Version
		}
		patches = append(patches, dbview.CellPatch{
			PropertyID:      it.PropertyID,
			Value:           it.Value,
			ExpectedVersion: exp,
		})
	}

	ver, cells, err := s.dbViewSvc.SetRowValues(r.Context(), dbview.SetRowValuesInput{
		WorkspaceID: ws.ID,
		RowPageID:   page.ID,
		ActorID:     p.UserID,
		Patches:     patches,
	})
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to update row values.")
		return
	}

	s.invalidatePageRender(page.ID)
	if page.CollectionID != nil && *page.CollectionID != "" {
		if coll, cerr := s.dbViewSvc.GetCollection(r.Context(), ws.ID, *page.CollectionID); cerr == nil && coll.PageID != "" {
			s.invalidatePageRender(coll.PageID)
		}
	}
	s.recordAudit(r.Context(), r, p.UserID, "user", "row_values_update", "page", page.ID, "allow", ws.ID, nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"row": map[string]any{
			"page_id": page.ID,
			"version": ver,
			"values":  cells,
		},
	})
}

// A17: POST /api/v1/collections/{collectionID}/views
func (s *Server) handleAPICollectionViewCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	collectionID := strings.TrimSpace(r.PathValue("collectionID"))
	ws, mem, coll, hostPage, err := s.resolveAccessibleCollection(r.Context(), p.UserID, collectionID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load collection.")
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this collection.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	v, err := s.dbViewSvc.CreateView(r.Context(), ws.ID, coll.ID, body.Name, body.Kind, p.UserID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to create view.")
		return
	}

	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_view_create", "collection", coll.ID, "allow", ws.ID, map[string]any{"view_id": v.ID, "kind": v.Kind})
	writeJSON(w, http.StatusCreated, map[string]any{
		"view": map[string]any{
			"id":      v.ID,
			"name":    v.Name,
			"slug":    v.Slug,
			"kind":    v.Kind,
			"version": v.ConfigVersion,
		},
	})
}

// A18: PATCH /api/v1/views/{viewID}
func (s *Server) handleAPIViewPatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	viewID := strings.TrimSpace(r.PathValue("viewID"))
	ws, mem, v, hostPage, err := s.resolveAccessibleView(r.Context(), p.UserID, viewID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load view.")
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this view.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Name               *string         `json:"name"`
		Filters            json.RawMessage `json:"filters"`
		Sorts              json.RawMessage `json:"sorts"`
		GroupByPropertyID  *string         `json:"group_by_property_id"`
		ClearGroupBy       bool            `json:"clear_group_by"`
		VisiblePropertyIDs json.RawMessage `json:"visible_property_ids"`
		RowHeight          *string         `json:"row_height"`
		ExpectedVersion    *int            `json:"expected_version"`
		Version            *int            `json:"version"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	expVer := body.ExpectedVersion
	if expVer == nil {
		expVer = body.Version
	}
	if expVer != nil && *expVer != v.ConfigVersion {
		writeProblem(w, r, http.StatusConflict, "conflict", "Conflict", "View config version conflict.", false, nil)
		return
	}

	in := store.UpdateViewConfigInput{
		Name:              body.Name,
		GroupByPropertyID: body.GroupByPropertyID,
		ClearGroupBy:      body.ClearGroupBy,
		RowHeight:         body.RowHeight,
	}
	if len(body.Filters) > 0 {
		s := string(body.Filters)
		in.Filters = &s
	}
	if len(body.Sorts) > 0 {
		s := string(body.Sorts)
		in.Sorts = &s
	}
	if len(body.VisiblePropertyIDs) > 0 {
		s := string(body.VisiblePropertyIDs)
		in.VisiblePropertyIDs = &s
	}

	updated, err := s.dbViewSvc.UpdateViewConfig(r.Context(), ws.ID, v.ID, in)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to update view.")
		return
	}

	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_view_update", "collection", updated.CollectionID, "allow", ws.ID, map[string]any{"view_id": updated.ID})
	writeJSON(w, http.StatusOK, map[string]any{
		"view": map[string]any{
			"id":                   updated.ID,
			"name":                 updated.Name,
			"slug":                 updated.Slug,
			"kind":                 updated.Kind,
			"filters":              updated.Filters,
			"sorts":                updated.Sorts,
			"group_by_property_id": updated.GroupByPropertyID,
			"visible_property_ids": updated.VisiblePropertyIDs,
			"row_height":           updated.RowHeight,
			"version":              updated.ConfigVersion,
		},
	})
}

// DELETE /api/v1/views/{viewID}
func (s *Server) handleAPIViewDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	viewID := strings.TrimSpace(r.PathValue("viewID"))
	ws, mem, v, hostPage, err := s.resolveAccessibleView(r.Context(), p.UserID, viewID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load view.")
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to delete this view.", false, nil)
		return
	}
	if err := s.deps.Store.DeleteViewSoft(r.Context(), ws.ID, v.ID, s.nowFn().UTC()); err != nil {
		s.writeDBViewError(w, r, err, "Unable to delete view.")
		return
	}
	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_view_delete", "collection", v.CollectionID, "allow", ws.ID, map[string]any{"view_id": v.ID})
	w.WriteHeader(http.StatusNoContent)
}

// A19: POST /api/v1/collections/{collectionID}/properties
func (s *Server) handleAPICollectionPropertyCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	collectionID := strings.TrimSpace(r.PathValue("collectionID"))
	ws, mem, coll, hostPage, err := s.resolveAccessibleCollection(r.Context(), p.UserID, collectionID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load collection.")
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this collection.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Name   string          `json:"name"`
		Type   string          `json:"type"`
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	cfgStr := "{}"
	if len(body.Config) > 0 {
		// Accept either a JSON object or a serialized JSON string.
		var asStr string
		if json.Unmarshal(body.Config, &asStr) == nil {
			cfgStr = asStr
		} else {
			cfgStr = string(body.Config)
		}
	}

	prop, err := s.dbViewSvc.CreateProperty(r.Context(), ws.ID, coll.ID, body.Name, body.Type, cfgStr)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to create property.")
		return
	}

	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_property_create", "collection", coll.ID, "allow", ws.ID, map[string]any{"property_id": prop.ID, "type": prop.Type})
	writeJSON(w, http.StatusCreated, map[string]any{
		"property": map[string]any{
			"id":       prop.ID,
			"name":     prop.Name,
			"type":     prop.Type,
			"config":   prop.Config,
			"position": prop.Position,
		},
	})
}

// A20: PATCH /api/v1/properties/{propertyID}
func (s *Server) handleAPIPropertyPatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	propertyID := strings.TrimSpace(r.PathValue("propertyID"))
	ws, mem, prop, hostPage, err := s.resolveAccessibleProperty(r.Context(), p.UserID, propertyID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load property.")
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this property.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Name         string          `json:"name"`
		Config       json.RawMessage `json:"config"`
		Position     string          `json:"position"`
		Type         string          `json:"type"`
		ConfirmLossy bool            `json:"confirm_lossy"`
		Delete       bool            `json:"delete"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	if body.Delete {
		if err := s.dbViewSvc.DeleteProperty(r.Context(), ws.ID, prop.ID); err != nil {
			s.writeDBViewError(w, r, err, "Unable to delete property.")
			return
		}
		s.invalidatePageRender(hostPage.ID)
		s.recordAudit(r.Context(), r, p.UserID, "user", "collection_property_delete", "collection", prop.CollectionID, "allow", ws.ID, map[string]any{"property_id": prop.ID})
		writeJSON(w, http.StatusOK, map[string]any{
			"property": map[string]any{
				"id":      prop.ID,
				"deleted": true,
			},
		})
		return
	}

	cfgStr := ""
	if len(body.Config) > 0 {
		var asStr string
		if json.Unmarshal(body.Config, &asStr) == nil {
			cfgStr = asStr
		} else {
			cfgStr = string(body.Config)
		}
	}

	res, err := s.dbViewSvc.UpdateProperty(r.Context(), dbview.UpdatePropertyInput{
		WorkspaceID:  ws.ID,
		PropertyID:   prop.ID,
		Name:         body.Name,
		ConfigJSON:   cfgStr,
		Position:     body.Position,
		NewType:      body.Type,
		ConfirmLossy: body.ConfirmLossy,
	})
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to update property.")
		return
	}

	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_property_update", "collection", prop.CollectionID, "allow", ws.ID, map[string]any{"property_id": prop.ID})
	writeJSON(w, http.StatusOK, map[string]any{
		"property": map[string]any{
			"id":       res.Property.ID,
			"name":     res.Property.Name,
			"type":     res.Property.Type,
			"config":   res.Property.Config,
			"position": res.Property.Position,
		},
		"impact": res.Impact,
	})
}

// DELETE /api/v1/properties/{propertyID}
func (s *Server) handleAPIPropertyDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	propertyID := strings.TrimSpace(r.PathValue("propertyID"))
	ws, mem, prop, hostPage, err := s.resolveAccessibleProperty(r.Context(), p.UserID, propertyID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load property.")
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to delete this property.", false, nil)
		return
	}
	if err := s.dbViewSvc.DeleteProperty(r.Context(), ws.ID, prop.ID); err != nil {
		s.writeDBViewError(w, r, err, "Unable to delete property.")
		return
	}
	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_property_delete", "collection", prop.CollectionID, "allow", ws.ID, map[string]any{"property_id": prop.ID})
	w.WriteHeader(http.StatusNoContent)
}
