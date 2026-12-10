package daemon

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/testnet"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

func TestCandidateSet(t *testing.T) {
	t.Parallel()
	ap := netip.MustParseAddrPort
	got := candidateSet(ap("192.0.2.9:41820"), []netip.AddrPort{
		ap("198.51.100.7:41820"),
		ap("[2001:db8::7]:41820"),
		ap("[::ffff:198.51.100.7]:41820"), // mapped duplicate
		ap("0.0.0.0:41820"),               // unspecified
		ap("198.51.100.8:0"),              // port 0
		ap("[ff02::1]:41820"),             // multicast
		ap("192.0.2.9:41820"),             // the confirmed one again
		ap("[2001:db8::8]:41820"),
	}, false)
	// The confirmed endpoint is IPv4 and the partner offers IPv6: IPv6
	// first (plan §7.3), the confirmed address heads the IPv4 group.
	want := []netip.AddrPort{
		ap("[2001:db8::7]:41820"),
		ap("[2001:db8::8]:41820"),
		ap("192.0.2.9:41820"),
		ap("198.51.100.7:41820"),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("candidateSet = %v\nwant %v", got, want)
	}

	// An IPv6 confirmed endpoint, or an IPv4 one when the partner offers
	// no IPv6, goes first.
	got = candidateSet(ap("[2001:db8::8]:41820"), []netip.AddrPort{ap("198.51.100.7:41820"), ap("[2001:db8::7]:41820"), ap("[2001:db8::8]:41820")}, false)
	if want := []netip.AddrPort{ap("[2001:db8::8]:41820"), ap("[2001:db8::7]:41820"), ap("198.51.100.7:41820")}; !slices.Equal(got, want) {
		t.Fatalf("IPv6 confirmed: %v, want %v", got, want)
	}
	got = candidateSet(ap("192.0.2.9:41820"), []netip.AddrPort{ap("198.51.100.7:41820"), ap("192.0.2.9:41820")}, false)
	if want := []netip.AddrPort{ap("192.0.2.9:41820"), ap("198.51.100.7:41820")}; !slices.Equal(got, want) {
		t.Fatalf("IPv4 only: %v, want %v", got, want)
	}

	var many []netip.AddrPort
	for i := 1; i <= 40; i++ {
		many = append(many, netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 0, byte(i)}), 1))
	}
	if n := len(candidateSet(netip.AddrPort{}, many, false)); n != maxInstalled || maxInstalled > tunnel.MaxCandidates {
		t.Fatalf("candidateSet kept %d, want %d", n, maxInstalled)
	}
}

// TestCandidateSetRefusesLocalTargets: a partner's blob cannot point this
// box's handshakes at its own services, its link-local neighbours,
// broadcast or reserved addresses. Private LAN addresses stay usable.
func TestCandidateSetRefusesLocalTargets(t *testing.T) {
	t.Parallel()
	ap := netip.MustParseAddrPort
	hostile := []netip.AddrPort{
		ap("127.0.0.1:53"),
		ap("[::1]:631"),
		ap("255.255.255.255:9"),
		ap("169.254.169.254:80"),
		ap("[fe80::1]:41820"),
		ap("0.1.2.3:41820"),
		ap("240.0.0.1:41820"),
		ap("224.0.0.251:5353"),
		ap("[::ffff:127.0.0.1]:53"),
	}
	keep := []netip.AddrPort{ap("192.168.1.1:1900"), ap("[fd00::1]:41820"), ap("100.64.1.2:41820")}
	got := candidateSet(ap("127.0.0.1:41820"), append(slices.Clone(hostile), keep...), false)
	if want := []netip.AddrPort{ap("[fd00::1]:41820"), ap("192.168.1.1:1900"), ap("100.64.1.2:41820")}; !slices.Equal(got, want) {
		t.Fatalf("candidateSet = %v, want %v", got, want)
	}
	// The test hook admits loopback, and only loopback.
	got = candidateSet(netip.AddrPort{}, hostile, true)
	if want := []netip.AddrPort{ap("[::1]:631"), ap("127.0.0.1:53")}; !slices.Equal(got, want) {
		t.Fatalf("with loopback allowed: %v, want %v", got, want)
	}
}

