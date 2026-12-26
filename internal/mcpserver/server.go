// Package mcpserver exposes Metis's ACL-enforced MCP tool surface over both
// local stdio (`metis mcp`) and hosted Streamable HTTP (`/mcp`).
package mcpserver

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrBackendRequired is returned if Server is built without a Backend.
var ErrBackendRequired = errors.New("mcpserver: backend is required")

// Backend abstracts the ACL-enforced page, block, attachment, database,
// search, and comment actions available to MCP agents. Workspace creation and
// member management are intentionally excluded from the MCP boundary.
type Backend interface {
	ListWorkspaces(ctx context.Context) (ListWorkspacesOutput, error)
	ListPages(ctx context.Context, in ListPagesInput) (ListPagesOutput, error)
	GetPage(ctx context.Context, in GetPageInput) (PageOutput, error)
	CreatePage(ctx context.Context, in CreatePageInput) (PageOutput, error)
	UpdatePage(ctx context.Context, in UpdatePageInput) (PageOutput, error)
	DeletePage(ctx context.Context, in PageRefInput) (StatusOutput, error)
	Search(ctx context.Context, in SearchInput) (SearchOutput, error)
	ListBlocks(ctx context.Context, in ListBlocksInput) (ListBlocksOutput, error)
	CreateBlock(ctx context.Context, in BlockInput) (BlockOutput, error)
	UpdateBlock(ctx context.Context, in BlockUpdateInput) (BlockOutput, error)
	DeleteBlock(ctx context.Context, in BlockRefInput) (StatusOutput, error)
	UploadAttachment(ctx context.Context, in UploadAttachmentInput) (AttachmentOutput, error)
	ListDatabases(ctx context.Context, in ListDatabasesInput) (ListDatabasesOutput, error)
	QueryDatabase(ctx context.Context, in QueryDatabaseInput) (QueryDatabaseOutput, error)
	AddDatabaseRow(ctx context.Context, in AddDatabaseRowInput) (DatabaseRowOutput, error)
	UpdateDatabaseRow(ctx context.Context, in UpdateDatabaseRowInput) (DatabaseRowOutput, error)
	ListComments(ctx context.Context, in ListCommentsInput) (ListCommentsOutput, error)
	AddComment(ctx context.Context, in CommentInput) (CommentOutput, error)
}

// WorkspaceSummary describes an accessible local or federated workspace.
type WorkspaceSummary struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	RemoteID string `json:"remote_id,omitempty"`
}

// ListWorkspacesOutput is returned by metis_list_workspaces.
type ListWorkspacesOutput struct {
	Workspaces []WorkspaceSummary `json:"workspaces"`
}

// ListPagesInput lists pages visible to the caller in a workspace.
type ListPagesInput struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"Target workspace ID (or remote:<connID>:<wsID>)"`
	Limit       int    `json:"limit,omitempty" jsonschema:"Maximum pages to return (default 50)"`
}

// ListPagesOutput is returned by metis_list_pages.
type ListPagesOutput struct {
	Pages []PageOutput `json:"pages"`
}

// GetPageInput identifies a page to inspect.
type GetPageInput struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"Workspace ID"`
	PageID      string `json:"page_id" jsonschema:"Page ID"`
}

// CreatePageInput defines parameters for creating a new page.
type CreatePageInput struct {
	WorkspaceID  string `json:"workspace_id" jsonschema:"Target workspace ID"`
	Title        string `json:"title" jsonschema:"Page title"`
	ParentPageID string `json:"parent_page_id,omitempty" jsonschema:"Optional parent page ID"`
	Icon         string `json:"icon,omitempty" jsonschema:"Optional page icon"`
}

// UpdatePageInput defines parameters for updating a page's title or icon.
type UpdatePageInput struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"Workspace ID"`
	PageID      string `json:"page_id" jsonschema:"Page ID"`
	Title       string `json:"title,omitempty" jsonschema:"Updated page title"`
	Icon        string `json:"icon,omitempty" jsonschema:"Updated page icon"`
}

// PageRefInput identifies a page to delete.
type PageRefInput struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"Workspace ID"`
	PageID      string `json:"page_id" jsonschema:"Page ID"`
}

