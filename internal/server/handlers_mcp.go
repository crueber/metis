package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/comment"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/mcpserver"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/search"
	"git.packden.us/crueber/metis/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	if !p.IsBearer && !p.IsStandalone && r.Method != http.MethodGet && r.Method != http.MethodHead {
		if !s.requireCSRF(w, r) {
			return
		}
	}
	if s.mcpHTTP == nil {
		writeProblem(w, r, http.StatusServiceUnavailable, "unavailable", "Service Unavailable", "MCP server not initialized.", true, nil)
		return
	}
	s.mcpHTTP.ServeHTTP(w, r)
}

type serverMCPBackend struct {
	s *Server
}

type bearerRoundTripper struct {
	token string
	base  http.RoundTripper
}

func (b bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	base := b.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func parseRemoteWorkspaceID(raw string) (connID, wsID string, ok bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "remote:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(raw, "remote:")
	cid, wid, found := strings.Cut(rest, ":")
	if !found || cid == "" || wid == "" {
		return "", "", false
	}
	return cid, wid, true
}

func forwardRemoteMCPTool[Out any](ctx context.Context, s *Server, userID, connID, toolName string, args map[string]any) (Out, error) {
	var zero Out
	rc, err := s.deps.Store.GetRemoteConnection(ctx, userID, connID)
	if errors.Is(err, store.ErrNotFound) {
		return zero, errors.New("remote connection not found")
	}
	if err != nil {
		return zero, err
	}
	normBase, err := validateRemoteServerURL(rc.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		return zero, fmt.Errorf("remote URL rejected: %w", err)
	}
	tok, err := s.ensureValidRemoteToken(ctx, rc)
	if err != nil || tok == "" {
		return zero, errors.New("missing or expired remote OAuth token")
	}

	httpClient := &http.Client{
		Timeout:   25 * time.Second,
		Transport: bearerRoundTripper{token: tok},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "metis-federation-proxy", Version: s.build}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             normBase + "/mcp",
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return zero, fmt.Errorf("connect remote mcp: %w", err)
	}
	defer func() { _ = session.Close() }()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      toolName,
		Arguments: args,
	})
	if err != nil {
		return zero, err
	}
	if res.IsError {
		if toolErr := res.GetError(); toolErr != nil {
			return zero, toolErr
		}
		return zero, errors.New("remote MCP tool failed")
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return zero, err
	}
	var out Out
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, err
	}
	return out, nil
}

func (b *serverMCPBackend) principal(ctx context.Context) (auth.Principal, error) {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok || p.UserID == "" {
		return auth.Principal{}, errors.New("authentication required")
	}
	return p, nil
}

func (b *serverMCPBackend) resolveWorkspace(ctx context.Context, wsID string) (auth.Principal, store.Workspace, store.Membership, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return auth.Principal{}, store.Workspace{}, store.Membership{}, err
	}
	wsID = strings.TrimSpace(wsID)
	if wsID == "" {
		return p, store.Workspace{}, store.Membership{}, errors.New("workspace_id is required")
	}
	ws, err := b.s.deps.Store.GetWorkspaceByID(ctx, wsID)
	if err != nil || ws.DeletedAt != nil {
		return p, store.Workspace{}, store.Membership{}, errors.New("workspace not found")
	}
	mem, err := b.s.deps.Store.GetWorkspaceMembership(ctx, ws.ID, p.UserID)
	if err != nil {
		return p, store.Workspace{}, store.Membership{}, errors.New("workspace not found")
	}
	return p, ws, mem, nil
}

func (b *serverMCPBackend) resolvePage(ctx context.Context, wsID, pageID string, action acl.Capability) (auth.Principal, store.Workspace, store.Membership, store.Page, error) {
	p, ws, mem, err := b.resolveWorkspace(ctx, wsID)
	if err != nil {
		return p, ws, mem, store.Page{}, err
	}
	pg, err := b.s.deps.Store.GetPageByID(ctx, ws.ID, strings.TrimSpace(pageID))
	if err != nil || pg.DeletedAt != nil {
		return p, ws, mem, store.Page{}, errors.New("page not found")
	}
	if !b.s.canViewPageACL(ctx, nil, nil, ws, mem, pg) {
		return p, ws, mem, store.Page{}, errors.New("page not found")
	}
	if action == acl.CapEditContent && (pg.ArchivedAt != nil || !b.s.canEditPageACL(ctx, nil, nil, ws, mem, pg)) {
		return p, ws, mem, store.Page{}, errors.New("permission denied: page edit access restricted")
	}
	if action != acl.CapView && !b.s.evaluatePageACL(ctx, nil, nil, ws, mem, pg, action).Allowed {
		return p, ws, mem, store.Page{}, errors.New("permission denied")
	}
	return p, ws, mem, pg, nil
}

