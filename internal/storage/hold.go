package storage

// The holding area (contracts §21.4, §21.5, §21.6.1): a partner's deletes
// of restic objects move the object out of the served tree into
// <area>/.bwf-hold/<repo_id>/<type>/[<2 hex>/]<64 hex>, on the same file
// system, by rename. From there it is purged only after the effective
// hold has passed (or the storing box's owner approved), never while the
// area is frozen, and it can be put back while frozen. Held files keep
// counting against the quota and the file allowance until they are
// purged (product-model §5).
//
// A held file's "held since" time is its modification time, which the
// move sets. A crash during a move can only make a hold longer: the move
// goes through a ".pending" name whose time is set (and synced) before it
// gets its final name, and a ".pending" file found at Add gets the time
// of that Add.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// HoldDir is the holding area's directory in an area (contracts §21.4.3).
// It cannot collide with restic's root entries (config and the five type
// directories) or with SetsDir, and no URL reaches it: rest-server routes
// only "/", "/config" and the type directories, and bwf only
// /sets/<32 hex>/....
const HoldDir = ".bwf-hold"

// pendingSuffix marks a move into the hold in progress (contracts
// §21.4.4).
const pendingSuffix = ".pending"

// holdTypes are the object types a partner may delete into the hold. Locks
// are deleted at once (they are not data), and config never.
var holdTypes = []string{"data", "index", "keys", "snapshots"}

// PutBackBudget bounds how long one PutBack call works (contracts
// §21.5.4); the caller calls again while Remaining > 0.
const PutBackBudget = 20 * time.Second

// MinPurgeHold is the shortest numeric hold a rule may have and still
// purge anything: a rule with a shorter one (a zero rule, a repository
// never given one) is treated as frozen (contracts §21.5.1). A variable
// so that tests with short hold days can lower it.
var MinPurgeHold = 24 * time.Hour

// ErrNotFrozen: put back needs the area to be frozen (contracts §21.5.4).
var ErrNotFrozen = errors.New("storage: put back needs the area to be frozen")

// HoldRule is how the daemon wants an area's held files treated
// (contracts §21.2, §21.5). The repository keeps the last one set.
type HoldRule struct {
	Frozen          bool          // either freeze flag: nothing is purged
	UntilApproved   bool          // the effective hold is "until approved"
	Hold            time.Duration // the effective days * Timing.HoldDay (when !UntilApproved)
	ApprovedThrough time.Time     // files held at or before this are released
	NotBefore       time.Time     // the clock floor: the pairing's creation (§21.4.4)
	Window          time.Duration // the burst window (Timing.HoldBurstWindow); 0 means 24 h
	// WeekWindow is the second burst window (Timing.HoldBurstWeekWindow,
	// contracts §23.3.4): bytes only; 0 means 7 days.
	WeekWindow time.Duration
}

// purges reports whether the rule can purge at all: a numeric hold
// shorter than MinPurgeHold purges nothing, approvals included.
func (r HoldRule) purges() bool {
	return !r.Frozen && (r.UntilApproved || r.Hold >= MinPurgeHold)
}

// due reports whether a file held since h is due at t (contracts §21.5.1).
func (r HoldRule) due(h, t time.Time) bool {
	if !r.purges() {
		return false
	}
	if !r.ApprovedThrough.IsZero() && !h.After(r.ApprovedThrough) {
		return true
	}
	return r.dueByTime(h, t)
}

// dueByTime reports whether a file held since h is due at t by the hold
// period alone, approvals aside.
func (r HoldRule) dueByTime(h, t time.Time) bool {
	return !r.UntilApproved && !t.Before(h.Add(r.Hold))
}

