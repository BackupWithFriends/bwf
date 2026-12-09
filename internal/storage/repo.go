package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/restic/rest-server/repo"
)

// MaxConfigSize is the largest repository config file accepted. restic's
// is a few hundred bytes; rest-server itself sets no limit.
const MaxConfigSize = 64 << 10

// Timeouts of the storage HTTP server (contracts §17.2).
const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
)

// bodyStallTimeout is how long an upload may go without a single byte of
// its body arriving before the server gives up on it. A partner whose box
// vanishes mid-upload (power cut, no FIN or RST) sends nothing more, and a
// TCP receiver that only reads never notices; without this limit the
// request would hold its connection slot, its temporary file and its quota
// reservation for ever. A variable so that tests can shorten it.
var bodyStallTimeout = 2 * time.Minute

// rescanAttempts is how often Rescan walks a repository before it gives up
// because files kept being stored or deleted during every walk.
const rescanAttempts = 3

// rescanWalked, if set (by tests only), is called by Rescan after each
// walk, before the result is applied.
var rescanWalked func()

// ErrBusy is returned by Rescan when the repository changed during every
// walk, so no exact measurement was possible. The running count stays as
// it was; try again later.
var ErrBusy = errors.New("storage: the repository changed while it was measured")

// discardLog silences net/http's own error log (connection resets and
// similar), as the control server does.
var discardLog = log.New(io.Discard, "", 0)

// Policy is what a partner may do with its repositories on this box. It
// applies to the whole area: the default repository and every set.
//
// There is no append-only switch any more (contracts §21.4.2, plan §15.5
// as replaced): rest-server's handlers are always append-only, so
// rest-server itself removes nothing but lock files, and bwf moves every
// deleted object into the holding area (hold.go). A config is never
// deleted.
type Policy struct {
	// QuotaBytes is the space this box offered the partner (state
	// quota_offered_bytes). 0 means nothing can be stored.
	QuotaBytes uint64
	// RefuseDeletes answers every object delete 403 as M4..M6 did (locks
	// still go). Only daemon.Config.HoldUnsupported sets it, so that tests
	// can play an older storer (contracts §21.13).
	RefuseDeletes bool
	// ReadOnly serves an ended pairing's area during its grace period
	// (contracts §22.3.4, §22.10.3): reads and listings as before, POST
	// and DELETE under locks/ allowed (restic takes a lock for every
	// command, restore too), every other POST and DELETE answered 403
	// with a text naming ReadOnlyUntil (zero: kept until this box's owner
	// deletes it). Refused requests never reach the hold or the quota.
	ReadOnly      bool
	ReadOnlyUntil time.Time
	// MaxSets is the effective set limit L for the partner (contracts
	// §23.5.2): the area may create a new set repository while it has
	// fewer. 0 means LegacyMaxSets. It gates creation only: every set
	// that exists is served (up to MaxSetsCeiling), also above it.
	MaxSets int
}

// maxSets is p.MaxSets in force.
func (p Policy) maxSets() int {
	if p.MaxSets <= 0 {
		return LegacyMaxSets
	}
	return p.MaxSets
}

// Repo is one partner's area on this box (contracts §19.1, §19.5): the
// directory <data>/repos/<pairing_id>/, which is the partner's "default"
// repository (M4) and also holds its backup set repositories under
// sets/<set_id>/. The policy, the quota, the file allowance and the
// ledger are the area's: they apply to all of the partner's repositories
// together.
//
// The rest-server handlers that serve the repositories are rebuilt when
// the policy changes, and a set's handler is added when the partner
// creates the set; the whole collection is swapped in atomically, so
// neither needs a restart or disturbs open connections.
type Repo struct {
	id      string
	dir     string
	partner netip.Addr
	log     *slog.Logger

	// ledger counts what is stored and enforces the quota (ledger.go),
	// for the area and per repository. The handlers report completed
	// uploads and deletes to it through rest-server's blob metric
	// callback.
	ledger ledger
	// fsyncWarning is shared by the handlers, so rest-server's "fsync is
	// not supported" warning is logged once per area. rest-server
	// dereferences it without a nil check.
	fsyncWarning *sync.Once

	// mu serialises policy changes and set creation, the two writers of
	// cur.
	mu  sync.Mutex
	cur atomic.Pointer[serving]

	// configMu serialises the config writes and deletes, which bwf
	// handles itself (saveConfig, deleteConfig), in every repository of
	// the area.
	configMu sync.Mutex

	connMu sync.Mutex
	conns  map[*trackedConn]struct{}

	// uploads serialises uploads of the same file (repository and path):
	// rest-server checks that the file does not exist before it writes a
	// temporary file and renames it into place, so two concurrent
	// uploads of one object (a retry while the first still runs, or a
	// re-upload racing a delete into the hold) would both succeed and be
	// counted twice. The second now waits, and then gets 403 as any
	// upload of an existing object does.
	uploads keyLocks

	// hold is the area's holding area: deletes, purges, put back and the
	// slot release (hold.go).
	hold holdState

	// hasData is set once the area holds or held backup data (contracts
	// §25.6.1): by the scan at Add, or by the first upload of a data,
	// index or snapshots file that is not empty. It is never cleared,
	// whatever is deleted or purged later.
	hasData atomic.Bool
}