func (b *serverMCPBackend) ListWorkspaces(ctx context.Context) (mcpserver.ListWorkspacesOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.ListWorkspacesOutput{}, err
	}
	localWS, err := b.s.deps.Store.ListUserWorkspaces(ctx, p.UserID)
	if err != nil {
		return mcpserver.ListWorkspacesOutput{}, err
	}
	out := mcpserver.ListWorkspacesOutput{
		Workspaces: make([]mcpserver.WorkspaceSummary, 0, len(localWS)),
	}
	for _, ws := range localWS {
		out.Workspaces = append(out.Workspaces, mcpserver.WorkspaceSummary{
			ID:   ws.ID,
			Name: ws.Name,
			Kind: ws.Kind,
		})
	}
	conns, err := b.s.deps.Store.ListRemoteConnections(ctx, p.UserID)
	if err == nil {
		for _, rc := range conns {
			remWS, perr := b.s.fetchRemoteWorkspaces(ctx, rc)
			if perr != nil {
				continue
			}
			for _, rws := range remWS {
				out.Workspaces = append(out.Workspaces, mcpserver.WorkspaceSummary{
					ID:       "remote:" + rc.ID + ":" + rws.ID,
					Name:     rc.Name + " / " + rws.Name,
					Kind:     rws.Kind,
					RemoteID: rc.ID,
				})
			}
		}
	}
	return out, nil
}

func (b *serverMCPBackend) ListPages(ctx context.Context, in mcpserver.ListPagesInput) (mcpserver.ListPagesOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.ListPagesOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		return forwardRemoteMCPTool[mcpserver.ListPagesOutput](ctx, b.s, p.UserID, cid, "metis_list_pages", map[string]any{
			"workspace_id": wid,
			"limit":        in.Limit,
		})
	}
	_, ws, mem, err := b.resolveWorkspace(ctx, in.WorkspaceID)
	if err != nil {
		return mcpserver.ListPagesOutput{}, err
	}
	pages, err := b.s.deps.Store.ListSidebarPages(ctx, ws.ID, p.UserID)
	if err != nil {
		return mcpserver.ListPagesOutput{}, err
	}
	limit := in.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := mcpserver.ListPagesOutput{Pages: make([]mcpserver.PageOutput, 0, min(limit, len(pages)))}
	for _, pg := range pages {
		if pg.DeletedAt != nil || !b.s.canViewPageACL(ctx, nil, nil, ws, mem, pg) {
			continue
		}
		out.Pages = append(out.Pages, mcpPageOutput(pg))
		if len(out.Pages) >= limit {
			break
		}
	}
	return out, nil
}

func (b *serverMCPBackend) GetPage(ctx context.Context, in mcpserver.GetPageInput) (mcpserver.PageOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.PageOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		return forwardRemoteMCPTool[mcpserver.PageOutput](ctx, b.s, p.UserID, cid, "metis_get_page", map[string]any{
			"workspace_id": wid,
			"page_id":      in.PageID,
		})
	}
	_, _, _, pg, err := b.resolvePage(ctx, in.WorkspaceID, in.PageID, acl.CapView)
	if err != nil {
		return mcpserver.PageOutput{}, err
	}
	return mcpPageOutput(pg), nil
}

func (b *serverMCPBackend) CreatePage(ctx context.Context, in mcpserver.CreatePageInput) (mcpserver.PageOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.PageOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		args := map[string]any{"workspace_id": wid, "title": in.Title}
		if in.ParentPageID != "" {
			args["parent_page_id"] = in.ParentPageID
		}
		if in.Icon != "" {
			args["icon"] = in.Icon
		}
		return forwardRemoteMCPTool[mcpserver.PageOutput](ctx, b.s, p.UserID, cid, "metis_create_page", args)
	}
	_, ws, mem, err := b.resolveWorkspace(ctx, in.WorkspaceID)
	if err != nil {
		return mcpserver.PageOutput{}, err
	}
	if role, _ := acl.NormalizeWorkspaceRole(mem.Role); role == acl.RoleGuest {
		return mcpserver.PageOutput{}, errors.New("permission denied: guests are view-only")
	}
	var parentPtr, iconPtr *string
	if strings.TrimSpace(in.ParentPageID) != "" {
		_, _, _, parentPg, perr := b.resolvePage(ctx, ws.ID, in.ParentPageID, acl.CapEditContent)
		if perr != nil {
			return mcpserver.PageOutput{}, perr
		}
		parentPtr = &parentPg.ID
	}
	if strings.TrimSpace(in.Icon) != "" {
		ic := strings.TrimSpace(in.Icon)
		iconPtr = &ic
	}
	pg, err := b.s.deps.Store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: parentPtr,
		Kind:         "doc",
		Title:        strings.TrimSpace(in.Title),
		Icon:         iconPtr,
		CreatedBy:    p.UserID,
	})
	if err != nil {
		return mcpserver.PageOutput{}, err
	}
	if b.s.deps.Audit != nil {
		_, _ = b.s.deps.Audit.Record(ctx, nil, audit.EventInput{
			WorkspaceID: ws.ID,
			ActorID:     p.UserID,
			ActorKind:   "user",
			Action:      "page_create",
			TargetType:  "page",
			TargetID:    pg.ID,
			Outcome:     "allow",
		})
	}
	return mcpPageOutput(pg), nil
}

