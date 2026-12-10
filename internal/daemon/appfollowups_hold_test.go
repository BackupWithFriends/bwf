package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// The first-data window of the delete hold (contracts §25.6).

// holdIs reports whether a hold setting is v days with nothing pending.
func holdIs(s localapi.HoldSetting, days int) bool {
	return s.Value.Days == days && !s.Value.UntilApproved && s.Pending == nil
}

// TestHoldFirstDataWindow: two new boxes both choose 7 days before any
// upload and get 7 at once, on both settings and both areas; each box
// reports that changes apply at once. Alice's first upload to Bob's box
// records first_data_at there before the upload's answer; from then on a
// shortening of either setting for her data on Bob's box waits for the
// old period, while Bob's data on her box (none yet) still changes at
// once.
func TestHoldFirstDataWindow(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, nil, nil)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	// Each box's default reaches the other first (§21.3.2).
	pollUntil(t, 30*time.Second, "both servers know the other's setting", func() bool {
		pa, _ := a.d.store.Get().Pairing(bob)
		pb, _ := b.d.store.Get().Pairing(alice)
		return pa.Hold.Theirs.Known && pb.Hold.Theirs.Known
	})
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 7}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.SetHold(ctx, alice, localapi.HoldValue{Days: 7}); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		bx   *testBox
		peer string
	}{{a, bob}, {b, alice}} {
		pollUntil(t, 30*time.Second, "each server applies 7 days on both settings at once", func() bool {
			p, err := x.bx.api.Partner(ctx, x.peer)
			if err != nil {
				return false
			}
			h := p.Hold
			return holdIs(h.Mine, 7) && holdIs(h.Theirs, 7) && h.Here.Effective.Days == 7 &&
				h.Here.ChangesAtOnce && h.Here.FirstDataAt.IsZero() &&
				h.There.Supported && h.There.ChangesAtOnce && h.There.Effective.Days == 7
		})
	}

	// Alice's first data on Bob's box: recorded before the answer.
	data, name := blob("first", 3000)
	if code, st := call(t, fwd, "POST", "/data/"+name, data); code != 200 {
		t.Fatalf("save: %s", st)
	}
	q, _ := b.d.store.Get().Pairing(alice)
	first := q.Hold.FirstDataAt
	if first.IsZero() {
		t.Fatal("Bob's server did not record Alice's first data before answering the upload")
	}
	if !strings.Contains(eventsText(t, b), "first data arrived") {
		t.Errorf("no first-data event on Bob's server: %s", eventsText(t, b))
	}
	pollUntil(t, 30*time.Second, "Alice sees her first data there", func() bool {
		p, _ := a.api.Partner(ctx, bob)
		return !p.Hold.There.ChangesAtOnce && p.Hold.There.FirstDataAt.Equal(first)
	})

	// Alice lengthens (at once, C2), then shortens: pending on Bob's box.
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 30}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob's server applies Alice's 30 days", func() bool {
		q, _ := b.d.store.Get().Pairing(alice)
		return q.Hold.Theirs.Value.Days == 30 && q.Hold.Theirs.Pending == nil
	})
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 7}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Alice's shortening waits on Bob's server", func() bool {
		q, _ := b.d.store.Get().Pairing(alice)
		r := q.Hold.Theirs
		return r.Value.Days == 30 && r.Pending != nil && r.Pending.Value.Days == 7
	})
	// Bob's own setting for her data waits as well.
	if _, err := b.api.SetHold(ctx, alice, localapi.HoldValue{Days: 30}); err != nil {
		t.Fatal(err)
	}
	h, err := b.api.SetHold(ctx, alice, localapi.HoldValue{Days: 7})
	if err != nil {
		t.Fatal(err)
	}
	if h.Mine.Value.Days != 30 || h.Mine.Pending == nil {
		t.Fatalf("Bob's shortening after Alice's first data: %+v", h.Mine)
	}
	// Bob has stored nothing on Alice's box: her changes there apply at
	// once.
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 60}); err != nil {
		t.Fatal(err)
	}
	ha, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 7})
	if err != nil {
		t.Fatal(err)
	}
	if !holdIs(ha.Mine, 7) || !ha.Here.ChangesAtOnce {
		t.Fatalf("Alice's setting for Bob's (absent) data: %+v, here %+v", ha.Mine, ha.Here)
	}

	// The flag is never cleared: the data deleted, the area emptied on
	// disk and the box restarted, it stays.
	if code, st := call(t, fwd, "DELETE", "/data/"+name, nil); code != 200 {
		t.Fatalf("delete: %s", st)
	}
	b.stop()
	area := filepath.Join(b.cfg.DataDir, ReposDir, alice)
	if err := os.RemoveAll(area); err != nil {
		t.Fatal(err)
	}
	b.start()
	q, _ = b.d.store.Get().Pairing(alice)
	if !q.Hold.FirstDataAt.Equal(first) {
		t.Fatalf("first_data_at after the area was emptied: %v, want %v", q.Hold.FirstDataAt, first)
	}
	if rep := b.d.holdReport(*q); rep.ChangesAtOnce || rep.FirstDataAt == nil {
		t.Fatalf("report after the area was emptied: %+v", rep)
	}
}

