package view

import (
	"encoding/json"
	"fmt"
	"html/template"

	"git.packden.us/crueber/metis/internal/block"
)

// BlockInput is the store-agnostic block record accepted by BuildBlockView and BuildBlockTree.
type BlockInput struct {
	ID        string
	ParentID  string
	Depth     int
	Type      string
	OrderKey  string
	Version   int64
	Props     json.RawMessage
	PlainText string
}

// ActiveLease describes a live text lease attached to a block region.
type ActiveLease struct {
	ID         string `json:"id"`
	BlockID    string `json:"block_id"`
	Field      string `json:"field"`
	HolderID   string `json:"holder_id"`
	HolderName string `json:"holder_name"`
	ExpiresAt  string `json:"expires_at"`
}

// BootstrapBlock is the compact JSON representation hydrated by editor.js.
type BootstrapBlock struct {
	ID       string          `json:"id"`
	ParentID string          `json:"parent_id,omitempty"`
	Depth    int             `json:"depth"`
	Type     string          `json:"type"`
	OrderKey string          `json:"order_key"`
	Version  int64           `json:"version"`
	Props    json.RawMessage `json:"props"`
}

// BlockView is the validated, sanitized view model for rendering a block template.
type BlockView struct {
	ID            string
	ParentID      string
	Depth         int
	Type          string
	OrderKey      string
	Version       int64
	CanEdit       bool
	DeferEditable bool
	AriaLabel     string
	TemplateName  string
	RichHTML      template.HTML
	Lease         *ActiveLease

	HeadingLevel int
	Checked      bool
	CalloutIcon  string
	CalloutTone  string
	CodeLanguage string
	CodeCaption  string
	CodeBody     string
	FileID       string
	MediaQuery   string
	FileName     string
	FileSizeText string
	FileMime     string
	ImageAlt     string
	ImageCaption string
	ImageWidth   int
	ImageHeight  int
	CollectionID string
	ViewID       string
	TableHeader  bool
	TableRows    [][]template.HTML
	TableRowVers []int64
	UnknownJSON  string
	Database     *DatabaseViewData

	Children []BlockView
}

// SetDeferEditable marks every node in the block tree to omit SSR contenteditable
// attributes so no-JS pages render read-only until the editor island activates them.
func SetDeferEditable(nodes []BlockView) {
	for i := range nodes {
		nodes[i].DeferEditable = true
		if len(nodes[i].Children) > 0 {
			SetDeferEditable(nodes[i].Children)
		}
	}
}

