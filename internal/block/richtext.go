package block

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/ids"
)

const (
	SpanText    = "text"
	SpanCode    = "code"
	SpanMath    = "math"
	SpanMention = "mention"
	SpanLink    = "link"

	MaxSpans           = 10000
	MaxSerializedBytes = 100 * 1024
	MaxLinkHrefLen     = 2048
	MaxMentionLabelLen = 80
	MaxMentionDateLen  = 40
	MaxMathInlineLen   = 512
)

var (
	// ErrInvalidSpans indicates malformed or out-of-bounds rich-text spans.
	ErrInvalidSpans = errors.New("invalid rich-text spans")
	// ErrInvalidURL indicates a disallowed, credential-bearing, or malformed link URL.
	ErrInvalidURL = errors.New("invalid link URL")
)

var markOrder = map[string]int{
	"b": 0,
	"i": 1,
	"s": 2,
	"u": 3,
}

var validColorTokens = map[string]bool{
	"":       true,
	"muted":  true,
	"red":    true,
	"orange": true,
	"yellow": true,
	"green":  true,
	"blue":   true,
	"purple": true,
	"pink":   true,
}

// IsValidColorToken reports whether tok is an allowed semantic text or background color token.
func IsValidColorToken(tok string) bool {
	return validColorTokens[tok]
}

// Span represents a single inline rich-text element.
// No nested spans, offsets, or raw HTML strings are permitted.
type Span struct {
	T     string   `json:"t"`
	V     string   `json:"v"`
	M     []string `json:"m,omitempty"`
	ID    string   `json:"id,omitempty"`
	Href  string   `json:"href,omitempty"`
	Color string   `json:"c,omitempty"`
	BG    string   `json:"bg,omitempty"`
	Kind  string   `json:"k,omitempty"`
}

