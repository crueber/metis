package block

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/ids"
)

const (
	// Inline kinds produced by ParseMarkdownDocument.
	inlineKindText     = "text"
	inlineKindCode     = "code"
	inlineKindMath     = "math"
	inlineKindLink     = "link"
	inlineKindWikilink = "wikilink"
	inlineKindImage    = "image"
	inlineKindEmbed    = "embed"

	maxImportParagraphChunkBytes = 32 * 1024
)

var (
	notionTrailingUUIDRe  = regexp.MustCompile(`^(.*\S)\s+[0-9a-fA-F]{32}$`)
	notionOnlyUUIDRe      = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	atxHeadingRe          = regexp.MustCompile(`^(#{1,6})(?:[ \t]+(.*))?$`)
	calloutHeaderRe       = regexp.MustCompile(`^\[!([A-Za-z0-9_-]+)\]([+-])?(?:[ \t]+(.*))?$`)
	todoLineRe            = regexp.MustCompile(`^[-*+][ \t]+\[([ xX])\](?:[ \t]+(.*))?$`)
	bulletLineRe          = regexp.MustCompile(`^[-*+][ \t]+(.*)$`)
	numberedLineRe        = regexp.MustCompile(`^(\d{1,6})[.)][ \t]+(.*)$`)
	tableSepCellRe        = regexp.MustCompile(`^:?-{1,}:?$`)
	uriSchemeRe           = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	detailsSummaryRe      = regexp.MustCompile(`(?is)^<details(?:\s+([^>]*))?>\s*<summary(?:\s+[^>]*)?>(.*?)</summary>(.*)</details>\s*$`)
	detailsOpenPrefixRe   = regexp.MustCompile(`(?is)^<details(?:\s+([^>]*))?>`)
	detailsSummaryInnerRe = regexp.MustCompile(`(?is)^\s*<summary(?:\s+[^>]*)?>(.*?)</summary>(.*)$`)
	detailsTagTokenRe     = regexp.MustCompile(`(?is)<details(?:\s+[^>]*)?>|</details\s*>`)
)

// ParsedInline represents a parsed inline element prior to link/media resolution.
type ParsedInline struct {
	Kind     string   `json:"kind"`
	Text     string   `json:"text"`
	Marks    []string `json:"marks,omitempty"`
	Target   string   `json:"target,omitempty"`
	Fragment string   `json:"fragment,omitempty"`
}

// ParsedListItem represents a single parsed list item before span resolution.
type ParsedListItem struct {
	Inlines []ParsedInline `json:"inlines"`
	Checked bool           `json:"checked,omitempty"`
	Depth   int            `json:"depth,omitempty"`
}

// ParsedMarkdownBlock represents an intermediate parsed Markdown block prior to link/media resolution.
type ParsedMarkdownBlock struct {
	Type       string                `json:"type"`
	Level      int                   `json:"level,omitempty"`
	Start      int                   `json:"start,omitempty"`
	Icon       string                `json:"icon,omitempty"`
	Tone       string                `json:"tone,omitempty"`
	Language   string                `json:"language,omitempty"`
	Code       string                `json:"code,omitempty"`
	Expression string                `json:"expression,omitempty"`
	Open       bool                  `json:"open,omitempty"`
	Header     bool                  `json:"header,omitempty"`
	Inlines    []ParsedInline        `json:"inlines,omitempty"`
	Items      []ParsedListItem      `json:"items,omitempty"`
	Rows       [][][]ParsedInline    `json:"rows,omitempty"`
	MediaRef   string                `json:"media_ref,omitempty"`
	MediaAlt   string                `json:"media_alt,omitempty"`
	Children   []ParsedMarkdownBlock `json:"children,omitempty"`
}

// ParsedMarkdownDoc holds document-level metadata and parsed blocks from a Markdown file.
type ParsedMarkdownDoc struct {
	Title       string                `json:"title,omitempty"`
	Icon        string                `json:"icon,omitempty"`
	Cover       string                `json:"cover,omitempty"`
	Frontmatter map[string]string     `json:"frontmatter,omitempty"`
	PromotedH1  bool                  `json:"promoted_h1,omitempty"`
	Blocks      []ParsedMarkdownBlock `json:"blocks,omitempty"`
}

// ImportedBlock is a validated, normalized core block ready for persistence.
type ImportedBlock struct {
	Type      string          `json:"type"`
	Props     json.RawMessage `json:"props"`
	PlainText string          `json:"plain_text,omitempty"`
	Children  []ImportedBlock `json:"children,omitempty"`
}

// StripNotionUUID strips an optional .md/.csv extension and a trailing whitespace + 32-hex-char
// Notion export ID from name. Filenames whose entire stem is a 32-hex UUID are preserved cleanly.
func StripNotionUUID(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasSuffix(lower, ".md") {
		s = s[:len(s)-3]
	} else if strings.HasSuffix(lower, ".csv") {
		s = s[:len(s)-4]
	}
	s = strings.TrimSpace(s)
	if notionOnlyUUIDRe.MatchString(s) {
		return s
	}
	if m := notionTrailingUUIDRe.FindStringSubmatch(s); len(m) == 2 {
		prefix := strings.TrimSpace(m[1])
		if prefix != "" {
			return prefix
		}
	}
	return s
}

// ParseMarkdownDocument parses Markdown (Notion exports, Obsidian notes, and standard GFM)
// into a structured ParsedMarkdownDoc with optional YAML frontmatter and intermediate blocks.
func ParseMarkdownDocument(raw string) ParsedMarkdownDoc {
	text := sanitizeImportText(strings.TrimPrefix(raw, "\uFEFF"))
	lines := strings.Split(text, "\n")

	var doc ParsedMarkdownDoc
	startIdx := 0
	if fm, consumed, ok := parseYAMLFrontmatter(lines); ok {
		doc.Frontmatter = fm
		startIdx = consumed
		if t := strings.TrimSpace(fm["title"]); t != "" {
			doc.Title = sanitizeSingleLine(t)
		}
		if ic := strings.TrimSpace(fm["icon"]); ic != "" {
			doc.Icon = truncateRunes(sanitizeSingleLine(ic), maxIconRunes)
		}
		if cv := strings.TrimSpace(fm["cover"]); cv != "" {
			doc.Cover = sanitizeSingleLine(cv)
		}
	}

	doc.Blocks = parseMarkdownBlocks(lines[startIdx:])

	if doc.Title == "" && len(doc.Blocks) > 0 && doc.Blocks[0].Type == TypeHeading && doc.Blocks[0].Level == 1 {
		h1Text := strings.TrimSpace(parsedInlinesPlainText(doc.Blocks[0].Inlines))
		if h1Text != "" {
			doc.Title = sanitizeSingleLine(h1Text)
			doc.PromotedH1 = true
			doc.Blocks = doc.Blocks[1:]
		}
	} else if doc.Title != "" && len(doc.Blocks) > 0 && doc.Blocks[0].Type == TypeHeading && doc.Blocks[0].Level == 1 {
		h1Norm := strings.Join(strings.Fields(sanitizeSingleLine(parsedInlinesPlainText(doc.Blocks[0].Inlines))), " ")
		titleNorm := strings.Join(strings.Fields(doc.Title), " ")
		if h1Norm != "" && strings.EqualFold(h1Norm, titleNorm) {
			doc.Blocks = doc.Blocks[1:]
		}
	}
	return doc
}

// ResolveMarkdownBlocks resolves links and media references in doc into validated Metis blocks.
// Every returned block is guaranteed to pass block.Validate without error.
func ResolveMarkdownBlocks(
	doc ParsedMarkdownDoc,
	resolveLink func(target string) (href, pageID, label string, ok bool),
	resolveMedia func(ref string) (fileID, mime, name string, ok bool),
) []ImportedBlock {
	var out []ImportedBlock
	for _, b := range doc.Blocks {
		out = append(out, resolveParsedBlock(b, resolveLink, resolveMedia)...)
	}
	return out
}

func parseYAMLFrontmatter(lines []string) (map[string]string, int, bool) {
	if len(lines) < 2 {
		return nil, 0, false
	}
	if strings.TrimSpace(lines[0]) != "---" {
		return nil, 0, false
	}
	endIdx := -1
	for i := 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "---" || trimmed == "..." {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return nil, 0, false
	}

	fm := make(map[string]string)
	var currentListKey string
	var listItems []string
	flushList := func() {
		if currentListKey != "" && len(listItems) > 0 {
			fm[currentListKey] = strings.Join(listItems, ", ")
		}
		currentListKey = ""
		listItems = nil
	}

	for i := 1; i < endIdx; i++ {
		rawLine := lines[i]
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			if len(fm) == 0 {
				return nil, 0, false
			}
			continue
		}
		if strings.HasPrefix(trimmed, "- ") && currentListKey != "" {
			item := unquoteYAMLValue(strings.TrimSpace(trimmed[2:]))
			if item != "" {
				listItems = append(listItems, item)
			}
			continue
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			// Not valid key: value YAML (e.g. normal markdown between two --- dividers).
			return nil, 0, false
		}
		key := strings.ToLower(strings.TrimSpace(trimmed[:colon]))
		if key == "" || strings.ContainsAny(key, " \t#[]") {
			return nil, 0, false
		}
		flushList()
		val := strings.TrimSpace(trimmed[colon+1:])
		if val == "" {
			currentListKey = key
			fm[key] = ""
			continue
		}
		if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
			inner := strings.TrimSpace(val[1 : len(val)-1])
			if inner == "" {
				fm[key] = ""
				continue
			}
			parts := strings.Split(inner, ",")
			clean := make([]string, 0, len(parts))
			for _, p := range parts {
				if v := unquoteYAMLValue(strings.TrimSpace(p)); v != "" {
					clean = append(clean, v)
				}
			}
			fm[key] = strings.Join(clean, ", ")
			continue
		}
		fm[key] = unquoteYAMLValue(val)
	}
	flushList()
	if len(fm) == 0 {
		return nil, 0, false
	}
	return fm, endIdx + 1, true
}

