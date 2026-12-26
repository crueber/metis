package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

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
	case errors.Is(err, dbview.ErrDuplicateProperty) || errors.Is(err, store.ErrDuplicateProperty):
		writeProblem(w, r, http.StatusConflict, "duplicate_property", "Duplicate Property", "A property with this name already exists.", false, []FieldError{{Field: "name", Code: "duplicate"}})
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

func buildViewDatabaseProperties(props []store.Property) []view.DatabaseProperty {
	out := make([]view.DatabaseProperty, 0, len(props))
	for _, prop := range props {
		cfg, _ := dbview.ParsePropertyConfig(prop.Config)
		out = append(out, view.DatabaseProperty{
			ID:                 prop.ID,
			Name:               prop.Name,
			Type:               prop.Type,
			ReadOnly:           dbview.IsReadOnlyPropertyType(prop.Type),
			NumberFormat:       cfg.NumberFormat,
			Currency:           cfg.Currency,
			BarMax:             cfg.BarMax,
			TargetCollectionID: cfg.TargetCollectionID,
			TwoWay:             cfg.TwoWay,
			SyncedPropertyID:   cfg.SyncedPropertyID,
			RelationPropertyID: cfg.RelationPropertyID,
			TargetPropertyID:   cfg.TargetPropertyID,
			Aggregation:        cfg.Aggregation,
			Expression:         cfg.Expression,
			Options:            convertViewPropertyOptions(cfg),
		})
	}
	return out
}

func mapViewAggregations(aggs map[string]dbview.AggregationResult) map[string]view.DatabaseAggregation {
	if len(aggs) == 0 {
		return nil
	}
	out := make(map[string]view.DatabaseAggregation, len(aggs))
	for k, v := range aggs {
		out[k] = view.DatabaseAggregation{
			Fn:      v.Fn,
			Value:   v.Value,
			Display: v.Display,
		}
	}
	return out
}

func mapViewTemplates(tpls []store.CollectionTemplate) []view.DatabaseTemplate {
	if len(tpls) == 0 {
		return nil
	}
	out := make([]view.DatabaseTemplate, 0, len(tpls))
	for _, t := range tpls {
		out = append(out, view.DatabaseTemplate{
			ID:        t.ID,
			Name:      t.Name,
			Icon:      t.Icon,
			IsDefault: t.IsDefault,
		})
	}
	return out
}

func extractDateCellPair(rawValue string) (start, end string) {
	trimmed := strings.TrimSpace(rawValue)
	if trimmed == "" || trimmed == "null" {
		return "", ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var dr dbview.DateRangeValue
		if json.Unmarshal([]byte(trimmed), &dr) == nil {
			s := dr.Start
			e := dr.End
			if len(s) >= 10 {
				s = s[:10]
			}
			if len(e) >= 10 {
				e = e[:10]
			}
			return s, e
		}
	}
	var s string
	if json.Unmarshal([]byte(trimmed), &s) == nil {
		if len(s) >= 10 {
			s = s[:10]
		}
		return s, ""
	}
	return "", ""
}

func resolveMultiSelectTags(cfg dbview.PropertyConfig, rawValue string) []view.PropertyOption {
	var idsList []string
	if json.Unmarshal([]byte(strings.TrimSpace(rawValue)), &idsList) != nil || len(idsList) == 0 {
		return nil
	}
	optByKey := make(map[string]dbview.PropertyOption, len(cfg.Options)*2)
	for _, o := range cfg.Options {
		optByKey[strings.ToLower(o.ID)] = o
		optByKey[strings.ToLower(o.Label)] = o
	}
	tags := make([]view.PropertyOption, 0, len(idsList))
	for _, id := range idsList {
		if o, ok := optByKey[strings.ToLower(strings.TrimSpace(id))]; ok {
			tags = append(tags, view.PropertyOption{ID: o.ID, Label: o.Label, Color: o.Color})
		} else if strings.TrimSpace(id) != "" {
			tags = append(tags, view.PropertyOption{ID: id, Label: id})
		}
	}
	return tags
}