// CanonicalizeSpans validates, normalizes, and merges inline spans.
// It drops empty text/code spans, sorts and deduplicates marks (b,i,s,u),
// merges adjacent text spans with identical marks and color tokens, rejects invalid
// UTF-8 and control characters (except \n and \t), validates link URLs, math expressions,
// and mention kinds/IDs/labels, and enforces the 10,000-span and 100 KB serialized caps.
func CanonicalizeSpans(spans []Span) ([]Span, error) {
	if len(spans) > MaxSpans {
		return nil, fmt.Errorf("%w: too many spans (%d > %d)", ErrInvalidSpans, len(spans), MaxSpans)
	}

	out := make([]Span, 0, len(spans))
	for i, s := range spans {
		if err := validateTextValue(s.V); err != nil {
			return nil, fmt.Errorf("%w: span %d text: %v", ErrInvalidSpans, i, err)
		}

		switch s.T {
		case SpanText:
			if s.ID != "" || s.Href != "" || s.Kind != "" {
				return nil, fmt.Errorf("%w: span %d text span cannot carry id, href, or kind", ErrInvalidSpans, i)
			}
			if !IsValidColorToken(s.Color) || !IsValidColorToken(s.BG) {
				return nil, fmt.Errorf("%w: span %d invalid color token", ErrInvalidSpans, i)
			}
			marks, err := canonicalizeMarks(s.M)
			if err != nil {
				return nil, fmt.Errorf("%w: span %d: %v", ErrInvalidSpans, i, err)
			}
			if s.V == "" {
				continue
			}
			if n := len(out); n > 0 && out[n-1].T == SpanText && slices.Equal(out[n-1].M, marks) && out[n-1].Color == s.Color && out[n-1].BG == s.BG {
				out[n-1].V += s.V
				continue
			}
			out = append(out, Span{
				T:     SpanText,
				V:     s.V,
				M:     marks,
				Color: s.Color,
				BG:    s.BG,
			})

		case SpanCode:
			if len(s.M) > 0 || s.ID != "" || s.Href != "" || s.Color != "" || s.BG != "" || s.Kind != "" {
				return nil, fmt.Errorf("%w: span %d code span cannot carry marks, id, href, colors, or kind", ErrInvalidSpans, i)
			}
			if s.V == "" {
				continue
			}
			out = append(out, Span{
				T: SpanCode,
				V: s.V,
			})

		case SpanMath:
			if len(s.M) > 0 || s.ID != "" || s.Href != "" || s.Color != "" || s.BG != "" || s.Kind != "" {
				return nil, fmt.Errorf("%w: span %d math span cannot carry marks, id, href, colors, or kind", ErrInvalidSpans, i)
			}
			if s.V == "" {
				return nil, fmt.Errorf("%w: span %d math expression cannot be empty", ErrInvalidSpans, i)
			}
			if utf8.RuneCountInString(s.V) > MaxMathInlineLen {
				return nil, fmt.Errorf("%w: span %d math expression exceeds %d chars", ErrInvalidSpans, i, MaxMathInlineLen)
			}
			out = append(out, Span{
				T: SpanMath,
				V: s.V,
			})

		case SpanMention:
			if len(s.M) > 0 || s.Color != "" || s.BG != "" {
				return nil, fmt.Errorf("%w: span %d mention span cannot carry marks or colors", ErrInvalidSpans, i)
			}
			switch s.Kind {
			case "", "user":
				if s.Href != "" {
					return nil, fmt.Errorf("%w: span %d user mention span cannot carry href", ErrInvalidSpans, i)
				}
				if !ids.IsValid(s.ID) {
					return nil, fmt.Errorf("%w: span %d mention invalid user id", ErrInvalidSpans, i)
				}
				if s.V == "" {
					return nil, fmt.Errorf("%w: span %d mention label cannot be empty", ErrInvalidSpans, i)
				}
				if utf8.RuneCountInString(s.V) > MaxMentionLabelLen {
					return nil, fmt.Errorf("%w: span %d mention label exceeds %d chars", ErrInvalidSpans, i, MaxMentionLabelLen)
				}
				out = append(out, Span{
					T:  SpanMention,
					V:  s.V,
					ID: strings.ToLower(s.ID),
				})
			case "page":
				if !ids.IsValid(s.ID) {
					return nil, fmt.Errorf("%w: span %d page mention invalid page id", ErrInvalidSpans, i)
				}
				if s.V == "" {
					return nil, fmt.Errorf("%w: span %d page mention label cannot be empty", ErrInvalidSpans, i)
				}
				if utf8.RuneCountInString(s.V) > MaxMentionLabelLen {
					return nil, fmt.Errorf("%w: span %d page mention label exceeds %d chars", ErrInvalidSpans, i, MaxMentionLabelLen)
				}
				if s.Href != "" {
					if err := ValidateLinkHref(s.Href); err != nil {
						return nil, fmt.Errorf("%w: span %d page mention: %v", ErrInvalidSpans, i, err)
					}
				}
				out = append(out, Span{
					T:    SpanMention,
					V:    s.V,
					ID:   strings.ToLower(s.ID),
					Href: s.Href,
					Kind: "page",
				})
			case "date":
				if s.ID != "" || s.Href != "" {
					return nil, fmt.Errorf("%w: span %d date mention span cannot carry id or href", ErrInvalidSpans, i)
				}
				if s.V == "" {
					return nil, fmt.Errorf("%w: span %d date mention value cannot be empty", ErrInvalidSpans, i)
				}
				if utf8.RuneCountInString(s.V) > MaxMentionDateLen {
					return nil, fmt.Errorf("%w: span %d date mention exceeds %d chars", ErrInvalidSpans, i, MaxMentionDateLen)
				}
				out = append(out, Span{
					T:    SpanMention,
					V:    s.V,
					Kind: "date",
				})
			default:
				return nil, fmt.Errorf("%w: span %d unknown mention kind %q", ErrInvalidSpans, i, s.Kind)
			}

		case SpanLink:
			if s.ID != "" || s.Kind != "" {
				return nil, fmt.Errorf("%w: span %d link span cannot carry id or kind", ErrInvalidSpans, i)
			}
			if !IsValidColorToken(s.Color) || !IsValidColorToken(s.BG) {
				return nil, fmt.Errorf("%w: span %d invalid color token", ErrInvalidSpans, i)
			}
			if s.V == "" {
				return nil, fmt.Errorf("%w: span %d link label cannot be empty", ErrInvalidSpans, i)
			}
			if err := ValidateLinkHref(s.Href); err != nil {
				return nil, fmt.Errorf("%w: span %d: %v", ErrInvalidSpans, i, err)
			}
			marks, err := canonicalizeMarks(s.M)
			if err != nil {
				return nil, fmt.Errorf("%w: span %d: %v", ErrInvalidSpans, i, err)
			}
			out = append(out, Span{
				T:     SpanLink,
				V:     s.V,
				M:     marks,
				Href:  s.Href,
				Color: s.Color,
				BG:    s.BG,
			})

		default:
			return nil, fmt.Errorf("%w: span %d unknown type %q", ErrInvalidSpans, i, s.T)
		}
	}

	if len(out) > MaxSpans {
		return nil, fmt.Errorf("%w: too many spans (%d > %d)", ErrInvalidSpans, len(out), MaxSpans)
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("%w: marshal failed: %v", ErrInvalidSpans, err)
	}
	if len(encoded) > MaxSerializedBytes {
		return nil, fmt.Errorf("%w: serialized spans exceed %d bytes (%d)", ErrInvalidSpans, MaxSerializedBytes, len(encoded))
	}
	return out, nil
}

