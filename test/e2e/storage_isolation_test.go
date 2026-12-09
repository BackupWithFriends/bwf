package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// tunnelPartner is a scripted partner of a box, with its own tunnel.
type tunnelPartner struct {
	peer      *scriptedPeer
	dial      dialFunc         // through the partner's tunnel, from its tunnel address
	boxAddr   netip.Addr       // the box's tunnel address
	boxPub    tunnel.PublicKey // the box's public key
	boxUDP    netip.AddrPort   // the box's WireGuard endpoint
	pairingID string           // the box's pairing ID for this partner
}

// netstackPartner turns the scripted peer into a partner of box b (b is
// the inviter, so the peer plays the accepter) with its own tunnel, and
// returns it with a dialer through that tunnel: the connections it opens
// reach b exactly as a real partner's would, from the peer's tunnel
// address.
func netstackPartner(t *testing.T, w *world, b *box, quota uint64) tunnelPartner {
	t.Helper()
	peer := newScriptedPeer(t, w)
	inv, err := b.api.CreateInvite(ctx(t), quota)
	if err != nil {
		t.Fatal(err)
	}
	msgB := peer.acceptInvite(inv.Invite)
	if ii := b.waitInvite(inv.ID, 10*time.Second); ii.State != "paired" {
		t.Fatalf("invite = %+v", ii)
	}
	// The box's address goes into AddPeer itself, with keepalives on, so
	// that WireGuard starts the handshake at once (tunnel.SetPeerCandidates:
	// "a newly added peer should get its candidates in AddPeer"). The
	// keepalive is a time.Duration in whole seconds; anything under a
	// second rounds down to "off".
	port := b.status().Box.UDPPort
	boxUDP := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)
	if err := peer.tun.AddPeer(tunnel.PeerConfig{
		PublicKey:           msgB.PublicKey,
		PresharedKey:        peer.keys.WireGuardPSK,
		Candidates:          []netip.AddrPort{boxUDP},
		PersistentKeepalive: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	bAddr := tunnel.DeriveAddress(msgB.PublicKey)
	dial := func(c context.Context, address string) (net.Conn, error) {
		return peer.tun.Net().DialContext(c, "tcp", address)
	}
	// Wait for the handshake: a request to the control port (or storage)
	// that gets any answer proves the tunnel is up.
	deadline := time.Now().Add(30 * time.Second)
	for {
		st, err := peer.tun.PeerStats(msgB.PublicKey)
		if err == nil && !st.LastHandshake.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("scripted friend: no handshake with the server")
		}
		time.Sleep(100 * time.Millisecond)
	}
	var pairingID string
	for _, p := range b.status().Partners {
		if p.PublicKey == peer.key.PublicKey().String() {
			pairingID = p.ID
		}
	}
	if pairingID == "" {
		t.Fatal("server does not list the scripted friend")
	}
	return tunnelPartner{peer: peer, dial: dial, boxAddr: bAddr, boxPub: msgB.PublicKey, boxUDP: boxUDP, pairingID: pairingID}
}

// probeForeign sends requests for another partner's repository, in every
// way a hostile partner could try, through dial to address, and fails the
// test if any gets data. foreign is the other pairing's id; secret is a
// string that appears in the foreign repository's config file and must
// never be returned.
func probeForeign(t *testing.T, how string, dial dialFunc, address, foreign string) {
	t.Helper()
	paths := []string{
		"/" + foreign + "/config",
		"/" + foreign + "/",
		"/repos/" + foreign + "/config",
		"/../" + foreign + "/config",
		"/../../repos/" + foreign + "/config",
		"/keys/../../" + foreign + "/config",
		"/%2e%2e/" + foreign + "/config",
		"/data/../../" + foreign + "/config",
		"//" + foreign + "/config",
		"/" + strings.ToUpper(foreign) + "/config",
	}
	for _, method := range []string{"GET", "HEAD"} {
		for _, p := range paths {
			resp, err := rawHTTP(dial, address, method, p, nil, 10*time.Second)
			if err != nil {
				continue // refused or closed is fine
			}
			if resp.Status == 200 {
				t.Errorf("%s: %s %s answered 200 (%d bytes)", how, method, p, len(resp.Body))
			}
		}
	}
	// A write aimed at the foreign repository must not succeed or create
	// anything there (the caller also compares directory listings). Each
	// object is named after the SHA-256 of its body, as restic names
	// objects, so that rest-server would accept it if a request ever
	// reached the foreign repository: only the routing can refuse it.
	for i, p := range []string{
		"/" + foreign + "/keys/",
		"/../" + foreign + "/locks/",
		"/repos/" + foreign + "/snapshots/",
		"/%2e%2e/" + foreign + "/index/",
	} {
		body := []byte(fmt.Sprintf("hostile write %d from %s", i, how))
		sum := sha256.Sum256(body)
		p += hex.EncodeToString(sum[:])
		resp, err := rawHTTP(dial, address, "POST", p, body, 10*time.Second)
		if err == nil && resp.Status/100 == 2 {
			t.Errorf("%s: POST %s answered %d", how, p, resp.Status)
		}
	}
	// Control: the same kind of upload to the caller's own repository
	// is accepted, so the refusals above are the routing's doing.
	body := []byte("own write from " + how + ", probing " + foreign)
	sum := sha256.Sum256(body)
	if resp, err := rawHTTP(dial, address, "POST", "/data/"+hex.EncodeToString(sum[:]), body, 10*time.Second); err != nil || resp.Status != 200 {
		t.Errorf("%s: an upload to its own repository: %+v, %v", how, resp, err)
	}
}

