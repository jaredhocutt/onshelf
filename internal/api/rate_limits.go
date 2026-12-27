package api

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

const endpointMaxTracked = 4096

type rateClass uint8

const (
	rateClassImport rateClass = iota
	rateClassMetadata
	rateClassDiscover
	rateClassLLM
	rateClassCount
)

type ratePolicy struct {
	window         time.Duration
	userLimit      int
	householdLimit int
	message        string
}

var ratePolicies = [rateClassCount]ratePolicy{
	rateClassImport: {
		window:         15 * time.Minute,
		userLimit:      10,
		householdLimit: 20,
		message:        "Too many import requests. Please wait a few minutes and try again.",
	},
	rateClassMetadata: {
		window:         time.Minute,
		userLimit:      60,
		householdLimit: 120,
		message:        "Too many metadata lookup or enrichment requests. Please wait a moment and try again.",
	},
	rateClassDiscover: {
		window:         15 * time.Minute,
		userLimit:      6,
		householdLimit: 15,
		message:        "Too many Discover refresh requests. Please wait a few minutes and try again.",
	},
	rateClassLLM: {
		window:         15 * time.Minute,
		userLimit:      20,
		householdLimit: 40,
		message:        "Too many AI extraction or indexing requests. Please wait a few minutes and try again.",
	},
}

type rateWindow struct {
	count int
	reset time.Time
}

func (w rateWindow) retryAfter(limit int, now time.Time) time.Duration {
	if !w.reset.After(now) || w.count < limit {
		return 0
	}
	return w.reset.Sub(now)
}

func (w rateWindow) consume(window time.Duration, now time.Time) rateWindow {
	if !w.reset.After(now) {
		return rateWindow{count: 1, reset: now.Add(window)}
	}
	w.count++
	return w
}

type classBucket struct {
	policy     ratePolicy
	maxTracked int
	household  rateWindow
	users      map[string]rateWindow
}

func newClassBucket(policy ratePolicy, maxTracked int) classBucket {
	return classBucket{
		policy:     policy,
		maxTracked: maxTracked,
		users:      make(map[string]rateWindow),
	}
}

func (b *classBucket) allow(userID string, now time.Time) time.Duration {
	userWait := b.users[userID].retryAfter(b.policy.userLimit, now)
	houseWait := b.household.retryAfter(b.policy.householdLimit, now)
	if wait := max(userWait, houseWait); wait > 0 {
		return wait
	}
	if _, exists := b.users[userID]; !exists {
		b.makeRoom(now)
	}
	b.users[userID] = b.users[userID].consume(b.policy.window, now)
	b.household = b.household.consume(b.policy.window, now)
	return 0
}

// makeRoom keeps tracked user keys bounded: it deletes expired entries first
// and, if still at capacity, evicts the live entry closest to reset.
// The household bucket lives outside the map so user churn cannot evict it.
func (b *classBucket) makeRoom(now time.Time) {
	if len(b.users) < b.maxTracked {
		return
	}
	var oldest string
	var oldestReset time.Time
	for id, win := range b.users {
		if !win.reset.After(now) {
			delete(b.users, id)
		} else if oldest == "" || win.reset.Before(oldestReset) {
			oldest, oldestReset = id, win.reset
		}
	}
	if len(b.users) >= b.maxTracked && oldest != "" {
		delete(b.users, oldest)
	}
}

// endpointLimiter enforces per-user and household-wide fixed-window rate limits
// per cost class on a single Server instance.
type endpointLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	buckets [rateClassCount]classBucket
}

func newEndpointLimiter() *endpointLimiter {
	l := &endpointLimiter{now: time.Now}
	for i, p := range ratePolicies {
		l.buckets[i] = newClassBucket(p, endpointMaxTracked)
	}
	return l
}

// allow atomically checks both per-user and household budgets before consuming
// either. It returns 0 when admitted, or the duration until retry when limited.
func (l *endpointLimiter) allow(class rateClass, userID string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buckets[class].allow(userID, l.now())
}

func (s *Server) rateLimit(class rateClass, next http.HandlerFunc) http.HandlerFunc {
	policy := ratePolicies[class]
	return func(w http.ResponseWriter, r *http.Request) {
		u := currentUser(r)
		if u == nil {
			writeErr(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if wait := s.rateLimits.allow(class, u.ID); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
			writeErr(w, http.StatusTooManyRequests, policy.message)
			return
		}
		next(w, r)
	}
}

func retryAfterSeconds(wait time.Duration) int {
	return max(1, int((wait+time.Second-1)/time.Second))
}
