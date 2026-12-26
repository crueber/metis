package view

import (
	"encoding/json"
	"fmt"
	"html/template"
	"strings"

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

// TOCItem describes an auto-generated Table of Contents heading link.
type TOCItem struct {
	ID    string
	Level int
	Text  string
}

// ListItemView holds server-rendered data for a single item inside bullet_list, numbered_list, or todo.
type ListItemView struct {
	Index    int
	Depth    int
	Checked  bool
	Marker   string
	RichHTML template.HTML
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

	HeadingLevel  int
	Checked       bool
	ListStart     int
	ListItems     []ListItemView
	MultiItemTodo bool
	Toggleable    bool
	Open          bool
	Color         string
	BG            string
	ColWidthClass string
	MathExpr      string
	MathHTML      template.HTML
	TOCItems      []TOCItem
	BookmarkURL   string
	BookmarkTitle string
	BookmarkDesc  string
	BookmarkSite  string
	CalloutIcon   string
	CalloutTone   string
	CodeLanguage  string
	CodeCaption   string
	CodeBody      string
	FileID        string
	MediaQuery    string
	FileName      string
	FileSizeText  string
	FileMime      string
	ImageAlt      string
	ImageCaption  string
	ImageWidth    int
	ImageHeight   int
	CollectionID  string
	ViewID        string
	TableHeader   bool
	TableRows     [][]template.HTML
	TableRowVers  []int64
	UnknownJSON   string
	PreviewFileID string
	PreviewAlt    string
	FallbackText  string
	IsPlugin      bool
	Database      *DatabaseViewData

	Children []BlockView
}

// MarkPluginBlocks upgrades non-core blocks matching discovered plugin manifests to render via blocks/plugin.html.
func MarkPluginBlocks(nodes []BlockView, plugins map[string]block.PluginManifest, canEdit bool) {
	for i := range nodes {
		if m, ok := plugins[nodes[i].Type]; ok {
			nodes[i].TemplateName = "blocks/plugin.html"
			nodes[i].IsPlugin = true
			nodes[i].CanEdit = canEdit
			if m.Name != "" {
				nodes[i].AriaLabel = m.Name
			}
		}
		if len(nodes[i].Children) > 0 {
			MarkPluginBlocks(nodes[i].Children, plugins, canEdit)
		}
	}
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
		bv.Color = p.Color
		bv.BG = p.BG
		bv.RichHTML = block.RenderSpansHTML(p.Text)
	case block.HeadingProps:
		bv.HeadingLevel = p.Level
		bv.Toggleable = p.Toggleable
		bv.Open = p.Open
		bv.Color = p.Color
		bv.BG = p.BG
		bv.AriaLabel = fmt.Sprintf("Heading %d", p.Level)
		bv.RichHTML = block.RenderSpansHTML(p.Text)
	case block.ToggleProps:
		bv.Open = p.Open
		bv.Color = p.Color
		bv.BG = p.BG
		bv.AriaLabel = "Toggle"
		bv.RichHTML = block.RenderSpansHTML(p.Text)
	case block.BlockquoteProps:
		bv.Color = p.Color
		bv.BG = p.BG
		bv.AriaLabel = "Quote"
		bv.RichHTML = block.RenderSpansHTML(p.Text)
	case block.ColumnListProps:
		bv.AriaLabel = "Columns"
	case block.ColumnProps:
		bv.AriaLabel = "Column"
		bv.ColWidthClass = colWidthBucket(p.Width)
	case block.EquationProps:
		bv.AriaLabel = "Equation"
		bv.MathExpr = p.Expression
		if p.Expression != "" {
			// #nosec G203 -- RenderMathHTML emits only allowlisted semantic math spans with html.EscapeString
			bv.MathHTML = template.HTML(block.RenderMathHTML(p.Expression, true))
		}
	case block.TOCProps:
		bv.AriaLabel = "Table of contents"
	case block.BookmarkProps:
		bv.AriaLabel = "Bookmark"
		bv.BookmarkURL = p.URL
		bv.BookmarkTitle = p.Title
		bv.BookmarkDesc = p.Description
		bv.BookmarkSite = p.SiteName
		if bv.BookmarkTitle == "" {
			bv.BookmarkTitle = p.URL
		}
	case block.BulletListProps:
		bv.AriaLabel = "Bulleted list item"
		bv.ListItems = buildListItemViews(p.Items, false, 1)
	case block.NumberedListProps:
		bv.AriaLabel = "Numbered list item"
		start := p.Start
		if start < 1 {
			start = 1
		}
		bv.ListStart = start
		bv.ListItems = buildListItemViews(p.Items, true, start)
	case block.TodoProps:
		bv.Checked = p.Checked
		bv.AriaLabel = "To-do item"
		bv.RichHTML = block.RenderSpansHTML(p.Text)
		if len(p.Items) > 0 {
			bv.ListItems = buildListItemViews(p.Items, false, 1)
			bv.MultiItemTodo = len(p.Items) > 1 || p.Items[0].Depth > 0
		}
	case block.CalloutProps:
		bv.CalloutIcon = p.Icon
		bv.CalloutTone = p.Tone
		bv.Color = p.Color
		bv.BG = p.BG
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
		bv.PreviewFileID = p.Envelope.PreviewFileID
		bv.PreviewAlt = buildPluginPreviewAlt(p.Raw, p.Envelope)
		if bv.PreviewFileID == "" && len(p.Envelope.FileIDs) > 0 {
			bv.FileID = p.Envelope.FileIDs[0]
		}
		bv.FallbackText = buildPluginFallbackText(p.Raw, p.Envelope, bv.PreviewFileID == "" && bv.FileID != "")
		if bv.PreviewFileID != "" || bv.FileID != "" || bv.FallbackText != "" {
			bv.TemplateName = "blocks/plugin.html"
			bv.IsPlugin = true
			bv.AriaLabel = in.Type
		}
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

	headings := collectTOCHeadings(roots, boot, indexByID)
	if len(headings) > 0 {
		populateTOCNodes(roots, headings)
	}
	return roots, boot, versions, nil
}

func colWidthBucket(w int) string {
	switch {
	case w <= 0:
		return ""
	case w <= 29:
		return "25"
	case w <= 41:
		return "33"
	case w <= 58:
		return "50"
	case w <= 70:
		return "66"
	default:
		return "75"
	}
}

func collectTOCHeadings(nodes []BlockView, boot []BootstrapBlock, indexByID map[string]int) []TOCItem {
	var out []TOCItem
	var walk func([]BlockView)
	walk = func(list []BlockView) {
		for _, n := range list {
			if n.Type == block.TypeHeading {
				txt := ""
				if idx, ok := indexByID[n.ID]; ok {
					if parsed, err := block.ParseProps(block.TypeHeading, boot[idx].Props); err == nil {
						if hp, ok := parsed.(block.HeadingProps); ok {
							txt = strings.TrimSpace(block.PlainText(hp.Text))
						}
					}
				}
				if txt == "" {
					txt = "Untitled"
				}
				out = append(out, TOCItem{ID: n.ID, Level: n.HeadingLevel, Text: txt})
			}
			if len(n.Children) > 0 {
				walk(n.Children)
			}
		}
	}
	walk(nodes)
	return out
}

func populateTOCNodes(nodes []BlockView, headings []TOCItem) {
	for i := range nodes {
		if nodes[i].Type == block.TypeTOC {
			nodes[i].TOCItems = headings
		}
		if len(nodes[i].Children) > 0 {
			populateTOCNodes(nodes[i].Children, headings)
		}
	}
}

func formatOrderedMarker(depth, n int) string {
	switch depth % 3 {
	case 1:
		// a., b., ... z., aa.
		var chars []byte
		v := n
		for v > 0 {
			v--
			chars = append([]byte{byte('a' + (v % 26))}, chars...)
			v /= 26
		}
		return string(chars) + "."
	case 2:
		vals := []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}
		syms := []string{"m", "cm", "d", "cd", "c", "xc", "l", "xl", "x", "ix", "v", "iv", "i"}
		var sb strings.Builder
		v := n
		for i, val := range vals {
			for v >= val {
				sb.WriteString(syms[i])
				v -= val
			}
		}
		return sb.String() + "."
	default:
		return fmt.Sprintf("%d.", n)
	}
}

