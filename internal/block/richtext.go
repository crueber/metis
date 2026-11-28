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
	SpanMention = "mention"
	SpanLink    = "link"

	MaxSpans           = 10000
	MaxSerializedBytes = 100 * 1024
	MaxLinkHrefLen     = 2048
	MaxMentionLabelLen = 80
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

// Span represents a single inline rich-text element.
// No nested spans, offsets, or raw HTML strings are permitted.
type Span struct {
	T    string   `json:"t"`
	V    string   `json:"v"`
	M    []string `json:"m,omitempty"`
	ID   string   `json:"id,omitempty"`
	Href string   `json:"href,omitempty"`
}

// CanonicalizeSpans validates, normalizes, and merges inline spans.
// It drops empty text/code spans, sorts and deduplicates marks (b,i,s,u),
// merges adjacent text spans with identical marks, rejects invalid UTF-8 and
// control characters (except \n and \t), validates link URLs and mention IDs/labels,
// and enforces the 10,000-span and 100 KB serialized caps.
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
			if s.ID != "" || s.Href != "" {
				return nil, fmt.Errorf("%w: span %d text span cannot carry id or href", ErrInvalidSpans, i)
			}
			marks, err := canonicalizeMarks(s.M)
			if err != nil {
				return nil, fmt.Errorf("%w: span %d: %v", ErrInvalidSpans, i, err)
			}
			if s.V == "" {
				continue
			}
			if n := len(out); n > 0 && out[n-1].T == SpanText && slices.Equal(out[n-1].M, marks) {
				out[n-1].V += s.V
				continue
			}
			out = append(out, Span{
				T: SpanText,
				V: s.V,
				M: marks,
			})

		case SpanCode:
			if len(s.M) > 0 || s.ID != "" || s.Href != "" {
				return nil, fmt.Errorf("%w: span %d code span cannot carry marks, id, or href", ErrInvalidSpans, i)
			}
			if s.V == "" {
				continue
			}
			out = append(out, Span{
				T: SpanCode,
				V: s.V,
			})

		case SpanMention:
			if len(s.M) > 0 || s.Href != "" {
				return nil, fmt.Errorf("%w: span %d mention span cannot carry marks or href", ErrInvalidSpans, i)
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

		case SpanLink:
			if s.ID != "" {
				return nil, fmt.Errorf("%w: span %d link span cannot carry id", ErrInvalidSpans, i)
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
				T:    SpanLink,
				V:    s.V,
				M:    marks,
				Href: s.Href,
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
		if i > 0 && s.T != SpanText && spans[i-1].T != SpanText {
			prev := sb.String()
			if prev != "" && !endsWithSpace(prev) && !startsWithSpace(s.V) {
				sb.WriteByte(' ')
			}
		}
		sb.WriteString(s.V)
	}
	return sb.String()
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
// emitting only <b>, <i>, <s>, <u>, <code>, <a href="..." rel="noopener noreferrer nofollow ugc">,
// and <span data-mention data-user-id="...">.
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
			writeMarkedText(&sb, s.V, marks)

		case SpanCode:
			if s.V == "" {
				continue
			}
			sb.WriteString("<code>")
			sb.WriteString(html.EscapeString(s.V))
			sb.WriteString("</code>")

		case SpanMention:
			if s.V == "" || !ids.IsValid(s.ID) {
				sb.WriteString(html.EscapeString(s.V))
				continue
			}
			sb.WriteString(`<span data-mention data-user-id="`)
			sb.WriteString(html.EscapeString(strings.ToLower(s.ID)))
			sb.WriteString(`" contenteditable="false">`)
			sb.WriteString(html.EscapeString(s.V))
			sb.WriteString(`</span>`)

		case SpanLink:
			if s.V == "" {
				continue
			}
			marks, err := canonicalizeMarks(s.M)
			if err != nil {
				marks = nil
			}
			if ValidateLinkHref(s.Href) != nil {
				writeMarkedText(&sb, s.V, marks)
				continue
			}
			sb.WriteString(`<a href="`)
			sb.WriteString(html.EscapeString(s.Href))
			sb.WriteString(`" rel="noopener noreferrer nofollow ugc">`)
			writeMarkedText(&sb, s.V, marks)
			sb.WriteString(`</a>`)
		}
	}
	// #nosec G203 -- All text and attributes are strictly allowlisted and html.EscapeString-escaped above.
	return template.HTML(sb.String())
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

// ExtractPageLinks extracts deduplicated target page IDs from workspace-relative /w/{ws}/p/{pageID} links.
func ExtractPageLinks(spans []Span) []string {
	var seen map[string]struct{}
	var out []string
	for _, s := range spans {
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
		pageID := parts[3]
		if !ids.IsValid(pageID) {
			continue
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
	return out
}

// ExtractMentions extracts deduplicated valid user IDs from mention spans.
func ExtractMentions(spans []Span) []string {
	var seen map[string]struct{}
	var out []string
	for _, s := range spans {
		if s.T != SpanMention || !ids.IsValid(s.ID) {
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
