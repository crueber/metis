package auth

import (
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
	PolicyLogin     = RateLimitPolicy{Name: "login", Limit: 10, Window: time.Minute, Burst: 5}
	PolicyReset     = RateLimitPolicy{Name: "reset", Limit: 3, Window: time.Hour, Burst: 3}
	PolicyInvite    = RateLimitPolicy{Name: "invite", Limit: 50, Window: 24 * time.Hour, Burst: 10}
	PolicyUploads   = RateLimitPolicy{Name: "uploads", Limit: 20, Window: time.Minute, Burst: 5}
	PolicyReads     = RateLimitPolicy{Name: "reads", Limit: 300, Window: time.Minute, Burst: 60}
	PolicyMutations = RateLimitPolicy{Name: "mutations", Limit: 120, Window: time.Minute, Burst: 30}
	PolicySearch    = RateLimitPolicy{Name: "search", Limit: 60, Window: time.Minute, Burst: 20}
)

const (
	AccountLockoutThreshold = 10
	AccountLockoutWindow    = 15 * time.Minute
	AccountLockoutDuration  = 15 * time.Minute
)

type tokenBucket struct {
	tokens     float64
	lastRefill time.Time
}

type lockoutState struct {
	failures    []time.Time
	lockedUntil time.Time
}

// RateLimiter is a thread-safe in-memory token bucket rate limiter and account lockout tracker
// with an injectable clock.
type RateLimiter struct {
	mu       sync.Mutex
	nowFn    func() time.Time
	buckets  map[string]*tokenBucket
	lockouts map[string]*lockoutState
}

// NewRateLimiter constructs a RateLimiter using nowFn (defaults to time.Now if nil).
func NewRateLimiter(nowFn func() time.Time) *RateLimiter {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &RateLimiter{
		nowFn:    nowFn,
		buckets:  make(map[string]*tokenBucket),
		lockouts: make(map[string]*lockoutState),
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

	rl.mu.Lock()
	defer rl.mu.Unlock()

	b, ok := rl.buckets[bucketKey]
	if !ok {
		b = &tokenBucket{
			tokens:     float64(policy.Burst),
			lastRefill: now,
		}
		rl.buckets[bucketKey] = b
	} else {
		elapsed := now.Sub(b.lastRefill).Seconds()
		if elapsed > 0 {
			b.tokens = math.Min(float64(policy.Burst), b.tokens+elapsed*ratePerSec)
			b.lastRefill = now
		}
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
		st = &lockoutState{}
		rl.lockouts[key] = st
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
	delete(rl.lockouts, key)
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