// Hooks are the daemon's callbacks of an area.
type Hooks struct {
	// OnHold is called after an object moved into the hold, with its
	// repository and its name ("data/<64 hex>"). It runs on the request's
	// goroutine after the move, outside every storage lock.
	OnHold func(repoID, object string)
	// Now is the clock of held-since times and purges; nil means
	// time.Now. (A test hook, also used by the daemon so that both use
	// one clock.)
	Now func() time.Time
	// OnFirstData is called once per area, the first time an upload of
	// backup data completes in it (HasData turns true; contracts
	// §25.6.1). It runs synchronously on the request's goroutine, after
	// the object is stored and before the upload is answered, outside
	// every storage lock: the daemon persists the area's first data there,
	// so the partner never sees its first data accepted before that. It
	// is not called for data found by the scan at Add (read HasData).
	OnFirstData func()
}

// PurgeResult is what one Purge pass did.
type PurgeResult struct {
	Purged, PurgedBytes int64
	// Released are the set ids whose slot was released (§21.6.1).
	Released []string
	// NextPurgeAt is when the next held file becomes due; zero when
	// nothing is due later (frozen, empty, until approved).
	NextPurgeAt time.Time
	// FloorReset counts held files whose time was before the clock floor
	// and was set to now instead of purging them (§21.4.4).
	FloorReset int64
	// ByApproval, ByApprovalBytes: of Purged, the files a rule-based
	// Purge removed only because of the rule's ApprovedThrough (not yet
	// due by the hold period, or "until approved"). The daemon reports
	// them as a removal by the storer's owner (contracts §23.2.2), so an
	// approval whose own purge did not finish is still reported. Zero for
	// PurgeHeld.
	ByApproval, ByApprovalBytes int64
}

// PutBackResult is what one PutBack call did (contracts §21.5.4).
// Failed counts held files that could not be moved back (an I/O error,
// logged); they stay held with their own held-since time and are not
// counted in Remaining, so a caller that repeats while Remaining > 0
// does not repeat for ever.
type PutBackResult struct {
	PutBack, PutBackBytes, AlreadyThere, Damaged, Failed, Remaining int64
}

// holdState is an area's holding area state, beside the ledger.
type holdState struct {
	// mu serialises every change of the holding area: the moves of
	// deletes, purges, put back, the drop after a re-upload and the slot
	// release (§21.4.4). Uploads do not take it.
	mu sync.Mutex

	ruleMu sync.Mutex
	rule   HoldRule

	hooks Hooks

	// oldest and next are the oldest held-since time and the next due
	// time, from the last purge pass and the moves since.
	statMu sync.Mutex
	oldest time.Time
	next   time.Time

	burst burstWindow
	// week counts what moved within the week window (bytes only are
	// read from it, contracts §23.3.4).
	week burstWindow

	// floorWarned: the clock floor was logged in this pass. zeroWarned:
	// a rule without a hold period was logged, and no rule with one was
	// seen since (so the Warn is logged once, §21.5.1). Atomic: an
	// approval's purge may run beside the hold loop's.
	floorWarned atomic.Bool
	zeroWarned  atomic.Bool

	// putBackGap is a test hook, nil outside tests: putBackOne calls it
	// between its first look at the served copy and taking the lock, the
	// window in which a delete can move that copy into the hold.
	putBackGap func()
}

// now is the area's clock.
func (r *Repo) now() time.Time {
	if r.hold.hooks.Now != nil {
		return r.hold.hooks.Now()
	}
	return time.Now()
}

// SetHoldRule gives the area the daemon's current rule. It does not purge:
// the daemon's hold loop calls Purge.
func (r *Repo) SetHoldRule(rule HoldRule) {
	r.hold.ruleMu.Lock()
	r.hold.rule = rule
	r.hold.ruleMu.Unlock()
	if !rule.purges() || rule.UntilApproved {
		r.hold.statMu.Lock()
		r.hold.next = time.Time{}
		r.hold.statMu.Unlock()
	}
}

// HoldRule returns the rule last set.
func (r *Repo) HoldRule() HoldRule {
	r.hold.ruleMu.Lock()
	defer r.hold.ruleMu.Unlock()
	return r.hold.rule
}

// holdRoot is <area>/.bwf-hold.
func (r *Repo) holdRoot() string { return filepath.Join(r.dir, HoldDir) }

