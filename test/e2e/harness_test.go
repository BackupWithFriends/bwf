// Package e2e runs whole bwf daemons against an in-process rendezvous on
// loopback (contracts §14.6). Everything runs in the test process; no
// external network is used.
package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/testnet"
)

// syncBuffer is a bytes.Buffer safe for concurrent writers.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// world is one rendezvous plus the daemons of a test.
type world struct {
	t      *testing.T
	rvAddr string // "http://127.0.0.1:port"
	rv     *rendezvous.Client
	logs   *syncBuffer // every daemon's log output, at debug level

	hookMu sync.Mutex
	hook   func(r *http.Request) // if set, runs before the rendezvous serves each request

	addrMu sync.Mutex
	addrs  map[int]string // loopbackAddr's addresses, by index

	// allowListenErrors turns off the check, at the end of the test, that
	// no daemon failed to listen because an address was in use. A test
	// that occupies a port on purpose sets it.
	allowListenErrors bool
}

// loopbackAddr returns this world's loopback address number n: an address
// of the test's own (testnet.Addr), the same for the same n during the
// test. Every box of a test allocates its forwarder ports from 8431, so
// each box's forwarder binds an address of its own; and because the
// addresses are unique per test and per process, parallel tests and
// concurrent test runs never meet (testnet explains how).
func (w *world) loopbackAddr(n int) string {
	w.t.Helper()
	w.addrMu.Lock()
	defer w.addrMu.Unlock()
	if a, ok := w.addrs[n]; ok {
		return a
	}
	if w.addrs == nil {
		w.addrs = make(map[int]string)
	}
	a := testnet.Addr(w.t)
	w.addrs[n] = a
	return a
}

// setHook installs fn to run before the rendezvous serves each request (nil
// removes it). A hook may block, to hold a request, or act on the
// rendezvous first.
func (w *world) setHook(fn func(r *http.Request)) {
	w.hookMu.Lock()
	defer w.hookMu.Unlock()
	w.hook = fn
}

// newWorld starts a rendezvous (echo on 127.0.0.1, rate limits off,
// because every daemon here shares one client IP) behind httptest.
func newWorld(t *testing.T) *world {
	t.Helper()
	srv, err := rendezvous.NewServer(rendezvous.Config{
		Version:           "e2e",
		EchoAddrs:         []string{"127.0.0.1:0", "127.0.0.1:0"},
		RatePerSecond:     -1,
		EchoRatePerSecond: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, logs: &syncBuffer{}}
	hs := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.hookMu.Lock()
		hook := w.hook
		w.hookMu.Unlock()
		if hook != nil {
			hook(r)
		}
		srv.ServeHTTP(rw, r)
	}))
	t.Cleanup(func() {
		srv.Close() // wakes parked long polls, so that hs.Close does not wait for them
		hs.Close()
	})
	addr, err := rendezvous.ParseAddress(hs.URL)
	if err != nil {
		t.Fatal(err)
	}
	w.rvAddr = addr.String()
	w.rv = rendezvous.NewClient(addr, rendezvous.ClientOptions{})
	// BWF_E2E_LOGS=1 prints every daemon's log at the end of each test.
	if os.Getenv("BWF_E2E_LOGS") != "" {
		t.Cleanup(func() { t.Log("daemon logs:\n" + w.logs.String()) })
	}
	// A listener that found its address taken (a forwarder or the web UI;
	// both retry quietly) means that tests or test runs share an address:
	// the test would then talk to another test's daemon. Runs after every
	// box of the test has stopped (cleanups run last-in, first-out).
	t.Cleanup(func() {
		if w.allowListenErrors {
			return
		}
		for _, l := range strings.Split(w.logs.String(), "\n") {
			if strings.Contains(l, "address already in use") {
				t.Errorf("a daemon could not listen because the address is in use (a collision with another test?):\n%s", l)
			}
		}
	})
	return w
}

// box is one running daemon.
type box struct {
	w       *world
	name    string
	dataDir string
	socket  string
	bind    string // the forwarder bind startBox set (a later change does not update it)
	cfg     daemon.Config
	api     *localapi.Client
	cancel  context.CancelFunc
	done    chan error
}