func validateTextValue(s string) error {
	if !utf8.ValidString(s) {
		return errors.New("invalid UTF-8")
	}
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return fmt.Errorf("disallowed control character U+%04X", r)
		}
	}
	return nil
}

func canonicalizeMarks(marks []string) ([]string, error) {
	if len(marks) == 0 {
		return nil, nil
	}
	var seen [4]bool
	for _, m := range marks {
		idx, ok := markOrder[m]
		if !ok {
			return nil, fmt.Errorf("unknown mark %q", m)
		}
		seen[idx] = true
	}
	order := [4]string{"b", "i", "s", "u"}
	var out []string
	for i, present := range seen {
		if present {
			out = append(out, order[i])
		}
	}
	return out, nil
}

// ValidateLinkHref validates that href is an https:, mailto:, or workspace-relative /w/... path
// within 2048 bytes and free of embedded credentials, control chars, and dangerous schemes.
func ValidateLinkHref(href string) error {
	if href == "" {
		return fmt.Errorf("%w: empty href", ErrInvalidURL)
	}
	if len(href) > MaxLinkHrefLen {
		return fmt.Errorf("%w: href exceeds %d bytes", ErrInvalidURL, MaxLinkHrefLen)
	}
	if !utf8.ValidString(href) {
		return fmt.Errorf("%w: invalid UTF-8", ErrInvalidURL)
	}
	for _, r := range href {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("%w: whitespace or control character not allowed", ErrInvalidURL)
		}
	}
	if strings.ContainsRune(href, '\\') {
		return fmt.Errorf("%w: backslash not allowed", ErrInvalidURL)
	}

	if strings.HasPrefix(href, "/w/") {
		if strings.HasPrefix(href, "//") {
			return fmt.Errorf("%w: protocol-relative URL not allowed", ErrInvalidURL)
		}
		u, err := url.Parse(href)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidURL, err)
		}
		if u.Scheme != "" || u.Host != "" || u.User != nil {
			return fmt.Errorf("%w: invalid workspace-relative path", ErrInvalidURL)
		}
		return nil
	}

	u, err := url.Parse(href)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}
	if u.User != nil {
		return fmt.Errorf("%w: embedded credentials are not allowed", ErrInvalidURL)
	}

	switch strings.ToLower(u.Scheme) {
	case "https":
		if u.Host == "" {
			return fmt.Errorf("%w: https URL missing host", ErrInvalidURL)
		}
		if strings.Contains(u.Host, "@") {
			return fmt.Errorf("%w: embedded credentials are not allowed", ErrInvalidURL)
		}
		return nil
	case "mailto":
		addr := u.Opaque
		if addr == "" || !strings.Contains(addr, "@") || strings.ContainsAny(addr, "#") {
			return fmt.Errorf("%w: invalid mailto address", ErrInvalidURL)
		}
		if u.Host != "" {
			return fmt.Errorf("%w: invalid mailto URL", ErrInvalidURL)
		}
		return nil
	default:
		return fmt.Errorf("%w: disallowed scheme %q", ErrInvalidURL, u.Scheme)
	}
}

// PlainText concatenates span values with a single space between adjacent entity spans.
func PlainText(spans []Span) string {
	if len(spans) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, s := range spans {
		if s.V == "" {
			continue
		}
		val := s.V
		if s.T == SpanMath {
			val = "$" + s.V + "$"
		}
		if i > 0 && s.T != SpanText && spans[i-1].T != SpanText {
			prev := sb.String()
			if prev != "" && !endsWithSpace(prev) && !startsWithSpace(val) {
				sb.WriteByte(' ')
			}
		}
		sb.WriteString(val)
	}
	return sb.String()
}

