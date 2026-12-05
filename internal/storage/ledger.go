package storage

// Disk accounting and the quota (plan §8.1, §9.3, contracts §17.2).
//
// bwf keeps its own count rather than using rest-server's quota manager.
// That manager counts each file's apparent size (a 3-byte file costs 3
// bytes, though the disk spends a block and an inode on it), cannot
// reserve the size of an upload before it starts (so concurrent uploads
// near the quota fail half-way with a 500 instead of a clean 507), and
// cannot be set to a measured value (so a rescan can only add a racy
// difference). The ledger below does all three.

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// AllocUnit is the allocation unit every stored file is charged in: a
// file's size rounded up to whole units, and at least one unit even when
// it is empty. 4 KiB is the block size of ext4, xfs, btrfs and APFS by
// default. It stops a partner from filling the disk far beyond its quota
// with many tiny files.
const AllocUnit = 4096

// The file allowance: a partner may keep at most
// max(minFileAllowance, quota/fileAllowanceBytes) files in its repository.
// Charging whole allocation units bounds the blocks a partner can use, but
// not the inodes: ext4 creates one inode per 16 KiB of disk by default, so
// a partner with a large quota could otherwise exhaust them with 4 KiB
// files. restic's own files are mostly packs of several MiB; 100 000 files
// is years of frequent backups for a small repository.
const (
	fileAllowanceBytes = 64 << 10
	minFileAllowance   = 100_000
)

// maxQuota is the largest quota a repository accepts; it keeps the
// ledger's arithmetic far from overflowing.
const maxQuota = 1 << 62

// Charge returns what a file of size bytes counts against a quota: its
// size rounded up to whole allocation units, at least one unit.
func Charge(size int64) int64 {
	if size <= 0 {
		return AllocUnit
	}
	if size > maxQuota {
		return maxQuota // more than any quota; avoids overflow below
	}
	return (size + AllocUnit - 1) / AllocUnit * AllocUnit
}

// MaxFiles returns how many files a repository with quota bytes may hold.
func MaxFiles(quota uint64) int64 {
	return max(minFileAllowance, int64(min(quota, maxQuota)/fileAllowanceBytes))
}

// count is the charge and number of some stored files.
type count struct {
	used  int64 // charge (Charge) of the files
	files int64
}

// areaCount is what a walk of an area found: the total, which the quota
// limits, and each repository's own part of it. Files under sets/ that
// belong to no served set count in the total only.
type areaCount struct {
	total count
	repos map[string]count // by repository id: DefaultRepoID and the served sets
}

// ledger is one area's running count: one partner's files on this box,
// over all its repositories (contracts §19.5.4). Stored files are counted
// when their upload has completed (committed); an upload in progress holds
// a reservation for its declared size instead, taken before anything is
// written and released when the request ends. A write is accepted only if
// its reservation fits the area's quota and file allowance, so they can
// never be overrun, not even by concurrent uploads to several
// repositories. Besides the total, the ledger keeps a sub-count per
// repository, for the status report; reservations are area-wide.
type ledger struct {
	mu       sync.Mutex
	quota    int64 // bytes; 0 means nothing may be stored
	maxFiles int64

	total count             // the committed files of the whole area
	repos map[string]*count // each repository's part; keys only from init and addRepo

	resBytes int64 // reservations of uploads in progress
	resFiles int64

	// gen changes with every commit and removal. Rescan uses it to tell
	// whether the area changed while it walked (see Repo.Rescan).
	gen uint64
}

// init sets the quota and the measured counts. The repositories in c are
// the ones the ledger keeps sub-counts for; the default repository always
// has one.
func (l *ledger) init(quota uint64, c areaCount) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.quota = int64(min(quota, maxQuota))
	l.maxFiles = MaxFiles(quota)
	l.total = c.total
	l.repos = map[string]*count{DefaultRepoID: {}}
	for id, rc := range c.repos {
		v := rc
		l.repos[id] = &v
	}
}

// addRepo starts a sub-count for a new repository (a set the partner just
// created). It holds no files yet.
func (l *ledger) addRepo(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.repos[id] == nil {
		l.repos[id] = &count{}
	}
}

// reserve reserves room for one file whose charge is charge. It reports
// false, reserving nothing, when the file does not fit in the quota or the
// file allowance.
func (l *ledger) reserve(charge int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.quota == 0 || charge > l.quota-l.total.used-l.resBytes || l.total.files+l.resFiles >= l.maxFiles {
		return false
	}
	l.resBytes += charge
	l.resFiles++
	return true
}

