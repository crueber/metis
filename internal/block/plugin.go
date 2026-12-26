package block

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/ids"
)

const (
	MaxPluginSearchTextBytes = 16 * 1024
	MaxPluginMarkdownBytes   = 32 * 1024
	MaxPluginFileIDs         = 32
	PluginAPIVersion         = 1
)

var (
	ErrInvalidPluginManifest = errors.New("invalid block plugin manifest")
	pluginTypeRe             = regexp.MustCompile(`^[a-z][a-z0-9._-]{1,63}$`)
	pluginDirIDRe            = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// PluginEnvelope holds standardized optional metadata keys recognized by Go
// on any non-core plugin block's props JSON (ADR-030).
type PluginEnvelope struct {
	SchemaVersion int      `json:"_schema_version,omitempty"`
	SearchText    string   `json:"_search_text,omitempty"`
	Markdown      string   `json:"_markdown,omitempty"`
	PreviewFileID string   `json:"_preview_file_id,omitempty"`
	FileIDs       []string `json:"_file_ids,omitempty"`
}

// PluginPasteSpec declares zero-load matchers evaluated before lazy-importing a plugin module.
type PluginPasteSpec struct {
	Priority         int      `json:"priority,omitempty"`
	MimeTypes        []string `json:"mime_types,omitempty"`
	FileExtensions   []string `json:"file_extensions,omitempty"`
	CodeFences       []string `json:"code_fences,omitempty"`
	HTMLSelectors    []string `json:"html_selectors,omitempty"`
	URLPatterns      []string `json:"url_patterns,omitempty"`
	MarkdownPrefixes []string `json:"markdown_prefixes,omitempty"`
}

// PluginManifest describes a frontend-only block plugin discovered from embedded assets or disk.
type PluginManifest struct {
	APIVersion        int              `json:"api_version"`
	Type              string           `json:"type"`
	Name              string           `json:"name"`
	Description       string           `json:"description,omitempty"`
	Group             string           `json:"group,omitempty"`
	Icon              string           `json:"icon,omitempty"`
	Shortcut          string           `json:"shortcut,omitempty"`
	Aliases           []string         `json:"aliases,omitempty"`
	Entry             string           `json:"entry"`
	Style             string           `json:"style,omitempty"`
	Sandbox           string           `json:"sandbox,omitempty"`
	TrailingParagraph *bool            `json:"trailing_paragraph,omitempty"`
	ReadOnlyCapable   *bool            `json:"read_only_capable,omitempty"`
	Paste             *PluginPasteSpec `json:"paste,omitempty"`

	// Host-populated discovery fields (overwritten after JSON unmarshal).
	ID       string `json:"id"`
	Source   string `json:"source"`
	EntryURL string `json:"entry_url"`
	StyleURL string `json:"style_url,omitempty"`
}

// ValidatePluginEnvelope validates the reserved _* metadata keys on a plugin block's props object.
func ValidatePluginEnvelope(obj map[string]json.RawMessage) (PluginEnvelope, error) {
	var env PluginEnvelope
	if rawVer, ok := obj["_schema_version"]; ok && !isJSONNull(rawVer) {
		var v int
		if err := json.Unmarshal(rawVer, &v); err != nil || v < 1 {
			return env, fmt.Errorf("%w: _schema_version must be an integer >= 1", ErrInvalidProps)
		}
		env.SchemaVersion = v
	}
	if rawSearch, ok := obj["_search_text"]; ok && !isJSONNull(rawSearch) {
		var s string
		if err := json.Unmarshal(rawSearch, &s); err != nil {
			return env, fmt.Errorf("%w: _search_text must be a string", ErrInvalidProps)
		}
		if len(s) > MaxPluginSearchTextBytes {
			return env, fmt.Errorf("%w: _search_text exceeds %d bytes", ErrInvalidProps, MaxPluginSearchTextBytes)
		}
		if err := validateTextValue(s); err != nil {
			return env, fmt.Errorf("%w: invalid _search_text: %v", ErrInvalidProps, err)
		}
		env.SearchText = s
	}
	if rawMD, ok := obj["_markdown"]; ok && !isJSONNull(rawMD) {
		var s string
		if err := json.Unmarshal(rawMD, &s); err != nil {
			return env, fmt.Errorf("%w: _markdown must be a string", ErrInvalidProps)
		}
		if len(s) > MaxPluginMarkdownBytes {
			return env, fmt.Errorf("%w: _markdown exceeds %d bytes", ErrInvalidProps, MaxPluginMarkdownBytes)
		}
		if err := validateTextValue(s); err != nil {
			return env, fmt.Errorf("%w: invalid _markdown: %v", ErrInvalidProps, err)
		}
		env.Markdown = s
	}
	if rawPrev, ok := obj["_preview_file_id"]; ok && !isJSONNull(rawPrev) {
		var fid string
		if err := json.Unmarshal(rawPrev, &fid); err != nil {
			return env, fmt.Errorf("%w: _preview_file_id must be a string", ErrInvalidProps)
		}
		fid = strings.TrimSpace(fid)
		if fid != "" && !ids.IsValid(fid) {
			return env, fmt.Errorf("%w: _preview_file_id must be a valid UUID", ErrInvalidProps)
		}
		env.PreviewFileID = fid
	}
	if rawFiles, ok := obj["_file_ids"]; ok && !isJSONNull(rawFiles) {
		var fids []string
		if err := json.Unmarshal(rawFiles, &fids); err != nil {
			return env, fmt.Errorf("%w: _file_ids must be an array of strings", ErrInvalidProps)
		}
		if len(fids) > MaxPluginFileIDs {
			return env, fmt.Errorf("%w: _file_ids exceeds %d entries", ErrInvalidProps, MaxPluginFileIDs)
		}
		seen := make(map[string]bool, len(fids))
		clean := make([]string, 0, len(fids))
		for _, fid := range fids {
			fid = strings.TrimSpace(fid)
			if fid == "" {
				continue
			}
			if !ids.IsValid(fid) {
				return env, fmt.Errorf("%w: _file_ids entry %q must be a valid UUID", ErrInvalidProps, fid)
			}
			if !seen[fid] {
				seen[fid] = true
				clean = append(clean, fid)
			}
		}
		env.FileIDs = clean
	}
	return env, nil
}

// ExtractPluginEnvelope parses the reserved _* metadata keys from raw plugin props.
func ExtractPluginEnvelope(raw json.RawMessage) PluginEnvelope {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return PluginEnvelope{}
	}
	env, err := ValidatePluginEnvelope(obj)
	if err != nil {
		return PluginEnvelope{}
	}
	return env
}

