package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/restic/restictest"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// lockFile is a restic lock file: random content named by its SHA-256.
func lockFile() ([]byte, string) {
	b := make([]byte, 64)
	rand.Read(b)
	h := sha256.Sum256(b)
	return b, hex.EncodeToString(h[:])
}

// apiMsg returns the local API status and message of err.
func apiMsg(err error) (int, string) {
	var ae *localapi.APIError
	if errors.As(err, &ae) {
		return ae.Status, ae.Message
	}
	return 0, ""
}

// callBody is call, returning the answer's body.
func callBody(t *testing.T, fwd, method, path string, body []byte) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+fwd+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s via %s: %v", method, path, fwd, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, string(b)
}

// tryCall is a GET that may fail (status 0).
func tryCall(fwd, method, path string) (int, error) {
	req, err := http.NewRequest(method, "http://"+fwd+path, nil)
	if err != nil {
		return 0, err
	}
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// TestUnpairFlow: Alice ends the pairing; Bob's box is told and makes
// Alice's data there read-only (only locks may be written); undo resumes
// both sides; then Bob ends it, "delete now" refuses a stale view and a
// freeze, deletes, and forget removes the record (contracts §22.3).
func TestUnpairFlow(t *testing.T) {
	t.Parallel()
	a, b, fwd := holdPair(t)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	data, name := blob("before", 3000)
	if code, st := call(t, fwd, "POST", "/data/"+name, data); code != 200 {
		t.Fatalf("save: %s", st)
	}

	// Alice ends it.
	p, err := a.api.Unpair(ctx, bob)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != localapi.StatusUnpaired || p.Unpair == nil || p.Unpair.By != state.UnpairByMe || !p.Unpair.CanUndo {
		t.Fatalf("Alice's view: %+v %+v", p.Status, p.Unpair)
	}
	if _, err := a.api.Unpair(ctx, bob); apiStatus(err) != 409 {
		t.Errorf("unpair twice: %v", err)
	}
	pollUntil(t, 30*time.Second, "Bob's server learns the unpair", func() bool {
		q, err := b.api.Partner(ctx, alice)
		return err == nil && q.Status == localapi.StatusUnpaired && q.Unpair != nil && q.Unpair.By == state.UnpairByPartner
	})
	pollUntil(t, 30*time.Second, "Alice's server sees the notification", func() bool {
		q, _ := a.api.Partner(ctx, bob)
		return q.Unpair != nil && q.Unpair.Notified == localapi.NotifiedYes
	})
	if !activeAlert(t, a, alert.Unpaired, "") || !activeAlert(t, b, alert.Unpaired, "") {
		t.Error("the unpaired alert is not on on both servers")
	}
	// Read-only on Bob's box: reads and locks work, nothing else.
	pollUntil(t, 10*time.Second, "Alice's area on Bob's server is read-only", func() bool {
		d2, n2 := blob("after", 2000)
		code, body := callBody(t, fwd, "POST", "/data/"+n2, d2)
		return code == 403 && strings.Contains(body, "read-only until")
	})
	if code, _ := call(t, fwd, "GET", "/data/"+name, nil); code != 200 {
		t.Errorf("read during the grace period: %d", code)
	}
	lockData, lock := lockFile()
	if code, body := callBody(t, fwd, "POST", "/locks/"+lock, lockData); code != 200 {
		t.Errorf("lock: %d %s", code, body)
	}
	if code, body := call(t, fwd, "DELETE", "/locks/"+lock, nil); code != 200 {
		t.Errorf("unlock: %d %s", code, body)
	}
	if code, _ := call(t, fwd, "DELETE", "/data/"+name, nil); code != 403 {
		t.Errorf("delete during the grace period: %d", code)
	}
	// Only Alice can undo; Bob cannot.
	if _, err := b.api.UndoUnpair(ctx, alice); apiStatus(err) != 409 {
		t.Errorf("undo by the friend: %v", err)
	}
	if _, err := a.api.UndoUnpair(ctx, bob); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "both sides active again", func() bool {
		x, _ := a.api.Partner(ctx, bob)
		y, _ := b.api.Partner(ctx, alice)
		return x.Status == localapi.StatusActive && y.Status == localapi.StatusActive
	})
	pollUntil(t, 10*time.Second, "writable again", func() bool {
		d2, n2 := blob("resumed", 2000)
		code, _ := call(t, fwd, "POST", "/data/"+n2, d2)
		return code == 200
	})

	// One file goes to the hold on Bob's box (held files count once in
	// the size the deletion reports).
	hd, hn := blob("held", 5000)
	if code, st := call(t, fwd, "POST", "/data/"+hn, hd); code != 200 {
		t.Fatalf("save: %s", st)
	}
	if code, st := call(t, fwd, "DELETE", "/data/"+hn, nil); code != 200 {
		t.Fatalf("delete into the hold: %s", st)
	}

	// Bob ends it; "delete now" on his box.
	ended, err := b.api.Unpair(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	at := ended.Unpair.At
	_, err = b.api.DeleteNow(ctx, alice, localapi.DeleteNowRequest{Through: ptr(at.Add(-time.Minute))})
	if code, msg := apiMsg(err); code != 409 || !strings.Contains(msg, "changed since you looked") {
		t.Errorf("stale view: %v", err)
	}
	if _, err := b.api.FreezeHold(ctx, alice, localapi.WhereHere); err != nil {
		t.Fatal(err)
	}
	_, err = b.api.DeleteNow(ctx, alice, localapi.DeleteNowRequest{Through: ptr(time.Now())})
	if code, msg := apiMsg(err); code != 409 || !strings.Contains(msg, "delete anyway with --override-freeze") {
		t.Errorf("frozen: %v", err)
	}
	if _, err := b.api.UnfreezeHold(ctx, alice, localapi.WhereHere); err != nil {
		t.Fatal(err)
	}
	if err := b.api.Forget(ctx, alice); apiStatus(err) != 409 {
		t.Errorf("forget before the deletion: %v", err)
	}
	as := b.d.storage.Repo(alice).Status()
	if as.HeldBytes == 0 {
		t.Fatalf("no held file on Bob's server: %+v", as)
	}
	res, err := b.api.DeleteNow(ctx, alice, localapi.DeleteNowRequest{Through: ptr(time.Now())})
	if err != nil {
		t.Fatal(err)
	}
	if res.DeletedBytes == 0 || res.Partner.Unpair == nil || !res.Partner.Unpair.TheirDataDeleted || !res.Partner.Unpair.CanForget {
		t.Errorf("delete now: %+v", res)
	}
	if code, _ := tryCall(fwd, "GET", "/data/"+name); code == 200 {
		t.Error("the data is still served after the deletion")
	}
	if r := b.d.storage.Repo(alice); r != nil {
		t.Error("the storage service still serves the deleted area")
	}
	if res.DeletedBytes != int64(as.UsedBytes) {
		// Held files count once (storage.AreaStatus.UsedBytes has them).
		t.Errorf("deleted_bytes %d, want the area's usage %d (held %d)", res.DeletedBytes, as.UsedBytes, as.HeldBytes)
	}
	pollUntil(t, 30*time.Second, "Alice's server learns her data there is gone", func() bool {
		q, _ := a.api.Partner(ctx, bob)
		return q.Unpair != nil && q.Unpair.MyDataDeleted
	})
	if err := b.api.Forget(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Partner(ctx, alice); apiStatus(err) != 404 {
		t.Errorf("after forget: %v", err)
	}
	// The retired blob tells Alice's box the record is gone.
	pollUntil(t, 30*time.Second, "Alice's server reads the retired blob", func() bool {
		st := a.d.store.Get()
		q, ok := st.Pairing(bob)
		return ok && q.Unpair != nil && !q.Unpair.PartnerDeletedAt.IsZero()
	})
}

// TestReplaceFlow: Alice's box registers her recovery identity with
// Bob's; a box without the sheet and a box with another household are
// refused; Alice's new box, with the sheet imported, proves it, Bob
// confirms, and the old box finds itself replaced (contracts §22.4,
// §22.5).
func TestReplaceFlow(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	cfg := func(c *Config) {
		fastConfig(c)
		c.Timing.StatusPoll = 2 * time.Second
	}
	ctx := context.Background()
	a := w.newBox("Alice", cfg)
	b := w.newBox("Bob", cfg)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID

	// Without a household key nothing is registered, and a replace
	// needs without_proof.
	if _, err := b.api.Replace(ctx, alice, localapi.ReplaceRequest{}); apiStatus(err) != 409 {
		t.Errorf("replace without an identity: %v", err)
	}
	if _, err := a.api.RecoveryInit(ctx); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Alice's identity registered on Bob's server", func() bool {
		x, _ := a.api.Partner(ctx, bob)
		y, _ := b.api.Partner(ctx, alice)
		return x.RecoveryIdentity.There == localapi.IdentityRegistered && y.RecoveryIdentity.Here
	})
	if _, err := b.api.Replace(ctx, alice, localapi.ReplaceRequest{WithoutProof: true}); apiStatus(err) != 400 {
		t.Errorf("without_proof with an identity: %v", err)
	}
	sheet, err := a.api.RecoverySheet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var words []string
	for _, r := range sheet.Rows {
		words = append(words, r...)
	}
	words = append(words, sheet.Final...)

	// A box without the sheet: refused before it writes anything.
	inv, err := b.api.Replace(ctx, alice, localapi.ReplaceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Replace(ctx, alice, localapi.ReplaceRequest{}); apiStatus(err) != 409 {
		t.Errorf("a second replace invite: %v", err)
	}
	mallory := w.newBox("Alice", cfg)
	_, err = mallory.api.Accept(ctx, inv.Invite, 0)
	if code, msg := apiMsg(err); code != 409 || !strings.Contains(msg, "recovery sheet") {
		t.Errorf("accept without the sheet: %v", err)
	}
	// A box of another household: its proof fails on Bob's box.
	eve := w.newBox("Alice", cfg)
	if _, err := eve.api.RecoveryInit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := eve.api.Accept(ctx, inv.Invite, 0); err != nil {
		t.Fatalf("Eve's accept (sent; Bob's server checks it): %v", err)
	}
	pollUntil(t, 30*time.Second, "Bob's server refuses Eve's proof", func() bool {
		i, err := b.api.Invite(ctx, inv.ID)
		return err == nil && i.State == localapi.InviteFailed && strings.Contains(i.Error, "could not prove")
	})
	if q, _ := b.api.Partner(ctx, alice); q.Replace != nil && q.Replace.Candidate != nil {
		t.Fatalf("a candidate from Eve: %+v", q.Replace.Candidate)
	}

	// Alice's new box, with the sheet.
	a2 := w.newBox("Alice's new server", cfg)
	if _, err := a2.api.RecoveryImport(ctx, words); err != nil {
		t.Fatal(err)
	}
	inv, err = b.api.Replace(ctx, alice, localapi.ReplaceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a2.api.Accept(ctx, inv.Invite, 0); err != nil {
		t.Fatal(err)
	}
	var cand *localapi.CandidateView
	pollUntil(t, 30*time.Second, "the candidate waits on Bob's server", func() bool {
		q, _ := b.api.Partner(ctx, alice)
		if q.Replace != nil && q.Replace.Candidate != nil {
			cand = q.Replace.Candidate
		}
		return cand != nil
	})
	if cand.Proof != state.ProofVerified || cand.DisplayName != "Alice's new server" || len(strings.Fields(cand.VerificationPhrase)) != 6 {
		t.Errorf("candidate: %+v", cand)
	}
	if !activeAlert(t, b, alert.ReplaceWaiting, "") {
		t.Error("replace_waiting is not on")
	}
	// The six words: the same on the new box (its pending pairing).
	a2p := a2.onlyPartner()
	if a2p.VerificationPhrase != cand.VerificationPhrase {
		t.Errorf("phrases differ: %q / %q", a2p.VerificationPhrase, cand.VerificationPhrase)
	}
	if _, err := b.api.ConfirmReplace(ctx, alice, localapi.ReplaceConfirmRequest{PublicKey: a.status().Box.PublicKey, WordsMatch: true}); apiStatus(err) != 409 {
		t.Errorf("confirm with another key: %v", err)
	}
	if _, err := b.api.ConfirmReplace(ctx, alice, localapi.ReplaceConfirmRequest{PublicKey: cand.PublicKey}); apiStatus(err) != 400 {
		t.Errorf("confirm without words_match: %v", err)
	}
	// What the old box said about removals goes with it (contracts
	// §22.5.5, §23.2.5): its last notice id, and the rate bound's
	// count of its notices.
	if err := b.d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(alice)
		p.PartnerRemoval = &state.PartnerRemoval{ID: 2, At: time.Now().UTC(), LearnedAt: time.Now().UTC(), Kind: state.RemovalHeld, Overrode: []string{}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for range MaxRemovalNoticesPerDay {
		b.d.takeRemovalSlot(alice, b.d.now())
	}
	q, err := b.api.ConfirmReplace(ctx, alice, localapi.ReplaceConfirmRequest{PublicKey: cand.PublicKey, WordsMatch: true})
	if err != nil {
		t.Fatal(err)
	}
	if q.PublicKey != cand.PublicKey || q.ID != alice || q.Replace == nil || q.Replace.ReplacedAt.IsZero() {
		t.Errorf("after the swap: %+v %+v", q, q.Replace)
	}
	if p, _ := b.d.store.Get().Pairing(alice); p.PartnerRemoval != nil {
		t.Errorf("the old server's partner_removal is kept: %+v", p.PartnerRemoval)
	}
	if !b.d.takeRemovalSlot(alice, b.d.now()) {
		t.Error("the old server's notices still count against the new server's rate bound")
	}
	// Plan §15.8: the old key can no longer complete a handshake: it is
	// no WireGuard peer of Bob's box, also after a restart.
	oldKey, err := tunnel.ParsePublicKey(a.status().Box.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.d.tun.PeerStats(oldKey); !errors.Is(err, tunnel.ErrUnknownPeer) {
		t.Errorf("Alice's old server is still a WireGuard peer of Bob's: %v", err)
	}
	b.stop()
	b.start()
	if _, err := b.d.tun.PeerStats(oldKey); !errors.Is(err, tunnel.ErrUnknownPeer) {
		t.Errorf("Alice's old server is a WireGuard peer of Bob's after a restart: %v", err)
	}
	a2.waitConnected(60 * time.Second)
	pollUntil(t, 30*time.Second, "the new server adopted the hold", func() bool {
		p, ok := a2.d.store.Get().Pairing(a2.onlyPartner().ID)
		return ok && !p.HoldAdoptedAt.IsZero()
	})
	pollUntil(t, 60*time.Second, "the old server finds itself replaced", func() bool {
		x, _ := a.api.Partner(ctx, bob)
		return x.Status == localapi.StatusUnpaired && x.Unpair != nil && x.Unpair.Reason == state.ReasonReplaced
	})
	x, _ := a.api.Partner(ctx, bob)
	if !hasPartnerWarning(x, localapi.WarnReplacedElsewhere) {
		t.Errorf("old server warnings: %+v", x.Warnings)
	}
	for _, bx := range []*testBox{mallory, eve} {
		bx.stop()
	}
}

// hasPartnerWarning reports whether a Partner view has the warning.
func hasPartnerWarning(p localapi.Partner, code string) bool {
	for _, w := range p.Warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}

// TestBlockAndLifecycleUnsupported: a blocked partner box is no peer; an
// older friend (no lifecycle API) is unpaired alone, and says so.
func TestBlockAndLifecycleUnsupported(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	ctx := context.Background()
	a := w.newBox("Alice", func(c *Config) {
		fastConfig(c)
		c.Timing.StatusPoll = 2 * time.Second
	})
	b := w.newBox("Bob", func(c *Config) {
		fastConfig(c)
		c.Timing.StatusPoll = 2 * time.Second
		c.LifecycleUnsupported = true
	})
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID

	// Alice blocks Bob's box: it is gone from WireGuard; her data on it
	// is kept; unblock brings it back.
	p, err := a.api.Block(ctx, bob)
	if err != nil {
		t.Fatal(err)
	}
	if p.BlockedAt.IsZero() || !hasPartnerWarning(p, localapi.WarnBlocked) {
		t.Errorf("blocked view: %+v", p)
	}
	if _, err := a.api.Block(ctx, bob); apiStatus(err) != 409 {
		t.Errorf("block twice: %v", err)
	}
	bobKey, _ := a.d.store.Get().Pairing(bob)
	if _, err := a.d.tun.PeerStats(bobKey.PartnerPublicKey); !errors.Is(err, tunnel.ErrUnknownPeer) {
		t.Errorf("Bob's server is still a WireGuard peer: %v", err)
	}
	if _, ok := a.d.store.Get().Pairing(bob); !ok {
		t.Fatal("the pairing went")
	}
	// A restart keeps it blocked (no peer is added at start).
	a.stop()
	a.start()
	if _, err := a.d.tun.PeerStats(bobKey.PartnerPublicKey); !errors.Is(err, tunnel.ErrUnknownPeer) {
		t.Errorf("Bob's server is a WireGuard peer after a restart: %v", err)
	}
	if _, err := a.api.Unblock(ctx, bob); err != nil {
		t.Fatal(err)
	}
	a.waitConnected(60 * time.Second)

	// Bob's bwf has no lifecycle: Alice's unpair is recorded here alone.
	if _, err := a.api.Unpair(ctx, bob); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Alice's server finds the friend unsupported", func() bool {
		q, _ := a.api.Partner(ctx, bob)
		return q.Unpair != nil && q.Unpair.Notified == localapi.NotifiedUnsupported && hasPartnerWarning(q, localapi.WarnUnpairUnsupported)
	})
	if q, _ := b.api.Partner(ctx, alice); q.Status != localapi.StatusActive {
		t.Errorf("the older server changed: %v", q.Status)
	}
	// Undo with an older partner resumes alone.
	if _, err := a.api.UndoUnpair(ctx, bob); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "resumed alone", func() bool {
		q, _ := a.api.Partner(ctx, bob)
		return q.Status == localapi.StatusActive
	})
}

// waitPartnersConnected waits until every one of n partners is connected.
func waitPartnersConnected(t *testing.T, b *testBox, n int, budget time.Duration) {
	t.Helper()
	pollUntil(t, budget, "every friend connected", func() bool {
		s := b.status()
		if len(s.Partners) != n {
			return false
		}
		for _, p := range s.Partners {
			if p.Connection != localapi.Connected {
				return false
			}
		}
		return true
	})
}

// TestAdoptFetchMerge: a set's copies on Bob (older) and Carol (newer);
// Alice's new box adopts the set, cannot resume it before the fetch,
// brings Bob's copy home, then merges Carol's newer snapshot (contracts
// §22.5.6, §22.8).
func TestAdoptFetchMerge(t *testing.T) {
	t.Parallel()
	bin := restictest.Find(t)
	// Each box's log, printed when the test fails.
	names := []string{"Alice", "Bob", "Carol", "Alice2"}
	logs := map[string]*syncBuffer{}
	for _, n := range names {
		logs[n] = &syncBuffer{}
	}
	t.Cleanup(func() {
		if t.Failed() {
			for _, n := range names {
				t.Logf("%s's log:\n%s", n, logs[n].String())
			}
		}
	})
	cfg := func(name string) func(*Config) {
		return func(c *Config) {
			m5Config(logs[name])(c)
			c.ResticPath = bin
			c.Timing.MirrorInterval = time.Second
			c.Timing.MirrorRetry = time.Second
			c.Timing.StatusPoll = 2 * time.Second
		}
	}
	ctx := context.Background()
	w := newEchoWorld(t)
	a := w.newBox("Alice", cfg("Alice"))
	b := w.newBox("Bob", cfg("Bob"))
	c := w.newBox("Carol", cfg("Carol"))
	a2 := w.newBox("Alice2", cfg("Alice2"))
	for _, f := range []*testBox{b, c} {
		inv, err := a.api.CreateInvite(ctx, 200_000_000)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.api.Accept(ctx, inv.Invite, 200_000_000); err != nil {
			t.Fatal(err)
		}
	}
	waitPartnersConnected(t, a, 2, 60*time.Second)
	src := t.TempDir()
	write := func(n string) {
		buf := make([]byte, 200_000)
		rand.Read(buf)
		os.WriteFile(filepath.Join(src, n), buf, 0o644)
	}
	write("a.bin")
	set, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Family"), Sources: &[]string{src}, Destinations: &[]string{"Bob", "Carol"}})
	if err != nil {
		t.Fatal(err)
	}
	// A friend's copy is up to date when its newest snapshot is the newest
	// local one. The round's own counters are not enough: just after a
	// backup, the last round (or one that listed the repository before
	// the snapshot was written) still shows idle, complete and nothing
	// behind until the next round starts.
	mirrored := func(friend string, snaps int) func() bool {
		return func() bool {
			l, err := a.api.Snapshots(ctx, set.ID, "local")
			if err != nil || len(l.Snapshots) != snaps {
				return false
			}
			newest := slices.MaxFunc(l.Snapshots, func(x, y localapi.SnapshotInfo) int { return x.Time.Compare(y.Time) })
			s, _ := a.api.Set(ctx, set.ID)
			for _, d := range s.Destinations {
				if d.Partner == friend && d.Mirror.State == localapi.MirrorIdle && d.Mirror.FilesBehind == 0 &&
					d.Mirror.NewestSnapshotMirrored == newest.ID {
					return true
				}
			}
			return false
		}
	}
	if _, err := a.api.RunSet(ctx, set.ID); err != nil {
		t.Fatal(err)
	}
	s := waitRun(t, a, set.ID, time.Time{})
	pollUntil(t, 60*time.Second, "copies on Bob and Carol", func() bool { return mirrored("Bob", 1)() && mirrored("Carol", 1)() })
	// Bob is away for the second backup: his copy stays older.
	b.stop()
	write("b.bin")
	if _, err := a.api.RunSet(ctx, set.ID); err != nil {
		t.Fatal(err)
	}
	waitRun(t, a, set.ID, s.Run.LastRunAt)
	pollUntil(t, 60*time.Second, "the newer copy on Carol", mirrored("Carol", 2))
	b.start()

	// Alice's new box: the sheet, then pairings with Bob and Carol.
	sheet, err := a.api.RecoverySheet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var words []string
	for _, r := range sheet.Rows {
		words = append(words, r...)
	}
	if _, err := a2.api.RecoveryImport(ctx, append(words, sheet.Final...)); err != nil {
		t.Fatal(err)
	}
	for _, f := range []*testBox{b, c} {
		pollUntil(t, 30*time.Second, "Alice's identity registered", func() bool {
			p, _ := f.api.Partner(ctx, "Alice")
			return p.RecoveryIdentity.Here
		})
	}
	a.stop() // lost
	// Bob and Carol replace Alice's box by the new one.
	for _, f := range []*testBox{b, c} {
		inv, err := f.api.Replace(ctx, "Alice", localapi.ReplaceRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a2.api.Accept(ctx, inv.Invite, 0); err != nil {
			t.Fatal(err)
		}
		var key string
		pollUntil(t, 30*time.Second, "the candidate", func() bool {
			p, _ := f.api.Partner(ctx, "Alice")
			if p.Replace != nil && p.Replace.Candidate != nil {
				key = p.Replace.Candidate.PublicKey
			}
			return key != ""
		})
		if _, err := f.api.ConfirmReplace(ctx, "Alice", localapi.ReplaceConfirmRequest{PublicKey: key, WordsMatch: true}); err != nil {
			t.Fatal(err)
		}
	}
	waitPartnersConnected(t, a2, 2, 60*time.Second)
	pollUntil(t, 30*time.Second, "both friends report the set", func() bool {
		rs, err := a2.api.RecoveryRemoteSets(ctx)
		if err != nil {
			return false
		}
		n := 0
		for _, p := range rs.Partners {
			for _, x := range p.Sets {
				if x.ID == set.ID {
					n++
				}
			}
		}
		return n == 2
	})
	ad, err := a2.api.RecoveryAdopt(ctx, "Bob", set.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ad.FetchNeeded || ad.AdoptedAt.IsZero() || !ad.Paused || len(ad.Destinations) != 2 || !hasWarning(ad, localapi.WarnFetchNeeded) {
		t.Fatalf("adopted: fetch_needed %v adopted %v paused %v dests %d warnings %+v", ad.FetchNeeded, ad.AdoptedAt, ad.Paused, len(ad.Destinations), ad.Warnings)
	}
	if _, err := a2.api.UpdateSet(ctx, set.ID, localapi.SetRequest{Paused: ptr(false)}); apiStatus(err) != 409 {
		t.Errorf("resume before the fetch: %v", err)
	}
	if _, err := a2.api.RunSet(ctx, set.ID); apiStatus(err) != 409 {
		t.Errorf("run before the fetch: %v", err)
	}
	fetch := func() localapi.FetchJob {
		t.Helper()
		job, err := a2.api.FetchSet(ctx, set.ID, "Bob")
		if err != nil {
			t.Fatal(err)
		}
		pollUntil(t, 2*time.Minute, "the fetch", func() bool {
			job, _ = a2.api.FetchJob(ctx, job.ID)
			return job.State != localapi.FetchRunning
		})
		return job
	}
	// Work directories are per friend (contracts §22.8.1). A hash-named
	// junk snapshot in Bob's (as a malicious or broken copy would leave
	// it) fails the check, and the directory is removed so that the next
	// fetch starts over; one in Carol's is never looked at by a fetch
	// from Bob, and goes when the fetch is done.
	setDir := filepath.Dir(a2.d.setLocalRepo(set.ID))
	bobID, carolID := partnerID(t, a2, "Bob"), partnerID(t, a2, "Carol")
	junk := []byte("not a restic snapshot")
	sum := sha256.Sum256(junk)
	for _, pid := range []string{bobID, carolID} {
		dir := filepath.Join(setDir, fetchWorkPrefix+pid, "snapshots")
		os.MkdirAll(dir, 0o700)
		if err := os.WriteFile(filepath.Join(dir, hex.EncodeToString(sum[:])), junk, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	job := fetch()
	if job.State != localapi.FetchFailed || !strings.Contains(job.Error, "restic check") {
		t.Fatalf("a fetch into a work directory with junk: %+v", job)
	}
	if _, err := os.Stat(filepath.Join(setDir, fetchWorkPrefix+bobID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the work directory that failed its check is kept: %v", err)
	}
	job = fetch()
	if job.State != localapi.FetchDone || job.Files == 0 || job.Kind != localapi.FetchKindFetch {
		t.Fatalf("fetch job: %+v", job)
	}
	if ms, _ := filepath.Glob(filepath.Join(setDir, fetchWorkPrefix+"*")); len(ms) != 0 {
		t.Errorf("work directories left after the fetch: %v", ms)
	}
	if _, err := a2.api.FetchSet(ctx, set.ID, "Bob"); apiStatus(err) != 409 {
		t.Errorf("a second fetch: %v", err)
	}
	// The merge from Carol runs by itself.
	pollUntil(t, 2*time.Minute, "the merge from Carol", func() bool {
		s, _ := a2.api.Set(ctx, set.ID)
		return !s.FetchNeeded && len(s.MergePending) == 0 && s.FetchJob == ""
	})
	l, err := a2.api.Snapshots(ctx, set.ID, "local")
	if err != nil || len(l.Snapshots) != 2 {
		t.Fatalf("local snapshots after the merge: %+v %v", l, err)
	}
	// A crash after the work directory became the repository and before
	// the state said so: a new fetch checks the repository and finishes.
	if err := a2.d.store.Update(func(s *state.State) error {
		b, _ := s.BackupSet(set.ID)
		b.FetchNeeded = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if job := fetch(); job.State != localapi.FetchDone {
		t.Fatalf("a fetch over a repository that a crashed fetch left: %+v", job)
	}
	if s, _ := a2.api.Set(ctx, set.ID); s.FetchNeeded {
		t.Error("fetch_needed is still set")
	}
	pollUntil(t, 2*time.Minute, "the merge from Carol again", func() bool {
		s, _ := a2.api.Set(ctx, set.ID)
		return len(s.MergePending) == 0 && s.FetchJob == ""
	})
	if _, err := a2.api.UpdateSet(ctx, set.ID, localapi.SetRequest{Paused: ptr(false)}); err != nil {
		t.Errorf("resume after the fetch: %v", err)
	}
	ev := eventsText(t, a2)
	if !strings.Contains(ev, "was brought home from Bob ") || !strings.Contains(ev, "Merged 1 newer snapshots from Carol's copy") {
		t.Errorf("events: %s", ev)
	}
}

// partnerID returns the pairing id of box b's partner ref.
func partnerID(t *testing.T, b *testBox, ref string) string {
	t.Helper()
	p, err := b.api.Partner(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

// TestDeleteNowEndsReplaceAndUndo: "delete now" drops a waiting
// replacement and its pending replace invite (it used to answer 500 on
// the state's rules), and a pending undo; the area goes, the storage
// service no longer serves it.
func TestDeleteNowEndsReplaceAndUndo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("replacement", func(t *testing.T) {
		a, b, _ := holdPair(t)
		bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
		if _, err := a.api.Unpair(ctx, bob); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, 30*time.Second, "Bob's server learns the unpair", func() bool {
			q, _ := b.api.Partner(ctx, alice)
			return q.Status == localapi.StatusUnpaired
		})
		k, _ := tunnel.GeneratePrivateKey()
		var secret state.PairSecret
		rand.Read(secret[:])
		now := time.Now()
		if err := b.d.store.Update(func(s *state.State) error {
			p, _ := s.Pairing(alice)
			p.ReplaceCandidate = &state.ReplaceCandidate{PublicKey: k.PublicKey(), DisplayName: "new", PairSecret: secret, ProtoVersion: 1,
				Rendezvous: "https://127.0.0.1:1", ReceivedAt: now, Proof: state.ProofNone}
			id, _ := state.NewID()
			s.PendingInvites = append(s.PendingInvites, state.PendingInvite{ID: id, Kind: state.KindReplace, ReplacesPairingID: alice,
				InviteSecret: state.InviteSecret{1}, SecretShare: state.SecretShare{1}, Rendezvous: "https://127.0.0.1:1",
				CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.api.DeleteNow(ctx, alice, localapi.DeleteNowRequest{Through: ptr(time.Now()), ConfirmBurst: true}); err != nil {
			t.Fatalf("delete now with a waiting replacement: %v", err)
		}
		st := b.d.store.Get()
		p, _ := st.Pairing(alice)
		if p.Unpair.DeletedAt.IsZero() || p.ReplaceCandidate != nil || len(st.PendingInvites) != 0 || b.d.storage.Repo(alice) != nil {
			t.Errorf("after delete now: deleted_at %v, candidate %v, invites %d", p.Unpair.DeletedAt, p.ReplaceCandidate != nil, len(st.PendingInvites))
		}
	})
	t.Run("undo", func(t *testing.T) {
		a, b, _ := holdPair(t)
		alice := b.onlyPartner().ID
		a.stop() // the undo cannot reach Alice's box
		if _, err := b.api.Unpair(ctx, alice); err != nil {
			t.Fatal(err)
		}
		if _, err := b.api.UndoUnpair(ctx, alice); err != nil {
			t.Fatal(err)
		}
		if _, err := b.api.DeleteNow(ctx, alice, localapi.DeleteNowRequest{Through: ptr(time.Now()), ConfirmBurst: true}); err != nil {
			t.Fatalf("delete now with an undo pending: %v", err)
		}
		p, _ := b.d.store.Get().Pairing(alice)
		if !p.Unpair.CancelRequestedAt.IsZero() || p.Unpair.CancelError == "" || p.Unpair.DeletedAt.IsZero() {
			t.Errorf("after delete now: %+v", p.Unpair)
		}
	})
}

// TestResyncAfterStaleUnpair: when the partner's box records that this
// box ended the pairing while it is active here (a report from before an
// undo, a restored state), this box asks it to resume, and both are
// active again.
func TestResyncAfterStaleUnpair(t *testing.T) {
	t.Parallel()
	a, b, _ := holdPair(t)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	var ch unpairChange
	if err := b.d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(alice)
		var err error
		ch, err = b.d.markUnpaired(s, p, state.UnpairByPartner, state.ReasonUnpaired, time.Now(), false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = ch
	pollUntil(t, 30*time.Second, "both sides active again", func() bool {
		x, _ := a.api.Partner(ctx, bob)
		y, _ := b.api.Partner(ctx, alice)
		return x.Status == localapi.StatusActive && y.Status == localapi.StatusActive
	})
	// Bob's box is active again as soon as it answers the resume call;
	// Alice's box records the event once it has that answer, so wait for it.
	pollUntil(t, 30*time.Second, "an event about the resync", func() bool {
		return strings.Contains(eventsText(t, a), "resumed it")
	})
}

// TestResyncRefused: the partner records that this box ended the
// pairing and its owner already chose "delete now", so it cannot
// resume: this box stays active and says so once (contracts §22.3.3).
func TestResyncRefused(t *testing.T) {
	t.Parallel()
	a, b, _ := holdPair(t)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	if err := b.d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(alice)
		if _, err := b.d.markUnpaired(s, p, state.UnpairByPartner, state.ReasonUnpaired, time.Now(), false); err != nil {
			return err
		}
		p.Unpair.ApprovedAt = time.Now()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "the refusal reported", func() bool {
		return strings.Contains(eventsText(t, a), "cannot resume it")
	})
	if x, _ := a.api.Partner(ctx, bob); x.Status != localapi.StatusActive {
		t.Errorf("Alice's pairing is %s, want active (only the friend ended it)", x.Status)
	}
	a.manager(t, bob).kickLifecycle()
	time.Sleep(time.Second)
	if n := strings.Count(eventsText(t, a), "cannot resume it"); n != 1 {
		t.Errorf("the refusal was reported %d times, want once", n)
	}
}
