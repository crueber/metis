package realtime

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrBrokerClosed is returned when an operation is attempted on a closed Broker.
var ErrBrokerClosed = errors.New("realtime: broker closed")

// Broker abstracts cross-node pub/sub, distributed ephemeral leases,
// single-use tickets, and watched-page notification cooldown gates.
type Broker interface {
	Publish(ctx context.Context, topic string, frame Frame) error
	Subscribe(ctx context.Context, topic string, handler func(Frame)) (unsubscribe func(), err error)
	AcquireLease(ctx context.Context, key, owner string, ttl time.Duration) (bool, error)
	RenewLease(ctx context.Context, key, owner string, ttl time.Duration) (bool, error)
	ReleaseLease(ctx context.Context, key, owner string) error
	AllowWatchNotify(ctx context.Context, pageID, userID string, cooldown time.Duration) (bool, error)
	ConsumeTicket(ctx context.Context, ticketID string, ttl time.Duration) (bool, error)
	Close() error
}

type inProcessLease struct {
	owner     string
	expiresAt time.Time
}

type watchCooldownKey struct {
	pageID string
	userID string
}

// InProcessBroker is a single-process Broker implementation backed by
// in-memory maps for standalone desktop and single-node server deployments.
type InProcessBroker struct {
	mu       sync.Mutex
	closed   bool
	leases   map[string]inProcessLease
	cooldown map[watchCooldownKey]time.Time
	tickets  map[string]time.Time
	nowFn    func() time.Time
}

// NewInProcessBroker constructs an in-memory Broker using UTC wall clock time.
func NewInProcessBroker() *InProcessBroker {
	return newInProcessBrokerWithNow(nil)
}

func newInProcessBrokerWithNow(nowFn func() time.Time) *InProcessBroker {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &InProcessBroker{
		leases:   make(map[string]inProcessLease),
		cooldown: make(map[watchCooldownKey]time.Time),
		tickets:  make(map[string]time.Time),
		nowFn:    nowFn,
	}
}

func (b *InProcessBroker) setNowFn(fn func() time.Time) {
	if b == nil || fn == nil {
		return
	}
	b.mu.Lock()
	b.nowFn = fn
	b.mu.Unlock()
}

func (b *InProcessBroker) now() time.Time {
	b.mu.Lock()
	fn := b.nowFn
	b.mu.Unlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

// Publish is a no-op for InProcessBroker because the local Hub delivers directly.
func (b *InProcessBroker) Publish(context.Context, string, Frame) error {
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return ErrBrokerClosed
	}
	return nil
}

// Subscribe returns a no-op unsubscribe function because the local Hub delivers locally.
func (b *InProcessBroker) Subscribe(context.Context, string, func(Frame)) (func(), error) {
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return nil, ErrBrokerClosed
	}
	return func() {}, nil
}

// AcquireLease acquires key for owner for ttl if unheld, expired, or already held by owner.
func (b *InProcessBroker) AcquireLease(_ context.Context, key, owner string, ttl time.Duration) (bool, error) {
	if key == "" || owner == "" {
		return false, errors.New("realtime: lease key and owner are required")
	}
	if ttl <= 0 {
		return false, errors.New("realtime: lease ttl must be positive")
	}
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false, ErrBrokerClosed
	}
	b.pruneExpiredLeasesLocked(now)
	if cur, ok := b.leases[key]; ok && now.Before(cur.expiresAt) && cur.owner != owner {
		return false, nil
	}
	b.leases[key] = inProcessLease{
		owner:     owner,
		expiresAt: now.Add(ttl),
	}
	return true, nil
}

// RenewLease extends an unexpired lease iff it is currently held by owner.
func (b *InProcessBroker) RenewLease(_ context.Context, key, owner string, ttl time.Duration) (bool, error) {
	if key == "" || owner == "" {
		return false, errors.New("realtime: lease key and owner are required")
	}
	if ttl <= 0 {
		return false, errors.New("realtime: lease ttl must be positive")
	}
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false, ErrBrokerClosed
	}
	cur, ok := b.leases[key]
	if !ok || !now.Before(cur.expiresAt) {
		delete(b.leases, key)
		return false, nil
	}
	if cur.owner != owner {
		return false, nil
	}
	b.leases[key] = inProcessLease{
		owner:     owner,
		expiresAt: now.Add(ttl),
	}
	return true, nil
}

// ReleaseLease releases key iff it is currently held by owner.
func (b *InProcessBroker) ReleaseLease(_ context.Context, key, owner string) error {
	if key == "" || owner == "" {
		return errors.New("realtime: lease key and owner are required")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrBrokerClosed
	}
	if cur, ok := b.leases[key]; ok && cur.owner == owner {
		delete(b.leases, key)
	}
	return nil
}

// AllowWatchNotify gates watched-page edit notifications per (pageID, userID) for cooldown.
func (b *InProcessBroker) AllowWatchNotify(_ context.Context, pageID, userID string, cooldown time.Duration) (bool, error) {
	if pageID == "" || userID == "" {
		return false, errors.New("realtime: pageID and userID are required")
	}
	if cooldown <= 0 {
		return true, nil
	}
	now := b.now()
	k := watchCooldownKey{pageID: pageID, userID: userID}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false, ErrBrokerClosed
	}
	if len(b.cooldown) > 1024 {
		for ck, exp := range b.cooldown {
			if !now.Before(exp) {
				delete(b.cooldown, ck)
			}
		}
	}
	if exp, ok := b.cooldown[k]; ok && now.Before(exp) {
		return false, nil
	}
	b.cooldown[k] = now.Add(cooldown)
	return true, nil
}

// ConsumeTicket atomically claims a single-use ticketID for ttl.
// Returns (true, nil) on first claim and (false, nil) if already claimed and unexpired.
func (b *InProcessBroker) ConsumeTicket(_ context.Context, ticketID string, ttl time.Duration) (bool, error) {
	if ticketID == "" {
		return false, errors.New("realtime: ticketID is required")
	}
	if ttl <= 0 {
		ttl = DefaultTicketTTL
	}
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false, ErrBrokerClosed
	}
	if len(b.tickets) > 1024 {
		for k, exp := range b.tickets {
			if !now.Before(exp) {
				delete(b.tickets, k)
			}
		}
	}
	if exp, ok := b.tickets[ticketID]; ok && now.Before(exp) {
		return false, nil
	}
	b.tickets[ticketID] = now.Add(ttl)
	return true, nil
}

func (b *InProcessBroker) pruneExpiredLeasesLocked(now time.Time) {
	if len(b.leases) <= 1024 {
		return
	}
	for k, v := range b.leases {
		if !now.Before(v.expiresAt) {
			delete(b.leases, k)
		}
	}
}

// Close marks the broker closed and clears in-memory state.
func (b *InProcessBroker) Close() error {
	b.mu.Lock()
	b.closed = true
	clear(b.leases)
	clear(b.cooldown)
	clear(b.tickets)
	b.mu.Unlock()
	return nil
}