func computeBarPercent(cfg dbview.PropertyConfig, sortNum *float64) (bool, int) {
	if cfg.NumberFormat != "bar" || sortNum == nil {
		return false, 0
	}
	v := *sortNum
	var pct float64
	if cfg.BarMax > 0 {
		pct = (v / cfg.BarMax) * 100
	} else if v >= 0 && v <= 1 {
		pct = v * 100
	} else {
		pct = v
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return true, int(math.Round(pct))
}

func buildDatabaseCellView(wsSlug string, prop store.Property, c dbview.ProjectedCell, memberByID map[string]store.WorkspaceMember) view.DatabaseCell {
	cfg, _ := dbview.ParsePropertyConfig(prop.Config)
	display := c.Display
	var avatarInitials, avatarColor string
	if (prop.Type == dbview.PropPerson || prop.Type == dbview.PropCreatedBy || prop.Type == dbview.PropLastEditedBy) && c.RawValue != "" && c.RawValue != "null" {
		uid := unquoteCellString(c.RawValue)
		if uid != "" {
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
		ReadOnly:       c.ReadOnly || dbview.IsReadOnlyPropertyType(prop.Type),
		AvatarInitials: avatarInitials,
		AvatarColor:    avatarColor,
		Checked:        c.RawValue == "true",
		Version:        c.Version,
	}
	switch prop.Type {
	case dbview.PropStatus:
		vc.StatusClass = statusClassFor(display)
	case dbview.PropSelect:
		if strings.EqualFold(prop.Name, "priority") {
			vc.PriorityClass = priorityClassFor(display)
		}
	case dbview.PropMultiSelect:
		vc.Tags = resolveMultiSelectTags(cfg, c.RawValue)
	case dbview.PropURL:
		if u := unquoteCellString(c.RawValue); u != "" {
			vc.URL = u
		}
	case dbview.PropEmail:
		if em := unquoteCellString(c.RawValue); em != "" {
			vc.URL = "mailto:" + em
		}
	case dbview.PropPhone:
		if ph := unquoteCellString(c.RawValue); ph != "" {
			vc.URL = "tel:" + ph
		}
	case dbview.PropNumber, dbview.PropRollup, dbview.PropFormula:
		vc.HasBar, vc.BarPercent = computeBarPercent(cfg, c.SortNum)
	case dbview.PropFiles:
		var refs []dbview.FileCellRef
		if json.Unmarshal([]byte(c.RawValue), &refs) == nil && len(refs) > 0 {
			filesOut := make([]view.DatabaseFileRef, 0, len(refs))
			for _, f := range refs {
				filesOut = append(filesOut, view.DatabaseFileRef{
					FileID:    f.FileID,
					Name:      f.Name,
					Mime:      f.Mime,
					SizeBytes: f.SizeBytes,
					Href:      "/f/" + url.PathEscape(f.FileID),
				})
			}
			vc.Files = filesOut
		}
	case dbview.PropRelation:
		if len(c.Links) > 0 {
			linksOut := make([]view.DatabaseRelationLink, 0, len(c.Links))
			for _, l := range c.Links {
				href := ""
				if wsSlug != "" && l.PageID != "" {
					href = fmt.Sprintf("/w/%s/p/%s", wsSlug, l.PageID)
				}
				linksOut = append(linksOut, view.DatabaseRelationLink{
					PageID:  l.PageID,
					Title:   l.Title,
					RowCode: l.RowCode,
					Href:    href,
				})
			}
			vc.Links = linksOut
		}
	case dbview.PropDate, dbview.PropCreatedTime, dbview.PropLastEditedTime:
		vc.DateStart, vc.DateEnd = extractDateCellPair(c.RawValue)
	}
	return vc
}

func mapProjectedRowToViewWithCover(wsSlug string, pr dbview.ProjectedRow, propOrder []store.Property, memberByID map[string]store.WorkspaceMember, coverPropID string) view.DatabaseRow {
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

	var coverURL string
	cells := make([]view.DatabaseCell, 0, len(propOrder))
	for _, prop := range propOrder {
		c := pr.Cells[prop.ID]
		vc := buildDatabaseCellView(wsSlug, prop, c, memberByID)
		if coverPropID != "" && prop.ID == coverPropID && coverURL == "" && len(vc.Files) > 0 {
			for _, f := range vc.Files {
				if strings.HasPrefix(strings.ToLower(f.Mime), "image/") && f.Href != "" {
					coverURL = f.Href
					break
				}
			}
			if coverURL == "" && vc.Files[0].Href != "" {
				coverURL = vc.Files[0].Href
			}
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
		CoverURL:      coverURL,
		CreatedAt:     pr.CreatedAt.UTC().Format("2006-01-02 15:04"),
		UpdatedAt:     pr.UpdatedAt.UTC().Format("2006-01-02 15:04"),
		Cells:         cells,
		Version:       int64(pr.PageVersion),
	}
}

func resolveViewDatePropertyID(viewOpts map[string]any, props []store.Property, key string) string {
	if viewOpts != nil {
		if raw, ok := viewOpts[key].(string); ok && strings.TrimSpace(raw) != "" {
			for _, p := range props {
				if p.ID == raw {
					return p.ID
				}
			}
		}
	}
	for _, p := range props {
		if p.Type == dbview.PropDate {
			return p.ID
		}
	}
	for _, p := range props {
		if p.Type == dbview.PropCreatedTime {
			return p.ID
		}
	}
	return ""
}

func buildCalendarDays(kind string, viewOpts map[string]any, props []store.Property, rows []view.DatabaseRow) []view.CalendarDayGroup {
	if kind != dbview.ViewCalendar || len(rows) == 0 {
		return nil
	}
	datePropID := resolveViewDatePropertyID(viewOpts, props, "date_property_id")
	byDate := make(map[string][]view.DatabaseRow)
	for _, r := range rows {
		label := "Undated"
		if datePropID != "" {
			for _, c := range r.Cells {
				if c.PropertyID == datePropID && c.DateStart != "" {
					label = c.DateStart
					break
				}
			}
		}
		byDate[label] = append(byDate[label], r)
	}
	keys := make([]string, 0, len(byDate))
	for k := range byDate {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i] == "Undated" {
			return false
		}
		if keys[j] == "Undated" {
			return true
		}
		return keys[i] < keys[j]
	})
	out := make([]view.CalendarDayGroup, 0, len(keys))
	for _, k := range keys {
		out = append(out, view.CalendarDayGroup{DateLabel: k, Rows: byDate[k]})
	}
	return out
}

func buildTimelineRows(kind string, viewOpts map[string]any, props []store.Property, rows []view.DatabaseRow) []view.TimelineRowItem {
	if kind != dbview.ViewTimeline || len(rows) == 0 {
		return nil
	}
	startPropID := resolveViewDatePropertyID(viewOpts, props, "date_property_id")
	if startPropID == "" {
		startPropID = resolveViewDatePropertyID(viewOpts, props, "start_property_id")
	}
	endPropID := ""
	if viewOpts != nil {
		if raw, ok := viewOpts["end_property_id"].(string); ok && strings.TrimSpace(raw) != "" {
			endPropID = raw
		}
	}
	items := make([]view.TimelineRowItem, 0, len(rows))
	for _, r := range rows {
		var sDate, eDate string
		for _, c := range r.Cells {
			if c.PropertyID == startPropID {
				sDate = c.DateStart
				eDate = c.DateEnd
			}
			if endPropID != "" && c.PropertyID == endPropID && c.DateStart != "" {
				eDate = c.DateStart
			}
		}
		items = append(items, view.TimelineRowItem{
			Row:       r,
			StartDate: sDate,
			EndDate:   eDate,
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		si, sj := items[i].StartDate, items[j].StartDate
		if si == "" && sj == "" {
			return false
		}
		if si == "" {
			return false
		}
		if sj == "" {
			return true
		}
		return si < sj
	})
	return items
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
		ViewerUserID: mem.UserID,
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

	props := buildViewDatabaseProperties(proj.Properties)
	coverPropID := ptrString(proj.View.CoverPropertyID)

	rows := make([]view.DatabaseRow, 0, len(proj.Rows))
	for _, pr := range proj.Rows {
		rows = append(rows, mapProjectedRowToViewWithCover(ws.Slug, pr, proj.Properties, memberByID, coverPropID))
	}

	boardCols := make([]view.BoardColumn, 0, len(proj.BoardColumns))
	boardCounts := make(map[string]int, len(proj.BoardColumns))
	for _, col := range proj.BoardColumns {
		colRows := make([]view.DatabaseRow, 0, len(col.Rows))
		for _, pr := range col.Rows {
			colRows = append(colRows, mapProjectedRowToViewWithCover(ws.Slug, pr, proj.Properties, memberByID, coverPropID))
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
	if strings.TrimSpace(proj.View.Filters) != "" && strings.HasPrefix(strings.TrimSpace(proj.View.Filters), "[") && proj.View.Filters != "[]" {
		_ = json.Unmarshal([]byte(proj.View.Filters), &savedFilters)
	}
	var savedSorts []view.DatabaseSortRule
	if strings.TrimSpace(proj.View.Sorts) != "" && proj.View.Sorts != "[]" {
		_ = json.Unmarshal([]byte(proj.View.Sorts), &savedSorts)
	}
	var savedAggs map[string]string
	if strings.TrimSpace(proj.View.Aggregations) != "" && proj.View.Aggregations != "{}" {
		_ = json.Unmarshal([]byte(proj.View.Aggregations), &savedAggs)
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
		CoverPropertyID:    coverPropID,
		SavedFilters:       savedFilters,
		FilterGroup:        proj.FilterGroup,
		SavedSorts:         savedSorts,
		SavedAggregations:  savedAggs,
		Aggregations:       mapViewAggregations(proj.Aggregations),
		ViewOptions:        proj.ViewOptions,
		Templates:          mapViewTemplates(proj.Templates),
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
		CalendarDays:       buildCalendarDays(proj.View.Kind, proj.ViewOptions, proj.Properties, rows),
		TimelineRows:       buildTimelineRows(proj.View.Kind, proj.ViewOptions, proj.Properties, rows),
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
	aclCtx := ctx
	if aclBatchFromContext(aclCtx) == nil && wctx.mem.UserID != "" {
		pageByID := make(map[string]store.Page, len(sidebarPages))
		for _, sp := range sidebarPages {
			pageByID[sp.ID] = sp
		}
		if bundle, berr := s.deps.Store.ResolveWorkspaceBundle(aclCtx, wctx.mem.UserID, wctx.ws.Slug); berr == nil {
			snap := bundle.ACLSnapshot
			aclCtx = withACLBatchContext(aclCtx, &snap, pageByID)
		}
	}
	projRow, coll, props, err := s.dbViewSvc.ProjectRowACL(aclCtx, wctx.ws.ID, page.ID, func(rp store.Page) bool {
		return s.canViewPageACL(aclCtx, nil, nil, wctx.ws, wctx.mem, rp)
	})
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
		vc := buildDatabaseCellView(wctx.ws.Slug, prop, cell, memberByID)
		val := unquoteCellString(cell.RawValue)
		display := vc.DisplayText
		if prop.Type == dbview.PropNumber && cell.RawValue != "" && cell.RawValue != "null" {
			val = cell.RawValue
			if cfg.NumberFormat == "percent" {
				if num, perr := strconv.ParseFloat(strings.TrimSpace(cell.RawValue), 64); perr == nil && !math.IsNaN(num) && !math.IsInf(num, 0) {
					pct := math.Round(num*100*1e6) / 1e6
					if pct == 0 {
						pct = 0
					}
					val = strconv.FormatFloat(pct, 'f', -1, 64)
				}
			}
		} else if prop.Type == dbview.PropTitle && val == "" {
			val = detail.Title
			display = detail.Title
		}
		opts := convertViewPropertyOptions(cfg)
		if prop.Type == dbview.PropMultiSelect && len(vc.Tags) > 0 {
			selectedSet := make(map[string]bool, len(vc.Tags))
			for _, t := range vc.Tags {
				selectedSet[strings.ToLower(t.ID)] = true
			}
			for i := range opts {
				if selectedSet[strings.ToLower(opts[i].ID)] {
					opts[i].Selected = true
				}
			}
		}
		fields = append(fields, view.RowPropertyField{
			PropertyID:         prop.ID,
			Name:               prop.Name,
			Type:               prop.Type,
			ReadOnly:           vc.ReadOnly,
			Value:              val,
			RawValue:           cell.RawValue,
			DisplayText:        display,
			Checked:            vc.Checked,
			Version:            cell.Version,
			Options:            opts,
			Tags:               vc.Tags,
			URL:                vc.URL,
			Files:              vc.Files,
			Links:              vc.Links,
			DateStart:          vc.DateStart,
			DateEnd:            vc.DateEnd,
			TargetCollectionID: cfg.TargetCollectionID,
			NumberFormat:       cfg.NumberFormat,
			Currency:           cfg.Currency,
			HasBar:             vc.HasBar,
			BarPercent:         vc.BarPercent,
			Required:           prop.Type == dbview.PropTitle,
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
		if dbview.IsReadOnlyPropertyType(prop.Type) {
			continue
		}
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
				cfg, _ := dbview.ParsePropertyConfig(prop.Config)
				cleanNum := strings.TrimSpace(strings.TrimSuffix(valStr, "%"))
				num, perr := strconv.ParseFloat(cleanNum, 64)
				if perr != nil || math.IsNaN(num) || math.IsInf(num, 0) {
					s.writeErrorResponse(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", fmt.Sprintf("Invalid number for %s.", prop.Name), false)
					return
				}
				if cfg.NumberFormat == "percent" {
					num /= 100.0
				}
				b, _ := json.Marshal(num)
				jsonVal = b
			}
		case dbview.PropMultiSelect:
			if !present {
				// If form didn't submit any checkboxes, skip unless marker present; if submitted, marshal slice.
				continue
			}
			b, _ := json.Marshal(rawVal)
			jsonVal = b
		case dbview.PropDate:
			endKey := fieldKey + "_end"
			endVals, endPresent := r.PostForm[endKey]
			if !present && !endPresent {
				continue
			}
			endStr := ""
			if endPresent && len(endVals) > 0 {
				endStr = strings.TrimSpace(endVals[0])
			}
			if valStr == "" && endStr == "" {
				jsonVal = json.RawMessage("null")
			} else if endStr != "" {
				b, _ := json.Marshal(dbview.DateRangeValue{Start: valStr, End: endStr})
				jsonVal = b
			} else {
				b, _ := json.Marshal(valStr)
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
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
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
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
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
		SearchQuery:  strings.TrimSpace(q.Get("q")),
		ViewerUserID: p.UserID,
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
	coverPropID := ptrString(proj.View.CoverPropertyID)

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
		vr := mapProjectedRowToViewWithCover(ws.Slug, pr, proj.Properties, memberByID, coverPropID)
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
		"filter_group":  proj.FilterGroup,
		"aggregations":  proj.Aggregations,
		"view_options":  proj.ViewOptions,
		"templates":     proj.Templates,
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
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
		Title              string                     `json:"title"`
		Values             map[string]json.RawMessage `json:"values"`
		TemplateID         string                     `json:"template_id"`
		UseDefaultTemplate bool                       `json:"use_default_template"`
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
	var tplDefVals map[string]json.RawMessage
	if strings.TrimSpace(body.TemplateID) != "" {
		if tpl, terr := s.deps.Store.GetCollectionTemplateByID(r.Context(), ws.ID, strings.TrimSpace(body.TemplateID)); terr == nil && tpl.CollectionID == coll.ID {
			_ = json.Unmarshal([]byte(tpl.DefaultValues), &tplDefVals)
		}
	} else if body.UseDefaultTemplate {
		if tpl, terr := s.deps.Store.GetDefaultCollectionTemplate(r.Context(), ws.ID, coll.ID); terr == nil {
			_ = json.Unmarshal([]byte(tpl.DefaultValues), &tplDefVals)
		}
	}
	if props, pErr := s.dbViewSvc.ListProperties(r.Context(), ws.ID, coll.ID); pErr == nil {
		for _, pr := range props {
			if pr.Type == dbview.PropStatus {
				_, inValues := body.Values[pr.ID]
				_, inTplID := tplDefVals[pr.ID]
				_, inTplName := tplDefVals[pr.Name]
				if !inValues && !inTplID && !inTplName {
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
		WorkspaceID:        ws.ID,
		CollectionID:       coll.ID,
		Title:              body.Title,
		ActorID:            p.UserID,
		InitialValues:      body.Values,
		TemplateID:         body.TemplateID,
		UseDefaultTemplate: body.UseDefaultTemplate,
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

	type patchedCellOut struct {
		PropertyID string                `json:"property_id"`
		Value      string                `json:"value"`
		RawValue   string                `json:"raw_value"`
		Display    string                `json:"display"`
		Links      []dbview.RelationLink `json:"links,omitempty"`
		SortText   *string               `json:"sort_text,omitempty"`
		SortNum    *float64              `json:"sort_num,omitempty"`
		SortTS     *string               `json:"sort_ts,omitempty"`
		Version    int64                 `json:"version"`
		UpdatedAt  time.Time             `json:"updated_at"`
	}
	outCells := make(map[string]patchedCellOut, len(cells))
	aclCtx := r.Context()
	if bundle, berr := s.deps.Store.ResolveWorkspaceBundle(aclCtx, p.UserID, ws.Slug); berr == nil {
		pageByID := make(map[string]store.Page, len(bundle.SidebarPages))
		for _, sp := range bundle.SidebarPages {
			pageByID[sp.ID] = sp
		}
		snap := bundle.ACLSnapshot
		aclCtx = withACLBatchContext(aclCtx, &snap, pageByID)
	}
	var projCells map[string]dbview.ProjectedCell
	if projRow, _, _, perr := s.dbViewSvc.ProjectRowACL(aclCtx, ws.ID, page.ID, func(rp store.Page) bool {
		return s.canViewPageACL(aclCtx, nil, nil, ws, mem, rp)
	}); perr == nil {
		projCells = projRow.Cells
	}
	propByID := make(map[string]store.Property)
	if page.CollectionID != nil && *page.CollectionID != "" {
		if props, lerr := s.dbViewSvc.ListProperties(r.Context(), ws.ID, *page.CollectionID); lerr == nil {
			for _, pr := range props {
				propByID[pr.ID] = pr
			}
		}
	}
	for pid, cv := range cells {
		out := patchedCellOut{
			PropertyID: cv.PropertyID,
			Value:      cv.Value,
			RawValue:   cv.Value,
			SortText:   cv.SortText,
			SortNum:    cv.SortNum,
			SortTS:     cv.SortTS,
			Version:    cv.Version,
			UpdatedAt:  cv.UpdatedAt,
		}
		if pc, ok := projCells[pid]; ok {
			out.Display = pc.Display
			if pc.RawValue != "" {
				out.RawValue = pc.RawValue
			}
			if len(pc.Links) > 0 {
				links := make([]dbview.RelationLink, 0, len(pc.Links))
				for _, l := range pc.Links {
					if l.Href == "" && ws.Slug != "" && l.PageID != "" {
						l.Href = fmt.Sprintf("/w/%s/p/%s", ws.Slug, l.PageID)
					}
					links = append(links, l)
				}
				out.Links = links
			}
		} else if pr, ok := propByID[pid]; ok {
			out.Display = dbview.FormatDisplayValue(pr, cv.Value)
		}
		outCells[pid] = out
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "row_values_update", "page", page.ID, "allow", ws.ID, nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"row": map[string]any{
			"page_id": page.ID,
			"version": ver,
			"values":  outCells,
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "View not found.", false, nil)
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
		CoverPropertyID    *string         `json:"cover_property_id"`
		ClearCoverProperty bool            `json:"clear_cover_property"`
		Aggregations       json.RawMessage `json:"aggregations"`
		ViewOptions        json.RawMessage `json:"view_options"`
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
	if body.ClearCoverProperty {
		empty := ""
		in.CoverPropertyID = &empty
	} else if body.CoverPropertyID != nil {
		in.CoverPropertyID = body.CoverPropertyID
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
	if len(body.Aggregations) > 0 {
		var asStr string
		if json.Unmarshal(body.Aggregations, &asStr) == nil {
			in.Aggregations = &asStr
		} else {
			s := string(body.Aggregations)
			in.Aggregations = &s
		}
	}
	if len(body.ViewOptions) > 0 {
		var asStr string
		if json.Unmarshal(body.ViewOptions, &asStr) == nil {
			in.ViewOptions = &asStr
		} else {
			s := string(body.ViewOptions)
			in.ViewOptions = &s
		}
	}

	updated, err := s.dbViewSvc.UpdateViewConfig(r.Context(), ws.ID, v.ID, in)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to update view.")
		return
	}

	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_view_update", "collection", updated.CollectionID, "allow", ws.ID, map[string]any{"view_id": updated.ID})
	var respCover *string
	if updated.CoverPropertyID != nil && *updated.CoverPropertyID != "" {
		respCover = updated.CoverPropertyID
	}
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
			"cover_property_id":    respCover,
			"aggregations":         updated.Aggregations,
			"view_options":         updated.ViewOptions,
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "View not found.", false, nil)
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

func (s *Server) checkRelationTargetACL(w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, propType, cfgStr string) bool {
	if propType != dbview.PropRelation || strings.TrimSpace(cfgStr) == "" {
		return true
	}
	cfg, err := dbview.ParsePropertyConfig(cfgStr)
	if err != nil {
		s.writeDBViewError(w, r, err, "Invalid property config.")
		return false
	}
	if strings.TrimSpace(cfg.TargetCollectionID) == "" {
		return true
	}
	targetColl, err := s.dbViewSvc.GetCollection(r.Context(), ws.ID, cfg.TargetCollectionID)
	if err != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target collection not found.", false, nil)
		return false
	}
	targetHost, err := s.deps.Store.GetPageByID(r.Context(), ws.ID, targetColl.PageID)
	if err != nil || targetHost.DeletedAt != nil || !s.canViewPageACL(r.Context(), w, r, ws, mem, targetHost) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target collection not found.", false, nil)
		return false
	}
	if cfg.TwoWay && !s.canEditPageACL(r.Context(), w, r, ws, mem, targetHost) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have edit permission on the target collection for two-way relation.", false, nil)
		return false
	}
	return true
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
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
	if !s.checkRelationTargetACL(w, r, ws, mem, body.Type, cfgStr) {
		return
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

// GET /api/v1/collections/{collectionID}/properties/{propertyID}/dependencies
func (s *Server) handleAPIPropertyDependenciesGet(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	collectionID := strings.TrimSpace(r.PathValue("collectionID"))
	propertyID := strings.TrimSpace(r.PathValue("propertyID"))
	ws, mem, coll, hostPage, err := s.resolveAccessibleCollection(r.Context(), p.UserID, collectionID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load collection.")
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
		return
	}
	deps, err := s.dbViewSvc.InspectPropertyDependencies(r.Context(), ws.ID, coll.ID, propertyID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to inspect property dependencies.")
		return
	}
	writeJSON(w, http.StatusOK, deps)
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Property not found.", false, nil)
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
	effectiveType := prop.Type
	if body.Type != "" {
		effectiveType = body.Type
	}
	if !s.checkRelationTargetACL(w, r, ws, mem, effectiveType, cfgStr) {
		return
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
		"impact":           res.Impact,
		"updated_formulas": res.UpdatedFormulas,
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Property not found.", false, nil)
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

// GET /api/v1/collections/{collectionID}/templates
func (s *Server) handleAPICollectionTemplatesList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	collectionID := strings.TrimSpace(r.PathValue("collectionID"))
	ws, mem, coll, hostPage, err := s.resolveAccessibleCollection(r.Context(), p.UserID, collectionID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load collection.")
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
		return
	}
	tpls, err := s.dbViewSvc.ListTemplates(r.Context(), ws.ID, coll.ID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to list templates.")
		return
	}
	if tpls == nil {
		tpls = []store.CollectionTemplate{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": tpls})
}

// POST /api/v1/collections/{collectionID}/templates
func (s *Server) handleAPICollectionTemplateCreate(w http.ResponseWriter, r *http.Request) {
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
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
		Name          string          `json:"name"`
		Icon          string          `json:"icon"`
		DefaultValues json.RawMessage `json:"default_values"`
		BlocksJSON    json.RawMessage `json:"blocks_json"`
		IsDefault     bool            `json:"is_default"`
		Position      string          `json:"position"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	defStr := rawOrStringJSON(body.DefaultValues, "{}")
	blocksStr := rawOrStringJSON(body.BlocksJSON, "[]")
	uid := p.UserID
	tpl, err := s.dbViewSvc.CreateTemplate(r.Context(), dbview.CreateTemplateInput{
		WorkspaceID:   ws.ID,
		CollectionID:  coll.ID,
		Name:          body.Name,
		Icon:          body.Icon,
		DefaultValues: defStr,
		BlocksJSON:    blocksStr,
		IsDefault:     body.IsDefault,
		Position:      body.Position,
		CreatedBy:     &uid,
	})
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to create template.")
		return
	}
	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_template_create", "collection", coll.ID, "allow", ws.ID, map[string]any{"template_id": tpl.ID})
	writeJSON(w, http.StatusCreated, map[string]any{"template": tpl})
}

// PATCH /api/v1/collections/{collectionID}/templates/{templateID}
func (s *Server) handleAPICollectionTemplatePatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	collectionID := strings.TrimSpace(r.PathValue("collectionID"))
	templateID := strings.TrimSpace(r.PathValue("templateID"))
	ws, mem, coll, hostPage, err := s.resolveAccessibleCollection(r.Context(), p.UserID, collectionID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load collection.")
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this collection.", false, nil)
		return
	}
	existing, err := s.deps.Store.GetCollectionTemplateByID(r.Context(), ws.ID, templateID)
	if err != nil || existing.CollectionID != coll.ID {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Template not found.", false, nil)
		return
	}
	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Name          *string         `json:"name"`
		Icon          *string         `json:"icon"`
		DefaultValues json.RawMessage `json:"default_values"`
		BlocksJSON    json.RawMessage `json:"blocks_json"`
		IsDefault     *bool           `json:"is_default"`
		Position      *string         `json:"position"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	in := dbview.UpdateTemplateInput{
		Name:      body.Name,
		Icon:      body.Icon,
		IsDefault: body.IsDefault,
		Position:  body.Position,
	}
	if len(body.DefaultValues) > 0 {
		v := rawOrStringJSON(body.DefaultValues, "{}")
		in.DefaultValues = &v
	}
	if len(body.BlocksJSON) > 0 {
		v := rawOrStringJSON(body.BlocksJSON, "[]")
		in.BlocksJSON = &v
	}
	tpl, err := s.dbViewSvc.UpdateTemplate(r.Context(), ws.ID, templateID, in)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to update template.")
		return
	}
	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_template_update", "collection", coll.ID, "allow", ws.ID, map[string]any{"template_id": tpl.ID})
	writeJSON(w, http.StatusOK, map[string]any{"template": tpl})
}

// DELETE /api/v1/collections/{collectionID}/templates/{templateID}
func (s *Server) handleAPICollectionTemplateDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	collectionID := strings.TrimSpace(r.PathValue("collectionID"))
	templateID := strings.TrimSpace(r.PathValue("templateID"))
	ws, mem, coll, hostPage, err := s.resolveAccessibleCollection(r.Context(), p.UserID, collectionID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load collection.")
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this collection.", false, nil)
		return
	}
	existing, err := s.deps.Store.GetCollectionTemplateByID(r.Context(), ws.ID, templateID)
	if err != nil || existing.CollectionID != coll.ID {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Template not found.", false, nil)
		return
	}
	if err := s.dbViewSvc.DeleteTemplate(r.Context(), ws.ID, templateID); err != nil {
		s.writeDBViewError(w, r, err, "Unable to delete template.")
		return
	}
	s.invalidatePageRender(hostPage.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_template_delete", "collection", coll.ID, "allow", ws.ID, map[string]any{"template_id": templateID})
	w.WriteHeader(http.StatusNoContent)
}

func rawOrStringJSON(raw json.RawMessage, fallback string) string {
	if len(raw) == 0 {
		return fallback
	}
	var asStr string
	if json.Unmarshal(raw, &asStr) == nil {
		if strings.TrimSpace(asStr) == "" {
			return fallback
		}
		return asStr
	}
	return string(raw)
}

// POST /api/v1/collections/{collectionID}/formula-preview
func (s *Server) handleAPICollectionFormulaPreview(w http.ResponseWriter, r *http.Request) {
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
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
		return
	}
	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Expression  string `json:"expression"`
		SampleRowID string `json:"sample_row_id"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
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
	res, err := s.dbViewSvc.PreviewFormulaACL(aclCtx, ws.ID, coll.ID, body.Expression, body.SampleRowID, func(rp store.Page) bool {
		return s.canViewPageACL(aclCtx, nil, nil, ws, mem, rp)
	})
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to preview formula.")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// GET /api/v1/collections/{collectionID}/export.csv
func (s *Server) handleAPICollectionExportCSV(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	collectionID := strings.TrimSpace(r.PathValue("collectionID"))
	ws, mem, coll, hostPage, err := s.resolveAccessibleCollection(r.Context(), p.UserID, collectionID)
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to load collection.")
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
		return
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
	viewParam := strings.TrimSpace(r.URL.Query().Get("view"))
	if viewParam == "" {
		viewParam = strings.TrimSpace(r.URL.Query().Get("view_id"))
	}
	data, filename, err := s.dbViewSvc.ExportCollectionCSV(aclCtx, ws.ID, coll.ID, viewParam, p.UserID, s.effectiveBaseURL(r), func(rp store.Page) bool {
		return s.canViewPageACL(aclCtx, nil, nil, ws, mem, rp)
	})
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to export collection CSV.")
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	// #nosec G705 -- RFC 4180 CSV attachment with text/csv, Content-Disposition attachment, nosniff, and formula-injection sanitization
	_, _ = w.Write(data)
}

// POST /api/v1/collections/import-csv
func (s *Server) handleAPICollectionImportCSV(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	if r.Body == nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Request body is required.", false, nil)
		return
	}
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" && r.ContentLength != 0 {
		low := strings.ToLower(ct)
		if !strings.HasPrefix(low, "application/json") && !strings.HasPrefix(low, "application/problem+json") {
			writeProblem(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "Unsupported Media Type", "Content-Type must be application/json.", false, nil)
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 3<<20)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "Payload Too Large", "Request body exceeds 3 MiB limit.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Failed to read request body.", false, nil)
		return
	}

	var body struct {
		WorkspaceID  string  `json:"workspace_id"`
		CollectionID string  `json:"collection_id"`
		ParentPageID *string `json:"parent_page_id"`
		Title        string  `json:"title"`
		CSV          string  `json:"csv"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	var ws store.Workspace
	var mem store.Membership
	if strings.TrimSpace(body.WorkspaceID) == "" && strings.TrimSpace(body.CollectionID) != "" {
		var hostPage store.Page
		var cerr error
		ws, mem, _, hostPage, cerr = s.resolveAccessibleCollection(r.Context(), p.UserID, strings.TrimSpace(body.CollectionID))
		if cerr != nil {
			s.writeDBViewError(w, r, cerr, "Unable to load collection.")
			return
		}
		if !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
			return
		}
		if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this collection.", false, nil)
			return
		}
	} else {
		ws, mem, err = s.resolveAPIWorkspace(r.Context(), p.UserID, body.WorkspaceID, p.WorkspaceID)
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
			return
		}
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve workspace.", true, nil)
			return
		}

		if strings.TrimSpace(body.CollectionID) != "" {
			coll, cerr := s.dbViewSvc.GetCollection(r.Context(), ws.ID, strings.TrimSpace(body.CollectionID))
			if cerr != nil {
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
				return
			}
			hostPage, perr := s.deps.Store.GetPageByID(r.Context(), ws.ID, coll.PageID)
			if perr != nil || hostPage.DeletedAt != nil || !s.canViewPageACL(r.Context(), w, r, ws, mem, hostPage) {
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Collection not found.", false, nil)
				return
			}
			if !s.canEditPageACL(r.Context(), w, r, ws, mem, hostPage) {
				writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this collection.", false, nil)
				return
			}
		} else {
			if body.ParentPageID != nil && strings.TrimSpace(*body.ParentPageID) != "" {
				parentPg, perr := s.deps.Store.GetPageByID(r.Context(), ws.ID, strings.TrimSpace(*body.ParentPageID))
				if perr != nil || parentPg.DeletedAt != nil || !s.canViewPageACL(r.Context(), w, r, ws, mem, parentPg) {
					writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Parent page not found.", false, nil)
					return
				}
			}
			if !s.canCreatePageInContainer(r.Context(), w, r, ws, mem, body.ParentPageID) {
				writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to create collections here.", false, nil)
				return
			}
		}
	}

	if strings.TrimSpace(body.CSV) == "" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "CSV payload is required.", false, []FieldError{{Field: "csv", Code: "required"}})
		return
	}

	res, err := s.dbViewSvc.ImportCollectionCSV(r.Context(), dbview.ImportCSVInput{
		WorkspaceID:  ws.ID,
		ParentPageID: body.ParentPageID,
		CollectionID: strings.TrimSpace(body.CollectionID),
		Title:        body.Title,
		ActorID:      p.UserID,
		CSVData:      []byte(body.CSV),
	})
	if err != nil {
		s.writeDBViewError(w, r, err, "Unable to import CSV.")
		return
	}

	s.invalidatePageRender(res.HostPage.ID)
	if strings.TrimSpace(body.CollectionID) == "" {
		s.publishTreeInv(r.Context(), ws.ID)
	}
	s.recordAudit(r.Context(), r, p.UserID, "user", "collection_import_csv", "collection", res.Collection.ID, "allow", ws.ID, map[string]any{"imported_rows": res.ImportedRows})

	status := http.StatusCreated
	if strings.TrimSpace(body.CollectionID) != "" {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{
		"collection":    res.Collection,
		"host_page":     res.HostPage,
		"created_props": res.CreatedProps,
		"imported_rows": res.ImportedRows,
		"skipped_rows":  res.SkippedRows,
		"row_errors":    res.RowErrors,
		"href":          fmt.Sprintf("/w/%s/p/%s", ws.Slug, res.HostPage.ID),
	})
}