func TestFindPartner(t *testing.T) {
	t.Parallel()
	st := &state.State{Pairings: []state.Pairing{
		{ID: "aaaa1111aaaa1111aaaa1111aaaa1111", PartnerDisplayName: "Bob's Pi"},
		{ID: "aaaa2222aaaa2222aaaa2222aaaa2222", PartnerDisplayName: "Carol", Alias: "mum"},
		{ID: "bbbb3333bbbb3333bbbb3333bbbb3333", PartnerDisplayName: "bob's pi"},
	}}
	cases := []struct {
		ref    string
		wantID string
		status int
	}{
		{"aaaa1111aaaa1111aaaa1111aaaa1111", "aaaa1111aaaa1111aaaa1111aaaa1111", 0},
		{"aaaa1", "aaaa1111aaaa1111aaaa1111aaaa1111", 0},
		{"bbbb", "bbbb3333bbbb3333bbbb3333bbbb3333", 0},
		{"mum", "aaaa2222aaaa2222aaaa2222aaaa2222", 0},
		{"CAROL", "aaaa2222aaaa2222aaaa2222aaaa2222", 0},
		{"aaaa", "", 409},     // prefix of two
		{"Bob's Pi", "", 409}, // two names equal ignoring case
		{"aaa", "", 404},      // too short for a prefix
		{"nobody", "", 404},
		{"", "", 400},
	}
	for _, tc := range cases {
		p, err := findPartner(st, tc.ref)
		if tc.status == 0 {
			if err != nil || p.ID != tc.wantID {
				t.Errorf("findPartner(%q) = %v, %v; want %s", tc.ref, p, err, tc.wantID)
			}
			continue
		}
		var ae *apiError
		if !errors.As(err, &ae) || ae.status != tc.status {
			t.Errorf("findPartner(%q) error = %v, want status %d", tc.ref, err, tc.status)
		}
	}
}

// testWorld is a rendezvous for daemon tests.
type testWorld struct {
	t      *testing.T
	rvAddr string
	// closeAll stops the rendezvous before the test ends (newEchoWorld
	// only); it is also run at cleanup.
	closeAll func()
}

