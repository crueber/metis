package block

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/ids"
)

const (
	TypeParagraph    = "paragraph"
	TypeHeading      = "heading"
	TypeBulletList   = "bullet_list"
	TypeNumberedList = "numbered_list"
	TypeTodo         = "todo"
	TypeCallout      = "callout"
	TypeToggle       = "toggle"
	TypeBlockquote   = "blockquote"
	TypeColumnList   = "column_list"
	TypeColumn       = "column"
	TypeEquation     = "equation"
	TypeTOC          = "toc"
	TypeBookmark     = "bookmark"
	TypeCode         = "code"
	TypeDivider      = "divider"
	TypeImage        = "image"
	TypeFile         = "file"
	TypeDatabase     = "database"
	TypeTable        = "table"

	MaxPropsBytes             = 64 * 1024
	MaxBlockBytes             = 100 * 1024
	MaxPropsDepth             = 8
	CurrentPropsSchemaVersion = 1

	maxCodeStringBytes  = 60 * 1024
	maxCaptionRunes     = 512
	maxIconRunes        = 32
	maxLanguageRunes    = 32
	maxFileNameRunes    = 255
	maxMimeRunes        = 128
	maxTableRows        = 500
	maxTableCols        = 50
	maxListItems        = 500
	maxListItemDepth    = 4
	maxEquationRunes    = 4096
	maxBookmarkURLLen   = 2048
	maxBookmarkTitle    = 200
	maxBookmarkDesc     = 400
	maxBookmarkSiteName = 80
)

var (
	ErrUnknownBlockType      = errors.New("unknown block type")
	ErrInvalidProps          = errors.New("invalid block props")
	ErrUnsupportedConversion = errors.New("unsupported block type conversion")
)

// Typed prop models for the 19 registered core block types.

