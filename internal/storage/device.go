package storage

// A device's repository on its box (contracts §24.7): the device set's
// local repository, served at "/" to that device only, append-only and
// gated by the device's sessions. The rules are applied here, before
// rest-server's handler sees the request.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/restic/rest-server/repo"
)

// DeviceAccess is what a device may do right now, from its sessions.
type DeviceAccess int

const (
	DeviceNone   DeviceAccess = iota // no session: everything 403
	DeviceRead                       // a read session
	DeviceBackup                     // a backup session (read rights included)
)

// DevicePolicy is a device repository's policy.
type DevicePolicy struct {
	QuotaBytes uint64 // this device's quota; 0 = none (§24.7.5)
}

// The sentences restic prints for a refusal (contracts §24.7.2).
const (
	msgNoSession   = "bwf: no backup session is open for this computer"
	msgAppendOnly  = "bwf: a client cannot delete or overwrite backups on its server"
	msgKeysConfig  = "bwf: a client cannot change its repository's keys or config"
	msgDeviceQuota = "bwf: this computer's space on the server is full (%s)"
	msgDeviceCap   = "bwf: the server's space for clients is full"
)

// devicePathRE is every path a device may name: the config, a type
// directory (listing), or an object of 64 lowercase hex characters. It is
// matched against the decoded path; a request with an escaped path
// (RawPath set) is refused before, so "/../", "//" and "/sets/..." never
// match.
var devicePathRE = regexp.MustCompile(`^/(?:config|(data|index|keys|locks|snapshots)/([0-9a-f]{64})?)$`)

// DeviceRepo is one device's repository. Make it with Service.AddDevice.
type DeviceRepo struct {
	id     string
	device netip.Addr
	dir    string
	h      *repo.Handler
	access func() DeviceAccess
	cap    func() uint64

	mu       sync.Mutex
	policy   DevicePolicy
	used     int64 // committed charge
	files    int64
	resBytes int64 // reservations of uploads in progress
	gen      uint64

	connMu sync.Mutex
	conns  map[*deviceConn]struct{}

	onFull func(byCap bool) // see SetOnFull; guarded by mu

	// uploads serialises uploads of one path, so that two concurrent
	// POSTs of the same new object cannot both pass rest-server's
	// existence check and both be counted.
	uploads keyLocks
}

// Lock files outside the quota (see save): a read session must be able to
// take its lock when the device's space is full, or the owner could not
// even list or restore. Bounded so that lock files cannot fill the box.
const (
	maxFreeLockSize  = 4096
	maxFreeLockFiles = 64
)

// SetOnFull sets a function called after an upload was refused for the
// device's quota or the box-wide cap (the device_store_full warning).
//
// byCap tells which refused it: false for the device's own quota, true
// for the box-wide cap (the device's text differs, contracts §25.2).
func (d *DeviceRepo) SetOnFull(fn func(byCap bool)) {
	d.mu.Lock()
	d.onFull = fn
	d.mu.Unlock()
}

// AddDevice serves repoDir to the device whose tunnel address is device.
// access is called on every request (cheap, no I/O); cap reports the room
// left under the box-wide device cap (§24.7.5), math.MaxUint64 when there
// is none. The repository is measured once (ctx can cancel the walk).
func (s *Service) AddDevice(ctx context.Context, id string, device netip.Addr, repoDir string,
	p DevicePolicy, access func() DeviceAccess, cap func() uint64) (*DeviceRepo, error) {
	if !validID(id) {
		return nil, errors.New("storage: invalid client ID")
	}
	device = device.Unmap()
	if !device.IsValid() || access == nil {
		return nil, errors.New("storage: invalid client address or no access function")
	}
	if cap == nil {
		cap = func() uint64 { return math.MaxUint64 }
	}
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		return nil, fmt.Errorf("storage: create %s: %w", repoDir, err)
	}
	d := &DeviceRepo{id: id, device: device, dir: repoDir, access: access, cap: cap, policy: p,
		conns: make(map[*deviceConn]struct{})}
	h, err := repo.New(repoDir, repo.Options{
		AppendOnly: true, // rest-server itself removes only lock files
		BlobMetricFunc: func(_ string, op repo.BlobOperation, n uint64) {
			d.blobMetric(op, n)
		},
	})
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	d.h = h
	used, files, err := scan(ctx, repoDir, true)
	if err != nil {
		return nil, fmt.Errorf("storage: measure the client repository: %w", err)
	}
	d.used, d.files = used, files
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("storage: service closed")
	}
	if s.devByID == nil {
		s.devByID = make(map[string]*DeviceRepo)
		s.devBySource = make(map[netip.Addr]*DeviceRepo)
	}
	if _, ok := s.devByID[id]; ok {
		return nil, errors.New("storage: repository already registered for this client")
	}
	if _, ok := s.devBySource[device]; ok {
		return nil, errors.New("storage: another client already uses this tunnel address")
	}
	if _, ok := s.bySource[device]; ok {
		return nil, errors.New("storage: a friend already uses this tunnel address")
	}
	s.devByID[id] = d
	s.devBySource[device] = d
	s.log.Info("serving a client's repository", "device_id", id, "tunnel_address", device, "used_bytes", used)
	return d, nil
}

