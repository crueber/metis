package mcpserver

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeBackend struct{}

func (f *fakeBackend) ListWorkspaces(context.Context) (ListWorkspacesOutput, error) {
	return ListWorkspacesOutput{Workspaces: []WorkspaceSummary{{ID: "ws-1", Name: "Local", Kind: "private"}}}, nil
}

func (f *fakeBackend) ListPages(_ context.Context, in ListPagesInput) (ListPagesOutput, error) {
	return ListPagesOutput{Pages: []PageOutput{{ID: "pg-1", WorkspaceID: in.WorkspaceID, Title: "Architecture"}}}, nil
}

func (f *fakeBackend) GetPage(_ context.Context, in GetPageInput) (PageOutput, error) {
	return PageOutput{ID: in.PageID, WorkspaceID: in.WorkspaceID, Title: "Architecture"}, nil
}

func (f *fakeBackend) CreatePage(_ context.Context, in CreatePageInput) (PageOutput, error) {
	return PageOutput{ID: "pg-new", WorkspaceID: in.WorkspaceID, Title: in.Title, Icon: in.Icon}, nil
}

func (f *fakeBackend) UpdatePage(_ context.Context, in UpdatePageInput) (PageOutput, error) {
	return PageOutput{ID: in.PageID, WorkspaceID: in.WorkspaceID, Title: in.Title, Icon: in.Icon}, nil
}

func (f *fakeBackend) DeletePage(context.Context, PageRefInput) (StatusOutput, error) {
	return StatusOutput{OK: true}, nil
}

func (f *fakeBackend) Search(_ context.Context, in SearchInput) (SearchOutput, error) {
	return SearchOutput{Hits: []SearchHit{{PageID: "pg-1", Title: "Match: " + in.Query}}}, nil
}

func (f *fakeBackend) ListBlocks(_ context.Context, in ListBlocksInput) (ListBlocksOutput, error) {
	return ListBlocksOutput{Blocks: []BlockRecord{{ID: "blk-1", PageID: in.PageID, Type: "diagram", Props: map[string]any{"source": "a->b"}}}}, nil
}

func (f *fakeBackend) CreateBlock(_ context.Context, in BlockInput) (BlockOutput, error) {
	return BlockOutput{Block: BlockRecord{ID: "blk-new", PageID: in.PageID, Type: in.Type, Props: in.Props}}, nil
}

func (f *fakeBackend) UpdateBlock(_ context.Context, in BlockUpdateInput) (BlockOutput, error) {
	return BlockOutput{Block: BlockRecord{ID: in.BlockID, PageID: in.PageID, Type: in.Type, Props: in.Props}}, nil
}

func (f *fakeBackend) DeleteBlock(context.Context, BlockRefInput) (StatusOutput, error) {
	return StatusOutput{OK: true}, nil
}

func (f *fakeBackend) UploadAttachment(_ context.Context, in UploadAttachmentInput) (AttachmentOutput, error) {
	return AttachmentOutput{
		FileID:   "file-1",
		URL:      "/api/v1/files/file-1",
		Filename: in.Filename,
		MimeType: in.MimeType,
		Size:     int64(len(in.ContentBase64)),
	}, nil
}

func (f *fakeBackend) ListDatabases(_ context.Context, _ ListDatabasesInput) (ListDatabasesOutput, error) {
	return ListDatabasesOutput{Databases: []DatabaseSummary{{ID: "db-1", PageID: "pg-db", Name: "Tasks", Slug: "tasks"}}}, nil
}

func (f *fakeBackend) QueryDatabase(_ context.Context, in QueryDatabaseInput) (QueryDatabaseOutput, error) {
	return QueryDatabaseOutput{
		Collection: DatabaseSummary{ID: in.CollectionID, PageID: "pg-db", Name: "Tasks", Slug: "tasks"},
		Properties: []DatabaseProperty{{ID: "prop-1", Name: "Status", Type: "select"}},
		Rows:       []DatabaseRowSummary{{PageID: "row-1", Title: "Ship MCP", Values: map[string]any{"prop-1": "Done"}}},
	}, nil
}

func (f *fakeBackend) AddDatabaseRow(_ context.Context, in AddDatabaseRowInput) (DatabaseRowOutput, error) {
	return DatabaseRowOutput{CollectionID: in.CollectionID, RowPageID: "row-new", Title: in.Title, Values: in.Values}, nil
}

func (f *fakeBackend) ListComments(_ context.Context, _ ListCommentsInput) (ListCommentsOutput, error) {
	return ListCommentsOutput{Threads: []CommentThreadSummary{{ID: "thr-1", BlockID: "blk-1", Status: "open"}}}, nil
}

func (f *fakeBackend) AddComment(_ context.Context, in CommentInput) (CommentOutput, error) {
	return CommentOutput{ID: "cmt-1", ThreadID: "thr-1", BlockID: in.BlockID, Body: in.Body}, nil
}

func TestNewRequiresBackend(t *testing.T) {
	if _, err := New(nil, Config{}); !errors.Is(err, ErrBackendRequired) {
		t.Fatalf("expected ErrBackendRequired, got %v", err)
	}
}