// PageOutput describes a page and its ACL/edit-protection state.
type PageOutput struct {
	ID              string `json:"id"`
	WorkspaceID     string `json:"workspace_id"`
	ParentPageID    string `json:"parent_page_id,omitempty"`
	Title           string `json:"title"`
	Icon            string `json:"icon,omitempty"`
	EditProtected   bool   `json:"edit_protected"`
	ProtectManagers bool   `json:"protect_managers"`
}

// SearchInput defines parameters for metis_search.
type SearchInput struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"Target workspace ID (or remote:<connID>:<wsID>)"`
	Query       string `json:"query" jsonschema:"Full-text search query"`
	Limit       int    `json:"limit,omitempty" jsonschema:"Maximum number of results (default 20)"`
}

// SearchHit represents a single page or block search result.
type SearchHit struct {
	PageID  string `json:"page_id"`
	BlockID string `json:"block_id,omitempty"`
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
}

// SearchOutput is returned by metis_search.
type SearchOutput struct {
	Hits []SearchHit `json:"hits"`
}

// ListBlocksInput identifies the page whose blocks are read.
type ListBlocksInput struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"Workspace ID"`
	PageID      string `json:"page_id" jsonschema:"Page ID"`
}

// BlockRecord represents a single Metis block (including diagram, whiteboard, file, db).
type BlockRecord struct {
	ID       string         `json:"id"`
	PageID   string         `json:"page_id"`
	ParentID string         `json:"parent_id,omitempty"`
	Type     string         `json:"type"`
	OrderKey string         `json:"order_key"`
	Props    map[string]any `json:"props"`
}

// ListBlocksOutput is returned by metis_list_blocks.
type ListBlocksOutput struct {
	Blocks []BlockRecord `json:"blocks"`
}

// BlockInput defines arguments for creating a block on a page.
type BlockInput struct {
	WorkspaceID string         `json:"workspace_id" jsonschema:"Workspace ID"`
	PageID      string         `json:"page_id" jsonschema:"Page ID"`
	ParentID    string         `json:"parent_id,omitempty" jsonschema:"Optional parent block ID (for toggle, callout, or column nesting; max depth 4)"`
	Type        string         `json:"type" jsonschema:"Block type. Core types: paragraph, heading, bullet_list, numbered_list, todo, callout, toggle, blockquote, column_list, column, equation, toc, bookmark, code, divider, image, file, database, table. Built-in plugins: diagram, whiteboard, pdf."`
	AfterID     string         `json:"after_id,omitempty" jsonschema:"Optional sibling block ID to insert after"`
	Props       map[string]any `json:"props" jsonschema:"Block properties JSON matching the block type. Rich-text spans use [{\"t\":\"text\",\"v\":\"...\"}]. Examples: paragraph: {\"text\":[{\"t\":\"text\",\"v\":\"Hello\"}]}; heading: {\"level\":2,\"text\":[{\"t\":\"text\",\"v\":\"Section\"}]}; todo: {\"checked\":false,\"text\":[{\"t\":\"text\",\"v\":\"Task\"}],\"items\":[{\"checked\":false,\"text\":[{\"t\":\"text\",\"v\":\"Task\"}],\"depth\":0}]}; bullet_list: {\"items\":[{\"text\":[{\"t\":\"text\",\"v\":\"Item\"}],\"depth\":0}]}; numbered_list: {\"start\":1,\"items\":[{\"text\":[{\"t\":\"text\",\"v\":\"Step\"}],\"depth\":0}]}; callout: {\"icon\":\"info\",\"tone\":\"info\",\"text\":[{\"t\":\"text\",\"v\":\"Note\"}]}; toggle: {\"open\":false,\"text\":[{\"t\":\"text\",\"v\":\"Details\"}]}; code: {\"language\":\"go\",\"code\":\"fmt.Println(1)\"}; table: {\"header\":true,\"rows\":[[[{\"t\":\"text\",\"v\":\"Col\"}]],[[{\"t\":\"text\",\"v\":\"Val\"}]]]}; bookmark: {\"url\":\"https://example.com\",\"title\":\"Site\"}; equation: {\"expression\":\"E = mc^2\"}; diagram: {\"source\":\"flowchart TD\\nA-->B\",\"caption\":\"Flow\"}; whiteboard: {\"elements\":[],\"caption\":\"Sketch\"}; pdf: {\"file_id\":\"<uuid>\",\"name\":\"doc.pdf\",\"size_bytes\":1024}."`
}

