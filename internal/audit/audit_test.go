package audit

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir, filepath.Join(dir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestTruncateIP(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"192.0.2.55", "192.0.2.0/24"},
		{"192.0.2.55:8443", "192.0.2.0/24"},
		{"::ffff:192.0.2.55", "192.0.2.0/24"},
		{"2001:db8:abcd:1234:5678::9", "2001:db8:abcd::/48"},
		{"[2001:db8:abcd:1234::1]:443", "2001:db8:abcd::/48"},
		{"fe80::1%en0", "fe80::/48"},
		{"", ""},
		{"not-an-ip", ""},
	}
	for _, tc := range cases {
		if got := TruncateIP(tc.in); got != tc.want {
			t.Errorf("TruncateIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactMetadata(t *testing.T) {
	raw := RedactMetadata(map[string]any{
		"password":        "super-secret-123",
		"csrf_token":      "csrf-abc",
		"authorization":   "Bearer tok123",
		"nested":          map[string]any{"smtp_password": "smtp", "note_title": "Design Doc"},
		"share_url":       "https://metis.example.com/s/mts_shr_secret123",
		"safe_page_count": 42,
	}, "")

	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("unmarshal redacted metadata: %v", err)
	}

	if decoded["password"] != "[REDACTED]" || decoded["csrf_token"] != "[REDACTED]" || decoded["authorization"] != "[REDACTED]" {
		t.Fatalf("expected top-level secrets redacted, got %s", raw)
	}
	nested := decoded["nested"].(map[string]any)
	if nested["smtp_password"] != "[REDACTED]" || nested["note_title"] != "Design Doc" {
		t.Fatalf("unexpected nested redaction: %v", nested)
	}
	if decoded["share_url"] != "[REDACTED]" {
		t.Fatalf("expected inline share token redacted, got %v", decoded["share_url"])
	}
	if decoded["safe_page_count"] != float64(42) {
		t.Fatalf("expected safe field preserved, got %v", decoded["safe_page_count"])
	}

	// Raw JSON path also redacts
	raw2 := RedactMetadata(nil, `{"token":"abc","cookie":"sid=123","action_reason":"role_change"}`)
	if strings.Contains(raw2, "abc") || strings.Contains(raw2, "sid=123") || !strings.Contains(raw2, "role_change") {
		t.Fatalf("unexpected raw JSON redaction: %s", raw2)
	}
}

func TestAuditRecordVerifyAndTamperDetection(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	svc := NewService(st)

	u, err := st.CreateUser(ctx, "auditor@example.com", "hash", "Auditor", true)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "audit-ws", "Audit Workspace", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	ev1, err := svc.Record(ctx, nil, EventInput{
		WorkspaceID: ws.ID,
		ActorID:     u.ID,
		ActorKind:   "user",
		Action:      "auth.login",
		TargetType:  "session",
		TargetID:    "sess-1",
		Outcome:     "allow",
		RequestID:   "req-1",
		IP:          "203.0.113.77:5555",
		UserAgent:   "MetisTest/1.0",
		Metadata:    map[string]any{"password": "never-log-this", "method": "password"},
	})
	if err != nil {
		t.Fatalf("Record ev1: %v", err)
	}
	if ev1.IP != "203.0.113.0/24" {
		t.Fatalf("expected IPv4 /24 truncation, got %q", ev1.IP)
	}
	if strings.Contains(ev1.Metadata, "never-log-this") {
		t.Fatalf("secret leaked into audit metadata: %s", ev1.Metadata)
	}

	ev2, err := svc.Record(ctx, nil, EventInput{
		WorkspaceID: ws.ID,
		ActorID:     u.ID,
		ActorKind:   "user",
		Action:      "page.share",
		TargetType:  "page",
		TargetID:    "page-1",
		Outcome:     "deny",
		RequestID:   "req-2",
		IP:          "2001:db8:cafe:1234::42",
	})
	if err != nil {
		t.Fatalf("Record ev2: %v", err)
	}
	if ev2.IP != "2001:db8:cafe::/48" {
		t.Fatalf("expected IPv6 /48 truncation, got %q", ev2.IP)
	}
	if ev2.PrevHash != ev1.Hash {
		t.Fatalf("chain link broken: ev2.PrevHash=%q want %q", ev2.PrevHash, ev1.Hash)
	}

	ok, err := svc.VerifyChain(ctx)
	if err != nil || !ok {
		t.Fatalf("expected valid audit chain, got ok=%v err=%v", ok, err)
	}

	// Verify append-only SQLite triggers reject UPDATE and DELETE
	if _, err := st.Writer().ExecContext(ctx, "UPDATE audit_event SET outcome = 'allow' WHERE id = ?;", ev2.ID); err == nil {
		t.Fatalf("expected UPDATE on audit_event to fail due to append-only trigger")
	}
	if _, err := st.Writer().ExecContext(ctx, "DELETE FROM audit_event WHERE id = ?;", ev2.ID); err == nil {
		t.Fatalf("expected DELETE on audit_event to fail due to append-only trigger")
	}

	// Simulate offline DB file tampering (bypassing triggers) and confirm VerifyChain detects it
	if _, err := st.Writer().ExecContext(ctx, "DROP TRIGGER audit_event_no_update;"); err != nil {
		t.Fatalf("drop trigger for tamper simulation: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, "UPDATE audit_event SET action = 'tampered.action' WHERE id = ?;", ev1.ID); err != nil {
		t.Fatalf("tamper update: %v", err)
	}

	ok, err = svc.VerifyChain(ctx)
	if err != nil {
		t.Fatalf("VerifyChain after tamper returned error: %v", err)
	}
	if ok {
		t.Fatalf("expected VerifyChain to return false after tampering")
	}
}
