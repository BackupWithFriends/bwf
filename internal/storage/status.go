package storage

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Status is what a repository looks like now, for the control API's
// GET /v1/status and the local status (plan §8.2, §10; contracts §18.1).
// It only reads: nothing here changes the repository.
type Status struct {
	UsedBytes  uint64 // charge of the stored files (UsedBytes)
	QuotaBytes uint64 // the policy's quota
	Files      int64  // stored files
	MaxFiles   int64  // the file allowance, MaxFiles(quota)
	// Initialized: the repository's config file exists (plan §8.2).
	Initialized bool
	// LastSnapshotAt is the modification time of the newest regular file
	// in snapshots/ (plan §8.2: no restic parsing); zero when there is none.
	LastSnapshotAt time.Time
	AppendOnly     bool
}

// snapshotRecheck bounds how long a cached snapshot time is trusted when
// the snapshots/ directory's own modification time has not changed (file
// systems with coarse directory timestamps).
const snapshotRecheck = time.Minute

// snapshotCache remembers the newest snapshot time, so that status calls
// (every alert check, every partner's poll, every "bwf status") do not list
// snapshots/ each time. The listing is repeated only when the directory's
// own modification time changed (a file was added, renamed in or
// removed), or after snapshotRecheck.
type snapshotCache struct {
	mu       sync.Mutex
	dirMod   time.Time // snapshots/ mtime at the last listing
	listedAt time.Time // monotonic: when it was listed
	newest   time.Time // result of that listing
	valid    bool
}

// Status returns the repository's current status. It stats the config
// file and the snapshots/ directory, and lists snapshots/ only when it
// changed (snapshotCache).
func (r *Repo) Status() Status {
	used, files := r.ledger.usage()
	p := r.Policy()
	st := Status{
		UsedBytes:  uint64(max(used, 0)),
		QuotaBytes: p.QuotaBytes,
		Files:      max(files, 0),
		MaxFiles:   MaxFiles(p.QuotaBytes),
		AppendOnly: p.AppendOnly,
	}
	if fi, err := os.Stat(filepath.Join(r.dir, "config")); err == nil && fi.Mode().IsRegular() {
		st.Initialized = true
	}
	st.LastSnapshotAt = r.snaps.newestIn(filepath.Join(r.dir, "snapshots"), time.Now())
	return st
}

// newestIn returns the newest modification time of a regular file in dir
// (temporary upload files excluded), from the cache when dir has not
// changed since it was listed.
func (c *snapshotCache) newestIn(dir string, now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	fi, err := os.Stat(dir)
	if err != nil {
		// No snapshots/ (the repository is not initialised yet).
		c.valid = false
		return time.Time{}
	}
	if c.valid && fi.ModTime().Equal(c.dirMod) && now.Sub(c.listedAt) < snapshotRecheck {
		return c.newest
	}
	newest, err := newestFile(dir)
	if err != nil {
		c.valid = false
		return time.Time{}
	}
	c.dirMod, c.listedAt, c.newest, c.valid = fi.ModTime(), now, newest, true
	return newest
}

// newestFile lists dir (not recursively; restic keeps snapshots flat) and
// returns the newest modification time of its regular files.
func newestFile(dir string) (time.Time, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}, err
	}
	var newest time.Time
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.Contains(e.Name(), uploadTempMarker) {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed since the listing
		}
		if err != nil {
			return time.Time{}, err
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	return newest.UTC(), nil
}
