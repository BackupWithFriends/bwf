package web

import (
	"container/list"
	"sync"
	"time"
)

// Rate limits for password and setup-token attempts (contracts §20.5):
// two token buckets, charged one token per attempt before anything is
// checked or hashed. Buckets refill by themselves, and "bwf web password"
// over the socket refills both.
//
// The global bucket is shared by every source, so attackers with a few
// addresses could keep it empty and refuse the owner's correct password
// for as long as they like. A source that signed in (or used the setup
// token) since bwfd started is "known" and is not held back by an empty
// global bucket, only by its own; strangers still share the global one
// (M6 review). The list is in memory and holds the last maxKnown sources.

const (
	sourceCapacity = 5
	sourceRefill   = 60 * time.Second
	globalCapacity = 20
	globalRefill   = 30 * time.Second
	maxSources     = 1024
	maxKnown       = 16
)

// bucket is a token bucket with whole tokens.
type bucket struct {
	tokens   int
	capacity int
	every    time.Duration
	last     time.Time // when the last token was credited
}

// refill credits the tokens earned since last.
func (b *bucket) refill(now time.Time) {
	if b.tokens >= b.capacity {
		b.last = now
		return
	}
	if n := int(now.Sub(b.last) / b.every); n > 0 {
		b.tokens = min(b.capacity, b.tokens+n)
		b.last = b.last.Add(time.Duration(n) * b.every)
		if b.tokens == b.capacity {
			b.last = now
		}
	}
}

// wait is how long until the next token.
func (b *bucket) wait(now time.Time) time.Duration {
	return max(b.last.Add(b.every).Sub(now), time.Second)
}

// limiter holds the global bucket and one bucket per source (the least
// recently used source is dropped beyond maxSources).
type limiter struct {
	mu      sync.Mutex
	now     func() time.Time
	global  bucket
	sources map[string]*list.Element // of *sourceBucket
	lru     *list.List               // front = most recently used
	known   []string                 // sources that signed in, most recent last
}

type sourceBucket struct {
	key string
	b   bucket
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{
		now:     now,
		global:  bucket{tokens: globalCapacity, capacity: globalCapacity, every: globalRefill, last: now()},
		sources: map[string]*list.Element{},
		lru:     list.New(),
	}
}

// source returns the bucket of key, creating it. The caller holds mu.
func (l *limiter) source(key string, now time.Time) *bucket {
	if e, ok := l.sources[key]; ok {
		l.lru.MoveToFront(e)
		return &e.Value.(*sourceBucket).b
	}
	if l.lru.Len() >= maxSources {
		old := l.lru.Back()
		l.lru.Remove(old)
		delete(l.sources, old.Value.(*sourceBucket).key)
	}
	sb := &sourceBucket{key: key, b: bucket{tokens: sourceCapacity, capacity: sourceCapacity, every: sourceRefill, last: now}}
	l.sources[key] = l.lru.PushFront(sb)
	return &sb.b
}

// take charges one attempt from key and the global bucket. When either is
// empty nothing is charged and it returns false and how long to wait.
func (l *limiter) take(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	src := l.source(key, now)
	src.refill(now)
	l.global.refill(now)
	if src.tokens == 0 {
		return false, src.wait(now)
	}
	known := l.isKnown(key)
	if l.global.tokens == 0 && !known {
		return false, l.global.wait(now)
	}
	if src.tokens == src.capacity {
		src.last = now
	}
	src.tokens--
	if l.global.tokens > 0 {
		if l.global.tokens == l.global.capacity {
			l.global.last = now
		}
		l.global.tokens--
	}
	return true, 0
}

// isKnown reports whether key signed in before. The caller holds mu.
func (l *limiter) isKnown(key string) bool {
	for _, k := range l.known {
		if k == key {
			return true
		}
	}
	return false
}

// succeeded refills key's bucket after a successful attempt and makes it
// a known source.
func (l *limiter) succeeded(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.sources[key]; ok {
		b := &e.Value.(*sourceBucket).b
		b.tokens, b.last = b.capacity, l.now()
	}
	for i, k := range l.known {
		if k == key {
			l.known = append(l.known[:i], l.known[i+1:]...)
			break
		}
	}
	l.known = append(l.known, key)
	if len(l.known) > maxKnown {
		l.known = l.known[1:]
	}
}

// refillAll refills every bucket ("bwf web password").
func (l *limiter) refillAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.global.tokens, l.global.last = l.global.capacity, now
	l.sources = map[string]*list.Element{}
	l.lru.Init()
}
