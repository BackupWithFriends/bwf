package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bwf/bwf/internal/household"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/restic"
	"github.com/bwf/bwf/internal/state"
)

// The restic runner (contracts §19.9): it backs up each box-run set into
// its local repository <data>/sets/<id>/repo on the set's schedule,
// applies the set's retention and checks the repository now and then.
//
// restic is an external program (BSD-2-Clause), run as a child process;
// bwf never links it. The set's password is derived from the household
// key (household.SetPassword) for every run and written to restic's
// standard input; it is never in argv, the environment, a file, a log,
// an event or an API answer (restic.Restic builds every command).
//
// Locks. Per set, op admits one restic process on the local repository
// at a time (backup, forget --prune, check, a local restore or snapshot
// list), and rw keeps mirror rounds (shared) and forget --prune
// (exclusive) apart, so that a prune never deletes a file a round has
// listed (§19.10). Box-wide, backupSem admits one backup at a time.
// Lock order: op, then rw; the runner's mu is never held while waiting
// for any of them or while writing the state.

// resticTimeout bounds the restic calls made for an API request (snapshot
// lists through a friend, the recovery listings).
const resticTimeout = 2 * time.Minute

// Labels travel in the snapshot's tags (§19.9, §19.10).
const (
	tagSet       = "bwf-set"
	tagLabel     = "bwf-label:"
	snapshotHost = "bwf"
)

// labelTag is the bwf-label tag for a set label.
func labelTag(label string) string {
	return tagLabel + base64.RawURLEncoding.EncodeToString([]byte(label))
}

// labelFromTags reads the label from a snapshot's tags ("" if none).
func labelFromTags(tags []string) string {
	for _, t := range tags {
		if s, ok := strings.CutPrefix(t, tagLabel); ok {
			if b, err := base64.RawURLEncoding.DecodeString(s); err == nil && state.ValidSetLabel(string(b)) {
				return string(b)
			}
		}
	}
	return ""
}

// runner is the daemon's live set state (in memory only).
type runner struct {
	backupSem chan struct{} // capacity 1: one backup at a time per box
	wake      chan struct{} // capacity 1: "the sets or their schedules changed"

	mu   sync.Mutex
	sets map[string]*setLive // by set id

	// restic: the binary found at the last probe.
	resticMu  sync.Mutex
	restic    *restic.Restic
	resticSt  localapi.ResticStatus
	probedAt  time.Time
	probeOnce bool
}

func newRunner() *runner {
	return &runner{
		backupSem: make(chan struct{}, 1),
		wake:      make(chan struct{}, 1),
		sets:      map[string]*setLive{},
	}
}

// setLive is one set's live state. Fields below mu are guarded by
// runner.mu.
type setLive struct {
	op sync.Mutex
	rw sync.RWMutex

	state     string // localapi.RunIdle, RunWaiting or RunRunning
	operation string // what restic does now
	next      time.Time
	schedKey  string // the schedule next was computed for
	warning   string // the last successful backup's partial warning
	mirrors   map[string]*mirrorLive
}

// live returns the live state of set id, creating it.
func (d *Daemon) live(id string) *setLive {
	d.runner.mu.Lock()
	defer d.runner.mu.Unlock()
	l := d.runner.sets[id]
	if l == nil {
		l = &setLive{state: localapi.RunIdle, mirrors: map[string]*mirrorLive{}}
		d.runner.sets[id] = l
	}
	return l
}

// setLiveState sets a set's state and operation.
func (d *Daemon) setLiveState(l *setLive, st, op string) {
	d.runner.mu.Lock()
	l.state, l.operation = st, op
	d.runner.mu.Unlock()
}

// ---- Finding restic

// resticEnv is the environment of every restic child (§19.9).
func (d *Daemon) resticEnv() restic.Env {
	return restic.Env{
		CacheDir: filepath.Join(d.cfg.DataDir, "cache", "restic"),
		Path:     os.Getenv("PATH"),
	}
}

