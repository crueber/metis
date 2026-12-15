package page

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/realtime"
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

// LeaseManager coordinates 15s single-writer text leases with an in-memory fast path,
// optional distributed realtime.Broker mutual exclusion, and SQL writer lease fallback.
type LeaseManager struct {
	Now   func() time.Time
	store *store.Store

	mu              sync.Mutex
	broker          realtime.Broker
	skipSQLPersist  bool
	disabled        bool
	leases          map[leaseKey]Lease
	expiredNotified map[leaseKey]string
	onExpire        func(Lease)
}

// SetDisabled enables or disables lease enforcement and persistence (standalone desktop mode).
func (m *LeaseManager) SetDisabled(disabled bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.disabled = disabled
	m.mu.Unlock()
}

// Disabled reports whether lease enforcement and tracking are disabled.
func (m *LeaseManager) Disabled() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	disabled := m.disabled
	m.mu.Unlock()
	return disabled
}

// SetSkipSQLPersist disables SQL lease persistence/deletion (for single-process standalone mode).
func (m *LeaseManager) SetSkipSQLPersist(skip bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.skipSQLPersist = skip
	m.mu.Unlock()
}

func (m *LeaseManager) shouldSkipSQLPersist() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	skip := m.skipSQLPersist
	m.mu.Unlock()
	return skip
}

// SetBroker attaches or replaces the distributed realtime.Broker used for cross-replica mutual exclusion.
func (m *LeaseManager) SetBroker(b realtime.Broker) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.broker = b
	m.mu.Unlock()
}

// SetBrokerIfUnset attaches b if no Broker has been configured yet (and manager is not disabled).
func (m *LeaseManager) SetBrokerIfUnset(b realtime.Broker) {
	if m == nil || b == nil {
		return
	}
	m.mu.Lock()
	if !m.disabled && m.broker == nil {
		m.broker = b
	}
	m.mu.Unlock()
}

// Broker returns the configured distributed Broker, if any.
func (m *LeaseManager) Broker() realtime.Broker {
	if m == nil {
		return nil
	}
	return m.getBroker()
}

func (m *LeaseManager) getBroker() realtime.Broker {
	m.mu.Lock()
	b := m.broker
	m.mu.Unlock()
	return b
}

// SetOnExpire registers a callback invoked whenever SweepExpired expires a lease.
func (m *LeaseManager) SetOnExpire(fn func(Lease)) {
	m.mu.Lock()
	m.onExpire = fn
	m.mu.Unlock()
}

// SweepExpired notifies once when leases pass ExpiresAt, and purges memory, SQL,
// and broker entries once the post-expiry LeaseGrace window has elapsed.
func (m *LeaseManager) SweepExpired(ctx context.Context) []Lease {
	if m.Disabled() {
		return nil
	}
	now := m.nowUTC()
	var expired []Lease
	var purgeList []Lease
	m.mu.Lock()
	cb := m.onExpire
	broker := m.broker
	for k, l := range m.leases {
		if !now.Before(l.ExpiresAt) {
			if m.expiredNotified == nil {
				m.expiredNotified = make(map[leaseKey]string)
			}
			if m.expiredNotified[k] != l.ID {
				m.expiredNotified[k] = l.ID
				expired = append(expired, l)
			}
		}
		if !now.Before(l.ExpiresAt.Add(LeaseGrace)) {
			delete(m.leases, k)
			delete(m.expiredNotified, k)
			purgeList = append(purgeList, l)
		}
	}
	m.mu.Unlock()

	for _, l := range purgeList {
		_ = m.deleteExpiredPersistedLease(ctx, l.PageID, l.BlockID, l.Field, l.ID, now.Add(-LeaseGrace))
		if broker != nil {
			_ = broker.ReleaseLease(ctx, brokerLeaseKey(l.PageID, l.BlockID, l.Field), brokerLeaseOwner(l.HolderID, l.ConnID))
		}
	}
	for _, l := range expired {
		if cb != nil {
			cb(l)
		}
	}
	return expired
}

// NewLeaseManager constructs a LeaseManager with an optional store fallback and injectable clock.
func NewLeaseManager(st *store.Store, now func() time.Time) *LeaseManager {
	return NewLeaseManagerWithBroker(st, nil, now)
}

