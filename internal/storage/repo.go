package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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

// Policy is what a partner may do with its repository on this box.
type Policy struct {
	// AppendOnly refuses deletes, except of lock files, which restic
	// removes after every operation (plan §8.1, §15 item 5).
	AppendOnly bool
	// QuotaBytes is the space this box offered the partner (state
	// quota_offered_bytes). 0 means nothing can be stored.
	QuotaBytes uint64
}

// Repo is one partner's repository: its directory, policy, quota and
// accounting. The rest-server handler that serves it is rebuilt when the
// policy changes and swapped in atomically, so a policy change needs no
// restart and does not disturb open connections.
type Repo struct {
	id      string
	dir     string
	partner netip.Addr
	log     *slog.Logger

	// ledger counts what is stored and enforces the quota (ledger.go). The
	// handlers report completed uploads and deletes to it through
	// rest-server's blob metric callback.
	ledger ledger
	// fsyncWarning is shared by the handlers, so rest-server's "fsync is
	// not supported" warning is logged once per repository. rest-server
	// dereferences it without a nil check.
	fsyncWarning *sync.Once

	mu  sync.Mutex // serialises policy changes
	cur atomic.Pointer[policyHandler]

	// configMu serialises the config writes and deletes, which bwf
	// handles itself (saveConfig, deleteConfig).
	configMu sync.Mutex

	connMu sync.Mutex
	conns  map[*trackedConn]struct{}

	// snaps caches the newest snapshot time for Status (status.go).
	snaps snapshotCache
}

// policyHandler is a rest-server handler together with the policy it was
// built with.
type policyHandler struct {
	policy Policy
	h      *repo.Handler
}

// newRepo creates the repository directory if needed, deletes the
// temporary files of uploads cut off by an earlier stop, measures what is
// stored (one walk), and builds the handler.
func newRepo(ctx context.Context, id, dir string, partner netip.Addr, p Policy, logger *slog.Logger) (*Repo, error) {
	if p.QuotaBytes > maxQuota {
		return nil, errors.New("storage: quota too large")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("storage: create the repository directory: %w", err)
	}
	used, files, err := scan(ctx, dir, true)
	if err != nil {
		return nil, fmt.Errorf("storage: measure the repository: %w", err)
	}
	r := &Repo{
		id:           id,
		dir:          dir,
		partner:      partner,
		log:          logger.With("partner_id", id),
		fsyncWarning: new(sync.Once),
		conns:        make(map[*trackedConn]struct{}),
	}
	r.ledger.init(p.QuotaBytes, used, files)
	if err := r.setPolicy(p); err != nil {
		return nil, err
	}
	return r, nil
}

// ID returns the pairing ID.
func (r *Repo) ID() string { return r.id }

// Dir returns the repository directory, <data>/repos/<pairing_id>.
func (r *Repo) Dir() string { return r.dir }

// Policy returns the current policy.
func (r *Repo) Policy() Policy { return r.cur.Load().policy }

// SetAppendOnly turns append-only on or off at once. Requests already
// running finish under the old policy; every later request, also on a
// connection that is already open, gets the new one. This is the storage
// side of the prune window (plan §9.1, M7).
func (r *Repo) SetAppendOnly(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.cur.Load().policy
	if p.AppendOnly == on {
		return
	}
	p.AppendOnly = on
	if err := r.setPolicyLocked(p); err != nil {
		// repo.New fails only for an empty path; cannot happen.
		r.log.Error("could not change the repository policy", "err", err)
		return
	}
	r.log.Info("repository policy changed", "append_only", on)
}

func (r *Repo) setPolicy(p Policy) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.setPolicyLocked(p)
}

// setPolicyLocked builds a rest-server handler for p and makes it current.
// The quota in p must be the one the ledger was made with.
func (r *Repo) setPolicyLocked(p Policy) error {
	h, err := repo.New(r.dir, repo.Options{
		AppendOnly:     p.AppendOnly,
		BlobMetricFunc: r.blobMetric,
		FsyncWarning:   r.fsyncWarning,
	})
	if err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	r.cur.Store(&policyHandler{policy: p, h: h})
	return nil
}

// blobMetric is rest-server's report of a completed operation. It reports
// a write only after the object has been stored under its final name, and
// a delete only when its own os.Remove succeeded, with the size the file
// had; so each stored or deleted object is counted exactly once, also
// when deletes of the same object race.
func (r *Repo) blobMetric(_ string, op repo.BlobOperation, n uint64) {
	switch op {
	case repo.BlobWrite:
		r.ledger.commit(Charge(int64(n)))
	case repo.BlobDelete:
		r.ledger.remove(Charge(int64(n)))
	}
}