// probeRestic finds restic (Config.ResticPath, then BWF_RESTIC, then
// PATH) and checks its version. A change of the outcome is logged and
// recorded as an event of kind "restic"; the first probe of a run always
// is.
func (d *Daemon) probeRestic(ctx context.Context) {
	rs := localapi.ResticStatus{}
	var found *restic.Restic
	path, source, err := restic.Locate(d.cfg.ResticPath, os.Getenv)
	if err == nil {
		rs.Path, rs.Source = path, source
		found, err = restic.Probe(ctx, path, d.resticEnv())
	}
	if err != nil {
		rs.Error = strings.TrimSuffix(err.Error(), ".") + ". Backup sets cannot run until this is fixed."
	} else {
		rs.Available, rs.Version = true, found.Version.String()
	}
	r := d.runner
	r.resticMu.Lock()
	prev, first := r.resticSt, !r.probeOnce
	r.restic, r.resticSt, r.probedAt, r.probeOnce = found, rs, time.Now(), true
	r.resticMu.Unlock()
	if !first && prev.Available == rs.Available && prev.Error == rs.Error && prev.Path == rs.Path {
		return
	}
	if rs.Available {
		d.log.Info("restic found", "path", rs.Path, "version", rs.Version, "source", rs.Source)
		if !first {
			d.event(evRestic, "", "", "restic %s found at %s: backup sets can run.", rs.Version, rs.Path)
		}
		return
	}
	d.log.Warn("restic is not available; backup sets cannot run", "reason", rs.Error)
	d.event(evRestic, "", "", "%s", rs.Error)
}

// resticFor returns the restic to run, probing again if it was not
// available (it may have been installed since; at most every 10 s).
func (d *Daemon) resticFor(ctx context.Context) (*restic.Restic, error) {
	r := d.runner
	r.resticMu.Lock()
	rr, st, at := r.restic, r.resticSt, r.probedAt
	r.resticMu.Unlock()
	if rr != nil {
		return rr, nil
	}
	if time.Since(at) > 10*time.Second {
		d.probeRestic(ctx)
		r.resticMu.Lock()
		rr, st = r.restic, r.resticSt
		r.resticMu.Unlock()
		if rr != nil {
			return rr, nil
		}
	}
	return nil, errors.New(st.Error)
}

// resticStatus is Status.Restic, and whether restic was looked for yet.
func (d *Daemon) resticStatus() (localapi.ResticStatus, bool) {
	d.runner.resticMu.Lock()
	defer d.runner.resticMu.Unlock()
	return d.runner.resticSt, d.runner.probeOnce
}

// ---- Repositories

// setRepo returns the restic repository of set id on this box, with its
// derived password.
func (d *Daemon) setRepo(st *state.State, id string) (restic.Repo, error) {
	key, err := householdKey(st)
	if err != nil {
		return restic.Repo{}, err
	}
	pw, err := household.SetPassword(key, id)
	if err != nil {
		return restic.Repo{}, err
	}
	return restic.Repo{URL: d.setLocalRepo(id), Password: pw}, nil
}

// ensureRepo creates <data>/sets (0700) and the set's repository if it has
// no config yet.
func (d *Daemon) ensureRepo(ctx context.Context, r *restic.Restic, repo restic.Repo) error {
	setsDir := filepath.Join(d.cfg.DataDir, SetsDir)
	if err := os.MkdirAll(setsDir, 0o700); err != nil {
		return fmt.Errorf("cannot create %s: %w", setsDir, err)
	}
	if err := os.Chmod(setsDir, 0o700); err != nil {
		return fmt.Errorf("cannot restrict %s to mode 0700: %w", setsDir, err)
	}
	if _, err := os.Stat(filepath.Join(repo.URL, "config")); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(repo.URL), 0o700); err != nil {
		return err
	}
	return r.Init(ctx, repo)
}

// setsDirHoldsRepo reports whether <data>/sets holds a restic repository
// (a sets/<id>/repo/config file): then a new household key must not be
// made, since it could not open those repositories (§19.3.3).
func (d *Daemon) setsDirHoldsRepo() bool {
	ents, err := os.ReadDir(filepath.Join(d.cfg.DataDir, SetsDir))
	if err != nil {
		return false
	}
	for _, e := range ents {
		if _, err := os.Stat(filepath.Join(d.cfg.DataDir, SetsDir, e.Name(), "repo", "config")); err == nil {
			return true
		}
	}
	return false
}

// errSetsNeedImport refuses to make a new household key over existing
// repositories.
var errSetsNeedImport = conflict("this box has no household key, but " + SetsDir +
	"/ in its data directory holds backup repositories made with one. A new key could not open them: " +
	"bring the old key back with `bwf recovery import` (the 42 words of the recovery sheet) instead.")

// repoStats counts the snapshots of a local repository and its size on
// disk, without restic.
func repoStats(dir string) (snapshots int, size uint64) {
	if ents, err := os.ReadDir(filepath.Join(dir, "snapshots")); err == nil {
		for _, e := range ents {
			if e.Type().IsRegular() && validObjectName(e.Name()) {
				snapshots++
			}
		}
	}
	filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if fi, err := e.Info(); err == nil {
				size += uint64(fi.Size())
			}
		}
		return nil
	})
	return snapshots, size
}