func unquoteYAMLValue(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			inner := s[1 : len(s)-1]
			if s[0] == '"' {
				inner = strings.ReplaceAll(inner, `\"`, `"`)
				inner = strings.ReplaceAll(inner, `\\`, `\`)
			} else {
				inner = strings.ReplaceAll(inner, `''`, `'`)
			}
			return inner
		}
	}
	return s
}

func parseMarkdownBlocks(lines []string) []ParsedMarkdownBlock {
	var blocks []ParsedMarkdownBlock
	i := 0
	for i < len(lines) {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			i++
			continue
		}

		// HTML TOC marker or standalone HTML comment.
		if strings.HasPrefix(trimmed, "<!--") && strings.HasSuffix(trimmed, "-->") {
			inner := strings.ToLower(strings.TrimSpace(trimmed[4 : len(trimmed)-3]))
			if inner == "toc" {
				blocks = append(blocks, ParsedMarkdownBlock{Type: TypeTOC})
			}
			i++
			continue
		}

		// Single-line or multi-line <details><summary>...</summary>...</details> toggle round-trip.
		if toggleBlock, nextIdx, ok := parseDetailsBlock(lines, i); ok {
			blocks = append(blocks, toggleBlock)
			i = nextIdx
			continue
		}

		// Fenced code block (``` or ~~~).
		if fenceChar, fenceLen, lang, ok := parseFenceStart(lines[i]); ok {
			var body []string
			i++
			for i < len(lines) {
				if isFenceEnd(lines[i], fenceChar, fenceLen) {
					i++
					break
				}
				body = append(body, lines[i])
				i++
			}
			codeBody := strings.Join(body, "\n")
			lowerLang := strings.ToLower(lang)
			if lowerLang == "math" || lowerLang == "latex" {
				blocks = append(blocks, ParsedMarkdownBlock{
					Type:       TypeEquation,
					Expression: strings.TrimSpace(codeBody),
				})
			} else {
				blocks = append(blocks, ParsedMarkdownBlock{
					Type:     TypeCode,
					Language: lang,
					Code:     codeBody,
				})
			}
			continue
		}

		// Display math block ($$ ... $$).
		if strings.HasPrefix(trimmed, "$$") {
			if len(trimmed) > 4 && strings.HasSuffix(trimmed, "$$") {
				expr := strings.TrimSpace(trimmed[2 : len(trimmed)-2])
				blocks = append(blocks, ParsedMarkdownBlock{
					Type:       TypeEquation,
					Expression: expr,
				})
				i++
				continue
			}
			var body []string
			firstRem := strings.TrimSpace(trimmed[2:])
			if firstRem != "" {
				body = append(body, firstRem)
			}
			i++
			for i < len(lines) {
				curTrim := strings.TrimSpace(lines[i])
				if curTrim == "$$" {
					i++
					break
				}
				if strings.HasSuffix(curTrim, "$$") {
					if rem := strings.TrimSpace(curTrim[:len(curTrim)-2]); rem != "" {
						body = append(body, rem)
					}
					i++
					break
				}
				body = append(body, lines[i])
				i++
			}
			blocks = append(blocks, ParsedMarkdownBlock{
				Type:       TypeEquation,
				Expression: strings.TrimSpace(strings.Join(body, "\n")),
			})
			continue
		}

		// Horizontal rule / divider.
		if isHorizontalRule(trimmed) {
			blocks = append(blocks, ParsedMarkdownBlock{Type: TypeDivider})
			i++
			continue
		}

		// ATX heading (# .. ######).
		if m := atxHeadingRe.FindStringSubmatch(trimUpTo3Spaces(lines[i])); len(m) == 3 {
			level := len(m[1])
			if level > 3 {
				level = 3
			}
			headingText := stripTrailingATXHashes(strings.TrimSpace(m[2]))
			blocks = append(blocks, ParsedMarkdownBlock{
				Type:    TypeHeading,
				Level:   level,
				Inlines: parseInlineSpans(headingText),
			})
			i++
			continue
		}

		// Callout or Blockquote (> ...).
		if strings.HasPrefix(trimUpTo3Spaces(lines[i]), ">") {
			var qLines []string
			for i < len(lines) {
				lt := trimUpTo3Spaces(lines[i])
				if !strings.HasPrefix(lt, ">") {
					break
				}
				qLines = append(qLines, stripBlockquotePrefix(lt))
				i++
			}
			blocks = append(blocks, parseQuoteOrCallout(qLines))
			continue
		}

		// GFM pipe table.
		if i+1 < len(lines) && looksLikeTableHeader(lines[i], lines[i+1]) {
			headerCells := splitTableRow(lines[i])
			rows := [][][]ParsedInline{parseTableRowInlines(headerCells)}
			i += 2
			for i < len(lines) {
				rt := strings.TrimSpace(lines[i])
				if rt == "" || !strings.Contains(rt, "|") || isHorizontalRule(rt) {
					break
				}
				if _, _, _, isFence := parseFenceStart(lines[i]); isFence {
					break
				}
				if atxHeadingRe.MatchString(trimUpTo3Spaces(lines[i])) || strings.HasPrefix(trimUpTo3Spaces(lines[i]), ">") {
					break
				}
				rows = append(rows, parseTableRowInlines(splitTableRow(lines[i])))
				i++
			}
			blocks = append(blocks, ParsedMarkdownBlock{
				Type:   TypeTable,
				Header: true,
				Rows:   normalizeParsedTableRows(rows),
			})
			continue
		}

		// Lists (todo, bullet, numbered).
		if kind, _, _, _, ok := parseListLine(lines[i]); ok {
			listBlock, nextIdx := parseListBlock(lines, i, kind)
			blocks = append(blocks, listBlock)
			i = nextIdx
			continue
		}

		// Standalone image ![alt](src) or Obsidian embed ![[asset|alt]].
		if ref, alt, ok := parseStandaloneMediaLine(trimmed); ok {
			blocks = append(blocks, ParsedMarkdownBlock{
				Type:     TypeImage,
				MediaRef: ref,
				MediaAlt: alt,
			})
			i++
			continue
		}

		// Paragraph: accumulate contiguous plain lines until blank line or block boundary.
		var paraLines []string
		for i < len(lines) {
			cur := lines[i]
			ct := strings.TrimSpace(cur)
			if ct == "" {
				break
			}
			if len(paraLines) > 0 {
				if isBlockBoundaryStart(lines, i) {
					break
				}
			}
			paraLines = append(paraLines, ct)
			i++
		}
		if len(paraLines) > 0 {
			blocks = append(blocks, ParsedMarkdownBlock{
				Type:    TypeParagraph,
				Inlines: parseInlineSpans(strings.Join(paraLines, "\n")),
			})
		}
	}
	return blocks
}

func isBlockBoundaryStart(lines []string, i int) bool {
	trimmed := strings.TrimSpace(lines[i])
	if trimmed == "" {
		return true
	}
	if strings.HasPrefix(trimmed, "<!--") && strings.HasSuffix(trimmed, "-->") {
		return true
	}
	if _, _, _, ok := parseFenceStart(lines[i]); ok {
		return true
	}
	if strings.HasPrefix(trimmed, "$$") || isHorizontalRule(trimmed) {
		return true
	}
	lt := trimUpTo3Spaces(lines[i])
	if atxHeadingRe.MatchString(lt) || strings.HasPrefix(lt, ">") {
		return true
	}
	if i+1 < len(lines) && looksLikeTableHeader(lines[i], lines[i+1]) {
		return true
	}
	if _, _, _, _, ok := parseListLine(lines[i]); ok {
		return true
	}
	if _, _, ok := parseStandaloneMediaLine(trimmed); ok {
		return true
	}
	if _, _, ok := parseDetailsBlock(lines, i); ok {
		return true
	}
	return false
}

func hasOpenAttr(attrs string) bool {
	for _, field := range strings.Fields(strings.ToLower(strings.TrimSpace(attrs))) {
		if field == "open" || strings.HasPrefix(field, "open=") {
			return true
		}
	}
	return false
}

