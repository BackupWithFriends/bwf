// Package storage is the box's storage service for its partners (plan §8.1,
// §9.3, contracts §17.2): one restic REST repository per partner, served
// inside the tunnel on [own tunnel address]:8000.
//
// The caller is identified only by the source address of its TCP
// connection. WireGuard delivers a packet into the netstack only if its
// source address is in the sending peer's AllowedIPs, and every peer has
// exactly its own derived /128 (plan §4), so the source address names the
// partner. The service maps that address to the partner's pairing ID and
// serves the repository in <dir>/<pairing_id>/. The request path never
// chooses a directory, so a partner cannot reach another partner's
// repository, and a source that is not a partner never gets as far as the
// file system.
//
// The restic REST protocol itself is implemented by rest-server's repo
// package; this package adds the routing, the holding area that every
// delete of an object goes to (contracts §21.4, which replaced the prune
// window), the quota, and the disk accounting.
package storage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
)

// Port is the storage service's TCP port on the box's tunnel address
// (contracts §1).
const Port = 8000

// Multi-set storage (contracts §19.5, §23.5). A partner's area holds its
// "default" repository (M4, served at /) and up to MaxSetsCeiling set
// repositories under sets/<set_id>/ (served at /sets/<set_id>/); it may
// create a new one while it has fewer than its Policy.MaxSets.
const (
	// DefaultRepoID is the id of the repository at the area's root.
	DefaultRepoID = "default"
	// SetsDir is the directory, and the URL path segment, that holds the
	// set repositories. It is the only name in an area bwf reserves:
	// restic's repository root holds only "config" and the five type
	// directories, and rest-server's router accepts no other path.
	SetsDir = "sets"
	// LegacyMaxSets is what an M5b..M7 box accepts per partner, and
	// Policy.MaxSets when it is 0 (contracts §23.5.1).
	LegacyMaxSets = 15
)

// MaxSetsCeiling is the most set repositories an area serves (contracts
// §23.5.3): sets beyond it, which only a hand edit can make, are logged
// and not served. control.MaxRepositoriesCeiling is 1 + it. It is a
// variable only so that tests can lower it (to test the ceiling without
// 1024 directories); set it before any area is added, never while a box
// runs.
var MaxSetsCeiling = 1024

// ValidSetID reports whether id is a set id: exactly 32 lowercase hex
// characters. The id becomes a directory name, so this is what keeps a
// set inside sets/: it cannot contain "/", "." or anything else.
func ValidSetID(id string) bool { return validID(id) }

// MaxConnsPerRepo limits how many connections one partner may hold open at
// once. restic uses 5 by default (-o rest.connections); the limit only
// stops a misbehaving partner from using up this box's file descriptors.
const MaxConnsPerRepo = 32

// Service routes storage requests to the calling partner's repository.
// Make it with New. It is safe for concurrent use.
type Service struct {
	dir string
	log *slog.Logger

	mu       sync.RWMutex
	byID     map[string]*Repo
	bySource map[netip.Addr]*Repo
	// Devices' repositories (contracts §24.7), in maps of their own: a
	// device's address never identifies a pairing, and the reverse.
	devByID     map[string]*DeviceRepo
	devBySource map[netip.Addr]*DeviceRepo
	closed      bool
	lns         []net.Listener // listeners passed to Serve, closed by Close
}

// New returns a service whose repositories live in dir (<data>/repos). It
// creates dir with mode 0700 if it does not exist.
func New(dir string, logger *slog.Logger) (*Service, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("storage: create %s: %w", dir, err)
	}
	return &Service{
		dir:      dir,
		log:      logger.With("component", "storage"),
		byID:     make(map[string]*Repo),
		bySource: make(map[netip.Addr]*Repo),
	}, nil
}

