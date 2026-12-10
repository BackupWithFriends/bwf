package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// TestHandshakeClock: handshake ages are measured on the monotonic clock,
// so a wall-clock step (simulated by reported handshake times far in the
// past or future) neither ages a fresh handshake nor keeps an old one
// young.
func TestHandshakeClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	c := newHandshakeClock(start)
	wall := func(t time.Time) time.Time { return t.Round(0) } // drop the monotonic reading, like wireguard-go's value

	if _, ok := c.observe(time.Time{}, start.Add(time.Second)); ok {
		t.Fatal("a handshake reported before any happened")
	}
	// A normal handshake 2 s before the look: its wall-clock age is trusted
	// because it is younger than the previous look.
	now := start.Add(10 * time.Second)
	hs := wall(now.Add(-2 * time.Second))
	if age, ok := c.observe(hs, now); !ok || age != 2*time.Second {
		t.Fatalf("age = %v, %v; want 2s", age, ok)
	}
	// The same value later: ages with the monotonic clock.
	if age, _ := c.observe(hs, now.Add(100*time.Second)); age != 102*time.Second {
		t.Fatalf("age = %v, want 102s", age)
	}

	// The clock was stepped forward by 10 minutes before the next
	// handshake was seen: its wall-clock age (10 min) is older than the
	// previous look, so it counts from the look. Up, not down.
	now = now.Add(110 * time.Second)
	hs = wall(now.Add(-10 * time.Minute))
	if age, ok := c.observe(hs, now); !ok || age != 0 {
		t.Fatalf("after a forward step: age = %v, %v; want 0", age, ok)
	}
	// ...and from then on it ages normally, so a dead tunnel still goes
	// down after the window.
	if age, _ := c.observe(hs, now.Add(TunnelUpWindow)); age != TunnelUpWindow {
		t.Fatalf("age = %v, want %v", age, TunnelUpWindow)
	}

	// The clock was stepped back by an hour: a new handshake has an
	// earlier wall-clock time than the last one, and in the future
	// relative to... nothing: it is still noticed as new.
	now = now.Add(TunnelUpWindow + time.Second)
	hs2 := wall(hs.Add(-time.Hour))
	if age, ok := c.observe(hs2, now); !ok || age != 0 {
		t.Fatalf("after a backward step: age = %v, %v; want 0", age, ok)
	}
	// A handshake reported in the future (backward step after it).
	now = now.Add(5 * time.Second)
	if age, ok := c.observe(wall(now.Add(time.Hour)), now); !ok || age != 0 {
		t.Fatalf("future handshake: age = %v, %v; want 0", age, ok)
	}
	// A reading taken before the last one recorded changes nothing.
	if age, ok := c.observe(time.Time{}, now.Add(-time.Second)); !ok || age != 0 {
		t.Fatalf("stale reading: age = %v, %v; want 0 (clamped)", age, ok)
	}
	if age, ok := c.observe(wall(now.Add(time.Hour)), now.Add(2*time.Second)); !ok || age != 2*time.Second {
		t.Fatalf("after a stale reading: age = %v, %v; want 2s", age, ok)
	}
	// The peer was removed: no handshake.
	if _, ok := c.observe(time.Time{}, now.Add(3*time.Second)); ok {
		t.Fatal("handshake after the peer was removed")
	}
}

func TestRendezvousBackoff(t *testing.T) {
	t.Parallel()
	if got := rendezvousBackoff(&rendezvous.StatusError{Status: 429, RetryAfter: 7 * time.Second}); got != 7*time.Second {
		t.Errorf("429 with Retry-After 7s: %v", got)
	}
	if got := rendezvousBackoff(&rendezvous.StatusError{Status: 503, RetryAfter: 24 * time.Hour}); got != maxRetryAfter {
		t.Errorf("a huge Retry-After: %v, want the cap %v", got, maxRetryAfter)
	}
	if got := rendezvousBackoff(fmt.Errorf("put endpoint: %w", rendezvous.ErrRateLimited)); got != overloadBackoff {
		t.Errorf("429 without Retry-After: %v", got)
	}
	if got := rendezvousBackoff(errors.New("connection refused")); got != 0 {
		t.Errorf("other error: %v", got)
	}
	for range 1000 {
		if j := jitter(10 * time.Second); j < 9*time.Second || j > 11*time.Second {
			t.Fatalf("jitter(10s) = %v", j)
		}
	}
}