func (b *serverMCPBackend) UpdatePage(ctx context.Context, in mcpserver.UpdatePageInput) (mcpserver.PageOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.PageOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		args := map[string]any{"workspace_id": wid, "page_id": in.PageID}
		if in.Title != "" {
			args["title"] = in.Title
		}
		if in.Icon != "" {
			args["icon"] = in.Icon
		}
		return forwardRemoteMCPTool[mcpserver.PageOutput](ctx, b.s, p.UserID, cid, "metis_update_page", args)
	}
	_, ws, _, pg, err := b.resolvePage(ctx, in.WorkspaceID, in.PageID, acl.CapEditContent)
	if err != nil {
		return mcpserver.PageOutput{}, err
	}
	now := b.s.nowFn().UTC()
	if strings.TrimSpace(in.Title) != "" {
		pg, err = b.s.deps.Store.RenamePage(ctx, ws.ID, pg.ID, strings.TrimSpace(in.Title), p.UserID, now)
		if err != nil {
			return mcpserver.PageOutput{}, err
		}
	}
	if strings.TrimSpace(in.Icon) != "" {
		ic := strings.TrimSpace(in.Icon)
		pg, err = b.s.deps.Store.UpdatePageIcon(ctx, ws.ID, pg.ID, &ic, p.UserID, now)
		if err != nil {
			return mcpserver.PageOutput{}, err
		}
	}
	b.s.invalidatePageRender(pg.ID)
	return mcpPageOutput(pg), nil
}

func (b *serverMCPBackend) DeletePage(ctx context.Context, in mcpserver.PageRefInput) (mcpserver.StatusOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.StatusOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		return forwardRemoteMCPTool[mcpserver.StatusOutput](ctx, b.s, p.UserID, cid, "metis_delete_page", map[string]any{
			"workspace_id": wid,
			"page_id":      in.PageID,
		})
	}
	_, ws, _, pg, err := b.resolvePage(ctx, in.WorkspaceID, in.PageID, acl.CapEditContent)
	if err != nil {
		return mcpserver.StatusOutput{}, err
	}
	if err := b.s.deps.Store.DeletePageSoft(ctx, ws.ID, pg.ID, p.UserID, b.s.nowFn().UTC()); err != nil {
		return mcpserver.StatusOutput{}, err
	}
	b.s.invalidatePageRender(pg.ID)
	return mcpserver.StatusOutput{OK: true}, nil
}

func (b *serverMCPBackend) Search(ctx context.Context, in mcpserver.SearchInput) (mcpserver.SearchOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.SearchOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		return forwardRemoteMCPTool[mcpserver.SearchOutput](ctx, b.s, p.UserID, cid, "metis_search", map[string]any{
			"workspace_id": wid,
			"query":        in.Query,
			"limit":        in.Limit,
		})
	}
	_, ws, mem, err := b.resolveWorkspace(ctx, in.WorkspaceID)
	if err != nil {
		return mcpserver.SearchOutput{}, err
	}
	limit := in.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	res, err := b.s.searchSvc.Search(ctx, search.Query{
		WorkspaceID: ws.ID,
		Q:           strings.TrimSpace(in.Query),
		Limit:       limit,
	}, func(pageID string) bool {
		pg, perr := b.s.deps.Store.GetPageByID(ctx, ws.ID, pageID)
		return perr == nil && pg.DeletedAt == nil && b.s.canViewPageACL(ctx, nil, nil, ws, mem, pg)
	})
	if err != nil {
		return mcpserver.SearchOutput{}, err
	}
	out := mcpserver.SearchOutput{Hits: make([]mcpserver.SearchHit, 0, len(res.Hits))}
	for _, h := range res.Hits {
		out.Hits = append(out.Hits, mcpserver.SearchHit{
			PageID:  h.PageID,
			BlockID: h.BlockID,
			Title:   h.Title,
			Snippet: h.Snippet,
		})
	}
	return out, nil
}

func (b *serverMCPBackend) ListBlocks(ctx context.Context, in mcpserver.ListBlocksInput) (mcpserver.ListBlocksOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.ListBlocksOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		return forwardRemoteMCPTool[mcpserver.ListBlocksOutput](ctx, b.s, p.UserID, cid, "metis_list_blocks", map[string]any{
			"workspace_id": wid,
			"page_id":      in.PageID,
		})
	}
	_, _, _, pg, err := b.resolvePage(ctx, in.WorkspaceID, in.PageID, acl.CapView)
	if err != nil {
		return mcpserver.ListBlocksOutput{}, err
	}
	blocks, err := b.s.deps.Store.ListLiveBlocksByPage(ctx, pg.ID)
	if err != nil {
		return mcpserver.ListBlocksOutput{}, err
	}
	out := mcpserver.ListBlocksOutput{Blocks: make([]mcpserver.BlockRecord, 0, len(blocks))}
	for _, blk := range blocks {
		out.Blocks = append(out.Blocks, mcpBlockRecord(blk))
	}
	return out, nil
}

