package daemon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/discovery"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
)

func TestFetchIntervalSchedule(t *testing.T) {
	t.Parallel()
	d := DefaultTiming()
	cases := []struct {
		checking bool
		downFor  time.Duration
		want     time.Duration
	}{
		{true, 0, 2 * time.Second},             // connectivity check
		{true, 2 * time.Hour, 2 * time.Second}, // a check after a long outage is quick again
		{false, 0, 30 * time.Second},           // down (plan §7.3)
		{false, 59 * time.Minute, 30 * time.Second},
		{false, time.Hour, 30 * time.Second}, // "after an hour" means more than one
		{false, time.Hour + time.Second, 5 * time.Minute},
		{false, 48 * time.Hour, 5 * time.Minute},
	}
	for _, tc := range cases {
		if got := d.fetchInterval(tc.checking, tc.downFor); got != tc.want {
			t.Errorf("fetchInterval(checking=%v, down %v) = %v, want %v", tc.checking, tc.downFor, got, tc.want)
		}
	}
	f := FastTiming()
	if got := f.fetchInterval(false, 0); got != 3*time.Second {
		t.Errorf("fast down interval = %v", got)
	}
	if got := f.fetchInterval(false, 7*time.Minute); got != 30*time.Second {
		t.Errorf("fast long-down interval = %v", got)
	}
}

func TestTiming(t *testing.T) {
	t.Parallel()
	d := DefaultTiming()
	// The plan's numbers (§6.3, §7.3) and the contract's (§11.2, §12.5).
	if d.ConnectCheck != 90*time.Second || d.Publish != 10*time.Minute || d.ProbeDown != 25*time.Second ||
		d.FetchDown != 30*time.Second || d.FetchLongDown != 5*time.Minute || d.LongDownAfter != time.Hour ||
		d.ProbeUp != 30*time.Minute || d.FetchChecking != 2*time.Second {
		t.Fatalf("DefaultTiming = %+v", d)
	}
	f := FastTiming()
	// Faster where it is ours to choose...
	if f.ProbeDown >= d.ProbeDown || f.FetchDown >= d.FetchDown || f.Publish >= d.Publish || f.ConnectCheck >= d.ConnectCheck {
		t.Fatalf("FastTiming is not faster: %+v", f)
	}
	// ...but not where WireGuard's 5 s RekeyTimeout sets the pace.
	if f.HelloInterval != d.HelloInterval || f.HelloAttemptTimeout != d.HelloAttemptTimeout || f.FirstInstallYield != d.FirstInstallYield {
		t.Fatalf("FastTiming changed WireGuard-bound waits: %+v", f)
	}
	// Zero fields take the defaults.
	if got := (Timing{ProbeDown: time.Second}).withDefaults(); got.ProbeDown != time.Second || got.Publish != d.Publish {
		t.Fatalf("withDefaults = %+v", got)
	}
}

func TestEventLogRing(t *testing.T) {
	t.Parallel()
	var l eventLog
	if got := l.list(0); len(got) != 0 {
		t.Fatalf("empty list = %v", got)
	}
	for i := range maxEvents + 5 {
		l.add(localapi.Event{Message: string(rune('a' + i%26)), Kind: "k", At: time.Unix(int64(i), 0)})
	}
	all := l.list(0)
	if len(all) != maxEvents || all[0].At.Unix() != 5 || all[len(all)-1].At.Unix() != maxEvents+4 {
		t.Fatalf("ring: %d events, first %v, last %v", len(all), all[0].At.Unix(), all[len(all)-1].At.Unix())
	}
	last := l.list(3)
	if len(last) != 3 || last[2].At.Unix() != maxEvents+4 || last[0].At.Unix() != maxEvents+2 {
		t.Fatalf("list(3) = %v", last)
	}
}

