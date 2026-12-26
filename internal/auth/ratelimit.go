package auth

import (
	"container/list"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
)

// RateLimitPolicy defines a token bucket limit.
type RateLimitPolicy struct {
	Name   string
	Limit  float64       // requests allowed per Window
	Window time.Duration // refill window
	Burst  int           // max bucket capacity
}

var (
	PolicyLogin              = RateLimitPolicy{Name: "login", Limit: 10, Window: time.Minute, Burst: 5}
	PolicySignup             = RateLimitPolicy{Name: "signup", Limit: 10, Window: time.Hour, Burst: 5}
	PolicyReset              = RateLimitPolicy{Name: "reset", Limit: 3, Window: time.Hour, Burst: 3}
	PolicyInvite             = RateLimitPolicy{Name: "invite", Limit: 50, Window: 24 * time.Hour, Burst: 10}
	PolicyUploads            = RateLimitPolicy{Name: "uploads", Limit: 20, Window: time.Minute, Burst: 5}
	PolicyReads              = RateLimitPolicy{Name: "reads", Limit: 300, Window: time.Minute, Burst: 60}
	PolicyMutations          = RateLimitPolicy{Name: "mutations", Limit: 120, Window: time.Minute, Burst: 30}
	PolicySearch             = RateLimitPolicy{Name: "search", Limit: 60, Window: time.Minute, Burst: 20}
	PolicyComment            = RateLimitPolicy{Name: "comment", Limit: 30, Window: time.Minute, Burst: 10}
	PolicyPublicPage         = RateLimitPolicy{Name: "public_page", Limit: 120, Window: time.Minute, Burst: 40}
	PolicyWorkspaceCreate    = RateLimitPolicy{Name: "workspace_create", Limit: 10, Window: time.Hour, Burst: 5}
	PolicySharePassword      = RateLimitPolicy{Name: "share_password", Limit: 10, Window: time.Minute, Burst: 5}
	PolicySharePasswordDaily = RateLimitPolicy{Name: "share_password_daily", Limit: 50, Window: 24 * time.Hour, Burst: 50}
	PolicyOAuthClient        = RateLimitPolicy{Name: "oauth_client", Limit: 10, Window: time.Minute, Burst: 5}
)

const (
	AccountLockoutThreshold = 10
	AccountLockoutWindow    = 15 * time.Minute
	AccountLockoutDuration  = 15 * time.Minute

	DefaultMaxRateLimitBuckets = 10000
	DefaultMaxLockoutEntries   = 10000
	MinBucketIdleTTL           = 15 * time.Minute
)

type tokenBucket struct {
	key        string
	tokens     float64
	lastRefill time.Time
	expiresAt  time.Time
	elem       *list.Element
}

type lockoutState struct {
	key         string
	failures    []time.Time
	lockedUntil time.Time
	lastSeen    time.Time
	elem        *list.Element
}

// RateLimiter is a bounded-memory (TTL + LRU) thread-safe in-memory token bucket rate limiter
// and account lockout tracker with an injectable clock.
type RateLimiter struct {
	mu          sync.Mutex
	nowFn       func() time.Time
	maxBuckets  int
	maxLockouts int
	buckets     map[string]*tokenBucket
	bucketLRU   *list.List
	lockouts    map[string]*lockoutState
	lockoutLRU  *list.List
}

// NewRateLimiter constructs a RateLimiter using nowFn (defaults to time.Now if nil).
func NewRateLimiter(nowFn func() time.Time) *RateLimiter {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &RateLimiter{
		nowFn:       nowFn,
		maxBuckets:  DefaultMaxRateLimitBuckets,
		maxLockouts: DefaultMaxLockoutEntries,
		buckets:     make(map[string]*tokenBucket),
		bucketLRU:   list.New(),
		lockouts:    make(map[string]*lockoutState),
		lockoutLRU:  list.New(),
	}
}

// SetMaxEntries sets the upper bound for tracked buckets and lockouts (primarily for testing).
func (rl *RateLimiter) SetMaxEntries(maxBuckets, maxLockouts int) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if maxBuckets > 0 {
		rl.maxBuckets = maxBuckets
	}
	if maxLockouts > 0 {
		rl.maxLockouts = maxLockouts
	}
}

// BucketCount returns the current number of tracked token buckets.
func (rl *RateLimiter) BucketCount() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.buckets)
}

func (rl *RateLimiter) evictBucketsLocked(now time.Time) {
	// Opportunistically sweep expired entries from the LRU tail.
	for i := 0; i < 8; i++ {
		tail := rl.bucketLRU.Back()
		if tail == nil {
			break
		}
		b := tail.Value.(*tokenBucket)
		if !now.Before(b.expiresAt) {
			rl.bucketLRU.Remove(tail)
			delete(rl.buckets, b.key)
		} else {
			break
		}
	}
	for len(rl.buckets) > rl.maxBuckets {
		tail := rl.bucketLRU.Back()
		if tail == nil {
			break
		}
		b := tail.Value.(*tokenBucket)
		rl.bucketLRU.Remove(tail)
		delete(rl.buckets, b.key)
	}
}

func (rl *RateLimiter) evictLockoutsLocked(now time.Time) {
	cutoff := now.Add(-AccountLockoutWindow - AccountLockoutDuration)
	for i := 0; i < 8; i++ {
		tail := rl.lockoutLRU.Back()
		if tail == nil {
			break
		}
		st := tail.Value.(*lockoutState)
		if st.lastSeen.Before(cutoff) && (st.lockedUntil.IsZero() || !now.Before(st.lockedUntil)) {
			rl.lockoutLRU.Remove(tail)
			delete(rl.lockouts, st.key)
		} else {
			break
		}
	}
	for len(rl.lockouts) > rl.maxLockouts {
		tail := rl.lockoutLRU.Back()
		if tail == nil {
			break
		}
		st := tail.Value.(*lockoutState)
		rl.lockoutLRU.Remove(tail)
		delete(rl.lockouts, st.key)
	}
}