// NewLeaseManagerWithBroker constructs a LeaseManager backed by st and distributed broker.
func NewLeaseManagerWithBroker(st *store.Store, broker realtime.Broker, now func() time.Time) *LeaseManager {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &LeaseManager{
		Now:             now,
		store:           st,
		broker:          broker,
		leases:          make(map[leaseKey]Lease),
		expiredNotified: make(map[leaseKey]string),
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

func brokerLeaseKey(pageID, blockID, field string) string {
	return pageID + ":" + blockID + ":" + normalizeLeaseField(field)
}

func brokerLeaseOwner(holderID, connID string) string {
	return fmt.Sprintf("%d:%s:%s", len(holderID), holderID, connID)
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
	if m.Disabled() {
		return Lease{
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
		}, nil
	}
	key := leaseKey{pageID: pageID, blockID: blockID, field: field}
	broker := m.getBroker()

	if broker != nil {
		return m.acquireOrRenewWithBroker(ctx, broker, key, wsID, pageID, blockID, field, holderID, holderName, connID, now)
	}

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
			delete(m.expiredNotified, key)
			m.mu.Unlock()
			if err := m.persistLease(ctx, cur); err != nil {
				m.mu.Lock()
				if m.leases[key].ID == cur.ID && m.leases[key].UpdatedAt.Equal(cur.UpdatedAt) {
					m.leases[key] = prev
				}
				m.mu.Unlock()
				if errors.Is(err, store.ErrConflict) {
					return Lease{}, m.buildConflictError(ctx, key, holderID, connID, now)
				}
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
	delete(m.expiredNotified, key)
	m.mu.Unlock()
	if err := m.persistLease(ctx, lease); err != nil {
		m.mu.Lock()
		if m.leases[key].ID == lease.ID {
			delete(m.leases, key)
		}
		m.mu.Unlock()
		if errors.Is(err, store.ErrConflict) {
			return Lease{}, m.buildConflictError(ctx, key, holderID, connID, now)
		}
		return Lease{}, err
	}
	return lease, nil
}

func (m *LeaseManager) acquireOrRenewWithBroker(
	ctx context.Context,
	broker realtime.Broker,
	key leaseKey,
	wsID, pageID, blockID, field, holderID, holderName, connID string,
	now time.Time,
) (Lease, error) {
	bKey := brokerLeaseKey(pageID, blockID, field)
	bOwner := brokerLeaseOwner(holderID, connID)
	brokerTTL := LeaseTTL + LeaseGrace
	useSQL := m.store != nil && !m.shouldSkipSQLPersist()

	var cur Lease
	var prevSQLExpiresAt time.Time
	var found bool
	if useSQL {
		var err error
		cur, prevSQLExpiresAt, found, err = m.lookupAuthoritativeWithSQLTime(ctx, key, now)
		if err != nil {
			return Lease{}, err
		}
	} else {
		m.mu.Lock()
		if l, ok := m.leases[key]; ok && now.Before(l.ExpiresAt.Add(LeaseGrace)) {
			cur = l
			prevSQLExpiresAt = l.ExpiresAt
			found = true
		} else {
			delete(m.leases, key)
			delete(m.expiredNotified, key)
		}
		m.mu.Unlock()
	}

	if found && now.Before(cur.ExpiresAt.Add(LeaseGrace)) {
		if cur.HolderID != holderID || cur.ConnID != connID {
			return Lease{}, &LeaseConflictError{
				HolderID:         cur.HolderID,
				HolderName:       cur.HolderName,
				ExpiresAt:        cur.ExpiresAt,
				SameUserOtherTab: cur.HolderID == holderID && cur.ConnID != connID,
			}
		}

		prevID := cur.ID
		ok, err := broker.RenewLease(ctx, bKey, bOwner, brokerTTL)
		if err != nil {
			return Lease{}, err
		}
		reacquired := false
		if !ok {
			ok, err = broker.AcquireLease(ctx, bKey, bOwner, brokerTTL)
			if err != nil {
				return Lease{}, err
			}
			if !ok {
				return Lease{}, m.buildConflictError(ctx, key, holderID, connID, now)
			}
			reacquired = true
		}

		cur.WorkspaceID = wsID
		if holderName != "" {
			cur.HolderName = holderName
		}
		cur.ExpiresAt = now.Add(LeaseTTL)
		cur.UpdatedAt = now
		if reacquired {
			cur.ID = ids.New()
		}
		// Refresh SQL when remaining SQL TTL is within one heartbeat interval (or reacquired),
		// so continuous 5s heartbeats always keep SQL fresh while bursts <5s skip redundant writes.
		if reacquired || !prevSQLExpiresAt.After(now.Add(LeaseTTL-LeaseHeartbeat)) {
			if err := m.persistLease(ctx, cur); err != nil {
				if reacquired {
					_ = broker.ReleaseLease(context.Background(), bKey, bOwner)
				}
				if errors.Is(err, store.ErrConflict) {
					return Lease{}, m.buildConflictError(ctx, key, holderID, connID, now)
				}
				return Lease{}, err
			}
		}
		m.mu.Lock()
		if !useSQL && !reacquired {
			existing, exists := m.leases[key]
			if !exists {
				m.mu.Unlock()
				_ = broker.ReleaseLease(context.Background(), bKey, bOwner)
				return Lease{}, ErrLeaseRequired
			}
			if existing.ID != prevID {
				m.mu.Unlock()
				return Lease{}, &LeaseConflictError{
					HolderID:         existing.HolderID,
					HolderName:       existing.HolderName,
					ExpiresAt:        existing.ExpiresAt,
					SameUserOtherTab: existing.HolderID == holderID && existing.ConnID != connID,
				}
			}
		}
		m.leases[key] = cur
		delete(m.expiredNotified, key)
		m.mu.Unlock()
		return cur, nil
	}

	ok, err := broker.AcquireLease(ctx, bKey, bOwner, brokerTTL)
	if err != nil {
		return Lease{}, err
	}
	if !ok {
		return Lease{}, m.buildConflictError(ctx, key, holderID, connID, now)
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
	if err := m.persistLease(ctx, lease); err != nil {
		_ = broker.ReleaseLease(context.Background(), bKey, bOwner)
		if errors.Is(err, store.ErrConflict) {
			return Lease{}, m.buildConflictError(ctx, key, holderID, connID, now)
		}
		return Lease{}, err
	}
	m.mu.Lock()
	m.leases[key] = lease
	delete(m.expiredNotified, key)
	m.mu.Unlock()
	return lease, nil
}

// ReleaseLease releases a lease owned by (holderID, connID) and optionally matching leaseID.
// Returns true if an active/grace-window lease was released.
func (m *LeaseManager) ReleaseLease(ctx context.Context, pageID, blockID, field, holderID, connID, leaseID string) (bool, error) {
	if m.Disabled() {
		return false, nil
	}
	field = normalizeLeaseField(field)
	now := m.nowUTC()
	key := leaseKey{pageID: pageID, blockID: blockID, field: field}
	broker := m.getBroker()

	var cur Lease
	var found bool
	if broker != nil && m.store != nil && !m.shouldSkipSQLPersist() {
		var err error
		cur, found, err = m.lookupAuthoritative(ctx, key, now)
		if err != nil {
			return false, err
		}
	} else {
		m.mu.Lock()
		cur, found = m.lookupLocked(ctx, key, now)
		m.mu.Unlock()
	}

	if !found {
		m.mu.Lock()
		delete(m.leases, key)
		delete(m.expiredNotified, key)
		m.mu.Unlock()
		if broker != nil && leaseID == "" && holderID != "" {
			return false, broker.ReleaseLease(ctx, brokerLeaseKey(pageID, blockID, field), brokerLeaseOwner(holderID, connID))
		}
		return false, nil
	}
	if leaseID != "" && cur.ID != leaseID {
		return false, nil
	}
	if cur.HolderID != holderID || (cur.ConnID != "" && connID != cur.ConnID && leaseID != cur.ID) {
		if now.Before(cur.ExpiresAt.Add(LeaseGrace)) {
			return false, &LeaseConflictError{
				HolderID:         cur.HolderID,
				HolderName:       cur.HolderName,
				ExpiresAt:        cur.ExpiresAt,
				SameUserOtherTab: cur.HolderID == holderID && cur.ConnID != connID,
			}
		}
	}
	m.mu.Lock()
	if existing, exists := m.leases[key]; !exists || existing.ID == cur.ID {
		delete(m.leases, key)
		delete(m.expiredNotified, key)
	}
	m.mu.Unlock()
	if err := m.deletePersistedLeaseExact(ctx, pageID, blockID, field, cur.HolderID, cur.ConnID, cur.ID); err != nil {
		return false, err
	}
	if broker != nil {
		if err := broker.ReleaseLease(ctx, brokerLeaseKey(pageID, blockID, field), brokerLeaseOwner(cur.HolderID, cur.ConnID)); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Release releases a lease owned by (holderID, connID).
func (m *LeaseManager) Release(ctx context.Context, pageID, blockID, field, holderID, connID string) error {
	_, err := m.ReleaseLease(ctx, pageID, blockID, field, holderID, connID, "")
	return err
}

// ReleaseByConn releases all leases held by (holderID, connID) and returns those released.
func (m *LeaseManager) ReleaseByConn(ctx context.Context, holderID, connID string) []Lease {
	if m.Disabled() || holderID == "" || connID == "" {
		return nil
	}
	m.mu.Lock()
	var candidates []Lease
	for _, l := range m.leases {
		if l.HolderID == holderID && l.ConnID == connID {
			candidates = append(candidates, l)
		}
	}
	m.mu.Unlock()

	var released []Lease
	for _, l := range candidates {
		ok, err := m.ReleaseLease(ctx, l.PageID, l.BlockID, l.Field, holderID, connID, l.ID)
		if err == nil && ok {
			released = append(released, l)
		}
	}
	return released
}

// ReleaseByBlock drops any lease for blockID (used when a block is deleted).
func (m *LeaseManager) ReleaseByBlock(ctx context.Context, pageID, blockID string) {
	if m.Disabled() {
		return
	}
	now := m.nowUTC()
	broker := m.getBroker()

	m.mu.Lock()
	byKey := make(map[leaseKey]Lease)
	for k, l := range m.leases {
		if k.pageID == pageID && k.blockID == blockID {
			byKey[k] = l
			delete(m.leases, k)
			delete(m.expiredNotified, k)
		}
	}
	m.mu.Unlock()

	if m.store != nil && !m.shouldSkipSQLPersist() {
		if rows, err := m.store.ListActiveLeases(ctx, pageID, now.Add(-LeaseGrace)); err == nil {
			for _, r := range rows {
				if r.BlockID != blockID {
					continue
				}
				k := leaseKey{pageID: r.PageID, blockID: r.BlockID, field: r.Field}
				if _, exists := byKey[k]; !exists {
					byKey[k] = leaseFromRow(r)
				}
			}
		}
		for _, l := range byKey {
			_ = m.deletePersistedLeaseExact(ctx, l.PageID, l.BlockID, l.Field, l.HolderID, l.ConnID, l.ID)
		}
	}
	if broker != nil {
		for _, l := range byKey {
			_ = broker.ReleaseLease(ctx, brokerLeaseKey(l.PageID, l.BlockID, l.Field), brokerLeaseOwner(l.HolderID, l.ConnID))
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
	if m.Disabled() {
		return nil
	}
	field = normalizeLeaseField(field)
	now := m.nowUTC()
	key := leaseKey{pageID: pageID, blockID: blockID, field: field}
	broker := m.getBroker()

	var cur Lease
	var found bool
	if broker != nil && m.store != nil && !m.shouldSkipSQLPersist() {
		var err error
		cur, found, err = m.lookupAuthoritative(ctx, key, now)
		if err != nil {
			return err
		}
	} else {
		m.mu.Lock()
		cur, found = m.lookupLocked(ctx, key, now)
		m.mu.Unlock()
	}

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
	if m.Disabled() {
		return nil
	}
	now := m.nowUTC()
	useStore := m.store != nil && !m.shouldSkipSQLPersist()

	var rows []store.LeaseRow
	var rowsErr error
	if useStore {
		rows, rowsErr = m.store.ListActiveLeases(ctx, pageID, now)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if useStore && rowsErr == nil {
		liveKeys := make(map[leaseKey]bool, len(rows))
		for _, r := range rows {
			k := leaseKey{pageID: r.PageID, blockID: r.BlockID, field: r.Field}
			liveKeys[k] = true
			l := leaseFromRow(r)
			if existing, exists := m.leases[k]; exists && existing.ID == l.ID {
				if existing.HolderName != "" {
					l.HolderName = existing.HolderName
				}
				if existing.ExpiresAt.After(l.ExpiresAt) {
					l.ExpiresAt = existing.ExpiresAt
				}
				if existing.UpdatedAt.After(l.UpdatedAt) {
					l.UpdatedAt = existing.UpdatedAt
				}
			}
			m.leases[k] = l
		}
		for k, l := range m.leases {
			if k.pageID == pageID && !liveKeys[k] && now.Before(l.ExpiresAt) {
				delete(m.leases, k)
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

func (m *LeaseManager) lookupAuthoritative(ctx context.Context, key leaseKey, now time.Time) (Lease, bool, error) {
	l, _, found, err := m.lookupAuthoritativeWithSQLTime(ctx, key, now)
	return l, found, err
}

func (m *LeaseManager) lookupAuthoritativeWithSQLTime(ctx context.Context, key leaseKey, now time.Time) (Lease, time.Time, bool, error) {
	r, err := m.store.GetLease(ctx, key.pageID, key.blockID, key.field)
	if errors.Is(err, store.ErrNotFound) {
		m.mu.Lock()
		delete(m.leases, key)
		delete(m.expiredNotified, key)
		m.mu.Unlock()
		return Lease{}, time.Time{}, false, nil
	}
	if err != nil {
		return Lease{}, time.Time{}, false, err
	}
	l := leaseFromRow(r)
	sqlExpiresAt := l.ExpiresAt
	m.mu.Lock()
	if existing, exists := m.leases[key]; exists && existing.ID == l.ID {
		if existing.HolderName != "" {
			l.HolderName = existing.HolderName
		}
		if existing.ExpiresAt.After(l.ExpiresAt) {
			l.ExpiresAt = existing.ExpiresAt
		}
		if existing.UpdatedAt.After(l.UpdatedAt) {
			l.UpdatedAt = existing.UpdatedAt
		}
	}
	if !now.Before(l.ExpiresAt.Add(LeaseGrace)) {
		delete(m.leases, key)
		delete(m.expiredNotified, key)
		m.mu.Unlock()
		return Lease{}, time.Time{}, false, nil
	}
	m.leases[key] = l
	if now.Before(l.ExpiresAt) {
		delete(m.expiredNotified, key)
	}
	m.mu.Unlock()
	return l, sqlExpiresAt, true, nil
}

func (m *LeaseManager) buildConflictError(ctx context.Context, key leaseKey, holderID, connID string, now time.Time) error {
	if m.store != nil && !m.shouldSkipSQLPersist() {
		if cur, found, err := m.lookupAuthoritative(ctx, key, now); err == nil && found {
			return &LeaseConflictError{
				HolderID:         cur.HolderID,
				HolderName:       cur.HolderName,
				ExpiresAt:        cur.ExpiresAt,
				SameUserOtherTab: cur.HolderID == holderID && cur.ConnID != connID,
			}
		}
	}
	m.mu.Lock()
	cur, ok := m.leases[key]
	m.mu.Unlock()
	if ok && now.Before(cur.ExpiresAt.Add(LeaseGrace)) {
		return &LeaseConflictError{
			HolderID:         cur.HolderID,
			HolderName:       cur.HolderName,
			ExpiresAt:        cur.ExpiresAt,
			SameUserOtherTab: cur.HolderID == holderID && cur.ConnID != connID,
		}
	}
	return &LeaseConflictError{
		HolderID:  "remote",
		ExpiresAt: now.Add(LeaseTTL),
	}
}

func (m *LeaseManager) lookupLocked(ctx context.Context, key leaseKey, now time.Time) (Lease, bool) {
	if l, ok := m.leases[key]; ok {
		if now.Before(l.ExpiresAt.Add(LeaseGrace)) {
			return l, true
		}
		delete(m.leases, key)
		delete(m.expiredNotified, key)
	}
	if m.store == nil || m.skipSQLPersist {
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
	if m.store == nil || m.shouldSkipSQLPersist() {
		return nil
	}
	var connPtr *string
	if l.ConnID != "" {
		c := l.ConnID
		connPtr = &c
	}
	return m.store.UpsertLeaseWithCutoff(ctx, store.LeaseRow{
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
	}, l.UpdatedAt.Add(-LeaseGrace))
}

func (m *LeaseManager) deletePersistedLeaseExact(ctx context.Context, pageID, blockID, field, holderID, connID, leaseID string) error {
	if m.store == nil || m.shouldSkipSQLPersist() {
		return nil
	}
	return m.store.DeleteLeaseExact(ctx, pageID, blockID, field, holderID, connID, leaseID)
}

func (m *LeaseManager) deleteExpiredPersistedLease(ctx context.Context, pageID, blockID, field, leaseID string, now time.Time) error {
	if m.store == nil || m.shouldSkipSQLPersist() {
		return nil
	}
	return m.store.DeleteExpiredLease(ctx, pageID, blockID, field, leaseID, now)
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