func parseDetailsBlock(lines []string, startIdx int) (ParsedMarkdownBlock, int, bool) {
	if startIdx < 0 || startIdx >= len(lines) {
		return ParsedMarkdownBlock{}, startIdx, false
	}
	trimmed := strings.TrimSpace(lines[startIdx])
	openMatch := detailsOpenPrefixRe.FindStringSubmatch(trimmed)
	if len(openMatch) != 2 {
		return ParsedMarkdownBlock{}, startIdx, false
	}
	isOpen := hasOpenAttr(openMatch[1])

	// Fast path: complete <details><summary>...</summary>...</details> on a single line
	// with balanced tags (no nested unclosed <details> inside).
	if m := detailsSummaryRe.FindStringSubmatch(trimmed); len(m) == 4 {
		bodyRaw := strings.TrimSpace(m[3])
		if !detailsTagTokenRe.MatchString(bodyRaw) {
			var children []ParsedMarkdownBlock
			if bodyRaw != "" {
				children = parseMarkdownBlocks(strings.Split(bodyRaw, "\n"))
			}
			return ParsedMarkdownBlock{
				Type:     TypeToggle,
				Open:     hasOpenAttr(m[1]),
				Inlines:  parseInlineSpans(sanitizeSingleLine(m[2])),
				Children: children,
			}, startIdx + 1, true
		}
	}

	depth := 1
	inFence := false
	var fenceChar byte
	var fenceLen int
	var innerLines []string

	firstRem := trimmed[len(openMatch[0]):]
	if firstRem != "" {
		// Check if firstRem itself closes or nests <details> on the opening line.
		if endLine, closed := scanDetailsTagDepth(firstRem, &depth); closed {
			innerLines = append(innerLines, endLine)
			return buildDetailsToggleBlock(isOpen, innerLines), startIdx + 1, true
		}
		innerLines = append(innerLines, firstRem)
	}

	endIdx := -1
	for j := startIdx + 1; j < len(lines); j++ {
		line := lines[j]
		if !inFence {
			if ch, flen, _, ok := parseFenceStart(line); ok {
				inFence = true
				fenceChar = ch
				fenceLen = flen
				innerLines = append(innerLines, line)
				continue
			}
		} else {
			innerLines = append(innerLines, line)
			if isFenceEnd(line, fenceChar, fenceLen) {
				inFence = false
			}
			continue
		}

		if beforeClose, closed := scanDetailsTagDepth(line, &depth); closed {
			if strings.TrimSpace(beforeClose) != "" {
				innerLines = append(innerLines, beforeClose)
			}
			endIdx = j + 1
			break
		}
		innerLines = append(innerLines, line)
	}

	if endIdx < 0 || depth != 0 {
		return ParsedMarkdownBlock{}, startIdx, false
	}

	return buildDetailsToggleBlock(isOpen, innerLines), endIdx, true
}

func scanDetailsTagDepth(line string, depth *int) (beforeClose string, closed bool) {
	locs := detailsTagTokenRe.FindAllStringIndex(line, -1)
	for _, loc := range locs {
		tok := strings.ToLower(line[loc[0]:loc[1]])
		if strings.HasPrefix(tok, "</details") {
			*depth--
			if *depth == 0 {
				return line[:loc[0]], true
			}
		} else {
			*depth++
		}
	}
	return line, false
}

func buildDetailsToggleBlock(isOpen bool, innerLines []string) ParsedMarkdownBlock {
	inner := strings.Join(innerLines, "\n")
	summaryText := "Toggle"
	bodyRaw := inner
	if sm := detailsSummaryInnerRe.FindStringSubmatch(inner); len(sm) == 3 {
		if s := sanitizeSingleLine(sm[1]); s != "" {
			summaryText = s
		} else {
			summaryText = ""
		}
		bodyRaw = sm[2]
	}

	bodyLines := dedentCommonIndent(strings.Split(strings.Trim(bodyRaw, "\n"), "\n"))
	var children []ParsedMarkdownBlock
	if len(bodyLines) > 0 && !(len(bodyLines) == 1 && strings.TrimSpace(bodyLines[0]) == "") {
		children = parseMarkdownBlocks(bodyLines)
	}

	return ParsedMarkdownBlock{
		Type:     TypeToggle,
		Open:     isOpen,
		Inlines:  parseInlineSpans(summaryText),
		Children: children,
	}
}

func dedentCommonIndent(lines []string) []string {
	minSpaces := -1
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		n := 0
		for n < len(l) && l[n] == ' ' {
			n++
		}
		if minSpaces == -1 || n < minSpaces {
			minSpaces = n
		}
	}
	if minSpaces <= 0 {
		return lines
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if strings.TrimSpace(l) == "" {
			out[i] = ""
			continue
		}
		if len(l) >= minSpaces {
			out[i] = l[minSpaces:]
		} else {
			out[i] = l
		}
	}
	return out
}

func parseFenceStart(line string) (char byte, length int, lang string, ok bool) {
	lt := trimUpTo3Spaces(line)
	if len(lt) < 3 {
		return 0, 0, "", false
	}
	ch := lt[0]
	if ch != '`' && ch != '~' {
		return 0, 0, "", false
	}
	n := 0
	for n < len(lt) && lt[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, "", false
	}
	info := strings.TrimSpace(lt[n:])
	if ch == '`' && strings.ContainsRune(info, '`') {
		return 0, 0, "", false
	}
	if fields := strings.Fields(info); len(fields) > 0 {
		lang = fields[0]
	}
	return ch, n, lang, true
}

func isFenceEnd(line string, char byte, minLen int) bool {
	lt := trimUpTo3Spaces(line)
	if len(lt) < minLen {
		return false
	}
	n := 0
	for n < len(lt) && lt[n] == char {
		n++
	}
	if n < minLen {
		return false
	}
	return strings.TrimSpace(lt[n:]) == ""
}

func isHorizontalRule(trimmed string) bool {
	var marker rune
	count := 0
	for _, r := range trimmed {
		if r == ' ' || r == '\t' {
			continue
		}
		if r != '-' && r != '*' && r != '_' {
			return false
		}
		if marker == 0 {
			marker = r
		} else if r != marker {
			return false
		}
		count++
	}
	return count >= 3
}

func trimUpTo3Spaces(s string) string {
	n := 0
	for n < 3 && n < len(s) && s[n] == ' ' {
		n++
	}
	return s[n:]
}

func stripTrailingATXHashes(s string) string {
	trimmed := strings.TrimRight(s, " \t")
	if !strings.HasSuffix(trimmed, "#") {
		return trimmed
	}
	withoutHashes := strings.TrimRight(trimmed, "#")
	if withoutHashes == "" || strings.HasSuffix(withoutHashes, " ") || strings.HasSuffix(withoutHashes, "\t") {
		return strings.TrimRight(withoutHashes, " \t")
	}
	return trimmed
}

func stripBlockquotePrefix(lt string) string {
	if !strings.HasPrefix(lt, ">") {
		return lt
	}
	rest := lt[1:]
	if strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t") {
		rest = rest[1:]
	}
	return rest
}

func parseQuoteOrCallout(qLines []string) ParsedMarkdownBlock {
	if len(qLines) > 0 {
		first := strings.TrimSpace(qLines[0])
		if m := calloutHeaderRe.FindStringSubmatch(first); len(m) == 4 {
			icon, tone := mapObsidianCallout(m[1])
			title := strings.TrimSpace(m[3])
			body := strings.TrimSpace(strings.Join(qLines[1:], "\n"))

			var inlines []ParsedInline
			if title != "" {
				titleSpans := parseInlineSpans(title)
				if body != "" {
					for i := range titleSpans {
						titleSpans[i].Marks = appendMarkUnique(titleSpans[i].Marks, "b")
					}
					inlines = append(inlines, titleSpans...)
					inlines = append(inlines, ParsedInline{Kind: inlineKindText, Text: "\n"})
				} else {
					inlines = titleSpans
				}
			}
			if body != "" {
				inlines = append(inlines, parseInlineSpans(body)...)
			}
			return ParsedMarkdownBlock{
				Type:    TypeCallout,
				Icon:    icon,
				Tone:    tone,
				Inlines: inlines,
			}
		}
	}
	body := strings.TrimSpace(strings.Join(qLines, "\n"))
	return ParsedMarkdownBlock{
		Type:    TypeBlockquote,
		Inlines: parseInlineSpans(body),
	}
}

func mapObsidianCallout(kind string) (icon, tone string) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "note", "abstract", "summary", "tldr":
		return "note", "info"
	case "info", "todo":
		return "info", "info"
	case "tip", "hint":
		return "tip", "success"
	case "success", "check", "done":
		return "check", "success"
	case "warning", "caution", "attention", "question", "help", "faq":
		return "warning", "warning"
	case "danger", "error", "fail", "failure", "missing", "bug":
		return "warning", "danger"
	case "important", "example", "quote", "cite":
		return "note", "accent"
	default:
		return "info", "neutral"
	}
}

func looksLikeTableHeader(headerLine, sepLine string) bool {
	if !strings.Contains(headerLine, "|") || !strings.Contains(sepLine, "|") && !strings.Contains(sepLine, "-") {
		return false
	}
	headerCells := splitTableRow(headerLine)
	sepCells := splitTableRow(sepLine)
	if len(headerCells) == 0 || len(sepCells) == 0 || len(headerCells) != len(sepCells) {
		return false
	}
	for _, sc := range sepCells {
		if !tableSepCellRe.MatchString(strings.TrimSpace(sc)) {
			return false
		}
	}
	return true
}