// TestSetReportKeepsAddressesOnSilence: a round in which no echo answered
// does not withdraw the published addresses; a changed answer replaces
// them and records events.
func TestSetReportKeepsAddressesOnSilence(t *testing.T) {
	t.Parallel()
	d := &Daemon{
		log:      slog.New(slog.DiscardHandler),
		now:      time.Now,
		net:      newNetState(),
		managers: map[string]*manager{},
	}
	a := netip.MustParseAddrPort("198.51.100.7:41820")
	b := netip.MustParseAddrPort("198.51.100.9:41820")
	rep := func(obs ...netip.AddrPort) discovery.Report {
		r := discovery.Report{At: time.Now()}
		r.IPv4.Probed = true
		r.IPv4.Observed = obs
		for _, o := range obs {
			if o.IsValid() {
				r.IPv4.Available = true
			}
		}
		return r
	}
	d.setReport(rep(a, a))
	if _, _, pub := d.netSnapshot(); !slices.Equal(pub, []netip.AddrPort{a}) {
		t.Fatalf("published = %v", pub)
	}
	d.setReport(rep(netip.AddrPort{}, netip.AddrPort{}))
	if _, _, pub := d.netSnapshot(); !slices.Equal(pub, []netip.AddrPort{a}) {
		t.Fatalf("after silence, published = %v; want the old address kept", pub)
	}
	d.setReport(rep(b, b))
	if _, _, pub := d.netSnapshot(); !slices.Equal(pub, []netip.AddrPort{b}) {
		t.Fatalf("after a change, published = %v", pub)
	}
	var kinds []string
	for _, e := range d.events.list(0) {
		kinds = append(kinds, e.Kind)
	}
	if !slices.Contains(kinds, evAddress) || !slices.Contains(kinds, evNetwork) {
		t.Fatalf("events = %v", kinds)
	}
}

// newEchoWorld is a rendezvous with two echo ports on 127.0.0.1.
func newEchoWorld(t *testing.T) *testWorld {
	return newEchoWorldHook(t, nil)
}

// newEchoWorldHook is newEchoWorld whose HTTP server first calls hook (if
// not nil) for every request, so that a test can count them.
func newEchoWorldHook(t *testing.T, hook func(*http.Request)) *testWorld {
	t.Helper()
	srv, err := rendezvous.NewServer(rendezvous.Config{
		EchoAddrs:         []string{"127.0.0.1:0", "127.0.0.1:0"},
		RatePerSecond:     -1,
		EchoRatePerSecond: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hook != nil {
			hook(r)
		}
		srv.ServeHTTP(w, r)
	}))
	var once sync.Once
	closeAll := func() {
		once.Do(func() {
			srv.Close()
			hs.Close()
		})
	}
	t.Cleanup(closeAll)
	return &testWorld{t: t, rvAddr: hs.URL, closeAll: closeAll}
}

// fastConfig gives a box the fast schedule and lets it publish loopback
// addresses seen by the echo, so that it can connect without a manual
// endpoint on one host.
func fastConfig(c *Config) {
	tm := FastTiming()
	tm.ConnectCheck = 3 * time.Second
	tm.HelloAttemptTimeout = 2 * time.Second
	c.Timing = &tm
	c.hooks.publishLoopback = true
	c.AcceptLoopbackPeers = true
	c.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
}

