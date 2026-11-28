package page

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	// LeaseTTL is the fixed 15-second lifetime of a single-writer text lease.
	LeaseTTL = 15 * time.Second
	// LeaseHeartbeat is the client heartbeat interval (5s).
	LeaseHeartbeat = 5 * time.Second
	// LeaseGrace is the 3-second grace window after expiry before another holder may acquire.
	LeaseGrace = 3 * time.Second
)

var (
	ErrLeaseHeld     = errors.New("lease held by another editor")
	ErrLeaseRequired = errors.New("active text lease required")
	ErrLeaseNotFound = errors.New("lease not found")
)

// LeaseConflictError wraps ErrLeaseHeld with details of the current lease holder.
type LeaseConflictError struct {
	HolderID         string
	HolderName       string
	ExpiresAt        time.Time
	SameUserOtherTab bool
}

func (e *LeaseConflictError) Error() string {
	if e.SameUserOtherTab {
		return fmt.Sprintf("%s: editing in another tab until %s", ErrLeaseHeld, e.ExpiresAt.Format(time.RFC3339))
	}
	if e.HolderName != "" {
		return fmt.Sprintf("%s: held by %s until %s", ErrLeaseHeld, e.HolderName, e.ExpiresAt.Format(time.RFC3339))
	}
	return fmt.Sprintf("%s: held by %s until %s", ErrLeaseHeld, e.HolderID, e.ExpiresAt.Format(time.RFC3339))
}

func (e *LeaseConflictError) Unwrap() error { return ErrLeaseHeld }

