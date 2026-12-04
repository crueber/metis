package store

import (
	"encoding/json"
	"errors"
	"strings"

	"git.packden.us/crueber/metis/internal/ids"
)

// ErrInvalidCover is returned when a page cover payload fails validation.
var ErrInvalidCover = errors.New("invalid page cover configuration")

// PageCover describes a page's Editorial Title Masthead backdrop.
// Only allowlisted color/pattern presets or local workspace-scoped image file IDs are permitted.
type PageCover struct {
	Kind   string `json:"kind"`              // "color" | "pattern" | "image"
	Value  string `json:"value,omitempty"`   // preset slug for color or pattern
	FileID string `json:"file_id,omitempty"` // local file ID for image
	FocalY int    `json:"focal_y,omitempty"` // vertical focal point percentage 0..100
}

var validCoverColors = map[string]bool{
	"prussian":   true,
	"terracotta": true,
	"sage":       true,
	"ochre":      true,
	"paperwash":  true,
	"slate":      true,
}

var validCoverPatterns = map[string]bool{
	"blueprint": true,
	"linen":     true,
	"topo":      true,
	"dots":      true,
	"waves":     true,
	"stripes":   true,
}

var lightCoverPresets = map[string]bool{
	"paperwash": true,
	"linen":     true,
	"topo":      true,
	"dots":      true,
	"waves":     true,
	"stripes":   true,
}

// IsLight reports whether a cover renders light paper tones requiring dark ink.
func (c PageCover) IsLight() bool {
	if c.Kind == "image" {
		return false
	}
	return lightCoverPresets[c.Value]
}

// ParsePageCover decodes and validates a raw persisted JSON cover string.
func ParsePageCover(raw string) (PageCover, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return PageCover{}, false
	}
	var c PageCover
	if err := json.Unmarshal([]byte(trimmed), &c); err != nil {
		return PageCover{}, false
	}
	_, norm, err := NormalizePageCover(c)
	if err != nil {
		return PageCover{}, false
	}
	return norm, true
}

// NormalizePageCover validates and canonicalizes a PageCover into deterministic JSON.
func NormalizePageCover(c PageCover) (string, PageCover, error) {
	c.Kind = strings.ToLower(strings.TrimSpace(c.Kind))
	c.Value = strings.ToLower(strings.TrimSpace(c.Value))
	c.FileID = strings.TrimSpace(c.FileID)

	var out PageCover
	switch c.Kind {
	case "color":
		if !validCoverColors[c.Value] {
			return "", PageCover{}, ErrInvalidCover
		}
		out = PageCover{Kind: "color", Value: c.Value}
	case "pattern":
		if !validCoverPatterns[c.Value] {
			return "", PageCover{}, ErrInvalidCover
		}
		out = PageCover{Kind: "pattern", Value: c.Value}
	case "image":
		if !ids.IsValid(c.FileID) {
			return "", PageCover{}, ErrInvalidCover
		}
		fy := c.FocalY
		if fy == 0 && c.Value == "" {
			// Default focal point when caller omits focal_y (note explicit 0 stays 0 if provided,
			// while callers normally default to 50).
			fy = 0
		}
		if fy < 0 {
			fy = 0
		} else if fy > 100 {
			fy = 100
		}
		out = PageCover{Kind: "image", FileID: c.FileID, FocalY: fy}
	default:
		return "", PageCover{}, ErrInvalidCover
	}

	b, err := json.Marshal(out)
	if err != nil {
		return "", PageCover{}, err
	}
	return string(b), out, nil
}