// Allow checks and consumes 1 token for (policy, key).
// When rejected, allowed is false and retryAfter indicates how long until a token is available (>= 1s).
func (rl *RateLimiter) Allow(policy RateLimitPolicy, key string) (allowed bool, retryAfter time.Duration) {
	if policy.Burst <= 0 || policy.Limit <= 0 || policy.Window <= 0 {
		return true, 0
	}

	now := rl.nowFn()
	ratePerSec := policy.Limit / policy.Window.Seconds()
	bucketKey := policy.Name + ":" + key
	ttl := 2 * policy.Window
	if ttl < MinBucketIdleTTL {
		ttl = MinBucketIdleTTL
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()

	b, ok := rl.buckets[bucketKey]
	if !ok {
		b = &tokenBucket{
			key:        bucketKey,
			tokens:     float64(policy.Burst),
			lastRefill: now,
			expiresAt:  now.Add(ttl),
		}
		b.elem = rl.bucketLRU.PushFront(b)
		rl.buckets[bucketKey] = b
		rl.evictBucketsLocked(now)
	} else {
		elapsed := now.Sub(b.lastRefill).Seconds()
		if elapsed > 0 {
			b.tokens = math.Min(float64(policy.Burst), b.tokens+elapsed*ratePerSec)
			b.lastRefill = now
		}
		b.expiresAt = now.Add(ttl)
		rl.bucketLRU.MoveToFront(b.elem)
	}

	if b.tokens >= 1.0 {
		b.tokens -= 1.0
		return true, 0
	}

	needed := 1.0 - b.tokens
	waitSeconds := int(math.Ceil(needed / ratePerSec))
	if waitSeconds < 1 {
		waitSeconds = 1
	}
	return false, time.Duration(waitSeconds) * time.Second
}

// RecordLoginFailure records a failed login attempt for accountKey (typically normalized email).
// After 10 failures within 15 minutes, the account is locked for 15 minutes.
func (rl *RateLimiter) RecordLoginFailure(accountKey string) (locked bool, retryAfter time.Duration) {
	key := strings.ToLower(strings.TrimSpace(accountKey))
	now := rl.nowFn()

	rl.mu.Lock()
	defer rl.mu.Unlock()

	st, ok := rl.lockouts[key]
	if !ok {
		st = &lockoutState{key: key, lastSeen: now}
		st.elem = rl.lockoutLRU.PushFront(st)
		rl.lockouts[key] = st
		rl.evictLockoutsLocked(now)
	} else {
		st.lastSeen = now
		rl.lockoutLRU.MoveToFront(st.elem)
	}

	if !st.lockedUntil.IsZero() && now.Before(st.lockedUntil) {
		return true, ceilSeconds(st.lockedUntil.Sub(now))
	}
	if !st.lockedUntil.IsZero() && !now.Before(st.lockedUntil) {
		st.lockedUntil = time.Time{}
		st.failures = nil
	}

	cutoff := now.Add(-AccountLockoutWindow)
	kept := st.failures[:0]
	for _, ts := range st.failures {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	st.failures = kept

	if len(st.failures) >= AccountLockoutThreshold {
		st.lockedUntil = now.Add(AccountLockoutDuration)
		return true, AccountLockoutDuration
	}
	return false, 0
}

// IsAccountLocked reports whether accountKey is currently locked out and the remaining lockout duration.
func (rl *RateLimiter) IsAccountLocked(accountKey string) (bool, time.Duration) {
	key := strings.ToLower(strings.TrimSpace(accountKey))
	now := rl.nowFn()

	rl.mu.Lock()
	defer rl.mu.Unlock()

	st, ok := rl.lockouts[key]
	if !ok || st.lockedUntil.IsZero() {
		return false, 0
	}
	if !now.Before(st.lockedUntil) {
		st.lockedUntil = time.Time{}
		st.failures = nil
		return false, 0
	}
	return true, ceilSeconds(st.lockedUntil.Sub(now))
}

// ResetAccountFailures clears failure history and lockout state for accountKey.
func (rl *RateLimiter) ResetAccountFailures(accountKey string) {
	key := strings.ToLower(strings.TrimSpace(accountKey))
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if st, ok := rl.lockouts[key]; ok {
		if st.elem != nil {
			rl.lockoutLRU.Remove(st.elem)
		}
		delete(rl.lockouts, key)
	}
}

// FailureDelay returns the progressive delay (1s -> 30s) for consecutive login failures.
func FailureDelay(consecutiveFailures int) time.Duration {
	if consecutiveFailures <= 0 {
		return 0
	}
	secs := 1 << min(consecutiveFailures-1, 5)
	if secs > 30 {
		secs = 30
	}
	return time.Duration(secs) * time.Second
}

// Middleware enforces policy using keyFn(r), returning 429 Too Many Requests with Retry-After header when limited.
func (rl *RateLimiter) Middleware(policy RateLimitPolicy, keyFn func(*http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := "anonymous"
			if keyFn != nil {
				if k := keyFn(r); k != "" {
					key = k
				}
			}
			allowed, retryAfter := rl.Allow(policy, key)
			if !allowed {
				secs := int(math.Ceil(retryAfter.Seconds()))
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", fmt.Sprintf("%d", secs))
				http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func ceilSeconds(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	secs := int(math.Ceil(d.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return time.Duration(secs) * time.Second
}