// TestHoldChangeRacesFirstUpload: a shortening that arrives while the
// partner's first upload is being stored does not apply at once once the
// upload has stored its data (contracts §25.6.1 rule 3). The test holds
// Bob's store lock, starts both of Bob's hold changes for Alice's data
// (his own setting through the local API, Alice's value through the
// control handler), lets the first upload store its data, then lets
// everything go: whichever takes the lock first, both changes must wait
// for the old period. A change that read the area before taking the lock
// would apply at once when it wins the lock. Only the control handler's
// order is exercised: the local API handler's first Store.Get already
// waits for the lock, so its later read sees the data either way; its
// outcome is checked all the same.
func TestHoldChangeRacesFirstUpload(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, nil, nil)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	pollUntil(t, 30*time.Second, "Bob's server knows Alice's setting", func() bool {
		pb, _ := b.d.store.Get().Pairing(alice)
		return pb.Hold.Theirs.Known
	})
	// 30 days on both settings for Alice's data on Bob's box, at once
	// (nothing stored yet).
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 30}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.SetHold(ctx, alice, localapi.HoldValue{Days: 30}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob's server holds Alice's data for 30 days", func() bool {
		q, _ := b.d.store.Get().Pairing(alice)
		h := q.Hold
		return h.Theirs.Value.Days == 30 && h.Theirs.Pending == nil && h.Mine.Value.Days == 30 && h.Mine.Pending == nil
	})

	locked, release, unlocked := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(unlocked)
		b.d.store.Update(func(*state.State) error {
			close(locked)
			<-release
			return errNoChange
		})
	}()
	<-locked
	type mineRes struct {
		h   localapi.HoldView
		err error
	}
	type theirsRes struct {
		rep control.HoldReport
		err error
	}
	mine, theirs, uploaded := make(chan mineRes, 1), make(chan theirsRes, 1), make(chan error, 1)
	go func() {
		h, err := b.api.SetHold(ctx, alice, localapi.HoldValue{Days: 7})
		mine <- mineRes{h, err}
	}()
	go func() {
		no := false
		rep, err := b.d.controlHold(alice, control.HoldRequest{Setting: &control.HoldValue{Days: 7}, Freeze: &no})
		theirs <- theirsRes{rep, err}
	}()
	// Let both changes reach the store lock before the upload.
	time.Sleep(300 * time.Millisecond)
	data, name := blob("raced", 3000)
	go func() {
		resp, err := http.Post("http://"+fwd+"/data/"+name, "application/octet-stream", bytes.NewReader(data))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != 200 {
				err = fmt.Errorf("upload: %s", resp.Status)
			}
		}
		uploaded <- err
	}()
	// The upload's data is stored (HasData is set) and its answer waits
	// for the flag to be persisted, behind the lock.
	pollUntil(t, 30*time.Second, "the first upload's data is stored", func() bool {
		r := b.d.storage.Repo(alice)
		return r != nil && r.HasData()
	})
	close(release)
	<-unlocked
	if err := <-uploaded; err != nil {
		t.Fatal(err)
	}
	m := <-mine
	if m.err != nil {
		t.Fatal(m.err)
	}
	if m.h.Mine.Value.Days != 30 || m.h.Mine.Pending == nil || m.h.Mine.Pending.Value.Days != 7 {
		t.Errorf("Bob's own shortening raced with the first upload and applied at once: %+v", m.h.Mine)
	}
	th := <-theirs
	if th.err != nil {
		t.Fatal(th.err)
	}
	if th.rep.Owner.Value.Days != 30 || th.rep.Owner.Pending == nil || th.rep.Owner.Pending.Value.Days != 7 {
		t.Errorf("Alice's shortening raced with the first upload and applied at once: %+v", th.rep.Owner)
	}
	if q, _ := b.d.store.Get().Pairing(alice); !q.Hold.HoldsData() {
		t.Errorf("first_data_at not recorded: %+v", q.Hold)
	}
}

