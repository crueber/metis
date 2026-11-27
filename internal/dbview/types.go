package dbview

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	PropTitle    = "title"
	PropText     = "text"
	PropNumber   = "number"
	PropSelect   = "select"
	PropStatus   = "status"
	PropDate     = "date"
	PropPerson   = "person"
	PropCheckbox = "checkbox"

	ViewTable = "table"
	ViewBoard = "board"
	ViewList  = "list"

	FilterAll    = "all"
	FilterActive = "active"
	FilterDone   = "done"

	SortAsc  = "asc"
	SortDesc = "desc"

	maxTextCellBytes = 10 * 1024
	maxTitleRunes    = 500
)

var (
	ErrInvalidPropertyType   = errors.New("invalid property type")
	ErrInvalidPropertyConfig = errors.New("invalid property config")
	ErrInvalidCellValue      = errors.New("invalid cell value")
	ErrLossyTypeChange       = errors.New("lossy property type conversion requires confirmation")
	ErrInvalidView           = errors.New("invalid view or config")
	ErrNotFound              = errors.New("collection, view, property, or row not found")
	ErrConflict              = errors.New("optimistic version conflict")
)

var allPropertyTypes = []string{
	PropTitle,
	PropText,
	PropNumber,
	PropSelect,
	PropStatus,
	PropDate,
	PropPerson,
	PropCheckbox,
}

var propertyTypeSet = map[string]bool{
	PropTitle:    true,
	PropText:     true,
	PropNumber:   true,
	PropSelect:   true,
	PropStatus:   true,
	PropDate:     true,
	PropPerson:   true,
	PropCheckbox: true,
}

// IsValidPropertyType reports whether t is one of the 8 v1 property types.
func IsValidPropertyType(t string) bool {
	return propertyTypeSet[t]
}

// PropertyTypes returns the 8 v1 property types in canonical order.
func PropertyTypes() []string {
	out := make([]string, len(allPropertyTypes))
	copy(out, allPropertyTypes)
	return out
}

// PropertyOption represents a select or status option in Property.Config.
type PropertyOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Color string `json:"color,omitempty"`
}

// PropertyConfig represents the validated JSON configuration for a property.
type PropertyConfig struct {
	Options []PropertyOption `json:"options,omitempty"`
}

// ParsePropertyConfig parses and validates Property.Config JSON.
func ParsePropertyConfig(raw string) (PropertyConfig, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return PropertyConfig{}, nil
	}
	var cfg PropertyConfig
	if err := json.Unmarshal([]byte(trimmed), &cfg); err != nil {
		return PropertyConfig{}, fmt.Errorf("%w: %v", ErrInvalidPropertyConfig, err)
	}
	seen := make(map[string]struct{}, len(cfg.Options))
	for i, opt := range cfg.Options {
		if strings.TrimSpace(opt.ID) == "" || strings.TrimSpace(opt.Label) == "" {
			return PropertyConfig{}, fmt.Errorf("%w: option %d requires non-empty id and label", ErrInvalidPropertyConfig, i)
		}
		if _, dup := seen[opt.ID]; dup {
			return PropertyConfig{}, fmt.Errorf("%w: duplicate option id %q", ErrInvalidPropertyConfig, opt.ID)
		}
		seen[opt.ID] = struct{}{}
	}
	return cfg, nil
}

// SortProjection holds the typed SQLite sort projections for a cell value.
type SortProjection struct {
	SortText *string
	SortNum  *float64
	SortTS   *string
}

