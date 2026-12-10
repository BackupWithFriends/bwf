package e2e

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// These tests check the daemon against the protocol as written in
// docs/dev/contracts.md, using only internal/pairing and internal/tunnel on
// the other side, so that a daemon that is merely consistent with itself
// (for example one that used a key the rendezvous knows as its WireGuard
// preshared key) fails.

// scriptedPeer is the test playing a partner box by hand.
type scriptedPeer struct {
	t    *testing.T
	w    *world
	key  tunnel.PrivateKey
	tun  *tunnel.Tunnel
	ps   pairing.PairSecret
	keys pairing.PairKeys
	slot pairing.Slot
}

func newScriptedPeer(t *testing.T, w *world) *scriptedPeer {
	t.Helper()
	key, err := tunnel.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	tun, err := tunnel.New(tunnel.Config{PrivateKey: key, ListenPort: 0, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tun.Close() })
	return &scriptedPeer{t: t, w: w, key: key, tun: tun}
}

// acceptInvite answers an invite as slot b, exactly as contracts §12.3
// describes, and returns the inviter's message.
func (p *scriptedPeer) acceptInvite(invite string) pairing.Message {
	t := p.t
	t.Helper()
	inv, err := pairing.ParseInvite(invite)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, key := pairing.DeriveInviteKeys(inv.Secret)
	bodyA, err := p.w.rv.GetMailbox(ctx(t), mailbox, rendezvous.SlotA, 0)
	if err != nil {
		t.Fatal(err)
	}
	msgA, err := pairing.OpenMessage(key, mailbox, pairing.SlotA, bodyA)
	if err != nil {
		t.Fatal(err)
	}
	share, err := pairing.NewSecretShare()
	if err != nil {
		t.Fatal(err)
	}
	bodyB, err := pairing.SealMessage(key, mailbox, pairing.SlotB, pairing.Message{
		Kind:          pairing.KindPair,
		PublicKey:     p.key.PublicKey(),
		DisplayName:   "Scripted peer",
		OfferedQuota:  quotaB,
		ProtoVersions: []int{1},
		KeyShare:      share.KeyShare(),
		Software:      "bwf-test/1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ps, err := pairing.DerivePairSecret(share, pairing.SlotB, msgA.KeyShare)
	if err != nil {
		t.Fatal(err)
	}
	p.ps = ps
	p.keys = pairing.DerivePairKeys(ps)
	p.slot = pairing.SlotB
	if err := p.w.rv.PutMailbox(ctx(t), mailbox, rendezvous.SlotB, bodyB); err != nil {
		t.Fatal(err)
	}
	return msgA
}

// publish seals and PUTs one endpoint blob for this peer's slot.
func (p *scriptedPeer) publish(counter uint64, addr netip.AddrPort) {
	p.t.Helper()
	body, err := pairing.SealEndpointBlob(p.keys.SealKey(p.slot), p.keys.PairID, p.slot, pairing.EndpointBlob{
		Candidates: []pairing.Candidate{{Addr: addr.String(), Source: pairing.SourceManual}},
		Timestamp:  time.Now(),
		Counter:    counter,
	})
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.w.rv.PutEndpoint(ctx(p.t), p.keys.PairID, rendezvous.Slot(p.slot), body); err != nil {
		p.t.Fatal(err)
	}
}

// partnerBlob fetches and opens the daemon's endpoint blob.
func (p *scriptedPeer) partnerBlob() pairing.EndpointBlob {
	p.t.Helper()
	other := p.slot.Other()
	body, err := p.w.rv.GetEndpoint(ctx(p.t), p.keys.PairID, rendezvous.Slot(other))
	if err != nil {
		p.t.Fatalf("the daemon's endpoint blob is not under the contract's pair_id: %v", err)
	}
	blob, err := pairing.OpenEndpointBlob(p.keys.SealKey(other), p.keys.PairID, other, body)
	if err != nil {
		p.t.Fatalf("the daemon's blob does not open with the contract's endpoint key: %v", err)
	}
	if _, err := pairing.OpenEndpointBlob(p.keys.SealKey(p.slot), p.keys.PairID, other, body); err == nil {
		p.t.Fatal("the daemon's blob opens with the key of the other direction")
	}
	return blob
}

// waitPartnerCounter polls the box's state until its only pairing's
// partner_blob_counter is want.
func (b *box) waitPartnerCounter(want uint64, budget time.Duration) {
	b.w.t.Helper()
	deadline := time.Now().Add(budget)
	var got uint64
	for time.Now().Before(deadline) {
		_, _, ds := b.readState()
		if len(ds.Pairings) == 1 {
			if got = ds.Pairings[0].PartnerBlobCounter; got == want {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	b.w.t.Fatalf("%s: partner_blob_counter = %d, want %d", b.name, got, want)
}

// TestScriptedAcceptor pairs a daemon with a partner played by the test
// from the contract alone. It checks that the daemon:
//   - derives the pair secret from the X25519 key shares in slot order
//     (the pair secrets agree, and the daemon publishes under the
//     contract's pair_id);
//   - seals its endpoint blob with the contract's key for its direction,
//     and opens ours with the other one;
//   - gives WireGuard the contract's wg_psk (a handshake with our tunnel,
//     configured with that key, completes);
//   - stores the partner's blob counter and rejects an older blob, once
//     logged (contracts §5.3);
//   - keeps its own counter increasing across a clock step backwards,
//     because it stores it before publishing.
func TestScriptedAcceptor(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clock := &fakeClock{}
	a := w.startBox("Alice's NAS", func(c *daemon.Config) { c.Now = clock.Now })
	portA := a.setManualEndpoint()
	peer := newScriptedPeer(t, w)

	inv, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	msgA := peer.acceptInvite(inv.Invite)
	if ii := a.waitInvite(inv.ID, 10*time.Second); ii.State != localapi.InvitePaired {
		t.Fatalf("A's invite = %+v", ii)
	}
	if a.pairSecret() != peer.ps {
		t.Fatal("A's pair secret is not the one the contract gives (X25519 of the key shares, in slot order)")
	}

	// Our side of the tunnel: A's key, the contract's PSK, no address and
	// no keepalive, so that it never starts a handshake itself.
	if err := peer.tun.AddPeer(tunnel.PeerConfig{
		PublicKey:           msgA.PublicKey,
		PresharedKey:        peer.keys.WireGuardPSK,
		PersistentKeepalive: -1,
	}); err != nil {
		t.Fatal(err)
	}
	handshake := func() bool {
		st, err := peer.tun.PeerStats(msgA.PublicKey)
		return err == nil && !st.LastHandshake.IsZero()
	}
	ours := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), peer.tun.LocalPort())
	nowhere := netip.MustParseAddrPort("127.0.0.1:9")

	// 1. A blob A accepts: its counter is stored.
	base := uint64(time.Now().UnixMilli())
	peer.publish(base, nowhere)
	a.waitPartnerCounter(base, 15*time.Second)

	// 2. An older blob, pointing at our real address, is rejected: the
	// counter stays, nothing is installed (so no handshake reaches us),
	// and the rejection is logged once.
	peer.publish(base-1000, ours)
	time.Sleep(7 * time.Second) // several 2 s fetches and a 5 s hello cycle
	a.waitPartnerCounter(base, time.Second)
	if handshake() {
		t.Fatal("A installed the addresses from an old (replayed) blob")
	}
	if n := strings.Count(w.logs.String(), "rejected an old endpoint blob"); n != 1 {
		t.Fatalf("the replay was logged %d times, want once", n)
	}

	// 3. A newer blob with our address: A installs it and its handshake
	// with our tunnel, which uses the contract's wg_psk, completes.
	peer.publish(base+1000, ours)
	deadline := time.Now().Add(30 * time.Second)
	for !handshake() {
		if time.Now().After(deadline) {
			t.Fatal("no WireGuard handshake with the contract's preshared key")
		}
		time.Sleep(100 * time.Millisecond)
	}
	a.waitPartnerCounter(base+1000, time.Second)

	// 4. A's blob is under the contract's pair_id, sealed with the a-to-b
	// key, and carries A's manual endpoint.
	blob := peer.partnerBlob()
	if len(blob.Candidates) != 1 || blob.Candidates[0].Addr != "127.0.0.1:"+strconv.Itoa(int(portA)) {
		t.Fatalf("A's blob candidates = %+v", blob.Candidates)
	}
	_, _, ds := a.readState()
	if ds.Pairings[0].OurBlobCounter != blob.Counter {
		t.Fatalf("stored our_blob_counter %d, published %d", ds.Pairings[0].OurBlobCounter, blob.Counter)
	}

	// 5. Move A's clock back an hour and make it republish: the counter
	// still goes up, because the last one was stored.
	clock.Advance(-time.Hour)
	ep := "127.0.0.1:" + strconv.Itoa(int(portA)+1)
	if _, err := a.api.UpdateSettings(ctx(t), localapi.Settings{ManualEndpoint: &ep}); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(15 * time.Second)
	var blob2 pairing.EndpointBlob
	for {
		blob2 = peer.partnerBlob()
		if len(blob2.Candidates) == 1 && blob2.Candidates[0].Addr == ep {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("A did not republish: %+v", blob2)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := pairing.CheckCounter(blob.Counter, blob2.Counter); err != nil {
		t.Fatalf("after a clock step back the counter went %d -> %d: %v", blob.Counter, blob2.Counter, err)
	}
	_, _, ds = a.readState()
	if ds.Pairings[0].OurBlobCounter != blob2.Counter {
		t.Fatalf("stored our_blob_counter %d, published %d", ds.Pairings[0].OurBlobCounter, blob2.Counter)
	}

	inviteSecret, _ := pairing.ParseInvite(inv.Invite)
	checkLogs(t, w, derivedSecrets(a.pairSecret(), inviteSecret.Secret, inv.Invite))
}

// sealAs seals a pairing message for an invite as the given slot, as a
// hostile or broken box might.
func sealAs(t *testing.T, invite string, slot pairing.Slot, kind pairing.Kind, pub tunnel.PublicKey) []byte {
	t.Helper()
	inv, err := pairing.ParseInvite(invite)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, key := pairing.DeriveInviteKeys(inv.Secret)
	share, _ := pairing.NewSecretShare()
	body, err := pairing.SealMessage(key, mailbox, slot, pairing.Message{
		Kind: kind, PublicKey: pub, DisplayName: "Mallory", OfferedQuota: 1,
		ProtoVersions: []int{1}, KeyShare: share.KeyShare(), Software: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// putSlot writes body into an invite's mailbox slot.
func putSlot(t *testing.T, w *world, invite string, slot rendezvous.Slot, body []byte) {
	t.Helper()
	inv, err := pairing.ParseInvite(invite)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, _ := pairing.DeriveInviteKeys(inv.Secret)
	if err := w.rv.PutMailbox(ctx(t), mailbox, slot, body); err != nil {
		t.Fatal(err)
	}
}

// newKey returns a fresh public key.
func newKey(t *testing.T) tunnel.PublicKey {
	k, err := tunnel.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k.PublicKey()
}

// TestInviterWrongKind: a reply whose kind differs from the invite's fails
// the invite.
func TestInviterWrongKind(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)
	inv, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	putSlot(t, w, inv.Invite, rendezvous.SlotB, sealAs(t, inv.Invite, pairing.SlotB, pairing.KindReplace, newKey(t)))
	ii := a.waitInvite(inv.ID, 10*time.Second)
	if ii.State != localapi.InviteFailed || !strings.Contains(ii.Error, "replace") || len(a.status().Partners) != 0 {
		t.Fatalf("wrong kind: invite %+v, friends %d", ii, len(a.status().Partners))
	}
}

// TestLateReply: a reply that the inviter reads only after its invite's
// 24 hours have passed does not pair (plan §15.7).
func TestLateReply(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clock := &fakeClock{}
	a := w.startBox("Alice's NAS", func(c *daemon.Config) { c.Now = clock.Now })
	inv, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // the worker is in its long poll
	clock.Advance(pairing.InviteTTL + time.Minute)
	putSlot(t, w, inv.Invite, rendezvous.SlotB, sealAs(t, inv.Invite, pairing.SlotB, pairing.KindPair, newKey(t)))
	time.Sleep(time.Second)
	if n := len(a.status().Partners); n != 0 {
		t.Fatalf("a late reply paired: %d friends", n)
	}
}

// TestAcceptorConflict: an acceptor whose slot b PUT is refused stores
// nothing and says why (plan §15.7): 409 when another box answered first,
// 410 when the inviter deleted the mailbox between our read and our write
// (used, cancelled or expired there: the same answer as a 410 on the read).
func TestAcceptorConflict(t *testing.T) {
	t.Parallel()
	for _, gone := range []bool{false, true} {
		name := "409 another server answered"
		if gone {
			name = "410 mailbox deleted"
		}
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			b := w.startBox("Bob's Pi", nil)
			addr, err := rendezvous.ParseAddress(w.rvAddr)
			if err != nil {
				t.Fatal(err)
			}
			s, _ := pairing.NewInviteSecret()
			invite := pairing.Invite{Secret: s, Host: addr.Host, Port: addr.Port}.SecretString()
			putSlot(t, w, invite, rendezvous.SlotA, sealAs(t, invite, pairing.SlotA, pairing.KindPair, newKey(t)))
			mailbox, _ := pairing.DeriveInviteKeys(s)
			if gone {
				// Delete the mailbox just before B's reply arrives.
				w.setHook(func(r *http.Request) {
					if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/b") {
						if err := w.rv.DeleteMailbox(context.Background(), mailbox); err != nil {
							t.Error(err)
						}
					}
				})
			} else {
				putSlot(t, w, invite, rendezvous.SlotB, []byte("someone else answered first"))
			}
			_, err = b.api.Accept(ctx(t), invite, quotaB)
			ae := apiError(t, err)
			want := "used by another server"
			if gone {
				want = "already been used or cancelled, or it has expired"
			}
			if ae.Status != 422 || !strings.Contains(ae.Message, want) {
				t.Fatalf("accept: %+v", ae)
			}
			if n := len(b.status().Partners); n != 0 {
				t.Fatalf("%d friends stored", n)
			}
		})
	}
}

// holdWaits makes the rendezvous hold every long poll on a slot b (the
// inviter workers' wait for the reply) until release is called. It returns
// release, which is also run at cleanup.
func holdWaits(t *testing.T, w *world) (release func()) {
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	w.setHook(func(r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/b") && r.URL.Query().Get("wait") != "" && r.URL.Query().Get("wait") != "0" {
			select {
			case <-gate:
			case <-r.Context().Done():
			}
		}
	})
	return release
}

// TestCrossedInvites: two people invite each other and each accepts the
// other's invite before either inviter has read its reply. Both boxes
// must end up with the same single pairing, which connects (contracts
// §12.7): the one from the invite of the box with the smaller public key.
func TestCrossedInvites(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)
	b := w.startBox("Bob's Pi", nil)
	a.setManualEndpoint()
	b.setManualEndpoint()
	release := holdWaits(t, w)

	invA, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	invB, err := b.api.CreateInvite(ctx(t), quotaB)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var errA, errB error
	wg.Add(2)
	go func() { defer wg.Done(); _, errA = a.api.Accept(ctx(t), invB.Invite, quotaA) }()
	go func() { defer wg.Done(); _, errB = b.api.Accept(ctx(t), invA.Invite, quotaB) }()
	wg.Wait()
	if errA != nil || errB != nil {
		t.Fatalf("accepts: %v / %v", errA, errB)
	}
	start := time.Now()
	release()

	// The smaller key's invite wins.
	winner, loser := a, b
	winInv, loseInv := invA, invB
	pa, pb := pubOf(t, a), pubOf(t, b)
	if strings.Compare(string(pb[:]), string(pa[:])) < 0 {
		winner, loser = b, a
		winInv, loseInv = invB, invA
	}
	if ii := winner.waitInvite(winInv.ID, 15*time.Second); ii.State != localapi.InvitePaired {
		t.Fatalf("%s's invite = %+v, want paired", winner.name, ii)
	}
	if ii := loser.waitInvite(loseInv.ID, 15*time.Second); ii.State != localapi.InviteFailed || !strings.Contains(ii.Error, "already paired") {
		t.Fatalf("%s's invite = %+v, want failed: already paired", loser.name, ii)
	}
	winner.waitConnected(60*time.Second, start)
	loser.waitConnected(60*time.Second, start)
	if a.pairSecret() != b.pairSecret() {
		t.Fatal("the two servers hold different pair secrets")
	}
	if winner.onlyPartner().Slot != "a" || loser.onlyPartner().Slot != "b" {
		t.Fatal("the winner should be slot a, the loser slot b")
	}
}

// pubOf returns a box's public key.
func pubOf(t *testing.T, b *box) tunnel.PublicKey {
	k, err := tunnel.ParsePublicKey(b.status().Box.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// TestCancelAfterReply: cancelling an invite whose reply has already been
// posted does not strand the acceptor: the inviter completes the pairing
// and says so (contracts §12.2).
func TestCancelAfterReply(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)
	b := w.startBox("Bob's Pi", nil)
	a.setManualEndpoint()
	holdWaits(t, w) // A's worker never sees the reply by itself

	inv, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := b.api.Accept(ctx(t), inv.Invite, quotaB); err != nil {
		t.Fatal(err)
	}
	ae := apiError(t, a.api.CancelInvite(ctx(t), inv.ID))
	if ae.Status != 409 || !strings.Contains(ae.Message, "Bob's Pi accepted it") {
		t.Fatalf("cancel after the reply: %+v", ae)
	}
	if ii, _ := a.api.Invite(ctx(t), inv.ID); ii.State != localapi.InvitePaired {
		t.Fatalf("invite = %+v, want paired", ii)
	}
	a.waitConnected(60*time.Second, start)
	b.waitConnected(60*time.Second, start)
}

// TestUnconfirmedAcceptorRemoved: when the inviter's invite expires before
// its box reads the reply, the acceptor is told the pairing is not
// confirmed and removes it after 48 hours (contracts §12.3).
func TestUnconfirmedAcceptorRemoved(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clockA, clockB := &fakeClock{}, &fakeClock{}
	a := w.startBox("Alice's NAS", func(c *daemon.Config) { c.Now = clockA.Now })
	b := w.startBox("Bob's Pi", func(c *daemon.Config) {
		c.Now = clockB.Now
		c.ConnectCheck = 2 * time.Second
	})
	release := holdWaits(t, w)

	inv, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(ctx(t), inv.Invite, quotaB); err != nil {
		t.Fatal(err)
	}
	// A's invite expires before A reads the reply.
	clockA.Advance(pairing.InviteTTL + time.Minute)
	if ii, err := a.api.Invite(ctx(t), inv.ID); err != nil || ii.State != localapi.InviteExpired {
		t.Fatalf("A's invite = %+v, %v", ii, err)
	}
	release()
	if n := len(a.status().Partners); n != 0 {
		t.Fatalf("A has %d friends", n)
	}

	// B explains what it is waiting for.
	deadline := time.Now().Add(20 * time.Second)
	for {
		p := b.onlyPartner()
		if strings.Contains(p.LastError, "has not confirmed the pairing") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("B's friend = %+v", p)
		}
		time.Sleep(200 * time.Millisecond)
	}

	// 48 hours later B removes it (checked when B next looks, here at
	// once after a restart).
	clockB.Advance(48*time.Hour + time.Minute)
	b.stop()
	b.start()
	deadline = time.Now().Add(20 * time.Second)
	for len(b.status().Partners) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("B kept the unconfirmed pairing")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestExpiryDoesNotWaitForRendezvous: a status request that notices an
// expired invite answers at once, even if the rendezvous hangs.
func TestExpiryDoesNotWaitForRendezvous(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clock := &fakeClock{}
	a := w.startBox("Alice's NAS", func(c *daemon.Config) { c.Now = clock.Now })
	if _, err := a.api.CreateInvite(ctx(t), quotaA); err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	w.setHook(func(r *http.Request) {
		if r.Method == http.MethodDelete {
			select {
			case <-gate:
			case <-r.Context().Done():
			}
		}
	})
	clock.Advance(pairing.InviteTTL + time.Minute)
	start := time.Now()
	s := a.status()
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("status took %v while the meeting point hung", d)
	}
	if len(s.PendingInvites) != 0 {
		t.Fatalf("pending invites after expiry: %+v", s.PendingInvites)
	}
}

// TestSecondDaemonSameDataDir: a second daemon on the same data directory
// is refused even with a different socket.
func TestSecondDaemonSameDataDir(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)
	cfg := a.cfg
	cfg.Logger = nil
	cfg.SocketPath = a.socket + "2"
	_, err := daemon.New(cfg)
	if err == nil || !strings.Contains(err.Error(), "another bwfd is already running with this data directory") {
		t.Fatalf("second daemon: %v", err)
	}
	// After A stops, the directory is free again.
	a.stop()
	d, err := daemon.New(cfg)
	if err != nil {
		t.Fatalf("after the first stopped: %v", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(runCtx) }()
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
