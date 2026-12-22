package dbview

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	PropTitle          = "title"
	PropText           = "text"
	PropNumber         = "number"
	PropSelect         = "select"
	PropStatus         = "status"
	PropDate           = "date"
	PropPerson         = "person"
	PropCheckbox       = "checkbox"
	PropMultiSelect    = "multi_select"
	PropURL            = "url"
	PropEmail          = "email"
	PropPhone          = "phone"
	PropFiles          = "files"
	PropCreatedTime    = "created_time"
	PropCreatedBy      = "created_by"
	PropLastEditedTime = "last_edited_time"
	PropLastEditedBy   = "last_edited_by"
	PropRelation       = "relation"
	PropRollup         = "rollup"
	PropFormula        = "formula"

	ViewTable    = "table"
	ViewBoard    = "board"
	ViewList     = "list"
	ViewCalendar = "calendar"
	ViewGallery  = "gallery"
	ViewTimeline = "timeline"

	FilterAll    = "all"
	FilterActive = "active"
	FilterDone   = "done"

	SortAsc  = "asc"
	SortDesc = "desc"

	maxTextCellBytes = 10 * 1024
	maxTitleRunes    = 500
	maxURLBytes      = 2048
	maxEmailBytes    = 320
	maxPhoneBytes    = 64
	maxFilesPerCell  = 20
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
	PropMultiSelect,
	PropURL,
	PropEmail,
	PropPhone,
	PropFiles,
	PropCreatedTime,
	PropCreatedBy,
	PropLastEditedTime,
	PropLastEditedBy,
	PropRelation,
	PropRollup,
	PropFormula,
}

var propertyTypeSet = map[string]bool{
	PropTitle:          true,
	PropText:           true,
	PropNumber:         true,
	PropSelect:         true,
	PropStatus:         true,
	PropDate:           true,
	PropPerson:         true,
	PropCheckbox:       true,
	PropMultiSelect:    true,
	PropURL:            true,
	PropEmail:          true,
	PropPhone:          true,
	PropFiles:          true,
	PropCreatedTime:    true,
	PropCreatedBy:      true,
	PropLastEditedTime: true,
	PropLastEditedBy:   true,
	PropRelation:       true,
	PropRollup:         true,
	PropFormula:        true,
}

var readOnlyPropertyTypes = map[string]bool{
	PropCreatedTime:    true,
	PropCreatedBy:      true,
	PropLastEditedTime: true,
	PropLastEditedBy:   true,
	PropRollup:         true,
	PropFormula:        true,
}

var allViewKinds = []string{
	ViewTable,
	ViewBoard,
	ViewList,
	ViewCalendar,
	ViewGallery,
	ViewTimeline,
}

var viewKindSet = map[string]bool{
	ViewTable:    true,
	ViewBoard:    true,
	ViewList:     true,
	ViewCalendar: true,
	ViewGallery:  true,
	ViewTimeline: true,
}

var validRollupAggregations = map[string]bool{
	"count":           true,
	"count_values":    true,
	"count_empty":     true,
	"sum":             true,
	"avg":             true,
	"min":             true,
	"max":             true,
	"percent_checked": true,
	"percent_empty":   true,
	"show_original":   true,
}

var validViewAggregations = map[string]bool{
	"none":            true,
	"count":           true, // backward-compatible alias for count_all
	"count_all":       true,
	"count_values":    true,
	"count_empty":     true,
	"sum":             true,
	"avg":             true,
	"min":             true,
	"max":             true,
	"median":          true,
	"percent_checked": true,
}

// IsValidPropertyType reports whether t is one of the 20 Metis property types.
func IsValidPropertyType(t string) bool {
	return propertyTypeSet[t]
}

// IsReadOnlyPropertyType reports whether t is a system-computed or derived read-only property type.
func IsReadOnlyPropertyType(t string) bool {
	return readOnlyPropertyTypes[t]
}

// PropertyTypes returns all 20 property types in canonical order.
func PropertyTypes() []string {
	out := make([]string, len(allPropertyTypes))
	copy(out, allPropertyTypes)
	return out
}

// IsValidViewKind reports whether k is one of the 6 supported collection view kinds.
func IsValidViewKind(k string) bool {
	return viewKindSet[k]
}

// ViewKinds returns all 6 supported view kinds in canonical order.
func ViewKinds() []string {
	out := make([]string, len(allViewKinds))
	copy(out, allViewKinds)
	return out
}

