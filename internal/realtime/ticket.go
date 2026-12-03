package realtime

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

// DefaultTicketTTL is the lifetime of a single-use WebSocket ticket (60 seconds).
const DefaultTicketTTL = 60 * time.Second

var (
	ErrTicketInvalid        = errors.New("invalid websocket ticket")
	ErrTicketExpired        = errors.New("websocket ticket expired")
	ErrTicketReused         = errors.New("websocket ticket already used")
	ErrTicketOriginMismatch = errors.New("websocket ticket origin mismatch")
)

// TicketClaims holds the signed attributes bound to a single-use WebSocket upgrade ticket.
type TicketClaims struct {
	TicketID    string    `json:"jti"`
	SessionID   string    `json:"sid"`
	UserID      string    `json:"uid"`
	WorkspaceID string    `json:"ws"`
	Origin      string    `json:"ori"`
	ExpiresAt   time.Time `json:"exp"`
}

// TicketManager mints and atomically consumes single-use HMAC-SHA256 WebSocket tickets.
type TicketManager struct {
	secret []byte
	Now    func() time.Time

	mu     sync.Mutex
	broker Broker
	used   map[string]time.Time
}

// NewTicketManager creates a TicketManager using secret (or a random 32-byte key if empty).
func NewTicketManager(secret []byte, nowFn func() time.Time) *TicketManager {
	key := make([]byte, len(secret))
	copy(key, secret)
	if len(key) == 0 {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &TicketManager{
		secret: key,
		Now:    nowFn,
		used:   make(map[string]time.Time),
	}
}

// SetBroker attaches a shared Broker (e.g., ValkeyBroker) for cluster-wide single-use enforcement.
func (m *TicketManager) SetBroker(b Broker) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.broker = b
	m.mu.Unlock()
}

func (m *TicketManager) nowUTC() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}

// NormalizeOrigin canonicalizes an Origin header (scheme://host[:port]) for strict comparison.
func NormalizeOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.ToLower(strings.TrimRight(raw, "/"))
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

// MintTicket issues a single-use 60s HMAC-SHA256 ticket bound to (sessionID, userID, workspaceID, origin).
func (m *TicketManager) MintTicket(sessionID, userID, workspaceID, origin string) (string, time.Time, error) {
	if sessionID == "" || userID == "" || workspaceID == "" {
		return "", time.Time{}, fmt.Errorf("%w: session_id, user_id, and workspace_id are required", ErrTicketInvalid)
	}
	now := m.nowUTC()
	exp := now.Add(DefaultTicketTTL)
	claims := TicketClaims{
		TicketID:    ids.New(),
		SessionID:   sessionID,
		UserID:      userID,
		WorkspaceID: workspaceID,
		Origin:      NormalizeOrigin(origin),
		ExpiresAt:   exp,
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", time.Time{}, err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	sig := m.sign(payload)
	return payload + "." + base64.RawURLEncoding.EncodeToString(sig), exp, nil
}

// ConsumeTicket verifies signature, expiration, origin binding, and marks the ticket used atomically.
func (m *TicketManager) ConsumeTicket(token, requestOrigin string) (TicketClaims, error) {
	return m.ConsumeTicketContext(context.Background(), token, requestOrigin)
}

// ConsumeTicketContext verifies signature, expiration, origin binding, and marks the ticket
// used atomically across replicas when a Broker is attached (falling back to local map otherwise).
func (m *TicketManager) ConsumeTicketContext(ctx context.Context, token, requestOrigin string) (TicketClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return TicketClaims{}, ErrTicketInvalid
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return TicketClaims{}, ErrTicketInvalid
	}
	wantSig := m.sign(parts[0])
	if !hmac.Equal(gotSig, wantSig) {
		return TicketClaims{}, ErrTicketInvalid
	}

	rawClaims, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return TicketClaims{}, ErrTicketInvalid
	}
	var claims TicketClaims
	if err := json.Unmarshal(rawClaims, &claims); err != nil {
		return TicketClaims{}, ErrTicketInvalid
	}
	if claims.TicketID == "" || claims.SessionID == "" || claims.UserID == "" || claims.WorkspaceID == "" {
		return TicketClaims{}, ErrTicketInvalid
	}

	now := m.nowUTC()
	if !now.Before(claims.ExpiresAt) {
		return TicketClaims{}, ErrTicketExpired
	}

	if claims.Origin != "" && NormalizeOrigin(requestOrigin) != claims.Origin {
		return TicketClaims{}, ErrTicketOriginMismatch
	}

	m.mu.Lock()
	broker := m.broker
	if broker != nil {
		m.mu.Unlock()
		ttl := claims.ExpiresAt.Sub(now)
		if ttl < time.Second {
			ttl = time.Second
		}
		ok, berr := broker.ConsumeTicket(ctx, claims.TicketID, ttl)
		if berr != nil {
			return TicketClaims{}, berr
		}
		if !ok {
			return TicketClaims{}, ErrTicketReused
		}
		return claims, nil
	}

	defer m.mu.Unlock()
	for k, exp := range m.used {
		if !now.Before(exp) {
			delete(m.used, k)
		}
	}
	if _, already := m.used[claims.TicketID]; already {
		return TicketClaims{}, ErrTicketReused
	}
	m.used[claims.TicketID] = claims.ExpiresAt
	return claims, nil
}

func (m *TicketManager) sign(payload string) []byte {
	mac := hmac.New(sha256.New, m.secret)
	_, _ = mac.Write([]byte("metis-ws-v1."))
	_, _ = mac.Write([]byte(payload))
	return mac.Sum(nil)
}