// RemoveDevice stops serving a device and closes its open connections.
// The files stay. Removing an unknown id does nothing.
func (s *Service) RemoveDevice(id string) {
	s.mu.Lock()
	d := s.devByID[id]
	if d != nil {
		delete(s.devByID, id)
		delete(s.devBySource, d.device)
	}
	s.mu.Unlock()
	if d != nil {
		d.closeAll()
		s.log.Info("stopped serving a client's repository", "device_id", id)
	}
}

// Device returns a device's repository, or nil.
func (s *Service) Device(id string) *DeviceRepo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.devByID[id]
}

// DeviceUsage returns the summed usage of every device repository (the
// box-wide cap counts it).
func (s *Service) DeviceUsage() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var n uint64
	for _, d := range s.devByID {
		u, _ := d.Usage()
		n += u
	}
	return n
}

func (s *Service) deviceFor(addr netip.Addr) *DeviceRepo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.devBySource[addr.Unmap()]
}

// CloseConns closes the device's open storage connections; new ones are
// still accepted (the next session).
func (d *DeviceRepo) CloseConns() {
	d.connMu.Lock()
	conns := d.conns
	d.conns = make(map[*deviceConn]struct{})
	d.connMu.Unlock()
	for c := range conns {
		c.Conn.Close()
	}
}

// closeAll closes every connection and accepts no more (RemoveDevice).
func (d *DeviceRepo) closeAll() {
	d.connMu.Lock()
	conns := d.conns
	d.conns = nil
	d.connMu.Unlock()
	for c := range conns {
		c.Conn.Close()
	}
}

func (d *DeviceRepo) track(c net.Conn) (*deviceConn, bool) {
	d.connMu.Lock()
	defer d.connMu.Unlock()
	if d.conns == nil || len(d.conns) >= MaxConnsPerRepo {
		return nil, false
	}
	dc := &deviceConn{Conn: c, d: d}
	d.conns[dc] = struct{}{}
	return dc, true
}

func (d *DeviceRepo) untrack(c *deviceConn) {
	d.connMu.Lock()
	defer d.connMu.Unlock()
	delete(d.conns, c)
}

// Usage returns the committed charge and file count (§24.7.5).
func (d *DeviceRepo) Usage() (used uint64, files int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return uint64(max(d.used, 0)), d.files
}

// SetPolicy replaces the device's policy (its quota).
func (d *DeviceRepo) SetPolicy(p DevicePolicy) {
	d.mu.Lock()
	d.policy = p
	d.mu.Unlock()
}

// Rescan measures the repository afresh (after a box operation that wrote
// or deleted in it). A walk during which an upload completed is repeated.
func (d *DeviceRepo) Rescan() error {
	for range rescanAttempts {
		d.mu.Lock()
		gen := d.gen
		d.mu.Unlock()
		used, files, err := scan(context.Background(), d.dir, false)
		if err != nil {
			return fmt.Errorf("storage: measure the client repository: %w", err)
		}
		d.mu.Lock()
		if d.gen == gen {
			d.used, d.files = used, files
			d.mu.Unlock()
			return nil
		}
		d.mu.Unlock()
	}
	return ErrBusy
}

func (d *DeviceRepo) blobMetric(op repo.BlobOperation, n uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch op {
	case repo.BlobWrite:
		d.used += Charge(int64(n))
		d.files++
	case repo.BlobDelete:
		d.used -= Charge(int64(n))
		d.files--
	}
	d.gen++
}

// reserve reserves room for an upload of the given charge under the
// device's quota and the box-wide cap. It returns the refusal sentence
// ("" when it fits).
func (d *DeviceRepo) reserve(charge int64) string {
	// The cap function may read every device's usage (Service.DeviceUsage,
	// which takes d.mu), so it is called before d.mu is taken.
	room := d.cap()
	d.mu.Lock()
	defer d.mu.Unlock()
	if q := d.policy.QuotaBytes; q > 0 && uint64(d.used+d.resBytes+charge) > q {
		return fmt.Sprintf(msgDeviceQuota, humanGB(q))
	}
	if room != math.MaxUint64 && uint64(d.resBytes+charge) > room {
		return msgDeviceCap
	}
	d.resBytes += charge
	return ""
}