func pairBoxes(t *testing.T, a, b *testBox) {
	t.Helper()
	inv, err := a.api.CreateInvite(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(context.Background(), inv.Invite, 2000); err != nil {
		t.Fatal(err)
	}
	// The inviter records the friend a moment after the acceptor's
	// answer: wait for it, so that callers may read a.status().Partners.
	for deadline := time.Now().Add(10 * time.Second); len(a.status().Partners) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the inviter did not record the friend")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestConnectThroughObservedAddresses: without any manual endpoint, two
// boxes find each other through the addresses the rendezvous echo saw
// (plan §7.2, §7.3), and diagnose reports the network and the events.
func TestConnectThroughObservedAddresses(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)

	portA := a.status().Box.UDPPort
	dg, err := b.api.Diagnose(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !dg.Rendezvous.Reachable || len(dg.Rendezvous.EchoPorts) != 2 {
		t.Fatalf("meeting point = %+v", dg.Rendezvous)
	}
	portB := b.status().Box.UDPPort
	wantObs := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), portB).String()
	if !dg.IPv4.Available || dg.IPv4.Mapping != "stable" || !dg.IPv4.Direct ||
		len(dg.IPv4.Observed) != 1 || dg.IPv4.Observed[0] != wantObs {
		t.Fatalf("IPv4 = %+v, want stable, direct, seen as %s", dg.IPv4, wantObs)
	}
	if dg.Network == "" || !strings.Contains(dg.Summary, "Your network: "+dg.Network) {
		t.Fatalf("network %q, summary %q", dg.Network, dg.Summary)
	}
	if len(dg.Partners) != 1 || dg.Partners[0].Connection != localapi.Connected || dg.Partners[0].Message != "" ||
		dg.Partners[0].Endpoint != netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), portA).String() {
		t.Fatalf("friends = %+v", dg.Partners)
	}
	// Each box records its own events; the partner's addresses are
	// installed by at least one of them (the other may be reached first).
	var kinds []string
	for _, x := range []*testBox{a, b} {
		evs, err := x.api.Events(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs.Events {
			kinds = append(kinds, e.Kind)
			if testing.Verbose() {
				t.Logf("%s %s %s: %s", e.At.Format("15:04:05.000"), e.Partner, e.Kind, e.Message)
			}
		}
	}
	for _, k := range []string{evStarted, evRendezvous, evNetwork, evAddress, evInstalled, evConnected} {
		if !slices.Contains(kinds, k) {
			t.Errorf("no %q event in %v", k, kinds)
		}
	}
}

// TestNotConnectedExplanation: when the partner never answers, the
// partner's last error and diagnose explain it in plan §7.4 style.
func TestNotConnectedExplanation(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	// Bob goes away; Alice restarts, so that her check runs again and
	// gives up after ConnectCheck (3 s here).
	b.stop()
	a.stop()
	a.start()
	deadline := time.Now().Add(30 * time.Second)
	var p localapi.Partner
	for time.Now().Before(deadline) {
		p = a.status().Partners[0]
		if p.LastError != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.HasPrefix(p.LastError, "Could not connect to Bob. ") || !strings.Contains(p.LastError, "Your network: ") ||
		!strings.HasSuffix(p.LastError, "bwf keeps trying in the background.") {
		t.Fatalf("last error = %q", p.LastError)
	}
	dg, err := a.api.Diagnose(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(dg.Partners) != 1 || !strings.HasPrefix(dg.Partners[0].Message, "Could not connect to Bob. ") {
		t.Fatalf("diagnose friends = %+v", dg.Partners)
	}
}

// TestLocalCandidates: the manual endpoint first, then the observed
// addresses as published by discovery, at most pairing.MaxCandidates.
func TestLocalCandidates(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	b := w.newBox("Bob", nil)
	ep := "home.example.org:41820"
	if _, err := b.api.UpdateSettings(context.Background(), localapi.Settings{ManualEndpoint: &ep}); err != nil {
		t.Fatal(err)
	}
	// Reach into the running daemon through a fresh one on the same
	// state: only localCandidates and the net state matter here.
	b.stop()
	d, err := New(b.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer d.lock.Unlock()
	var obs []netip.AddrPort
	for i := range 12 {
		obs = append(obs, netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 51, 100, byte(i + 1)}), 41820))
	}
	d.net.published = obs
	got := d.localCandidates(nil)
	if len(got) != pairing.MaxCandidates || got[0] != (pairing.Candidate{Addr: ep, Source: pairing.SourceManual}) ||
		got[1] != (pairing.Candidate{Addr: "198.51.100.1:41820", Source: pairing.SourceObserved}) {
		t.Fatalf("localCandidates = %v", got)
	}
}
