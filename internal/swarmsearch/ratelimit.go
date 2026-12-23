package swarmsearch

import (
	"sync"
	"time"
)

// RateLimit configures the per-peer inbound-query token bucket. Zero
// QueriesPerSecond OR zero Burst disables limiting (always allow).
type RateLimit struct {
	QueriesPerSecond float64
	Burst            int
}

// DefaultRateLimit is 5 queries/sec, burst 10.
func DefaultRateLimit() RateLimit { return RateLimit{QueriesPerSecond: 5.0, Burst: 10} }

type bucket struct {
	tokens float64
	last   time.Time
}

// rateLimiter is a per-peer token bucket, keyed by address. Buckets are lazily
// created full (tokens = Burst).
type rateLimiter struct {
	mu      sync.Mutex
	now     func() time.Time // injectable for tests
	cfg     RateLimit
	buckets map[string]*bucket
}

func newRateLimiter(cfg RateLimit) *rateLimiter {
	return &rateLimiter{now: time.Now, cfg: cfg, buckets: make(map[string]*bucket)}
}

// Allow consumes one token for addr, returning whether the query is admitted.
// A disabled limiter (zero qps or burst) always allows.
func (r *rateLimiter) Allow(addr string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cfg.QueriesPerSecond <= 0 || r.cfg.Burst <= 0 {
		return true
	}
	now := r.now()
	b := r.buckets[addr]
	if b == nil {
		// Lazily created FULL so a fresh peer gets its whole burst.
		if len(r.buckets) >= maxLimiterBuckets {
			r.pruneIdleLocked(now)
		}
		b = &bucket{tokens: float64(r.cfg.Burst), last: now}
		r.buckets[addr] = b
	} else {
		elapsed := now.Sub(b.last).Seconds()
		if elapsed > 0 {
			b.tokens += elapsed * r.cfg.QueriesPerSecond
			if b.tokens > float64(r.cfg.Burst) {
				b.tokens = float64(r.cfg.Burst)
			}
			b.last = now
		}
	}
	if b.tokens >= 1.0 {
		b.tokens -= 1.0
		return true
	}
	return false
}

// maxLimiterBuckets bounds the bucket map (keys are remote addresses).
const maxLimiterBuckets = 16384

// pruneIdleLocked drops buckets that have refilled completely: forgetting them
// is lossless, since a fresh bucket starts full too.
func (r *rateLimiter) pruneIdleLocked(now time.Time) {
	for a, b := range r.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*r.cfg.QueriesPerSecond >= float64(r.cfg.Burst) {
			delete(r.buckets, a)
		}
	}
}

// setConfig swaps the limiter config, keeping existing buckets.
func (r *rateLimiter) setConfig(cfg RateLimit) {
	r.mu.Lock()
	r.cfg = cfg
	r.mu.Unlock()
}

// forget drops a peer's bucket on disconnect.
func (r *rateLimiter) forget(addr string) {
	r.mu.Lock()
	delete(r.buckets, addr)
	r.mu.Unlock()
}

// Inbound limits for frames our own code sends at most rarely, so honest
// SwartzNet peers stay far below them:
//   - peer_announce: exactly one per connection (plus a re-announce on a
//     capability change, which the spec says SHOULD be rate-limited).
//   - sn_peers: one per newly gossip-capable peer joining, per recipient.
const (
	announceBurst         = 4
	announceRefillEvery   = 15 * time.Second
	snPeersBurst          = 10
	snPeersRefillEvery    = 2 * time.Second
	seenDialCap           = 4096
	seenDialTTL           = 10 * time.Minute
	maxSyncSessionsGlobal = 16
)

// syncBeginPerIPLimit: sync_begin is the expensive verb; 0.5/s, burst 8 per IP.
var syncBeginPerIPLimit = RateLimit{QueriesPerSecond: 0.5, Burst: 8}

// tokenBucket is a tiny bucket for per-peer frame limits. The zero value is
// "not started": the first allow() fills it to burst.
type tokenBucket struct {
	tokens  float64
	last    time.Time
	started bool
}

func (b *tokenBucket) allow(now time.Time, burst int, refillEvery time.Duration) bool {
	if !b.started {
		b.started, b.tokens, b.last = true, float64(burst), now
	} else if d := now.Sub(b.last); d > 0 {
		b.tokens += float64(d) / float64(refillEvery)
		if b.tokens > float64(burst) {
			b.tokens = float64(burst)
		}
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true
	}
	return false
}