// SpansToMarkdown renders inline rich-text spans to CommonMark Markdown,
// preserving marks, inline code, inline math, links, and mentions.
func SpansToMarkdown(spans []Span) string {
	if len(spans) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, s := range spans {
		if s.V == "" {
			continue
		}
		switch s.T {
		case SpanText:
			writeMarkdownMarkedText(&sb, s.V, s.M)
		case SpanCode:
			writeMarkdownCodeSpan(&sb, s.V)
		case SpanMath:
			sb.WriteByte('$')
			sb.WriteString(s.V)
			sb.WriteByte('$')
		case SpanLink:
			if ValidateLinkHref(s.Href) != nil {
				writeMarkdownMarkedText(&sb, s.V, s.M)
				continue
			}
			sb.WriteByte('[')
			writeMarkdownMarkedText(&sb, s.V, s.M)
			sb.WriteString("](")
			sb.WriteString(s.Href)
			sb.WriteByte(')')
		case SpanMention:
			if s.Kind == "page" && s.Href != "" && ValidateLinkHref(s.Href) == nil {
				sb.WriteByte('[')
				sb.WriteString(s.V)
				sb.WriteString("](")
				sb.WriteString(s.Href)
				sb.WriteByte(')')
			} else {
				sb.WriteString(s.V)
			}
		default:
			sb.WriteString(s.V)
		}
	}
	return sb.String()
}

func writeMarkdownMarkedText(sb *strings.Builder, text string, marks []string) {
	norm, err := canonicalizeMarks(marks)
	if err != nil {
		norm = nil
	}
	for _, m := range norm {
		switch m {
		case "b":
			sb.WriteString("**")
		case "i":
			sb.WriteByte('*')
		case "s":
			sb.WriteString("~~")
		case "u":
			sb.WriteString("<u>")
		}
	}
	sb.WriteString(text)
	for i := len(norm) - 1; i >= 0; i-- {
		switch norm[i] {
		case "b":
			sb.WriteString("**")
		case "i":
			sb.WriteByte('*')
		case "s":
			sb.WriteString("~~")
		case "u":
			sb.WriteString("</u>")
		}
	}
}

func writeMarkdownCodeSpan(sb *strings.Builder, code string) {
	maxRun := 0
	curRun := 0
	for i := 0; i < len(code); i++ {
		if code[i] == '`' {
			curRun++
			if curRun > maxRun {
				maxRun = curRun
			}
		} else {
			curRun = 0
		}
	}
	fence := strings.Repeat("`", maxRun+1)
	sb.WriteString(fence)
	if maxRun > 0 && (strings.HasPrefix(code, "`") || strings.HasSuffix(code, "`")) {
		sb.WriteByte(' ')
		sb.WriteString(code)
		sb.WriteByte(' ')
	} else {
		sb.WriteString(code)
	}
	sb.WriteString(fence)
}

func endsWithSpace(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return r == ' ' || r == '\n' || r == '\t'
}

func startsWithSpace(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return r == ' ' || r == '\n' || r == '\t'
}

// RenderSpansHTML is the SOLE template.HTML producer in the codebase.
// It validates and contextually escapes every span value and attribute,
// emitting only allowlisted inline formatting tags, math HTML, links, and mention chips.
func RenderSpansHTML(spans []Span) template.HTML {
	if len(spans) == 0 {
		return template.HTML("")
	}
	var sb strings.Builder
	for _, s := range spans {
		if !utf8.ValidString(s.V) {
			continue
		}
		switch s.T {
		case SpanText:
			if s.V == "" {
				continue
			}
			marks, err := canonicalizeMarks(s.M)
			if err != nil {
				marks = nil
			}
			writeColoredMarkedText(&sb, s.V, marks, s.Color, s.BG)

		case SpanCode:
			if s.V == "" {
				continue
			}
			sb.WriteString("<code>")
			sb.WriteString(html.EscapeString(s.V))
			sb.WriteString("</code>")

		case SpanMath:
			if s.V == "" {
				continue
			}
			sb.WriteString(`<span class="math-inline" data-math="`)
			sb.WriteString(html.EscapeString(s.V))
			sb.WriteString(`" contenteditable="false">`)
			sb.WriteString(RenderMathHTML(s.V, false))
			sb.WriteString(`</span>`)

		case SpanMention:
			switch s.Kind {
			case "", "user":
				if s.V == "" || !ids.IsValid(s.ID) {
					sb.WriteString(html.EscapeString(s.V))
					continue
				}
				sb.WriteString(`<span data-mention data-user-id="`)
				sb.WriteString(html.EscapeString(strings.ToLower(s.ID)))
				sb.WriteString(`" contenteditable="false">`)
				sb.WriteString(html.EscapeString(s.V))
				sb.WriteString(`</span>`)
			case "page":
				if s.V == "" || !ids.IsValid(s.ID) {
					sb.WriteString(html.EscapeString(s.V))
					continue
				}
				if s.Href != "" && ValidateLinkHref(s.Href) == nil {
					sb.WriteString(`<a class="mention-chip mention-page" data-mention="page" data-page-id="`)
					sb.WriteString(html.EscapeString(strings.ToLower(s.ID)))
					sb.WriteString(`" href="`)
					sb.WriteString(html.EscapeString(s.Href))
					sb.WriteString(`" contenteditable="false">`)
					sb.WriteString(html.EscapeString(s.V))
					sb.WriteString(`</a>`)
				} else {
					sb.WriteString(`<span class="mention-chip mention-page" data-mention="page" data-page-id="`)
					sb.WriteString(html.EscapeString(strings.ToLower(s.ID)))
					sb.WriteString(`" contenteditable="false">`)
					sb.WriteString(html.EscapeString(s.V))
					sb.WriteString(`</span>`)
				}
			case "date":
				if s.V == "" {
					continue
				}
				escaped := html.EscapeString(s.V)
				sb.WriteString(`<span class="mention-chip mention-date" data-mention="date" data-date="`)
				sb.WriteString(escaped)
				sb.WriteString(`" contenteditable="false">`)
				sb.WriteString(escaped)
				sb.WriteString(`</span>`)
			default:
				sb.WriteString(html.EscapeString(s.V))
			}

		case SpanLink:
			if s.V == "" {
				continue
			}
			marks, err := canonicalizeMarks(s.M)
			if err != nil {
				marks = nil
			}
			if ValidateLinkHref(s.Href) != nil {
				writeColoredMarkedText(&sb, s.V, marks, s.Color, s.BG)
				continue
			}
			sb.WriteString(`<a href="`)
			sb.WriteString(html.EscapeString(s.Href))
			sb.WriteString(`" rel="noopener noreferrer nofollow ugc">`)
			writeColoredMarkedText(&sb, s.V, marks, s.Color, s.BG)
			sb.WriteString(`</a>`)
		}
	}
	// #nosec G203 -- All text and attributes are strictly allowlisted and html.EscapeString-escaped above.
	return template.HTML(sb.String())
}