func buildListItemViews(items []block.ListItem, ordered bool, start int) []ListItemView {
	if len(items) == 0 {
		items = []block.ListItem{{Text: []block.Span{}}}
	}
	out := make([]ListItemView, len(items))
	var counters [5]int
	for i, it := range items {
		d := it.Depth
		if d < 0 {
			d = 0
		} else if d >= len(counters) {
			d = len(counters) - 1
		}
		marker := ""
		if ordered && d >= 0 && d < len(counters) {
			for k := d + 1; k < len(counters); k++ {
				counters[k] = 0
			}
			if counters[d] == 0 { // #nosec G602 -- d is clamped and bounds-checked against len(counters)
				if d == 0 && start > 1 {
					counters[d] = start // #nosec G602 -- d is bounds-checked
				} else {
					counters[d] = 1 // #nosec G602 -- d is bounds-checked
				}
			} else {
				counters[d]++ // #nosec G602 -- d is bounds-checked
			}
			marker = formatOrderedMarker(d, counters[d]) // #nosec G602 -- d is bounds-checked
		}
		out[i] = ListItemView{
			Index:    i,
			Depth:    d,
			Checked:  it.Checked,
			Marker:   marker,
			RichHTML: block.RenderSpansHTML(it.Text),
		}
	}
	return out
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

func buildPluginFallbackText(raw json.RawMessage, env block.PluginEnvelope, isFileBacked bool) string {
	if isFileBacked {
		var meta struct {
			Name    string `json:"name"`
			Title   string `json:"title"`
			Caption string `json:"caption"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &meta)
		}
		if name := strings.TrimSpace(meta.Name); name != "" {
			return name
		}
		if title := strings.TrimSpace(meta.Title); title != "" {
			return title
		}
		if label := extractMarkdownLinkLabel(env.Markdown); label != "" {
			return label
		}
		if caption := strings.TrimSpace(meta.Caption); caption != "" {
			return caption
		}
	}
	if env.Markdown != "" {
		return env.Markdown
	}
	if env.SearchText != "" {
		return env.SearchText
	}
	return ""
}

func extractMarkdownLinkLabel(md string) string {
	s := strings.TrimSpace(md)
	if !strings.HasPrefix(s, "[") {
		return ""
	}
	endLabel := strings.Index(s, "](")
	if endLabel <= 1 {
		return ""
	}
	if endParen := strings.IndexByte(s[endLabel+2:], ')'); endParen < 0 {
		return ""
	}
	return strings.TrimSpace(s[1:endLabel])
}

func buildPluginPreviewAlt(raw json.RawMessage, env block.PluginEnvelope) string {
	var meta struct {
		Caption string `json:"caption"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &meta)
	}
	caption := strings.TrimSpace(meta.Caption)
	search := strings.TrimSpace(env.SearchText)
	if caption != "" && search != "" {
		trimmed := strings.TrimSpace(strings.TrimSuffix(search, caption))
		if trimmed != "" && trimmed != caption {
			return truncateAltText(caption+": "+trimmed, 240)
		}
		return truncateAltText(caption, 240)
	}
	if caption != "" {
		return truncateAltText(caption, 240)
	}
	if search != "" {
		return truncateAltText(search, 240)
	}
	md := strings.TrimSpace(env.Markdown)
	if strings.HasPrefix(md, "![") {
		if end := strings.Index(md, "]("); end > 2 {
			if inner := strings.TrimSpace(md[2:end]); inner != "" {
				return truncateAltText(inner, 240)
			}
		}
	} else if md != "" && !strings.HasPrefix(md, "```") {
		return truncateAltText(md, 240)
	}
	return ""
}

func truncateAltText(s string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(s), " ")
	if maxRunes <= 0 {
		return collapsed
	}
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}