func (b *serverMCPBackend) CreateBlock(ctx context.Context, in mcpserver.BlockInput) (mcpserver.BlockOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.BlockOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		args := map[string]any{"workspace_id": wid, "page_id": in.PageID, "type": in.Type, "props": in.Props}
		if in.ParentID != "" {
			args["parent_id"] = in.ParentID
		}
		if in.AfterID != "" {
			args["after_id"] = in.AfterID
		}
		return forwardRemoteMCPTool[mcpserver.BlockOutput](ctx, b.s, p.UserID, cid, "metis_create_block", args)
	}
	_, ws, _, pg, err := b.resolvePage(ctx, in.WorkspaceID, in.PageID, acl.CapEditContent)
	if err != nil {
		return mcpserver.BlockOutput{}, err
	}
	propsMap := in.Props
	if propsMap == nil {
		propsMap = map[string]any{}
	}
	propsRaw, err := json.Marshal(propsMap)
	if err != nil {
		return mcpserver.BlockOutput{}, err
	}
	blockID := ids.New()
	var parentPtr, afterPtr *string
	if strings.TrimSpace(in.ParentID) != "" {
		v := strings.TrimSpace(in.ParentID)
		parentPtr = &v
	}
	if strings.TrimSpace(in.AfterID) != "" {
		v := strings.TrimSpace(in.AfterID)
		afterPtr = &v
	}
	resp, err := b.s.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		ActorID:     p.UserID,
		BaseVersion: int64(pg.Version),
		Ops: []page.Op{{
			OpID:     ids.New(),
			Kind:     "insert",
			BlockID:  blockID,
			ParentID: parentPtr,
			AfterID:  afterPtr,
			Type:     strings.TrimSpace(in.Type),
			Props:    propsRaw,
		}},
	})
	if err != nil {
		return mcpserver.BlockOutput{}, err
	}
	if len(resp.Rejected) > 0 {
		return mcpserver.BlockOutput{}, errors.New(resp.Rejected[0].Message)
	}
	b.s.invalidatePageRender(pg.ID)
	blks, err := b.s.deps.Store.GetBlocksByIDs(ctx, pg.ID, []string{blockID})
	if err != nil || len(blks) == 0 {
		return mcpserver.BlockOutput{Block: mcpserver.BlockRecord{ID: blockID, PageID: pg.ID, Type: in.Type, Props: propsMap}}, nil
	}
	return mcpserver.BlockOutput{Block: mcpBlockRecord(blks[0])}, nil
}

func (b *serverMCPBackend) UpdateBlock(ctx context.Context, in mcpserver.BlockUpdateInput) (mcpserver.BlockOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.BlockOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		args := map[string]any{"workspace_id": wid, "page_id": in.PageID, "block_id": in.BlockID, "props": in.Props}
		if in.Type != "" {
			args["type"] = in.Type
		}
		return forwardRemoteMCPTool[mcpserver.BlockOutput](ctx, b.s, p.UserID, cid, "metis_update_block", args)
	}
	_, ws, _, pg, err := b.resolvePage(ctx, in.WorkspaceID, in.PageID, acl.CapEditContent)
	if err != nil {
		return mcpserver.BlockOutput{}, err
	}
	blks, err := b.s.deps.Store.GetBlocksByIDs(ctx, pg.ID, []string{strings.TrimSpace(in.BlockID)})
	if err != nil || len(blks) == 0 || blks[0].DeletedAt != nil {
		return mcpserver.BlockOutput{}, errors.New("block not found")
	}
	blk := blks[0]

	const leaseField = "text"
	var mcpConnID, leaseID string
	var ops []page.Op
	nextType := strings.TrimSpace(in.Type)
	if nextType != "" && nextType != blk.Type {
		ops = append(ops, page.Op{
			OpID:         ids.New(),
			Kind:         "convert",
			BlockID:      blk.ID,
			BlockVersion: blk.Version,
			Type:         nextType,
		})
	}
	if in.Props != nil {
		_, hasText := in.Props["text"]
		_, hasCode := in.Props["code"]
		if (hasText || hasCode) && b.s.pageSvc.Leases() != nil && !b.s.pageSvc.Leases().Disabled() {
			mcpConnID = "mcp:" + ids.New()
			lease, lerr := b.s.pageSvc.Leases().AcquireOrRenew(ctx, ws.ID, pg.ID, blk.ID, leaseField, p.UserID, p.DisplayName, mcpConnID)
			if lerr != nil {
				if errors.Is(lerr, page.ErrLeaseHeld) {
					return mcpserver.BlockOutput{}, fmt.Errorf("block locked: %w", lerr)
				}
				return mcpserver.BlockOutput{}, lerr
			}
			leaseID = lease.ID
			defer func() {
				_, _ = b.s.pageSvc.Leases().ReleaseLease(context.Background(), pg.ID, blk.ID, leaseField, p.UserID, mcpConnID, leaseID)
			}()
		}
		patchRaw, merr := json.Marshal(in.Props)
		if merr != nil {
			return mcpserver.BlockOutput{}, merr
		}
		ver := blk.Version
		if len(ops) > 0 {
			ver++
		}
		ops = append(ops, page.Op{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      blk.ID,
			BlockVersion: ver,
			Field:        leaseField,
			LeaseID:      leaseID,
			Patch:        patchRaw,
		})
	}
	if len(ops) == 0 {
		return mcpserver.BlockOutput{Block: mcpBlockRecord(blk)}, nil
	}
	resp, err := b.s.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		ActorID:     p.UserID,
		BaseVersion: int64(pg.Version),
		ConnID:      mcpConnID,
		Ops:         ops,
	})
	if err != nil {
		return mcpserver.BlockOutput{}, err
	}
	if len(resp.Rejected) > 0 {
		return mcpserver.BlockOutput{}, errors.New(resp.Rejected[0].Message)
	}
	b.s.invalidatePageRender(pg.ID)
	updated, err := b.s.deps.Store.GetBlocksByIDs(ctx, pg.ID, []string{blk.ID})
	if err != nil || len(updated) == 0 {
		return mcpserver.BlockOutput{}, errors.New("updated block unavailable")
	}
	return mcpserver.BlockOutput{Block: mcpBlockRecord(updated[0])}, nil
}