// heldPath is where object typ/id of repository repoID is held.
func (r *Repo) heldPath(repoID, typ, id string) string {
	if typ == "data" {
		return filepath.Join(r.holdRoot(), repoID, typ, id[:2], id)
	}
	return filepath.Join(r.holdRoot(), repoID, typ, id)
}

// servedPath is where object typ/id of repository sub is served.
func servedPath(sub *subRepo, typ, id string) string {
	if typ == "data" {
		return filepath.Join(sub.dir, typ, id[:2], id)
	}
	return filepath.Join(sub.dir, typ, id)
}

// objectOf parses an inner path "/<type>/<64 hex>" of a type that may be
// held.
func objectOf(path string) (typ, id string, ok bool) {
	rest, ok := strings.CutPrefix(path, "/")
	if !ok {
		return "", "", false
	}
	typ, id, ok = strings.Cut(rest, "/")
	if !ok || !slices.Contains(holdTypes, typ) || !validObjectName(id) {
		return "", "", false
	}
	return typ, id, true
}

// validObjectName: exactly 64 lowercase hex characters.
func validObjectName(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// serveDelete handles a DELETE of one repository (contracts §21.4.2):
// config is never deleted; an object of a held type moves into the hold;
// everything else (locks, other paths) goes to rest-server, whose handler
// is always append-only and so deletes only locks.
func (r *Repo) serveDelete(p Policy, s served, w http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/config" {
		plainError(w, http.StatusForbidden, "bwf: a repository config is never deleted")
		return
	}
	typ, id, ok := objectOf(req.URL.Path)
	if !ok {
		s.h.ServeHTTP(w, req) // locks at once; anything else 404/405
		return
	}
	if p.RefuseDeletes {
		httpError(w, http.StatusForbidden)
		return
	}
	moved, err := r.holdObject(s.sub, typ, id)
	if err != nil {
		r.log.Error("could not move a deleted object into the hold", "repository", s.sub.id, "type", typ, "err", err)
		httpError(w, http.StatusInternalServerError)
		return
	}
	if moved && r.hold.hooks.OnHold != nil {
		r.hold.hooks.OnHold(s.sub.id, typ+"/"+id)
	}
	// 200 with an empty body, as rest-server answers a delete.
}

// holdObject moves object typ/id of repository sub into the hold
// (contracts §21.4.4). It reports whether an object was moved: an object
// that is not served (absent, already held) is a no-op, as rest-server
// treats a repeated delete.
func (r *Repo) holdObject(sub *subRepo, typ, id string) (moved bool, err error) {
	r.hold.mu.Lock()
	defer r.hold.mu.Unlock()
	src := servedPath(sub, typ, id)
	fi, err := os.Lstat(src)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, nil
	}
	dst := r.heldPath(sub.id, typ, id)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return false, err
	}
	pending := dst + pendingSuffix
	if err := os.Rename(src, pending); err != nil {
		return false, err
	}
	// From here on the object is not served. Undo the rename on failure.
	undo := func(e error) (bool, error) {
		if rerr := os.Rename(pending, src); rerr != nil {
			r.log.Error("could not put an object back after a failed move into the hold; it stays held",
				"repository", sub.id, "type", typ, "err", rerr)
		}
		return false, e
	}
	now := r.now()
	if err := setTimeSynced(pending, now); err != nil {
		return undo(err)
	}
	var oldCharge int64 = -1
	if ofi, err := os.Lstat(dst); err == nil && ofi.Mode().IsRegular() {
		oldCharge = Charge(ofi.Size()) // an earlier hold of the same id is replaced
	}
	if err := os.Rename(pending, dst); err != nil {
		return undo(err)
	}
	if err := syncDir(filepath.Dir(dst)); err != nil {
		r.log.Warn("could not sync the hold directory", "err", err)
	}
	if err := syncDir(filepath.Dir(src)); err != nil {
		r.log.Warn("could not sync a repository directory", "err", err)
	}
	if oldCharge >= 0 {
		r.ledger.dropHeld(sub.id, oldCharge)
	}
	charge := Charge(fi.Size())
	r.ledger.hold(sub.id, charge)
	r.hold.burst.record(sub.id, now, charge, typ, r.window())
	r.hold.week.record(sub.id, now, charge, typ, r.weekWindow())
	r.hold.statMu.Lock()
	if r.hold.oldest.IsZero() || now.Before(r.hold.oldest) {
		r.hold.oldest = now
	}
	if rule := r.HoldRule(); rule.purges() && !rule.UntilApproved {
		if at := now.Add(rule.Hold); r.hold.next.IsZero() || at.Before(r.hold.next) {
			r.hold.next = at
		}
	}
	r.hold.statMu.Unlock()
	return true, nil
}