type ParagraphProps struct {
	Text               []Span `json:"text"`
	Color              string `json:"color,omitempty"`
	BG                 string `json:"bg,omitempty"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type HeadingProps struct {
	Level              int    `json:"level"`
	Text               []Span `json:"text"`
	Toggleable         bool   `json:"toggleable,omitempty"`
	Open               bool   `json:"open,omitempty"`
	Color              string `json:"color,omitempty"`
	BG                 string `json:"bg,omitempty"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type ListItem struct {
	Text    []Span `json:"text"`
	Checked bool   `json:"checked,omitempty"`
	Depth   int    `json:"depth,omitempty"`
}

type BulletListProps struct {
	Items              []ListItem `json:"items"`
	PropsSchemaVersion int        `json:"props_schema_version"`
}

type NumberedListProps struct {
	Start              int        `json:"start,omitempty"`
	Items              []ListItem `json:"items"`
	PropsSchemaVersion int        `json:"props_schema_version"`
}

type TodoProps struct {
	Checked            bool       `json:"checked"`
	Text               []Span     `json:"text"`
	Items              []ListItem `json:"items,omitempty"`
	PropsSchemaVersion int        `json:"props_schema_version"`
}

// NormalizedItems returns the list items for a TodoProps, upgrading legacy
// single-item {checked, text} payloads into a 1-element slice.
func (p TodoProps) NormalizedItems() []ListItem {
	if len(p.Items) > 0 {
		return p.Items
	}
	return []ListItem{{Checked: p.Checked, Text: p.Text, Depth: 0}}
}

type CalloutProps struct {
	Icon               string `json:"icon"`
	Tone               string `json:"tone"`
	Text               []Span `json:"text"`
	Color              string `json:"color,omitempty"`
	BG                 string `json:"bg,omitempty"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type ToggleProps struct {
	Text               []Span `json:"text"`
	Open               bool   `json:"open,omitempty"`
	Color              string `json:"color,omitempty"`
	BG                 string `json:"bg,omitempty"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type BlockquoteProps struct {
	Text               []Span `json:"text"`
	Color              string `json:"color,omitempty"`
	BG                 string `json:"bg,omitempty"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type ColumnListProps struct {
	PropsSchemaVersion int `json:"props_schema_version"`
}

type ColumnProps struct {
	Width              int `json:"width,omitempty"`
	PropsSchemaVersion int `json:"props_schema_version"`
}

type EquationProps struct {
	Expression         string `json:"expression"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type TOCProps struct {
	PropsSchemaVersion int `json:"props_schema_version"`
}

type BookmarkProps struct {
	URL                string `json:"url"`
	Title              string `json:"title,omitempty"`
	Description        string `json:"description,omitempty"`
	SiteName           string `json:"site_name,omitempty"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type CodeProps struct {
	Language           string `json:"language"`
	Caption            string `json:"caption,omitempty"`
	Code               string `json:"code"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type DividerProps struct {
	PropsSchemaVersion int `json:"props_schema_version"`
}

type ImageProps struct {
	FileID             string `json:"file_id"`
	Caption            string `json:"caption,omitempty"`
	Alt                string `json:"alt,omitempty"`
	Width              int    `json:"width,omitempty"`
	Height             int    `json:"height,omitempty"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type FileProps struct {
	FileID             string `json:"file_id"`
	Name               string `json:"name"`
	SizeBytes          int64  `json:"size_bytes"`
	Mime               string `json:"mime"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type DatabaseProps struct {
	CollectionID       string `json:"collection_id"`
	ViewID             string `json:"view_id"`
	PropsSchemaVersion int    `json:"props_schema_version"`
}

type TableProps struct {
	Rows               [][][]Span `json:"rows"`
	RowVersions        []int64    `json:"row_versions,omitempty"`
	Header             bool       `json:"header"`
	PropsSchemaVersion int        `json:"props_schema_version"`
}

// UnknownProps preserves forward-versioned, unknown, or frontend plugin block props.
type UnknownProps struct {
	Type     string          `json:"type"`
	Raw      json.RawMessage `json:"raw"`
	ReadOnly bool            `json:"read_only"`
	Envelope PluginEnvelope  `json:"envelope,omitempty"`
}

// TypeSpec describes a registered v1 block type.
type TypeSpec struct {
	Type          string
	Template      string
	SchemaVersion int
	Validate      func(raw json.RawMessage) (normalized json.RawMessage, plainText string, err error)
	PlainText     func(raw json.RawMessage) (string, error)
}

var (
	knownTypeOrder = []string{
		TypeParagraph,
		TypeHeading,
		TypeBulletList,
		TypeNumberedList,
		TypeTodo,
		TypeCallout,
		TypeToggle,
		TypeBlockquote,
		TypeColumnList,
		TypeColumn,
		TypeEquation,
		TypeTOC,
		TypeBookmark,
		TypeCode,
		TypeDivider,
		TypeImage,
		TypeFile,
		TypeDatabase,
		TypeTable,
	}
	registry = map[string]TypeSpec{}

	allowedCalloutTones = map[string]bool{
		"neutral": true,
		"info":    true,
		"warning": true,
		"danger":  true,
		"success": true,
		"accent":  true,
	}
)

func init() {
	register := func(spec TypeSpec) {
		registry[spec.Type] = spec
	}

	register(TypeSpec{
		Type:          TypeParagraph,
		Template:      "blocks/paragraph.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateParagraph,
		PlainText:     plainTextFromPropText,
	})
	register(TypeSpec{
		Type:          TypeHeading,
		Template:      "blocks/heading.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateHeading,
		PlainText:     plainTextFromPropText,
	})
	register(TypeSpec{
		Type:          TypeBulletList,
		Template:      "blocks/bullet_list.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateBulletList,
		PlainText:     plainTextFromListItems,
	})
	register(TypeSpec{
		Type:          TypeNumberedList,
		Template:      "blocks/numbered_list.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateNumberedList,
		PlainText:     plainTextFromListItems,
	})
	register(TypeSpec{
		Type:          TypeTodo,
		Template:      "blocks/todo.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateTodo,
		PlainText:     plainTextFromTodo,
	})
	register(TypeSpec{
		Type:          TypeCallout,
		Template:      "blocks/callout.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateCallout,
		PlainText:     plainTextFromPropText,
	})
	register(TypeSpec{
		Type:          TypeToggle,
		Template:      "blocks/toggle.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateToggle,
		PlainText:     plainTextFromPropText,
	})
	register(TypeSpec{
		Type:          TypeBlockquote,
		Template:      "blocks/blockquote.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateBlockquote,
		PlainText:     plainTextFromPropText,
	})
	register(TypeSpec{
		Type:          TypeColumnList,
		Template:      "blocks/column_list.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateColumnList,
		PlainText:     func(json.RawMessage) (string, error) { return "", nil },
	})
	register(TypeSpec{
		Type:          TypeColumn,
		Template:      "blocks/column.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateColumn,
		PlainText:     func(json.RawMessage) (string, error) { return "", nil },
	})
	register(TypeSpec{
		Type:          TypeEquation,
		Template:      "blocks/equation.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateEquation,
		PlainText:     plainTextFromEquation,
	})
	register(TypeSpec{
		Type:          TypeTOC,
		Template:      "blocks/toc.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateTOC,
		PlainText:     func(json.RawMessage) (string, error) { return "", nil },
	})
	register(TypeSpec{
		Type:          TypeBookmark,
		Template:      "blocks/bookmark.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateBookmark,
		PlainText:     plainTextFromBookmark,
	})
	register(TypeSpec{
		Type:          TypeCode,
		Template:      "blocks/code.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateCode,
		PlainText:     plainTextFromCode,
	})
	register(TypeSpec{
		Type:          TypeDivider,
		Template:      "blocks/divider.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateDivider,
		PlainText:     func(json.RawMessage) (string, error) { return "", nil },
	})
	register(TypeSpec{
		Type:          TypeImage,
		Template:      "blocks/image.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateImage,
		PlainText:     plainTextFromImage,
	})
	register(TypeSpec{
		Type:          TypeFile,
		Template:      "blocks/file.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateFile,
		PlainText:     plainTextFromFile,
	})
	register(TypeSpec{
		Type:          TypeDatabase,
		Template:      "blocks/database.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateDatabase,
		PlainText:     func(json.RawMessage) (string, error) { return "", nil },
	})
	register(TypeSpec{
		Type:          TypeTable,
		Template:      "blocks/table.html",
		SchemaVersion: CurrentPropsSchemaVersion,
		Validate:      validateTable,
		PlainText:     plainTextFromTable,
	})
}

// IsKnown reports whether blockType is one of the 19 registered core block types.
func IsKnown(blockType string) bool {
	_, ok := registry[blockType]
	return ok
}

// KnownTypes returns a copy of all registered v1 block type names in canonical order.
func KnownTypes() []string {
	out := make([]string, len(knownTypeOrder))
	copy(out, knownTypeOrder)
	return out
}

// Lookup returns the TypeSpec for a registered block type.
func Lookup(blockType string) (TypeSpec, bool) {
	spec, ok := registry[blockType]
	return spec, ok
}

// TemplateName returns the partial template path for blockType, falling back to blocks/unknown.html.
func TemplateName(blockType string) string {
	if spec, ok := registry[blockType]; ok {
		return spec.Template
	}
	return "blocks/unknown.html"
}

// Validate validates and normalizes block props for blockType.
// For unknown or forward-versioned block types, it validates structural JSON bounds
// (<= 64 KB props, <= 100 KB serialized block, <= 8 nesting levels, valid UTF-8)
// and preserves the raw JSON props read-only without dropping fields.
func Validate(blockType string, rawProps json.RawMessage) (json.RawMessage, string, error) {
	if blockType == "" || len(blockType) > 64 || validateTextValue(blockType) != nil {
		return nil, "", fmt.Errorf("%w: invalid block type %q", ErrInvalidProps, blockType)
	}
	if len(bytes.TrimSpace(rawProps)) == 0 {
		rawProps = json.RawMessage(`{}`)
	}
	if err := checkRawJSONEnvelope(rawProps); err != nil {
		return nil, "", err
	}

	spec, ok := registry[blockType]
	if !ok {
		// Plugin or forward-versioned block type: validate JSON envelope + optional reserved _* metadata keys
		// and preserve all plugin-owned keys verbatim without dropping fields (ADR-030).
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(rawProps, &obj); err != nil || obj == nil {
			return nil, "", fmt.Errorf("%w: props must be a JSON object", ErrInvalidProps)
		}
		env, err := ValidatePluginEnvelope(obj)
		if err != nil {
			return nil, "", err
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, rawProps); err != nil {
			return nil, "", fmt.Errorf("%w: %v", ErrInvalidProps, err)
		}
		preserved := json.RawMessage(compact.Bytes())
		if len(preserved) > MaxPropsBytes {
			return nil, "", fmt.Errorf("%w: props exceed %d bytes", ErrInvalidProps, MaxPropsBytes)
		}
		if len(preserved)+len(env.SearchText)+256 > MaxBlockBytes {
			return nil, "", fmt.Errorf("%w: serialized block exceeds %d bytes", ErrInvalidProps, MaxBlockBytes)
		}
		return preserved, env.SearchText, nil
	}

	norm, pt, err := spec.Validate(rawProps)
	if err != nil {
		return nil, "", err
	}
	if len(norm) > MaxPropsBytes {
		return nil, "", fmt.Errorf("%w: normalized props exceed %d bytes", ErrInvalidProps, MaxPropsBytes)
	}
	if len(norm)+len(pt)+256 > MaxBlockBytes {
		return nil, "", fmt.Errorf("%w: serialized block exceeds %d bytes", ErrInvalidProps, MaxBlockBytes)
	}
	return norm, pt, nil
}

// ParseProps validates and decodes props into the corresponding typed struct (or UnknownProps).
func ParseProps(blockType string, rawProps json.RawMessage) (any, error) {
	norm, _, err := Validate(blockType, rawProps)
	if err != nil {
		return nil, err
	}
	switch blockType {
	case TypeParagraph:
		var p ParagraphProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeHeading:
		var p HeadingProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeBulletList:
		var p BulletListProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeNumberedList:
		var p NumberedListProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeTodo:
		var p TodoProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeCallout:
		var p CalloutProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeToggle:
		var p ToggleProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeBlockquote:
		var p BlockquoteProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeColumnList:
		var p ColumnListProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeColumn:
		var p ColumnProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeEquation:
		var p EquationProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeTOC:
		var p TOCProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeBookmark:
		var p BookmarkProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeCode:
		var p CodeProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeDivider:
		var p DividerProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeImage:
		var p ImageProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeFile:
		var p FileProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeDatabase:
		var p DatabaseProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	case TypeTable:
		var p TableProps
		if err := json.Unmarshal(norm, &p); err != nil {
			return nil, err
		}
		return p, nil
	default:
		return UnknownProps{
			Type:     blockType,
			Raw:      norm,
			ReadOnly: true,
			Envelope: ExtractPluginEnvelope(norm),
		}, nil
	}
}

func checkRawJSONEnvelope(raw json.RawMessage) error {
	if len(raw) > MaxPropsBytes {
		return fmt.Errorf("%w: props exceed %d bytes", ErrInvalidProps, MaxPropsBytes)
	}
	if !utf8.Valid(raw) {
		return fmt.Errorf("%w: invalid UTF-8 in props", ErrInvalidProps)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	depth := 0
	maxDepth := 0
	tokens := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: malformed JSON: %v", ErrInvalidProps, err)
		}
		tokens++
		if tokens == 1 {
			if delim, ok := tok.(json.Delim); !ok || delim != '{' {
				return fmt.Errorf("%w: props must be a JSON object", ErrInvalidProps)
			}
		}
		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{', '[':
				depth++
				if depth > maxDepth {
					maxDepth = depth
				}
				if maxDepth > MaxPropsDepth {
					return fmt.Errorf("%w: JSON nesting exceeds %d levels", ErrInvalidProps, MaxPropsDepth)
				}
			case '}', ']':
				depth--
			}
		}
	}
	if tokens == 0 {
		return fmt.Errorf("%w: empty props JSON", ErrInvalidProps)
	}
	return nil
}

func decodeStrictObject(raw json.RawMessage, allowed ...string) (map[string]json.RawMessage, int, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, 0, fmt.Errorf("%w: props must be a JSON object", ErrInvalidProps)
	}
	for k := range obj {
		if k == "props_schema_version" {
			continue
		}
		if !slices.Contains(allowed, k) {
			return nil, 0, fmt.Errorf("%w: unknown prop %q", ErrInvalidProps, k)
		}
	}
	schemaVer := 0
	if rawVer, ok := obj["props_schema_version"]; ok {
		if err := json.Unmarshal(rawVer, &schemaVer); err != nil {
			return nil, 0, fmt.Errorf("%w: invalid props_schema_version", ErrInvalidProps)
		}
		if schemaVer < 0 || schemaVer > CurrentPropsSchemaVersion {
			return nil, 0, fmt.Errorf("%w: unsupported props_schema_version %d", ErrInvalidProps, schemaVer)
		}
	}
	return obj, schemaVer, nil
}

func decodeSpansField(obj map[string]json.RawMessage, key string) ([]Span, error) {
	raw, ok := obj[key]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return []Span{}, nil
	}
	var spans []Span
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spans); err != nil {
		return nil, fmt.Errorf("%w: invalid %s spans: %v", ErrInvalidProps, key, err)
	}
	return CanonicalizeSpans(spans)
}

func marshalNormalized(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("%w: marshal error: %v", ErrInvalidProps, err)
	}
	return json.RawMessage(b), nil
}