func validObjectName(n string) bool {
	if len(n) != 64 {
		return false
	}
	return strings.Trim(n, "0123456789abcdef") == ""
}

// updateRun changes a set's run record in the state; errNoChange from f
// writes nothing. A set deleted meanwhile is not an error.
func (d *Daemon) updateRun(id string, f func(r *state.SetRun) error) {
	err := d.store.Update(func(s *state.State) error {
		b, ok := s.BackupSet(id)
		if !ok {
			return errNoChange
		}
		return f(&b.Run)
	})
	if err != nil && !errors.Is(err, errNoChange) {
		d.log.Warn("could not store a backup set's run state", "set_id", id, "err", err)
	}
}

// truncRunError bounds a stored message.
func truncRunError(s string) string {
	if len(s) <= state.MaxRunError {
		return s
	}
	s = s[:state.MaxRunError-3]
	for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
		s = s[:len(s)-1]
	}
	if len(s) > 0 && s[len(s)-1] >= 0x80 {
		s = s[:len(s)-1]
	}
	return s + "..."
}

// ---- Schedule

// nextSlot returns the first slot of schedule sc strictly after t
// (§19.9): at sc.At local time plus whole multiples of the interval for
// intervals that divide a day, or every interval/24h-th day counted from
// created's local date.
func nextSlot(sc state.Schedule, created, t time.Time) time.Time {
	loc := time.Local
	var hh, mm int
	fmt.Sscanf(sc.At, "%d:%d", &hh, &mm)
	lt := t.In(loc)
	if sc.Interval <= 24*time.Hour {
		base := time.Date(lt.Year(), lt.Month(), lt.Day(), hh, mm, 0, 0, loc)
		iv := sc.Interval
		if iv <= 0 {
			iv = 24 * time.Hour
		}
		// Step back a day so that slots before base today are found too.
		s := base.Add(-24 * time.Hour)
		for !s.After(t) {
			s = s.Add(iv)
		}
		return s
	}
	days := int(sc.Interval / (24 * time.Hour))
	cl := created.In(loc)
	day0 := time.Date(cl.Year(), cl.Month(), cl.Day(), hh, mm, 0, 0, loc)
	elapsed := int(lt.Sub(day0).Hours() / 24)
	k := 0
	if elapsed > 0 {
		k = elapsed / days
	}
	for {
		s := time.Date(cl.Year(), cl.Month(), cl.Day()+k*days, hh, mm, 0, 0, loc)
		if s.After(t) {
			return s
		}
		k++
	}
}

// withJitter adds a delay in [0, jitter) to a slot. The delay is drawn
// from the set id and the slot, not at random: spread over sets and days
// alike, but the same across restarts, so the next run that the local API
// shows does not move when bwfd restarts.
func withJitter(id string, slot time.Time, jitter time.Duration) time.Time {
	if jitter <= 0 {
		return slot
	}
	h := sha256.Sum256(fmt.Appendf(nil, "%s/%d", id, slot.Unix()))
	return slot.Add(time.Duration(binary.BigEndian.Uint64(h[:8]) % uint64(jitter)))
}

// scheduledRun is a set's next scheduled run after now (with its jitter).
// A slot that has passed but whose jittered time has not still counts.
func scheduledRun(b state.BackupSet, now time.Time) time.Time {
	j := b.Schedule.Jitter
	if j > 0 {
		if t := withJitter(b.ID, nextSlot(b.Schedule, b.CreatedAt, now.Add(-j)), j); t.After(now) {
			return t.UTC()
		}
	}
	return withJitter(b.ID, nextSlot(b.Schedule, b.CreatedAt, now), j).UTC()
}

// firstRun is when a set runs first in this process: at once if its last
// success (or, without one, its creation) is older than its interval (a
// box that was off catches up once, not once per missed slot), else at
// its next slot.
func firstRun(b state.BackupSet, now time.Time) time.Time {
	base := latest(b.Run.LastSuccessAt, b.CreatedAt)
	if now.Sub(base) >= b.Schedule.Interval {
		return now
	}
	return scheduledRun(b, now)
}

func schedKey(b state.BackupSet) string {
	return fmt.Sprintf("%d/%s/%d", b.Schedule.Interval, b.Schedule.At, b.Schedule.Jitter)
}

