package browse

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Size states.
const (
	SizeCounting = "counting" // the count runs; Bytes and Files so far
	SizeDone     = "done"     // the whole folder was counted
	SizeCapped   = "capped"   // the count stopped at a cap: "more than" Bytes and Files
	SizeError    = "error"    // the folder could not be read
)

// Caps of one count (contracts §32): a count stops after MaxFiles files or
// MaxTime, whichever comes first, and says "more than".
const (
	MaxFiles = 1_000_000
	MaxTime  = 30 * time.Second
	// CacheFor is how long a finished count is reused: long enough for
	// one visit of a form (its page asks again for about a minute), short
	// enough that files added since show up the next time.
	CacheFor = 2 * time.Minute
	// MaxCounts is how many counts run at the same time.
	MaxCounts = 2
	// maxCached bounds the cache; the oldest finished entries go first.
	maxCached = 256
)

// Size is a folder's size, or as much of it as is known.
type Size struct {
	State string
	Bytes uint64
	Files uint64
	Err   string
}

// Sizer counts folders in the background, at most MaxCounts at a time,
// and keeps the results for CacheFor. The zero value is not usable: make
// one with NewSizer.
type Sizer struct {
	ctx   context.Context
	rules Rules
	spawn func(func())
	now   func() time.Time
	sem   chan struct{}
	// Caps, replaceable in tests.
	maxFiles uint64
	maxTime  time.Duration

	mu    sync.Mutex
	cache map[string]*count
}

type count struct {
	mu      sync.Mutex
	size    Size
	started time.Time
	ended   time.Time
}

// NewSizer returns a sizer whose counts stop when ctx ends. spawn starts
// a goroutine (the daemon's, so that it waits for them on shutdown); nil
// uses go.
func NewSizer(ctx context.Context, rules Rules, spawn func(func())) *Sizer {
	if spawn == nil {
		spawn = func(f func()) { go f() }
	}
	return &Sizer{ctx: ctx, rules: rules, spawn: spawn, now: time.Now, sem: make(chan struct{}, MaxCounts),
		maxFiles: MaxFiles, maxTime: MaxTime, cache: map[string]*count{}}
}

// Get returns what is known of p's size and starts a count when none is
// running or recent. p must pass Check; a path that does not is an
// error Size.
func (s *Sizer) Get(p string) Size {
	real, err := Check(p, s.rules)
	if err != nil {
		return Size{State: SizeError, Err: err.Error()}
	}
	now := s.now()
	s.mu.Lock()
	c := s.cache[real]
	if c != nil {
		c.mu.Lock()
		stale := !c.ended.IsZero() && now.Sub(c.ended) > CacheFor
		sz := c.size
		c.mu.Unlock()
		if !stale {
			s.mu.Unlock()
			return sz
		}
	}
	s.evictLocked()
	first := Size{State: SizeCounting}
	c = &count{size: first, started: now}
	s.cache[real] = c
	s.mu.Unlock()
	s.spawn(func() { s.run(real, c) })
	return first // not c.size: the count may already be writing it
}

// evictLocked drops finished entries, oldest first, while the cache is
// full.
func (s *Sizer) evictLocked() {
	for len(s.cache) >= maxCached {
		var oldK string
		var oldT time.Time
		for k, c := range s.cache {
			c.mu.Lock()
			ended := c.ended
			c.mu.Unlock()
			if !ended.IsZero() && (oldK == "" || ended.Before(oldT)) {
				oldK, oldT = k, ended
			}
		}
		if oldK == "" {
			return // all running: the cache grows by one, bounded by the callers
		}
		delete(s.cache, oldK)
	}
}

func (s *Sizer) run(root string, c *count) {
	select {
	case s.sem <- struct{}{}:
	case <-s.ctx.Done():
		c.finish(Size{State: SizeError, Err: "bwfd is stopping"}, s.now())
		return
	}
	defer func() { <-s.sem }()
	ctx, cancel := context.WithTimeout(s.ctx, s.maxTime)
	defer cancel()
	var last time.Time
	sz := Walk(ctx, root, s.rules, s.maxFiles, func(p Size) {
		// Publish the running total now and then.
		if now := time.Now(); now.Sub(last) > 200*time.Millisecond {
			last = now
			c.mu.Lock()
			c.size = p
			c.mu.Unlock()
		}
	})
	c.finish(sz, s.now())
}

func (c *count) finish(sz Size, now time.Time) {
	c.mu.Lock()
	c.size, c.ended = sz, now
	c.mu.Unlock()
}

// Walk counts the regular files under root and their bytes (as stored,
// the file size), without following symbolic links (a link counts as a
// file of no size, as restic saves it), leaving out bwf's data folder and
// system folders. It stops at maxFiles files or when ctx ends: the Size is
// then SizeCapped. Folders that cannot be read are skipped. progress, if
// not nil, gets the running total.
func Walk(ctx context.Context, root string, r Rules, maxFiles uint64, progress func(Size)) Size {
	fi, err := os.Lstat(root)
	if err != nil {
		return Size{State: SizeError, Err: err.Error()}
	}
	sz := Size{State: SizeCounting}
	if !fi.IsDir() {
		if fi.Mode().IsRegular() {
			sz.Bytes = uint64(fi.Size())
		}
		sz.Files = 1
		sz.State = SizeDone
		return sz
	}
	goos, dd := r.goos(), r.realDataDir()
	stack := []string{root}
	n := 0
	for len(stack) > 0 {
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		f, err := os.Open(dir)
		if err != nil {
			continue
		}
		for {
			if ctx.Err() != nil {
				f.Close()
				sz.State = SizeCapped
				return sz
			}
			des, err := f.ReadDir(256)
			for _, de := range des {
				child := filepath.Join(dir, de.Name())
				t := de.Type()
				switch {
				case t.IsDir():
					if !Inside(child, dd) && !IsSystem(goos, child) {
						stack = append(stack, child)
					}
					continue
				case t.IsRegular():
					if info, err := de.Info(); err == nil {
						sz.Bytes += uint64(info.Size())
					}
				}
				sz.Files++
				if sz.Files >= maxFiles {
					f.Close()
					sz.State = SizeCapped
					return sz
				}
			}
			if n++; progress != nil && n%16 == 0 {
				progress(sz)
			}
			if err != nil || len(des) == 0 {
				break
			}
		}
		f.Close()
	}
	sz.State = SizeDone
	return sz
}

// Sum adds sizes: done only when all are done; capped when one is (and
// none still counts); an error counts as nothing.
func Sum(sizes []Size) Size {
	out := Size{State: SizeDone}
	for _, s := range sizes {
		out.Bytes += s.Bytes
		out.Files += s.Files
		switch {
		case s.State == SizeCounting:
			out.State = SizeCounting
		case s.State == SizeCapped && out.State == SizeDone:
			out.State = SizeCapped
		}
	}
	return out
}
