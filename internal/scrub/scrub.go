// Package scrub re-reads the restic objects a box stores for its partners
// and checks each against its name (contracts §19.11). A restic object's
// name is the SHA-256 of its content, so a file whose hash differs from
// its name is damaged (bit rot, a bad disk, a truncated write).
//
// Scrub only reports. A damaged or unreadable file stays exactly where
// it is: scrub adds no way to delete anything, so the storing box's
// append-only guarantee (plan §15.5) holds. The owner's mirror cannot
// replace such a file either (an upload over an existing object is
// refused), so the report tells the owner to run restic check.
//
// Reading is rate-limited box-wide (a token bucket shared by every pass),
// so that a scrub never competes seriously with backups for the disk.
package scrub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// DefaultRate is the box-wide read rate (provisional, contracts §19.11).
const DefaultRate = 8 << 20 // bytes per second

// DefaultInterval is the shortest time between two full passes over one
// partner's area (provisional).
const DefaultInterval = 30 * 24 * time.Hour

// chunk is how much is read at once.
const chunk = 256 << 10

// FileCost is charged to the rate limit for each file besides its bytes:
// opening and hashing a file costs about as much as reading a few KiB. The
// limiter is charged with the bytes actually read, so a partner cannot
// slow every pass of the box (and with it every other partner's scrub)
// with a great many tiny files.
const FileCost = 4 << 10

// objectTypes are the directories whose files are restic objects named by
// their hash. locks/ (deletable, short-lived) and config (named "config")
// are not checked.
var objectTypes = []string{"keys", "snapshots", "index", "data"}

// Repo is one repository to scrub.
type Repo struct {
	ID  string // "default" or a set id
	Dir string
}

// Result is what one pass found in one repository.
type Result struct {
	ID      string
	Checked int // object files read to the end
	// Corrupt counts damaged files (hash differs from the name) and files
	// that could not be read; CorruptFiles lists them (relative paths).
	Corrupt      int
	CorruptFiles []string
	Bytes        int64
}

// Pass reads every object of every repository, rate-limited by lim, and
// returns one result per repository in the order given. It stops when ctx
// ends (a pass is never resumed: the next one starts again from the
// beginning). Files that vanish during the pass are skipped.
func Pass(ctx context.Context, repos []Repo, lim *Limiter) ([]Result, error) {
	out := make([]Result, 0, len(repos))
	buf := make([]byte, chunk)
	for _, r := range repos {
		res := Result{ID: r.ID}
		for _, typ := range objectTypes {
			files, err := listObjects(filepath.Join(r.Dir, typ), typ == "data")
			if err != nil {
				return out, err
			}
			for _, rel := range files {
				if err := ctx.Err(); err != nil {
					return out, err
				}
				path := filepath.Join(r.Dir, typ, rel)
				ok, n, err := check(ctx, path, filepath.Base(rel), lim, buf)
				res.Bytes += n
				switch {
				case errors.Is(err, fs.ErrNotExist):
					continue // removed meanwhile (a lock, or a prune window)
				case ctx.Err() != nil:
					return out, ctx.Err()
				case err != nil || !ok:
					res.Corrupt++
					res.CorruptFiles = append(res.CorruptFiles, filepath.ToSlash(filepath.Join(typ, rel)))
				}
				res.Checked++
			}
		}
		out = append(out, res)
	}
	return out, nil
}

// listObjects returns the object files of one type directory (relative to
// it), sorted. For data/, the files in its two-hex-digit subdirectories.
// Names that are not 64 lowercase hex characters (temporary upload files
// and the like) are skipped. A missing directory is empty.
func listObjects(dir string, nested bool) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		switch {
		case nested && e.IsDir():
			sub, err := listObjects(filepath.Join(dir, e.Name()), false)
			if err != nil {
				return nil, err
			}
			for _, s := range sub {
				out = append(out, filepath.Join(e.Name(), s))
			}
		case !nested && e.Type().IsRegular() && validName(e.Name()):
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

func validName(n string) bool {
	if len(n) != 64 {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// check reads one file through the limiter and reports whether its
// SHA-256 is name.
func check(ctx context.Context, path, name string, lim *Limiter, buf []byte) (bool, int64, error) {
	if err := lim.Wait(ctx, FileCost); err != nil {
		return false, 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return false, 0, err
	}
	defer f.Close()
	h := sha256.New()
	var total int64
	for {
		n, err := f.Read(buf)
		h.Write(buf[:n])
		total += int64(n)
		if n > 0 {
			// Charge what was read (at most one chunk).
			if werr := lim.Wait(ctx, n); werr != nil {
				return false, total, werr
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, total, err
		}
	}
	return hex.EncodeToString(h.Sum(nil)) == name, total, nil
}

// Limiter is a token bucket of bytes per second, shared by every pass of
// the box. The bucket holds at most one second's worth (at least one
// chunk), so a pass cannot save up for a burst.
type Limiter struct {
	mu     sync.Mutex
	rate   float64 // bytes per second; <= 0: unlimited
	tokens float64
	last   time.Time
	now    func() time.Time
}

// NewLimiter returns a limiter for rate bytes per second (<= 0:
// unlimited).
func NewLimiter(rate int64) *Limiter {
	return &Limiter{rate: float64(rate), now: time.Now}
}

// SetRate changes the rate (tests).
func (l *Limiter) SetRate(rate int64) {
	l.mu.Lock()
	l.rate = float64(rate)
	l.mu.Unlock()
}

// Wait blocks until n bytes may be read, or ctx ends.
func (l *Limiter) Wait(ctx context.Context, n int) error {
	for {
		l.mu.Lock()
		if l.rate <= 0 {
			l.mu.Unlock()
			return ctx.Err()
		}
		now := l.now()
		if l.last.IsZero() {
			l.last = now
		}
		burst := max(l.rate, float64(chunk))
		l.tokens = min(burst, l.tokens+now.Sub(l.last).Seconds()*l.rate)
		l.last = now
		need := float64(n)
		if need > burst {
			need = burst
		}
		if l.tokens >= need {
			l.tokens -= need
			l.mu.Unlock()
			return ctx.Err()
		}
		wait := time.Duration((need - l.tokens) / l.rate * float64(time.Second))
		l.mu.Unlock()
		t := time.NewTimer(max(wait, time.Millisecond))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}
