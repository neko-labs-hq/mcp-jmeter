package distributed

import (
	"sync"
	"time"
)

// RateLimiter is a per-key token bucket used to bound how often a principal
// can call an endpoint (currently POST /jobs). It is process-local; a
// multi-replica coordinator would need a shared implementation.
type RateLimiter struct {
	mu      sync.Mutex
	rate    float64 // tokens refilled per second
	burst   float64
	buckets map[string]*bucket
	now     func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewRateLimiter allows burst requests immediately and then refills at
// perMinute/60 tokens per second per key. perMinute <= 0 disables limiting
// at the call site instead; keep it positive here.
func NewRateLimiter(perMinute int) *RateLimiter {
	if perMinute <= 0 {
		perMinute = 1
	}
	return &RateLimiter{
		rate:    float64(perMinute) / 60.0,
		burst:   float64(perMinute),
		buckets: map[string]*bucket{},
		now:     time.Now,
	}
}

// Allow consumes one token for key. It returns false when the bucket is
// empty.
func (l *RateLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[key]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