func (d *DeviceRepo) release(charge int64) {
	d.mu.Lock()
	d.resBytes -= charge
	d.mu.Unlock()
}

func humanGB(n uint64) string {
	return fmt.Sprintf("%.1f GB", float64(n)/1e9)
}

// lockFiles counts the files in locks/ (a short directory).
func (d *DeviceRepo) lockFiles() int {
	es, err := os.ReadDir(filepath.Join(d.dir, "locks"))
	if err != nil {
		return 0
	}
	return len(es)
}

// objectPath is where rest-server keeps an object (data in a subdirectory
// named after the id's first two characters).
func (d *DeviceRepo) objectPath(typ, id string) string {
	if typ == "data" {
		return filepath.Join(d.dir, typ, id[:2], id)
	}
	return filepath.Join(d.dir, typ, id)
}

func refuseText(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(msg + "\n"))
}

// ServeHTTP applies the append-only device policy (contracts §24.7.2) and
// passes what it allows to rest-server.
func (d *DeviceRepo) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	access := d.access()
	if access == DeviceNone {
		refuseText(w, http.StatusForbidden, msgNoSession)
		return
	}
	if req.URL.RawPath != "" {
		http.NotFound(w, req)
		return
	}
	p := req.URL.Path
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete:
	default:
		w.Header().Set("Allow", "GET, HEAD, POST, DELETE")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	if p == "/" && req.Method == http.MethodPost {
		refuseText(w, http.StatusForbidden, msgKeysConfig) // init: the box made the repository
		return
	}
	m := devicePathRE.FindStringSubmatch(p)
	if m == nil {
		http.NotFound(w, req)
		return
	}
	typ, id := m[1], m[2]
	switch {
	case req.Method == http.MethodDelete && typ != "locks":
		refuseText(w, http.StatusForbidden, msgAppendOnly) // config, listings and objects alike
	case p == "/config":
		switch req.Method {
		case http.MethodGet, http.MethodHead:
			d.h.ServeHTTP(w, req)
		default:
			refuseText(w, http.StatusForbidden, msgKeysConfig)
		}
	case id == "": // a type directory: listing only
		if req.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		d.h.ServeHTTP(w, req)
	case req.Method == http.MethodGet || req.Method == http.MethodHead:
		d.h.ServeHTTP(w, req)
	case typ == "locks": // POST and DELETE of lock files, read or backup
		if req.Method == http.MethodPost {
			d.save(w, req, true)
			return
		}
		d.h.ServeHTTP(w, req)
	case typ == "keys":
		refuseText(w, http.StatusForbidden, msgKeysConfig)
	default: // POST data, index or snapshots
		if _, err := os.Lstat(d.objectPath(typ, id)); err == nil {
			refuseText(w, http.StatusForbidden, msgAppendOnly)
			return
		}
		if access != DeviceBackup {
			refuseText(w, http.StatusForbidden, msgNoSession) // a read session adds nothing
			return
		}
		d.save(w, req, false)
	}
}

// save reserves the upload's room and hands it to rest-server, which
// checks the content's SHA-256 against the name, writes a temporary file
// and renames it. Uploads of one path run one at a time, so rest-server's
// "already exists" check (403) sees a concurrent twin's file.
//
// A small lock file (lock) is stored even when the quota or the cap is
// reached, while fewer than maxFreeLockFiles exist: restic takes a lock
// for snapshots, ls and restore too. It is still counted.
func (d *DeviceRepo) save(w http.ResponseWriter, req *http.Request, lock bool) {
	n := req.ContentLength
	if n < 0 {
		httpError(w, http.StatusLengthRequired)
		return
	}
	watchBody(w, req)
	unlock := d.uploads.lock(req.URL.Path)
	defer unlock()
	if lock && n <= maxFreeLockSize && d.lockFiles() < maxFreeLockFiles {
		d.h.ServeHTTP(w, req)
		return
	}
	charge := Charge(n)
	if msg := d.reserve(charge); msg != "" {
		d.mu.Lock()
		fn := d.onFull
		d.mu.Unlock()
		if fn != nil {
			fn(msg == msgDeviceCap)
		}
		refuseText(w, http.StatusInsufficientStorage, msg)
		return
	}
	defer d.release(charge)
	d.h.ServeHTTP(w, req)
}

// deviceConn removes itself from its device's connection set when closed.
type deviceConn struct {
	net.Conn
	d    *DeviceRepo
	once sync.Once
}

func (c *deviceConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (c *deviceConn) Close() error {
	c.once.Do(func() { c.d.untrack(c) })
	return c.Conn.Close()
}