// validID reports whether id has the form of a state pairing ID: 32
// lowercase hex characters (contracts §9.2). The ID becomes a directory
// name, so this is what keeps it inside dir.
func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range []byte(id) {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// Add registers the repository of pairing id, served to the partner whose
// tunnel address is partner. It creates <dir>/<id> (mode 0700) if needed,
// deletes temporary files of uploads cut off by an earlier stop, and
// measures how much the partner already stores there, in one walk that
// ctx can cancel. Add refuses an ID or a source address that is already
// registered: Remove the old one first.
//
// rule is how held files are treated until the daemon sets another
// (Repo.SetHoldRule), and h the daemon's callbacks (contracts §21.4.7).
func (s *Service) Add(ctx context.Context, id string, partner netip.Addr, p Policy, rule HoldRule, h Hooks) (*Repo, error) {
	if !validID(id) {
		return nil, errors.New("storage: invalid pairing ID")
	}
	partner = partner.Unmap()
	if !partner.IsValid() {
		return nil, errors.New("storage: invalid partner address")
	}
	// Check before the (possibly slow) scan, and again under the lock.
	if err := s.checkFree(id, partner); err != nil {
		return nil, err
	}
	r, err := newRepo(ctx, id, filepath.Join(s.dir, id), partner, p, rule, h, s.log)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("storage: service closed")
	}
	if err := s.checkFreeLocked(id, partner); err != nil {
		return nil, err
	}
	s.byID[id] = r
	s.bySource[partner] = r
	s.log.Info("serving a partner's repository", "partner_id", id, "tunnel_address", partner,
		"refuse_deletes", p.RefuseDeletes, "quota_bytes", p.QuotaBytes, "used_bytes", r.UsedBytes())
	return r, nil
}

func (s *Service) checkFree(id string, partner netip.Addr) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.checkFreeLocked(id, partner)
}

func (s *Service) checkFreeLocked(id string, partner netip.Addr) error {
	if _, ok := s.byID[id]; ok {
		return errors.New("storage: repository already registered for this pairing")
	}
	if _, ok := s.bySource[partner]; ok {
		return errors.New("storage: another pairing already uses this tunnel address")
	}
	if _, ok := s.devBySource[partner]; ok {
		return errors.New("storage: a device already uses this tunnel address")
	}
	return nil
}

// Remove stops serving pairing id's repository and closes the partner's
// open connections. The files stay on disk (deleting them belongs to the
// grace period, plan §9.2). Removing an unknown ID does nothing.
func (s *Service) Remove(id string) {
	s.mu.Lock()
	r := s.byID[id]
	if r != nil {
		delete(s.byID, id)
		delete(s.bySource, r.partner)
	}
	s.mu.Unlock()
	if r != nil {
		r.closeConns()
		s.log.Info("stopped serving a partner's repository", "partner_id", id)
	}
}

// RemoveDirIfEmpty deletes <dir>/<id> if it holds no file: the area Add
// created for a pairing that was dropped before its partner stored
// anything. Empty directories in it (the layout of a restic init whose
// config never arrived, an empty sets/) do not count as contents. An area
// with any file in it is kept as it is.
func (s *Service) RemoveDirIfEmpty(id string) error {
	if !validID(id) {
		return errors.New("storage: invalid pairing ID")
	}
	s.mu.RLock()
	_, inUse := s.byID[id]
	s.mu.RUnlock()
	if inUse {
		return errors.New("storage: repository still registered")
	}
	_, err := removeEmptyTree(filepath.Join(s.dir, id))
	return err
}

// Repo returns pairing id's repository, or nil.
func (s *Service) Repo(id string) *Repo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.byID[id]
}

// repoFor returns the repository of the partner at addr, or nil.
func (s *Service) repoFor(addr netip.Addr) *Repo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.bySource[addr.Unmap()]
}

// RescanAll measures every repository afresh, correcting drift in the
// incremental accounting (plan §9.3). The daemon calls it once a day. It
// returns the IDs of the repositories it could not measure: busy ones
// (ErrBusy, logged at Debug) and ones whose walk failed (logged at Warn).
func (s *Service) RescanAll() (failed []string) {
	s.mu.RLock()
	repos := make([]*Repo, 0, len(s.byID))
	for _, r := range s.byID {
		repos = append(repos, r)
	}
	devs := make([]*DeviceRepo, 0, len(s.devByID))
	for _, d := range s.devByID {
		devs = append(devs, d)
	}
	s.mu.RUnlock()
	// Device repositories too (contracts §24.7.5).
	for _, d := range devs {
		if err := d.Rescan(); err != nil {
			s.log.Debug("could not measure a device's repository; will retry", "device_id", d.id, "err", err)
			failed = append(failed, d.id)
		}
	}
	for _, r := range repos {
		err := r.Rescan()
		switch {
		case err == nil:
			continue
		case errors.Is(err, ErrBusy):
			s.log.Debug("a partner's repository was too busy to measure; will retry", "partner_id", r.id)
		default:
			s.log.Warn("could not measure a partner's repository", "partner_id", r.id, "err", err)
		}
		failed = append(failed, r.id)
	}
	return failed
}

