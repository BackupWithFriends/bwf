package daemon

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/forwarder"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/storage"
)

// Storage and forwarder intervals (contracts §17). Variables so that tests
// in this package can shorten them.
var (
	// storageRescanInterval: a full walk of every repository corrects
	// drift in the running byte counts (plan §9.3).
	storageRescanInterval = 24 * time.Hour
	// storageRescanRetry: how soon a repository that could not be
	// measured (too busy, see storage.Repo.Rescan) is tried again.
	storageRescanRetry = 10 * time.Minute
	// forwarderRetry: how often a forwarder that could not listen (its
	// port taken by another program) tries again.
	forwarderRetry = 30 * time.Second
	// storageRetryMin and storageRetryMax bound the back-off of a
	// repository that could not be served (storageLoop).
	storageRetryMin = 30 * time.Second
	storageRetryMax = 10 * time.Minute
)

// ReposDir is the directory, inside the data directory, that holds one
// restic repository per partner (plan §13): <data>/repos/<pairing_id>/.
const ReposDir = "repos"

// startStorage creates the storage service and serves it inside the
// netstack on [tunnel address]:8000 (contracts §17.2). Repositories are
// added per pairing by startManager.
func (d *Daemon) startStorage() error {
	svc, err := storage.New(filepath.Join(d.cfg.DataDir, ReposDir), d.log)
	if err != nil {
		return err
	}
	ln, err := d.tun.Net().ListenTCPAddrPort(netip.AddrPortFrom(d.tun.Address(), storage.Port))
	if err != nil {
		return fmt.Errorf("cannot listen for storage inside the tunnel: %w", err)
	}
	d.storage = svc
	go svc.Serve(d.hookListener(ln))
	return nil
}

// storageRescanLoop measures every repository once a day (the first
// measurement happens when each repository is added, at start). A
// repository that was too busy to measure exactly is tried again every
// storageRescanRetry until it succeeds or the next daily round starts.
func (d *Daemon) storageRescanLoop(ctx context.Context) {
	next := time.Now().Add(storageRescanInterval)
	for sleep(ctx, time.Until(next)) {
		next = time.Now().Add(storageRescanInterval)
		failed := d.storage.RescanAll()
		for len(failed) > 0 && time.Now().Add(storageRescanRetry).Before(next) {
			if !sleep(ctx, storageRescanRetry) {
				return
			}
			var still []string
			for _, id := range failed {
				if r := d.storage.Repo(id); r != nil {
					if err := r.Rescan(); err != nil {
						still = append(still, id)
					}
				}
			}
			failed = still
		}
	}
}

// storageLoop serves the pairing's repository to its partner for as long
// as the manager runs, and stops serving it when the manager stops. If the
// repository cannot be served (for example the disk is full or not
// writable), the error is shown as Partner.StorageError, logged at Warn
// and recorded as an event once, and Add is tried again with back-off
// (storageRetryMin doubling to storageRetryMax). Meanwhile the partner's
// connections to the storage port are closed unanswered.
func (m *manager) storageLoop(ctx context.Context) {
	d := m.d
	if d.storage == nil {
		return
	}
	defer d.storage.Remove(m.id)
	wait := storageRetryMin
	warned := ""
	for {
		st := d.store.Get()
		p, ok := st.Pairing(m.id)
		if !ok {
			return
		}
		// Deletes go to the holding area under the pairing's current hold
		// rule (contracts §21.4); the hold loop purges right after.
		if p.Unpair != nil && !p.Unpair.DeletedAt.IsZero() {
			// The partner's data here was deleted (contracts §22.3.5):
			// Add would make the directory again.
			<-ctx.Done()
			return
		}
		r, err := d.storage.Add(ctx, p.ID, m.addr, d.storagePolicy(st, *p, d.now()), d.holdRule(*p, d.now()), d.holdHooks(p.ID))
		if err == nil {
			// The scan found backup data, served or held: the first data
			// is recorded if it was not yet (a migrated state, or a crash
			// before the upload's own record; contracts §25.6.1 rule 2).
			if r.HasData() {
				d.recordFirstData(p.ID)
			}
			d.kickHold()
			m.setStorageError("")
			if warned != "" {
				d.log.Info("serving the friend's repository now", "partner", p.Name(), "partner_id", p.ID)
			}
			<-ctx.Done()
			return
		}
		if ctx.Err() != nil {
			return
		}
		msg := err.Error()
		m.setStorageError(msg)
		if msg != warned {
			warned = msg
			d.log.Warn("cannot serve the friend's repository; will retry", "partner", p.Name(),
				"partner_id", p.ID, "retry_in", wait, "err", err)
			d.event(evStorage, m.id, p.Name(),
				"Cannot store data for %s on this server: %v.", p.Name(), err)
		}
		if !sleep(ctx, wait) {
			return
		}
		wait = min(2*wait, storageRetryMax)
	}
}

// setStorageError records why the pairing's repository cannot be served
// ("" while it is served), for the local API.
func (m *manager) setStorageError(msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.storageErr = msg
}

// storageError returns what setStorageError recorded.
func (m *manager) storageError() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.storageErr
}

// dropRepoDir deletes a removed pairing's repository directory if the
// partner never stored anything in it. Every M4 path that removes a
// pairing does so before it ever connected, so the directory is empty;
// anything else is kept for the grace period (M7).
func (d *Daemon) dropRepoDir(id string) {
	if d.storage == nil {
		return
	}
	if err := d.storage.RemoveDirIfEmpty(id); err != nil {
		d.log.Warn("could not remove an unused repository directory", "partner_id", id, "err", err)
	}
}

// ---- Forwarder (one per pairing, run by its manager)