// ExtractFileIDs returns deduplicated workspace file UUIDs referenced by any core or plugin block.
func ExtractFileIDs(blockType string, rawProps json.RawMessage) []string {
	if len(bytes.TrimSpace(rawProps)) == 0 {
		return nil
	}
	if blockType == TypeImage || blockType == TypeFile {
		var media struct {
			FileID string `json:"file_id"`
		}
		if json.Unmarshal(rawProps, &media) == nil {
			if fid := strings.TrimSpace(media.FileID); fid != "" {
				return []string{fid}
			}
		}
		return nil
	}
	if IsKnown(blockType) {
		return nil
	}
	env := ExtractPluginEnvelope(rawProps)
	seen := make(map[string]bool)
	var out []string
	add := func(fid string) {
		fid = strings.TrimSpace(fid)
		if fid != "" && !seen[fid] {
			seen[fid] = true
			out = append(out, fid)
		}
	}
	add(env.PreviewFileID)
	for _, fid := range env.FileIDs {
		add(fid)
	}
	return out
}

// ExportMarkdown renders any core or plugin block into portable Markdown for workspace export.
func ExportMarkdown(blockType string, rawProps json.RawMessage, plainText string, depth int) string {
	if depth < 0 {
		depth = 0
	}
	indent := strings.Repeat("  ", depth)
	switch blockType {
	case TypeHeading:
		var p HeadingProps
		_ = json.Unmarshal(rawProps, &p)
		lvl := p.Level
		if lvl < 1 || lvl > 3 {
			lvl = 2
		}
		txt := plainText
		if txt == "" && len(p.Text) > 0 {
			txt = PlainText(p.Text)
		}
		return strings.Repeat("#", lvl) + " " + txt + "\n\n"
	case TypeBulletList:
		var p BulletListProps
		_ = json.Unmarshal(rawProps, &p)
		var sb strings.Builder
		for _, it := range p.Items {
			sb.WriteString(strings.Repeat("  ", depth+it.Depth))
			sb.WriteString("- ")
			sb.WriteString(PlainText(it.Text))
			sb.WriteByte('\n')
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		return sb.String()
	case TypeNumberedList:
		var p NumberedListProps
		_ = json.Unmarshal(rawProps, &p)
		start := p.Start
		if start < 1 {
			start = 1
		}
		var counters [maxListItemDepth + 1]int
		var sb strings.Builder
		for _, it := range p.Items {
			d := it.Depth
			if d < 0 {
				d = 0
			} else if d >= len(counters) {
				d = len(counters) - 1
			}
			if d >= 0 && d < len(counters) {
				for k := d + 1; k < len(counters); k++ {
					counters[k] = 0
				}
				if counters[d] == 0 { // #nosec G602 -- d is clamped and bounds-checked against len(counters)
					if d == 0 {
						counters[d] = start // #nosec G602 -- d is bounds-checked
					} else {
						counters[d] = 1 // #nosec G602 -- d is bounds-checked
					}
				} else {
					counters[d]++ // #nosec G602 -- d is bounds-checked
				}
				sb.WriteString(strings.Repeat("  ", depth+d))
				sb.WriteString(fmt.Sprintf("%d. %s\n", counters[d], PlainText(it.Text))) // #nosec G602 -- d is bounds-checked
			}
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		return sb.String()
	case TypeTodo:
		var p TodoProps
		_ = json.Unmarshal(rawProps, &p)
		if len(p.Items) > 0 {
			var sb strings.Builder
			for _, it := range p.Items {
				mark := " "
				if it.Checked {
					mark = "x"
				}
				sb.WriteString(strings.Repeat("  ", depth+it.Depth))
				sb.WriteString("- [")
				sb.WriteString(mark)
				sb.WriteString("] ")
				sb.WriteString(PlainText(it.Text))
				sb.WriteByte('\n')
			}
			return sb.String()
		}
		mark := " "
		if p.Checked {
			mark = "x"
		}
		txt := plainText
		if txt == "" && len(p.Text) > 0 {
			txt = PlainText(p.Text)
		}
		return indent + "- [" + mark + "] " + txt + "\n"
	case TypeCode:
		var p CodeProps
		_ = json.Unmarshal(rawProps, &p)
		body := p.Code
		if body == "" {
			body = plainText
		}
		return "```" + p.Language + "\n" + body + "\n```\n\n"
	case TypeDivider:
		return "---\n\n"
	case TypeCallout:
		txt := plainText
		if txt == "" {
			var p CalloutProps
			if json.Unmarshal(rawProps, &p) == nil {
				txt = PlainText(p.Text)
			}
		}
		return "> " + txt + "\n\n"
	case TypeToggle:
		var p ToggleProps
		_ = json.Unmarshal(rawProps, &p)
		txt := plainText
		if txt == "" && len(p.Text) > 0 {
			txt = PlainText(p.Text)
		}
		openAttr := ""
		if p.Open {
			openAttr = " open"
		}
		return indent + "<details" + openAttr + "><summary>" + html.EscapeString(txt) + "</summary></details>\n\n"
	case TypeBlockquote:
		txt := plainText
		if txt == "" {
			var p BlockquoteProps
			if json.Unmarshal(rawProps, &p) == nil {
				txt = PlainText(p.Text)
			}
		}
		lines := strings.Split(txt, "\n")
		for i, line := range lines {
			lines[i] = "> " + line
		}
		return strings.Join(lines, "\n") + "\n\n"
	case TypeEquation:
		var p EquationProps
		_ = json.Unmarshal(rawProps, &p)
		expr := p.Expression
		if expr == "" {
			expr = plainText
		}
		return "$$\n" + expr + "\n$$\n\n"
	case TypeTOC:
		return "<!-- toc -->\n\n"
	case TypeBookmark:
		var p BookmarkProps
		_ = json.Unmarshal(rawProps, &p)
		if p.URL == "" {
			return ""
		}
		label := p.Title
		if label == "" {
			label = p.URL
		}
		return "[" + label + "](" + p.URL + ")\n\n"
	case TypeColumnList, TypeColumn:
		return ""
	case TypeTable:
		var p TableProps
		if json.Unmarshal(rawProps, &p) != nil || len(p.Rows) == 0 {
			return ""
		}
		var sb strings.Builder
		for ri, row := range p.Rows {
			sb.WriteString("|")
			for _, cell := range row {
				cellTxt := strings.ReplaceAll(strings.ReplaceAll(SpansToMarkdown(cell), "|", "\\|"), "\n", " ")
				sb.WriteString(" ")
				sb.WriteString(cellTxt)
				sb.WriteString(" |")
			}
			sb.WriteByte('\n')
			if ri == 0 && p.Header {
				sb.WriteString("|")
				for range row {
					sb.WriteString(" --- |")
				}
				sb.WriteByte('\n')
			}
		}
		sb.WriteByte('\n')
		return sb.String()
	case TypeImage:
		var p ImageProps
		if json.Unmarshal(rawProps, &p) == nil && p.FileID != "" {
			alt := p.Alt
			if alt == "" {
				alt = p.Caption
			}
			return fmt.Sprintf("![%s](/f/%s)\n\n", alt, p.FileID)
		}
	case TypeFile:
		var p FileProps
		if json.Unmarshal(rawProps, &p) == nil && p.FileID != "" {
			name := p.Name
			if name == "" {
				name = "Attachment"
			}
			return fmt.Sprintf("[%s](/f/%s)\n\n", name, p.FileID)
		}
	default:
		if !IsKnown(blockType) {
			env := ExtractPluginEnvelope(rawProps)
			if strings.TrimSpace(env.Markdown) != "" {
				return strings.TrimRight(env.Markdown, "\n") + "\n\n"
			}
			if strings.TrimSpace(env.SearchText) != "" {
				return indent + env.SearchText + "\n\n"
			}
		}
	}
	if plainText != "" {
		return indent + plainText + "\n\n"
	}
	return ""
}

// ValidatePluginManifest validates a plugin manifest.json payload.
func ValidatePluginManifest(raw []byte) (PluginManifest, error) {
	var m PluginManifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("%w: %v", ErrInvalidPluginManifest, err)
	}
	if m.APIVersion != PluginAPIVersion {
		return m, fmt.Errorf("%w: unsupported api_version %d (want %d)", ErrInvalidPluginManifest, m.APIVersion, PluginAPIVersion)
	}
	if !pluginTypeRe.MatchString(m.Type) {
		return m, fmt.Errorf("%w: invalid type %q", ErrInvalidPluginManifest, m.Type)
	}
	if IsKnown(m.Type) {
		return m, fmt.Errorf("%w: plugin type %q cannot shadow a core block type", ErrInvalidPluginManifest, m.Type)
	}
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" || utf8.RuneCountInString(m.Name) > 40 || validateTextValue(m.Name) != nil {
		return m, fmt.Errorf("%w: invalid name %q", ErrInvalidPluginManifest, m.Name)
	}
	if m.Group == "" {
		m.Group = "advanced"
	}
	if utf8.RuneCountInString(m.Group) > 32 || validateTextValue(m.Group) != nil {
		return m, fmt.Errorf("%w: invalid group %q", ErrInvalidPluginManifest, m.Group)
	}
	if m.Sandbox == "" {
		m.Sandbox = "trusted"
	}
	if m.Sandbox != "trusted" {
		return m, fmt.Errorf("%w: unsupported sandbox mode %q (v1 supports trusted only)", ErrInvalidPluginManifest, m.Sandbox)
	}
	cleanEntry, err := validateRelativeAssetPath(m.Entry, ".js")
	if err != nil {
		return m, fmt.Errorf("%w: entry: %v", ErrInvalidPluginManifest, err)
	}
	m.Entry = cleanEntry
	if strings.TrimSpace(m.Style) != "" {
		cleanStyle, err := validateRelativeAssetPath(m.Style, ".css")
		if err != nil {
			return m, fmt.Errorf("%w: style: %v", ErrInvalidPluginManifest, err)
		}
		m.Style = cleanStyle
	}
	if m.TrailingParagraph == nil {
		t := true
		m.TrailingParagraph = &t
	}
	if m.ReadOnlyCapable == nil {
		t := true
		m.ReadOnlyCapable = &t
	}
	return m, nil
}