// pairingOf returns a stopped box's only pairing, read from its state file.
func pairingOf(t *testing.T, b *testBox) state.Pairing {
	t.Helper()
	st, err := state.Open(b.cfg.DataDir, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ps := st.Get().Pairings
	if len(ps) != 1 {
		t.Fatalf("%d pairings", len(ps))
	}
	return ps[0]
}

// rvClient returns a rendezvous client for the world's rendezvous.
func (w *testWorld) rvClient() *rendezvous.Client {
	addr, err := rendezvous.ParseAddress(w.rvAddr)
	if err != nil {
		w.t.Fatal(err)
	}
	return rendezvous.NewClient(addr, rendezvous.ClientOptions{})
}

// publishAs seals and publishes a blob in p's own slot, as p's box would.
func publishAs(t *testing.T, w *testWorld, p state.Pairing, cands ...pairing.Candidate) {
	t.Helper()
	keys := pairing.DerivePairKeys(pairing.PairSecret(p.PairSecret))
	slot, err := pairing.ParseSlot(p.Slot)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	body, err := pairing.SealEndpointBlob(keys.SealKey(slot), keys.PairID, slot, pairing.EndpointBlob{
		Candidates: cands,
		Timestamp:  now,
		Counter:    pairing.NextCounter(p.OurBlobCounter, now),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.rvClient().PutEndpoint(context.Background(), keys.PairID, rendezvous.Slot(slot), body); err != nil {
		t.Fatal(err)
	}
}

// ownBlob reads and opens the blob p's box published in its slot.
func ownBlob(t *testing.T, w *testWorld, p state.Pairing) pairing.EndpointBlob {
	t.Helper()
	keys := pairing.DerivePairKeys(pairing.PairSecret(p.PairSecret))
	slot, _ := pairing.ParseSlot(p.Slot)
	body, err := w.rvClient().GetEndpoint(context.Background(), keys.PairID, rendezvous.Slot(slot))
	if err != nil {
		t.Fatal(err)
	}
	blob, err := pairing.OpenEndpointBlob(keys.SealKey(slot), keys.PairID, slot, body)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

// TestKeepaliveOnAfterConnect: once connected, both boxes' WireGuard peers
// have the 25 s persistent keepalive on (plan §7.3). It keeps the NAT
// mappings open and the handshakes going; without it an idle tunnel goes
// down every 180 s, which no status poll would notice.
func TestKeepaliveOnAfterConnect(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	for _, x := range []*testBox{a, b} {
		pub := x.d.store.Get().Pairings[0].PartnerPublicKey
		st, err := x.d.tun.PeerStats(pub)
		if err != nil {
			t.Fatal(err)
		}
		if st.PersistentKeepalive != tunnel.DefaultPersistentKeepalive {
			t.Errorf("%s: persistent keepalive = %v, want %v", x.status().Box.DisplayName, st.PersistentKeepalive, tunnel.DefaultPersistentKeepalive)
		}
	}
}

// TestReconnectFetchesWhileDown: when the tunnel goes down, the box fetches
// the partner's blob again and installs the new addresses (plan §7.3), the
// path that recovers from an address change. The partner is replaced by
// a test listener at a new address, so that only the survivor's own fetch
// can find it (a restarted partner would reach the survivor by itself).
func TestReconnectFetchesWhileDown(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", func(c *Config) {
		fastConfig(c)
		c.hooks.upWindow = 4 * time.Second // the tunnel counts as down 4 s after the last handshake
	})
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)

	b.stop()
	ln, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	moved := ln.LocalAddr().(*net.UDPAddr).AddrPort()
	publishAs(t, w, pairingOf(t, b), pairing.Candidate{Addr: moved.String(), Source: pairing.SourceObserved})

	// Alice must notice the tunnel is down, fetch, install the new address
	// and send WireGuard packets there.
	ln.SetReadDeadline(time.Now().Add(30 * time.Second))
	buf := make([]byte, 2048)
	n, _, err := ln.ReadFromUDPAddrPort(buf)
	if err != nil {
		t.Fatalf("no WireGuard packet at the friend's new address %s: %v (Alice: %+v)", moved, err, a.status().Partners)
	}
	if n < 32 || buf[1] != 0 || buf[2] != 0 || buf[3] != 0 || buf[0] < 1 || buf[0] > 4 {
		t.Fatalf("got %d bytes starting %x; want a WireGuard message", n, buf[:min(n, 4)])
	}
}

// TestDiscoveryFollowsRendezvousSetting: "bwf settings --rendezvous" moves
// address discovery to the new rendezvous at once; the old one is not
// used any more, even when it disappears.
func TestDiscoveryFollowsRendezvousSetting(t *testing.T) {
	t.Parallel()
	old := newEchoWorld(t)
	next := newEchoWorld(t)
	x := old.newBox("Alice", fastConfig)
	// Store the old rendezvous as the setting, then run from the setting
	// alone (no override).
	ctx := context.Background()
	if _, err := x.api.UpdateSettings(ctx, settingsRV(old.rvAddr)); err != nil {
		t.Fatal(err)
	}
	x.stop()
	x.cfg.Rendezvous = ""
	x.start()
	waitFor(t, 10*time.Second, "discovery at the old meeting point", func() bool {
		x.d.net.mu.Lock()
		defer x.d.net.mu.Unlock()
		return x.d.net.rvAddr == mustAddr(t, old.rvAddr) && x.d.net.rvErr == ""
	})

	if _, err := x.api.UpdateSettings(ctx, settingsRV(next.rvAddr)); err != nil {
		t.Fatal(err)
	}
	// Take the old rendezvous away entirely.
	old.closeAll()
	waitFor(t, 10*time.Second, "discovery at the new meeting point", func() bool {
		x.d.net.mu.Lock()
		defer x.d.net.mu.Unlock()
		return x.d.net.rvAddr == mustAddr(t, next.rvAddr) && x.d.net.rvErr == "" &&
			x.d.net.serversFor == mustAddr(t, next.rvAddr)
	})
	if dg, err := x.api.Diagnose(ctx); err != nil || !dg.Rendezvous.Reachable || dg.Rendezvous.Address != mustAddr(t, next.rvAddr) {
		t.Fatalf("diagnose meeting point = %+v, %v", dg.Rendezvous, err)
	}
	// Further rounds stay on the new rendezvous.
	x.d.kickDiscovery()
	time.Sleep(2 * time.Second)
	x.d.net.mu.Lock()
	addr, rvErr := x.d.net.rvAddr, x.d.net.rvErr
	x.d.net.mu.Unlock()
	if addr != mustAddr(t, next.rvAddr) || rvErr != "" {
		t.Fatalf("discovery went back to %s (err %q)", addr, rvErr)
	}
	for _, e := range x.d.events.list(0) {
		if strings.Contains(e.Message, "cannot be used") {
			t.Errorf("event %q", e.Message)
		}
	}
}

func settingsRV(s string) localapi.Settings {
	return localapi.Settings{Rendezvous: &s}
}

// TestRestartKeepsObservedAddresses: a box that restarts while the echo
// does not answer keeps publishing the observed addresses of its previous
// blob, instead of a blob without them that would make the partner forget
// where it is.
func TestRestartKeepsObservedAddresses(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	b.stop()
	before := ownBlob(t, w, pairingOf(t, b))
	var observed []pairing.Candidate
	for _, c := range before.Candidates {
		if c.Source == pairing.SourceObserved {
			observed = append(observed, c)
		}
	}
	if len(observed) == 0 {
		t.Fatalf("Bob's blob has no observed address: %+v", before.Candidates)
	}

	// Bob restarts with discovery pointed at a rendezvous without an echo;
	// the pairing still publishes at the first one.
	silent := newTestWorld(t)
	b.cfg.Rendezvous = silent.rvAddr
	b.start()
	var after pairing.EndpointBlob
	waitFor(t, 15*time.Second, "Bob's first publish after the restart", func() bool {
		after = ownBlob(t, w, pairingOf2(t, b))
		return after.Counter > before.Counter
	})
	for _, c := range observed {
		if !slices.Contains(after.Candidates, c) {
			t.Fatalf("after the restart Bob published %+v, without the observed %v", after.Candidates, c)
		}
	}
}

// pairingOf2 returns a running box's only pairing.
func pairingOf2(t *testing.T, b *testBox) state.Pairing {
	t.Helper()
	ps := b.d.store.Get().Pairings
	if len(ps) != 1 {
		t.Fatalf("%d pairings", len(ps))
	}
	return ps[0]
}

// TestRestartPublishesOnce: a restart publishes once per pairing, not
// once for the first publish and again for the first network check's
// republish request.
func TestRestartPublishesOnce(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	puts := map[string]int{} // by slot
	w := newEchoWorldHook(t, func(r *http.Request) {
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/endpoints/") {
			mu.Lock()
			puts[r.URL.Path[len(r.URL.Path)-1:]]++
			mu.Unlock()
		}
	})
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	b.stop()
	slot := pairingOf(t, b).Slot
	mu.Lock()
	clear(puts)
	mu.Unlock()
	b.start()
	time.Sleep(8 * time.Second) // FirstPublishWait (6 s) and the first network check
	mu.Lock()
	n := puts[slot]
	mu.Unlock()
	if n != 1 {
		t.Fatalf("Bob published %d times after the restart, want once", n)
	}
}