func splitTableRow(line string) []string {
	s := strings.TrimPrefix(strings.TrimSpace(line), "|")
	if strings.HasSuffix(s, "|") && !isEscapedAt(s, len(s)-1) {
		s = s[:len(s)-1]
	}
	var cells []string
	var cur strings.Builder
	inCode := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\\' && i+1 < len(s) {
			if s[i+1] == '|' {
				cur.WriteByte('|')
				i++
				continue
			}
			cur.WriteByte(ch)
			cur.WriteByte(s[i+1])
			i++
			continue
		}
		if ch == '`' {
			inCode = !inCode
			cur.WriteByte(ch)
			continue
		}
		if ch == '|' && !inCode {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func isEscapedAt(s string, idx int) bool {
	bs := 0
	for i := idx - 1; i >= 0 && s[i] == '\\'; i-- {
		bs++
	}
	return bs%2 == 1
}

func parseTableRowInlines(cells []string) [][]ParsedInline {
	out := make([][]ParsedInline, len(cells))
	for i, c := range cells {
		out[i] = parseInlineSpans(c)
	}
	return out
}

func normalizeParsedTableRows(rows [][][]ParsedInline) [][][]ParsedInline {
	maxCols := 0
	for _, r := range rows {
		if len(r) > maxCols {
			maxCols = len(r)
		}
	}
	for i := range rows {
		for len(rows[i]) < maxCols {
			rows[i] = append(rows[i], nil)
		}
	}
	return rows
}

func countIndentSpaces(line string) (spaces int, rest string) {
	i := 0
	for i < len(line) {
		switch line[i] {
		case ' ':
			spaces++
			i++
		case '\t':
			spaces += 4
			i++
		default:
			return spaces, line[i:]
		}
	}
	return spaces, ""
}

func parseListLine(line string) (kind string, indent int, startNum int, checked bool, ok bool) {
	spaces, rest := countIndentSpaces(line)
	if rest == "" {
		return "", 0, 0, false, false
	}
	if isHorizontalRule(strings.TrimSpace(line)) {
		return "", 0, 0, false, false
	}
	if m := todoLineRe.FindStringSubmatch(rest); len(m) == 3 {
		chk := m[1] == "x" || m[1] == "X"
		return TypeTodo, spaces, 0, chk, true
	}
	if bulletLineRe.MatchString(rest) {
		return TypeBulletList, spaces, 0, false, true
	}
	if m := numberedLineRe.FindStringSubmatch(rest); len(m) == 3 {
		n, err := strconv.Atoi(m[1])
		if err != nil || n < 1 {
			n = 1
		}
		return TypeNumberedList, spaces, n, false, true
	}
	return "", 0, 0, false, false
}

func extractListItemBody(line, kind string) string {
	_, rest := countIndentSpaces(line)
	switch kind {
	case TypeTodo:
		if m := todoLineRe.FindStringSubmatch(rest); len(m) == 3 {
			return strings.TrimSpace(m[2])
		}
	case TypeBulletList:
		if m := bulletLineRe.FindStringSubmatch(rest); len(m) == 2 {
			return strings.TrimSpace(m[1])
		}
	case TypeNumberedList:
		if m := numberedLineRe.FindStringSubmatch(rest); len(m) == 3 {
			return strings.TrimSpace(m[2])
		}
	}
	return strings.TrimSpace(rest)
}

func parseListBlock(lines []string, startIdx int, initialKind string) (ParsedMarkdownBlock, int) {
	_, baseIndent, firstNum, _, _ := parseListLine(lines[startIdx])
	indentStack := []int{baseIndent}
	startVal := 1
	if initialKind == TypeNumberedList {
		startVal = firstNum
		if startVal < 1 {
			startVal = 1
		} else if startVal > 9999 {
			startVal = 9999
		}
	}

	var items []ParsedListItem
	i := startIdx
	for i < len(lines) {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			// Stop list on blank line unless next line is a clearly indented sub-item of same list.
			if i+1 < len(lines) {
				nextKind, nextIndent, _, _, nextOK := parseListLine(lines[i+1])
				if nextOK && nextIndent > baseIndent && (nextIndent > indentStack[0] || nextKind == initialKind) {
					i++
					continue
				}
			}
			break
		}

		itemKind, indent, _, checked, ok := parseListLine(lines[i])
		if !ok {
			// Continuation line if indented under current list item and not another block construct.
			spaces, _ := countIndentSpaces(lines[i])
			if len(items) > 0 && spaces > baseIndent && !isBlockBoundaryStart(lines, i) {
				prev := &items[len(items)-1]
				prev.Inlines = append(prev.Inlines, ParsedInline{Kind: inlineKindText, Text: " "})
				prev.Inlines = append(prev.Inlines, parseInlineSpans(trimmed)...)
				i++
				continue
			}
			break
		}

		// Top-level switch in list type starts a separate list block.
		if indent <= indentStack[0] && itemKind != initialKind {
			break
		}

		depth := computeIndentDepth(&indentStack, indent)
		body := extractListItemBody(lines[i], itemKind)
		if initialKind != TypeTodo && itemKind == TypeTodo {
			if checked {
				body = "[x] " + body
			} else {
				body = "[ ] " + body
			}
		}
		items = append(items, ParsedListItem{
			Inlines: parseInlineSpans(body),
			Checked: initialKind == TypeTodo && checked,
			Depth:   depth,
		})
		i++
	}

	return ParsedMarkdownBlock{
		Type:  initialKind,
		Start: startVal,
		Items: items,
	}, i
}

func computeIndentDepth(stack *[]int, indent int) int {
	s := *stack
	top := s[len(s)-1]
	if indent > top {
		s = append(s, indent)
	} else {
		for len(s) > 1 && indent < s[len(s)-1] {
			s = s[:len(s)-1]
		}
		if indent > s[len(s)-1] {
			s = append(s, indent)
		}
	}
	*stack = s
	depth := len(s) - 1
	if depth < 0 {
		return 0
	}
	if depth > maxListItemDepth {
		return maxListItemDepth
	}
	return depth
}

func parseStandaloneMediaLine(trimmed string) (ref, alt string, ok bool) {
	if strings.HasPrefix(trimmed, "![[") && strings.HasSuffix(trimmed, "]]") && !strings.Contains(trimmed[3:len(trimmed)-2], "]]") {
		inner := strings.TrimSpace(trimmed[3 : len(trimmed)-2])
		if inner == "" {
			return "", "", false
		}
		if pipe := strings.IndexByte(inner, '|'); pipe >= 0 {
			ref = strings.TrimSpace(inner[:pipe])
			alt = strings.TrimSpace(inner[pipe+1:])
		} else {
			ref = inner
		}
		return ref, alt, ref != ""
	}
	if strings.HasPrefix(trimmed, "![") {
		altEnd, target, consumed, parsed := parseBracketParenLink(trimmed, 1)
		if parsed && 1+consumed == len(trimmed) {
			alt = trimmed[2:altEnd]
			ref = cleanMarkdownLinkDestination(target)
			return ref, alt, ref != ""
		}
	}
	return "", "", false
}

// parseInlineSpans parses inline Markdown, Obsidian wikilinks, inline code, and math spans.
func parseInlineSpans(input string) []ParsedInline {
	if input == "" {
		return nil
	}
	return parseInlineRange(input, nil)
}

