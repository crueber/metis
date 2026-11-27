package ids

import (
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNewAndIsValid(t *testing.T) {
	id := New()
	if !IsValid(id) {
		t.Errorf("expected %q to be a valid UUID", id)
	}

	u, err := uuid.Parse(id)
	if err != nil {
		t.Fatalf("uuid.Parse failed: %v", err)
	}
	if u.Version() != 7 {
		t.Errorf("expected UUIDv7, got version %d", u.Version())
	}

	reqID := NewRequestID()
	if !IsValid(reqID) {
		t.Errorf("expected request ID %q to be valid UUID", reqID)
	}

	invalid := []string{
		"",
		"not-a-uuid",
		"{" + id + "}",
		"urn:uuid:" + id,
		"550e8400e29b41d4a716446655440000",
	}
	for _, s := range invalid {
		if IsValid(s) {
			t.Errorf("expected IsValid(%q) to return false", s)
		}
	}
}

func TestCursorEncodingAndDecoding(t *testing.T) {
	sortKey := "2026-11-27T10:00:00Z"
	id := New()
	now := time.Unix(1700000000, 0).UTC()

	cursor := EncodeCursorAt(sortKey, id, now)

	// Valid before 24h
	k, decodedID, err := DecodeCursorAt(cursor, now.Add(23*time.Hour))
	if err != nil {
		t.Fatalf("unexpected error decoding valid cursor: %v", err)
	}
	if k != sortKey || decodedID != id {
		t.Errorf("got (%q, %q), want (%q, %q)", k, decodedID, sortKey, id)
	}

	// Expired after 24h
	_, _, err = DecodeCursorAt(cursor, now.Add(24*time.Hour+time.Second))
	if !errors.Is(err, ErrExpiredCursor) {
		t.Errorf("expected ErrExpiredCursor, got %v", err)
	}

	// Explicit expiry helper
	shortCursor := EncodeCursorWithTime(sortKey, id, now.Add(time.Hour))
	if _, _, err := DecodeCursorAt(shortCursor, now.Add(2*time.Hour)); !errors.Is(err, ErrExpiredCursor) {
		t.Errorf("expected ErrExpiredCursor for short cursor, got %v", err)
	}

	// Invalid cursors
	bad := []string{
		"",
		"invalid-base64-!@#",
		base64.RawURLEncoding.EncodeToString([]byte(`{"v":2,"k":"a","id":"b","exp":9999999999}`)),
		base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"k":"a","id":"b","exp":0}`)),
		base64.RawURLEncoding.EncodeToString([]byte(`not-json`)),
	}
	for _, b := range bad {
		if _, _, err := DecodeCursorAt(b, now); !errors.Is(err, ErrInvalidCursor) {
			t.Errorf("expected ErrInvalidCursor for %q, got %v", b, err)
		}
	}
}