// wakeRunner makes the scheduler look at the sets again.
func (d *Daemon) wakeRunner() {
	select {
	case d.runner.wake <- struct{}{}:
	default:
	}
}

// runnerLoop starts each set's scheduled runs, and forgets the live state
// of deleted sets.
func (d *Daemon) runnerLoop(ctx context.Context) {
	d.probeRestic(ctx)
	for {
		now := d.now()
		wait := time.Minute
		st := d.store.Get()
		var due []string
		r := d.runner
		r.mu.Lock()
		keep := map[string]bool{}
		for _, b := range st.Sets {
			keep[b.ID] = true
			l := r.sets[b.ID]
			if l == nil {
				l = &setLive{state: localapi.RunIdle, mirrors: map[string]*mirrorLive{}}
				r.sets[b.ID] = l
			}
			if k := schedKey(b); l.next.IsZero() || l.schedKey != k {
				l.next, l.schedKey = firstRun(b, now), k
			}
			if b.Paused || l.state != localapi.RunIdle {
				continue
			}
			if !now.Before(l.next) {
				l.state = localapi.RunWaiting
				due = append(due, b.ID)
				continue
			}
			wait = min(wait, l.next.Sub(now))
		}
		for id, l := range r.sets {
			if !keep[id] && l.state == localapi.RunIdle {
				delete(r.sets, id)
			}
		}
		r.mu.Unlock()
		for _, id := range due {
			if !d.spawn(func() { d.runSet(ctx, id) }) {
				return
			}
		}
		t := time.NewTimer(max(wait, time.Second))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-r.wake:
			t.Stop()
		}
	}
}