func (b *serverMCPBackend) DeleteBlock(ctx context.Context, in mcpserver.BlockRefInput) (mcpserver.StatusOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.StatusOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		return forwardRemoteMCPTool[mcpserver.StatusOutput](ctx, b.s, p.UserID, cid, "metis_delete_block", map[string]any{
			"workspace_id": wid,
			"page_id":      in.PageID,
			"block_id":     in.BlockID,
		})
	}
	_, ws, _, pg, err := b.resolvePage(ctx, in.WorkspaceID, in.PageID, acl.CapEditContent)
	if err != nil {
		return mcpserver.StatusOutput{}, err
	}
	blks, err := b.s.deps.Store.GetBlocksByIDs(ctx, pg.ID, []string{strings.TrimSpace(in.BlockID)})
	if err != nil || len(blks) == 0 || blks[0].DeletedAt != nil {
		return mcpserver.StatusOutput{}, errors.New("block not found")
	}
	resp, err := b.s.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		ActorID:     p.UserID,
		BaseVersion: int64(pg.Version),
		Ops: []page.Op{{
			OpID:         ids.New(),
			Kind:         "delete",
			BlockID:      blks[0].ID,
			BlockVersion: blks[0].Version,
			Mode:         "subtree",
		}},
	})
	if err != nil {
		return mcpserver.StatusOutput{}, err
	}
	if len(resp.Rejected) > 0 {
		return mcpserver.StatusOutput{}, errors.New(resp.Rejected[0].Message)
	}
	b.s.invalidatePageRender(pg.ID)
	return mcpserver.StatusOutput{OK: true}, nil
}

func (b *serverMCPBackend) UploadAttachment(ctx context.Context, in mcpserver.UploadAttachmentInput) (mcpserver.AttachmentOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.AttachmentOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		return forwardRemoteMCPTool[mcpserver.AttachmentOutput](ctx, b.s, p.UserID, cid, "metis_upload_attachment", map[string]any{
			"workspace_id":   wid,
			"page_id":        in.PageID,
			"filename":       in.Filename,
			"mime_type":      in.MimeType,
			"content_base64": in.ContentBase64,
		})
	}
	_, ws, _, pg, err := b.resolvePage(ctx, in.WorkspaceID, in.PageID, acl.CapEditContent)
	if err != nil {
		return mcpserver.AttachmentOutput{}, err
	}
	if b.s.blobSvc == nil {
		return mcpserver.AttachmentOutput{}, errors.New("attachment storage not configured")
	}
	rawBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.ContentBase64))
	if err != nil {
		return mcpserver.AttachmentOutput{}, fmt.Errorf("invalid base64 content: %w", err)
	}
	if int64(len(rawBytes)) > blob.DefaultMaxFileBytes {
		return mcpserver.AttachmentOutput{}, errors.New("attachment exceeds 25 MiB limit")
	}
	rec, err := b.s.blobSvc.Upload(ctx, blob.UploadInput{
		WorkspaceID:  ws.ID,
		PageID:       &pg.ID,
		UploaderID:   p.UserID,
		Filename:     strings.TrimSpace(in.Filename),
		DeclaredMIME: strings.TrimSpace(in.MimeType),
		Body:         bytes.NewReader(rawBytes),
	})
	if err != nil {
		return mcpserver.AttachmentOutput{}, err
	}
	return mcpserver.AttachmentOutput{
		FileID:   rec.ID,
		URL:      "/api/v1/files/" + rec.ID,
		Filename: rec.Name,
		MimeType: rec.MIME,
		Size:     rec.SizeBytes,
	}, nil
}

func (b *serverMCPBackend) ListDatabases(ctx context.Context, in mcpserver.ListDatabasesInput) (mcpserver.ListDatabasesOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.ListDatabasesOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		return forwardRemoteMCPTool[mcpserver.ListDatabasesOutput](ctx, b.s, p.UserID, cid, "metis_list_databases", map[string]any{
			"workspace_id": wid,
		})
	}
	_, ws, mem, err := b.resolveWorkspace(ctx, in.WorkspaceID)
	if err != nil {
		return mcpserver.ListDatabasesOutput{}, err
	}
	colls, err := b.s.deps.Store.ListCollections(ctx, ws.ID)
	if err != nil {
		return mcpserver.ListDatabasesOutput{}, err
	}
	out := mcpserver.ListDatabasesOutput{Databases: make([]mcpserver.DatabaseSummary, 0, len(colls))}
	for _, c := range colls {
		if c.DeletedAt != nil {
			continue
		}
		pg, perr := b.s.deps.Store.GetPageByID(ctx, ws.ID, c.PageID)
		if perr != nil || pg.DeletedAt != nil || !b.s.canViewPageACL(ctx, nil, nil, ws, mem, pg) {
			continue
		}
		out.Databases = append(out.Databases, mcpserver.DatabaseSummary{
			ID:     c.ID,
			PageID: c.PageID,
			Name:   c.Name,
			Slug:   pg.Slug,
		})
	}
	return out, nil
}