// startBox starts a daemon with its own data directory and a random UDP
// port, then sets its display name and a forwarder bind address of its own
// (testnet.Addr: the default 127.0.0.1:8431 would collide with every
// other box that pairs). mod may change the config.
func (w *world) startBox(name string, mod func(*daemon.Config)) *box {
	w.t.Helper()
	// Unix socket paths must stay short (about 100 bytes), and t.TempDir
	// can be long, so the socket lives in its own short directory.
	sockDir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { os.RemoveAll(sockDir) })
	zero := uint16(0)
	b := &box{
		w:       w,
		name:    name,
		dataDir: w.t.TempDir(),
		socket:  filepath.Join(sockDir, "s.sock"),
	}
	b.cfg = daemon.Config{
		DataDir:    b.dataDir,
		SocketPath: b.socket,
		UDPPort:    &zero,
		Rendezvous: w.rvAddr,
		Logger: slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug})).
			With("box", name),
		// The boxes reach each other through 127.0.0.1 manual endpoints,
		// which a production daemon refuses to install.
		AcceptLoopbackPeers: true,
	}
	if mod != nil {
		mod(&b.cfg)
	}
	b.start()
	set := localapi.Settings{DisplayName: &name}
	if b.cfg.Mode != "device" { // a device has no forwarder (409 wrong_role)
		b.bind = testnet.Addr(w.t)
		set.ForwarderBind = &b.bind
	}
	if _, err := b.api.UpdateSettings(ctx(w.t), set); err != nil {
		w.t.Fatal(err)
	}
	return b
}