// ValidateCellValue validates rawJSON against prop's type and config at the boundary,
// returning the normalized JSON value and typed sort projections.
func ValidateCellValue(prop store.Property, rawJSON json.RawMessage) (string, SortProjection, error) {
	if !IsValidPropertyType(prop.Type) {
		return "", SortProjection{}, fmt.Errorf("%w: %q", ErrInvalidPropertyType, prop.Type)
	}
	trimmed := strings.TrimSpace(string(rawJSON))
	if trimmed == "" {
		trimmed = "null"
	}
	if !json.Valid([]byte(trimmed)) {
		return "", SortProjection{}, fmt.Errorf("%w: malformed JSON", ErrInvalidCellValue)
	}

	if trimmed == "null" {
		if prop.Type == PropTitle {
			return "", SortProjection{}, fmt.Errorf("%w: title cannot be null", ErrInvalidCellValue)
		}
		return "null", SortProjection{}, nil
	}

	switch prop.Type {
	case PropTitle:
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: title must be a string", ErrInvalidCellValue)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return "", SortProjection{}, fmt.Errorf("%w: title cannot be empty", ErrInvalidCellValue)
		}
		if err := validateCellString(s, false, maxTitleRunes); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: title %v", ErrInvalidCellValue, err)
		}
		norm, _ := json.Marshal(s)
		st := strings.ToLower(s)
		return string(norm), SortProjection{SortText: &st}, nil

	case PropText:
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: text must be a string", ErrInvalidCellValue)
		}
		if len(s) > maxTextCellBytes {
			return "", SortProjection{}, fmt.Errorf("%w: text exceeds %d bytes", ErrInvalidCellValue, maxTextCellBytes)
		}
		if err := validateCellString(s, true, maxTextCellBytes); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: text %v", ErrInvalidCellValue, err)
		}
		norm, _ := json.Marshal(s)
		if s == "" {
			return string(norm), SortProjection{}, nil
		}
		st := strings.ToLower(s)
		return string(norm), SortProjection{SortText: &st}, nil

	case PropNumber:
		var num float64
		if err := json.Unmarshal([]byte(trimmed), &num); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: number must be numeric", ErrInvalidCellValue)
		}
		if math.IsNaN(num) || math.IsInf(num, 0) {
			return "", SortProjection{}, fmt.Errorf("%w: number must be finite", ErrInvalidCellValue)
		}
		norm, _ := json.Marshal(num)
		return string(norm), SortProjection{SortNum: &num}, nil

	case PropSelect, PropStatus:
		cfg, err := ParsePropertyConfig(prop.Config)
		if err != nil {
			return "", SortProjection{}, err
		}
		optVal, err := extractOptionValue([]byte(trimmed))
		if err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: %s %v", ErrInvalidCellValue, prop.Type, err)
		}
		if optVal == "" {
			return "null", SortProjection{}, nil
		}
		if err := validateCellString(optVal, false, 80); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: %s %v", ErrInvalidCellValue, prop.Type, err)
		}
		resolved := optVal
		if len(cfg.Options) > 0 {
			matched := ""
			for _, o := range cfg.Options {
				if strings.EqualFold(o.ID, optVal) || strings.EqualFold(o.Label, optVal) {
					matched = o.ID
					break
				}
			}
			if matched == "" {
				return "", SortProjection{}, fmt.Errorf("%w: unknown %s option %q", ErrInvalidCellValue, prop.Type, optVal)
			}
			resolved = matched
		}
		norm, _ := json.Marshal(resolved)
		return string(norm), SortProjection{SortText: &resolved}, nil

	case PropDate:
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: date must be an ISO-8601 string", ErrInvalidCellValue)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return "null", SortProjection{}, nil
		}
		canonDate, sortTS, err := parseAndNormalizeDate(s)
		if err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: %v", ErrInvalidCellValue, err)
		}
		norm, _ := json.Marshal(canonDate)
		return string(norm), SortProjection{SortTS: &sortTS}, nil

	case PropPerson:
		uid, err := extractPersonID([]byte(trimmed))
		if err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: person %v", ErrInvalidCellValue, err)
		}
		if uid == "" {
			return "null", SortProjection{}, nil
		}
		if !ids.IsValid(uid) {
			return "", SortProjection{}, fmt.Errorf("%w: person must be a valid user UUID", ErrInvalidCellValue)
		}
		uid = strings.ToLower(uid)
		norm, _ := json.Marshal(uid)
		return string(norm), SortProjection{SortText: &uid}, nil

	case PropCheckbox:
		var b bool
		if err := json.Unmarshal([]byte(trimmed), &b); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: checkbox must be a boolean", ErrInvalidCellValue)
		}
		if b {
			st := "1"
			sn := 1.0
			return "true", SortProjection{SortText: &st, SortNum: &sn}, nil
		}
		st := "0"
		sn := 0.0
		return "false", SortProjection{SortText: &st, SortNum: &sn}, nil
	}

	return "", SortProjection{}, fmt.Errorf("%w: %q", ErrInvalidPropertyType, prop.Type)
}

func validateCellString(s string, allowNewline bool, maxRunes int) error {
	if !utf8.ValidString(s) {
		return errors.New("contains invalid UTF-8")
	}
	if utf8.RuneCountInString(s) > maxRunes {
		return fmt.Errorf("exceeds %d characters", maxRunes)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			if allowNewline && (r == '\n' || r == '\t') {
				continue
			}
			return fmt.Errorf("contains disallowed control character U+%04X", r)
		}
	}
	return nil
}