func TestMCPToolsAndBoundary(t *testing.T) {
	srv, err := New(&fakeBackend{}, Config{Version: "0.1.0-test"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if srv.MCPServer() == nil {
		t.Fatal("expected non-nil MCPServer")
	}

	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	go func() {
		_ = srv.MCPServer().Run(ctx, st)
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer session.Close()

	toolsResp, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	seen := map[string]bool{}
	for _, tool := range toolsResp.Tools {
		seen[tool.Name] = true
		if strings.Contains(tool.Name, "member") || strings.Contains(tool.Name, "workspace") && tool.Name != "metis_list_workspaces" {
			t.Fatalf("disallowed management tool registered: %s", tool.Name)
		}
	}
	wantTools := []string{
		"metis_list_workspaces",
		"metis_list_pages",
		"metis_get_page",
		"metis_create_page",
		"metis_update_page",
		"metis_delete_page",
		"metis_search",
		"metis_list_blocks",
		"metis_create_block",
		"metis_update_block",
		"metis_delete_block",
		"metis_upload_attachment",
		"metis_list_databases",
		"metis_query_database",
		"metis_add_database_row",
		"metis_list_comments",
		"metis_add_comment",
	}
	for _, want := range wantTools {
		if !seen[want] {
			t.Fatalf("missing expected MCP tool %q", want)
		}
	}

	calls := []struct {
		name string
		args map[string]any
	}{
		{"metis_list_workspaces", map[string]any{}},
		{"metis_list_pages", map[string]any{"workspace_id": "ws-1", "limit": 10}},
		{"metis_get_page", map[string]any{"workspace_id": "ws-1", "page_id": "pg-1"}},
		{"metis_create_page", map[string]any{"workspace_id": "ws-1", "title": "Spec"}},
		{"metis_update_page", map[string]any{"workspace_id": "ws-1", "page_id": "pg-1", "title": "Spec v2"}},
		{"metis_search", map[string]any{"workspace_id": "ws-1", "query": "diagrams"}},
		{"metis_list_blocks", map[string]any{"workspace_id": "ws-1", "page_id": "pg-1"}},
		{"metis_create_block", map[string]any{"workspace_id": "ws-1", "page_id": "pg-1", "type": "whiteboard", "props": map[string]any{"scene": "{}"}}},
		{"metis_update_block", map[string]any{"workspace_id": "ws-1", "page_id": "pg-1", "block_id": "blk-1", "props": map[string]any{"source": "b->c"}}},
		{"metis_upload_attachment", map[string]any{"workspace_id": "ws-1", "page_id": "pg-1", "filename": "a.txt", "mime_type": "text/plain", "content_base64": base64.StdEncoding.EncodeToString([]byte("hi"))}},
		{"metis_list_databases", map[string]any{"workspace_id": "ws-1"}},
		{"metis_query_database", map[string]any{"workspace_id": "ws-1", "collection_id": "db-1"}},
		{"metis_add_database_row", map[string]any{"workspace_id": "ws-1", "collection_id": "db-1", "title": "Item"}},
		{"metis_list_comments", map[string]any{"workspace_id": "ws-1", "page_id": "pg-1"}},
		{"metis_add_comment", map[string]any{"workspace_id": "ws-1", "page_id": "pg-1", "block_id": "blk-1", "body": "nice"}},
		{"metis_delete_block", map[string]any{"workspace_id": "ws-1", "page_id": "pg-1", "block_id": "blk-1"}},
		{"metis_delete_page", map[string]any{"workspace_id": "ws-1", "page_id": "pg-1"}},
	}
	for _, c := range calls {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: c.name, Arguments: c.args})
		if err != nil {
			t.Fatalf("CallTool(%s): %v", c.name, err)
		}
		if res.IsError {
			t.Fatalf("CallTool(%s) returned IsError", c.name)
		}
	}
}

func TestStreamableHTTPHandlerAndRunIO(t *testing.T) {
	srv, err := New(&fakeBackend{}, Config{Version: "0.1.0-test"})
	if err != nil {
		t.Fatal(err)
	}

	httpSrv := httptest.NewServer(srv.StreamableHTTPHandler())
	defer httpSrv.Close()

	ctx := context.Background()
	client := mcp.NewClient(&mcp.Implementation{Name: "http-client", Version: "1.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             httpSrv.URL,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("http client.Connect: %v", err)
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "metis_list_workspaces"})
	if err != nil || res.IsError {
		t.Fatalf("http CallTool failed: res=%+v err=%v", res, err)
	}
	_ = session.Close()

	// Test RunIO over io.Pipe
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	srvErr := make(chan error, 1)
	go func() {
		srvErr <- srv.RunIO(runCtx, c2sR, s2cW)
	}()

	ioClient := mcp.NewClient(&mcp.Implementation{Name: "io-client", Version: "1.0"}, nil)
	ioSess, err := ioClient.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		t.Fatalf("io client.Connect: %v", err)
	}
	ioRes, err := ioSess.CallTool(ctx, &mcp.CallToolParams{Name: "metis_list_workspaces"})
	if err != nil || ioRes.IsError {
		t.Fatalf("io CallTool failed: res=%+v err=%v", ioRes, err)
	}
	_ = ioSess.Close()
	_ = c2sW.Close()
	_ = s2cR.Close()
	<-srvErr
}

func TestStreamableHTTPHandlerUnauthorizedNilServer(t *testing.T) {
	newReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		return req
	}
	h := StreamableHTTPHandler(func(*http.Request) *Server { return nil })
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newReq())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request when getServer returns nil, got %d", rec.Code)
	}

	hNil := StreamableHTTPHandler(nil)
	rec2 := httptest.NewRecorder()
	hNil.ServeHTTP(rec2, newReq())
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request when callback is nil, got %d", rec2.Code)
	}
}