// BlockUpdateInput defines arguments for updating an existing block.
type BlockUpdateInput struct {
	WorkspaceID string         `json:"workspace_id" jsonschema:"Workspace ID"`
	PageID      string         `json:"page_id" jsonschema:"Page ID"`
	BlockID     string         `json:"block_id" jsonschema:"Block ID"`
	Type        string         `json:"type,omitempty" jsonschema:"Optional updated block type (paragraph, heading, bullet_list, numbered_list, todo, callout, toggle, blockquote, column_list, column, equation, toc, bookmark, code, divider, image, file, database, table, diagram, whiteboard, pdf)"`
	Props       map[string]any `json:"props" jsonschema:"Updated block properties object (same schema as metis_create_block props, e.g. {\"text\":[{\"t\":\"text\",\"v\":\"Updated\"}]}, {\"level\":2,\"text\":[{\"t\":\"text\",\"v\":\"Section\"}]}, {\"language\":\"go\",\"code\":\"fmt.Println(1)\"}, {\"source\":\"flowchart TD\\nA-->B\"})"`
}

// BlockRefInput identifies a single block to remove.
type BlockRefInput struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"Workspace ID"`
	PageID      string `json:"page_id" jsonschema:"Page ID"`
	BlockID     string `json:"block_id" jsonschema:"Block ID"`
}

// BlockOutput returns the created or updated block.
type BlockOutput struct {
	Block BlockRecord `json:"block"`
}

// UploadAttachmentInput defines a base64-encoded file attachment upload scoped to a page.
type UploadAttachmentInput struct {
	WorkspaceID   string `json:"workspace_id" jsonschema:"Workspace ID"`
	PageID        string `json:"page_id" jsonschema:"Target page ID (requires edit access)"`
	Filename      string `json:"filename" jsonschema:"Original filename"`
	MimeType      string `json:"mime_type" jsonschema:"Content MIME type (e.g. image/png, application/pdf)"`
	ContentBase64 string `json:"content_base64" jsonschema:"Base64-encoded file bytes"`
}

// AttachmentOutput describes a stored attachment file.
type AttachmentOutput struct {
	FileID   string `json:"file_id"`
	URL      string `json:"url"`
	Filename string `json:"filename"`
	MimeType string `json:"mime_type"`
	Size     int64  `json:"size"`
}

// ListDatabasesInput lists collections (databases) in a workspace.
type ListDatabasesInput struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"Workspace ID"`
}

// DatabaseSummary describes a Metis collection database.
type DatabaseSummary struct {
	ID     string `json:"id"`
	PageID string `json:"page_id"`
	Name   string `json:"name"`
	Slug   string `json:"slug"`
}

// ListDatabasesOutput is returned by metis_list_databases.
type ListDatabasesOutput struct {
	Databases []DatabaseSummary `json:"databases"`
}

// QueryDatabaseInput queries a database view (or default view).
type QueryDatabaseInput struct {
	WorkspaceID  string `json:"workspace_id" jsonschema:"Workspace ID"`
	CollectionID string `json:"collection_id" jsonschema:"Database collection ID"`
	ViewID       string `json:"view_id,omitempty" jsonschema:"Optional collection view ID"`
	Limit        int    `json:"limit,omitempty" jsonschema:"Maximum rows to return (default 100, max 200)"`
	Cursor       string `json:"cursor,omitempty" jsonschema:"Pagination cursor from a previous query"`
}

// DatabaseProperty describes a column in a database collection.
type DatabaseProperty struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// DatabaseRowSummary represents a row returned by querying a database.
type DatabaseRowSummary struct {
	PageID string         `json:"page_id"`
	Title  string         `json:"title"`
	Values map[string]any `json:"values"`
}

// QueryDatabaseOutput returns database schema and projected rows.
type QueryDatabaseOutput struct {
	Collection DatabaseSummary      `json:"collection"`
	Properties []DatabaseProperty   `json:"properties"`
	TotalCount int                  `json:"total_count"`
	Rows       []DatabaseRowSummary `json:"rows"`
	HasMore    bool                 `json:"has_more"`
	NextCursor string               `json:"next_cursor,omitempty"`
}

// AddDatabaseRowInput creates a new row in a database collection.
type AddDatabaseRowInput struct {
	WorkspaceID  string         `json:"workspace_id" jsonschema:"Workspace ID"`
	CollectionID string         `json:"collection_id" jsonschema:"Database collection ID"`
	Title        string         `json:"title" jsonschema:"Row title"`
	Values       map[string]any `json:"values,omitempty" jsonschema:"Optional property_id -> value map"`
}