func (b *serverMCPBackend) QueryDatabase(ctx context.Context, in mcpserver.QueryDatabaseInput) (mcpserver.QueryDatabaseOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.QueryDatabaseOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		args := map[string]any{"workspace_id": wid, "collection_id": in.CollectionID}
		if in.ViewID != "" {
			args["view_id"] = in.ViewID
		}
		if in.Limit > 0 {
			args["limit"] = in.Limit
		}
		if strings.TrimSpace(in.Cursor) != "" {
			args["cursor"] = strings.TrimSpace(in.Cursor)
		}
		return forwardRemoteMCPTool[mcpserver.QueryDatabaseOutput](ctx, b.s, p.UserID, cid, "metis_query_database", args)
	}
	_, ws, mem, err := b.resolveWorkspace(ctx, in.WorkspaceID)
	if err != nil {
		return mcpserver.QueryDatabaseOutput{}, err
	}
	coll, err := b.s.dbViewSvc.GetCollection(ctx, ws.ID, strings.TrimSpace(in.CollectionID))
	if err != nil || coll.DeletedAt != nil {
		return mcpserver.QueryDatabaseOutput{}, errors.New("database collection not found")
	}
	hostPg, err := b.s.deps.Store.GetPageByID(ctx, ws.ID, coll.PageID)
	if err != nil || hostPg.DeletedAt != nil || !b.s.canViewPageACL(ctx, nil, nil, ws, mem, hostPg) {
		return mcpserver.QueryDatabaseOutput{}, errors.New("database collection not found")
	}

	limit := in.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}

	aclCtx := ctx
	if bundle, berr := b.s.deps.Store.ResolveWorkspaceBundle(ctx, p.UserID, ws.Slug); berr == nil {
		pageByID := make(map[string]store.Page, len(bundle.SidebarPages))
		for _, sp := range bundle.SidebarPages {
			pageByID[sp.ID] = sp
		}
		snap := bundle.ACLSnapshot
		aclCtx = withACLBatchContext(ctx, &snap, pageByID)
	}

	proj, err := b.s.dbViewSvc.ProjectView(aclCtx, dbview.ProjectViewInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		ViewID:       strings.TrimSpace(in.ViewID),
		ViewerUserID: p.UserID,
		Limit:        limit,
		Cursor:       strings.TrimSpace(in.Cursor),
		CanViewRow: func(rp store.Page) bool {
			return rp.DeletedAt == nil && b.s.canViewPageACL(aclCtx, nil, nil, ws, mem, rp)
		},
	})
	if err != nil {
		return mcpserver.QueryDatabaseOutput{}, err
	}
	props := make([]mcpserver.DatabaseProperty, 0, len(proj.Properties))
	for _, pr := range proj.Properties {
		props = append(props, mcpserver.DatabaseProperty{ID: pr.ID, Name: pr.Name, Type: pr.Type})
	}
	rows := make([]mcpserver.DatabaseRowSummary, 0, len(proj.Rows))
	for _, r := range proj.Rows {
		vals := make(map[string]any, len(r.Cells))
		for k, c := range r.Cells {
			vals[k] = c.Display
		}
		rows = append(rows, mcpserver.DatabaseRowSummary{PageID: r.PageID, Title: r.Title, Values: vals})
	}
	return mcpserver.QueryDatabaseOutput{
		Collection: mcpserver.DatabaseSummary{ID: coll.ID, PageID: coll.PageID, Name: coll.Name, Slug: hostPg.Slug},
		Properties: props,
		TotalCount: proj.TotalCount,
		Rows:       rows,
		HasMore:    proj.HasMore,
		NextCursor: proj.NextCursor,
	}, nil
}

func (b *serverMCPBackend) AddDatabaseRow(ctx context.Context, in mcpserver.AddDatabaseRowInput) (mcpserver.DatabaseRowOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.DatabaseRowOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		args := map[string]any{"workspace_id": wid, "collection_id": in.CollectionID, "title": in.Title}
		if in.Values != nil {
			args["values"] = in.Values
		}
		return forwardRemoteMCPTool[mcpserver.DatabaseRowOutput](ctx, b.s, p.UserID, cid, "metis_add_database_row", args)
	}
	_, ws, _, err := b.resolveWorkspace(ctx, in.WorkspaceID)
	if err != nil {
		return mcpserver.DatabaseRowOutput{}, err
	}
	coll, err := b.s.dbViewSvc.GetCollection(ctx, ws.ID, strings.TrimSpace(in.CollectionID))
	if err != nil || coll.DeletedAt != nil {
		return mcpserver.DatabaseRowOutput{}, errors.New("database collection not found")
	}
	_, _, _, _, err = b.resolvePage(ctx, ws.ID, coll.PageID, acl.CapEditContent)
	if err != nil {
		return mcpserver.DatabaseRowOutput{}, err
	}
	initVals := make(map[string]json.RawMessage, len(in.Values))
	for k, v := range in.Values {
		raw, merr := json.Marshal(v)
		if merr != nil {
			return mcpserver.DatabaseRowOutput{}, merr
		}
		initVals[k] = raw
	}
	row, err := b.s.dbViewSvc.CreateRow(ctx, dbview.CreateRowInput{
		WorkspaceID:   ws.ID,
		CollectionID:  coll.ID,
		Title:         strings.TrimSpace(in.Title),
		ActorID:       p.UserID,
		InitialValues: initVals,
	})
	if err != nil {
		return mcpserver.DatabaseRowOutput{}, err
	}
	return mcpserver.DatabaseRowOutput{
		CollectionID: coll.ID,
		RowPageID:    row.Page.ID,
		Title:        in.Title,
		Values:       in.Values,
	}, nil
}