func parseInlineRange(s string, activeMarks []string) []ParsedInline {
	var out []ParsedInline
	var buf strings.Builder

	flushText := func() {
		if buf.Len() == 0 {
			return
		}
		out = appendParsedInline(out, ParsedInline{
			Kind:  inlineKindText,
			Text:  buf.String(),
			Marks: copyMarks(activeMarks),
		})
		buf.Reset()
	}

	i := 0
	for i < len(s) {
		ch := s[i]

		// Backslash escape for ASCII punctuation.
		if ch == '\\' && i+1 < len(s) && isASCIIPunctuation(s[i+1]) {
			buf.WriteByte(s[i+1])
			i += 2
			continue
		}

		// Inline code (`...` or ``...``).
		if ch == '`' {
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			closeIdx := findClosingBackticks(s, i+ticks, ticks)
			if closeIdx >= 0 {
				flushText()
				codeVal := s[i+ticks : closeIdx]
				if len(codeVal) >= 2 && codeVal[0] == ' ' && codeVal[len(codeVal)-1] == ' ' && strings.TrimSpace(codeVal) != "" {
					codeVal = codeVal[1 : len(codeVal)-1]
				}
				out = append(out, ParsedInline{
					Kind: inlineKindCode,
					Text: codeVal,
				})
				i = closeIdx + ticks
				continue
			}
			buf.WriteString(s[i : i+ticks])
			i += ticks
			continue
		}

		// Inline math ($expr$).
		if ch == '$' && (i+1 >= len(s) || s[i+1] != '$') {
			if closeIdx, ok := findClosingInlineMath(s, i); ok {
				flushText()
				out = append(out, ParsedInline{
					Kind: inlineKindMath,
					Text: s[i+1 : closeIdx],
				})
				i = closeIdx + 1
				continue
			}
		}

		// Obsidian embed ![[...]] or inline image ![alt](src).
		if ch == '!' && i+1 < len(s) {
			if strings.HasPrefix(s[i:], "![[") {
				if closeIdx := strings.Index(s[i+3:], "]]"); closeIdx >= 0 {
					inner := s[i+3 : i+3+closeIdx]
					if !strings.ContainsRune(inner, '\n') && strings.TrimSpace(inner) != "" {
						flushText()
						ref, alias := splitWikilinkPipe(inner)
						out = append(out, ParsedInline{
							Kind:   inlineKindEmbed,
							Target: ref,
							Text:   alias,
						})
						i = i + 3 + closeIdx + 2
						continue
					}
				}
			} else if s[i+1] == '[' {
				if altEnd, rawHref, consumed, ok := parseBracketParenLink(s, i+1); ok {
					flushText()
					out = append(out, ParsedInline{
						Kind:   inlineKindImage,
						Text:   s[i+2 : altEnd],
						Target: cleanMarkdownLinkDestination(rawHref),
					})
					i = i + 1 + consumed
					continue
				}
			}
		}

		// Obsidian wikilink [[Target#Heading|Alias]].
		if ch == '[' && strings.HasPrefix(s[i:], "[[") {
			if closeIdx := strings.Index(s[i+2:], "]]"); closeIdx >= 0 {
				inner := s[i+2 : i+2+closeIdx]
				if !strings.ContainsRune(inner, '\n') && strings.TrimSpace(inner) != "" {
					flushText()
					rawTarget, alias := splitWikilinkPipe(inner)
					target, frag := splitFragment(rawTarget)
					out = append(out, ParsedInline{
						Kind:     inlineKindWikilink,
						Target:   target,
						Fragment: frag,
						Text:     alias,
					})
					i = i + 2 + closeIdx + 2
					continue
				}
			}
		}

		// Markdown link [label](href).
		if ch == '[' {
			if labelEnd, rawHref, consumed, ok := parseBracketParenLink(s, i); ok {
				flushText()
				labelText := s[i+1 : labelEnd]
				dest := cleanMarkdownLinkDestination(rawHref)
				target, frag := splitFragment(dest)
				// Extract any outer/inner emphasis marks inside label when plain-link text is uniform.
				linkInlines := parseInlineRange(labelText, activeMarks)
				plainLabel := parsedInlinesPlainText(linkInlines)
				if plainLabel == "" {
					plainLabel = dest
				}
				marks := copyMarks(activeMarks)
				if len(linkInlines) == 1 && linkInlines[0].Kind == inlineKindText {
					marks = copyMarks(linkInlines[0].Marks)
				}
				out = append(out, ParsedInline{
					Kind:     inlineKindLink,
					Text:     plainLabel,
					Marks:    marks,
					Target:   target,
					Fragment: frag,
				})
				i += consumed
				continue
			}
		}

		// Strikethrough ~~...~~.
		if ch == '~' && strings.HasPrefix(s[i:], "~~") {
			if closeIdx := findClosingDelimiter(s, i+2, "~~", false); closeIdx >= 0 {
				flushText()
				out = appendInlineSlice(out, parseInlineRange(s[i+2:closeIdx], appendMarkUnique(activeMarks, "s")))
				i = closeIdx + 2
				continue
			}
		}

		// Bold **...** or __...__.
		if (ch == '*' && strings.HasPrefix(s[i:], "**")) || (ch == '_' && strings.HasPrefix(s[i:], "__")) {
			delim := s[i : i+2]
			requireBoundary := ch == '_'
			if !requireBoundary || !isPrevWordChar(s, i) {
				if closeIdx := findClosingDelimiter(s, i+2, delim, requireBoundary); closeIdx >= 0 {
					flushText()
					out = appendInlineSlice(out, parseInlineRange(s[i+2:closeIdx], appendMarkUnique(activeMarks, "b")))
					i = closeIdx + 2
					continue
				}
			}
		}

		// Italic *...* or _..._.
		if ch == '*' || ch == '_' {
			requireBoundary := ch == '_'
			if (!requireBoundary || !isPrevWordChar(s, i)) && (i+1 < len(s) && s[i+1] != ch) {
				if closeIdx := findClosingSingleDelimiter(s, i+1, ch, requireBoundary); closeIdx >= 0 {
					flushText()
					out = appendInlineSlice(out, parseInlineRange(s[i+1:closeIdx], appendMarkUnique(activeMarks, "i")))
					i = closeIdx + 1
					continue
				}
			}
		}

		buf.WriteByte(ch)
		i++
	}
	flushText()
	return out
}

func isASCIIPunctuation(b byte) bool {
	switch b {
	case '\\', '`', '*', '_', '{', '}', '[', ']', '(', ')', '#', '+', '-', '.', '!', '|', '~', '$':
		return true
	default:
		return false
	}
}

func findClosingBackticks(s string, start, count int) int {
	for i := start; i < len(s); i++ {
		if s[i] == '`' {
			n := 0
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			if n == count {
				return i
			}
			i += n - 1
		}
	}
	return -1
}

func findClosingInlineMath(s string, openIdx int) (int, bool) {
	if openIdx+1 >= len(s) {
		return 0, false
	}
	if s[openIdx+1] == ' ' || s[openIdx+1] == '\t' || s[openIdx+1] == '\n' {
		return 0, false
	}
	for i := openIdx + 1; i < len(s); i++ {
		if s[i] == '\n' {
			return 0, false
		}
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '$' {
			if i == openIdx+1 {
				return 0, false
			}
			if s[i-1] == ' ' || s[i-1] == '\t' {
				return 0, false
			}
			if i+1 < len(s) && (s[i+1] >= '0' && s[i+1] <= '9') {
				return 0, false
			}
			return i, true
		}
	}
	return 0, false
}

func parseBracketParenLink(s string, openBracket int) (closeBracket int, rawHref string, consumed int, ok bool) {
	if openBracket >= len(s) || s[openBracket] != '[' {
		return 0, "", 0, false
	}
	depth := 1
	i := openBracket + 1
	for i < len(s) && depth > 0 {
		if s[i] == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == '\n' {
			return 0, "", 0, false
		}
		if s[i] == '[' {
			depth++
		} else if s[i] == ']' {
			depth--
			if depth == 0 {
				closeBracket = i
				break
			}
		}
		i++
	}
	if depth != 0 || closeBracket+1 >= len(s) || s[closeBracket+1] != '(' {
		return 0, "", 0, false
	}
	pDepth := 1
	j := closeBracket + 2
	for j < len(s) && pDepth > 0 {
		if s[j] == '\\' && j+1 < len(s) {
			j += 2
			continue
		}
		if s[j] == '\n' {
			return 0, "", 0, false
		}
		if s[j] == '(' {
			pDepth++
		} else if s[j] == ')' {
			pDepth--
			if pDepth == 0 {
				return closeBracket, s[closeBracket+2 : j], (j + 1) - openBracket, true
			}
		}
		j++
	}
	return 0, "", 0, false
}

func cleanMarkdownLinkDestination(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "<") {
		if end := strings.IndexByte(s, '>'); end > 1 {
			return strings.TrimSpace(s[1:end])
		}
	}
	// Strip optional trailing "title" or 'title'.
	if idx := strings.IndexAny(s, " \t"); idx > 0 {
		rest := strings.TrimSpace(s[idx:])
		if (strings.HasPrefix(rest, `"`) && strings.HasSuffix(rest, `"`)) ||
			(strings.HasPrefix(rest, `'`) && strings.HasSuffix(rest, `'`)) ||
			(strings.HasPrefix(rest, `(`) && strings.HasSuffix(rest, `)`)) {
			s = s[:idx]
		}
	}
	return strings.TrimSpace(s)
}

func splitWikilinkPipe(inner string) (target, alias string) {
	if pipe := strings.IndexByte(inner, '|'); pipe >= 0 {
		return strings.TrimSpace(inner[:pipe]), strings.TrimSpace(inner[pipe+1:])
	}
	return strings.TrimSpace(inner), ""
}

func splitFragment(target string) (base, fragment string) {
	if hash := strings.IndexByte(target, '#'); hash >= 0 {
		return target[:hash], target[hash+1:]
	}
	return target, ""
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isPrevWordChar(s string, idx int) bool {
	return idx > 0 && isWordByte(s[idx-1])
}

func isNextWordChar(s string, idx int) bool {
	return idx+1 < len(s) && isWordByte(s[idx+1])
}

func findClosingDelimiter(s string, start int, delim string, requireBoundary bool) int {
	if start >= len(s) || s[start] == ' ' || s[start] == '\t' {
		return -1
	}
	for i := start; i <= len(s)-len(delim); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '`' {
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			if closeIdx := findClosingBackticks(s, i+ticks, ticks); closeIdx >= 0 {
				i = closeIdx + ticks - 1
				continue
			}
		}
		if strings.HasPrefix(s[i:], delim) {
			if i == start || s[i-1] == ' ' || s[i-1] == '\t' {
				continue
			}
			if requireBoundary && isNextWordChar(s, i+len(delim)-1) {
				continue
			}
			return i
		}
	}
	return -1
}