// UpdateDatabaseRowInput updates an existing row's title and/or property values.
type UpdateDatabaseRowInput struct {
	WorkspaceID  string         `json:"workspace_id" jsonschema:"Workspace ID"`
	CollectionID string         `json:"collection_id" jsonschema:"Database collection ID"`
	RowPageID    string         `json:"row_page_id" jsonschema:"Row page ID to update"`
	Title        *string        `json:"title,omitempty" jsonschema:"Optional updated row title"`
	Values       map[string]any `json:"values,omitempty" jsonschema:"Optional property_id -> value map"`
}

// DatabaseRowOutput describes a created database row.
type DatabaseRowOutput struct {
	CollectionID string         `json:"collection_id"`
	RowPageID    string         `json:"row_page_id"`
	Title        string         `json:"title"`
	Values       map[string]any `json:"values,omitempty"`
}

// ListCommentsInput lists comment threads on a page.
type ListCommentsInput struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"Workspace ID"`
	PageID      string `json:"page_id" jsonschema:"Page ID"`
}

// CommentItem describes a single comment in a thread.
type CommentItem struct {
	ID       string `json:"id"`
	AuthorID string `json:"author_id"`
	Body     string `json:"body"`
}

// CommentThreadSummary represents a block-anchored comment thread.
type CommentThreadSummary struct {
	ID       string        `json:"id"`
	BlockID  string        `json:"block_id"`
	Status   string        `json:"status"`
	Comments []CommentItem `json:"comments"`
}

// ListCommentsOutput is returned by metis_list_comments.
type ListCommentsOutput struct {
	Threads []CommentThreadSummary `json:"threads"`
}

// StatusOutput conveys simple operation completion.
type StatusOutput struct {
	OK bool `json:"ok"`
}

// CommentInput defines arguments for posting a block-anchored comment (or reply when thread_id is set).
type CommentInput struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"Workspace ID"`
	PageID      string `json:"page_id" jsonschema:"Page ID"`
	BlockID     string `json:"block_id" jsonschema:"Target block ID"`
	ThreadID    string `json:"thread_id,omitempty" jsonschema:"Optional existing thread ID to reply to"`
	Body        string `json:"body" jsonschema:"Comment body text"`
}

// CommentOutput returns metadata for a created comment.
type CommentOutput struct {
	ID       string `json:"id"`
	ThreadID string `json:"thread_id"`
	BlockID  string `json:"block_id"`
	Body     string `json:"body"`
}

// Config configures a Metis MCP server instance.
type Config struct {
	Version string
}

// Server hosts the Metis MCP protocol server backed by a Backend.
type Server struct {
	mcp     *mcp.Server
	backend Backend
}

// New constructs a Metis MCP Server with all core ACL-enforced tools registered.
func New(backend Backend, cfg Config) (*Server, error) {
	if backend == nil {
		return nil, ErrBackendRequired
	}
	ver := cfg.Version
	if ver == "" {
		ver = "dev"
	}
	ms := mcp.NewServer(&mcp.Implementation{
		Name:    "metis",
		Version: ver,
	}, nil)

	s := &Server{mcp: ms, backend: backend}
	s.registerTools()
	return s, nil
}