// window is the burst window of the current rule (24 h by default).
func (r *Repo) window() time.Duration {
	if w := r.HoldRule().Window; w > 0 {
		return w
	}
	return 24 * time.Hour
}

// weekWindow is the week burst window of the current rule (7 days by
// default).
func (r *Repo) weekWindow() time.Duration {
	if w := r.HoldRule().WeekWindow; w > 0 {
		return w
	}
	return 7 * 24 * time.Hour
}

// setTimeSynced sets a file's modification (and access) time to t and
// syncs the file, so the time survives a crash before the next step.
func setTimeSynced(path string, t time.Time) error {
	if err := os.Chtimes(path, t, t); err != nil {
		return err
	}
	// Windows flushes a file (FlushFileBuffers) only through a handle
	// with write access; a read-only handle fails with "Access is
	// denied", which turned every delete into the hold into a 500. So
	// open for writing, and fall back to a read-only handle (whose sync
	// may then be refused) for a file that cannot be opened for writing.
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	readOnly := false
	if err != nil {
		if f, err = os.OpenFile(path, os.O_RDONLY, 0); err != nil {
			return err
		}
		readOnly = true
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil && !isSyncUnsupported(err) && !(readOnly && errors.Is(err, fs.ErrPermission)) {
		return err
	}
	return nil
}

// isSyncUnsupported: file systems that cannot sync (ignored, as
// rest-server does).
func isSyncUnsupported(err error) bool {
	return errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EINVAL)
}

// dropHeldAfterUpload removes the held copy of typ/id in repository sub
// after an upload of the same id succeeded (contracts §21.4.6): the
// served copy was verified by rest-server, so the held one was either
// identical or damaged. Only while the served copy is still there: a
// delete that came in between has moved the new upload into the hold,
// and that held copy must stay.
func (r *Repo) dropHeldAfterUpload(sub *subRepo, typ, id string) {
	r.hold.mu.Lock()
	defer r.hold.mu.Unlock()
	if fi, err := os.Lstat(servedPath(sub, typ, id)); err != nil || !fi.Mode().IsRegular() {
		return
	}
	held := r.heldPath(sub.id, typ, id)
	fi, err := os.Lstat(held)
	if err != nil || !fi.Mode().IsRegular() {
		return
	}
	if err := os.Remove(held); err != nil {
		r.log.Warn("could not remove a held copy after a re-upload", "repository", sub.id, "type", typ, "err", err)
		return
	}
	r.ledger.dropHeld(sub.id, Charge(fi.Size()))
}

// recoverPending finishes moves into the hold cut off by a crash (at
// Add, before the area is measured): every ".pending" file gets the time
// of this walk, which is later than its real hold time, and its final
// name, replacing one that exists. A crash therefore only makes a hold
// longer (contracts §21.4.4).
func recoverPending(dir string, now time.Time) error {
	root := filepath.Join(dir, HoldDir)
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), pendingSuffix) {
			return nil
		}
		if err := setTimeSynced(path, now); err != nil {
			return err
		}
		if err := os.Rename(path, strings.TrimSuffix(path, pendingSuffix)); err != nil {
			return err
		}
		return syncDir(filepath.Dir(path))
	})
}

// heldSetFiles reports whether .bwf-hold/<sid>/ exists and whether it
// holds any file.
func (r *Repo) heldSetFiles(sid string) (exists, hasFiles bool, err error) {
	dir := filepath.Join(r.holdRoot(), sid)
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !fi.IsDir() {
		return true, true, nil
	}
	empty, err := holdsNoFile(dir)
	return true, !empty, err
}

