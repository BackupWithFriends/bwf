package storage

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Status is what one repository looks like now, for the control API's
// GET /v1/status and the local status (plan §8.2, §10; contracts §18.1,
// §19.5.4). It only reads: nothing here changes the repository.
// UsedBytes and Files are this repository's own; QuotaBytes and MaxFiles
// are the area's, the same in every repository of a partner.
type Status struct {
	ID         string // DefaultRepoID or a set id
	UsedBytes  uint64 // charge of this repository's stored files
	QuotaBytes uint64 // the area's quota (the policy's)
	Files      int64  // this repository's stored files
	MaxFiles   int64  // the area's file allowance, MaxFiles(quota)
	// Initialized: the repository's config file exists (plan §8.2).
	Initialized bool
	// LastSnapshotAt is the modification time of the newest regular file
	// in snapshots/ (plan §8.2: no restic parsing); zero when there is none.
	LastSnapshotAt time.Time
	// AppendOnly: object deletes are refused outright. Always false since
	// deletes go to the hold (contracts §21.4.7), except under
	// Policy.RefuseDeletes (tests playing an older box).
	AppendOnly bool
	// HeldBytes and HeldFiles are this repository's files in the holding
	// area (they count against the area's quota; UsedBytes and Files are
	// the served files only). MovedBytes, MovedSnapshots and MovedKeys are
	// what moved into the hold within the burst window, and SnapshotFiles
	// the served files in snapshots/ (contracts §21.4.5, §21.7).
	HeldBytes      int64
	HeldFiles      int64
	MovedBytes     int64
	MovedSnapshots int64
	MovedKeys      int64
	SnapshotFiles  int64
	// WeekMovedBytes is what moved into the hold within the week window
	// (contracts §23.3.4).
	WeekMovedBytes int64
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
	files    int64     // regular files in it at that listing
	valid    bool
}

// AreaStatus is what a partner's whole area looks like now.
type AreaStatus struct {
	UsedBytes    uint64 // everything the partner stores here, held files included: what the quota limits
	Files        int64
	QuotaBytes   uint64
	MaxFiles     int64
	Repositories []Status // "default" first, then the sets by id
	// The holding area (contracts §21.4.5): held files of the served
	// repositories, the oldest held-since time, when the next held file
	// becomes due (zero: none, frozen or until approved), and what moved
	// into the hold within the burst window.
	HeldBytes      int64
	HeldFiles      int64
	OldestHeldAt   time.Time
	NextPurgeAt    time.Time
	MovedBytes     int64
	MovedSnapshots int64
	MovedKeys      int64
	WeekMovedBytes int64 // within the week window (contracts §23.3.4)
}

// Status returns the area's current status with every repository's. For
// each repository it stats the config file and the snapshots/ directory,
// and lists snapshots/ only when it changed (snapshotCache).
func (r *Repo) Status() AreaStatus {
	sv := r.cur.Load()
	used, files := r.ledger.usage()
	as := AreaStatus{
		UsedBytes:  uint64(max(used, 0)),
		Files:      max(files, 0),
		QuotaBytes: sv.policy.QuotaBytes,
		MaxFiles:   MaxFiles(sv.policy.QuotaBytes),
	}
	as.Repositories = append(as.Repositories, r.repoStatus(sv.policy, sv.def.sub))
	ids := make([]string, 0, len(sv.sets))
	for sid := range sv.sets {
		ids = append(ids, sid)
	}
	slices.Sort(ids)
	for _, sid := range ids {
		as.Repositories = append(as.Repositories, r.repoStatus(sv.policy, sv.sets[sid].sub))
	}
	for _, rs := range as.Repositories {
		as.HeldBytes += rs.HeldBytes
		as.HeldFiles += rs.HeldFiles
		as.MovedBytes += rs.MovedBytes
		as.MovedSnapshots += rs.MovedSnapshots
		as.MovedKeys += rs.MovedKeys
		as.WeekMovedBytes += rs.WeekMovedBytes
	}
	r.hold.statMu.Lock()
	as.OldestHeldAt, as.NextPurgeAt = r.hold.oldest, r.hold.next
	r.hold.statMu.Unlock()
	if as.HeldFiles == 0 {
		as.OldestHeldAt, as.NextPurgeAt = time.Time{}, time.Time{}
	}
	if rule := r.HoldRule(); !rule.purges() || rule.UntilApproved {
		as.NextPurgeAt = time.Time{}
	}
	return as
}

// repoStatus returns one repository's status.
func (r *Repo) repoStatus(p Policy, sub *subRepo) Status {
	used, files := r.ledger.repoUsage(sub.id)
	st := Status{
		ID:         sub.id,
		UsedBytes:  uint64(max(used, 0)),
		QuotaBytes: p.QuotaBytes,
		Files:      max(files, 0),
		MaxFiles:   MaxFiles(p.QuotaBytes),
		AppendOnly: p.RefuseDeletes || p.ReadOnly,
	}
	st.HeldBytes, st.HeldFiles = r.ledger.heldUsage(sub.id)
	st.HeldBytes, st.HeldFiles = max(st.HeldBytes, 0), max(st.HeldFiles, 0)
	st.MovedBytes, st.MovedSnapshots, st.MovedKeys = r.hold.burst.sum(sub.id, r.now(), r.window())
	st.WeekMovedBytes, _, _ = r.hold.week.sum(sub.id, r.now(), r.weekWindow())
	if fi, err := os.Stat(filepath.Join(sub.dir, "config")); err == nil && fi.Mode().IsRegular() {
		st.Initialized = true
	}
	st.LastSnapshotAt, st.SnapshotFiles = sub.snaps.newestIn(filepath.Join(sub.dir, "snapshots"), time.Now())
	return st
}

// newestIn returns the newest modification time of a regular file in dir
// (temporary upload files excluded) and how many there are, from the
// cache when dir has not changed since it was listed.
func (c *snapshotCache) newestIn(dir string, now time.Time) (time.Time, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fi, err := os.Stat(dir)
	if err != nil {
		// No snapshots/ (the repository is not initialised yet).
		c.valid = false
		return time.Time{}, 0
	}
	if c.valid && fi.ModTime().Equal(c.dirMod) && now.Sub(c.listedAt) < snapshotRecheck {
		return c.newest, c.files
	}
	newest, files, err := newestFile(dir)
	if err != nil {
		c.valid = false
		return time.Time{}, 0
	}
	c.dirMod, c.listedAt, c.newest, c.files, c.valid = fi.ModTime(), now, newest, files, true
	return newest, files
}

// newestFile lists dir (not recursively; restic keeps snapshots flat) and
// returns the newest modification time of its regular files and their
// number.
func newestFile(dir string) (time.Time, int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}, 0, err
	}
	var newest time.Time
	var n int64
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.Contains(e.Name(), uploadTempMarker) {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed since the listing
		}
		if err != nil {
			return time.Time{}, 0, err
		}
		n++
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	return newest.UTC(), n, nil
}