// release gives back a reservation made by reserve.
func (l *ledger) release(charge int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.resBytes -= charge
	l.resFiles--
}

// commit counts a file that is now stored in repository repo. It is
// called while the upload's reservation is still held, so for a moment the
// file counts twice: the safe direction.
func (l *ledger) commit(repo string, charge int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total.used += charge
	l.total.files++
	if c := l.repos[repo]; c != nil {
		c.used += charge
		c.files++
	}
	l.gen++
}

// remove stops counting a file of repository repo that was deleted.
func (l *ledger) remove(repo string, charge int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total.used -= charge
	l.total.files--
	if c := l.repos[repo]; c != nil {
		c.used -= charge
		c.files--
	}
	l.gen++
}

// usage returns the area's committed charge and file count.
func (l *ledger) usage() (used, files int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total.used, l.total.files
}

// repoUsage returns one repository's committed charge and file count.
func (l *ledger) repoUsage(repo string) (used, files int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c := l.repos[repo]; c != nil {
		return c.used, c.files
	}
	return 0, 0
}

func (l *ledger) generation() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.gen
}

// setIfUnchanged replaces the committed counts, the total and every
// sub-count together, with measured ones, unless a file was committed or
// removed since gen was read. A repository the measurement does not know
// (a set added while the walk ran) has no committed file, or gen would
// have changed: its sub-count becomes zero. It returns the total charge it
// replaced.
func (l *ledger) setIfUnchanged(gen uint64, c areaCount) (old int64, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.gen != gen {
		return 0, false
	}
	old = l.total.used
	l.total = c.total
	for id, rc := range l.repos {
		*rc = c.repos[id] // zero when absent
	}
	return old, true
}

// uploadTempMarker is part of the name of a file that is being written:
// rest-server names an upload <object id>.rest-server-temp<random> until
// it is complete, and bwf names a config the same way (config.rest-server-
// temp<random>). Object names are hex, so a partner cannot make a file
// with this name any other way.
const uploadTempMarker = ".rest-server-temp"

// scan walks a directory and returns the charge and number of its regular
// files (scanArea without attribution, for tests and single repositories).
func scan(ctx context.Context, dir string, removeTemp bool) (used, files int64, err error) {
	c, err := scanArea(ctx, dir, nil, removeTemp)
	return c.total.used, c.total.files, err
}

// scanArea walks an area and returns the charge and number of its regular
// files, in total and per repository: a file under sets/<id>/ with id one
// of setIDs belongs to that set, one under sets/ otherwise to the total
// only, and any other to the default repository (contracts §19.5.4).
//
// Directories are not charged. A repository has a fixed set of them
// (rest-server creates 261 at init and accepts no others), whatever the
// partner does, and an area holds at most 1 + MaxSetsPerPartner
// repositories: at most 16 x 262 directories (with each set's own) plus
// sets/, about 4200 inodes per partner. A set can be created only while
// at least one allocation unit of the quota is free (Repo.createSet), so
// a partner with quota 0 or a full quota cannot make set directories.
//
// The temporary files of uploads in progress are not counted either,
// because their reservations stand for them; with removeTemp they are
// deleted instead, which is right only before the repository is served
// (they are left over from uploads cut off when bwfd stopped, would
// otherwise take space for ever, and an append-only partner could not
// delete them). Entries that vanish during the walk (an upload's
// temporary file being renamed, a lock being deleted) are skipped, not
// treated as errors.
func scanArea(ctx context.Context, dir string, setIDs []string, removeTemp bool) (areaCount, error) {
	c := areaCount{repos: map[string]count{DefaultRepoID: {}}}
	for _, id := range setIDs {
		c.repos[id] = count{}
	}
	setsPrefix := SetsDir + string(filepath.Separator)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path != dir {
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if strings.Contains(d.Name(), uploadTempMarker) {
			if removeTemp {
				if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		charge := Charge(info.Size())
		c.total.used += charge
		c.total.files++
		repo := DefaultRepoID
		if rel, err := filepath.Rel(dir, path); err == nil && (rel == SetsDir || strings.HasPrefix(rel, setsPrefix)) {
			repo = "" // under sets/: the total only, unless in a served set
			sid, _, _ := strings.Cut(strings.TrimPrefix(rel, setsPrefix), string(filepath.Separator))
			if _, ok := c.repos[sid]; ok && sid != DefaultRepoID {
				repo = sid
			}
		}
		if rc, ok := c.repos[repo]; ok {
			rc.used += charge
			rc.files++
			c.repos[repo] = rc
		}
		return nil
	})
	return c, err
}
