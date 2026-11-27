package ids

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const DefaultCursorTTL = 24 * time.Hour

// New returns a lowercase UUIDv7 string.
func New() string {
	u, err := uuid.NewV7()
	if err != nil {
		u = uuid.New()
	}
	return u.String()
}

// NewRequestID returns a new UUIDv7 for request tracing.
func NewRequestID() string {
	return New()
}

// IsValid checks if the string is a valid canonical 36-character UUID.
func IsValid(id string) bool {
	if len(id) != 36 {
		return false
	}
	u, err := uuid.Parse(id)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.String(), id)
}

type cursorPayload struct {
	V   int    `json:"v"`
	K   string `json:"k"`
	ID  string `json:"id"`
	Exp int64  `json:"exp"`
}

// EncodeCursor encodes a sortKey and id into a base64url JSON cursor with a 24h expiration.
func EncodeCursor(sortKey, id string) string {
	return EncodeCursorAt(sortKey, id, time.Now())
}

// EncodeCursorAt encodes a cursor with a 24h expiration relative to an injectable clock.
func EncodeCursorAt(sortKey, id string, now time.Time) string {
	return EncodeCursorWithTime(sortKey, id, now.Add(DefaultCursorTTL))
}

// EncodeCursorWithTime encodes a cursor with an explicit expiration timestamp.
func EncodeCursorWithTime(sortKey, id string, expiresAt time.Time) string {
	p := cursorPayload{
		V:   1,
		K:   sortKey,
		ID:  id,
		Exp: expiresAt.Unix(),
	}
	b, _ := json.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(b)
}

var (
	ErrInvalidCursor = errors.New("invalid cursor format")
	ErrExpiredCursor = errors.New("cursor has expired")
)

// DecodeCursor decodes a base64url JSON cursor, validating version and expiration.
func DecodeCursor(raw string) (sortKey, id string, err error) {
	return DecodeCursorAt(raw, time.Now())
}

// DecodeCursorAt decodes a cursor with an injectable clock for testing.
func DecodeCursorAt(raw string, now time.Time) (sortKey, id string, err error) {
	if raw == "" {
		return "", "", ErrInvalidCursor
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrInvalidCursor, err)
	}

	var p cursorPayload
	if err := json.Unmarshal(b, &p); err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrInvalidCursor, err)
	}

	if p.V != 1 {
		return "", "", fmt.Errorf("%w: unsupported version %d", ErrInvalidCursor, p.V)
	}
	if p.Exp <= 0 {
		return "", "", fmt.Errorf("%w: missing expiration", ErrInvalidCursor)
	}
	if now.Unix() > p.Exp {
		return "", "", ErrExpiredCursor
	}

	return p.K, p.ID, nil
}