// ---- Purge

// Purge removes every held file that is due now under the current rule
// (contracts §21.5.1), then releases the slots of sets that are gone
// (§21.6.1). It works directory by directory under the hold lock, so
// that deletes are not held up for long, and stops when ctx ends.
func (r *Repo) Purge(ctx context.Context, now time.Time) (PurgeResult, error) {
	rule := r.HoldRule()
	r.hold.floorWarned.Store(false)
	if !rule.Frozen && !rule.UntilApproved && rule.Hold < MinPurgeHold {
		if !r.hold.zeroWarned.Swap(true) {
			r.log.Warn("the hold rule has no hold period; nothing is purged", "hold", rule.Hold)
		}
	} else {
		r.hold.zeroWarned.Store(false)
	}
	return r.purgeWalk(ctx, rule, now, nil)
}

// PurgeHeld removes, under the hold lock and one directory at a time,
// every held file of the area (every repository, .pending files excepted)
// whose held-since time is at or before through, whatever the HoldRule
// says: frozen, until approved, the hold period and the clock floor do not
// apply. It is the storing owner's explicit removal (contracts §23.2.2,
// §23.2.6); the rule-based Purge is unchanged. The ledger subtracts each
// file whose remove succeeded; empty type and fan-out directories go as in
// Purge; the slot release check then runs with its own rules (no release
// while frozen). NextPurgeAt is zero.
func (r *Repo) PurgeHeld(ctx context.Context, through time.Time) (PurgeResult, error) {
	res, err := r.purgeWalk(ctx, r.HoldRule(), r.now(), func(h time.Time) bool { return !h.After(through) })
	res.NextPurgeAt = time.Time{}
	return res, err
}

// purgeWalk is Purge's walk over the holding area. With remove nil, a file
// goes when rule.due says so (after the clock floor reset); otherwise when
// remove says so, and the floor is not applied.
func (r *Repo) purgeWalk(ctx context.Context, rule HoldRule, now time.Time, remove func(h time.Time) bool) (PurgeResult, error) {
	var res PurgeResult
	sv := r.cur.Load()
	repoDirs, err := os.ReadDir(r.holdRoot())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return res, err
	}
	var oldest time.Time
	for _, rd := range repoDirs {
		if !rd.IsDir() {
			continue
		}
		repoID := rd.Name()
		ledgerID := ""
		if _, ok := sv.sets[repoID]; ok || repoID == DefaultRepoID {
			ledgerID = repoID
		}
		for _, typ := range holdTypes {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			tdir := filepath.Join(r.holdRoot(), repoID, typ)
			dirs := []string{tdir}
			if typ == "data" {
				subs, err := os.ReadDir(tdir)
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return res, err
				}
				dirs = dirs[:0]
				for _, s := range subs {
					if s.IsDir() {
						dirs = append(dirs, filepath.Join(tdir, s.Name()))
					}
				}
			}
			for _, d := range dirs {
				if err := r.purgeDir(d, ledgerID, rule, now, remove, &res, &oldest); err != nil {
					return res, err
				}
				if d != tdir {
					os.Remove(d) // an empty data fan-out directory (fails when not empty)
				}
			}
			os.Remove(tdir) // only when empty
		}
		// The repository's own directory stays (§21.6.1 needs it), except
		// for an id that is not served (a hand edit), once empty.
		if ledgerID == "" {
			removeEmptyTree(filepath.Join(r.holdRoot(), repoID))
		}
	}
	r.hold.statMu.Lock()
	r.hold.oldest = oldest
	r.hold.next = res.NextPurgeAt
	r.hold.statMu.Unlock()
	rel, err := r.releaseSets()
	res.Released = rel
	return res, err
}