// UsedBytes returns how much the partner's stored files count against its
// quota (plan §9.3): each regular file's size rounded up to whole 4 KiB
// allocation units (Charge). Uploads in progress are not included.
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
		used, files, err := scan(context.Background(), r.dir, false)
		if err != nil {
			return fmt.Errorf("storage: measure the repository: %w", err)
		}
		if rescanWalked != nil {
			rescanWalked()
		}
		if old, ok := r.ledger.setIfUnchanged(gen, used, files); ok {
			if old != used {
				r.log.Debug("repository usage corrected by a rescan", "delta_bytes", used-old, "used_bytes", used)
			}
			return nil
		}
	}
	return ErrBusy
}

// ServeHTTP serves one request of this repository's partner.
//
// rest-server implements the restic REST protocol. Around it, bwf
// enforces the quota on every upload before anything is written, writes
// and deletes the config file itself (rest-server can leave a truncated
// config behind, which an append-only partner could then never replace),
// and limits how long an upload body may stall.
func (r *Repo) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	ph := r.cur.Load()
	if req.Method == http.MethodPost {
		watchBody(w, req)
	}
	switch {
	case req.URL.Path == "/config" && req.Method == http.MethodPost:
		r.saveConfig(w, req)
	case req.URL.Path == "/config" && req.Method == http.MethodDelete:
		r.deleteConfig(ph, w)
	case req.Method == http.MethodPost && req.URL.Path != "/": // "/" creates the directories
		r.saveObject(ph, w, req)
	default:
		ph.h.ServeHTTP(w, req)
	}
}

// saveObject hands an upload to rest-server once its size has been
// reserved in the quota. The upload must declare its size (net/http never
// lets the handler read more than Content-Length). An upload that does
// not fit is answered 507 at once, the status restic reports as a full
// repository; one that fits cannot fail for lack of quota later, because
// its reservation is held until it ends.
func (r *Repo) saveObject(ph *policyHandler, w http.ResponseWriter, req *http.Request) {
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
	ph.h.ServeHTTP(w, req) // a completed upload is committed by blobMetric
}

// saveConfig handles POST /config. Like rest-server it never replaces an
// existing config (403). Unlike rest-server it reads the whole body (at
// most MaxConfigSize) before it touches the disk, then writes it to a
// temporary file and renames that into place, so an interrupted upload
// leaves nothing behind; and it counts the config against the quota.
func (r *Repo) saveConfig(w http.ResponseWriter, req *http.Request) {
	n := req.ContentLength
	switch {
	case n < 0:
		httpError(w, http.StatusLengthRequired)
		return
	case n > MaxConfigSize:
		httpError(w, http.StatusRequestEntityTooLarge)
		return
	}
	path := filepath.Join(r.dir, "config")
	if _, err := os.Lstat(path); err == nil {
		httpError(w, http.StatusForbidden)
		return
	}
	charge := Charge(n)
	if !r.ledger.reserve(charge) {
		httpError(w, http.StatusInsufficientStorage)
		return
	}
	defer r.ledger.release(charge)

	body := make([]byte, n)
	if _, err := io.ReadFull(req.Body, body); err != nil {
		httpError(w, http.StatusBadRequest) // as rest-server answers a short upload
		return
	}

	r.configMu.Lock()
	defer r.configMu.Unlock()
	switch err := writeNewFile(path, body); {
	case err == nil:
		r.ledger.commit(charge)
	case errors.Is(err, fs.ErrExist):
		httpError(w, http.StatusForbidden)
	case errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT):
		httpError(w, http.StatusInsufficientStorage) // the disk itself is full
	default:
		r.log.Error("could not store a repository config", "err", err)
		httpError(w, http.StatusInternalServerError)
	}
}

// deleteConfig handles DELETE /config: 403 while append-only; otherwise
// the config is deleted and stops counting, only if this request deleted
// it. Deleting a config that does not exist succeeds, as in rest-server
// (restic retries requests).
func (r *Repo) deleteConfig(ph *policyHandler, w http.ResponseWriter) {
	if ph.policy.AppendOnly {
		httpError(w, http.StatusForbidden)
		return
	}
	r.configMu.Lock()
	defer r.configMu.Unlock()
	path := filepath.Join(r.dir, "config")
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil {
		err = os.Remove(path)
	}
	switch {
	case err == nil:
		r.ledger.remove(Charge(fi.Size()))
	case errors.Is(err, fs.ErrNotExist):
	default:
		r.log.Error("could not delete a repository config", "err", err)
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