func (s *Server) registerTools() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_list_workspaces",
		Description: "List local and connected hosted workspaces accessible to the caller.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, ListWorkspacesOutput, error) {
		out, err := s.backend.ListWorkspaces(ctx)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_list_pages",
		Description: "List pages visible to the caller in a workspace.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ListPagesInput) (*mcp.CallToolResult, ListPagesOutput, error) {
		out, err := s.backend.ListPages(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_get_page",
		Description: "Read page metadata and edit-protection state.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in GetPageInput) (*mcp.CallToolResult, PageOutput, error) {
		out, err := s.backend.GetPage(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_create_page",
		Description: "Create a new page inside a workspace.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in CreatePageInput) (*mcp.CallToolResult, PageOutput, error) {
		out, err := s.backend.CreatePage(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_update_page",
		Description: "Update an existing page's title or icon (enforces page edit protection).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in UpdatePageInput) (*mcp.CallToolResult, PageOutput, error) {
		out, err := s.backend.UpdatePage(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_delete_page",
		Description: "Move a page to trash (enforces page edit protection).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in PageRefInput) (*mcp.CallToolResult, StatusOutput, error) {
		out, err := s.backend.DeletePage(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_search",
		Description: "Full-text search across pages and blocks in a workspace.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in SearchInput) (*mcp.CallToolResult, SearchOutput, error) {
		out, err := s.backend.Search(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_list_blocks",
		Description: "List ordered blocks (including diagrams, whiteboards, files, databases) on a page.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ListBlocksInput) (*mcp.CallToolResult, ListBlocksOutput, error) {
		out, err := s.backend.ListBlocks(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_create_block",
		Description: "Create a block on a page. Supports paragraph, heading, bullet_list, numbered_list, todo, callout, toggle, blockquote, column_list, column, equation, toc, bookmark, code, divider, image, file, database, table, diagram, whiteboard, and pdf. See input schema props examples.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in BlockInput) (*mcp.CallToolResult, BlockOutput, error) {
		out, err := s.backend.CreateBlock(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_update_block",
		Description: "Update an existing block's type or properties (same block types and props schemas as metis_create_block).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in BlockUpdateInput) (*mcp.CallToolResult, BlockOutput, error) {
		out, err := s.backend.UpdateBlock(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_delete_block",
		Description: "Delete a block from a page.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in BlockRefInput) (*mcp.CallToolResult, StatusOutput, error) {
		out, err := s.backend.DeleteBlock(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_upload_attachment",
		Description: "Upload a base64-encoded file attachment for a page (returns file_id and URL for file/image/pdf blocks).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in UploadAttachmentInput) (*mcp.CallToolResult, AttachmentOutput, error) {
		out, err := s.backend.UploadAttachment(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_list_databases",
		Description: "List database collections inside a workspace.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ListDatabasesInput) (*mcp.CallToolResult, ListDatabasesOutput, error) {
		out, err := s.backend.ListDatabases(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_query_database",
		Description: "Query a database collection view and return its properties and rows.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in QueryDatabaseInput) (*mcp.CallToolResult, QueryDatabaseOutput, error) {
		out, err := s.backend.QueryDatabase(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_add_database_row",
		Description: "Create a new row inside a database collection.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in AddDatabaseRowInput) (*mcp.CallToolResult, DatabaseRowOutput, error) {
		out, err := s.backend.AddDatabaseRow(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_update_database_row",
		Description: "Update an existing row's title and/or property values inside a database collection.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in UpdateDatabaseRowInput) (*mcp.CallToolResult, DatabaseRowOutput, error) {
		out, err := s.backend.UpdateDatabaseRow(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_list_comments",
		Description: "List comment threads anchored to blocks on a page.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ListCommentsInput) (*mcp.CallToolResult, ListCommentsOutput, error) {
		out, err := s.backend.ListComments(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "metis_add_comment",
		Description: "Add a block-anchored comment or thread reply on a page.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in CommentInput) (*mcp.CallToolResult, CommentOutput, error) {
		out, err := s.backend.AddComment(ctx, in)
		return nil, out, err
	})
}

// MCPServer exposes the underlying SDK server instance.
func (s *Server) MCPServer() *mcp.Server {
	return s.mcp
}

// StreamableHTTPHandler returns a stateless Streamable HTTP handler implementing the MCP HTTP spec.
func (s *Server) StreamableHTTPHandler() http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return s.mcp
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})
}

// StreamableHTTPHandler exposes a custom getServer callback over MCP Streamable HTTP.
func StreamableHTTPHandler(getServer func(*http.Request) *Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		if getServer == nil {
			return nil
		}
		s := getServer(r)
		if s == nil {
			return nil
		}
		return s.mcp
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})
}

// RunStdio serves MCP JSON-RPC requests over os.Stdin and os.Stdout until ctx cancels or stdin closes.
func (s *Server) RunStdio(ctx context.Context) error {
	return s.mcp.Run(ctx, &mcp.StdioTransport{})
}

// RunIO serves MCP JSON-RPC requests over arbitrary io.ReadCloser/io.WriteCloser pairs.
func (s *Server) RunIO(ctx context.Context, r io.ReadCloser, w io.WriteCloser) error {
	return s.mcp.Run(ctx, &mcp.IOTransport{Reader: r, Writer: w})
}