// ServeHTTP serves one request from the partner whose tunnel address is
// the request's source address. A source that is not a partner gets 403
// and nothing else: Serve already closes such connections, so this only
// happens when a pairing is removed while its connection is open, or when
// the handler is used without Serve.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var repo *Repo
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		repo = s.repoFor(ap.Addr())
		if repo == nil {
			if d := s.deviceFor(ap.Addr()); d != nil {
				d.ServeHTTP(w, r)
				return
			}
		}
	}
	if repo == nil {
		s.log.Debug("storage request from an address that is not a partner refused")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("this address is not a partner of this box\n"))
		return
	}
	repo.ServeHTTP(w, r)
}

// Serve accepts connections on ln (the netstack listener on
// [tunnel address]:8000) and serves them until ln is closed or Close is
// called. A connection whose source is not a partner, or that would take
// its partner over MaxConnsPerRepo, is closed at once, before anything is
// read from it.
func (s *Service) Serve(ln net.Listener) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		ln.Close()
		return http.ErrServerClosed
	}
	s.lns = append(s.lns, ln)
	s.mu.Unlock()

	srv := &http.Server{
		Handler: s,
		// No ReadTimeout or WriteTimeout: uploading or downloading one
		// pack over a slow home link can take minutes. Idle and header
		// timeouts still free connections that do nothing, and an upload
		// whose body stalls fails after bodyStallTimeout (watchBody).
		// A download to a partner that vanished ends when TCP gives up
		// retransmitting.
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          discardLog,
	}
	err := srv.Serve(&filterListener{Listener: ln, s: s})
	srv.Close() // closes the connections it still tracks
	return err
}

// Close stops every listener given to Serve and closes every partner's
// connections. Registered repositories stay registered but are not
// reachable any more.
func (s *Service) Close() error {
	s.mu.Lock()
	s.closed = true
	lns := s.lns
	s.lns = nil
	repos := make([]*Repo, 0, len(s.byID))
	for _, r := range s.byID {
		repos = append(repos, r)
	}
	devs := make([]*DeviceRepo, 0, len(s.devByID))
	for _, d := range s.devByID {
		devs = append(devs, d)
	}
	s.mu.Unlock()
	for _, ln := range lns {
		ln.Close()
	}
	for _, r := range repos {
		r.closeConns()
	}
	for _, d := range devs {
		d.closeAll()
	}
	return nil
}

// filterListener drops connections from sources that are not partners,
// and tracks the others per repository so that Remove can close them.
type filterListener struct {
	net.Listener
	s *Service
}

func (l *filterListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		var repo *Repo
		if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil {
			repo = l.s.repoFor(ap.Addr())
			if repo == nil {
				if d := l.s.deviceFor(ap.Addr()); d != nil {
					dc, ok := d.track(c)
					if !ok {
						l.s.log.Debug("storage connection over the per-device limit closed", "device_id", d.id)
						c.Close()
						continue
					}
					return dc, nil
				}
			}
		}
		if repo == nil {
			l.s.log.Debug("storage connection from an address that is not a partner closed")
			c.Close()
			continue
		}
		tc, ok := repo.track(c)
		if !ok {
			l.s.log.Debug("storage connection over the per-partner limit closed", "partner_id", repo.id)
			c.Close()
			continue
		}
		return tc, nil
	}
}

// trackedConn removes itself from its repository's connection set when
// closed.
type trackedConn struct {
	net.Conn
	repo *Repo
	once sync.Once
}

// CloseWrite passes a half-close on to the underlying connection. net/http
// uses it when it answers a request whose body it will not read (507 over
// quota): it sends its answer, half-closes, and waits a moment before
// closing, so that the client reads the answer before the connection is
// reset. Without this method, embedding net.Conn would hide the netstack
// connection's CloseWrite.
func (c *trackedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (c *trackedConn) Close() error {
	c.once.Do(func() { c.repo.untrack(c) })
	return c.Conn.Close()
}