// HasData reports whether this area has ever held backup data in this
// process's knowledge: a non-empty file under data/, index/ or snapshots/
// of any of its repositories, served or held, found by the scan at Add or
// uploaded since (contracts §25.6.1). Config, key and lock files do not
// count. The daemon persists the fact (state's hold.first_data_at), which
// is what survives an area emptied later; this is its source.
func (r *Repo) HasData() bool { return r.hasData.Load() }

// isDataType reports whether a restic object type is backup data for
// HasData: data, index and snapshots (not keys, locks or the config).
func isDataType(typ string) bool {
	return typ == "data" || typ == "index" || typ == "snapshots"
}

// subRepo is one restic repository inside an area: the default
// repository (the area's own directory) or a set (sets/<set_id>/).
type subRepo struct {
	id  string // DefaultRepoID or a set id
	dir string
	// snaps caches the newest snapshot time for Status (status.go).
	snaps snapshotCache
}

// served is a repository with the rest-server handler that serves it
// under the current policy.
type served struct {
	sub *subRepo
	h   *repo.Handler
}

// serving is the area's current policy with one handler per repository,
// all built with that policy. It is never modified once stored in
// Repo.cur: a change builds a new one.
type serving struct {
	policy Policy
	def    served
	sets   map[string]served // by set id; at most MaxSetsCeiling
}

// newRepo creates the area directory if needed, finds the set
// repositories in it, deletes the temporary files of uploads cut off by
// an earlier stop, measures what is stored (one walk), and builds the
// handlers.
func newRepo(ctx context.Context, id, dir string, partner netip.Addr, p Policy, rule HoldRule, hooks Hooks, logger *slog.Logger) (*Repo, error) {
	if p.QuotaBytes > maxQuota {
		return nil, errors.New("storage: quota too large")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("storage: create the repository directory: %w", err)
	}
	log := logger.With("partner_id", id)
	r := &Repo{
		id:           id,
		dir:          dir,
		partner:      partner,
		log:          log,
		fsyncWarning: new(sync.Once),
		conns:        make(map[*trackedConn]struct{}),
	}
	r.hold.hooks = hooks
	r.hold.rule = rule
	// Moves into the hold cut off by a crash are finished first, with the
	// time of this start (contracts §21.4.4).
	if err := recoverPending(dir, r.now()); err != nil {
		return nil, fmt.Errorf("storage: finish interrupted moves into the hold: %w", err)
	}
	// Temporary files of uploads cut off by an earlier stop go first, so
	// that a set whose only file was such a temporary file (a creation
	// cut off by a crash) counts as empty in findSets. (The walk below
	// removes the rest of the area's.)
	if _, err := os.Stat(filepath.Join(dir, SetsDir)); err == nil {
		if _, _, err := scan(ctx, filepath.Join(dir, SetsDir), true); err != nil {
			return nil, fmt.Errorf("storage: remove interrupted uploads: %w", err)
		}
	}
	setIDs, err := findSets(dir, log)
	if err != nil {
		return nil, fmt.Errorf("storage: list the backup sets: %w", err)
	}
	// The burst window is rebuilt from the held files' times, so it
	// survives a restart (contracts §21.7).
	now, window, week := r.now(), r.window(), r.weekWindow()
	var oldest time.Time
	counts, err := scanArea(ctx, dir, setIDs, true, func(f heldFile) {
		if f.repo != "" && now.Sub(f.mtime) < window {
			r.hold.burst.record(f.repo, f.mtime, f.charge, f.typ, window)
		}
		if f.repo != "" && now.Sub(f.mtime) < week {
			r.hold.week.record(f.repo, f.mtime, f.charge, f.typ, week)
		}
		if oldest.IsZero() || f.mtime.Before(oldest) {
			oldest = f.mtime
		}
	})
	if err != nil {
		return nil, fmt.Errorf("storage: measure the repository: %w", err)
	}
	r.hold.oldest = oldest
	r.ledger.init(p.QuotaBytes, counts)
	r.hasData.Store(counts.hasData)
	sv := &serving{
		policy: p,
		def:    served{sub: &subRepo{id: DefaultRepoID, dir: dir}},
		sets:   make(map[string]served, len(setIDs)),
	}
	for _, sid := range setIDs {
		sv.sets[sid] = served{sub: &subRepo{id: sid, dir: r.setDir(sid)}}
	}
	if err := r.rebuild(sv); err != nil {
		return nil, err
	}
	r.cur.Store(sv)
	// A set released by a purge just before a crash is released now,
	// before the area is served (contracts §21.6.1).
	if _, err := r.releaseSets(); err != nil {
		return nil, fmt.Errorf("storage: release deleted backup sets: %w", err)
	}
	return r, nil
}