func (b *serverMCPBackend) UpdateDatabaseRow(ctx context.Context, in mcpserver.UpdateDatabaseRowInput) (mcpserver.DatabaseRowOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.DatabaseRowOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		args := map[string]any{
			"workspace_id":  wid,
			"collection_id": in.CollectionID,
			"row_page_id":   in.RowPageID,
		}
		if in.Title != nil {
			args["title"] = *in.Title
		}
		if in.Values != nil {
			args["values"] = in.Values
		}
		return forwardRemoteMCPTool[mcpserver.DatabaseRowOutput](ctx, b.s, p.UserID, cid, "metis_update_database_row", args)
	}
	_, ws, mem, err := b.resolveWorkspace(ctx, in.WorkspaceID)
	if err != nil {
		return mcpserver.DatabaseRowOutput{}, err
	}
	coll, err := b.s.dbViewSvc.GetCollection(ctx, ws.ID, strings.TrimSpace(in.CollectionID))
	if err != nil || coll.DeletedAt != nil {
		return mcpserver.DatabaseRowOutput{}, errors.New("database collection not found")
	}
	hostPg, err := b.s.deps.Store.GetPageByID(ctx, ws.ID, coll.PageID)
	if err != nil || hostPg.DeletedAt != nil || !b.s.canViewPageACL(ctx, nil, nil, ws, mem, hostPg) {
		return mcpserver.DatabaseRowOutput{}, errors.New("database collection not found")
	}
	_, _, _, rowPg, err := b.resolvePage(ctx, ws.ID, in.RowPageID, acl.CapEditContent)
	if err != nil {
		return mcpserver.DatabaseRowOutput{}, err
	}
	if rowPg.Kind != "row" || rowPg.CollectionID == nil || *rowPg.CollectionID != coll.ID {
		return mcpserver.DatabaseRowOutput{}, errors.New("database row not found")
	}
	if in.Title == nil && len(in.Values) == 0 {
		return mcpserver.DatabaseRowOutput{}, errors.New("title or values is required")
	}
	if in.Title != nil && strings.TrimSpace(*in.Title) == "" {
		return mcpserver.DatabaseRowOutput{}, errors.New("row title cannot be empty")
	}

	var outValues map[string]any
	if len(in.Values) > 0 {
		schemaProps, lerr := b.s.dbViewSvc.ListProperties(ctx, ws.ID, coll.ID)
		if lerr != nil {
			return mcpserver.DatabaseRowOutput{}, lerr
		}
		propByID := make(map[string]string, len(schemaProps))
		propByName := make(map[string]string, len(schemaProps))
		for _, sp := range schemaProps {
			propByID[sp.ID] = sp.ID
			propByName[strings.ToLower(strings.TrimSpace(sp.Name))] = sp.ID
		}
		keys := make([]string, 0, len(in.Values))
		for k := range in.Values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		patches := make([]dbview.CellPatch, 0, len(keys))
		for _, k := range keys {
			pid := k
			if matched, ok := propByID[k]; ok {
				pid = matched
			} else if matched, ok := propByName[strings.ToLower(strings.TrimSpace(k))]; ok {
				pid = matched
			}
			raw, merr := json.Marshal(in.Values[k])
			if merr != nil {
				return mcpserver.DatabaseRowOutput{}, merr
			}
			patches = append(patches, dbview.CellPatch{
				PropertyID: pid,
				Value:      raw,
			})
		}
		_, cells, serr := b.s.dbViewSvc.SetRowValues(ctx, dbview.SetRowValuesInput{
			WorkspaceID: ws.ID,
			RowPageID:   rowPg.ID,
			ActorID:     p.UserID,
			Patches:     patches,
		})
		if serr != nil {
			return mcpserver.DatabaseRowOutput{}, serr
		}
		outValues = make(map[string]any, len(cells))
		for pid, cell := range cells {
			var decoded any
			if json.Unmarshal([]byte(cell.Value), &decoded) == nil {
				outValues[pid] = decoded
			} else {
				outValues[pid] = cell.Value
			}
		}
		if refreshed, rerr := b.s.deps.Store.GetPageByID(ctx, ws.ID, rowPg.ID); rerr == nil {
			rowPg = refreshed
		}
	}

	if in.Title != nil {
		rowPg, err = b.s.deps.Store.RenamePage(ctx, ws.ID, rowPg.ID, strings.TrimSpace(*in.Title), p.UserID, b.s.nowFn().UTC())
		if err != nil {
			return mcpserver.DatabaseRowOutput{}, err
		}
	}

	b.s.invalidatePageRender(rowPg.ID)
	b.s.invalidatePageRender(coll.PageID)
	return mcpserver.DatabaseRowOutput{
		CollectionID: coll.ID,
		RowPageID:    rowPg.ID,
		Title:        rowPg.Title,
		Values:       outValues,
	}, nil
}