func validateRelativeAssetPath(p, requiredExt string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.Contains(p, "\x00") {
		return "", fmt.Errorf("invalid asset path %q", p)
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("path escapes plugin root: %q", p)
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), requiredExt) {
		return "", fmt.Errorf("expected %s extension, got %q", requiredExt, cleaned)
	}
	return cleaned, nil
}

// DiscoverEmbeddedPlugins scans embedded block plugin manifests under baseDir (e.g. "static/blocks").
func DiscoverEmbeddedPlugins(fsys fs.FS, baseDir string) ([]PluginManifest, error) {
	if fsys == nil {
		return nil, nil
	}
	entries, err := fs.ReadDir(fsys, baseDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []PluginManifest
	seenTypes := make(map[string]bool)
	for _, ent := range entries {
		if !ent.IsDir() || !pluginDirIDRe.MatchString(ent.Name()) {
			continue
		}
		manifestPath := path.Join(baseDir, ent.Name(), "manifest.json")
		raw, rerr := fs.ReadFile(fsys, manifestPath)
		if rerr != nil {
			if errors.Is(rerr, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read embedded plugin %s: %w", ent.Name(), rerr)
		}
		m, verr := ValidatePluginManifest(raw)
		if verr != nil {
			return nil, fmt.Errorf("embedded plugin %s: %w", ent.Name(), verr)
		}
		if seenTypes[m.Type] {
			return nil, fmt.Errorf("duplicate embedded plugin type %q", m.Type)
		}
		if _, serr := fs.Stat(fsys, path.Join(baseDir, ent.Name(), m.Entry)); serr != nil {
			return nil, fmt.Errorf("embedded plugin %s missing entry %s: %w", ent.Name(), m.Entry, serr)
		}
		m.ID = ent.Name()
		m.Source = "builtin"
		m.EntryURL = "/" + path.Join(baseDir, ent.Name(), m.Entry)
		if m.Style != "" {
			if _, serr := fs.Stat(fsys, path.Join(baseDir, ent.Name(), m.Style)); serr != nil {
				return nil, fmt.Errorf("embedded plugin %s missing style %s: %w", ent.Name(), m.Style, serr)
			}
			m.StyleURL = "/" + path.Join(baseDir, ent.Name(), m.Style)
		}
		seenTypes[m.Type] = true
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out, nil
}

// DiscoverDiskPlugins scans operator-installed block plugins under pluginsDir (e.g. "$METIS_DATA_DIR/plugins").
// Returns discovered manifests and a safe id -> absolute directory map.
func DiscoverDiskPlugins(pluginsDir string) ([]PluginManifest, map[string]string, error) {
	pluginsDir = strings.TrimSpace(pluginsDir)
	if pluginsDir == "" {
		return nil, nil, nil
	}
	absRoot, err := filepath.Abs(pluginsDir)
	if err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir(absRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	var out []PluginManifest
	dirs := make(map[string]string)
	seenTypes := make(map[string]bool)
	for _, ent := range entries {
		if !ent.IsDir() || !pluginDirIDRe.MatchString(ent.Name()) {
			continue
		}
		plugDir := filepath.Join(absRoot, ent.Name())
		resolvedDir, rerr := filepath.EvalSymlinks(plugDir)
		if rerr != nil {
			continue
		}
		resolvedRoot, _ := filepath.EvalSymlinks(absRoot)
		if resolvedRoot == "" {
			resolvedRoot = absRoot
		}
		if !strings.HasPrefix(resolvedDir, resolvedRoot+string(filepath.Separator)) {
			continue
		}
		manifestPath := filepath.Join(resolvedDir, "manifest.json")
		raw, rerr := os.ReadFile(manifestPath) // #nosec G304 -- resolvedDir is verified inside operator-owned pluginsDir
		if rerr != nil {
			if errors.Is(rerr, os.ErrNotExist) {
				continue
			}
			return nil, nil, fmt.Errorf("read disk plugin %s: %w", ent.Name(), rerr)
		}
		m, verr := ValidatePluginManifest(raw)
		if verr != nil {
			return nil, nil, fmt.Errorf("disk plugin %s: %w", ent.Name(), verr)
		}
		if seenTypes[m.Type] {
			return nil, nil, fmt.Errorf("duplicate disk plugin type %q", m.Type)
		}
		entryFull := filepath.Join(resolvedDir, filepath.FromSlash(m.Entry))
		if st, serr := os.Stat(entryFull); serr != nil || st.IsDir() {
			return nil, nil, fmt.Errorf("disk plugin %s missing entry %s", ent.Name(), m.Entry)
		}
		m.ID = ent.Name()
		m.Source = "disk"
		m.EntryURL = "/plugins/" + ent.Name() + "/" + m.Entry
		if m.Style != "" {
			styleFull := filepath.Join(resolvedDir, filepath.FromSlash(m.Style))
			if st, serr := os.Stat(styleFull); serr != nil || st.IsDir() {
				return nil, nil, fmt.Errorf("disk plugin %s missing style %s", ent.Name(), m.Style)
			}
			m.StyleURL = "/plugins/" + ent.Name() + "/" + m.Style
		}
		seenTypes[m.Type] = true
		dirs[m.ID] = resolvedDir
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out, dirs, nil
}

func isJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}