// TestHoldFirstDataFromDisk: data stored before the update (first_data_at
// unset, as after the v8 to v9 migration) is found by the start scan
// (contracts §25.6.4).
func TestHoldFirstDataFromDisk(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, nil, nil)
	alice := b.onlyPartner().ID
	data, name := blob("before", 3000)
	if code, st := call(t, fwd, "POST", "/data/"+name, data); code != 200 {
		t.Fatalf("save: %s", st)
	}
	q0, _ := b.d.store.Get().Pairing(alice)
	first := q0.Hold.FirstDataAt
	a.stop()
	b.stop()
	// A restart over the same data keeps the recorded time (set once).
	time.Sleep(10 * time.Millisecond)
	b.start()
	pollUntil(t, 30*time.Second, "Bob's server serves Alice's area", func() bool { return b.d.storage.Repo(alice) != nil })
	if q, _ := b.d.store.Get().Pairing(alice); first.IsZero() || !q.Hold.FirstDataAt.Equal(first) {
		t.Fatalf("first_data_at after a restart: %v, want %v", q.Hold.FirstDataAt, first)
	}
	b.stop()
	// Play a box from before the update: no first_data_at.
	st, err := state.Open(b.cfg.DataDir, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(s *state.State) error {
		q, _ := s.Pairing(alice)
		q.Hold.FirstDataAt = time.Time{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b.start()
	// The scan runs when the pairing's storage loop adds the area, after
	// start returns.
	pollUntil(t, 30*time.Second, "the start scan finds the data on disk", func() bool {
		q, _ := b.d.store.Get().Pairing(alice)
		return !q.Hold.FirstDataAt.IsZero()
	})
}

// TestReplaceKeepsFirstData: a replace (the partner's new box) keeps the
// area and the flag (contracts §25.6.1).
func TestReplaceKeepsFirstData(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	d := bareFriend(t, func(_ *state.State, p *state.Pairing) { p.Hold.FirstDataAt = first })
	if err := d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(aliceID)
		_, err := swapPairing(s, p, d.now(), "replaced")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if q, _ := d.store.Get().Pairing(aliceID); !q.Hold.FirstDataAt.Equal(first) {
		t.Fatalf("first_data_at after a replace: %v, want %v", q.Hold.FirstDataAt, first)
	}
}

// TestHoldUnknownAreaFailsClosed: with first_data_at unset (a box updated
// from v8 before its scan) and its area not served yet, the owner's own
// change follows C1..C3: a pending shortening stays pending and a new one
// waits (contracts §25.6.2); the report does not say "at once". (The
// partner's push is refused until the area is served, and a served area
// has been scanned.)
func TestHoldUnknownAreaFailsClosed(t *testing.T) {
	t.Parallel()
	d := bareFriend(t, func(_ *state.State, p *state.Pairing) {
		now := time.Now().UTC()
		p.Hold.FirstDataAt = time.Time{}
		p.Hold.Mine = state.HoldRecord{Value: state.HoldValue{Days: 30}, Since: now.Add(-time.Hour),
			Pending: &state.HoldPending{Value: state.HoldValue{Days: 14}, RecordedAt: now, EffectiveAt: now.Add(30 * 24 * time.Hour)}}
	})
	if d.storage != nil && d.storage.Repo(aliceID) != nil {
		t.Fatal("setup: the area is served")
	}
	put := func(days int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPut, "/v1/partners/"+aliceID+"/hold", strings.NewReader(fmt.Sprintf(`{"days":%d}`, days)))
		r.SetPathValue("ref", aliceID)
		if _, err := d.handleSetHold(httptest.NewRecorder(), r); err != nil {
			t.Fatal(err)
		}
	}
	put(14) // the target again
	q, _ := d.store.Get().Pairing(aliceID)
	if r := q.Hold.Mine; r.Value.Days != 30 || r.Pending == nil || r.Pending.Value.Days != 14 {
		t.Fatalf("the re-sent target applied early: %+v", r)
	}
	put(7)
	q, _ = d.store.Get().Pairing(aliceID)
	if r := q.Hold.Mine; r.Value.Days != 30 || r.Pending == nil || r.Pending.Value.Days != 7 {
		t.Fatalf("a shortening with the area unknown: %+v", r)
	}
	if rep := d.holdReport(*q); rep.ChangesAtOnce {
		t.Fatal("the report says changes apply at once while the area is unknown")
	}
	// The partner's push is refused until the area is served.
	seven := control.HoldValue{Days: 7}
	if _, err := d.controlHold(aliceID, control.HoldRequest{Setting: &seven, Freeze: new(bool)}); err == nil {
		t.Fatal("a push to an area that is not served was taken")
	}
}

// TestV8FriendFirstDataFromScan: box B's state from slice 1 (the v8
// fixture, contracts §25.8) migrates without first_data_at; a daemon
// started on it, whose area for A holds data on disk, records it from
// the start scan, and the report then no longer says "at once".
func TestV8FriendFirstDataFromScan(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile(filepath.Join("..", "state", "testdata", "state-v8-laptop-friend.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := newEchoWorld(t)
	b := w.newBox("Bob", fastConfig)
	b.stop()
	dir := b.cfg.DataDir
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), state.FileName) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	if err := os.WriteFile(filepath.Join(dir, state.FileName), fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	const aID = "4d9917c755894c47d01ff922b9b6eb1e" // A's pairing in the fixture
	set := strings.Repeat("5e", 16)
	data, name := blob("from v8", 3000)
	obj := filepath.Join(dir, ReposDir, aID, "sets", set, "data", name[:2], name)
	if err := os.MkdirAll(filepath.Dir(obj), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(obj, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ReposDir, aID, "sets", set, "config"), []byte("cfg"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.start()
	pollUntil(t, 30*time.Second, "the start scan records A's first data", func() bool {
		q, ok := b.d.store.Get().Pairing(aID)
		return ok && !q.Hold.FirstDataAt.IsZero()
	})
	q, _ := b.d.store.Get().Pairing(aID)
	if rep := b.d.holdReport(*q); rep.ChangesAtOnce || rep.FirstDataAt == nil {
		t.Fatalf("report after the scan: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, state.FileName+".v8.bak")); err != nil {
		t.Fatalf("no v8 backup: %v", err)
	}
}

// TestHoldM7WireKeepsDelay: a box run with M7Wire keeps M7's rule (every
// change through C1..C3), also before any data (contracts §25.6.2).
func TestHoldM7WireKeepsDelay(t *testing.T) {
	t.Parallel()
	_, b, _ := followPair(t, nil, func(c *Config) { c.M7Wire = true })
	ctx := context.Background()
	alice := b.onlyPartner().ID
	h, err := b.api.SetHold(ctx, alice, localapi.HoldValue{Days: 7})
	if err != nil {
		t.Fatal(err)
	}
	if h.Mine.Value.Days != 30 || h.Mine.Pending == nil || h.Mine.Pending.Value.Days != 7 {
		t.Fatalf("an M7 server's shortening before any data: %+v", h.Mine)
	}
}
