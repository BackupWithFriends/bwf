package e2e

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
)

const (
	quotaA = 1_000_000_000 // what A offers B: 1 GB
	quotaB = 2_000_000_000 // what B offers A: 2 GB
)

// TestPairing is the M2 acceptance test (plan §17 M2, contracts §14.6):
// two daemons pair through a local rendezvous and complete a handshake and
// a hello; the invite cannot be used again; a restarted daemon reconnects;
// no secret reaches a log or is stored in the clear.
func TestPairing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)
	b := w.startBox("Bob's Pi", nil)
	portA := a.setManualEndpoint()
	b.setManualEndpoint()

	// A invites.
	inv, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^bwf1:[a-z2-7]{26}@127\.0\.0\.1:\d+$`).MatchString(inv.Invite) {
		t.Fatalf("invite string %q has the wrong form", inv.Invite)
	}
	if inv.State != localapi.InviteWaiting || inv.ExpiresAt.Sub(time.Now()) < 23*time.Hour {
		t.Fatalf("invite info = %+v", inv)
	}
	// The invite string is shown once, never again.
	if again, err := a.api.Invite(ctx(t), inv.ID); err != nil || again.Invite != "" {
		t.Fatalf("GET invite = %+v, %v; want no invite string", again, err)
	}

	// A's secret share for this invite, to check later that it never
	// reaches a log.
	_, _, dsA := a.readState()
	if len(dsA.PendingInvites) != 1 || dsA.PendingInvites[0].SecretShare == "" {
		t.Fatalf("A's pending invites: %+v", dsA.PendingInvites)
	}
	shareA := dsA.PendingInvites[0].SecretShare

	// B accepts.
	start := time.Now()
	pb, err := b.api.Accept(ctx(t), inv.Invite, quotaB)
	if err != nil {
		t.Fatal(err)
	}
	if pb.DisplayName != "Alice's NAS" || pb.Name != "Alice's NAS" {
		t.Fatalf("B's friend = %+v, want Alice's NAS", pb)
	}

	// A sees the reply and pairs.
	if ii := a.waitInvite(inv.ID, 10*time.Second); ii.State != localapi.InvitePaired || ii.PartnerID == "" {
		t.Fatalf("A's invite = %+v, want paired", ii)
	}

	// Both connect: handshake and hello.
	pA := a.waitConnected(60*time.Second, start)
	pB := b.waitConnected(60*time.Second, start)
	t.Logf("connected in %v", time.Since(start).Round(time.Millisecond))

	// Names, phrases, quotas and slots agree.
	if pA.DisplayName != "Bob's Pi" || pB.DisplayName != "Alice's NAS" {
		t.Fatalf("display names: A sees %q, B sees %q", pA.DisplayName, pB.DisplayName)
	}
	if pA.VerificationPhrase == "" || pA.VerificationPhrase != pB.VerificationPhrase ||
		len(strings.Fields(pA.VerificationPhrase)) != pairing.VerificationWords {
		t.Fatalf("phrases differ: A %q, B %q", pA.VerificationPhrase, pB.VerificationPhrase)
	}
	if pA.QuotaOfferedBytes != quotaA || pA.QuotaReceivedBytes != quotaB ||
		pB.QuotaOfferedBytes != quotaB || pB.QuotaReceivedBytes != quotaA {
		t.Fatalf("quotas: A %d/%d, B %d/%d", pA.QuotaOfferedBytes, pA.QuotaReceivedBytes,
			pB.QuotaOfferedBytes, pB.QuotaReceivedBytes)
	}
	if pA.Slot != "a" || pB.Slot != "b" || pA.Kind != "pair" || pB.Kind != "pair" {
		t.Fatalf("slots/kinds: A %s/%s, B %s/%s", pA.Slot, pA.Kind, pB.Slot, pB.Kind)
	}
	sa, sb := a.status(), b.status()
	if pA.PublicKey != sb.Box.PublicKey || pB.PublicKey != sa.Box.PublicKey ||
		pA.TunnelAddress != sb.Box.TunnelAddress || pB.TunnelAddress != sa.Box.TunnelAddress {
		t.Fatal("friend keys or tunnel addresses do not match the other server")
	}
	// The first forwarder port (8431) on A's forwarder bind, which
	// startBox sets to an address of A's own instead of the default
	// 127.0.0.1 (the default and the URL's form are unit-tested in
	// internal/state and internal/daemon's TestRepoURL).
	if pA.PartnerSoftware == "" || pA.ProtoVersion != 1 || pA.RepoURL != "rest:http://"+a.bind+":8431/" {
		t.Fatalf("A's friend = %+v", pA)
	}
	if len(sa.PendingInvites) != 0 || sa.Box.RendezvousSource != "config" {
		t.Fatalf("A's status = %+v", sa.Box)
	}

	// The mailbox was deleted (tombstone), and both endpoint slots exist.
	parsed, err := pairing.ParseInvite(inv.Invite)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, _ := pairing.DeriveInviteKeys(parsed.Secret)
	if _, err := w.rv.GetMailbox(ctx(t), mailbox, rendezvous.SlotA, 0); !errors.Is(err, rendezvous.ErrGone) {
		t.Fatalf("GET mailbox/a after pairing: %v, want ErrGone", err)
	}
	pairID := a.pairID()
	if pairID != b.pairID() {
		t.Fatal("the two servers derived different pair IDs")
	}
	for _, slot := range []rendezvous.Slot{rendezvous.SlotA, rendezvous.SlotB} {
		if _, err := w.rv.GetEndpoint(ctx(t), pairID, slot); err != nil {
			t.Fatalf("endpoint slot %v: %v", slot, err)
		}
	}

	// A third box cannot use the invite again (single use, plan §15.7).
	c := w.startBox("Carol's server", nil)
	_, err = c.api.Accept(ctx(t), inv.Invite, quotaB)
	if ae := apiError(t, err); ae.Status != 422 || !strings.Contains(ae.Message, "already been used") {
		t.Fatalf("reused invite: %+v", ae)
	}
	if len(c.status().Partners) != 0 {
		t.Fatal("C stored a pairing from a used invite")
	}
	// B cannot pair with A twice either.
	inv2, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.api.Accept(ctx(t), inv2.Invite, quotaB)
	if ae := apiError(t, err); ae.Status != 409 || !strings.Contains(ae.Message, "already paired with Alice's NAS") {
		t.Fatalf("second pairing: %+v", ae)
	}
	if err := a.api.CancelInvite(ctx(t), inv2.ID); err != nil {
		t.Fatal(err)
	}

	// Restart A on the same UDP port. It reconnects by itself.
	a.stop()
	restart := time.Now()
	a.cfg.UDPPort = &portA
	a.start()
	pA2 := a.waitConnected(60*time.Second, restart)
	t.Logf("reconnected after restart in %v", time.Since(restart).Round(time.Millisecond))
	if pA2.ID != pA.ID || pA2.DisplayName != pA.DisplayName || pA2.VerificationPhrase != pA.VerificationPhrase {
		t.Fatalf("friend changed across the restart: %+v", pA2)
	}
	b.waitConnected(60*time.Second, restart)

	// State files: mode 0600, secrets stored as base64 (not placeholders),
	// and no invite string.
	var secrets []string
	for _, x := range []*box{a, b} {
		raw, mode, ds := x.readState()
		if mode != 0o600 {
			t.Errorf("%s: state.json mode %v", x.name, mode)
		}
		text := string(raw)
		if strings.Contains(text, inv.Invite) || strings.Contains(text, strings.TrimPrefix(strings.Split(inv.Invite, "@")[0], "bwf1:")) {
			t.Errorf("%s: state.json contains the invite string", x.name)
		}
		if strings.Contains(text, "(private key)") || strings.Contains(text, "(pair secret)") {
			t.Errorf("%s: state.json contains a redaction placeholder", x.name)
		}
		secrets = append(secrets, ds.PrivateKey)
		for _, p := range ds.Pairings {
			if p.Setup != nil {
				t.Errorf("%s: pairing still has setup", x.name)
			}
			if raw, err := base64.StdEncoding.DecodeString(p.PairSecret); err != nil || len(raw) != 32 {
				t.Errorf("%s: pair_secret is not base64 of 32 bytes", x.name)
			}
			secrets = append(secrets, p.PairSecret)
		}
	}
	secrets = append(secrets, pairID.Hex(), mailbox.Hex(), inv.Invite, shareA)
	secrets = append(secrets, derivedSecrets(a.pairSecret(), parsed.Secret, inv.Invite)...)
	checkLogs(t, w, secrets)
}

// derivedSecrets returns every secret derived from a pairing and its
// invite, in each encoding a careless log line might use: the WireGuard
// preshared key, both endpoint keys and the pairing key (base64 and hex),
// and the bare invite secret (base32, both cases).
func derivedSecrets(ps pairing.PairSecret, s pairing.InviteSecret, invite string) []string {
	k := pairing.DerivePairKeys(ps)
	_, pk := pairing.DeriveInviteKeys(s)
	var out []string
	for _, b := range [][]byte{k.WireGuardPSK[:], k.EndpointKeyAToB[:], k.EndpointKeyBToA[:], pk[:], ps[:]} {
		out = append(out, base64.StdEncoding.EncodeToString(b), hex.EncodeToString(b))
	}
	bare := strings.TrimPrefix(strings.SplitN(invite, "@", 2)[0], pairing.InvitePrefix)
	return append(out, bare, strings.ToUpper(bare))
}

// checkLogs asserts that no daemon log line contains a secret, a 64-hex
// run (mailbox or pair IDs, keys in hex) or an invite.
func checkLogs(t *testing.T, w *world, secrets []string) {
	t.Helper()
	logs := w.logs.String()
	if logs == "" {
		t.Fatal("no logs captured")
	}
	for _, s := range secrets {
		if s != "" && strings.Contains(logs, s) {
			t.Errorf("a secret appears in the logs")
		}
	}
	if m := regexp.MustCompile(`[0-9a-fA-F]{64}`).FindString(logs); m != "" {
		t.Errorf("a 64-hex-character run appears in the logs")
	}
	if strings.Contains(logs, "bwf1:") && regexp.MustCompile(`bwf1:[a-z2-7]{26}`).MatchString(logs) {
		t.Errorf("an invite string appears in the logs")
	}
}

// TestInviteExpired: an invite whose 24 hours have passed is removed, its
// mailbox is deleted, and accepting it fails (plan §15.7).
func TestInviteExpired(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clock := &fakeClock{}
	a := w.startBox("Alice's NAS", func(c *daemon.Config) { c.Now = clock.Now })
	b := w.startBox("Bob's Pi", nil)

	inv, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(pairing.InviteTTL + time.Minute)
	ii, err := a.api.Invite(ctx(t), inv.ID)
	if err != nil || ii.State != localapi.InviteExpired {
		t.Fatalf("invite after expiry = %+v, %v; want expired", ii, err)
	}
	if s := a.status(); len(s.PendingInvites) != 0 {
		t.Fatalf("pending invites after expiry: %+v", s.PendingInvites)
	}
	// The request that noticed the expiry deletes the mailbox in the
	// background: wait for it.
	parsed, err := pairing.ParseInvite(inv.Invite)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, _ := pairing.DeriveInviteKeys(parsed.Secret)
	waitFor(t, 30*time.Second, "the expired invite's mailbox is deleted", func() string {
		if _, err := w.rv.GetMailbox(ctx(t), mailbox, rendezvous.SlotA, 0); !errors.Is(err, rendezvous.ErrGone) {
			return fmt.Sprintf("GET mailbox/a: %v", err)
		}
		return ""
	})
	_, err = b.api.Accept(ctx(t), inv.Invite, quotaB)
	if ae := apiError(t, err); ae.Status != 422 || !strings.Contains(ae.Message, "expired") {
		t.Fatalf("accepting an expired invite: %+v", ae)
	}
	if len(b.status().Partners) != 0 || len(a.status().Partners) != 0 {
		t.Fatal("a pairing was stored from an expired invite")
	}
}

// TestVersionMismatch: two daemons with no common pair protocol version
// both fail with the message naming both lists, and store nothing (plan
// §13 versioning, §16).
func TestVersionMismatch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)
	b := w.startBox("Bob's Pi", func(c *daemon.Config) { c.ProtoVersions = []int{2} })

	inv, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.api.Accept(ctx(t), inv.Invite, quotaB)
	ae := apiError(t, err)
	wantB := "no common pair protocol version: this server supports [2], the friend's server supports [1]; update the older server"
	if ae.Status != 422 || ae.Message != wantB {
		t.Fatalf("B's error = %d %q\nwant 422 %q", ae.Status, ae.Message, wantB)
	}

	ii := a.waitInvite(inv.ID, 10*time.Second)
	wantA := "no common pair protocol version: this server supports [1], the friend's server supports [2]; update the older server"
	if ii.State != localapi.InviteFailed || ii.Error != wantA {
		t.Fatalf("A's invite = %+v\nwant failed with %q", ii, wantA)
	}
	if sa, sb := a.status(), b.status(); len(sa.Partners)+len(sb.Partners)+len(sa.PendingInvites) != 0 {
		t.Fatal("something was stored after a version mismatch")
	}
}

// TestCancelInvite: a cancelled invite cannot be accepted.
func TestCancelInvite(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)
	b := w.startBox("Bob's Pi", nil)
	inv, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.api.CancelInvite(ctx(t), inv.ID); err != nil {
		t.Fatal(err)
	}
	if ii, err := a.api.Invite(ctx(t), inv.ID); err != nil || ii.State != localapi.InviteCancelled {
		t.Fatalf("invite after cancel = %+v, %v", ii, err)
	}
	_, err = b.api.Accept(ctx(t), inv.Invite, quotaB)
	if ae := apiError(t, err); ae.Status != 422 || !strings.Contains(ae.Message, "already been used or cancelled") {
		t.Fatalf("accepting a cancelled invite: %+v", ae)
	}
	// Cancelling again: it has ended.
	if ae := apiError(t, a.api.CancelInvite(ctx(t), inv.ID)); ae.Status != 409 {
		t.Fatalf("second cancel: %+v", ae)
	}
}

// TestTamperedReply: junk in slot b fails the invite with a clear message.
func TestTamperedReply(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)
	inv, err := a.api.CreateInvite(ctx(t), quotaA)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := pairing.ParseInvite(inv.Invite)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, _ := pairing.DeriveInviteKeys(parsed.Secret)
	junk := append([]byte{1}, make([]byte, 100)...)
	if err := w.rv.PutMailbox(ctx(t), mailbox, rendezvous.SlotB, junk); err != nil {
		t.Fatal(err)
	}
	ii := a.waitInvite(inv.ID, 10*time.Second)
	if ii.State != localapi.InviteFailed || !strings.Contains(ii.Error, "could not be decrypted") {
		t.Fatalf("invite = %+v", ii)
	}
}

// TestBadInvites: errors for invites that are damaged, not invites, or
// from a newer format never echo the secret.
func TestBadInvites(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.startBox("Bob's Pi", nil)
	secret := "aaaqeayeaudaocajbifqydiob5" // non-canonical last character
	cases := []struct{ in, want string }{
		{"hello", "not a bwf invite"},
		{"bwf2:" + secret + "@example.org", "invite format 2"},
		{"bwf1:" + secret + "@example.org", "not valid"},
		{"bwf1:aaaqeayeaudaocajbifqydiob4@127.0.0.1:1", "meeting point"}, // nothing listens there
	}
	for _, tc := range cases {
		_, err := b.api.Accept(ctx(t), tc.in, quotaB)
		ae := apiError(t, err)
		if !strings.Contains(ae.Message, tc.want) || strings.Contains(ae.Message, secret) ||
			strings.Contains(ae.Message, "aaaqeayeaudaocajbifqydiob4") {
			t.Errorf("Accept(%q) = %d %q, want it to mention %q and no secret", tc.in, ae.Status, ae.Message, tc.want)
		}
	}
}

// TestSocket: the socket is mode 0600 and a second daemon on the same data
// directory refuses to start.
func TestSocket(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)
	if fi, err := os.Stat(a.socket); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v, %v", fi.Mode().Perm(), err)
	}
	cfg := a.cfg
	cfg.Logger = nil
	_, err := daemon.New(cfg)
	if err == nil || !strings.Contains(err.Error(), "another bwfd is already running") {
		t.Fatalf("second daemon: %v", err)
	}
	// Partner lookups and unimplemented actions.
	_, err = a.api.Partner(ctx(t), "nobody")
	if ae := apiError(t, err); ae.Status != 404 {
		t.Fatalf("unknown friend: %+v", ae)
	}
}

// TestOneSidedEndpoint: only one box has a public address, the usual M2
// setup (one port forward). Each box can connect: the one with the
// address learns the other's address from its handshake.
func TestOneSidedEndpoint(t *testing.T) {
	t.Parallel()
	for _, inviterHasAddress := range []bool{true, false} {
		name := "acceptor has the address"
		if inviterHasAddress {
			name = "inviter has the address"
		}
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			a := w.startBox("Alice's NAS", nil)
			b := w.startBox("Bob's Pi", nil)
			if inviterHasAddress {
				a.setManualEndpoint()
			} else {
				b.setManualEndpoint()
			}
			start := time.Now()
			inv, err := a.api.CreateInvite(ctx(t), quotaA)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := b.api.Accept(ctx(t), inv.Invite, quotaB); err != nil {
				t.Fatal(err)
			}
			a.waitConnected(60*time.Second, start)
			b.waitConnected(60*time.Second, start)
			t.Logf("connected after %v", time.Since(start).Round(10*time.Millisecond))
		})
	}
}