func newTestWorld(t *testing.T) *testWorld {
	t.Helper()
	srv, err := rendezvous.NewServer(rendezvous.Config{
		EchoAddrs:         []string{}, // no echo needed
		RatePerSecond:     -1,
		EchoRatePerSecond: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(srv)
	t.Cleanup(func() {
		hs.Close()
		srv.Close()
	})
	return &testWorld{t: t, rvAddr: hs.URL}
}

// testBox is a running daemon in a test.
type testBox struct {
	t      *testing.T
	d      *Daemon // the running daemon (replaced by start)
	cfg    Config
	bind   string // the forwarder bind newBox set (setBind does not update it)
	api    *localapi.Client
	cancel context.CancelFunc
	done   chan error
	// stoppedAt is set when the last start's Run returns (for the data
	// directory check in newBox).
	stoppedAt *time.Time
}

func (w *testWorld) newBox(name string, mod func(*Config)) *testBox {
	w.t.Helper()
	sockDir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { os.RemoveAll(sockDir) })
	zero := uint16(0)
	dataDir := w.t.TempDir()
	// Registered after TempDir's own cleanup, so it runs first: once the
	// daemon has stopped (its cleanup runs before this one), nothing
	// should still be writing here. When TempDir's RemoveAll later fails
	// with "directory not empty" (seen once on CI), this names what was
	// still being written, by listing what changed after the stop.
	var stoppedAt time.Time
	w.t.Cleanup(func() {
		if stoppedAt.IsZero() {
			return
		}
		time.Sleep(100 * time.Millisecond)
		filepath.WalkDir(dataDir, func(path string, e fs.DirEntry, err error) error {
			if err != nil || path == dataDir {
				return nil
			}
			if fi, err := e.Info(); err == nil && fi.ModTime().After(stoppedAt) {
				w.t.Logf("%s: written after its daemon stopped: %s (%s)", name, path, fi.ModTime().Format(time.RFC3339Nano))
			}
			return nil
		})
	})
	b := &testBox{t: w.t, stoppedAt: &stoppedAt, cfg: Config{
		DataDir:    dataDir,
		SocketPath: filepath.Join(sockDir, "s.sock"),
		UDPPort:    &zero,
		Rendezvous: w.rvAddr,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		// The boxes reach each other on 127.0.0.1.
		AcceptLoopbackPeers: true,
	}}
	if mod != nil {
		mod(&b.cfg)
	}
	b.start()
	// Every box gets a forwarder bind address of its own (testnet.Addr):
	// every state allocates forwarder ports from 8431, so boxes on the
	// default 127.0.0.1 would collide with each other, with parallel
	// tests and with other test runs on this host. A device has no
	// forwarder (409 wrong_role).
	set := localapi.Settings{DisplayName: &name}
	if b.cfg.Mode != state.RoleDevice {
		b.bind = testnet.Addr(w.t)
		set.ForwarderBind = &b.bind
	}
	if _, err := b.api.UpdateSettings(context.Background(), set); err != nil {
		w.t.Fatal(err)
	}
	return b
}

func (b *testBox) start() {
	b.t.Helper()
	d, err := New(b.cfg)
	if err != nil {
		b.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.d, b.cancel, b.done = d, cancel, make(chan error, 1)
	go func() { b.done <- d.Run(ctx) }()
	b.t.Cleanup(b.stop)
	b.api = localapi.NewClient(b.cfg.SocketPath)
	for i := 0; ; i++ {
		if _, err := b.api.Status(context.Background()); err == nil {
			return
		} else if i > 500 {
			b.t.Fatalf("daemon did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (b *testBox) stop() {
	if b.cancel == nil {
		return
	}
	b.cancel()
	b.cancel = nil
	if err := <-b.done; err != nil {
		b.t.Errorf("Run: %v", err)
	}
	if b.stoppedAt != nil {
		*b.stoppedAt = time.Now()
	}
}

func (b *testBox) status() localapi.Status {
	b.t.Helper()
	s, err := b.api.Status(context.Background())
	if err != nil {
		b.t.Fatal(err)
	}
	return s
}

func (b *testBox) setManualEndpoint() uint16 {
	b.t.Helper()
	port := b.status().Box.UDPPort
	ep := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port).String()
	if _, err := b.api.UpdateSettings(context.Background(), localapi.Settings{ManualEndpoint: &ep}); err != nil {
		b.t.Fatal(err)
	}
	return port
}

func (b *testBox) waitConnected(budget time.Duration) {
	b.t.Helper()
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if s := b.status(); len(s.Partners) == 1 && s.Partners[0].Connection == localapi.Connected {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	b.t.Fatalf("not connected within %v: %+v", budget, b.status().Partners)
}

// TestAcceptCrashRecovery: the acceptor stops right after storing the
// pairing, before its slot b PUT (contracts §12.3 step 8, §12.6).
// Restarting it posts the stored reply and the pairing completes.
func TestAcceptCrashRecovery(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	a := w.newBox("Alice's NAS", nil)
	b := w.newBox("Bob's Pi", func(c *Config) { c.hooks.stopAfterAcceptPersist = true })
	a.setManualEndpoint()
	portB := b.setManualEndpoint()

	inv, err := a.api.CreateInvite(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.api.Accept(context.Background(), inv.Invite, 2000)
	if err == nil || !strings.Contains(err.Error(), errTestStop.Error()) {
		t.Fatalf("accept with the crash hook: %v", err)
	}
	// B stored the pairing with its setup; A is still waiting.
	b.stop()
	st, err := state.Open(b.cfg.DataDir, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if ps := st.Get().Pairings; len(ps) != 1 || ps[0].Setup == nil || len(ps[0].Setup.MessageB) == 0 {
		t.Fatalf("B's state after the crash: %+v", ps)
	}
	if ii, err := a.api.Invite(context.Background(), inv.ID); err != nil || ii.State != localapi.InviteWaiting {
		t.Fatalf("A's invite = %+v, %v", ii, err)
	}

	// Restart B without the hook, on the same port.
	b.cfg.hooks.stopAfterAcceptPersist = false
	b.cfg.UDPPort = &portB
	b.start()

	a.waitConnected(60 * time.Second)
	b.waitConnected(60 * time.Second)
	if ps := b.status().Partners; ps[0].DisplayName != "Alice's NAS" {
		t.Fatalf("B's friend = %+v", ps[0])
	}
	b.stop()
	st, err = state.Open(b.cfg.DataDir, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if ps := st.Get().Pairings; len(ps) != 1 || ps[0].Setup != nil {
		t.Fatalf("B's setup was not cleared: %+v", ps)
	}
}

// TestSettings: values are validated, a bad request changes nothing, and
// partial updates leave other fields alone.
func TestSettings(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	b := w.newBox("Bob's Pi", nil)
	ctx := context.Background()
	str := func(s string) *string { return &s }

	bad := []localapi.Settings{
		{ManualEndpoint: str("203.0.113.7")},            // no port
		{ManualEndpoint: str("203.0.113.7:0")},          // port 0
		{ManualEndpoint: str("0.0.0.0:41820")},          // unspecified
		{ManualEndpoint: str("2001:db8::7:41820")},      // unbracketed IPv6
		{ManualEndpoint: str("bad_name.example:41820")}, // not a DNS name
		{DisplayName: str("")},
		{DisplayName: str("evil‮name")},
		{Rendezvous: str("ftp://example.org")},
		{ForwarderBind: str("localhost")},
	}
	for _, s := range bad {
		_, err := b.api.UpdateSettings(ctx, s)
		var ae *localapi.APIError
		if !errors.As(err, &ae) || ae.Status != 400 {
			t.Errorf("UpdateSettings(%+v) = %v, want 400", s, err)
		}
	}

	good := []string{"203.0.113.7:41820", "[2001:db8::7]:41820", "Home.Example.org.:41820", ""}
	for _, ep := range good {
		got, err := b.api.UpdateSettings(ctx, localapi.Settings{ManualEndpoint: str(ep)})
		if err != nil || *got.ManualEndpoint != ep {
			t.Errorf("manual endpoint %q: %+v, %v", ep, got, err)
		}
	}
	got, err := b.api.UpdateSettings(ctx, localapi.Settings{Rendezvous: str("HTTPS://Example.ORG:443/")})
	if err != nil || *got.Rendezvous != "example.org" || *got.DisplayName != "Bob's Pi" {
		t.Fatalf("meeting point update: %+v, %v", got, err)
	}
	// The configured override still wins for this run.
	if s := b.status(); s.Box.Rendezvous != mustAddr(t, w.rvAddr) || s.Box.RendezvousSource != "config" {
		t.Fatalf("status meeting point = %q (%s)", s.Box.Rendezvous, s.Box.RendezvousSource)
	}
}

func mustAddr(t *testing.T, s string) string {
	a, err := rendezvous.ParseAddress(s)
	if err != nil {
		t.Fatal(err)
	}
	return a.String()
}

// TestPartnerActions: the M7 actions are served (contracts §22.11; they
// answered 501 before M7), allow-prune stays replaced, and an unknown
// action is a 400.
func TestPartnerActions(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	a := w.newBox("Alice's NAS", nil)
	b := w.newBox("Bob's Pi", nil)
	inv, err := a.api.CreateInvite(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(context.Background(), inv.Invite, 0); err != nil {
		t.Fatal(err)
	}
	// Alice's box has no household key: no identity was registered, so
	// a replace needs without_proof (409 with the explanation).
	_, err = b.api.PartnerAction(context.Background(), "Alice's NAS", "replace", nil)
	if ae := (*localapi.APIError)(nil); !errors.As(err, &ae) || ae.Status != 409 || !strings.Contains(ae.Message, "never registered a recovery identity") {
		t.Errorf("replace: %v", err)
	}
	// allow-prune was replaced by the delete hold (contracts §21.10.2).
	if _, err := b.api.PartnerAction(context.Background(), "Alice's NAS", "allow-prune", nil); err == nil ||
		!strings.Contains(err.Error(), localapi.AllowPruneReplaced) {
		t.Errorf("allow-prune: %v", err)
	} else if ae := (*localapi.APIError)(nil); !errors.As(err, &ae) || ae.Status != 400 {
		t.Errorf("allow-prune status: %v", err)
	}
	_, err = b.api.PartnerAction(context.Background(), "Alice's NAS", "explode", nil)
	var ae *localapi.APIError
	if !errors.As(err, &ae) || ae.Status != 400 {
		t.Errorf("unknown action: %v", err)
	}
}

// TestReady: Config.Ready is called once, when the local API answers
// (a Windows service then reports Running, contracts §35.2.1).
func TestReady(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	var calls atomic.Int32
	answered := make(chan error, 1)
	var b *testBox
	b = w.newBox("ready", func(c *Config) {
		c.Ready = func() {
			if calls.Add(1) == 1 {
				// The socket answers now, from another goroutine: Ready
				// must not wait for it.
				go func() {
					_, err := localapi.NewClient(c.SocketPath).Status(context.Background())
					answered <- err
				}()
			}
		}
	})
	if err := <-answered; err != nil {
		t.Errorf("status after Ready: %v", err)
	}
	b.stop()
	if n := calls.Load(); n != 1 {
		t.Errorf("Ready called %d times", n)
	}
}

// TestSocketPathTooLong: a socket path the kernel cannot take is refused
// with a hint.
func TestSocketPathTooLong(t *testing.T) {
	t.Parallel()
	_, err := New(Config{DataDir: t.TempDir(), SocketPath: "/tmp/" + strings.Repeat("x", 120)})
	if err == nil || !strings.Contains(err.Error(), "--socket") {
		t.Fatalf("New = %v", err)
	}
}