func findClosingSingleDelimiter(s string, start int, delim byte, requireBoundary bool) int {
	if start >= len(s) || s[start] == ' ' || s[start] == '\t' {
		return -1
	}
	for i := start; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '`' {
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			if closeIdx := findClosingBackticks(s, i+ticks, ticks); closeIdx >= 0 {
				i = closeIdx + ticks - 1
				continue
			}
		}
		if s[i] == delim {
			// Skip double delimiter like ** inside *...**.
			if i+1 < len(s) && s[i+1] == delim {
				i++
				continue
			}
			if i == start || s[i-1] == ' ' || s[i-1] == '\t' {
				continue
			}
			if requireBoundary && isNextWordChar(s, i) {
				continue
			}
			return i
		}
	}
	return -1
}

func appendMarkUnique(marks []string, m string) []string {
	for _, existing := range marks {
		if existing == m {
			return copyMarks(marks)
		}
	}
	out := make([]string, len(marks)+1)
	copy(out, marks)
	out[len(marks)] = m
	return out
}

func copyMarks(marks []string) []string {
	if len(marks) == 0 {
		return nil
	}
	out := make([]string, len(marks))
	copy(out, marks)
	return out
}

func appendParsedInline(out []ParsedInline, next ParsedInline) []ParsedInline {
	if next.Kind == inlineKindText && next.Text == "" {
		return out
	}
	if len(out) > 0 && out[len(out)-1].Kind == inlineKindText && next.Kind == inlineKindText &&
		slicesEqual(out[len(out)-1].Marks, next.Marks) {
		out[len(out)-1].Text += next.Text
		return out
	}
	return append(out, next)
}