// start runs the daemon with b.cfg and waits until its socket answers.
func (b *box) start() {
	t := b.w.t
	t.Helper()
	d, err := daemon.New(b.cfg)
	if err != nil {
		t.Fatalf("%s: New: %v", b.name, err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.done = make(chan error, 1)
	go func() { b.done <- d.Run(runCtx) }()
	t.Cleanup(b.stop)

	b.api = localapi.NewClient(b.socket)
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := b.api.Status(ctx(t))
		if err == nil {
			return
		}
		select {
		case err := <-b.done:
			t.Fatalf("%s: Run returned %v", b.name, err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: daemon did not start: %v", b.name, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stop stops the daemon and waits for Run to return. It is safe to call
// more than once.
func (b *box) stop() {
	if b.cancel == nil {
		return
	}
	b.cancel()
	b.cancel = nil
	select {
	case err := <-b.done:
		if err != nil {
			b.w.t.Errorf("%s: Run returned %v", b.name, err)
		}
	case <-time.After(30 * time.Second):
		b.w.t.Errorf("%s: daemon did not stop", b.name)
	}
}

// status returns the box's status.
func (b *box) status() localapi.Status {
	b.w.t.Helper()
	s, err := b.api.Status(ctx(b.w.t))
	if err != nil {
		b.w.t.Fatalf("%s: status: %v", b.name, err)
	}
	return s
}

// setManualEndpoint publishes 127.0.0.1:<own UDP port> as this box's
// manual endpoint, so that the partner can reach it on loopback. It
// returns the port.
func (b *box) setManualEndpoint() uint16 {
	b.w.t.Helper()
	port := b.status().Box.UDPPort
	ep := "127.0.0.1:" + strconv.Itoa(int(port))
	if _, err := b.api.UpdateSettings(ctx(b.w.t), localapi.Settings{ManualEndpoint: &ep}); err != nil {
		b.w.t.Fatal(err)
	}
	return port
}

// onlyPartner returns the box's single partner.
func (b *box) onlyPartner() localapi.Partner {
	b.w.t.Helper()
	s := b.status()
	if len(s.Partners) != 1 {
		b.w.t.Fatalf("%s: %d friends, want 1", b.name, len(s.Partners))
	}
	return s.Partners[0]
}

// waitConnected polls until the box's only partner is connected (handshake
// and hello) with first_connected_at set and the handshake after since.
func (b *box) waitConnected(budget time.Duration, since time.Time) localapi.Partner {
	b.w.t.Helper()
	deadline := time.Now().Add(budget)
	var p localapi.Partner
	for time.Now().Before(deadline) {
		// The inviter learns of the friend a moment after the acceptor's
		// answer (CI once saw 0 friends right after Accept): wait for it.
		s := b.status()
		if len(s.Partners) > 1 {
			b.w.t.Fatalf("%s: %d friends, want 1", b.name, len(s.Partners))
		}
		if len(s.Partners) == 0 {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		p = s.Partners[0]
		if p.Connection == localapi.Connected && !p.FirstConnectedAt.IsZero() && p.LastHandshakeAt.After(since) {
			return p
		}
		time.Sleep(200 * time.Millisecond)
	}
	b.w.t.Fatalf("%s: friend not connected within %v: %+v", b.name, budget, p)
	return p
}

// waitInvite polls an invite until it leaves the waiting state.
func (b *box) waitInvite(id string, budget time.Duration) localapi.InviteInfo {
	b.w.t.Helper()
	deadline := time.Now().Add(budget)
	for {
		ii, err := b.api.Invite(ctx(b.w.t), id)
		if err != nil {
			b.w.t.Fatalf("%s: invite %s: %v", b.name, id, err)
		}
		if ii.State != localapi.InviteWaiting {
			return ii
		}
		if time.Now().After(deadline) {
			b.w.t.Fatalf("%s: invite still waiting after %v", b.name, budget)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// diskState is the part of state.json the tests read directly.
type diskState struct {
	PrivateKey string `json:"private_key"`
	Pairings   []struct {
		ID                 string `json:"id"`
		Slot               string `json:"slot"`
		PairSecret         string `json:"pair_secret"`
		PartnerBlobCounter uint64 `json:"partner_blob_counter"`
		OurBlobCounter     uint64 `json:"our_blob_counter"`
		Setup              *struct {
			InviteSecret string `json:"invite_secret"`
		} `json:"setup"`
	} `json:"pairings"`
	PendingInvites []struct {
		InviteSecret string `json:"invite_secret"`
		SecretShare  string `json:"secret_share"`
	} `json:"pending_invites"`
}

// readState reads the box's state.json and returns the raw bytes, the file
// mode and the decoded secrets.
func (b *box) readState() ([]byte, os.FileMode, diskState) {
	b.w.t.Helper()
	path := filepath.Join(b.dataDir, "state.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		b.w.t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		b.w.t.Fatal(err)
	}
	var ds diskState
	if err := json.Unmarshal(raw, &ds); err != nil {
		b.w.t.Fatal(err)
	}
	return raw, fi.Mode().Perm(), ds
}

// pairID derives the rendezvous pair_id of the box's only pairing from its
// state file.
func (b *box) pairID() pairing.PairID {
	return pairing.DerivePairKeys(b.pairSecret()).PairID
}

// pairSecret returns the pair secret of the box's only pairing, from its
// state file.
func (b *box) pairSecret() pairing.PairSecret {
	b.w.t.Helper()
	_, _, ds := b.readState()
	if len(ds.Pairings) != 1 {
		b.w.t.Fatalf("%s: %d pairings in state", b.name, len(ds.Pairings))
	}
	raw, err := base64.StdEncoding.DecodeString(ds.Pairings[0].PairSecret)
	if err != nil || len(raw) != 32 {
		b.w.t.Fatalf("%s: pair_secret is not base64 of 32 bytes", b.name)
	}
	var ps pairing.PairSecret
	copy(ps[:], raw)
	return ps
}

// apiError returns err as a *localapi.APIError or fails the test.
func apiError(t *testing.T, err error) *localapi.APIError {
	t.Helper()
	var ae *localapi.APIError
	if !errors.As(err, &ae) {
		t.Fatalf("error = %v (%T), want *localapi.APIError", err, err)
	}
	return ae
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return c
}

// fakeClock is a clock that tests move forward by hand.
type fakeClock struct {
	mu  sync.Mutex
	off time.Duration
}

// Now returns the real time plus the offset.
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.off)
}

// Advance moves the clock forward.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.off += d
}