func decodeColorFields(obj map[string]json.RawMessage) (string, string, error) {
	var color, bg string
	if rawColor, ok := obj["color"]; ok && !isJSONNull(rawColor) {
		if err := json.Unmarshal(rawColor, &color); err != nil {
			return "", "", fmt.Errorf("%w: invalid color", ErrInvalidProps)
		}
		if !IsValidColorToken(color) {
			return "", "", fmt.Errorf("%w: unsupported color token %q", ErrInvalidProps, color)
		}
	}
	if rawBG, ok := obj["bg"]; ok && !isJSONNull(rawBG) {
		if err := json.Unmarshal(rawBG, &bg); err != nil {
			return "", "", fmt.Errorf("%w: invalid bg", ErrInvalidProps)
		}
		if !IsValidColorToken(bg) {
			return "", "", fmt.Errorf("%w: unsupported bg token %q", ErrInvalidProps, bg)
		}
	}
	return color, bg, nil
}

func validateParagraph(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "text", "color", "bg")
	if err != nil {
		return nil, "", err
	}
	spans, err := decodeSpansField(obj, "text")
	if err != nil {
		return nil, "", err
	}
	color, bg, err := decodeColorFields(obj)
	if err != nil {
		return nil, "", err
	}
	out := ParagraphProps{
		Text:               spans,
		Color:              color,
		BG:                 bg,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, PlainText(spans), err
}

func validateHeading(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "level", "text", "toggleable", "open", "color", "bg")
	if err != nil {
		return nil, "", err
	}
	level := 2
	if rawLvl, ok := obj["level"]; ok {
		if err := json.Unmarshal(rawLvl, &level); err != nil {
			return nil, "", fmt.Errorf("%w: invalid heading level", ErrInvalidProps)
		}
		if level < 1 || level > 3 {
			return nil, "", fmt.Errorf("%w: heading level must be 1, 2, or 3 (got %d)", ErrInvalidProps, level)
		}
	}
	var toggleable, open bool
	if rawTog, ok := obj["toggleable"]; ok {
		if err := json.Unmarshal(rawTog, &toggleable); err != nil {
			return nil, "", fmt.Errorf("%w: invalid toggleable flag", ErrInvalidProps)
		}
	}
	if rawOpen, ok := obj["open"]; ok {
		if err := json.Unmarshal(rawOpen, &open); err != nil {
			return nil, "", fmt.Errorf("%w: invalid open flag", ErrInvalidProps)
		}
	}
	spans, err := decodeSpansField(obj, "text")
	if err != nil {
		return nil, "", err
	}
	color, bg, err := decodeColorFields(obj)
	if err != nil {
		return nil, "", err
	}
	out := HeadingProps{
		Level:              level,
		Text:               spans,
		Toggleable:         toggleable,
		Open:               open,
		Color:              color,
		BG:                 bg,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, PlainText(spans), err
}