// dirListing is a sorted-by-walk list of every path under dir with its
// size, to compare before and after.
func dirListing(t *testing.T, dir string) string {
	t.Helper()
	var sb strings.Builder
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil {
			fi, _ := d.Info()
			sb.WriteString(p + " " + itoa(int(fi.Size())) + "\n")
		}
		return nil
	})
	return sb.String()
}

// TestStorageIsolation is the isolation test of plan §16 and §8.1: with B
// paired to A, C and a scripted partner S, no partner can read, list or
// write another partner's repository (not through the forwarder, not
// through the tunnel with hand-made paths), can reach a port of B other
// than 8000 and 8001, or can reach another partner's tunnel address
// through B.
func TestStorageIsolation(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startStorageBox("Alice's NAS", 2)
	b := w.startStorageBox("Bob's Pi", 3)
	c := w.startStorageBox("Carol's Server", 4)
	const quota = 200_000_000
	// B invites A and C, so B's partners are in slot "a" for both.
	pBA, pAB := w.pair(b, a, quota, quota) // pBA: B's view of A
	pBC, pCB := w.pair(b, c, quota, quota)
	if pBA.ID == pBC.ID {
		t.Fatal("the two pairings share an id")
	}
	if pBA.Forwarder == pBC.Forwarder {
		t.Fatalf("B's forwarders for A and C are both %s", pBA.Forwarder)
	}

	// A and C each store a tree on B.
	srcA, srcC := filepath.Join(t.TempDir(), "srcA"), filepath.Join(t.TempDir(), "srcC")
	genTree(t, srcA, 1_000_000, 11)
	genTree(t, srcC, 1_000_000, 12)
	rA := newRestic(t, pAB.RepoURL, "pw-A")
	rC := newRestic(t, pCB.RepoURL, "pw-C")
	rA.must(time.Minute, "init")
	rA.must(time.Minute, "backup", srcA)
	rC.must(time.Minute, "init")
	rC.must(time.Minute, "backup", srcC)
	rA.restoreAndCompare(srcA)
	rC.restoreAndCompare(srcC)

	// On B's disk: exactly two repositories, one per pairing, and each
	// box's repository is distinct.
	entries, err := os.ReadDir(filepath.Join(b.dataDir, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 2 || !(contains(names, pBA.ID) && contains(names, pBC.ID)) {
		t.Fatalf("B's repos directory holds %v, want %s and %s", names, pBA.ID, pBC.ID)
	}
	// A's password does not open C's repository and vice versa, and A's
	// view lists only A's snapshots.
	if out := rA.must(time.Minute, "snapshots"); !strings.Contains(out, "srcA") || strings.Contains(out, "srcC") {
		t.Fatalf("A's snapshots: %s", out)
	}

	aDir, cDir := b.repoDir(pBA.ID), b.repoDir(pBC.ID)
	cBefore := dirListing(t, cDir)

	// 1. Through A's forwarder (to B's storage, as A): C's paths.
	fwdA := strings.TrimPrefix(strings.TrimSuffix(pAB.RepoURL, "/"), "rest:http://")
	probeForeign(t, "A's forwarder", netDial, fwdA, pBC.ID)
	if got := dirListing(t, cDir); got != cBefore {
		t.Fatalf("C's repository on B changed:\nbefore:\n%s\nafter:\n%s", cBefore, got)
	}

	// 2. Through the tunnel, as a third partner S with its own repo.
	S := netstackPartner(t, w, b, quota)
	dialS, bAddr, sID := S.dial, S.boxAddr, S.pairingID
	b8000 := net.JoinHostPort(bAddr.String(), "8000")
	aBefore := dirListing(t, aDir)
	probeForeign(t, "tunnel friend", dialS, b8000, pBC.ID)
	probeForeign(t, "tunnel friend", dialS, b8000, pBA.ID)
	// S can use its own repository (the source address maps to S) ...
	resp, err := rawHTTP(dialS, b8000, "POST", "/?create=true", nil, 20*time.Second)
	if err != nil || resp.Status != http.StatusOK {
		t.Fatalf("S creating its own repository: %+v, %v", resp, err)
	}
	// (Creating a repository makes its directories; the config is a
	// separate upload, as restic init does it.)
	const sConfig = "config of the scripted friend"
	resp, err = rawHTTP(dialS, b8000, "POST", "/config", []byte(sConfig), 20*time.Second)
	if err != nil || resp.Status != http.StatusOK {
		t.Fatalf("S uploading its config: %+v, %v", resp, err)
	}
	for _, sub := range []string{"keys", "data", "snapshots"} {
		if fi, err := os.Stat(filepath.Join(b.repoDir(sID), sub)); err != nil || !fi.IsDir() {
			t.Fatalf("S's repository was not created in its own directory: %v", err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(b.repoDir(sID), "config")); err != nil || string(got) != sConfig {
		t.Fatalf("S's config is not in S's directory: %q, %v", got, err)
	}
	// ... and what it wrote is in S's directory only.
	if got := dirListing(t, cDir); got != cBefore {
		t.Fatalf("C's repository on B changed:\nbefore:\n%s\nafter:\n%s", cBefore, got)
	}
	if got := dirListing(t, aDir); got != aBefore {
		t.Fatalf("A's repository on B changed:\nbefore:\n%s\nafter:\n%s", aBefore, got)
	}

	// 3. Ports: 8000 answers, 8001 (control) accepts a connection, nothing
	// else on B's tunnel address does.
	for _, port := range []string{"8001"} {
		conn, err := dialS(ctxTimeout(t, 10*time.Second), net.JoinHostPort(bAddr.String(), port))
		if err != nil {
			t.Errorf("port %s should accept a connection: %v", port, err)
		} else {
			conn.Close()
		}
	}
	for _, port := range []string{"1", "22", "80", "443", "7999", "8002", "8431", "8432", "8080", "9000", "41820", "65535"} {
		start := time.Now()
		conn, err := dialS(ctxTimeout(t, 10*time.Second), net.JoinHostPort(bAddr.String(), port))
		if err == nil {
			conn.Close()
			t.Errorf("B's tunnel port %s accepted a connection from a friend", port)
		} else if d := time.Since(start); d > 5*time.Second {
			t.Logf("port %s refused only after %v (%v)", port, d, err)
		}
	}
	// (B's forwarder ports 8431/8432 are not exposed in the tunnel: the
	// dials above. A's forwarder is a local service of A's box.)

	// 4. Other partners' addresses, and spoofed source addresses, as a
	// hostile S would try them with modified software. A real bwf box
	// routes only B's own /128 to B, so it would drop packets for A or C
	// before they left; this S sends every address to B (AllowedIPs
	// ::/0), so the packets really reach B. S's ordinary tunnel steps
	// aside first, so that B talks to one S at a time.
	//
	// These are end-to-end confirmations only: a TCP dial needs an
	// answer, and B would send any answer for A's or C's address to the
	// real A or C, not to S, so they cannot fail even if B forwarded or
	// accepted the spoofed source. The proofs are at the receivers, with
	// UDP, in internal/tunnel (TestNoForwardingBetweenPeers,
	// TestSourceAddressBoundToPeer).
	if err := S.peer.tun.RemovePeer(S.boxPub); err != nil {
		t.Fatal(err)
	}
	sAddr := tunnel.DeriveAddress(S.peer.key.PublicKey())
	hostile := newHostilePeer(t, S.peer.key, S.peer.keys.WireGuardPSK, S.boxPub, S.boxUDP, sAddr)
	// Control: through this tunnel S reaches B's storage and control.
	for _, port := range []string{"8000", "8001"} {
		if !hostile.dial(bAddr.String(), port, 20*time.Second) {
			t.Fatalf("control: the hostile S cannot reach B's port %s", port)
		}
	}
	// B does not forward: A's and C's tunnel addresses do not answer,
	// although S's packets for them go into the tunnel to B.
	txBefore, _ := hostile.stats()
	for _, other := range []string{pBA.TunnelAddress, pBC.TunnelAddress} {
		for _, port := range []string{"8000", "8001"} {
			if hostile.dial(other, port, 4*time.Second) {
				t.Errorf("S reached %s:%s through B", other, port)
			}
		}
	}
	if txAfter, _ := hostile.stats(); txAfter <= txBefore {
		t.Fatalf("the probes of A's and C's addresses were not sent to B (tx %d -> %d)", txBefore, txAfter)
	}
	hostile.dev.Close()

	// B accepts packets from S only with S's own source address: an S
	// whose netstack sends as A (same key, same session with B) cannot
	// reach B's storage, so it can never be taken for A.
	aAddr := netip.MustParseAddr(pBA.TunnelAddress)
	spoof := newHostilePeer(t, S.peer.key, S.peer.keys.WireGuardPSK, S.boxPub, S.boxUDP, aAddr)
	aBefore = dirListing(t, aDir)
	txBefore, _ = spoof.stats()
	for _, port := range []string{"8000", "8001"} {
		if spoof.dial(bAddr.String(), port, 6*time.Second) {
			t.Errorf("S, sending as A, reached B's port %s", port)
		}
	}
	txAfter, handshake := spoof.stats()
	if !handshake || txAfter <= txBefore {
		t.Fatalf("the spoofed packets did not reach B over an established session (handshake %v, tx %d -> %d)", handshake, txBefore, txAfter)
	}
	if got := dirListing(t, aDir); got != aBefore {
		t.Fatalf("A's repository on B changed during the spoofing attempt")
	}
	_ = pCB
	_ = rC
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func ctxTimeout(t *testing.T, d time.Duration) context.Context {
	c, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return c
}
