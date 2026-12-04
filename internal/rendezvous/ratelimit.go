package rendezvous

import (
	"math"
	"net/netip"
	"sync"
	"time"
)

// clientKey returns the rate-limiting key for a client address: the IPv4
// address itself, or for IPv6 the /64 prefix it belongs to (a home or a
// small server usually gets a whole /64, so per-address limits would be
// trivial to evade). IPv4-mapped IPv6 addresses count as IPv4. Zones are
// dropped. An invalid address maps to the zero Addr, which is one shared
// key.
func clientKey(a netip.Addr) netip.Addr {
	a = a.Unmap().WithZone("")
	if !a.IsValid() || a.Is4() {
		return a
	}
	return netip.PrefixFrom(a, 64).Masked().Addr()
}

// quotaKey returns the key for the coarser per-network limits (stored
// bytes, parked long polls): the IPv4 address itself, or for IPv6 the /48
// it belongs to. A site or a small provider customer is often given a
// whole /48, so counting /64s alone would let one network fill the store.
func quotaKey(a netip.Addr) netip.Addr {
	a = a.Unmap().WithZone("")
	if !a.IsValid() || a.Is4() {
		return a
	}
	return netip.PrefixFrom(a, 48).Masked().Addr()
}

// bucket is one client's token bucket.
type bucket struct {
	tokens float64
	last   time.Time // when tokens was last brought up to date
}

// limiter is a token-bucket rate limiter per client key (contracts §6.7).
// Buckets are refilled lazily from the elapsed time on each request, so no
// timers are needed. A nil *limiter allows everything.
//
// The number of tracked keys is capped. When the table is full, a new key
// first triggers an eviction of buckets that have refilled completely (at
// most once a second); if it is still full, the key shares one overflow
// bucket that is overflowFactor times larger and faster than a normal
// one. That fails open, but bounded: an attacker who fills the table (for
// example with spoofed UDP source addresses, or with many IPv6 /64s) can
// slow new clients down, but cannot lock them out, and the total rate the
// server answers stays bounded.
type limiter struct {
	rate  float64 // tokens per second
	burst float64 // bucket size
	max   int     // most buckets tracked at once
	now   func() time.Time

	mu        sync.Mutex
	buckets   map[netip.Addr]*bucket
	overflow  bucket    // shared by new keys while the table is full
	lastEvict time.Time // when evictLocked last scanned the table
}

// overflowFactor sizes the overflow bucket relative to a normal one.
const overflowFactor = 100

// evictEvery is the shortest time between two eviction scans of a full
// table, so that a flood of new keys cannot make every request scan it.
const evictEvery = time.Second

// newLimiter returns a limiter, or nil (no limit) if rate < 0.
func newLimiter(rate float64, burst, maxClients int, now func() time.Time) *limiter {
	if rate < 0 {
		return nil
	}
	l := &limiter{
		rate:    rate,
		burst:   float64(burst),
		max:     maxClients,
		now:     now,
		buckets: make(map[netip.Addr]*bucket),
	}
	l.overflow = bucket{tokens: l.burst * overflowFactor, last: now()}
	return l
}

// zeroRateRetry is the Retry-After given when the rate is 0 (tests).
const zeroRateRetry = 60 * time.Second

// allow takes one token from key's bucket. If none is available it returns
// false and how long until one is.
func (l *limiter) allow(key netip.Addr) (ok bool, retryAfter time.Duration) {
	if l == nil {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	rate, burst := l.rate, l.burst
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= l.max {
			l.evictLocked(now)
		}
		if len(l.buckets) < l.max {
			b = &bucket{tokens: l.burst, last: now}
			l.buckets[key] = b
		} else {
			b = &l.overflow
			rate, burst = l.rate*overflowFactor, l.burst*overflowFactor
		}
	}
	refill(b, now, rate, burst)
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	if rate == 0 {
		return false, zeroRateRetry
	}
	wait := (1 - b.tokens) / rate
	return false, time.Duration(math.Ceil(wait)) * time.Second
}

// refill brings b's tokens up to date at now. Time going backwards (a fake
// or adjusted clock) adds nothing.
func refill(b *bucket, now time.Time, rate, burst float64) {
	if elapsed := now.Sub(b.last); elapsed > 0 {
		b.tokens = math.Min(burst, b.tokens+elapsed.Seconds()*rate)
	}
	b.last = now
}

// evictLocked forgets buckets that have refilled completely. They behave
// exactly like a new bucket, so dropping them changes nothing but memory
// use. It scans at most once per evictEvery.
func (l *limiter) evictLocked(now time.Time) {
	if !l.lastEvict.IsZero() && now.Sub(l.lastEvict) < evictEvery && now.Sub(l.lastEvict) >= 0 {
		return
	}
	l.lastEvict = now
	for k, b := range l.buckets {
		refill(b, now, l.rate, l.burst)
		if b.tokens >= l.burst {
			delete(l.buckets, k)
		}
	}
}

// sweep forgets every bucket that has refilled completely. The
// housekeeping goroutine calls it once a minute.
func (l *limiter) sweep() {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lastEvict = time.Time{}
	l.evictLocked(now)
}

// size returns the number of tracked buckets (for tests and stats).
func (l *limiter) size() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}