func decodeListItems(raw json.RawMessage, allowChecked bool) ([]ListItem, error) {
	var rawItems []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawItems); err != nil {
		return nil, fmt.Errorf("%w: items must be an array", ErrInvalidProps)
	}
	if len(rawItems) == 0 {
		return []ListItem{{Text: []Span{}}}, nil
	}
	if len(rawItems) > maxListItems {
		return nil, fmt.Errorf("%w: list exceeds %d items", ErrInvalidProps, maxListItems)
	}
	out := make([]ListItem, len(rawItems))
	for i, itemObj := range rawItems {
		if itemObj == nil {
			return nil, fmt.Errorf("%w: items[%d] must be an object", ErrInvalidProps, i)
		}
		for k := range itemObj {
			if k != "text" && k != "depth" && (!allowChecked || k != "checked") {
				return nil, fmt.Errorf("%w: unknown field %q in items[%d]", ErrInvalidProps, k, i)
			}
		}
		spans, err := decodeSpansField(itemObj, "text")
		if err != nil {
			return nil, fmt.Errorf("%w: items[%d]: %v", ErrInvalidProps, i, err)
		}
		depth := 0
		if rawDepth, ok := itemObj["depth"]; ok {
			if err := json.Unmarshal(rawDepth, &depth); err != nil || depth < 0 || depth > maxListItemDepth {
				return nil, fmt.Errorf("%w: items[%d].depth must be 0..%d", ErrInvalidProps, i, maxListItemDepth)
			}
		}
		checked := false
		if allowChecked {
			if rawChk, ok := itemObj["checked"]; ok {
				if err := json.Unmarshal(rawChk, &checked); err != nil {
					return nil, fmt.Errorf("%w: items[%d].checked must be boolean", ErrInvalidProps, i)
				}
			}
		}
		out[i] = ListItem{Text: spans, Checked: checked, Depth: depth}
	}
	return out, nil
}

func listItemsPlainText(items []ListItem) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		if t := PlainText(it.Text); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}

func validateBulletList(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "items")
	if err != nil {
		return nil, "", err
	}
	items := []ListItem{{Text: []Span{}}}
	if rawItems, ok := obj["items"]; ok {
		items, err = decodeListItems(rawItems, false)
		if err != nil {
			return nil, "", err
		}
	}
	out := BulletListProps{Items: items, PropsSchemaVersion: CurrentPropsSchemaVersion}
	norm, err := marshalNormalized(out)
	return norm, listItemsPlainText(items), err
}

func validateNumberedList(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "start", "items")
	if err != nil {
		return nil, "", err
	}
	start := 1
	if rawStart, ok := obj["start"]; ok {
		if err := json.Unmarshal(rawStart, &start); err != nil || start < 1 || start > 9999 {
			return nil, "", fmt.Errorf("%w: start must be 1..9999", ErrInvalidProps)
		}
	}
	items := []ListItem{{Text: []Span{}}}
	if rawItems, ok := obj["items"]; ok {
		items, err = decodeListItems(rawItems, false)
		if err != nil {
			return nil, "", err
		}
	}
	out := NumberedListProps{Start: start, Items: items, PropsSchemaVersion: CurrentPropsSchemaVersion}
	norm, err := marshalNormalized(out)
	return norm, listItemsPlainText(items), err
}

func validateTodo(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "checked", "text", "items")
	if err != nil {
		return nil, "", err
	}
	if rawItems, ok := obj["items"]; ok && !isJSONNull(rawItems) {
		items, err := decodeListItems(rawItems, true)
		if err != nil {
			return nil, "", err
		}
		out := TodoProps{
			Checked:            items[0].Checked,
			Text:               items[0].Text,
			Items:              items,
			PropsSchemaVersion: CurrentPropsSchemaVersion,
		}
		norm, err := marshalNormalized(out)
		return norm, listItemsPlainText(items), err
	}
	checked := false
	if rawChecked, ok := obj["checked"]; ok {
		if err := json.Unmarshal(rawChecked, &checked); err != nil {
			return nil, "", fmt.Errorf("%w: invalid checked flag", ErrInvalidProps)
		}
	}
	spans, err := decodeSpansField(obj, "text")
	if err != nil {
		return nil, "", err
	}
	out := TodoProps{
		Checked:            checked,
		Text:               spans,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, PlainText(spans), err
}

func defaultCalloutIconForTone(tone string) string {
	switch tone {
	case "neutral":
		return "note"
	case "warning":
		return "warning"
	case "success":
		return "check"
	case "danger":
		return "alert"
	case "accent":
		return "tip"
	default:
		return "info"
	}
}

func validateCallout(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "icon", "tone", "text", "color", "bg")
	if err != nil {
		return nil, "", err
	}
	tone := "neutral"
	if rawTone, ok := obj["tone"]; ok {
		if err := json.Unmarshal(rawTone, &tone); err != nil {
			return nil, "", fmt.Errorf("%w: invalid tone", ErrInvalidProps)
		}
		if tone == "" {
			tone = "neutral"
		}
		if !allowedCalloutTones[tone] {
			return nil, "", fmt.Errorf("%w: unsupported callout tone %q", ErrInvalidProps, tone)
		}
	}
	icon := ""
	if rawIcon, ok := obj["icon"]; ok {
		if err := json.Unmarshal(rawIcon, &icon); err != nil {
			return nil, "", fmt.Errorf("%w: invalid icon", ErrInvalidProps)
		}
		if err := validateTextValue(icon); err != nil || utf8.RuneCountInString(icon) > maxIconRunes {
			return nil, "", fmt.Errorf("%w: invalid callout icon", ErrInvalidProps)
		}
	}
	if icon == "" {
		icon = defaultCalloutIconForTone(tone)
	}
	spans, err := decodeSpansField(obj, "text")
	if err != nil {
		return nil, "", err
	}
	color, bg, err := decodeColorFields(obj)
	if err != nil {
		return nil, "", err
	}
	out := CalloutProps{
		Icon:               icon,
		Tone:               tone,
		Text:               spans,
		Color:              color,
		BG:                 bg,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, PlainText(spans), err
}

func validateToggle(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "text", "open", "color", "bg")
	if err != nil {
		return nil, "", err
	}
	spans, err := decodeSpansField(obj, "text")
	if err != nil {
		return nil, "", err
	}
	var open bool
	if rawOpen, ok := obj["open"]; ok {
		if err := json.Unmarshal(rawOpen, &open); err != nil {
			return nil, "", fmt.Errorf("%w: invalid open flag", ErrInvalidProps)
		}
	}
	color, bg, err := decodeColorFields(obj)
	if err != nil {
		return nil, "", err
	}
	out := ToggleProps{
		Text:               spans,
		Open:               open,
		Color:              color,
		BG:                 bg,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, PlainText(spans), err
}