// purgeDir purges the due files of one hold directory (one type, or one
// data fan-out directory) under the hold lock: those rule.due says, or,
// with remove set (PurgeHeld), those remove says, without the clock floor.
func (r *Repo) purgeDir(dir, ledgerID string, rule HoldRule, now time.Time, remove func(time.Time) bool, res *PurgeResult, oldest *time.Time) error {
	r.hold.mu.Lock()
	defer r.hold.mu.Unlock()
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.Type().IsRegular() || strings.HasSuffix(e.Name(), pendingSuffix) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		fi, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		h := fi.ModTime()
		if remove == nil && !rule.NotBefore.IsZero() && h.Before(rule.NotBefore) {
			// A held time before the pairing existed cannot be right (a
			// clock that started at 1970): restart its hold instead.
			if err := setTimeSynced(path, now); err != nil {
				return err
			}
			if !r.hold.floorWarned.Swap(true) {
				r.log.Warn("held files have a time before the pairing was made; their hold starts again now (was the clock wrong?)")
			}
			res.FloorReset++
			h = now
		}
		var gone bool
		if remove != nil {
			gone = remove(h)
		} else {
			gone = rule.due(h, now)
		}
		if gone {
			if err := os.Remove(path); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return err
			}
			r.ledger.dropHeld(ledgerID, Charge(fi.Size()))
			res.Purged++
			res.PurgedBytes += fi.Size()
			if remove == nil && !rule.dueByTime(h, now) {
				res.ByApproval++
				res.ByApprovalBytes += fi.Size()
			}
			continue
		}
		if oldest.IsZero() || h.Before(*oldest) {
			*oldest = h
		}
		if rule.purges() && !rule.UntilApproved {
			if at := h.Add(rule.Hold); res.NextPurgeAt.IsZero() || at.Before(res.NextPurgeAt) {
				res.NextPurgeAt = at
			}
		}
	}
	return nil
}

// ---- Slot release (contracts §21.6.1)

// releaseSets releases every served set whose served tree holds no
// object file and whose .bwf-hold/<sid>/ exists and holds no file:
// everything of it was deleted and has left the hold. It returns the
// released set ids.
func (r *Repo) releaseSets() ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hold.mu.Lock()
	defer r.hold.mu.Unlock()
	// While frozen nothing leaves the area, a released set's directory
	// (and its config) included. The rule is read again here: a freeze
	// set during the pass counts.
	if r.HoldRule().Frozen {
		return nil, nil
	}
	old := r.cur.Load()
	var released []string
	for _, sid := range sortedKeys(old.sets) {
		ok, err := r.releasable(sid)
		if err != nil {
			return released, err
		}
		if ok {
			released = append(released, sid)
		}
	}
	if len(released) == 0 {
		return nil, nil
	}
	next := old.clone()
	for _, sid := range released {
		delete(next.sets, sid)
	}
	r.cur.Store(next)
	for _, sid := range released {
		if err := os.RemoveAll(r.setDir(sid)); err != nil {
			r.log.Warn("could not remove a released backup set's directory", "set_id", sid, "err", err)
		}
		if err := os.RemoveAll(filepath.Join(r.holdRoot(), sid)); err != nil {
			r.log.Warn("could not remove a released backup set's hold directory", "set_id", sid, "err", err)
		}
		r.ledger.dropRepo(sid)
		r.hold.burst.drop(sid)
		r.hold.week.drop(sid)
		r.log.Info("a backup set the friend deleted has left the hold; its slot is free", "set_id", sid, "sets", len(next.sets))
	}
	return released, nil
}

// releasable checks the release rule for one set.
func (r *Repo) releasable(sid string) (bool, error) {
	exists, hasFiles, err := r.heldSetFiles(sid)
	if err != nil || !exists || hasFiles {
		return false, err
	}
	for _, typ := range holdTypes {
		n, err := countObjects(filepath.Join(r.setDir(sid), typ), typ == "data")
		if err != nil || n > 0 {
			return false, err
		}
	}
	return true, nil
}

