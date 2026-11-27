package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/netip"
	"strings"

	"git.packden.us/crueber/metis/internal/store"
)

// EventInput represents a high-level audit event before IP truncation and secret redaction.
type EventInput struct {
	WorkspaceID string
	ActorID     string
	ActorKind   string // 'user', 'system', 'share_link', 'anonymous'
	Action      string
	TargetType  string
	TargetID    string
	Outcome     string // 'allow', 'deny', 'error'
	RequestID   string
	Metadata    map[string]any
	RawMetadata string
	IP          string
	UserAgent   string
}

// Service wraps store.AppendAuditEvent and VerifyAuditChain with IP prefix truncation
// (/24 for IPv4, /48 for IPv6) and secret redaction in metadata.
type Service struct {
	store *store.Store
}

// NewService constructs an audit Service backed by st.
func NewService(st *store.Store) *Service {
	return &Service{store: st}
}

// TruncateIP truncates IPv4 addresses to /24 and IPv6 addresses to /48.
// Invalid or empty inputs return "".
func TruncateIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	if zoneIdx := strings.IndexByte(s, '%'); zoneIdx != -1 {
		s = s[:zoneIdx]
	}

	addr, err := netip.ParseAddr(s)
	if err != nil {
		return ""
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return netip.PrefixFrom(addr, 24).Masked().String()
	}
	return netip.PrefixFrom(addr, 48).Masked().String()
}

// RedactMetadata returns sanitized JSON metadata with secrets redacted.
func RedactMetadata(meta map[string]any, rawJSON string) string {
	if len(meta) > 0 {
		cleaned := redactMap(meta)
		b, err := json.Marshal(cleaned)
		if err != nil {
			return "{}"
		}
		return string(b)
	}
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" {
		return "{}"
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return `{"_redacted":"invalid_json"}`
	}
	cleaned := redactValue(parsed)
	b, err := json.Marshal(cleaned)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func redactMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if isSensitiveKey(k) {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = redactValue(v)
	}
	return out
}

func redactValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return redactMap(val)
	case []any:
		res := make([]any, len(val))
		for i, item := range val {
			res[i] = redactValue(item)
		}
		return res
	case string:
		return redactInlineSecrets(val)
	default:
		return v
	}
}

func isSensitiveKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	exact := map[string]bool{
		"password":             true,
		"passwd":               true,
		"password_hash":        true,
		"new_password":         true,
		"old_password":         true,
		"secret":               true,
		"secret_key":           true,
		"metis_secret_key":     true,
		"db_key":               true,
		"metis_db_key":         true,
		"smtp_password":        true,
		"token":                true,
		"token_hash":           true,
		"csrf":                 true,
		"csrf_token":           true,
		"x-csrf-token":         true,
		"__host-metis_csrf":    true,
		"__host-metis_session": true,
		"cookie":               true,
		"set-cookie":           true,
		"authorization":        true,
		"api_key":              true,
		"apikey":               true,
		"private_key":          true,
		"totp_secret":          true,
		"recovery_code":        true,
		"recovery_codes":       true,
		"email_body":           true,
		"passphrase":           true,
	}
	if exact[k] {
		return true
	}
	for _, needle := range []string{
		"password", "passwd", "secret", "csrf", "cookie", "authorization",
		"private_key", "api_key", "apikey", "totp", "recovery_code", "passphrase",
	} {
		if strings.Contains(k, needle) {
			return true
		}
	}
	if strings.HasSuffix(k, "_token") || strings.HasPrefix(k, "token_") {
		return true
	}
	return false
}

func redactInlineSecrets(s string) string {
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "bearer ") ||
		strings.Contains(s, "mts_shr_") ||
		strings.Contains(s, "mts_pat_") ||
		strings.Contains(lower, "x-csrf-token=") {
		return "[REDACTED]"
	}
	return s
}

// Record appends an audit event with truncated IP prefix and redacted metadata.
// If tx is nil, store.AppendAuditEvent opens its own write transaction.
func (s *Service) Record(ctx context.Context, tx *sql.Tx, in EventInput) (store.AuditEvent, error) {
	storeIn := store.AuditEventInput{
		WorkspaceID: in.WorkspaceID,
		ActorID:     in.ActorID,
		ActorKind:   in.ActorKind,
		Action:      in.Action,
		TargetType:  in.TargetType,
		TargetID:    in.TargetID,
		Outcome:     in.Outcome,
		RequestID:   in.RequestID,
		Metadata:    RedactMetadata(in.Metadata, in.RawMetadata),
		IP:          TruncateIP(in.IP),
		UserAgent:   in.UserAgent,
	}
	return s.store.AppendAuditEvent(ctx, tx, storeIn)
}

// VerifyChain checks the integrity of the entire append-only audit hash chain.
func (s *Service) VerifyChain(ctx context.Context) (bool, error) {
	return s.store.VerifyAuditChain(ctx)
}

// List returns recent audit events for workspaceID (or all workspaces if empty).
func (s *Service) List(ctx context.Context, workspaceID string, limit, offset int) ([]store.AuditEvent, error) {
	return s.store.ListAuditEvents(ctx, workspaceID, limit, offset)
}