// TestBlobRejectionLoggedOnce: a slot that keeps serving a blob that does
// not open is logged and recorded once per run, not on every fetch, so
// that it cannot push the real events out of the event ring.
func TestBlobRejectionLoggedOnce(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", func(c *Config) {
		fastConfig(c)
		c.hooks.upWindow = 3 * time.Second // down soon after Bob leaves: fetch every 2-3 s
	})
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.stop()
	pb := pairingOf(t, b)
	keys := pairing.DerivePairKeys(pairing.PairSecret(pb.PairSecret))
	slot, _ := pairing.ParseSlot(pb.Slot)
	garbage := func() {
		junk := make([]byte, 200)
		rand.Read(junk)
		if err := w.rvClient().PutEndpoint(context.Background(), keys.PairID, rendezvous.Slot(slot), junk); err != nil {
			t.Fatal(err)
		}
	}
	rejected := func() int {
		n := 0
		for _, e := range a.d.events.list(0) {
			if e.Kind == evBlobRejected {
				n++
			}
		}
		return n
	}
	garbage()
	time.Sleep(12 * time.Second) // several fetches
	if n := rejected(); n != 1 {
		t.Fatalf("%d blob_rejected events after a run of bad fetches, want 1", n)
	}
	// A good blob ends the run; the next bad one is reported again.
	publishAs(t, w, pb, pairing.Candidate{Addr: "127.0.0.1:9", Source: pairing.SourceObserved})
	waitFor(t, 15*time.Second, "the good blob accepted", func() bool {
		p := a.d.store.Get().Pairings[0]
		return p.PartnerBlobCounter > pb.OurBlobCounter
	})
	garbage()
	waitFor(t, 15*time.Second, "a second rejection event", func() bool { return rejected() == 2 })
}

// waitFor polls cond every 100 ms until it holds or budget runs out.
func waitFor(t *testing.T, budget time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", budget, what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// manager is the box's manager of a friend, waiting for it to start: the
// daemon starts a friend's manager just after the pairing is saved, so a
// test that reads it right after pairing can be early (seen on Windows CI).
func (b *testBox) manager(t *testing.T, id string) *manager {
	t.Helper()
	var m *manager
	waitFor(t, 10*time.Second, "the friend's manager", func() bool {
		m = b.d.managerFor(id)
		return m != nil
	})
	return m
}