func appendInlineSlice(dst, src []ParsedInline) []ParsedInline {
	for _, it := range src {
		dst = appendParsedInline(dst, it)
	}
	return dst
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func parsedInlinesPlainText(inlines []ParsedInline) string {
	var sb strings.Builder
	for _, in := range inlines {
		switch in.Kind {
		case inlineKindWikilink:
			if in.Text != "" {
				sb.WriteString(in.Text)
			} else {
				sb.WriteString(in.Target)
			}
		case inlineKindImage, inlineKindEmbed:
			if in.Text != "" {
				sb.WriteString(in.Text)
			} else {
				sb.WriteString(in.Target)
			}
		default:
			sb.WriteString(in.Text)
		}
	}
	return sb.String()
}

func resolveParsedBlock(
	b ParsedMarkdownBlock,
	resolveLink func(target string) (href, pageID, label string, ok bool),
	resolveMedia func(ref string) (fileID, mime, name string, ok bool),
) []ImportedBlock {
	switch b.Type {
	case TypeDivider:
		if ib, ok := validateImportedBlock(TypeDivider, DividerProps{PropsSchemaVersion: CurrentPropsSchemaVersion}); ok {
			return []ImportedBlock{ib}
		}
		return nil

	case TypeTOC:
		if ib, ok := validateImportedBlock(TypeTOC, TOCProps{PropsSchemaVersion: CurrentPropsSchemaVersion}); ok {
			return []ImportedBlock{ib}
		}
		return nil

	case TypeHeading:
		lvl := b.Level
		if lvl < 1 {
			lvl = 1
		} else if lvl > 3 {
			lvl = 3
		}
		spans := resolveInlines(b.Inlines, resolveLink, resolveMedia)
		if ib, ok := validateImportedBlock(TypeHeading, HeadingProps{
			Level:              lvl,
			Text:               spans,
			PropsSchemaVersion: CurrentPropsSchemaVersion,
		}); ok {
			return []ImportedBlock{ib}
		}
		return emitParagraphChunks(spans)

	case TypeParagraph:
		spans := resolveInlines(b.Inlines, resolveLink, resolveMedia)
		return emitParagraphChunks(spans)

	case TypeBlockquote:
		spans := resolveInlines(b.Inlines, resolveLink, resolveMedia)
		if ib, ok := validateImportedBlock(TypeBlockquote, BlockquoteProps{
			Text:               spans,
			PropsSchemaVersion: CurrentPropsSchemaVersion,
		}); ok {
			return []ImportedBlock{ib}
		}
		return emitParagraphChunks(spans)

	case TypeToggle:
		spans := resolveInlines(b.Inlines, resolveLink, resolveMedia)
		var children []ImportedBlock
		for _, ch := range b.Children {
			children = append(children, resolveParsedBlock(ch, resolveLink, resolveMedia)...)
		}
		if ib, ok := validateImportedBlock(TypeToggle, ToggleProps{
			Text:               spans,
			Open:               b.Open,
			PropsSchemaVersion: CurrentPropsSchemaVersion,
		}); ok {
			ib.Children = children
			return []ImportedBlock{ib}
		}
		out := emitParagraphChunks(spans)
		out = append(out, children...)
		return out

	case TypeCallout:
		icon := truncateRunes(sanitizeSingleLine(b.Icon), maxIconRunes)
		if icon == "" {
			icon = "info"
		}
		tone := b.Tone
		if !allowedCalloutTones[tone] {
			tone = "neutral"
		}
		spans := resolveInlines(b.Inlines, resolveLink, resolveMedia)
		if ib, ok := validateImportedBlock(TypeCallout, CalloutProps{
			Icon:               icon,
			Tone:               tone,
			Text:               spans,
			PropsSchemaVersion: CurrentPropsSchemaVersion,
		}); ok {
			return []ImportedBlock{ib}
		}
		return emitParagraphChunks(spans)

	case TypeEquation:
		expr := sanitizeImportText(b.Expression)
		if utf8.RuneCountInString(expr) <= maxEquationRunes {
			if ib, ok := validateImportedBlock(TypeEquation, EquationProps{
				Expression:         expr,
				PropsSchemaVersion: CurrentPropsSchemaVersion,
			}); ok {
				return []ImportedBlock{ib}
			}
		}
		return emitCodeChunks("latex", expr)

	case TypeCode:
		return emitCodeChunks(b.Language, b.Code)

	case TypeBulletList, TypeNumberedList, TypeTodo:
		return emitListChunks(b, resolveLink, resolveMedia)

	case TypeTable:
		return emitTableChunks(b, resolveLink, resolveMedia)

	case TypeImage:
		return emitMediaBlock(b.MediaRef, b.MediaAlt, resolveLink, resolveMedia)

	default:
		spans := resolveInlines(b.Inlines, resolveLink, resolveMedia)
		return emitParagraphChunks(spans)
	}
}

func resolveInlines(
	inlines []ParsedInline,
	resolveLink func(target string) (href, pageID, label string, ok bool),
	resolveMedia func(ref string) (fileID, mime, name string, ok bool),
) []Span {
	if len(inlines) == 0 {
		return []Span{}
	}
	var raw []Span
	for _, in := range inlines {
		switch in.Kind {
		case inlineKindText:
			txt := sanitizeImportText(in.Text)
			if txt != "" {
				raw = append(raw, Span{T: SpanText, V: txt, M: copyMarks(in.Marks)})
			}
		case inlineKindCode:
			txt := sanitizeImportText(in.Text)
			if txt != "" {
				raw = append(raw, Span{T: SpanCode, V: txt})
			}
		case inlineKindMath:
			expr := sanitizeImportText(in.Text)
			if expr != "" && utf8.RuneCountInString(expr) <= MaxMathInlineLen {
				raw = append(raw, Span{T: SpanMath, V: expr})
			} else if expr != "" {
				raw = append(raw, Span{T: SpanText, V: "$" + expr + "$"})
			}
		case inlineKindWikilink:
			raw = append(raw, resolveWikilinkSpan(in, resolveLink))
		case inlineKindLink:
			raw = append(raw, resolveMarkdownLinkSpan(in, resolveLink))
		case inlineKindImage, inlineKindEmbed:
			raw = append(raw, resolveInlineMediaSpan(in, resolveLink, resolveMedia))
		}
	}
	canon, err := CanonicalizeSpans(raw)
	if err != nil {
		// Defensive fallback: strip marks/links to safe plain text.
		plain := sanitizeImportText(parsedInlinesPlainText(inlines))
		if plain == "" {
			return []Span{}
		}
		canon, err = CanonicalizeSpans([]Span{{T: SpanText, V: plain}})
		if err != nil {
			return []Span{}
		}
	}
	return canon
}

func resolveWikilinkSpan(
	in ParsedInline,
	resolveLink func(target string) (href, pageID, label string, ok bool),
) Span {
	target := sanitizeSingleLine(in.Target)
	alias := sanitizeSingleLine(in.Text)
	if target == "" {
		return Span{T: SpanText, V: alias}
	}
	if resolveLink != nil {
		if href, pageID, resLabel, ok := resolveLink(target); ok {
			disp := alias
			if disp == "" {
				disp = sanitizeSingleLine(resLabel)
			}
			if disp == "" {
				disp = target
			}
			frag := sanitizeFragment(in.Fragment)
			if ids.IsValid(pageID) && frag == "" && utf8.RuneCountInString(disp) <= MaxMentionLabelLen {
				safeHref := ""
				if ValidateLinkHref(href) == nil {
					safeHref = href
				}
				return Span{
					T:    SpanMention,
					Kind: "page",
					ID:   strings.ToLower(pageID),
					V:    disp,
					Href: safeHref,
				}
			}
			fullHref := appendFragment(href, frag)
			if ValidateLinkHref(fullHref) == nil {
				return Span{
					T:    SpanLink,
					V:    disp,
					Href: fullHref,
				}
			}
			return Span{T: SpanText, V: disp}
		}
	}
	disp := alias
	if disp == "" {
		disp = target
	}
	return Span{T: SpanText, V: disp}
}

func resolveMarkdownLinkSpan(
	in ParsedInline,
	resolveLink func(target string) (href, pageID, label string, ok bool),
) Span {
	label := sanitizeImportText(in.Text)
	target := sanitizeSingleLine(in.Target)
	frag := sanitizeFragment(in.Fragment)
	marks := copyMarks(in.Marks)

	if target == "" {
		return Span{T: SpanText, V: label, M: marks}
	}

	// External or explicit Metis workspace-relative URLs.
	if strings.HasPrefix(target, "/w/") || uriSchemeRe.MatchString(target) {
		fullHref := appendFragment(target, frag)
		if ValidateLinkHref(fullHref) == nil {
			disp := label
			if disp == "" {
				disp = fullHref
			}
			return Span{T: SpanLink, V: disp, M: marks, Href: fullHref}
		}
		// Downgrade non-https / unsafe schemes safely to plain text.
		disp := label
		if disp == "" {
			disp = target
		}
		lower := strings.ToLower(target)
		if strings.HasPrefix(lower, "http://") && label != "" && label != fullHref {
			return Span{T: SpanText, V: disp + " (" + fullHref + ")", M: marks}
		}
		return Span{T: SpanText, V: disp, M: marks}
	}

	// Relative / internal Markdown page link.
	unescaped := unescapePath(target)
	if resolveLink != nil {
		if href, pageID, resLabel, ok := resolveLink(unescaped); ok {
			disp := label
			if disp == "" {
				disp = sanitizeSingleLine(resLabel)
			}
			if disp == "" {
				disp = StripNotionUUID(unescaped)
			}
			fullHref := appendFragment(href, frag)
			if ValidateLinkHref(fullHref) == nil {
				return Span{T: SpanLink, V: disp, M: marks, Href: fullHref}
			}
			if ids.IsValid(pageID) && len(marks) == 0 && utf8.RuneCountInString(disp) <= MaxMentionLabelLen {
				return Span{
					T:    SpanMention,
					Kind: "page",
					ID:   strings.ToLower(pageID),
					V:    disp,
				}
			}
			return Span{T: SpanText, V: disp, M: marks}
		}
	}

	disp := label
	if disp == "" {
		disp = StripNotionUUID(unescaped)
	}
	return Span{T: SpanText, V: disp, M: marks}
}

func resolveInlineMediaSpan(
	in ParsedInline,
	resolveLink func(target string) (href, pageID, label string, ok bool),
	resolveMedia func(ref string) (fileID, mime, name string, ok bool),
) Span {
	ref := unescapePath(sanitizeSingleLine(in.Target))
	alt := sanitizeSingleLine(in.Text)
	if ref != "" && resolveMedia != nil {
		if fileID, _, name, ok := resolveMedia(ref); ok && ids.IsValid(fileID) {
			disp := alt
			if disp == "" {
				disp = sanitizeSingleLine(name)
			}
			if disp == "" {
				disp = mediaDisplayName(ref, alt)
			}
			return Span{T: SpanText, V: fmt.Sprintf("[Attachment: %s]", disp)}
		}
	}
	if in.Kind == inlineKindEmbed && ref != "" && resolveLink != nil {
		if href, pageID, resLabel, ok := resolveLink(ref); ok {
			disp := alt
			if disp == "" {
				disp = sanitizeSingleLine(resLabel)
			}
			if disp == "" {
				disp = ref
			}
			if ids.IsValid(pageID) && utf8.RuneCountInString(disp) <= MaxMentionLabelLen {
				safeHref := ""
				if ValidateLinkHref(href) == nil {
					safeHref = href
				}
				return Span{T: SpanMention, Kind: "page", ID: strings.ToLower(pageID), V: disp, Href: safeHref}
			}
			if ValidateLinkHref(href) == nil {
				return Span{T: SpanLink, V: disp, Href: href}
			}
		}
	}
	if ValidateLinkHref(ref) == nil {
		disp := alt
		if disp == "" {
			disp = ref
		}
		return Span{T: SpanLink, V: disp, Href: ref}
	}
	return Span{T: SpanText, V: fmt.Sprintf("[Attachment: %s]", mediaDisplayName(ref, alt))}
}

func emitMediaBlock(
	rawRef, rawAlt string,
	resolveLink func(target string) (href, pageID, label string, ok bool),
	resolveMedia func(ref string) (fileID, mime, name string, ok bool),
) []ImportedBlock {
	ref := unescapePath(sanitizeSingleLine(rawRef))
	alt := sanitizeSingleLine(rawAlt)

	if ref != "" && resolveMedia != nil {
		if fileID, mime, name, ok := resolveMedia(ref); ok && ids.IsValid(fileID) {
			fid := strings.ToLower(fileID)
			cleanMime := truncateRunes(sanitizeSingleLine(mime), maxMimeRunes)
			cleanName := truncateRunes(sanitizeSingleLine(name), maxFileNameRunes)
			if cleanName == "" {
				cleanName = truncateRunes(mediaDisplayName(ref, alt), maxFileNameRunes)
			}
			if isImageMedia(cleanMime, ref, cleanName) {
				if ib, valid := validateImportedBlock(TypeImage, ImageProps{
					FileID:             fid,
					Alt:                truncateRunes(alt, maxCaptionRunes),
					PropsSchemaVersion: CurrentPropsSchemaVersion,
				}); valid {
					return []ImportedBlock{ib}
				}
			}
			if ib, valid := validateImportedBlock(TypeFile, FileProps{
				FileID:             fid,
				Name:               cleanName,
				Mime:               cleanMime,
				PropsSchemaVersion: CurrentPropsSchemaVersion,
			}); valid {
				return []ImportedBlock{ib}
			}
		}
	}

	// If an Obsidian embed ![[Note]] refers to a page rather than a file, resolve as a page mention/link paragraph.
	if ref != "" && !strings.ContainsRune(ref, '/') && !uriSchemeRe.MatchString(ref) && resolveLink != nil {
		if href, pageID, resLabel, ok := resolveLink(ref); ok {
			disp := alt
			if disp == "" {
				disp = sanitizeSingleLine(resLabel)
			}
			if disp == "" {
				disp = ref
			}
			var sp Span
			if ids.IsValid(pageID) && utf8.RuneCountInString(disp) <= MaxMentionLabelLen {
				safeHref := ""
				if ValidateLinkHref(href) == nil {
					safeHref = href
				}
				sp = Span{T: SpanMention, Kind: "page", ID: strings.ToLower(pageID), V: disp, Href: safeHref}
			} else if ValidateLinkHref(href) == nil {
				sp = Span{T: SpanLink, V: disp, Href: href}
			} else {
				sp = Span{T: SpanText, V: disp}
			}
			return emitParagraphChunks([]Span{sp})
		}
	}

	// Safe https:// remote image URL downgrade to clickable link paragraph.
	if ValidateLinkHref(ref) == nil && strings.HasPrefix(strings.ToLower(ref), "https://") {
		disp := alt
		if disp == "" {
			disp = ref
		}
		return emitParagraphChunks([]Span{{T: SpanLink, V: disp, Href: ref}})
	}

	// Unresolved local/unsafe media ref downgrades to readable [Attachment: name] paragraph.
	dispName := mediaDisplayName(ref, alt)
	return emitParagraphChunks([]Span{{T: SpanText, V: fmt.Sprintf("[Attachment: %s]", dispName)}})
}

func isImageMedia(mime, ref, name string) bool {
	lm := strings.ToLower(strings.TrimSpace(mime))
	if strings.HasPrefix(lm, "image/") {
		return true
	}
	if lm != "" {
		return false
	}
	for _, candidate := range []string{name, ref} {
		ext := strings.ToLower(path.Ext(strings.TrimSpace(candidate)))
		switch ext {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".bmp", ".ico", ".avif":
			return true
		}
	}
	return false
}

func mediaDisplayName(ref, alt string) string {
	// Strip dangerous schemes so we never echo script payloads.
	lower := strings.ToLower(strings.TrimSpace(ref))
	if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "data:") || strings.HasPrefix(lower, "vbscript:") {
		if alt != "" {
			return alt
		}
		return "Attachment"
	}
	base := strings.TrimSpace(path.Base(strings.ReplaceAll(ref, "\\", "/")))
	if base != "" && base != "." && base != "/" {
		return base
	}
	if alt != "" {
		return alt
	}
	return "Attachment"
}