// PropertyOption represents a select, status, or multi_select option in Property.Config.
type PropertyOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Color string `json:"color,omitempty"`
}

// PropertyConfig represents the validated JSON configuration for a property.
type PropertyConfig struct {
	Options            []PropertyOption `json:"options,omitempty"`
	NumberFormat       string           `json:"number_format,omitempty"` // "plain", "currency", "percent", "bar"
	Currency           string           `json:"currency,omitempty"`
	BarMax             float64          `json:"bar_max,omitempty"`
	TargetCollectionID string           `json:"target_collection_id,omitempty"`
	TwoWay             bool             `json:"two_way,omitempty"`
	SyncedPropertyID   string           `json:"synced_property_id,omitempty"`
	RelationLimit      int              `json:"relation_limit,omitempty"`
	RelationPropertyID string           `json:"relation_property_id,omitempty"`
	TargetPropertyID   string           `json:"target_property_id,omitempty"`
	Aggregation        string           `json:"aggregation,omitempty"`
	Expression         string           `json:"expression,omitempty"`
	ResultType         string           `json:"result_type,omitempty"`
}

// FileCellRef describes one file attachment stored in a files property cell.
type FileCellRef struct {
	FileID    string `json:"file_id"`
	Name      string `json:"name"`
	Mime      string `json:"mime,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// DateRangeValue represents an optional start/end date range stored in a date property cell.
type DateRangeValue struct {
	Start string `json:"start"`
	End   string `json:"end,omitempty"`
}

// RelationLink represents one ACL-filtered linked row target for a relation property cell.
type RelationLink struct {
	PageID  string `json:"page_id"`
	Title   string `json:"title"`
	RowCode string `json:"row_code,omitempty"`
	Href    string `json:"href,omitempty"`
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
	if cfg.NumberFormat != "" {
		switch strings.ToLower(strings.TrimSpace(cfg.NumberFormat)) {
		case "plain", "currency", "percent", "bar":
			cfg.NumberFormat = strings.ToLower(strings.TrimSpace(cfg.NumberFormat))
		default:
			return PropertyConfig{}, fmt.Errorf("%w: invalid number_format %q", ErrInvalidPropertyConfig, cfg.NumberFormat)
		}
	}
	if cfg.BarMax < 0 || math.IsNaN(cfg.BarMax) || math.IsInf(cfg.BarMax, 0) {
		return PropertyConfig{}, fmt.Errorf("%w: bar_max must be non-negative", ErrInvalidPropertyConfig)
	}
	if cfg.RelationLimit < 0 {
		return PropertyConfig{}, fmt.Errorf("%w: relation_limit must be non-negative", ErrInvalidPropertyConfig)
	}
	if cfg.Aggregation != "" {
		agg := strings.ToLower(strings.TrimSpace(cfg.Aggregation))
		if !validRollupAggregations[agg] {
			return PropertyConfig{}, fmt.Errorf("%w: invalid rollup aggregation %q", ErrInvalidPropertyConfig, cfg.Aggregation)
		}
		cfg.Aggregation = agg
	}
	return cfg, nil
}

// ValidatePropertyConfig validates type-specific configuration rules for propType.
func ValidatePropertyConfig(propType string, cfg PropertyConfig) error {
	switch propType {
	case PropRelation:
		if strings.TrimSpace(cfg.TargetCollectionID) == "" {
			return fmt.Errorf("%w: relation requires target_collection_id", ErrInvalidPropertyConfig)
		}
		if !ids.IsValid(cfg.TargetCollectionID) {
			return fmt.Errorf("%w: relation target_collection_id must be a valid UUID", ErrInvalidPropertyConfig)
		}
		if cfg.SyncedPropertyID != "" && !ids.IsValid(cfg.SyncedPropertyID) {
			return fmt.Errorf("%w: relation synced_property_id must be a valid UUID", ErrInvalidPropertyConfig)
		}
	case PropRollup:
		if cfg.RelationPropertyID != "" && !ids.IsValid(cfg.RelationPropertyID) {
			return fmt.Errorf("%w: rollup relation_property_id must be a valid UUID", ErrInvalidPropertyConfig)
		}
		if cfg.TargetPropertyID != "" && !ids.IsValid(cfg.TargetPropertyID) {
			return fmt.Errorf("%w: rollup target_property_id must be a valid UUID", ErrInvalidPropertyConfig)
		}
		if cfg.Aggregation != "" && !validRollupAggregations[strings.ToLower(strings.TrimSpace(cfg.Aggregation))] {
			return fmt.Errorf("%w: invalid rollup aggregation %q", ErrInvalidPropertyConfig, cfg.Aggregation)
		}
	case PropFormula:
		if strings.TrimSpace(cfg.Expression) == "" {
			return fmt.Errorf("%w: formula requires expression", ErrInvalidPropertyConfig)
		}
		if _, err := ParseFormula(cfg.Expression); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidPropertyConfig, err)
		}
	}
	return nil
}

// SortProjection holds the typed SQLite/PostgreSQL sort projections for a cell value.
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
	if IsReadOnlyPropertyType(prop.Type) {
		return "", SortProjection{}, fmt.Errorf("%w: %s property is read-only", ErrInvalidCellValue, prop.Type)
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

	case PropMultiSelect:
		cfg, err := ParsePropertyConfig(prop.Config)
		if err != nil {
			return "", SortProjection{}, err
		}
		var rawItems []json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &rawItems); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: multi_select must be an array", ErrInvalidCellValue)
		}
		seen := make(map[string]bool, len(rawItems))
		resolvedIDs := make([]string, 0, len(rawItems))
		resolvedLabels := make([]string, 0, len(rawItems))
		for _, item := range rawItems {
			optVal, err := extractOptionValue(item)
			if err != nil {
				return "", SortProjection{}, fmt.Errorf("%w: multi_select %v", ErrInvalidCellValue, err)
			}
			if optVal == "" {
				continue
			}
			if err := validateCellString(optVal, false, 80); err != nil {
				return "", SortProjection{}, fmt.Errorf("%w: multi_select %v", ErrInvalidCellValue, err)
			}
			resolvedID := optVal
			resolvedLabel := optVal
			if len(cfg.Options) > 0 {
				matched := false
				for _, o := range cfg.Options {
					if strings.EqualFold(o.ID, optVal) || strings.EqualFold(o.Label, optVal) {
						resolvedID = o.ID
						resolvedLabel = o.Label
						matched = true
						break
					}
				}
				if !matched {
					return "", SortProjection{}, fmt.Errorf("%w: unknown multi_select option %q", ErrInvalidCellValue, optVal)
				}
			}
			key := strings.ToLower(resolvedID)
			if seen[key] {
				continue
			}
			seen[key] = true
			resolvedIDs = append(resolvedIDs, resolvedID)
			resolvedLabels = append(resolvedLabels, resolvedLabel)
		}
		norm, _ := json.Marshal(resolvedIDs)
		if len(resolvedLabels) == 0 {
			return string(norm), SortProjection{}, nil
		}
		st := strings.Join(resolvedLabels, ", ")
		return string(norm), SortProjection{SortText: &st}, nil

	case PropDate:
		if strings.HasPrefix(trimmed, "{") {
			var dr DateRangeValue
			if err := json.Unmarshal([]byte(trimmed), &dr); err != nil {
				return "", SortProjection{}, fmt.Errorf("%w: date range must be {\"start\":\"...\",\"end\":\"...\"}", ErrInvalidCellValue)
			}
			dr.Start = strings.TrimSpace(dr.Start)
			dr.End = strings.TrimSpace(dr.End)
			if dr.Start == "" && dr.End == "" {
				return "null", SortProjection{}, nil
			}
			if dr.Start == "" {
				return "", SortProjection{}, fmt.Errorf("%w: date range requires start", ErrInvalidCellValue)
			}
			canonStart, startTS, startTime, err := parseAndNormalizeDateWithTime(dr.Start)
			if err != nil {
				return "", SortProjection{}, fmt.Errorf("%w: %v", ErrInvalidCellValue, err)
			}
			out := DateRangeValue{Start: canonStart}
			sortText := canonStart
			if dr.End != "" {
				canonEnd, _, endTime, err := parseAndNormalizeDateWithTime(dr.End)
				if err != nil {
					return "", SortProjection{}, fmt.Errorf("%w: %v", ErrInvalidCellValue, err)
				}
				if endTime.Before(startTime) {
					return "", SortProjection{}, fmt.Errorf("%w: date range end must be on or after start", ErrInvalidCellValue)
				}
				out.End = canonEnd
				sortText = canonStart + ".." + canonEnd
			}
			norm, _ := json.Marshal(out)
			return string(norm), SortProjection{SortText: &sortText, SortTS: &startTS}, nil
		}
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: date must be an ISO-8601 string or date range object", ErrInvalidCellValue)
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
		return string(norm), SortProjection{SortText: &canonDate, SortTS: &sortTS}, nil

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

	case PropURL:
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: url must be a string", ErrInvalidCellValue)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return "null", SortProjection{}, nil
		}
		if len(s) > maxURLBytes {
			return "", SortProjection{}, fmt.Errorf("%w: url exceeds %d characters", ErrInvalidCellValue, maxURLBytes)
		}
		if err := validateCellString(s, false, maxURLBytes); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: url %v", ErrInvalidCellValue, err)
		}
		if strings.ContainsAny(s, " \t\r\n") {
			return "", SortProjection{}, fmt.Errorf("%w: url cannot contain whitespace", ErrInvalidCellValue)
		}
		u, err := url.Parse(s)
		if err != nil || u == nil {
			return "", SortProjection{}, fmt.Errorf("%w: invalid url", ErrInvalidCellValue)
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return "", SortProjection{}, fmt.Errorf("%w: url scheme must be http or https", ErrInvalidCellValue)
		}
		if strings.TrimSpace(u.Host) == "" {
			return "", SortProjection{}, fmt.Errorf("%w: url requires host", ErrInvalidCellValue)
		}
		if u.User != nil {
			return "", SortProjection{}, fmt.Errorf("%w: url cannot include embedded credentials", ErrInvalidCellValue)
		}
		norm, _ := json.Marshal(s)
		st := strings.ToLower(s)
		return string(norm), SortProjection{SortText: &st}, nil

	case PropEmail:
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: email must be a string", ErrInvalidCellValue)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return "null", SortProjection{}, nil
		}
		if len(s) > maxEmailBytes {
			return "", SortProjection{}, fmt.Errorf("%w: email exceeds %d characters", ErrInvalidCellValue, maxEmailBytes)
		}
		if err := validateCellString(s, false, maxEmailBytes); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: email %v", ErrInvalidCellValue, err)
		}
		if strings.ContainsAny(s, " \t\r\n<>") {
			return "", SortProjection{}, fmt.Errorf("%w: invalid bare email address", ErrInvalidCellValue)
		}
		addr, err := mail.ParseAddress(s)
		if err != nil || addr == nil || addr.Name != "" || !strings.EqualFold(addr.Address, s) {
			return "", SortProjection{}, fmt.Errorf("%w: invalid email address", ErrInvalidCellValue)
		}
		at := strings.IndexByte(addr.Address, '@')
		if at <= 0 || !strings.ContainsRune(addr.Address[at+1:], '.') {
			return "", SortProjection{}, fmt.Errorf("%w: email domain must include a dot", ErrInvalidCellValue)
		}
		norm, _ := json.Marshal(addr.Address)
		st := strings.ToLower(addr.Address)
		return string(norm), SortProjection{SortText: &st}, nil

	case PropPhone:
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: phone must be a string", ErrInvalidCellValue)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return "null", SortProjection{}, nil
		}
		if len(s) > maxPhoneBytes {
			return "", SortProjection{}, fmt.Errorf("%w: phone exceeds %d characters", ErrInvalidCellValue, maxPhoneBytes)
		}
		if err := validatePhoneString(s); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: %v", ErrInvalidCellValue, err)
		}
		norm, _ := json.Marshal(s)
		st := strings.ToLower(s)
		return string(norm), SortProjection{SortText: &st}, nil

	case PropFiles:
		var refs []FileCellRef
		if err := json.Unmarshal([]byte(trimmed), &refs); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: files must be an array of file objects", ErrInvalidCellValue)
		}
		if len(refs) > maxFilesPerCell {
			return "", SortProjection{}, fmt.Errorf("%w: files exceeds max %d items", ErrInvalidCellValue, maxFilesPerCell)
		}
		out := make([]FileCellRef, 0, len(refs))
		names := make([]string, 0, len(refs))
		seen := make(map[string]bool, len(refs))
		for i, ref := range refs {
			fid := strings.ToLower(strings.TrimSpace(ref.FileID))
			if !ids.IsValid(fid) {
				return "", SortProjection{}, fmt.Errorf("%w: file[%d] file_id must be a valid UUID", ErrInvalidCellValue, i)
			}
			if seen[fid] {
				return "", SortProjection{}, fmt.Errorf("%w: duplicate file_id %q", ErrInvalidCellValue, fid)
			}
			seen[fid] = true
			name := strings.TrimSpace(ref.Name)
			if name == "" {
				return "", SortProjection{}, fmt.Errorf("%w: file[%d] name is required", ErrInvalidCellValue, i)
			}
			if err := validateCellString(name, false, 255); err != nil {
				return "", SortProjection{}, fmt.Errorf("%w: file[%d] name %v", ErrInvalidCellValue, i, err)
			}
			mime := strings.TrimSpace(ref.Mime)
			if mime != "" {
				if err := validateCellString(mime, false, 128); err != nil {
					return "", SortProjection{}, fmt.Errorf("%w: file[%d] mime %v", ErrInvalidCellValue, i, err)
				}
			}
			if ref.SizeBytes < 0 {
				return "", SortProjection{}, fmt.Errorf("%w: file[%d] size_bytes must be non-negative", ErrInvalidCellValue, i)
			}
			out = append(out, FileCellRef{
				FileID:    fid,
				Name:      name,
				Mime:      mime,
				SizeBytes: ref.SizeBytes,
			})
			names = append(names, name)
		}
		norm, _ := json.Marshal(out)
		if len(names) == 0 {
			return string(norm), SortProjection{}, nil
		}
		st := strings.Join(names, ", ")
		return string(norm), SortProjection{SortText: &st}, nil

	case PropRelation:
		cfg, err := ParsePropertyConfig(prop.Config)
		if err != nil {
			return "", SortProjection{}, err
		}
		var targetIDs []string
		if err := json.Unmarshal([]byte(trimmed), &targetIDs); err != nil {
			return "", SortProjection{}, fmt.Errorf("%w: relation must be an array of row page UUIDs", ErrInvalidCellValue)
		}
		if cfg.RelationLimit > 0 && len(targetIDs) > cfg.RelationLimit {
			return "", SortProjection{}, fmt.Errorf("%w: relation exceeds limit %d", ErrInvalidCellValue, cfg.RelationLimit)
		}
		seen := make(map[string]bool, len(targetIDs))
		normIDs := make([]string, 0, len(targetIDs))
		for i, rawID := range targetIDs {
			tid := strings.ToLower(strings.TrimSpace(rawID))
			if !ids.IsValid(tid) {
				return "", SortProjection{}, fmt.Errorf("%w: relation[%d] must be a valid UUID", ErrInvalidCellValue, i)
			}
			if seen[tid] {
				return "", SortProjection{}, fmt.Errorf("%w: duplicate relation target %q", ErrInvalidCellValue, tid)
			}
			seen[tid] = true
			normIDs = append(normIDs, tid)
		}
		norm, _ := json.Marshal(normIDs)
		return string(norm), SortProjection{}, nil
	}

	return "", SortProjection{}, fmt.Errorf("%w: %q", ErrInvalidPropertyType, prop.Type)
}

func validatePhoneString(s string) error {
	if !utf8.ValidString(s) {
		return errors.New("contains invalid UTF-8")
	}
	hasDigit := false
	for _, r := range s {
		if r >= '0' && r <= '9' {
			hasDigit = true
			continue
		}
		switch r {
		case '+', '-', ' ', '(', ')', '.', 'x', 'X':
		default:
			return fmt.Errorf("phone contains disallowed character %q", r)
		}
	}
	if !hasDigit {
		return errors.New("phone must contain at least one digit")
	}
	return nil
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
	canon, sortTS, _, err = parseAndNormalizeDateWithTime(s)
	return canon, sortTS, err
}

func parseAndNormalizeDateWithTime(s string) (canon string, sortTS string, parsedTime time.Time, err error) {
	if len(s) == 10 {
		t, perr := time.Parse("2006-01-02", s)
		if perr != nil {
			return "", "", time.Time{}, fmt.Errorf("invalid date %q (expected YYYY-MM-DD or RFC3339)", s)
		}
		d := t.Format("2006-01-02")
		return d, d, t.UTC(), nil
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.000Z",
		time.RFC3339Nano,
		time.RFC3339,
	} {
		if t, perr := time.Parse(layout, s); perr == nil {
			utc := t.UTC().Format("2006-01-02T15:04:05.000Z")
			return utc, utc, t.UTC(), nil
		}
	}
	return "", "", time.Time{}, fmt.Errorf("invalid date %q (expected YYYY-MM-DD or RFC3339)", s)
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
		PropText:        {PropSelect: true, PropStatus: true, PropMultiSelect: true},
		PropSelect:      {PropText: true, PropStatus: true, PropMultiSelect: true},
		PropStatus:      {PropText: true, PropSelect: true, PropMultiSelect: true},
		PropMultiSelect: {PropText: true},
		PropNumber:      {PropText: true},
		PropDate:        {PropText: true},
		PropPerson:      {PropText: true},
		PropCheckbox:    {PropText: true},
		PropURL:         {PropText: true},
		PropEmail:       {PropText: true},
		PropPhone:       {PropText: true},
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
	case PropTitle, PropText, PropPerson, PropURL, PropEmail, PropPhone, PropCreatedBy, PropLastEditedBy:
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
			return s
		}
		if uid, err := extractPersonID([]byte(trimmed)); err == nil {
			return uid
		}
	case PropCreatedTime, PropLastEditedTime:
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
			if t, ok := parseCellTime(s); ok {
				return t.UTC().Format("2006-01-02 15:04")
			}
			return s
		}
	case PropDate:
		if strings.HasPrefix(trimmed, "{") {
			var dr DateRangeValue
			if err := json.Unmarshal([]byte(trimmed), &dr); err == nil {
				if dr.Start != "" && dr.End != "" {
					return dr.Start + " → " + dr.End
				}
				return dr.Start
			}
		}
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
			return s
		}
	case PropNumber:
		var num float64
		if err := json.Unmarshal([]byte(trimmed), &num); err == nil {
			cfg, _ := ParsePropertyConfig(prop.Config)
			if cfg.NumberFormat != "" && cfg.NumberFormat != "plain" {
				return NumberValue(num).Format(cfg.NumberFormat, cfg.Currency)
			}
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
	case PropMultiSelect:
		var rawItems []json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &rawItems); err == nil {
			cfg, _ := ParsePropertyConfig(prop.Config)
			labels := make([]string, 0, len(rawItems))
			for _, item := range rawItems {
				optVal, oerr := extractOptionValue(item)
				if oerr != nil || optVal == "" {
					continue
				}
				lbl := optVal
				for _, o := range cfg.Options {
					if strings.EqualFold(o.ID, optVal) || strings.EqualFold(o.Label, optVal) {
						lbl = o.Label
						break
					}
				}
				labels = append(labels, lbl)
			}
			return strings.Join(labels, ", ")
		}
	case PropFiles:
		var refs []FileCellRef
		if err := json.Unmarshal([]byte(trimmed), &refs); err == nil {
			names := make([]string, 0, len(refs))
			for _, r := range refs {
				if strings.TrimSpace(r.Name) != "" {
					names = append(names, strings.TrimSpace(r.Name))
				}
			}
			return strings.Join(names, ", ")
		}
	case PropRelation:
		var links []RelationLink
		if err := json.Unmarshal([]byte(trimmed), &links); err == nil && len(links) > 0 && links[0].Title != "" {
			titles := make([]string, 0, len(links))
			for _, l := range links {
				if l.Title != "" {
					titles = append(titles, l.Title)
				}
			}
			return strings.Join(titles, ", ")
		}
		var rawIDs []string
		if err := json.Unmarshal([]byte(trimmed), &rawIDs); err == nil {
			return strings.Join(rawIDs, ", ")
		}
	case PropRollup, PropFormula:
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
			return s
		}
		var num float64
		if err := json.Unmarshal([]byte(trimmed), &num); err == nil {
			cfg, _ := ParsePropertyConfig(prop.Config)
			return NumberValue(num).Format(cfg.NumberFormat, cfg.Currency)
		}
		var b bool
		if err := json.Unmarshal([]byte(trimmed), &b); err == nil {
			if b {
				return "true"
			}
			return "false"
		}
	}
	return trimmed
}

func parseCellTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if len(s) == 10 {
		if t, err := time.Parse("2006-01-02", s); err == nil {
			return t.UTC(), true
		}
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.000Z",
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