// forwarderAddr returns where a pairing's forwarder listens: the bind
// setting and the pairing's port (contracts §17.3).
func forwarderAddr(st *state.State, p state.Pairing) (netip.AddrPort, error) {
	ip, err := netip.ParseAddr(st.Settings.ForwarderBind)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("invalid forwarder bind address %q", st.Settings.ForwarderBind)
	}
	return netip.AddrPortFrom(ip, p.ForwarderPort), nil
}

// repoURL returns the restic repository URL for a forwarder address. A
// wildcard bind is replaced by loopback, because a client cannot connect
// to the unspecified address (contracts §17.5).
func repoURL(ap netip.AddrPort) string {
	ip := ap.Addr()
	if ip.IsUnspecified() {
		if ip.Is4() {
			ip = netip.AddrFrom4([4]byte{127, 0, 0, 1})
		} else {
			ip = netip.IPv6Loopback()
		}
	}
	return "rest:http://" + net.JoinHostPort(ip.String(), strconv.Itoa(int(ap.Port()))) + "/"
}

// repoURLToken is repoURL with the forwarder's token, if any, as the
// URL's user information (rest:http://bwf:TOKEN@ADDR/, contracts
// §35.4). Only the API's repo_url fields and restic's environment carry
// it: messages use withoutToken.
func repoURLToken(ap netip.AddrPort, token string) string {
	u := repoURL(ap)
	if token == "" {
		return u
	}
	return "rest:http://bwf:" + token + "@" + strings.TrimPrefix(u, "rest:http://")
}

// withoutToken removes the user information repoURLToken adds, for a
// URL shown in a message.
func withoutToken(u string) string {
	rest, ok := strings.CutPrefix(u, "rest:http://")
	if !ok {
		return u
	}
	host, _, _ := strings.Cut(rest, "/")
	if at := strings.LastIndex(host, "@"); at >= 0 {
		return "rest:http://" + rest[at+1:]
	}
	return u
}

// newForwarderToken makes a forwarder token: 32 random bytes, base64url
// without padding (as a device's session token, contracts §24.5.2).
func newForwarderToken() string {
	var b [32]byte
	rand.Read(b[:]) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// forwardLoop runs the pairing's forwarder until ctx ends. It listens on
// the current bind setting and the pairing's port; when that fails it
// records the error (Partner.ForwarderError, a Warn and one event) and
// tries again every forwarderRetry. A rebind request (the bind setting
// changed) closes the forwarder and listens again at once.
func (m *manager) forwardLoop(ctx context.Context) {
	var (
		fwd    *forwarder.Forwarder
		warned string // the last listen error reported, so it is reported once
	)
	defer func() {
		if fwd != nil {
			fwd.Close()
		}
	}()
	for {
		if fwd == nil {
			st := m.d.store.Get()
			p, ok := st.Pairing(m.id)
			if !ok {
				return
			}
			addr, err := forwarderAddr(st, *p)
			if err == nil {
				fwd, err = forwarder.Listen(forwarder.Config{
					Listen: addr,
					Dial:   m.dialStorage,
					Ready:  m.storageReady,
					// A system install's forwarders need a token
					// (contracts §35.4); "" elsewhere.
					Token:  m.fwdToken,
					Logger: m.d.log.With("partner_id", m.id),
				})
			}
			if err != nil {
				msg := err.Error()
				m.setForwarder(netip.AddrPort{}, msg)
				if msg != warned {
					warned = msg
					m.d.log.Warn("the restic forwarder for this friend cannot listen; retrying every 30 s",
						"partner", p.Name(), "address", addr, "err", err)
					m.d.event(evForwarder, m.id, p.Name(),
						"The local restic forwarder for %s cannot listen on %s: %v.", p.Name(), addr, err)
				}
			} else {
				if warned != "" {
					m.d.log.Info("the restic forwarder for this friend is listening now",
						"partner", p.Name(), "address", fwd.Addr())
				}
				warned = ""
				m.setForwarder(fwd.Addr(), "")
				m.d.log.Debug("forwarder listening", "partner", p.Name(), "address", fwd.Addr())
			}
		}

		var retry <-chan time.Time
		var timer *time.Timer
		if fwd == nil {
			timer = time.NewTimer(forwarderRetry)
			retry = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-retry:
		case <-m.rebind:
			if timer != nil {
				timer.Stop()
			}
			if fwd != nil {
				fwd.Close()
				fwd = nil
			}
			warned = ""
		}
	}
}

// dialStorage opens a connection to the partner's storage service through
// the tunnel.
func (m *manager) dialStorage(ctx context.Context) (net.Conn, error) {
	c, err := m.d.tun.Net().DialContextTCPAddrPort(ctx, netip.AddrPortFrom(m.addr, storage.Port))
	if err != nil {
		return nil, err // not a typed nil in the interface
	}
	return m.d.hookConn(c, true), nil
}

// storageReady is the forwarder's "tunnel up" check: a handshake within
// the up window, the same judgement as the connection status.
func (m *manager) storageReady() bool {
	up, _ := m.tunnelUp()
	return up
}

// setForwarder records the forwarder's listening address, or why it is not
// listening, for the local API.
func (m *manager) setForwarder(addr netip.AddrPort, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fwdAddr, m.fwdErr = addr, errMsg
}

// forwarderState returns what setForwarder recorded.
func (m *manager) forwarderState() (netip.AddrPort, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fwdAddr, m.fwdErr
}

// rebindForwarders makes every forwarder listen again, after the bind
// setting changed.
func (d *Daemon) rebindForwarders() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, m := range d.managers {
		select {
		case m.rebind <- struct{}{}:
		default:
		}
	}
}