func emitCodeChunks(lang, code string) []ImportedBlock {
	cleanLang := truncateRunes(sanitizeSingleLine(lang), maxLanguageRunes)
	cleanCode := sanitizeImportText(code)
	if len(cleanCode) <= maxCodeStringBytes {
		if ib, ok := validateImportedBlock(TypeCode, CodeProps{
			Language:           cleanLang,
			Code:               cleanCode,
			PropsSchemaVersion: CurrentPropsSchemaVersion,
		}); ok {
			return []ImportedBlock{ib}
		}
	}
	chunks := splitUTF8ChunksOnNewlines(cleanCode, maxCodeStringBytes)
	out := make([]ImportedBlock, 0, len(chunks))
	for _, ch := range chunks {
		if ib, ok := validateImportedBlock(TypeCode, CodeProps{
			Language:           cleanLang,
			Code:               ch,
			PropsSchemaVersion: CurrentPropsSchemaVersion,
		}); ok {
			out = append(out, ib)
		}
	}
	return out
}

func emitParagraphChunks(spans []Span) []ImportedBlock {
	if len(spans) == 0 {
		return nil
	}
	if ib, ok := validateImportedBlock(TypeParagraph, ParagraphProps{
		Text:               spans,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}); ok {
		return []ImportedBlock{ib}
	}
	// Split oversized span lists into chunks that fit within MaxPropsBytes.
	var out []ImportedBlock
	var cur []Span
	flush := func() {
		if len(cur) == 0 {
			return
		}
		canon, err := CanonicalizeSpans(cur)
		if err != nil {
			canon = []Span{{T: SpanText, V: truncateUTF8Bytes(PlainText(cur), maxImportParagraphChunkBytes)}}
		}
		if ib, ok := validateImportedBlock(TypeParagraph, ParagraphProps{
			Text:               canon,
			PropsSchemaVersion: CurrentPropsSchemaVersion,
		}); ok {
			out = append(out, ib)
		}
		cur = nil
	}
	curBytes := 0
	for _, sp := range spans {
		if sp.T == SpanText && len(sp.V) > maxImportParagraphChunkBytes {
			flush()
			for _, piece := range splitUTF8ChunksOnNewlines(sp.V, maxImportParagraphChunkBytes) {
				if ib, ok := validateImportedBlock(TypeParagraph, ParagraphProps{
					Text:               []Span{{T: SpanText, V: piece, M: copyMarks(sp.M)}},
					PropsSchemaVersion: CurrentPropsSchemaVersion,
				}); ok {
					out = append(out, ib)
				}
			}
			curBytes = 0
			continue
		}
		est := len(sp.V) + len(sp.Href) + 64
		if len(cur) > 0 && curBytes+est > maxImportParagraphChunkBytes {
			flush()
			curBytes = 0
		}
		cur = append(cur, sp)
		curBytes += est
	}
	flush()
	return out
}

func emitListChunks(
	b ParsedMarkdownBlock,
	resolveLink func(target string) (href, pageID, label string, ok bool),
	resolveMedia func(ref string) (fileID, mime, name string, ok bool),
) []ImportedBlock {
	items := make([]ListItem, 0, len(b.Items))
	for _, it := range b.Items {
		depth := it.Depth
		if depth < 0 {
			depth = 0
		} else if depth > maxListItemDepth {
			depth = maxListItemDepth
		}
		items = append(items, ListItem{
			Text:    resolveInlines(it.Inlines, resolveLink, resolveMedia),
			Checked: b.Type == TypeTodo && it.Checked,
			Depth:   depth,
		})
	}
	if len(items) == 0 {
		items = []ListItem{{Text: []Span{}}}
	}

	var out []ImportedBlock
	startNum := b.Start
	if startNum < 1 {
		startNum = 1
	} else if startNum > 9999 {
		startNum = 9999
	}

	for offset := 0; offset < len(items); {
		limit := min(maxListItems, len(items)-offset)
		emitted := false
		for limit >= 1 {
			chunk := items[offset : offset+limit]
			var props any
			switch b.Type {
			case TypeBulletList:
				props = BulletListProps{Items: chunk, PropsSchemaVersion: CurrentPropsSchemaVersion}
			case TypeNumberedList:
				curStart := startNum
				if offset > 0 {
					curStart = 1
				}
				props = NumberedListProps{Start: curStart, Items: chunk, PropsSchemaVersion: CurrentPropsSchemaVersion}
			case TypeTodo:
				props = TodoProps{
					Checked:            chunk[0].Checked,
					Text:               chunk[0].Text,
					Items:              chunk,
					PropsSchemaVersion: CurrentPropsSchemaVersion,
				}
			}
			if ib, ok := validateImportedBlock(b.Type, props); ok {
				out = append(out, ib)
				offset += limit
				emitted = true
				break
			}
			if limit == 1 {
				break
			}
			limit = max(1, limit/2)
		}
		if !emitted {
			// Single item exceeded MaxPropsBytes: fall back to paragraph chunking.
			out = append(out, emitParagraphChunks(items[offset].Text)...)
			offset++
		}
	}
	return out
}

func emitTableChunks(
	b ParsedMarkdownBlock,
	resolveLink func(target string) (href, pageID, label string, ok bool),
	resolveMedia func(ref string) (fileID, mime, name string, ok bool),
) []ImportedBlock {
	if len(b.Rows) == 0 {
		return nil
	}
	rows := make([][][]Span, len(b.Rows))
	for r, row := range b.Rows {
		cols := min(len(row), maxTableCols)
		resolvedRow := make([][]Span, cols)
		for c := 0; c < cols; c++ {
			resolvedRow[c] = resolveInlines(row[c], resolveLink, resolveMedia)
		}
		rows[r] = resolvedRow
	}

	var out []ImportedBlock
	var headerRow [][]Span
	bodyStart := 0
	if b.Header && len(rows) > 0 {
		headerRow = rows[0]
		bodyStart = 1
	}

	if bodyStart >= len(rows) {
		if ib, ok := validateImportedBlock(TypeTable, TableProps{
			Rows:               rows,
			Header:             b.Header,
			PropsSchemaVersion: CurrentPropsSchemaVersion,
		}); ok {
			return []ImportedBlock{ib}
		}
	}

	for offset := bodyStart; offset < len(rows); {
		maxBody := maxTableRows
		if b.Header {
			maxBody = maxTableRows - 1
		}
		limit := min(maxBody, len(rows)-offset)
		emitted := false
		for limit >= 1 {
			var chunkRows [][][]Span
			if b.Header {
				chunkRows = make([][][]Span, 0, 1+limit)
				chunkRows = append(chunkRows, headerRow)
			} else {
				chunkRows = make([][][]Span, 0, limit)
			}
			chunkRows = append(chunkRows, rows[offset:offset+limit]...)
			if ib, ok := validateImportedBlock(TypeTable, TableProps{
				Rows:               chunkRows,
				Header:             b.Header,
				PropsSchemaVersion: CurrentPropsSchemaVersion,
			}); ok {
				out = append(out, ib)
				offset += limit
				emitted = true
				break
			}
			if limit == 1 {
				break
			}
			limit = max(1, limit/2)
		}
		if !emitted {
			offset++
		}
	}
	return out
}

func validateImportedBlock(blockType string, props any) (ImportedBlock, bool) {
	raw, err := json.Marshal(props)
	if err != nil {
		return ImportedBlock{}, false
	}
	norm, pt, err := Validate(blockType, raw)
	if err != nil {
		return ImportedBlock{}, false
	}
	return ImportedBlock{
		Type:      blockType,
		Props:     norm,
		PlainText: pt,
	}, true
}

func sanitizeImportText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

func sanitizeSingleLine(s string) string {
	s = sanitizeImportText(s)
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.TrimSpace(s)
}

func sanitizeFragment(frag string) string {
	frag = sanitizeSingleLine(frag)
	if frag == "" {
		return ""
	}
	var sb strings.Builder
	for _, r := range frag {
		if unicode.IsSpace(r) {
			sb.WriteByte('-')
			continue
		}
		if r == '\\' || unicode.IsControl(r) {
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

func appendFragment(href, frag string) string {
	if href == "" || frag == "" || strings.ContainsRune(href, '#') {
		return href
	}
	return href + "#" + frag
}

func unescapePath(s string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}
	if dec, err := url.PathUnescape(s); err == nil {
		return dec
	}
	return s
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	n := 0
	for idx := range s {
		if n == maxRunes {
			return s[:idx]
		}
		n++
	}
	return s
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	lastValid := 0
	for idx := range s {
		if idx > maxBytes {
			break
		}
		lastValid = idx
	}
	return s[:lastValid]
}

func splitUTF8ChunksOnNewlines(s string, maxBytes int) []string {
	if len(s) <= maxBytes {
		return []string{s}
	}
	var chunks []string
	for len(s) > maxBytes {
		cut := len(truncateUTF8Bytes(s, maxBytes))
		if nl := strings.LastIndexByte(s[:cut], '\n'); nl > 0 {
			chunks = append(chunks, s[:nl])
			s = s[nl+1:]
			continue
		}
		if cut == 0 {
			_, w := utf8.DecodeRuneInString(s)
			cut = w
		}
		chunks = append(chunks, s[:cut])
		s = s[cut:]
	}
	if s != "" {
		chunks = append(chunks, s)
	}
	return chunks
}
