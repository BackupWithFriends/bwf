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

// ledger is one repository's running count. Stored files are counted when
// their upload has completed (committed); an upload in progress holds a
// reservation for its declared size instead, taken before anything is
// written and released when the request ends. A write is accepted only if
// its reservation fits, so the quota can never be overrun, not even by
// concurrent uploads.
type ledger struct {
	mu       sync.Mutex
	quota    int64 // bytes; 0 means nothing may be stored
	maxFiles int64

	used  int64 // charge of the committed files
	files int64 // number of committed files

	resBytes int64 // reservations of uploads in progress
	resFiles int64

	// gen changes with every commit and removal. Rescan uses it to tell
	// whether the repository changed while it walked (see Repo.Rescan).
	gen uint64
}

func (l *ledger) init(quota uint64, used, files int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.quota = int64(min(quota, maxQuota))
	l.maxFiles = MaxFiles(quota)
	l.used, l.files = used, files
}

// reserve reserves room for one file whose charge is charge. It reports
// false, reserving nothing, when the file does not fit in the quota or the
// file allowance.
func (l *ledger) reserve(charge int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.quota == 0 || charge > l.quota-l.used-l.resBytes || l.files+l.resFiles >= l.maxFiles {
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

// commit counts a file that is now stored. It is called while the
// upload's reservation is still held, so for a moment the file counts
// twice: the safe direction.
func (l *ledger) commit(charge int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.used += charge
	l.files++
	l.gen++
}

// remove stops counting a file that was deleted.
func (l *ledger) remove(charge int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.used -= charge
	l.files--
	l.gen++
}

// usage returns the committed charge and file count.
func (l *ledger) usage() (used, files int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.used, l.files
}

func (l *ledger) generation() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.gen
}

// setIfUnchanged replaces the committed count with a measured one, unless
// a file was committed or removed since gen was read. It returns the count
// it replaced.
func (l *ledger) setIfUnchanged(gen uint64, used, files int64) (old int64, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.gen != gen {
		return 0, false
	}
	old = l.used
	l.used, l.files = used, files
	return old, true
}

// uploadTempMarker is part of the name of a file that is being written:
// rest-server names an upload <object id>.rest-server-temp<random> until
// it is complete, and bwf names a config the same way (config.rest-server-
// temp<random>). Object names are hex, so a partner cannot make a file
// with this name any other way.
const uploadTempMarker = ".rest-server-temp"

// scan walks a repository and returns the charge and number of its regular
// files. Directories are not charged: a repository has a fixed set of them
// (rest-server creates 261 and accepts no others), whatever the partner
// does. The temporary files of uploads in progress are not counted either,
// because their reservations stand for them; with removeTemp they are
// deleted instead, which is right only before the repository is served
// (they are left over from uploads cut off when bwfd stopped, would
// otherwise take space for ever, and an append-only partner could not
// delete them). Entries that vanish during the walk (an upload's
// temporary file being renamed, a lock being deleted) are skipped, not
// treated as errors.
func scan(ctx context.Context, dir string, removeTemp bool) (used, files int64, err error) {
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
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
		used += Charge(info.Size())
		files++
		return nil
	})
	return used, files, err
}
