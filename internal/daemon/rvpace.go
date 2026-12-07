package daemon

// Pacing of the device links' rendezvous requests (contracts §25.4).
//
// Without the old limit of 32 devices a box may keep up to 1024 device
// links, each publishing and fetching its own slots on the rendezvous
// server. One token bucket, shared by every device link of the box,
// bounds what they send together: on average deviceRVRate requests a
// second, with bursts of deviceRVBurst (a start, a network change). A
// box with a few laptops never waits; a box with hundreds spreads its
// requests out instead of sending them all at once.

import (
	"context"
	"sync"
	"time"
)

const (
	deviceRVRate  = 2  // requests per second, on average
	deviceRVBurst = 20 // requests at once after a quiet spell
)

// tokenBucket is a plain token bucket: Wait takes one token, waiting for
// it when none is left. Its zero value is not usable; see newTokenBucket.
type tokenBucket struct {
	mu     sync.Mutex
	rate   float64 // tokens added per second
	burst  float64 // most tokens kept
	tokens float64
	last   time.Time // monotonic: when tokens was last brought up to date
	now    func() time.Time
}

func newTokenBucket(rate, burst float64) *tokenBucket {
	b := &tokenBucket{rate: rate, burst: burst, tokens: burst, now: time.Now}
	b.last = b.now()
	return b
}

// reserve takes one token and returns how long the caller must wait
// before using it (0 when one was there). A token may be taken ahead of
// time: the bucket then goes below zero and later callers wait longer.
func (b *tokenBucket) reserve() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
	b.last = now
	b.tokens--
	if b.tokens >= 0 {
		return 0
	}
	return time.Duration(-b.tokens / b.rate * float64(time.Second))
}

// Wait takes one token, waiting until it is due or ctx ends (then it
// returns ctx's error; the token is spent anyway, which only slows the
// others a little).
func (b *tokenBucket) Wait(ctx context.Context) error {
	w := b.reserve()
	if w <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(w)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