func (b *serverMCPBackend) ListComments(ctx context.Context, in mcpserver.ListCommentsInput) (mcpserver.ListCommentsOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.ListCommentsOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		return forwardRemoteMCPTool[mcpserver.ListCommentsOutput](ctx, b.s, p.UserID, cid, "metis_list_comments", map[string]any{
			"workspace_id": wid,
			"page_id":      in.PageID,
		})
	}
	_, ws, _, pg, err := b.resolvePage(ctx, in.WorkspaceID, in.PageID, acl.CapView)
	if err != nil {
		return mcpserver.ListCommentsOutput{}, err
	}
	res, err := b.s.commentSvc.ListThreads(ctx, ws.ID, pg.ID, "", 50)
	if err != nil {
		return mcpserver.ListCommentsOutput{}, err
	}
	out := mcpserver.ListCommentsOutput{Threads: make([]mcpserver.CommentThreadSummary, 0, len(res.Threads))}
	for _, th := range res.Threads {
		blkID := ""
		if th.BlockID != nil {
			blkID = *th.BlockID
		}
		items := make([]mcpserver.CommentItem, 0, len(th.Comments))
		for _, c := range th.Comments {
			if c.IsDeleted {
				continue
			}
			items = append(items, mcpserver.CommentItem{ID: c.ID, AuthorID: c.AuthorID, Body: c.BodyText})
		}
		out.Threads = append(out.Threads, mcpserver.CommentThreadSummary{
			ID:       th.ID,
			BlockID:  blkID,
			Status:   th.Status,
			Comments: items,
		})
	}
	return out, nil
}

func (b *serverMCPBackend) AddComment(ctx context.Context, in mcpserver.CommentInput) (mcpserver.CommentOutput, error) {
	p, err := b.principal(ctx)
	if err != nil {
		return mcpserver.CommentOutput{}, err
	}
	if cid, wid, ok := parseRemoteWorkspaceID(in.WorkspaceID); ok {
		args := map[string]any{
			"workspace_id": wid,
			"page_id":      in.PageID,
			"block_id":     in.BlockID,
			"body":         in.Body,
		}
		if in.ThreadID != "" {
			args["thread_id"] = in.ThreadID
		}
		return forwardRemoteMCPTool[mcpserver.CommentOutput](ctx, b.s, p.UserID, cid, "metis_add_comment", args)
	}
	_, ws, _, pg, err := b.resolvePage(ctx, in.WorkspaceID, in.PageID, acl.CapComment)
	if err != nil {
		return mcpserver.CommentOutput{}, err
	}
	if strings.TrimSpace(in.ThreadID) != "" {
		c, _, rerr := b.s.commentSvc.Reply(ctx, comment.ReplyInput{
			WorkspaceID: ws.ID,
			ThreadID:    strings.TrimSpace(in.ThreadID),
			PageID:      pg.ID,
			AuthorID:    p.UserID,
			RawText:     in.Body,
		})
		if rerr != nil {
			return mcpserver.CommentOutput{}, rerr
		}
		return mcpserver.CommentOutput{ID: c.ID, ThreadID: c.ThreadID, BlockID: in.BlockID, Body: c.BodyText}, nil
	}
	var blkPtr *string
	if strings.TrimSpace(in.BlockID) != "" {
		v := strings.TrimSpace(in.BlockID)
		blkPtr = &v
	}
	th, cerr := b.s.commentSvc.CreateThread(ctx, comment.CreateThreadInput{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		BlockID:     blkPtr,
		RawText:     in.Body,
		AuthorID:    p.UserID,
	})
	if cerr != nil {
		return mcpserver.CommentOutput{}, cerr
	}
	cmtID := th.ID
	if len(th.Comments) > 0 {
		cmtID = th.Comments[0].ID
	}
	return mcpserver.CommentOutput{ID: cmtID, ThreadID: th.ID, BlockID: in.BlockID, Body: in.Body}, nil
}

func mcpPageOutput(pg store.Page) mcpserver.PageOutput {
	parentID := ""
	if pg.ParentPageID != nil {
		parentID = *pg.ParentPageID
	}
	icon := ""
	if pg.Icon != nil {
		icon = *pg.Icon
	}
	return mcpserver.PageOutput{
		ID:              pg.ID,
		WorkspaceID:     pg.WorkspaceID,
		ParentPageID:    parentID,
		Title:           pg.Title,
		Icon:            icon,
		EditProtected:   pg.EditProtected,
		ProtectManagers: pg.ProtectManagers,
	}
}

func mcpBlockRecord(blk store.Block) mcpserver.BlockRecord {
	parentID := ""
	if blk.ParentBlockID != nil {
		parentID = *blk.ParentBlockID
	}
	props := map[string]any{}
	if strings.TrimSpace(blk.Props) != "" {
		_ = json.Unmarshal([]byte(blk.Props), &props)
	}
	return mcpserver.BlockRecord{
		ID:       blk.ID,
		PageID:   blk.PageID,
		ParentID: parentID,
		Type:     blk.Type,
		OrderKey: blk.OrderKey,
		Props:    props,
	}
}