// findSets lists the set repositories of an area: the directories under
// sets/ whose names are valid set ids, sorted, at most MaxSetsCeiling.
// More than that can only come from a hand edit: those are logged and not
// served (their files still count against the quota). Entries with other
// names are ignored and logged.
//
// A set directory that holds no file at all, only empty directories, is
// deleted instead, and sets/ too when nothing is left in it: it was made
// by a restic init whose config upload then failed (say, for lack of
// quota), or by a creation cut off by a crash. Deleting it loses nothing
// and gives the set's slot back (contracts §19.5.2, §19.5.3). It is safe
// only here, before the area is served. It yields to the hold (§21.6.1):
// a set whose .bwf-hold/<sid>/ holds a file is kept, so that its held
// files can be put back and its slot is released only after the purge.
func findSets(dir string, log *slog.Logger) ([]string, error) {
	setsDir := filepath.Join(dir, SetsDir)
	entries, err := os.ReadDir(setsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	ignored := 0
	for _, e := range entries { // sorted by name
		if !e.IsDir() || !ValidSetID(e.Name()) {
			ignored++
			continue
		}
		heldEmpty, err := holdsNoFile(filepath.Join(dir, HoldDir, e.Name()))
		if err != nil {
			return nil, err
		}
		removed := false
		if heldEmpty {
			if removed, err = removeEmptyTree(filepath.Join(setsDir, e.Name())); err != nil {
				return nil, err
			}
		}
		if removed {
			log.Info("removed a backup set directory that holds no file", "set_id", e.Name())
			continue
		}
		ids = append(ids, e.Name())
	}
	if _, err := removeEmptyTree(setsDir); err != nil {
		return nil, err
	}
	if ignored > 0 {
		log.Warn("ignoring entries in the friend's sets directory that are not backup sets", "entries", ignored)
	}
	if len(ids) > MaxSetsCeiling {
		log.Warn("the friend's area holds more backup sets than any area serves; serving only the first ones",
			"sets", len(ids), "served", MaxSetsCeiling, "not_served", ids[MaxSetsCeiling:])
		ids = ids[:MaxSetsCeiling]
	}
	return ids, nil
}

// removeEmptyTree deletes dir if it holds no file: nothing, or only
// directories that hold no file, to any depth. A tree with anything else
// in it (a regular file, a symbolic link, ...) is left exactly as it is,
// and removed reports false. It first checks the whole tree, then deletes
// the directories bottom-up with os.Remove, which refuses a directory
// that is not empty, so a file that appears meanwhile is never deleted.
// The trees it is used on are restic layouts (two levels deep).
func removeEmptyTree(dir string) (removed bool, err error) {
	empty, err := holdsNoFile(dir)
	if err != nil || !empty {
		return false, err
	}
	return true, removeDirs(dir)
}

// holdsNoFile reports whether dir holds only directories (to any depth).
// A missing dir holds no file.
func holdsNoFile(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if !e.IsDir() { // from Lstat: a link to a directory is not one
			return false, nil
		}
		if ok, err := holdsNoFile(filepath.Join(dir, e.Name())); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// removeDirs deletes dir and the directories in it, bottom-up, each with
// os.Remove. It fails, deleting no file, if one has appeared.
func removeDirs(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			if err := removeDirs(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// setDir returns the directory of set sid in this area.
func (r *Repo) setDir(sid string) string { return filepath.Join(r.dir, SetsDir, sid) }

// rebuild builds sv's handlers for sv.policy: one per repository.
func (r *Repo) rebuild(sv *serving) error {
	var err error
	if sv.def.h, err = r.handler(sv.def.sub, sv.policy); err != nil {
		return err
	}
	for sid, s := range sv.sets {
		if s.h, err = r.handler(s.sub, sv.policy); err != nil {
			return err
		}
		sv.sets[sid] = s
	}
	return nil
}

// handler builds the rest-server handler of one repository.
func (r *Repo) handler(sub *subRepo, p Policy) (*repo.Handler, error) {
	h, err := repo.New(sub.dir, repo.Options{
		// Always append-only for rest-server: it removes only lock files.
		// Object deletes go to the hold before rest-server (serveDelete).
		AppendOnly: true,
		BlobMetricFunc: func(objectType string, op repo.BlobOperation, n uint64) {
			r.blobMetric(sub.id, objectType, op, n)
		},
		FsyncWarning: r.fsyncWarning,
	})
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	return h, nil
}

// ID returns the pairing ID.
func (r *Repo) ID() string { return r.id }

// Dir returns the area directory, <data>/repos/<pairing_id>, which is also
// the default repository's.
func (r *Repo) Dir() string { return r.dir }

// Policy returns the current policy.
func (r *Repo) Policy() Policy { return r.cur.Load().policy }

// SetPolicy switches the area to policy p at once: requests that already
// started finish under the old one (contracts §22.10.3). Only RefuseDeletes,
// ReadOnly and ReadOnlyUntil change; the quota stays the one Add was given
// (p.QuotaBytes is ignored).
func (r *Repo) SetPolicy(p Policy) {
	r.mu.Lock()
	defer r.mu.Unlock()
	old := r.cur.Load()
	next := old.clone()
	next.policy.RefuseDeletes = p.RefuseDeletes
	next.policy.ReadOnly = p.ReadOnly
	next.policy.ReadOnlyUntil = p.ReadOnlyUntil
	next.policy.MaxSets = p.MaxSets
	r.cur.Store(next)
	if old.policy.ReadOnly != p.ReadOnly {
		r.log.Info("the friend's area changed policy", "read_only", p.ReadOnly)
	}
}

// readOnlyAllows reports whether a read-only area serves req: every GET
// and HEAD, and POST and DELETE of a lock file (locks/<name>, in the
// default repository or a set's), so that restic can restore.
func readOnlyAllows(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead:
		return true
	case http.MethodPost, http.MethodDelete:
	default:
		return false
	}
	p := req.URL.Path
	if rest, ok := strings.CutPrefix(p, "/"+SetsDir+"/"); ok {
		sid, inner, _ := strings.Cut(rest, "/")
		if !ValidSetID(sid) {
			return false
		}
		p = "/" + inner
	}
	name, ok := strings.CutPrefix(p, "/locks/")
	return ok && name != "" && !strings.Contains(name, "/")
}

// readOnlyError answers a request that a read-only area refuses.
func readOnlyError(w http.ResponseWriter, until time.Time) {
	msg := "bwf: this pairing has ended; the repository is read-only; it is kept until this server's owner deletes it"
	if !until.IsZero() {
		msg = "bwf: this pairing has ended; the repository is read-only until " + until.UTC().Format("2006-01-02 15:04 UTC")
	}
	plainError(w, http.StatusForbidden, msg)
}

// SetIDs returns the ids of the set repositories served in this area,
// sorted.
func (r *Repo) SetIDs() []string {
	sv := r.cur.Load()
	ids := make([]string, 0, len(sv.sets))
	for sid := range sv.sets {
		ids = append(ids, sid)
	}
	slices.Sort(ids)
	return ids
}

// clone copies sv with its own sets map (the handlers are rebuilt or
// shared, never changed).
func (sv *serving) clone() *serving {
	c := *sv
	c.sets = maps.Clone(sv.sets)
	return &c
}

// errSetLimit: the area already has as many sets as its policy's MaxSets
// (or MaxSetsCeiling).
var errSetLimit = errors.New("storage: the friend already has the most backup sets allowed")

// addSet registers set sid, creating its directory (0700), and returns
// the serving state that includes it. It is called only by createSet,
// once the creating request has passed every check that could refuse it
// (contracts §19.5.2 step 3). A set that another request added meanwhile
// is returned as it is.
func (r *Repo) addSet(sid string) (*serving, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	old := r.cur.Load()
	if _, ok := old.sets[sid]; ok {
		return old, nil
	}
	if len(old.sets) >= old.policy.maxSets() || len(old.sets) >= MaxSetsCeiling {
		return nil, errSetLimit
	}
	if err := os.Mkdir(filepath.Join(r.dir, SetsDir), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	dir := r.setDir(sid)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	sub := &subRepo{id: sid, dir: dir}
	h, err := r.handler(sub, old.policy)
	if err != nil {
		return nil, err
	}
	r.ledger.addRepo(sid)
	next := old.clone()
	next.sets[sid] = served{sub: sub, h: h}
	r.cur.Store(next)
	r.log.Info("the friend created a backup set repository", "set_id", sid, "sets", len(next.sets))
	return next, nil
}

// blobMetric is rest-server's report of a completed operation in
// repository repoID. It reports a write only after the object has been
// stored under its final name, and a delete only when its own os.Remove
// succeeded, with the size the file had; so each stored or deleted object
// is counted exactly once, also when deletes of the same object race.
//
// The first stored object of backup data in the area (isDataType, not
// empty) also sets HasData and calls Hooks.OnFirstData, once.
func (r *Repo) blobMetric(repoID, objectType string, op repo.BlobOperation, n uint64) {
	switch op {
	case repo.BlobWrite:
		r.ledger.commit(repoID, Charge(int64(n)))
		if n > 0 && isDataType(objectType) && r.hasData.CompareAndSwap(false, true) {
			if f := r.hold.hooks.OnFirstData; f != nil {
				f()
			}
		}
	case repo.BlobDelete:
		r.ledger.remove(repoID, Charge(int64(n)))
	}
}

// UsedBytes returns how much the partner's stored files count against its
// quota (plan §9.3), summed over all its repositories in this area: each
// regular file's size rounded up to whole 4 KiB allocation units
// (Charge). Uploads in progress are not included.
func (r *Repo) UsedBytes() uint64 {
	if n, _ := r.ledger.usage(); n > 0 {
		return uint64(n)
	}
	return 0
}

// Rescan walks the repository and replaces the running count with what is
// on disk, correcting any drift. The walk does not stop uploads or
// deletes; if one completes while the walk runs (the ledger's generation
// changes), the result may be inconsistent and is thrown away, and the
// walk is repeated, up to rescanAttempts times. After that Rescan returns
// ErrBusy and leaves the count as it was. Uploads still in progress at
// the end do not matter: their temporary files are not counted, and they
// are counted when they complete.
func (r *Repo) Rescan() error {
	for range rescanAttempts {
		gen := r.ledger.generation()
		counts, err := scanArea(context.Background(), r.dir, r.SetIDs(), false, nil)
		if err != nil {
			return fmt.Errorf("storage: measure the repository: %w", err)
		}
		if rescanWalked != nil {
			rescanWalked()
		}
		if old, ok := r.ledger.setIfUnchanged(gen, counts); ok {
			if used := counts.total.used; old != used {
				r.log.Debug("repository usage corrected by a rescan", "delta_bytes", used-old, "used_bytes", used)
			}
			return nil
		}
	}
	return ErrBusy
}

// ServeHTTP serves one request of this area's partner.
//
// A path under /sets/ goes to one of the partner's set repositories
// (serveSet); every other path goes to the default repository, as in M4.
//
// rest-server implements the restic REST protocol. Around it, bwf
// enforces the quota on every upload before anything is written, writes
// and deletes the config file itself (rest-server can leave a truncated
// config behind, which an append-only partner could then never replace),
// and limits how long an upload body may stall.
func (r *Repo) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	sv := r.cur.Load()
	if sv.policy.ReadOnly && !readOnlyAllows(req) {
		readOnlyError(w, sv.policy.ReadOnlyUntil)
		return
	}
	if req.Method == http.MethodPost {
		watchBody(w, req)
	}
	if p := req.URL.Path; p == "/"+SetsDir || strings.HasPrefix(p, "/"+SetsDir+"/") {
		r.serveSet(sv, w, req)
		return
	}
	r.serveRepo(sv.policy, sv.def, w, req)
}

// serveSet serves a request for /sets/<set_id>[/<inner path>]
// (contracts §19.5.2). The set id must be exactly 32 lowercase hex
// characters, so it cannot contain "/", "." or anything else that leaves
// sets/; anything else is 404 with the disk untouched. A set that does
// not exist yet is handled by createSet.
func (r *Repo) serveSet(sv *serving, w http.ResponseWriter, req *http.Request) {
	rest, ok := strings.CutPrefix(req.URL.Path, "/"+SetsDir+"/")
	if !ok {
		httpError(w, http.StatusNotFound) // "/sets" itself
		return
	}
	sid, inner, _ := strings.Cut(rest, "/")
	if !ValidSetID(sid) {
		httpError(w, http.StatusNotFound)
		return
	}
	inner = "/" + inner
	s, ok := sv.sets[sid]
	if !ok {
		r.createSet(sv, sid, w, withPath(req, inner))
		return
	}
	r.serveRepo(sv.policy, s, w, withPath(req, inner))
}

// createSet serves a request for set sid, which does not exist yet; req's
// path is already the inner path (contracts §19.5.2 step 3).
//
// Only a request that creates a repository can create a set: POST / with
// create=true (restic init) or POST /config (a mirror's first upload).
// Every other request is 404 without touching the disk; this check must
// come before rest-server, whose saveBlob creates missing directories.
//
// A creating request that is refused creates nothing. Everything that can
// refuse it is checked before the set's directory is made: the cap
// (403); for POST /config the declared length (411, 413), the quota
// (507) and the whole body (400 when it is cut short); for create=true
// that at least one allocation unit of the quota is free (507), so a
// partner with no room left cannot make set directories at all (they
// are not charged, ledger.go). Otherwise a refused request would keep its
// set's slot, which lasts as long as the directory does (§19.5.3).
func (r *Repo) createSet(sv *serving, sid string, w http.ResponseWriter, req *http.Request) {
	isInit := req.Method == http.MethodPost && req.URL.Path == "/" && req.URL.Query().Get("create") == "true"
	isConfig := req.Method == http.MethodPost && req.URL.Path == "/config"
	switch {
	case !isInit && !isConfig:
		httpError(w, http.StatusNotFound)
		return
	case len(sv.sets) >= sv.policy.maxSets() || len(sv.sets) >= MaxSetsCeiling: // addSet checks again under r.mu
		setLimitError(w, sv.policy.maxSets())
		return
	}

	var body []byte
	charge := Charge(0) // create=true: one unit, as a check that there is room
	if isConfig {
		var ok bool
		if body, charge, ok = r.readConfig(w, req); !ok {
			return
		}
	} else if !r.ledger.reserve(charge) {
		httpError(w, http.StatusInsufficientStorage)
		return
	}
	defer r.ledger.release(charge)

	next, err := r.addSet(sid)
	switch {
	case errors.Is(err, errSetLimit):
		setLimitError(w, r.cur.Load().policy.maxSets())
		return
	case err != nil:
		r.log.Error("could not create a backup set repository", "set_id", sid, "err", err)
		httpError(w, http.StatusInternalServerError)
		return
	}
	s := next.sets[sid]
	if isConfig {
		r.storeConfig(s.sub, body, charge, w)
		return
	}
	r.serveRepo(next.policy, s, w, req)
}

// setLimitError answers a request that would create a set beyond the
// area's limit n (contracts §23.5.2).
func setLimitError(w http.ResponseWriter, n int) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, "bwf: this server already stores %d backup sets for you, the most it accepts\n", n)
}

// withPath returns a shallow copy of req whose URL path is path, as
// http.StripPrefix does.
func withPath(req *http.Request, path string) *http.Request {
	r2 := new(http.Request)
	*r2 = *req
	u := *req.URL
	u.Path, u.RawPath = path, ""
	r2.URL = &u
	return r2
}

// serveRepo serves one request of one repository under policy p.
func (r *Repo) serveRepo(p Policy, s served, w http.ResponseWriter, req *http.Request) {
	switch {
	case req.URL.Path == "/config" && req.Method == http.MethodPost:
		r.saveConfig(s.sub, w, req)
	case req.Method == http.MethodDelete:
		r.serveDelete(p, s, w, req)
	case req.Method == http.MethodPost && req.URL.Path != "/": // "/" creates the directories
		r.saveObject(s, w, req)
	default:
		s.h.ServeHTTP(w, req)
	}
}

// saveObject hands an upload to rest-server once its size has been
// reserved in the quota. The upload must declare its size (net/http never
// lets the handler read more than Content-Length). An upload that does
// not fit is answered 507 at once, the status restic reports as a full
// repository; one that fits cannot fail for lack of quota later, because
// its reservation is held until it ends.
//
// An object that is held (deleted earlier) is uploaded like any other:
// rest-server verifies that its content matches its name. Only when it
// answered 200 is the held copy dropped (contracts §21.4.6), so a failed
// upload never removes a held file.
func (r *Repo) saveObject(s served, w http.ResponseWriter, req *http.Request) {
	n := req.ContentLength
	if n < 0 {
		httpError(w, http.StatusLengthRequired)
		return
	}
	charge := Charge(n)
	if !r.ledger.reserve(charge) {
		httpError(w, http.StatusInsufficientStorage)
		return
	}
	defer r.ledger.release(charge)
	unlock := r.uploads.lock(s.sub.id + req.URL.Path)
	defer unlock()
	typ, id, isObject := objectOf(req.URL.Path)
	if !isObject {
		s.h.ServeHTTP(w, req) // a completed upload is committed by blobMetric
		return
	}
	rec := &statusRecorder{ResponseWriter: w}
	s.h.ServeHTTP(rec, req)
	if rec.status == 0 || rec.status == http.StatusOK {
		r.dropHeldAfterUpload(s.sub, typ, id)
	}
}

// saveConfig handles POST /config of one repository. Like rest-server it
// never replaces an existing config (403). Unlike rest-server it reads the
// whole body (at most MaxConfigSize) before it touches the disk, then
// writes it to a temporary file and renames that into place, so an
// interrupted upload leaves nothing behind; and it counts the config
// against the quota.
func (r *Repo) saveConfig(sub *subRepo, w http.ResponseWriter, req *http.Request) {
	// An existing config is 403 before the body is read; a missing or too
	// large length is answered first (by readConfig), as in M4.
	if n := req.ContentLength; n >= 0 && n <= MaxConfigSize {
		if _, err := os.Lstat(filepath.Join(sub.dir, "config")); err == nil {
			httpError(w, http.StatusForbidden)
			return
		}
	}
	body, charge, ok := r.readConfig(w, req)
	if !ok {
		return
	}
	defer r.ledger.release(charge)
	r.storeConfig(sub, body, charge, w)
}

// readConfig checks the declared length of a config upload (411 without
// one, 413 above MaxConfigSize), reserves its charge in the quota (507
// when it does not fit) and reads the whole body (400 when it is cut
// short, as rest-server answers a short upload). On success the caller
// holds the reservation and must release it. On failure it has answered
// the request and holds nothing.
func (r *Repo) readConfig(w http.ResponseWriter, req *http.Request) (body []byte, charge int64, ok bool) {
	n := req.ContentLength
	switch {
	case n < 0:
		httpError(w, http.StatusLengthRequired)
		return nil, 0, false
	case n > MaxConfigSize:
		httpError(w, http.StatusRequestEntityTooLarge)
		return nil, 0, false
	}
	charge = Charge(n)
	if !r.ledger.reserve(charge) {
		httpError(w, http.StatusInsufficientStorage)
		return nil, 0, false
	}
	body = make([]byte, n)
	if _, err := io.ReadFull(req.Body, body); err != nil {
		r.ledger.release(charge)
		httpError(w, http.StatusBadRequest)
		return nil, 0, false
	}
	return body, charge, true
}

// storeConfig writes a config whose body has been read and whose charge
// is reserved, unless the repository already has one (403).
func (r *Repo) storeConfig(sub *subRepo, body []byte, charge int64, w http.ResponseWriter) {
	r.configMu.Lock()
	defer r.configMu.Unlock()
	switch err := writeNewFile(filepath.Join(sub.dir, "config"), body); {
	case err == nil:
		r.ledger.commit(sub.id, charge)
	case errors.Is(err, fs.ErrExist):
		httpError(w, http.StatusForbidden)
	case errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT):
		httpError(w, http.StatusInsufficientStorage) // the disk itself is full
	default:
		r.log.Error("could not store a repository config", "err", err)
		httpError(w, http.StatusInternalServerError)
	}
}

