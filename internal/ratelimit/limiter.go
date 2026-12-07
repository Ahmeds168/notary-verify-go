// Package ratelimit is a per-key token-bucket limiter (one bucket per client IP).
package ratelimit

import (
	"sync"
	"time"
)

type bucket struct {
	tokens float64
	last   time.Time
}

// Limiter allows `rate` requests per second per key, with bursts up to `burst`.
type Limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	rate    float64
	burst   float64
	now     func() time.Time
}

// New returns a limiter.
func New(ratePerSec float64, burst int) *Limiter {
	return &Limiter{buckets: map[string]*bucket{}, rate: ratePerSec, burst: float64(burst), now: time.Now}
}

// Allow reports whether one more request from key may proceed now.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// Cleanup forgets keys that have been idle long enough to have a full bucket,
// so the map doesn't grow forever. Call it periodically.
func (l *Limiter) Cleanup() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	idle := time.Duration(l.burst/l.rate*float64(time.Second)) + time.Second
	now, n := l.now(), 0
	for k, b := range l.buckets {
		if now.Sub(b.last) > idle {
			delete(l.buckets, k)
			n++
		}
	}
	return n
}