func colorClasses(color, bg string) string {
	var parts []string
	if color != "" && IsValidColorToken(color) {
		parts = append(parts, "txt-"+color)
	}
	if bg != "" && IsValidColorToken(bg) {
		parts = append(parts, "bg-"+bg)
	}
	return strings.Join(parts, " ")
}

func writeColoredMarkedText(sb *strings.Builder, text string, marks []string, color, bg string) {
	cls := colorClasses(color, bg)
	if cls != "" {
		sb.WriteString(`<span class="`)
		sb.WriteString(cls)
		sb.WriteString(`">`)
	}
	writeMarkedText(sb, text, marks)
	if cls != "" {
		sb.WriteString(`</span>`)
	}
}

func writeMarkedText(sb *strings.Builder, text string, marks []string) {
	for _, m := range marks {
		sb.WriteByte('<')
		sb.WriteString(m)
		sb.WriteByte('>')
	}
	sb.WriteString(html.EscapeString(text))
	for i := len(marks) - 1; i >= 0; i-- {
		sb.WriteString("</")
		sb.WriteString(marks[i])
		sb.WriteByte('>')
	}
}

// ExtractPageLinks extracts deduplicated target page IDs from workspace-relative /w/{ws}/p/{pageID}
// links and page mention spans.
func ExtractPageLinks(spans []Span) []string {
	var seen map[string]struct{}
	var out []string
	add := func(pageID string) {
		if !ids.IsValid(pageID) {
			return
		}
		pageID = strings.ToLower(pageID)
		if seen == nil {
			seen = make(map[string]struct{})
		}
		if _, exists := seen[pageID]; !exists {
			seen[pageID] = struct{}{}
			out = append(out, pageID)
		}
	}
	for _, s := range spans {
		if s.T == SpanMention && s.Kind == "page" {
			add(s.ID)
			continue
		}
		if s.T != SpanLink || !strings.HasPrefix(s.Href, "/w/") {
			continue
		}
		u, err := url.Parse(s.Href)
		if err != nil {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
		// Expected path: w / {workspace_slug} / p / {page_id}
		if len(parts) < 4 || parts[0] != "w" || parts[2] != "p" {
			continue
		}
		add(parts[3])
	}
	return out
}

// ExtractMentions extracts deduplicated valid user IDs from user mention spans.
func ExtractMentions(spans []Span) []string {
	var seen map[string]struct{}
	var out []string
	for _, s := range spans {
		if s.T != SpanMention || (s.Kind != "" && s.Kind != "user") || !ids.IsValid(s.ID) {
			continue
		}
		uid := strings.ToLower(s.ID)
		if seen == nil {
			seen = make(map[string]struct{})
		}
		if _, exists := seen[uid]; !exists {
			seen[uid] = struct{}{}
			out = append(out, uid)
		}
	}
	return out
}