// writeNewFile stores data at path unless a file exists there
// (fs.ErrExist): to a temporary file in the same directory first, synced,
// then renamed into place and the directory synced, as rest-server stores
// objects. The caller serialises writers of path. The temporary file's
// name carries uploadTempMarker, so one left by a crash is deleted at the
// next start.
func writeNewFile(path string, data []byte) (err error) {
	if _, err := os.Lstat(path); err == nil {
		return fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp := path + uploadTempMarker + strconv.FormatUint(rand.Uint64(), 10)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, repo.DefaultFileMode)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil && !errors.Is(err, syscall.ENOTSUP) {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// syncDir makes a rename in dir durable. Like rest-server, it ignores
// file systems that cannot sync a directory, and does nothing on Windows,
// where a directory cannot be opened for syncing.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EINVAL) {
		err = nil
	}
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// watchBody puts an upload's body under bodyStallTimeout: the read
// deadline of the connection is set now and pushed forward whenever bytes
// arrive, so a slow upload goes on while a stalled one fails (rest-server
// then deletes its temporary file, and the connection is closed). When
// the body has been read to its end, net/http clears the deadline, so
// storing the upload is not limited by it. If the handler answers without
// reading the body (a 507, say), the deadline also bounds net/http's
// attempt to discard what is left of it. Without a real connection (tests
// with a recorder) it does nothing.
func watchBody(w http.ResponseWriter, req *http.Request) {
	if req.ContentLength == 0 || req.Body == nil || req.Body == http.NoBody {
		return
	}
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(bodyStallTimeout)); err != nil {
		return
	}
	req.Body = &progressBody{ReadCloser: req.Body, rc: rc}
}