func extractOptionValue(raw []byte) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s), nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil && obj != nil {
		if id, ok := obj["id"].(string); ok && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id), nil
		}
		if lbl, ok := obj["label"].(string); ok && strings.TrimSpace(lbl) != "" {
			return strings.TrimSpace(lbl), nil
		}
		return "", errors.New("option object missing id or label")
	}
	return "", errors.New("must be a string or option object")
}

func extractPersonID(raw []byte) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s), nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil && obj != nil {
		if uid, ok := obj["user_id"].(string); ok {
			return strings.TrimSpace(uid), nil
		}
		if id, ok := obj["id"].(string); ok {
			return strings.TrimSpace(id), nil
		}
		return "", errors.New("object missing user_id")
	}
	return "", errors.New("must be a user UUID string")
}

func parseAndNormalizeDate(s string) (canon string, sortTS string, err error) {
	if len(s) == 10 {
		t, perr := time.Parse("2006-01-02", s)
		if perr != nil {
			return "", "", fmt.Errorf("invalid date %q (expected YYYY-MM-DD or RFC3339)", s)
		}
		d := t.Format("2006-01-02")
		return d, d, nil
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.000Z",
		time.RFC3339Nano,
		time.RFC3339,
	} {
		if t, perr := time.Parse(layout, s); perr == nil {
			utc := t.UTC().Format("2006-01-02T15:04:05.000Z")
			return utc, utc, nil
		}
	}
	return "", "", fmt.Errorf("invalid date %q (expected YYYY-MM-DD or RFC3339)", s)
}

// TypeChangeImpact describes whether changing a property type is permitted and whether data conversion is lossy.
type TypeChangeImpact struct {
	Allowed bool   `json:"allowed"`
	Lossy   bool   `json:"lossy"`
	Warning string `json:"warning,omitempty"`
}

// CheckPropertyTypeChange evaluates whether changing fromType -> toType is lossless or lossy (FR-050).
func CheckPropertyTypeChange(fromType, toType string) (TypeChangeImpact, error) {
	if !IsValidPropertyType(fromType) {
		return TypeChangeImpact{}, fmt.Errorf("%w: %q", ErrInvalidPropertyType, fromType)
	}
	if !IsValidPropertyType(toType) {
		return TypeChangeImpact{}, fmt.Errorf("%w: %q", ErrInvalidPropertyType, toType)
	}
	if fromType == toType {
		return TypeChangeImpact{Allowed: true, Lossy: false}, nil
	}
	if fromType == PropTitle || toType == PropTitle {
		return TypeChangeImpact{
			Allowed: false,
			Lossy:   true,
			Warning: "The title property type cannot be changed.",
		}, fmt.Errorf("%w: title type is immutable", ErrInvalidPropertyType)
	}

	lossless := map[string]map[string]bool{
		PropText:   {PropSelect: true, PropStatus: true},
		PropSelect: {PropText: true, PropStatus: true},
		PropStatus: {PropText: true, PropSelect: true},
		PropNumber: {PropText: true},
		PropDate:   {PropText: true},
		PropPerson: {PropText: true},
		PropCheckbox: {
			PropText: true,
		},
	}
	if lossless[fromType][toType] {
		return TypeChangeImpact{Allowed: true, Lossy: false}, nil
	}
	return TypeChangeImpact{
		Allowed: true,
		Lossy:   true,
		Warning: fmt.Sprintf("Changing property type from %s to %s may not convert existing cell values losslessly.", fromType, toType),
	}, nil
}

// FormatDisplayValue formats a stored JSON cell value for UI/SSR rendering.
func FormatDisplayValue(prop store.Property, rawValue string) string {
	trimmed := strings.TrimSpace(rawValue)
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	switch prop.Type {
	case PropTitle, PropText, PropDate, PropPerson:
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
			return s
		}
		if uid, err := extractPersonID([]byte(trimmed)); err == nil {
			return uid
		}
	case PropNumber:
		var num float64
		if err := json.Unmarshal([]byte(trimmed), &num); err == nil {
			return strconv.FormatFloat(num, 'f', -1, 64)
		}
	case PropCheckbox:
		var b bool
		if err := json.Unmarshal([]byte(trimmed), &b); err == nil {
			if b {
				return "true"
			}
			return "false"
		}
	case PropSelect, PropStatus:
		optVal, err := extractOptionValue([]byte(trimmed))
		if err == nil {
			cfg, _ := ParsePropertyConfig(prop.Config)
			for _, o := range cfg.Options {
				if strings.EqualFold(o.ID, optVal) || strings.EqualFold(o.Label, optVal) {
					return o.Label
				}
			}
			return optVal
		}
	}
	return trimmed
}