// countObjects counts the restic object files (64 hex names) of one type
// directory; for data/, in its fan-out directories.
func countObjects(dir string, nested bool) (int, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range ents {
		switch {
		case nested && e.IsDir():
			m, err := countObjects(filepath.Join(dir, e.Name()), false)
			if err != nil {
				return 0, err
			}
			n += m
		case e.Type().IsRegular() && validObjectName(e.Name()):
			n++
		}
	}
	return n, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// ---- Put back (contracts §21.5.4)

// PutBack moves held files of the given repositories (empty: every served
// one) back into their served trees, only while the area is frozen. It
// works for at most PutBackBudget and reports what is left.
func (r *Repo) PutBack(ctx context.Context, repoIDs []string) (PutBackResult, error) {
	var res PutBackResult
	rule := r.HoldRule()
	if !rule.Frozen {
		return res, ErrNotFrozen
	}
	sv := r.cur.Load()
	subs := map[string]*subRepo{DefaultRepoID: sv.def.sub}
	for sid, s := range sv.sets {
		subs[sid] = s.sub
	}
	ids := slices.Clone(repoIDs)
	if len(ids) == 0 {
		ids = sortedKeys(subs)
	}
	deadline := time.Now().Add(PutBackBudget)
	for _, id := range ids {
		sub := subs[id]
		if sub == nil {
			continue // unknown ids are ignored
		}
		for _, typ := range holdTypes {
			files, err := r.heldFiles(id, typ)
			if err != nil {
				return res, err
			}
			for _, f := range files {
				if ctx.Err() != nil || time.Now().After(deadline) {
					res.Remaining++
					continue
				}
				r.putBackOne(sub, typ, f, rule, &res)
			}
		}
	}
	return res, ctx.Err()
}

// heldFiles lists the held object ids of one type of a repository.
func (r *Repo) heldFiles(repoID, typ string) ([]string, error) {
	dir := filepath.Join(r.holdRoot(), repoID, typ)
	if typ == "data" {
		var out []string
		subs, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for _, s := range subs {
			if !s.IsDir() {
				continue
			}
			ents, err := os.ReadDir(filepath.Join(dir, s.Name()))
			if err != nil {
				return nil, err
			}
			for _, e := range ents {
				if e.Type().IsRegular() && validObjectName(e.Name()) && strings.HasPrefix(e.Name(), s.Name()) {
					out = append(out, e.Name())
				}
			}
		}
		return out, nil
	}
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && validObjectName(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// putBackOne puts one held object back: dropped if the served copy
// exists, renamed back if its content matches its name, left held
// (damaged) otherwise. The hash is computed outside the hold lock; the
// rename happens only if the held file did not change meanwhile.
func (r *Repo) putBackOne(sub *subRepo, typ, id string, rule HoldRule, res *PutBackResult) {
	held := r.heldPath(sub.id, typ, id)
	served := servedPath(sub, typ, id)
	if _, err := os.Lstat(served); err == nil {
		if r.hold.putBackGap != nil {
			r.hold.putBackGap()
		}
		r.hold.mu.Lock()
		defer r.hold.mu.Unlock()
		// Look again under the lock: a delete may have moved the served
		// copy into the hold since the look above (replacing the held
		// copy), and then the held copy is the only one and must stay.
		if sfi, err := os.Lstat(served); err != nil || !sfi.Mode().IsRegular() {
			return
		}
		if fi, err := os.Lstat(held); err == nil && fi.Mode().IsRegular() {
			if os.Remove(held) == nil {
				r.ledger.dropHeld(sub.id, Charge(fi.Size()))
				res.AlreadyThere++
			}
		}
		return
	}
	before, err := os.Lstat(held)
	if err != nil {
		return // gone meanwhile (purged or replaced)
	}
	intact := fileHashIs(held, id)
	r.hold.mu.Lock()
	defer r.hold.mu.Unlock()
	now, err := os.Lstat(held)
	if err != nil || now.Size() != before.Size() || !now.ModTime().Equal(before.ModTime()) {
		return // changed meanwhile: the next call looks again
	}
	if _, err := os.Lstat(served); err == nil {
		return // an upload landed meanwhile: the next call drops the held copy
	}
	if !intact {
		res.Damaged++
		return
	}
	// Rename first, then change the time: the held file's time is its
	// held-since time, so it is never changed while the file is held. A
	// failure or a stop between the steps leaves either the held file
	// with its own time or a served file (contracts §21.4.4).
	if err := os.MkdirAll(filepath.Dir(served), 0o700); err != nil {
		r.log.Warn("could not make a directory to put a held file back", "err", err)
		res.Failed++
		return
	}
	if err := os.Rename(held, served); err != nil {
		r.log.Warn("could not put a held file back", "err", err)
		res.Failed++
		return
	}
	syncDir(filepath.Dir(served))
	r.ledger.unhold(sub.id, Charge(now.Size()))
	res.PutBack++
	res.PutBackBytes += now.Size()
	// The original upload time was not kept; the pairing's creation is
	// never newer than it, so a restored snapshot never looks recent. A
	// failure here only leaves the served file with its held-since time.
	if !rule.NotBefore.IsZero() {
		if err := setTimeSynced(served, rule.NotBefore); err != nil {
			r.log.Warn("could not set the time of a file put back", "err", err)
		}
	}
}

// fileHashIs reports whether a file's SHA-256 is name.
func fileHashIs(path, name string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == name
}

// ---- Burst window (contracts §21.7)

// burstBuckets is how many buckets the burst window is cut into.
const burstBuckets = 24

// burstWindow counts what moved into the hold per repository in the last
// window, in burstBuckets buckets (memory does not grow with moves).
type burstWindow struct {
	mu   sync.Mutex
	repo map[string]*[burstBuckets]burstBucket
}

type burstBucket struct {
	idx                int64 // which bucket of time this is (time / bucket length)
	bytes, snaps, keys int64
}

func bucketLen(window time.Duration) int64 {
	return max(int64(window/burstBuckets), 1)
}

// record counts one move at t of an object of type typ.
func (b *burstWindow) record(repo string, t time.Time, bytes int64, typ string, window time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.repo == nil {
		b.repo = map[string]*[burstBuckets]burstBucket{}
	}
	bs := b.repo[repo]
	if bs == nil {
		bs = new([burstBuckets]burstBucket)
		b.repo[repo] = bs
	}
	idx := t.UnixNano() / bucketLen(window)
	k := &bs[((idx%burstBuckets)+burstBuckets)%burstBuckets]
	if k.idx != idx {
		*k = burstBucket{idx: idx}
	}
	k.bytes += bytes
	switch typ {
	case "snapshots":
		k.snaps++
	case "keys":
		k.keys++
	}
}

// sum returns what moved within the window ending at now: bytes (the
// charge), snapshot files and key files.
func (b *burstWindow) sum(repo string, now time.Time, window time.Duration) (bytes, snaps, keys int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bs := b.repo[repo]
	if bs == nil {
		return 0, 0, 0
	}
	cur := now.UnixNano() / bucketLen(window)
	for _, k := range bs {
		if k.idx > cur-burstBuckets && k.idx <= cur {
			bytes += k.bytes
			snaps += k.snaps
			keys += k.keys
		}
	}
	return bytes, snaps, keys
}

// drop forgets a repository (a released set).
func (b *burstWindow) drop(repo string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.repo, repo)
}

// keyLocks is a set of mutexes by key, created on use and dropped when
// nobody holds or waits for them, so memory does not grow with keys.
type keyLocks struct {
	mu sync.Mutex
	m  map[string]*keyLock
}

type keyLock struct {
	mu   sync.Mutex
	refs int
}

// lock locks key and returns its unlock function.
func (k *keyLocks) lock(key string) func() {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*keyLock{}
	}
	l := k.m[key]
	if l == nil {
		l = &keyLock{}
		k.m[key] = l
	}
	l.refs++
	k.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		k.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}
}

// plainError answers a request with a plain-text message.
func plainError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	fmt.Fprintln(w, msg)
}

// statusRecorder remembers the status of an answer (0 until written),
// for the drop of a held copy after a successful re-upload.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection (watchBody).
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }
