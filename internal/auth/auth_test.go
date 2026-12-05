package auth

import (
	"context"
	"testing"
	"time"
)

func TestValidateSessionTouchIntervalThrottling(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	svc := NewService(st, Config{
		SecretKey: []byte("0123456789abcdef0123456789abcdef"),
		BaseURL:   "https://metis.example.com",
		Now:       func() time.Time { return now },
	})
	if svc.touchInterval != DefaultSessionTouchInterval {
		t.Fatalf("expected default touchInterval %v, got %v", DefaultSessionTouchInterval, svc.touchInterval)
	}

	u, err := st.CreateUser(ctx, "touch@example.com", "hash", "Touch User", false)
	if err != nil {
		t.Fatal(err)
	}
	rawTok, createdSess, err := svc.CreateSession(ctx, u, nil, "UA", "192.0.2.50")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Validate before 5m elapses -> 0 TouchSession writes, LastSeenAt unchanged.
	now = now.Add(4*time.Minute + 59*time.Second)
	st.ResetQueryCount()
	sess1, _, err := svc.ValidateSession(ctx, rawTok)
	if err != nil {
		t.Fatalf("ValidateSession (+4m59s): %v", err)
	}
	if !sess1.LastSeenAt.Equal(createdSess.LastSeenAt) {
		t.Fatalf("expected LastSeenAt unchanged before touchInterval, got %v want %v", sess1.LastSeenAt, createdSess.LastSeenAt)
	}
	if q := st.QueryCount(); q != 1 {
		t.Fatalf("expected 1 SQL query (read only, no TouchSession write) before 5m, got %d", q)
	}

	// 2. Validate at exactly +5m -> TouchSession runs and persists new LastSeenAt.
	now = now.Add(time.Second)
	st.ResetQueryCount()
	sess2, _, err := svc.ValidateSession(ctx, rawTok)
	if err != nil {
		t.Fatalf("ValidateSession (+5m): %v", err)
	}
	if !sess2.LastSeenAt.Equal(now) {
		t.Fatalf("expected LastSeenAt updated to %v at +5m, got %v", now, sess2.LastSeenAt)
	}
	if q := st.QueryCount(); q < 2 {
		t.Fatalf("expected TouchSession write at +5m (>=2 queries), got %d", q)
	}
}