func validateBlockquote(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "text", "color", "bg")
	if err != nil {
		return nil, "", err
	}
	spans, err := decodeSpansField(obj, "text")
	if err != nil {
		return nil, "", err
	}
	color, bg, err := decodeColorFields(obj)
	if err != nil {
		return nil, "", err
	}
	out := BlockquoteProps{
		Text:               spans,
		Color:              color,
		BG:                 bg,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, PlainText(spans), err
}

func validateColumnList(raw json.RawMessage) (json.RawMessage, string, error) {
	if _, _, err := decodeStrictObject(raw); err != nil {
		return nil, "", err
	}
	norm, err := marshalNormalized(ColumnListProps{PropsSchemaVersion: CurrentPropsSchemaVersion})
	return norm, "", err
}

func validateColumn(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "width")
	if err != nil {
		return nil, "", err
	}
	var width int
	if rawW, ok := obj["width"]; ok {
		if err := json.Unmarshal(rawW, &width); err != nil {
			return nil, "", fmt.Errorf("%w: invalid column width", ErrInvalidProps)
		}
		if width != 0 && (width < 10 || width > 90) {
			return nil, "", fmt.Errorf("%w: column width must be 0 or 10..90 (got %d)", ErrInvalidProps, width)
		}
	}
	norm, err := marshalNormalized(ColumnProps{Width: width, PropsSchemaVersion: CurrentPropsSchemaVersion})
	return norm, "", err
}

func validateEquation(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "expression")
	if err != nil {
		return nil, "", err
	}
	var expr string
	if rawExpr, ok := obj["expression"]; ok {
		if err := json.Unmarshal(rawExpr, &expr); err != nil {
			return nil, "", fmt.Errorf("%w: invalid equation expression", ErrInvalidProps)
		}
		if err := validateTextValue(expr); err != nil {
			return nil, "", fmt.Errorf("%w: equation expression %v", ErrInvalidProps, err)
		}
		if utf8.RuneCountInString(expr) > maxEquationRunes {
			return nil, "", fmt.Errorf("%w: equation expression exceeds %d chars", ErrInvalidProps, maxEquationRunes)
		}
	}
	norm, err := marshalNormalized(EquationProps{
		Expression:         expr,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	})
	return norm, expr, err
}

func validateTOC(raw json.RawMessage) (json.RawMessage, string, error) {
	if _, _, err := decodeStrictObject(raw); err != nil {
		return nil, "", err
	}
	norm, err := marshalNormalized(TOCProps{PropsSchemaVersion: CurrentPropsSchemaVersion})
	return norm, "", err
}

func validateBookmark(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "url", "title", "description", "site_name")
	if err != nil {
		return nil, "", err
	}
	var rawURL, title, desc, siteName string
	if u, ok := obj["url"]; ok {
		if err := json.Unmarshal(u, &rawURL); err != nil {
			return nil, "", fmt.Errorf("%w: invalid bookmark url", ErrInvalidProps)
		}
	}
	if err := validateBookmarkURL(rawURL); err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidProps, err)
	}
	if v, ok := obj["title"]; ok {
		if err := json.Unmarshal(v, &title); err != nil {
			return nil, "", fmt.Errorf("%w: invalid bookmark title", ErrInvalidProps)
		}
		if err := validateTextValue(title); err != nil || utf8.RuneCountInString(title) > maxBookmarkTitle {
			return nil, "", fmt.Errorf("%w: invalid bookmark title", ErrInvalidProps)
		}
	}
	if v, ok := obj["description"]; ok {
		if err := json.Unmarshal(v, &desc); err != nil {
			return nil, "", fmt.Errorf("%w: invalid bookmark description", ErrInvalidProps)
		}
		if err := validateTextValue(desc); err != nil || utf8.RuneCountInString(desc) > maxBookmarkDesc {
			return nil, "", fmt.Errorf("%w: invalid bookmark description", ErrInvalidProps)
		}
	}
	if v, ok := obj["site_name"]; ok {
		if err := json.Unmarshal(v, &siteName); err != nil {
			return nil, "", fmt.Errorf("%w: invalid bookmark site_name", ErrInvalidProps)
		}
		if err := validateTextValue(siteName); err != nil || utf8.RuneCountInString(siteName) > maxBookmarkSiteName {
			return nil, "", fmt.Errorf("%w: invalid bookmark site_name", ErrInvalidProps)
		}
	}
	out := BookmarkProps{
		URL:                rawURL,
		Title:              title,
		Description:        desc,
		SiteName:           siteName,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, bookmarkPlainText(title, desc, siteName, rawURL), err
}

func validateBookmarkURL(raw string) error {
	if raw == "" {
		return errors.New("bookmark url cannot be empty")
	}
	if len(raw) > maxBookmarkURLLen {
		return fmt.Errorf("bookmark url exceeds %d bytes", maxBookmarkURLLen)
	}
	if !utf8.ValidString(raw) {
		return errors.New("bookmark url invalid UTF-8")
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("bookmark url cannot contain whitespace or control characters")
		}
	}
	if strings.ContainsRune(raw, '\\') {
		return errors.New("bookmark url cannot contain backslash")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid bookmark url: %v", err)
	}
	if u.User != nil {
		return errors.New("bookmark url cannot contain embedded credentials")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host == "" {
			return errors.New("bookmark url missing host")
		}
		if strings.Contains(u.Host, "@") {
			return errors.New("bookmark url cannot contain embedded credentials")
		}
		return nil
	default:
		return fmt.Errorf("bookmark url scheme %q must be http or https", u.Scheme)
	}
}

