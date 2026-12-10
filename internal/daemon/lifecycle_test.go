package daemon

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/household"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// lcDaemon is a Daemon with only what the lifecycle's pure functions use.
func lcDaemon() *Daemon {
	return &Daemon{timing: Timing{HoldDay: 24 * time.Hour, ReplaceConfirm: 24 * time.Hour}, managers: map[string]*manager{}}
}

// unpairedPairing is an unpaired pairing recorded at a, grace G days.
func unpairedPairing(a time.Time, grace int) state.Pairing {
	return state.Pairing{
		ID: strings.Repeat("b", 32), PartnerDisplayName: "Bob", Status: state.StatusUnpaired,
		Hold:   state.NewHold(a.Add(-100 * 24 * time.Hour)),
		Unpair: &state.Unpair{At: a, By: state.UnpairByMe, Reason: state.ReasonUnpaired, GraceDays: grace},
	}
}

// TestGraceRule: contracts §22.3.5: delete_at = a + max(G, E) days; never
// while frozen; until_approved only by "delete now".
func TestGraceRule(t *testing.T) {
	t.Parallel()
	d := lcDaemon()
	a := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	type want struct {
		due      bool
		deleteAt time.Time
		frozen   bool
		waiting  bool
		deferred string
	}
	cases := []struct {
		name string
		mod  func(p *state.Pairing)
		at   time.Time
		want want
	}{
		{"grace longer than the hold", nil, a.Add(29 * day), want{deleteAt: a.Add(30 * day)}},
		{"due at delete_at", nil, a.Add(30 * day), want{due: true, deleteAt: a.Add(30 * day)}},
		{"hold longer than the grace", func(p *state.Pairing) {
			p.Hold.Theirs.Value = state.HoldValue{Days: 90}
		}, a.Add(31 * day), want{deleteAt: a.Add(90 * day)}},
		{"my own longer hold counts too", func(p *state.Pairing) {
			p.Hold.Mine.Value = state.HoldValue{Days: 60}
		}, a.Add(60 * day), want{due: true, deleteAt: a.Add(60 * day)}},
		{"frozen here: never", func(p *state.Pairing) { p.Hold.FrozenHereAt = a }, a.Add(400 * day), want{frozen: true}},
		{"frozen by the friend: never", func(p *state.Pairing) { p.Hold.FrozenByPartnerAt = a }, a.Add(400 * day), want{frozen: true}},
		{"until approved: waits", func(p *state.Pairing) {
			p.Hold.Theirs.Value = state.HoldValue{UntilApproved: true}
		}, a.Add(400 * day), want{waiting: true}},
		{"until approved, then delete now", func(p *state.Pairing) {
			p.Hold.Theirs.Value = state.HoldValue{UntilApproved: true}
			p.Unpair.ApprovedAt = a.Add(day)
		}, a.Add(2 * day), want{due: true}},
		{"delete now is not due while frozen", func(p *state.Pairing) {
			p.Unpair.ApprovedAt = a.Add(day)
			p.Hold.FrozenHereAt = a.Add(2 * day)
		}, a.Add(3 * day), want{frozen: true}},
		{"a shortening pending at the unpair does not shorten the grace", func(p *state.Pairing) {
			p.Hold.Theirs.Value = state.HoldValue{Days: 90}
			p.Hold.Theirs.Pending = &state.HoldPending{Value: state.HoldValue{Days: 7}, EffectiveAt: a.Add(100 * day)}
		}, a.Add(80 * day), want{deleteAt: a.Add(90 * day)}},
		{"a waiting replacement defers the deletion", func(p *state.Pairing) {
			p.Unpair.By = state.UnpairByPartner
			p.ReplaceCandidate = &state.ReplaceCandidate{ReceivedAt: a.Add(31 * day)}
		}, a.Add(31 * day), want{deleteAt: a.Add(30 * day), deferred: deferReplace}},
		{"a pending undo defers the deletion", func(p *state.Pairing) {
			p.Unpair.CancelRequestedAt = a.Add(day)
		}, a.Add(31 * day), want{deleteAt: a.Add(30 * day), deferred: deferUndo}},
		{"delete now is not deferred", func(p *state.Pairing) {
			p.Unpair.CancelRequestedAt = a.Add(day)
			p.Unpair.ApprovedAt = a.Add(2 * day)
		}, a.Add(3 * day), want{due: true}},
		{"clock floor: an unpair recorded before the pairing was made counts from then", func(p *state.Pairing) {
			p.CreatedAt = a.Add(400 * day)
		}, a.Add(401 * day), want{deleteAt: a.Add(430 * day)}},
	}
	for _, tc := range cases {
		p := unpairedPairing(a, 30)
		if tc.mod != nil {
			tc.mod(&p)
		}
		g := d.grace(p, tc.at)
		got := want{due: g.due, deleteAt: g.deleteAt, frozen: g.frozen, waiting: g.waiting, deferred: g.deferred}
		if got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	// Not unpaired: nothing.
	p := unpairedPairing(a, 30)
	p.Unpair, p.Status = nil, state.StatusActive
	if g := d.grace(p, a.Add(1000*day)); g != (graceState{}) {
		t.Errorf("active pairing: %+v", g)
	}
	// Deleted: nothing more is due.
	p = unpairedPairing(a, 30)
	p.Unpair.DeletedAt = a.Add(31 * day)
	if g := d.grace(p, a.Add(40*day)); g.due || !g.deleted {
		t.Errorf("deleted: %+v", g)
	}
	// The storage policy is read-only until delete_at.
	p = unpairedPairing(a, 30)
	pol := d.storagePolicy(&state.State{}, p, a)
	if !pol.ReadOnly || !pol.ReadOnlyUntil.Equal(a.Add(30*day)) {
		t.Errorf("policy: %+v", pol)
	}
	p.Unpair, p.Status = nil, state.StatusActive
	if pol := d.storagePolicy(&state.State{}, p, a); pol.ReadOnly {
		t.Errorf("active policy: %+v", pol)
	}
}

// TestCanReplace: contracts §22.3.4's Replace row.
func TestCanReplace(t *testing.T) {
	t.Parallel()
	a := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	active := unpairedPairing(a, 30)
	active.Unpair, active.Status = nil, state.StatusActive
	byPartner := unpairedPairing(a, 30)
	byPartner.Unpair.By = state.UnpairByPartner
	byMe := unpairedPairing(a, 30)
	approved := unpairedPairing(a, 30)
	approved.Unpair.By, approved.Unpair.ApprovedAt = state.UnpairByPartner, a
	deleted := unpairedPairing(a, 30)
	deleted.Unpair.By, deleted.Unpair.DeletedAt = state.UnpairByPartner, a
	for _, tc := range []struct {
		name string
		p    state.Pairing
		want string // "" allowed
	}{
		{"active", active, ""},
		{"friend ended it", byPartner, ""},
		{"I ended it", byMe, "undo it first"},
		{"delete now chosen", approved, "pair with Bob's new server instead"},
		{"deleted", deleted, "pair with Bob's new server instead"},
	} {
		err := canReplace(&tc.p)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		var ae *apiError
		if err != nil && (!errors.As(err, &ae) || ae.status != 409) {
			t.Errorf("%s: not a 409: %v", tc.name, err)
		}
	}
}

// TestAlreadyPairedDuringGrace: a box of an unpaired pairing cannot pair
// again (contracts §22.3.4 "New invites").
func TestAlreadyPairedDuringGrace(t *testing.T) {
	t.Parallel()
	d := lcDaemon()
	a := time.Now().Add(-time.Hour)
	p := unpairedPairing(a, 30)
	d.now = func() time.Time { return a.Add(time.Hour) }
	msg := d.alreadyPaired(p)
	if !strings.Contains(msg, "still in the grace period of an earlier pairing with Bob (until ") ||
		!strings.Contains(msg, "bwf unpair Bob --undo") || !strings.Contains(msg, "--delete-now, then --forget") {
		t.Errorf("grace: %q", msg)
	}
	p.Hold.FrozenHereAt = a
	if msg := d.alreadyPaired(p); strings.Contains(msg, "until") {
		t.Errorf("frozen: no date expected: %q", msg)
	}
	p.Unpair, p.Status = nil, state.StatusActive
	if msg := d.alreadyPaired(p); msg != "already paired with Bob" {
		t.Errorf("active: %q", msg)
	}
}

// swapState is a friend's state with Alice's pairing and a candidate.
func swapState(t *testing.T, now time.Time) (*state.State, tunnel.PublicKey) {
	t.Helper()
	keyOf := func() tunnel.PublicKey {
		k, err := tunnel.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		return k.PublicKey()
	}
	var secret, secret2 [32]byte
	rand.Read(secret[:])
	rand.Read(secret2[:])
	aliceID, carolID := strings.Repeat("a", 32), strings.Repeat("c", 32)
	created := now.Add(-400 * 24 * time.Hour)
	hold := state.NewHold(created)
	hold.Theirs.Value = state.HoldValue{Days: 60}
	hold.FrozenByPartnerAt = now.Add(-time.Hour)
	newKey := keyOf()
	identity := &state.PartnerIdentity{RegisteredAt: created}
	rand.Read(identity.PublicKey[:])
	alice := state.Pairing{
		ID: aliceID, Kind: state.KindPair, Slot: state.SlotB, Rendezvous: "https://rv.example",
		PartnerPublicKey: keyOf(), PartnerDisplayName: "Alice", PartnerSoftware: "bwf 0.6",
		PairSecret: state.PairSecret(secret), ProtoVersion: 1,
		QuotaOfferedBytes: 5000, QuotaReceivedBytes: 7000, ForwarderPort: 41001,
		Status: state.StatusActive, CreatedAt: created, FirstConnectedAt: created, Hold: hold,
		PartnerBlobCounter: 99, OurBlobCounter: 77,
		PartnerIdentity: identity,
		BlockedAt:       now.Add(-2 * time.Hour),
		ReplaceCandidate: &state.ReplaceCandidate{
			PublicKey: newKey, DisplayName: "Alice's new NAS", Software: "bwf 0.7",
			PairSecret: state.PairSecret(secret2), ProtoVersion: 1, QuotaReceivedBytes: 9000,
			Rendezvous: "https://rv2.example", ReceivedAt: now.Add(-time.Minute), Proof: state.ProofVerified,
		},
	}
	alice.Health.InitializedSeen = []string{"my_data/default", "my_data/" + strings.Repeat("5", 32), "their_data/default"}
	alice.Health.ActiveAlerts = []state.ActiveAlert{
		{Condition: alert.Unreachable, Since: now.Add(-48 * time.Hour), Message: "x"},
		{Condition: alert.HoldBurstTheirData, Since: now.Add(-time.Hour), Message: "burst"},
		{Condition: alert.ReplaceWaiting, Since: now.Add(-time.Minute), Message: "w"},
	}
	carol := state.Pairing{ID: carolID, Kind: state.KindPair, Slot: state.SlotA, Rendezvous: "https://rv.example",
		PartnerPublicKey: keyOf(), PartnerDisplayName: "Carol", PairSecret: state.PairSecret(secret), ProtoVersion: 1,
		ForwarderPort: 41002, Status: state.StatusActive, CreatedAt: created, Hold: state.NewHold(created)}
	set := state.BackupSet{ID: strings.Repeat("5", 32), Label: "Photos", CreatedAt: created, Sources: []string{filepath.Join(t.TempDir(), "photos")}, Excludes: []string{},
		Schedule: state.Schedule{Interval: 24 * time.Hour, At: "02:00"}, Retention: state.DefaultRetention(),
		Destinations: []state.SetDestination{{PairingID: aliceID, AddedAt: created}, {PairingID: carolID, AddedAt: created}}}
	set.Run.Mirrors = []state.SetMirror{{PairingID: aliceID, LastMirroredAt: now}, {PairingID: carolID, LastMirroredAt: now}}
	// A valid box state (key, name, settings) from a fresh daemon.
	st := newBareDaemon(t, t.TempDir(), io.Discard).store.Get().Clone()
	st.Pairings, st.Sets = []state.Pairing{alice, carol}, []state.BackupSet{set}
	hk, err := household.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	st.Recovery = state.Recovery{HouseholdKey: hk.Secret(), CreatedAt: created}
	return st, newKey
}

// TestSwapPairingFields: contracts §22.5.5's field list.
func TestSwapPairingFields(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	s, newKey := swapState(t, now)
	before := s.Clone()
	p, _ := s.Pairing(strings.Repeat("a", 32))
	p.Alias = "Mum's NAS" // the owner's name for the friend survives a replace (contracts §33)
	old := *before.Pairings[0].ReplaceCandidate
	if _, err := swapPairing(s, p, now, "Resolved."); err != nil {
		t.Fatal(err)
	}
	if p.Alias != "Mum's NAS" || p.Name() != "Mum's NAS" {
		t.Errorf("alias after a replace: %q", p.Alias)
	}
	b := before.Pairings[0]
	// From the candidate (§12.4 fields).
	if p.PartnerPublicKey != newKey || p.PairSecret != old.PairSecret || p.Slot != state.SlotA || p.Rendezvous != old.Rendezvous ||
		p.PartnerDisplayName != "Alice's new NAS" || p.PartnerSoftware != "bwf 0.7" || p.QuotaReceivedBytes != 9000 ||
		p.ProtoVersion != old.ProtoVersion {
		t.Errorf("candidate fields: %+v", p)
	}
	// Reset.
	if p.PartnerBlobCounter != 0 || p.OurBlobCounter != 0 || !p.FirstConnectedAt.IsZero() || p.ReplaceCandidate != nil ||
		!p.BlockedAt.IsZero() || !p.PartnerReplacedAt.Equal(now) {
		t.Errorf("reset fields: counters %d/%d first %v candidate %v blocked %v replaced %v",
			p.PartnerBlobCounter, p.OurBlobCounter, p.FirstConnectedAt, p.ReplaceCandidate, p.BlockedAt, p.PartnerReplacedAt)
	}
	// Kept: the id, the quota offered, the forwarder port, the hold (with
	// the partner's freeze), the identity, the creation time.
	if p.ID != b.ID || p.QuotaOfferedBytes != 5000 || p.ForwarderPort != 41001 || p.Hold.Theirs.Value.Days != 60 ||
		!p.Hold.FrozenByPartnerAt.Equal(b.Hold.FrozenByPartnerAt) || p.PartnerIdentity == nil || !p.CreatedAt.Equal(b.CreatedAt) ||
		p.Status != state.StatusActive {
		t.Errorf("kept fields: %+v", p)
	}
	// This box's copies on the lost box: reset; Carol's untouched.
	if seen := p.Health.InitializedSeen; !slices.Equal(seen, []string{"my_data/default", "their_data/default"}) {
		t.Errorf("initialized_seen: %v", seen)
	}
	if m := s.Sets[0].Run.Mirrors; len(m) != 1 || m[0].PairingID != strings.Repeat("c", 32) {
		t.Errorf("mirrors: %+v", m)
	}
	// Alerts: unreachable and replace_waiting cleared; the burst alert
	// about Alice's data here survives.
	var conds []string
	for _, a := range p.Health.ActiveAlerts {
		conds = append(conds, a.Condition)
	}
	if !slices.Equal(conds, []string{alert.HoldBurstTheirData}) {
		t.Errorf("active alerts: %v", conds)
	}
	// Carol's pairing is untouched.
	if c, _ := s.Pairing(strings.Repeat("c", 32)); c.PartnerPublicKey != before.Pairings[1].PartnerPublicKey {
		t.Error("Carol changed")
	}
	if err := s.Validate(); err != nil {
		t.Errorf("the swapped state is invalid: %v", err)
	}
}

// TestRetiredBlobOpens: a retired blob is sealed with the pairing's keys
// at the next counter, without candidates, and opens with the partner's
// view of the same pairing.
func TestRetiredBlobOpens(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	s, _ := swapState(t, now)
	p := s.Pairings[0]
	rb, err := retiredBlob(p, pairing.RetiredReplaced, now)
	if err != nil {
		t.Fatal(err)
	}
	if rb.Slot != string(state.SlotB) || rb.Rendezvous != p.Rendezvous || !rb.Since.Equal(now) {
		t.Errorf("retired blob: %+v", rb)
	}
	keys := pairing.DerivePairKeys(pairing.PairSecret(p.PairSecret))
	if rb.PairID != keys.PairID {
		t.Error("pair id")
	}
	blob, err := pairing.OpenEndpointBlob(keys.SealKey(pairing.SlotB), keys.PairID, pairing.SlotB, rb.Blob)
	if err != nil {
		t.Fatal(err)
	}
	if blob.Retired != pairing.RetiredReplaced || len(blob.Candidates) != 0 || blob.Counter <= p.OurBlobCounter {
		t.Errorf("blob: %+v", blob)
	}
	// The outbox is bounded: the oldest go first.
	var out []state.RetiredBlob
	for i := range state.MaxRetiredBlobs + 3 {
		r := rb
		r.Since = now.Add(time.Duration(i) * time.Minute)
		out = appendRetired(out, r)
	}
	if len(out) != state.MaxRetiredBlobs || !out[0].Since.Equal(now.Add(3*time.Minute)) {
		t.Errorf("outbox: %d, first %v", len(out), out[0].Since)
	}
}

// TestReconcileDeletions: a deletion cut off between the rename and the
// write (contracts §22.3.5 step 4) is finished at start: the leftover
// goes, the due pairing is recorded deleted; a pairing whose deletion is
// not due keeps its area.
func TestReconcileDeletions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := newBareDaemon(t, dir, os.Stderr)
	a := d.now().Add(-1000 * d.timing.HoldDay)
	due := unpairedPairing(a, 30)
	due.ID = strings.Repeat("d", 32)
	notDue := unpairedPairing(d.now(), 30)
	notDue.ID = strings.Repeat("e", 32)
	// Recorded deleted, but its area is still there (cut off after the
	// write): it goes before anything is served.
	recorded := unpairedPairing(a, 30)
	recorded.ID = strings.Repeat("f", 32)
	recorded.Unpair.DeletedAt = d.now().Add(-time.Minute)
	for i, p := range []*state.Pairing{&due, &notDue, &recorded} {
		k, _ := tunnel.GeneratePrivateKey()
		p.PartnerPublicKey = k.PublicKey()
		p.Kind, p.Slot, p.Rendezvous, p.ProtoVersion = state.KindPair, state.SlotA, "https://rv.example", 1
		p.ForwarderPort = uint16(41000 + i)
		p.CreatedAt = a.Add(-time.Hour)
		p.Hold = state.NewHold(p.CreatedAt)
		rand.Read(p.PairSecret[:])
	}
	if err := d.store.Update(func(s *state.State) error {
		s.Pairings = append(s.Pairings, due, notDue, recorded)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	repos := filepath.Join(dir, ReposDir)
	gone := filepath.Join(repos, deletingPrefix+due.ID)
	os.MkdirAll(filepath.Join(gone, "data"), 0o700)
	os.WriteFile(filepath.Join(gone, "data", "x"), []byte("x"), 0o600)
	os.MkdirAll(filepath.Join(repos, notDue.ID), 0o700)
	os.MkdirAll(filepath.Join(repos, recorded.ID, "data"), 0o700)
	os.WriteFile(filepath.Join(repos, recorded.ID, "data", "x"), []byte("x"), 0o600)
	d.reconcileDeletions()
	if _, err := os.Stat(filepath.Join(repos, recorded.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the area of a pairing recorded deleted is kept: %v", err)
	}
	if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("leftover kept: %v", err)
	}
	st := d.store.Get()
	if p, _ := st.Pairing(due.ID); p.Unpair.DeletedAt.IsZero() {
		t.Error("the due deletion was not recorded")
	}
	if p, _ := st.Pairing(notDue.ID); !p.Unpair.DeletedAt.IsZero() {
		t.Error("a deletion that is not due was recorded")
	}
	if _, err := os.Stat(filepath.Join(repos, notDue.ID)); err != nil {
		t.Errorf("an area that is not due went: %v", err)
	}
}

// TestLifecycleObservations: the unpaired pairing's alerts (contracts
// §22.9): unpaired on; grace_ending_their_data within 7 days; nothing
// about my data without a report; recovery_identity_conflict.
func TestLifecycleObservations(t *testing.T) {
	t.Parallel()
	d := lcDaemon()
	a := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	p := unpairedPairing(a, 30)
	day := 24 * time.Hour
	r := readings(d.lifecycleObservations(&state.State{}, p, a.Add(day)))
	if o := r[alert.Key{Condition: alert.Unpaired}]; o.Reading != alert.On || !strings.Contains(o.Message, "Bob") {
		t.Errorf("unpaired: %+v", o)
	}
	if o := r[alert.Key{Condition: alert.GraceEndingTheirData}]; o.Reading != alert.Off {
		t.Errorf("grace ending, 29 days ahead: %+v", o)
	}
	if o := r[alert.Key{Condition: alert.GraceEndingMyData}]; o.Reading != alert.Unknown {
		t.Errorf("my data without a report: %+v", o)
	}
	r = readings(d.lifecycleObservations(&state.State{}, p, a.Add(24*day)))
	if o := r[alert.Key{Condition: alert.GraceEndingTheirData}]; o.Reading != alert.On || !strings.Contains(o.Message, "will be deleted on") {
		t.Errorf("grace ending, 6 days ahead: %+v", o)
	}
	act := p
	act.Unpair, act.Status, act.IdentityPush = nil, state.StatusActive, state.IdentityConflict
	r = readings(d.lifecycleObservations(&state.State{}, act, a))
	if o := r[alert.Key{Condition: alert.Unpaired}]; o.Reading != alert.Off {
		t.Errorf("active: %+v", o)
	}
	if o := r[alert.Key{Condition: alert.RecoveryIdentityConflict}]; o.Reading != alert.On {
		t.Errorf("conflict: %+v", o)
	}
	if o := r[alert.Key{Condition: alert.GraceEndingMyData}]; o.Reading != alert.Off {
		t.Errorf("active, my data: %+v", o)
	}
}

// TestNoOffsiteAndFetchWarnings: the set warnings of the lifecycle.
func TestNoOffsiteAndFetchWarnings(t *testing.T) {
	t.Parallel()
	d := lcDaemon()
	d.runner = newRunner()
	a := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	p := unpairedPairing(a, 30)
	set := state.BackupSet{ID: strings.Repeat("5", 32), Label: "Photos", CreatedAt: a, AdoptedAt: a, FetchNeeded: true}
	p.Unpair.DroppedSets = []string{set.ID}
	carol := state.Pairing{ID: strings.Repeat("c", 32), PartnerDisplayName: "Carol", Status: state.StatusActive}
	st := &state.State{Pairings: []state.Pairing{p, carol}, Sets: []state.BackupSet{set}}
	codes := func(ws []localapi.Warning) []string {
		var out []string
		for _, w := range ws {
			out = append(out, w.Code)
		}
		return out
	}
	ws := d.setWarnings(st, set, localapi.Set{})
	if c := codes(ws); !slices.Contains(c, localapi.WarnNoOffsite) || !slices.Contains(c, localapi.WarnFetchNeeded) {
		t.Errorf("warnings: %v", c)
	}
	set.FetchNeeded, set.MergePending = false, []string{carol.ID}
	d.setIssue(set.ID, carol.ID, localapi.WarnMergeFailed, "Merging failed.")
	ws = d.setWarnings(st, set, localapi.Set{})
	if c := codes(ws); !slices.Contains(c, localapi.WarnMergePending) || !slices.Contains(c, localapi.WarnMergeFailed) || slices.Contains(c, localapi.WarnFetchNeeded) {
		t.Errorf("merge warnings: %v", c)
	}
	// A merge_failed issue of a friend no longer pending is not shown.
	set.MergePending = nil
	if c := codes(d.setWarnings(st, set, localapi.Set{})); slices.Contains(c, localapi.WarnMergeFailed) {
		t.Errorf("stale merge_failed: %v", c)
	}
}