// progressBody is a request body that keeps its connection's read deadline
// bodyStallTimeout ahead of the last byte received (see watchBody).
type progressBody struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (b *progressBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 && err == nil {
		_ = b.rc.SetReadDeadline(time.Now().Add(bodyStallTimeout))
	}
	// At the end of the body (io.EOF) net/http clears the deadline itself
	// when it starts watching the connection for the client going away
	// (TestBodyDeadlineClearedAtEnd). After any other error the deadline
	// stays as it is (it has passed, or soon will), so that net/http
	// cannot block on this connection any more either.
	return n, err
}

// track adds c to the repository's open connections, unless the partner
// already has MaxConnsPerRepo of them.
func (r *Repo) track(c net.Conn) (*trackedConn, bool) {
	r.connMu.Lock()
	defer r.connMu.Unlock()
	if r.conns == nil || len(r.conns) >= MaxConnsPerRepo {
		return nil, false
	}
	tc := &trackedConn{Conn: c, repo: r}
	r.conns[tc] = struct{}{}
	return tc, true
}

func (r *Repo) untrack(c *trackedConn) {
	r.connMu.Lock()
	defer r.connMu.Unlock()
	delete(r.conns, c)
}

// openConns returns how many connections the partner has open.
func (r *Repo) openConns() int {
	r.connMu.Lock()
	defer r.connMu.Unlock()
	return len(r.conns)
}

// closeConns closes every open connection of this partner and accepts no
// more (Service.Remove, Service.Close).
func (r *Repo) closeConns() {
	r.connMu.Lock()
	conns := r.conns
	r.conns = nil
	r.connMu.Unlock()
	for c := range conns {
		c.Conn.Close()
	}
}

// httpError writes a plain-text error in rest-server's style.
func httpError(w http.ResponseWriter, code int) {
	http.Error(w, http.StatusText(code), code)
}