func bookmarkPlainText(title, desc, siteName, rawURL string) string {
	var parts []string
	for _, s := range []string{title, desc, siteName, rawURL} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

func validateCode(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "language", "caption", "code")
	if err != nil {
		return nil, "", err
	}
	var lang, caption, code string
	if rawLang, ok := obj["language"]; ok {
		if err := json.Unmarshal(rawLang, &lang); err != nil {
			return nil, "", fmt.Errorf("%w: invalid language", ErrInvalidProps)
		}
		if err := validateSingleLineText(lang, maxLanguageRunes); err != nil {
			return nil, "", fmt.Errorf("%w: language %v", ErrInvalidProps, err)
		}
	}
	if rawCap, ok := obj["caption"]; ok {
		if err := json.Unmarshal(rawCap, &caption); err != nil {
			return nil, "", fmt.Errorf("%w: invalid caption", ErrInvalidProps)
		}
		if err := validateSingleLineText(caption, maxCaptionRunes); err != nil {
			return nil, "", fmt.Errorf("%w: caption %v", ErrInvalidProps, err)
		}
	}
	if rawCode, ok := obj["code"]; ok {
		if err := json.Unmarshal(rawCode, &code); err != nil {
			return nil, "", fmt.Errorf("%w: invalid code", ErrInvalidProps)
		}
		if err := validateTextValue(code); err != nil {
			return nil, "", fmt.Errorf("%w: code %v", ErrInvalidProps, err)
		}
		if len(code) > maxCodeStringBytes {
			return nil, "", fmt.Errorf("%w: code exceeds %d bytes", ErrInvalidProps, maxCodeStringBytes)
		}
	}
	out := CodeProps{
		Language:           lang,
		Caption:            caption,
		Code:               code,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, codePlainText(caption, code), err
}

func codePlainText(caption, code string) string {
	switch {
	case caption != "" && code != "":
		return caption + " " + code
	case code != "":
		return code
	default:
		return caption
	}
}

func validateDivider(raw json.RawMessage) (json.RawMessage, string, error) {
	if _, _, err := decodeStrictObject(raw); err != nil {
		return nil, "", err
	}
	norm, err := marshalNormalized(DividerProps{PropsSchemaVersion: CurrentPropsSchemaVersion})
	return norm, "", err
}

func validateImage(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "file_id", "caption", "alt", "width", "height")
	if err != nil {
		return nil, "", err
	}
	var fileID, caption, alt string
	var width, height int

	if rawID, ok := obj["file_id"]; ok {
		if err := json.Unmarshal(rawID, &fileID); err != nil {
			return nil, "", fmt.Errorf("%w: invalid file_id", ErrInvalidProps)
		}
		if fileID != "" && !ids.IsValid(fileID) {
			return nil, "", fmt.Errorf("%w: invalid image file_id UUID", ErrInvalidProps)
		}
		fileID = strings.ToLower(fileID)
	}
	if rawCap, ok := obj["caption"]; ok {
		if err := json.Unmarshal(rawCap, &caption); err != nil {
			return nil, "", fmt.Errorf("%w: invalid caption", ErrInvalidProps)
		}
		if err := validateTextValue(caption); err != nil || utf8.RuneCountInString(caption) > maxCaptionRunes {
			return nil, "", fmt.Errorf("%w: invalid image caption", ErrInvalidProps)
		}
	}
	if rawAlt, ok := obj["alt"]; ok {
		if err := json.Unmarshal(rawAlt, &alt); err != nil {
			return nil, "", fmt.Errorf("%w: invalid alt", ErrInvalidProps)
		}
		if err := validateTextValue(alt); err != nil || utf8.RuneCountInString(alt) > maxCaptionRunes {
			return nil, "", fmt.Errorf("%w: invalid image alt", ErrInvalidProps)
		}
	}
	if rawW, ok := obj["width"]; ok {
		if err := json.Unmarshal(rawW, &width); err != nil || width < 0 {
			return nil, "", fmt.Errorf("%w: invalid image width", ErrInvalidProps)
		}
	}
	if rawH, ok := obj["height"]; ok {
		if err := json.Unmarshal(rawH, &height); err != nil || height < 0 {
			return nil, "", fmt.Errorf("%w: invalid image height", ErrInvalidProps)
		}
	}
	out := ImageProps{
		FileID:             fileID,
		Caption:            caption,
		Alt:                alt,
		Width:              width,
		Height:             height,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	pt := caption
	if pt == "" {
		pt = alt
	}
	return norm, pt, err
}

func validateFile(raw json.RawMessage) (json.RawMessage, string, error) {
	// Accept legacy "size" alongside "size_bytes" and upgrade to "size_bytes" at props_schema_version 1.
	obj, _, err := decodeStrictObject(raw, "file_id", "name", "size_bytes", "size", "mime")
	if err != nil {
		return nil, "", err
	}
	var fileID, name, mime string
	var sizeBytes int64

	if rawID, ok := obj["file_id"]; ok {
		if err := json.Unmarshal(rawID, &fileID); err != nil {
			return nil, "", fmt.Errorf("%w: invalid file_id", ErrInvalidProps)
		}
		if fileID != "" && !ids.IsValid(fileID) {
			return nil, "", fmt.Errorf("%w: invalid file_id UUID", ErrInvalidProps)
		}
		fileID = strings.ToLower(fileID)
	}
	if rawName, ok := obj["name"]; ok {
		if err := json.Unmarshal(rawName, &name); err != nil {
			return nil, "", fmt.Errorf("%w: invalid file name", ErrInvalidProps)
		}
		if err := validateSingleLineText(name, maxFileNameRunes); err != nil {
			return nil, "", fmt.Errorf("%w: file name %v", ErrInvalidProps, err)
		}
	}
	if rawSize, ok := obj["size_bytes"]; ok {
		if err := json.Unmarshal(rawSize, &sizeBytes); err != nil || sizeBytes < 0 {
			return nil, "", fmt.Errorf("%w: invalid size_bytes", ErrInvalidProps)
		}
	} else if rawLegacySize, ok := obj["size"]; ok {
		if err := json.Unmarshal(rawLegacySize, &sizeBytes); err != nil || sizeBytes < 0 {
			return nil, "", fmt.Errorf("%w: invalid size", ErrInvalidProps)
		}
	}
	if rawMime, ok := obj["mime"]; ok {
		if err := json.Unmarshal(rawMime, &mime); err != nil {
			return nil, "", fmt.Errorf("%w: invalid mime", ErrInvalidProps)
		}
		if err := validateSingleLineText(mime, maxMimeRunes); err != nil {
			return nil, "", fmt.Errorf("%w: mime %v", ErrInvalidProps, err)
		}
	}
	out := FileProps{
		FileID:             fileID,
		Name:               name,
		SizeBytes:          sizeBytes,
		Mime:               mime,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, name, err
}

func validateDatabase(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "collection_id", "view_id")
	if err != nil {
		return nil, "", err
	}
	var collectionID, viewID string
	if rawCID, ok := obj["collection_id"]; ok {
		if err := json.Unmarshal(rawCID, &collectionID); err != nil {
			return nil, "", fmt.Errorf("%w: invalid collection_id", ErrInvalidProps)
		}
		if collectionID != "" && !ids.IsValid(collectionID) {
			return nil, "", fmt.Errorf("%w: invalid collection_id UUID", ErrInvalidProps)
		}
		collectionID = strings.ToLower(collectionID)
	}
	if rawVID, ok := obj["view_id"]; ok {
		if err := json.Unmarshal(rawVID, &viewID); err != nil {
			return nil, "", fmt.Errorf("%w: invalid view_id", ErrInvalidProps)
		}
		if viewID != "" && !ids.IsValid(viewID) {
			return nil, "", fmt.Errorf("%w: invalid view_id UUID", ErrInvalidProps)
		}
		viewID = strings.ToLower(viewID)
	}
	out := DatabaseProps{
		CollectionID:       collectionID,
		ViewID:             viewID,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, "", err
}

func validateTable(raw json.RawMessage) (json.RawMessage, string, error) {
	obj, _, err := decodeStrictObject(raw, "rows", "row_versions", "header")
	if err != nil {
		return nil, "", err
	}
	header := false
	if rawHeader, ok := obj["header"]; ok {
		if err := json.Unmarshal(rawHeader, &header); err != nil {
			return nil, "", fmt.Errorf("%w: invalid header flag", ErrInvalidProps)
		}
	}

	rows := [][][]Span{}
	if rawRows, ok := obj["rows"]; ok && !bytes.Equal(bytes.TrimSpace(rawRows), []byte("null")) {
		var rawRowSlices [][]json.RawMessage
		if err := json.Unmarshal(rawRows, &rawRowSlices); err != nil {
			return nil, "", fmt.Errorf("%w: invalid table rows: %v", ErrInvalidProps, err)
		}
		if len(rawRowSlices) > maxTableRows {
			return nil, "", fmt.Errorf("%w: table exceeds %d rows", ErrInvalidProps, maxTableRows)
		}
		rows = make([][][]Span, len(rawRowSlices))
		for r, rawCells := range rawRowSlices {
			if len(rawCells) > maxTableCols {
				return nil, "", fmt.Errorf("%w: table row %d exceeds %d columns", ErrInvalidProps, r, maxTableCols)
			}
			row := make([][]Span, len(rawCells))
			for c, rawCell := range rawCells {
				trimmed := bytes.TrimSpace(rawCell)
				if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
					return nil, "", fmt.Errorf("%w: table cell (%d,%d) cannot be null", ErrInvalidProps, r, c)
				}
				var cellSpans []Span
				if trimmed[0] == '{' {
					// Accept single-span shorthand per doc sketch and upgrade to []Span.
					var single Span
					dec := json.NewDecoder(bytes.NewReader(trimmed))
					dec.DisallowUnknownFields()
					if err := dec.Decode(&single); err != nil {
						return nil, "", fmt.Errorf("%w: table cell (%d,%d): %v", ErrInvalidProps, r, c, err)
					}
					cellSpans = []Span{single}
				} else {
					dec := json.NewDecoder(bytes.NewReader(trimmed))
					dec.DisallowUnknownFields()
					if err := dec.Decode(&cellSpans); err != nil {
						return nil, "", fmt.Errorf("%w: table cell (%d,%d): %v", ErrInvalidProps, r, c, err)
					}
				}
				canon, err := CanonicalizeSpans(cellSpans)
				if err != nil {
					return nil, "", fmt.Errorf("%w: table cell (%d,%d): %v", ErrInvalidProps, r, c, err)
				}
				row[c] = canon
			}
			rows[r] = row
		}
	}

	var rowVersions []int64
	if rawRVs, ok := obj["row_versions"]; ok && !bytes.Equal(bytes.TrimSpace(rawRVs), []byte("null")) {
		if err := json.Unmarshal(rawRVs, &rowVersions); err != nil {
			return nil, "", fmt.Errorf("%w: invalid row_versions", ErrInvalidProps)
		}
		if len(rowVersions) != len(rows) {
			return nil, "", fmt.Errorf("%w: row_versions length (%d) must match rows length (%d)", ErrInvalidProps, len(rowVersions), len(rows))
		}
		for i, rv := range rowVersions {
			if rv < 1 {
				return nil, "", fmt.Errorf("%w: row_versions[%d] must be >= 1", ErrInvalidProps, i)
			}
		}
	} else if len(rows) > 0 {
		rowVersions = make([]int64, len(rows))
		for i := range rowVersions {
			rowVersions[i] = 1
		}
	}

	out := TableProps{
		Rows:               rows,
		RowVersions:        rowVersions,
		Header:             header,
		PropsSchemaVersion: CurrentPropsSchemaVersion,
	}
	norm, err := marshalNormalized(out)
	return norm, tablePlainText(rows), err
}

func tablePlainText(rows [][][]Span) string {
	var parts []string
	for _, row := range rows {
		for _, cell := range row {
			if pt := PlainText(cell); pt != "" {
				parts = append(parts, pt)
			}
		}
	}
	return strings.Join(parts, " ")
}

func validateSingleLineText(s string, maxRunes int) error {
	if err := validateTextValue(s); err != nil {
		return err
	}
	if strings.ContainsRune(s, '\n') {
		return errors.New("newline not allowed")
	}
	if utf8.RuneCountInString(s) > maxRunes {
		return fmt.Errorf("exceeds %d characters", maxRunes)
	}
	return nil
}

func plainTextFromPropText(raw json.RawMessage) (string, error) {
	var p struct {
		Text []Span `json:"text"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	return PlainText(p.Text), nil
}

func plainTextFromCode(raw json.RawMessage) (string, error) {
	var p CodeProps
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	return codePlainText(p.Caption, p.Code), nil
}

func plainTextFromImage(raw json.RawMessage) (string, error) {
	var p ImageProps
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	if p.Caption != "" {
		return p.Caption, nil
	}
	return p.Alt, nil
}

func plainTextFromFile(raw json.RawMessage) (string, error) {
	var p FileProps
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	return p.Name, nil
}

func plainTextFromTable(raw json.RawMessage) (string, error) {
	var p TableProps
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	return tablePlainText(p.Rows), nil
}

func plainTextFromEquation(raw json.RawMessage) (string, error) {
	var p EquationProps
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	return p.Expression, nil
}

func plainTextFromBookmark(raw json.RawMessage) (string, error) {
	var p BookmarkProps
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	return bookmarkPlainText(p.Title, p.Description, p.SiteName, p.URL), nil
}

func plainTextFromListItems(raw json.RawMessage) (string, error) {
	var p struct {
		Items []ListItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	return listItemsPlainText(p.Items), nil
}

func plainTextFromTodo(raw json.RawMessage) (string, error) {
	var p TodoProps
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	if len(p.Items) > 0 {
		return listItemsPlainText(p.Items), nil
	}
	return PlainText(p.Text), nil
}

var textConvertibleTypes = map[string]bool{
	TypeParagraph:    true,
	TypeHeading:      true,
	TypeBulletList:   true,
	TypeNumberedList: true,
	TypeTodo:         true,
	TypeCallout:      true,
	TypeToggle:       true,
	TypeBlockquote:   true,
	TypeCode:         true,
}

// IsListType reports whether a block type is one of the unified multi-item list types.
func IsListType(t string) bool {
	return t == TypeBulletList || t == TypeNumberedList || t == TypeTodo
}

func extractListItemsForConvert(fromType string, normSrc json.RawMessage) ([]ListItem, error) {
	switch fromType {
	case TypeBulletList:
		var p BulletListProps
		if err := json.Unmarshal(normSrc, &p); err != nil {
			return nil, err
		}
		return p.Items, nil
	case TypeNumberedList:
		var p NumberedListProps
		if err := json.Unmarshal(normSrc, &p); err != nil {
			return nil, err
		}
		return p.Items, nil
	case TypeTodo:
		var p TodoProps
		if err := json.Unmarshal(normSrc, &p); err != nil {
			return nil, err
		}
		return p.NormalizedItems(), nil
	default:
		return nil, nil
	}
}

// CanConvert reports whether a block of fromType can be converted to toType.
func CanConvert(fromType, toType string) bool {
	if !IsKnown(fromType) || !IsKnown(toType) {
		return false
	}
	if fromType == toType {
		return true
	}
	return textConvertibleTypes[fromType] && textConvertibleTypes[toType]
}

// ConvertProps converts normalized props from fromType to toType, preserving inline text, list items, or code content.
func ConvertProps(fromType, toType string, rawProps json.RawMessage) (json.RawMessage, error) {
	if !CanConvert(fromType, toType) {
		return nil, fmt.Errorf("%w: %s -> %s", ErrUnsupportedConversion, fromType, toType)
	}
	normSrc, _, err := Validate(fromType, rawProps)
	if err != nil {
		return nil, err
	}
	if fromType == toType {
		return normSrc, nil
	}

	// List -> List preserves all items and depths directly.
	if IsListType(fromType) && IsListType(toType) {
		srcItems, err := extractListItemsForConvert(fromType, normSrc)
		if err != nil {
			return nil, err
		}
		if len(srcItems) == 0 {
			srcItems = []ListItem{{Text: []Span{}}}
		}
		var target any
		switch toType {
		case TypeBulletList:
			cleaned := make([]ListItem, len(srcItems))
			for i, it := range srcItems {
				cleaned[i] = ListItem{Text: it.Text, Depth: it.Depth}
			}
			target = BulletListProps{Items: cleaned, PropsSchemaVersion: CurrentPropsSchemaVersion}
		case TypeNumberedList:
			cleaned := make([]ListItem, len(srcItems))
			for i, it := range srcItems {
				cleaned[i] = ListItem{Text: it.Text, Depth: it.Depth}
			}
			target = NumberedListProps{Start: 1, Items: cleaned, PropsSchemaVersion: CurrentPropsSchemaVersion}
		case TypeTodo:
			target = TodoProps{Checked: srcItems[0].Checked, Text: srcItems[0].Text, Items: srcItems, PropsSchemaVersion: CurrentPropsSchemaVersion}
		}
		rawTarget, err := marshalNormalized(target)
		if err != nil {
			return nil, err
		}
		normTarget, _, err := Validate(toType, rawTarget)
		return normTarget, err
	}

	// Extract source text spans or plain code string.
	var spans []Span
	if fromType == TypeCode {
		var cp CodeProps
		if err := json.Unmarshal(normSrc, &cp); err != nil {
			return nil, err
		}
		if cp.Code != "" {
			spans, err = CanonicalizeSpans([]Span{{T: SpanText, V: cp.Code}})
			if err != nil {
				return nil, err
			}
		} else {
			spans = []Span{}
		}
	} else if IsListType(fromType) {
		srcItems, err := extractListItemsForConvert(fromType, normSrc)
		if err != nil {
			return nil, err
		}
		for i, it := range srcItems {
			if i > 0 {
				spans = append(spans, Span{T: SpanText, V: "\n"})
			}
			spans = append(spans, it.Text...)
		}
		if len(spans) > 0 {
			spans, err = CanonicalizeSpans(spans)
			if err != nil {
				return nil, err
			}
		} else {
			spans = []Span{}
		}
	} else {
		var tp struct {
			Text []Span `json:"text"`
		}
		if err := json.Unmarshal(normSrc, &tp); err != nil {
			return nil, err
		}
		spans = tp.Text
		if spans == nil {
			spans = []Span{}
		}
	}

	var target any
	switch toType {
	case TypeParagraph:
		target = ParagraphProps{Text: spans, PropsSchemaVersion: CurrentPropsSchemaVersion}
	case TypeHeading:
		target = HeadingProps{Level: 2, Text: spans, PropsSchemaVersion: CurrentPropsSchemaVersion}
	case TypeBulletList:
		target = BulletListProps{Items: []ListItem{{Text: spans}}, PropsSchemaVersion: CurrentPropsSchemaVersion}
	case TypeNumberedList:
		target = NumberedListProps{Start: 1, Items: []ListItem{{Text: spans}}, PropsSchemaVersion: CurrentPropsSchemaVersion}
	case TypeTodo:
		target = TodoProps{Checked: false, Text: spans, Items: []ListItem{{Checked: false, Text: spans}}, PropsSchemaVersion: CurrentPropsSchemaVersion}
	case TypeCallout:
		target = CalloutProps{Icon: defaultCalloutIconForTone("neutral"), Tone: "neutral", Text: spans, PropsSchemaVersion: CurrentPropsSchemaVersion}
	case TypeToggle:
		target = ToggleProps{Text: spans, PropsSchemaVersion: CurrentPropsSchemaVersion}
	case TypeBlockquote:
		target = BlockquoteProps{Text: spans, PropsSchemaVersion: CurrentPropsSchemaVersion}
	case TypeCode:
		target = CodeProps{Code: PlainText(spans), PropsSchemaVersion: CurrentPropsSchemaVersion}
	default:
		return nil, fmt.Errorf("%w: %s -> %s", ErrUnsupportedConversion, fromType, toType)
	}

	rawTarget, err := marshalNormalized(target)
	if err != nil {
		return nil, err
	}
	normTarget, _, err := Validate(toType, rawTarget)
	return normTarget, err
}

// ExtractLinksAndMentions extracts deduplicated page link IDs and mentioned user IDs
// from any block type's props.
func ExtractLinksAndMentions(blockType string, rawProps json.RawMessage) (pageLinks []string, mentions []string, err error) {
	if !IsKnown(blockType) {
		return nil, nil, nil
	}
	var allSpans []Span
	switch blockType {
	case TypeParagraph, TypeHeading, TypeCallout, TypeToggle, TypeBlockquote:
		var p struct {
			Text []Span `json:"text"`
		}
		if err := json.Unmarshal(rawProps, &p); err != nil {
			return nil, nil, err
		}
		allSpans = p.Text
	case TypeBulletList, TypeNumberedList:
		var p struct {
			Items []ListItem `json:"items"`
		}
		if err := json.Unmarshal(rawProps, &p); err != nil {
			return nil, nil, err
		}
		for _, it := range p.Items {
			allSpans = append(allSpans, it.Text...)
		}
	case TypeTodo:
		var p TodoProps
		if err := json.Unmarshal(rawProps, &p); err != nil {
			return nil, nil, err
		}
		for _, it := range p.NormalizedItems() {
			allSpans = append(allSpans, it.Text...)
		}
	case TypeTable:
		var p TableProps
		if err := json.Unmarshal(rawProps, &p); err != nil {
			return nil, nil, err
		}
		for _, row := range p.Rows {
			for _, cell := range row {
				allSpans = append(allSpans, cell...)
			}
		}
	default:
		return nil, nil, nil
	}
	return ExtractPageLinks(allSpans), ExtractMentions(allSpans), nil
}