// BuildBlockView validates and decodes a single block into a sanitized BlockView.
// Malformed props return an error immediately and never produce partial HTML.
func BuildBlockView(in BlockInput, canEdit bool, lease *ActiveLease) (BlockView, error) {
	parsed, err := block.ParseProps(in.Type, in.Props)
	if err != nil {
		return BlockView{}, err
	}

	bv := BlockView{
		ID:           in.ID,
		ParentID:     in.ParentID,
		Depth:        in.Depth,
		Type:         in.Type,
		OrderKey:     in.OrderKey,
		Version:      in.Version,
		CanEdit:      canEdit,
		TemplateName: block.TemplateName(in.Type),
		Lease:        lease,
	}

	switch p := parsed.(type) {
	case block.ParagraphProps:
		bv.AriaLabel = "Paragraph"
		bv.RichHTML = block.RenderSpansHTML(p.Text)
	case block.HeadingProps:
		bv.HeadingLevel = p.Level
		bv.AriaLabel = fmt.Sprintf("Heading %d", p.Level)
		bv.RichHTML = block.RenderSpansHTML(p.Text)
	case block.TodoProps:
		bv.Checked = p.Checked
		bv.AriaLabel = "To-do item"
		bv.RichHTML = block.RenderSpansHTML(p.Text)
	case block.CalloutProps:
		bv.CalloutIcon = p.Icon
		bv.CalloutTone = p.Tone
		bv.AriaLabel = "Callout"
		bv.RichHTML = block.RenderSpansHTML(p.Text)
	case block.CodeProps:
		bv.CodeLanguage = p.Language
		bv.CodeCaption = p.Caption
		bv.CodeBody = p.Code
		if p.Language != "" {
			bv.AriaLabel = "Code block, " + p.Language
		} else {
			bv.AriaLabel = "Code block"
		}
	case block.DividerProps:
		bv.AriaLabel = "Divider"
	case block.ImageProps:
		bv.FileID = p.FileID
		bv.ImageAlt = p.Alt
		bv.ImageCaption = p.Caption
		bv.ImageWidth = p.Width
		bv.ImageHeight = p.Height
		bv.AriaLabel = "Image"
	case block.FileProps:
		bv.FileID = p.FileID
		bv.FileName = p.Name
		bv.FileSizeText = formatByteSize(p.SizeBytes)
		bv.FileMime = p.Mime
		bv.AriaLabel = "File attachment"
	case block.DatabaseProps:
		bv.CollectionID = p.CollectionID
		bv.ViewID = p.ViewID
		bv.AriaLabel = "Embedded database"
	case block.TableProps:
		bv.TableHeader = p.Header
		bv.TableRowVers = p.RowVersions
		bv.AriaLabel = "Table"
		bv.TableRows = make([][]template.HTML, len(p.Rows))
		for ri, row := range p.Rows {
			bv.TableRows[ri] = make([]template.HTML, len(row))
			for ci, cell := range row {
				bv.TableRows[ri][ci] = block.RenderSpansHTML(cell)
			}
		}
	case block.UnknownProps:
		bv.CanEdit = false
		bv.AriaLabel = "Unsupported block"
		bv.UnknownJSON = string(p.Raw)
	default:
		return BlockView{}, fmt.Errorf("%w: unexpected parsed props type %T", block.ErrInvalidProps, parsed)
	}

	return bv, nil
}

// BuildBlockTree validates a flat ordered list of blocks and arranges parent/child nesting.
func BuildBlockTree(inputs []BlockInput, canEdit bool, leases map[string]ActiveLease) ([]BlockView, []BootstrapBlock, map[string]int64, error) {
	views := make([]BlockView, len(inputs))
	boot := make([]BootstrapBlock, len(inputs))
	versions := make(map[string]int64, len(inputs))
	indexByID := make(map[string]int, len(inputs))

	for i, in := range inputs {
		var leasePtr *ActiveLease
		if leases != nil {
			if l, ok := leases[in.ID]; ok {
				lCopy := l
				leasePtr = &lCopy
			}
		}
		norm, _, err := block.Validate(in.Type, in.Props)
		if err != nil {
			return nil, nil, nil, err
		}
		bv, err := BuildBlockView(in, canEdit, leasePtr)
		if err != nil {
			return nil, nil, nil, err
		}
		views[i] = bv
		boot[i] = BootstrapBlock{
			ID:       in.ID,
			ParentID: in.ParentID,
			Depth:    in.Depth,
			Type:     in.Type,
			OrderKey: in.OrderKey,
			Version:  in.Version,
			Props:    norm,
		}
		versions[in.ID] = in.Version
		indexByID[in.ID] = i
	}

	childrenMap := make(map[string][]int)
	var rootIndices []int
	for i, v := range views {
		if v.ParentID != "" {
			if _, ok := indexByID[v.ParentID]; ok {
				childrenMap[v.ParentID] = append(childrenMap[v.ParentID], i)
				continue
			}
		}
		rootIndices = append(rootIndices, i)
	}

	var attach func(idx int) BlockView
	attach = func(idx int) BlockView {
		node := views[idx]
		childIdxs := childrenMap[node.ID]
		if len(childIdxs) > 0 {
			node.Children = make([]BlockView, 0, len(childIdxs))
			for _, ci := range childIdxs {
				node.Children = append(node.Children, attach(ci))
			}
		}
		return node
	}

	roots := make([]BlockView, 0, len(rootIndices))
	for _, ri := range rootIndices {
		roots = append(roots, attach(ri))
	}
	return roots, boot, versions, nil
}

func formatByteSize(n int64) string {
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