// Lease represents an active single-writer text lease scoped to (page_id, block_id, field).
type Lease struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	PageID      string    `json:"page_id"`
	BlockID     string    `json:"block_id"`
	Field       string    `json:"field"`
	HolderID    string    `json:"holder_id"`
	HolderName  string    `json:"holder_name"`
	ConnID      string    `json:"conn_id,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type leaseKey struct {
	pageID  string
	blockID string
	field   string
}

// LeaseManager coordinates 15s single-writer text leases with an in-memory fast path
// and SQLite lease table fallback for reconnects and restarts.
type LeaseManager struct {
	Now   func() time.Time
	store *store.Store

	mu       sync.Mutex
	leases   map[leaseKey]Lease
	onExpire func(Lease)
}

// SetOnExpire registers a callback invoked whenever SweepExpired expires a lease.
func (m *LeaseManager) SetOnExpire(fn func(Lease)) {
	m.mu.Lock()
	m.onExpire = fn
	m.mu.Unlock()
}

// SweepExpired removes all leases whose ExpiresAt has passed, deletes their store rows,
// invokes OnExpire for each expired lease, and returns the expired leases.
func (m *LeaseManager) SweepExpired(ctx context.Context) []Lease {
	now := m.nowUTC()
	var expired []Lease
	m.mu.Lock()
	cb := m.onExpire
	for k, l := range m.leases {
		if !now.Before(l.ExpiresAt) {
			expired = append(expired, l)
			delete(m.leases, k)
		}
	}
	m.mu.Unlock()

	for _, l := range expired {
		if m.store != nil {
			_ = m.store.DeleteLease(ctx, l.PageID, l.BlockID, l.Field, l.HolderID)
		}
		if cb != nil {
			cb(l)
		}
	}
	return expired
}

// NewLeaseManager constructs a LeaseManager with an optional store fallback and injectable clock.
func NewLeaseManager(st *store.Store, now func() time.Time) *LeaseManager {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &LeaseManager{
		Now:    now,
		store:  st,
		leases: make(map[leaseKey]Lease),
	}
}

func (m *LeaseManager) nowUTC() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}

func normalizeLeaseField(field string) string {
	if field == "" {
		return "text"
	}
	return field
}

// AcquireOrRenew acquires a new lease or renews an existing lease held by the same (holderID, connID).
// Live leases and leases within the 3s post-expiry grace window cannot be stolen.
// Same-user requests from a different connID/tab are denied with ErrLeaseHeld.
func (m *LeaseManager) AcquireOrRenew(ctx context.Context, wsID, pageID, blockID, field, holderID, holderName, connID string) (Lease, error) {
	if pageID == "" || blockID == "" || holderID == "" {
		return Lease{}, fmt.Errorf("%w: page_id, block_id, and holder_id are required", ErrValidation)
	}
	field = normalizeLeaseField(field)
	now := m.nowUTC()
	key := leaseKey{pageID: pageID, blockID: blockID, field: field}

	m.mu.Lock()
	cur, found := m.lookupLocked(ctx, key, now)
	if found && now.Before(cur.ExpiresAt.Add(LeaseGrace)) {
		if cur.HolderID == holderID && cur.ConnID == connID {
			prev := cur
			cur.WorkspaceID = wsID
			if holderName != "" {
				cur.HolderName = holderName
			}
			cur.ExpiresAt = now.Add(LeaseTTL)
			cur.UpdatedAt = now
			m.leases[key] = cur
			m.mu.Unlock()
			if err := m.persistLease(ctx, cur); err != nil {
				m.mu.Lock()
				if m.leases[key].ID == cur.ID && m.leases[key].UpdatedAt.Equal(cur.UpdatedAt) {
					m.leases[key] = prev
				}
				m.mu.Unlock()
				return Lease{}, err
			}
			return cur, nil
		}
		m.mu.Unlock()
		return Lease{}, &LeaseConflictError{
			HolderID:         cur.HolderID,
			HolderName:       cur.HolderName,
			ExpiresAt:        cur.ExpiresAt,
			SameUserOtherTab: cur.HolderID == holderID && cur.ConnID != connID,
		}
	}

	lease := Lease{
		ID:          ids.New(),
		WorkspaceID: wsID,
		PageID:      pageID,
		BlockID:     blockID,
		Field:       field,
		HolderID:    holderID,
		HolderName:  holderName,
		ConnID:      connID,
		ExpiresAt:   now.Add(LeaseTTL),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	m.leases[key] = lease
	m.mu.Unlock()
	if err := m.persistLease(ctx, lease); err != nil {
		m.mu.Lock()
		if m.leases[key].ID == lease.ID {
			delete(m.leases, key)
		}
		m.mu.Unlock()
		return Lease{}, err
	}
	return lease, nil
}

// Release releases a lease owned by (holderID, connID).
func (m *LeaseManager) Release(ctx context.Context, pageID, blockID, field, holderID, connID string) error {
	field = normalizeLeaseField(field)
	now := m.nowUTC()
	key := leaseKey{pageID: pageID, blockID: blockID, field: field}

	m.mu.Lock()
	cur, found := m.lookupLocked(ctx, key, now)
	if !found {
		m.mu.Unlock()
		return nil
	}
	if cur.HolderID != holderID || (connID != "" && cur.ConnID != connID) {
		if now.Before(cur.ExpiresAt.Add(LeaseGrace)) {
			m.mu.Unlock()
			return &LeaseConflictError{
				HolderID:         cur.HolderID,
				HolderName:       cur.HolderName,
				ExpiresAt:        cur.ExpiresAt,
				SameUserOtherTab: cur.HolderID == holderID && cur.ConnID != connID,
			}
		}
	}
	delete(m.leases, key)
	m.mu.Unlock()
	if m.store != nil {
		return m.store.DeleteLease(ctx, pageID, blockID, field, cur.HolderID)
	}
	return nil
}

// ReleaseByBlock drops any lease for blockID (used when a block is deleted).
func (m *LeaseManager) ReleaseByBlock(ctx context.Context, pageID, blockID string) {
	m.mu.Lock()
	var toDelete []Lease
	for k, l := range m.leases {
		if k.pageID == pageID && k.blockID == blockID {
			toDelete = append(toDelete, l)
			delete(m.leases, k)
		}
	}
	m.mu.Unlock()

	if m.store != nil {
		for _, l := range toDelete {
			_ = m.store.DeleteLease(ctx, l.PageID, l.BlockID, l.Field, l.HolderID)
		}
	}
}

// ValidateHeld verifies that holderID (and leaseID when non-empty) currently holds a live lease.
func (m *LeaseManager) ValidateHeld(ctx context.Context, pageID, blockID, field, holderID, leaseID string) error {
	return m.ValidateHeldForConn(ctx, pageID, blockID, field, holderID, leaseID, "")
}

// ValidateHeldForConn verifies that (holderID, connID) or matching leaseID currently holds a live lease.
// Same-user requests from a different tab/connection that omit leaseID are denied with ErrLeaseHeld.
func (m *LeaseManager) ValidateHeldForConn(ctx context.Context, pageID, blockID, field, holderID, leaseID, connID string) error {
	field = normalizeLeaseField(field)
	now := m.nowUTC()
	key := leaseKey{pageID: pageID, blockID: blockID, field: field}

	m.mu.Lock()
	defer m.mu.Unlock()

	cur, found := m.lookupLocked(ctx, key, now)
	if !found || !now.Before(cur.ExpiresAt) {
		return ErrLeaseRequired
	}
	if cur.HolderID != holderID {
		return &LeaseConflictError{
			HolderID:   cur.HolderID,
			HolderName: cur.HolderName,
			ExpiresAt:  cur.ExpiresAt,
		}
	}
	if leaseID != "" {
		if cur.ID != leaseID {
			return &LeaseConflictError{
				HolderID:         cur.HolderID,
				HolderName:       cur.HolderName,
				ExpiresAt:        cur.ExpiresAt,
				SameUserOtherTab: true,
			}
		}
		return nil
	}
	// leaseID omitted: require matching connID when the lease is bound to a specific tab/connection.
	if cur.ConnID != "" && connID != cur.ConnID {
		return &LeaseConflictError{
			HolderID:         cur.HolderID,
			HolderName:       cur.HolderName,
			ExpiresAt:        cur.ExpiresAt,
			SameUserOtherTab: true,
		}
	}
	return nil
}

// ListActive returns all currently live (non-expired) leases on pageID.
func (m *LeaseManager) ListActive(ctx context.Context, pageID string) []Lease {
	now := m.nowUTC()

	m.mu.Lock()
	defer m.mu.Unlock()

	// Hydrate any live DB fallback rows not yet in memory.
	if m.store != nil {
		rows, err := m.store.ListActiveLeases(ctx, pageID, now)
		if err == nil {
			for _, r := range rows {
				k := leaseKey{pageID: r.PageID, blockID: r.BlockID, field: r.Field}
				if _, exists := m.leases[k]; !exists {
					m.leases[k] = leaseFromRow(r)
				}
			}
		}
	}

	var active []Lease
	for k, l := range m.leases {
		if k.pageID != pageID {
			continue
		}
		if now.Before(l.ExpiresAt) {
			active = append(active, l)
		}
	}
	return active
}

func (m *LeaseManager) lookupLocked(ctx context.Context, key leaseKey, now time.Time) (Lease, bool) {
	if l, ok := m.leases[key]; ok {
		if now.Before(l.ExpiresAt.Add(LeaseGrace)) {
			return l, true
		}
		delete(m.leases, key)
	}
	if m.store == nil {
		return Lease{}, false
	}
	// Query DB including the 3s post-expiry grace window.
	rows, err := m.store.ListActiveLeases(ctx, key.pageID, now.Add(-LeaseGrace))
	if err != nil {
		return Lease{}, false
	}
	var matched Lease
	var found bool
	for _, r := range rows {
		k := leaseKey{pageID: r.PageID, blockID: r.BlockID, field: r.Field}
		l := leaseFromRow(r)
		if now.Before(l.ExpiresAt.Add(LeaseGrace)) {
			if _, exists := m.leases[k]; !exists {
				m.leases[k] = l
			}
			if k == key {
				matched = l
				found = true
			}
		}
	}
	return matched, found
}

func (m *LeaseManager) persistLease(ctx context.Context, l Lease) error {
	if m.store == nil {
		return nil
	}
	var connPtr *string
	if l.ConnID != "" {
		c := l.ConnID
		connPtr = &c
	}
	return m.store.UpsertLease(ctx, store.LeaseRow{
		ID:          l.ID,
		WorkspaceID: l.WorkspaceID,
		PageID:      l.PageID,
		BlockID:     l.BlockID,
		Field:       l.Field,
		HolderID:    l.HolderID,
		ConnID:      connPtr,
		ExpiresAt:   l.ExpiresAt,
		CreatedAt:   l.CreatedAt,
		UpdatedAt:   l.UpdatedAt,
	})
}

func leaseFromRow(r store.LeaseRow) Lease {
	var connID string
	if r.ConnID != nil {
		connID = *r.ConnID
	}
	return Lease{
		ID:          r.ID,
		WorkspaceID: r.WorkspaceID,
		PageID:      r.PageID,
		BlockID:     r.BlockID,
		Field:       r.Field,
		HolderID:    r.HolderID,
		ConnID:      connID,
		ExpiresAt:   r.ExpiresAt,
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
	}
}