// handleRunSet is POST /v1/sets/{ref}/run: a backup of the set now (also
// of a paused set: the user asks for it). 409 while one runs or waits, or
// when restic is not available (the set's run state says why).
func (d *Daemon) handleRunSet(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req struct{}
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	st := d.store.Get()
	b, err := findSet(st, r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	id, label := b.ID, b.Label
	if _, err := d.resticFor(r.Context()); err != nil {
		return nil, conflict("restic is not available: " + err.Error())
	}
	l := d.live(id)
	d.runner.mu.Lock()
	if l.state != localapi.RunIdle {
		d.runner.mu.Unlock()
		return nil, conflict(fmt.Sprintf("a backup of %q is already running or waiting to run", label))
	}
	l.state = localapi.RunWaiting
	d.runner.mu.Unlock()
	if !d.spawn(func() { d.runSet(d.runCtx, id) }) {
		d.setLiveState(l, localapi.RunIdle, "")
		return nil, conflict("bwfd is stopping")
	}
	st = d.store.Get()
	nb, ok := st.BackupSet(id)
	if !ok {
		return nil, notFound("the backup set was deleted")
	}
	return d.setView(st, *nb), nil
}

// runSet runs one backup of a set and, after a success, its maintenance
// (retention, checks) and the mirror rounds. The caller has set the live
// state to waiting.
func (d *Daemon) runSet(ctx context.Context, id string) {
	l := d.live(id)
	defer func() {
		st := d.store.Get()
		d.runner.mu.Lock()
		l.state, l.operation = localapi.RunIdle, ""
		if b, ok := st.BackupSet(id); ok {
			l.next = scheduledRun(*b, d.now())
			l.schedKey = schedKey(*b)
		}
		d.runner.mu.Unlock()
		d.wakeRunner()
	}()
	r, err := d.resticFor(ctx)
	if err != nil {
		return // the set's view shows "unavailable" and why
	}
	// One backup at a time per box.
	select {
	case d.runner.backupSem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	backupDone := false
	releaseBackup := func() {
		if !backupDone {
			backupDone = true
			<-d.runner.backupSem
		}
	}
	defer releaseBackup()
	l.op.Lock()
	defer l.op.Unlock()

	st := d.store.Get()
	b, ok := st.BackupSet(id)
	if !ok {
		return
	}
	set := *b
	d.setLiveState(l, localapi.RunRunning, "backup")
	started := d.now().UTC()
	d.updateRun(id, func(r *state.SetRun) error { r.LastRunAt = started; return nil })

	res, err := d.backupSet(ctx, r, st, set)
	if err != nil {
		msg := err.Error()
		if ctx.Err() != nil {
			msg = "the backup was interrupted: bwfd stopped while it ran"
		}
		d.updateRun(id, func(r *state.SetRun) error { r.LastError = truncRunError(msg); return nil })
		d.log.Warn("backup failed", "set_id", id, "label", set.Label, "err", msg)
		d.event(evBackup, "", "", "Backup of %q failed: %s", set.Label, msg)
		d.wakeAlertCheck()
		return
	}
	snaps, size := repoStats(d.setLocalRepo(id))
	ended := d.now().UTC()
	d.runner.mu.Lock()
	l.warning = ""
	if res.Partial {
		l.warning = fmt.Sprintf("restic could not read %d source files; they are not in the snapshot (first: %s).", res.Warnings, res.FirstWarning)
	}
	d.runner.mu.Unlock()
	d.updateRun(id, func(r *state.SetRun) error {
		r.LastSuccessAt, r.LastError, r.Snapshots, r.SizeBytes = ended, "", snaps, size
		return nil
	})
	d.log.Info("backup done", "set_id", id, "label", set.Label, "snapshot", shortID(res.SnapshotID),
		"files_new", res.FilesNew, "bytes_added", res.DataAdded, "partial", res.Partial)
	if res.Partial {
		d.event(evBackup, "", "", "Backup of %q done with warnings: %d source files could not be read.", set.Label, res.Warnings)
	} else {
		d.event(evBackup, "", "", "Backup of %q done (snapshot %s, %d new files).", set.Label, shortID(res.SnapshotID), res.FilesNew)
	}
	d.wakeAlertCheck()
	if !pruneDue(set, d.now()) {
		d.wakeMirrors(id) // else maintain wakes them after the retention
	}
	releaseBackup()

	d.maintain(ctx, r, l, id)
}

// backupSet runs restic backup for set b (after creating the repository
// if needed, and removing stale locks a killed restic left).
func (d *Daemon) backupSet(ctx context.Context, r *restic.Restic, st *state.State, b state.BackupSet) (restic.BackupResult, error) {
	repo, err := d.setRepo(st, b.ID)
	if err != nil {
		return restic.BackupResult{}, err
	}
	if err := d.ensureRepo(ctx, r, repo); err != nil {
		return restic.BackupResult{}, err
	}
	// A restic killed in the middle of an operation (a crash, a power
	// cut) leaves its lock; plain unlock removes only stale locks.
	if err := r.Unlock(ctx, repo); err != nil && ctx.Err() == nil {
		d.log.Debug("restic unlock failed", "set_id", b.ID, "err", err)
	}
	excludes := []string{restic.EscapePattern(d.cfg.DataDir)}
	excludes = append(excludes, b.Excludes...)
	return r.Backup(ctx, repo, restic.BackupOptions{
		Host:     snapshotHost,
		Tags:     []string{tagSet, labelTag(b.Label)},
		Excludes: excludes,
		Sources:  b.Sources,
	})
}

// Maintenance intervals (§19.9, provisional).
const (
	checkEvery     = 7 * 24 * time.Hour
	readCheckEvery = 30 * 24 * time.Hour
	readCheckShare = "5%"
)

// pruneLockWait is how long retention waits for running mirror rounds of
// the set to end (a variable for tests).
var pruneLockWait = 2 * time.Minute

// tryLockFor takes rw's write lock, trying for at most wait. Unlike Lock it
// never blocks new readers while it waits.
func tryLockFor(ctx context.Context, rw *sync.RWMutex, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		if rw.TryLock() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// pruneDue: the retention runs after the first success of a local day
// other than the set's creation day.
func pruneDue(set state.BackupSet, now time.Time) bool {
	y1, m1, d1 := latest(set.Run.LastPruneAt, set.CreatedAt).In(time.Local).Date()
	y2, m2, d2 := now.In(time.Local).Date()
	return time.Date(y1, m1, d1, 0, 0, 0, 0, time.UTC).Before(time.Date(y2, m2, d2, 0, 0, 0, 0, time.UTC))
}

// prune applies the set's retention (restic forget --prune).
func (d *Daemon) prune(ctx context.Context, r *restic.Restic, l *setLive, set state.BackupSet, repo restic.Repo) {
	id := set.ID
	d.setLiveState(l, localapi.RunRunning, "forget")
	// No mirror round may list files while prune deletes them. A round
	// can last days (a first copy over a home uplink), so this waits a
	// little and otherwise leaves the retention to the next backup,
	// rather than holding the set (and, through a pending writer, the
	// other friends' rounds) behind it.
	if !tryLockFor(ctx, &l.rw, pruneLockWait) {
		if ctx.Err() == nil {
			d.log.Info("retention postponed: a copy to a friend is running", "set_id", id, "label", set.Label)
		}
		return
	}
	err := r.ForgetPrune(ctx, repo, restic.Retention{
		KeepDaily: set.Retention.KeepDaily, KeepWeekly: set.Retention.KeepWeekly,
		KeepMonthly: set.Retention.KeepMonthly, KeepYearly: set.Retention.KeepYearly,
	})
	l.rw.Unlock()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		d.log.Warn("restic forget --prune failed", "set_id", id, "label", set.Label, "err", err)
		d.event(evBackup, "", "", "Applying the retention of %q failed: %s", set.Label, err)
		return
	}
	snaps, size := repoStats(d.setLocalRepo(id))
	at := d.now().UTC()
	d.updateRun(id, func(r *state.SetRun) error {
		r.LastPruneAt, r.Snapshots, r.SizeBytes = at, snaps, size
		return nil
	})
	d.log.Info("retention applied", "set_id", id, "label", set.Label, "snapshots", snaps)
}

// maintain runs, after a successful backup, the retention (the first
// success of each local day; a set's first day counts from its creation)
// and the periodic checks. The caller holds l.op.
func (d *Daemon) maintain(ctx context.Context, r *restic.Restic, l *setLive, id string) {
	st := d.store.Get()
	b, ok := st.BackupSet(id)
	if !ok {
		return
	}
	set := *b
	repo, err := d.setRepo(st, id)
	if err != nil {
		return
	}
	now := d.now()
	if pruneDue(set, now) {
		d.prune(ctx, r, l, set, repo)
		if ctx.Err() != nil {
			return
		}
		// runSet left the post-backup mirror rounds to now, so that they
		// do not hold the lock prune needs (§19.9.1).
		d.wakeMirrors(id)
	}
	for _, c := range []struct {
		subset string
		last   time.Time
		every  time.Duration
	}{{"", set.Run.LastCheckAt, checkEvery}, {readCheckShare, set.Run.LastReadCheckAt, readCheckEvery}} {
		if now.Sub(latest(c.last, set.CreatedAt)) < c.every {
			continue
		}
		d.setLiveState(l, localapi.RunRunning, "check")
		err := r.Check(ctx, repo, c.subset)
		if ctx.Err() != nil {
			return
		}
		what := "restic check"
		if c.subset != "" {
			what += " --read-data-subset=" + c.subset
		}
		if err != nil {
			d.log.Warn(what+" failed", "set_id", id, "label", set.Label, "err", err)
			d.event(evBackup, "", "", "%s of %q found a problem: %s", what, set.Label, err)
			continue
		}
		at := d.now().UTC()
		read := c.subset != ""
		d.updateRun(id, func(r *state.SetRun) error {
			if read {
				r.LastReadCheckAt = at
			} else {
				r.LastCheckAt = at
			}
			return nil
		})
	}
}

// runView is the run part of a set's local API view.
func (d *Daemon) runView(b state.BackupSet) localapi.SetRun {
	v := localapi.SetRun{
		State:     localapi.RunIdle,
		LastRunAt: b.Run.LastRunAt, LastSuccessAt: b.Run.LastSuccessAt, LastError: b.Run.LastError,
		Snapshots: b.Run.Snapshots, SizeBytes: b.Run.SizeBytes,
		LastPruneAt: b.Run.LastPruneAt, LastCheckAt: b.Run.LastCheckAt, LastReadCheckAt: b.Run.LastReadCheckAt,
		LocalCorrupt: b.Run.LocalCorrupt,
	}
	if d.runner == nil {
		return v
	}
	d.runner.mu.Lock()
	if l := d.runner.sets[b.ID]; l != nil {
		v.State, v.Operation, v.Warning = l.state, l.operation, l.warning
		if l.state == localapi.RunIdle && !b.Paused {
			v.NextRunAt = l.next
		}
	} else if !b.Paused && d.now().Sub(latest(b.Run.LastSuccessAt, b.CreatedAt)) < b.Schedule.Interval {
		// Not scheduled yet (just created, or bwfd just started): the
		// scheduler will pick the same time.
		v.NextRunAt = scheduledRun(b, d.now())
	}
	d.runner.mu.Unlock()
	if v.State == localapi.RunIdle && b.Paused {
		v.State = localapi.RunPaused
	}
	if rs, probed := d.resticStatus(); probed && !rs.Available && v.State != localapi.RunRunning {
		v.State, v.LastError, v.NextRunAt = localapi.RunUnavailable, rs.Error, time.Time{}
	}
	return v
}
