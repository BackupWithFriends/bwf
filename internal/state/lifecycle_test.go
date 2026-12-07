package state

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestV5StateFileMigrates: testdata/state-v5-s3.json was written by a real
// slice 3 bwfd (commit 8f8dc62, contracts §22.10.4): two boxes paired
// through a local rendezvous, one set mirrored, a 60-day hold setting and
// a freeze of this box's data on the friend, a household key, a webhook.
func TestV5StateFileMigrates(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "state-v5-s3.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(fixture, []byte(`"schema_version": 5,`)) {
		t.Fatal("the fixture is not a v5 file")
	}
	var before map[string]any
	if err := json.Unmarshal(fixture, &before); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Second)
	s := mustOpen(t, dir).Get()

	// Everything slice 3 stored is unchanged.
	after, _ := os.ReadFile(path)
	var got map[string]any
	if err := json.Unmarshal(after, &got); err != nil {
		t.Fatal(err)
	}
	if got["schema_version"].(float64) != SchemaVersion {
		t.Fatalf("schema %v", got["schema_version"])
	}
	if g := got["settings"].(map[string]any)["unpair_grace_days"]; g != float64(DefaultUnpairGraceDays) {
		t.Errorf("unpair_grace_days on disk %v", g)
	}
	if rb, ok := got["retired_blobs"].([]any); !ok || len(rb) != 0 {
		t.Errorf("retired_blobs %v", got["retired_blobs"])
	}
	for _, p := range got["pairings"].([]any) {
		pm := p.(map[string]any)
		for _, k := range []string{"unpair", "partner_identity", "replace_candidate"} {
			if v, ok := pm[k]; !ok || v != nil {
				t.Errorf("pairing %s = %v, want null", k, v)
			}
		}
		if pm["identity_push"] != "" || pm["status"] != StatusActive {
			t.Errorf("identity_push %v status %v", pm["identity_push"], pm["status"])
		}
	}
	stripV6(got)
	delete(got, "schema_version")
	delete(before, "schema_version")
	if !reflect.DeepEqual(got, before) {
		a, _ := json.MarshalIndent(before, "", " ")
		b, _ := json.MarshalIndent(got, "", " ")
		t.Errorf("v5 content changed:\n%s\n---\n%s", a, b)
	}

	// The decoded state: every pairing active, adopted at the migration,
	// no lifecycle record; the grace setting; the sets not adopted.
	if s.Settings.UnpairGraceDays != DefaultUnpairGraceDays || s.Settings.GraceDays() != 30 {
		t.Errorf("grace %d", s.Settings.UnpairGraceDays)
	}
	if len(s.Pairings) != 1 {
		t.Fatalf("%d pairings", len(s.Pairings))
	}
	p := s.Pairings[0]
	if p.Status != StatusActive || p.Unpair != nil || p.PartnerIdentity != nil || p.ReplaceCandidate != nil ||
		p.IdentityPush != "" || !p.PartnerReplacedAt.IsZero() || !p.BlockedAt.IsZero() {
		t.Errorf("pairing lifecycle %+v", p)
	}
	if p.HoldAdoptedAt.Before(start) || p.HoldAdoptedAt.After(time.Now()) || p.HoldAdoptedAt != p.HoldAdoptedAt.Truncate(time.Second) {
		t.Errorf("hold_adopted_at %v (migration started %v)", p.HoldAdoptedAt, start)
	}
	// The slice 3 wishes survive: a 60-day setting and a freeze there.
	if p.Hold.Mine.Value != (HoldValue{Days: 60}) || p.Hold.FreezeThereAt.IsZero() || s.Recovery.HouseholdKey.IsZero() {
		t.Errorf("hold %+v, key set %v", p.Hold, !s.Recovery.HouseholdKey.IsZero())
	}
	if len(s.Sets) != 1 || !s.Sets[0].AdoptedAt.IsZero() || s.Sets[0].FetchNeeded || len(s.Sets[0].MergePending) != 0 ||
		!s.Sets[0].GoesTo(&s.Pairings[0]) {
		t.Errorf("set %+v", s.Sets[0])
	}
	if s.Settings.Alerts.WebhookURL.Reveal() != "https://example.invalid/hook/fixture-webhook-secret" {
		t.Error("webhook secret changed")
	}
	for _, pi := range s.PendingInvites {
		if pi.WithoutProof {
			t.Error("without_proof set by the migration")
		}
	}

	// The v5 file is kept byte for byte, mode 0600.
	bak := path + ".v5.bak"
	b, err := os.ReadFile(bak)
	if err != nil || !bytes.Equal(b, fixture) {
		t.Fatalf("v5 backup missing or different: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(bak); fi.Mode().Perm() != 0o600 {
			t.Errorf("backup mode %v", fi.Mode().Perm())
		}
	}
	again := mustOpen(t, dir).Get()
	if !reflect.DeepEqual(again, s) {
		t.Error("reloading the migrated file changed it")
	}
}

// TestMigrateV5toV6PendingInvites: a pending invite gets without_proof
// false; a document without pairings or invites migrates.
func TestMigrateV5toV6PendingInvites(t *testing.T) {
	doc := map[string]json.RawMessage{
		"settings":        json.RawMessage(`{"rendezvous":"r"}`),
		"pairings":        json.RawMessage(`null`),
		"pending_invites": json.RawMessage(`[{"id":"x"}]`),
	}
	if err := migrateV5toV6At(doc, t0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc["pending_invites"]), `"without_proof":false`) || string(doc["retired_blobs"]) != "[]" ||
		!strings.Contains(string(doc["settings"]), `"unpair_grace_days":30`) {
		t.Errorf("%s %s %s", doc["pending_invites"], doc["retired_blobs"], doc["settings"])
	}
	for _, bad := range []map[string]json.RawMessage{
		{"settings": json.RawMessage(`[]`)},
		{"settings": json.RawMessage(`{}`), "pairings": json.RawMessage(`[1]`)},
		{"settings": json.RawMessage(`{}`), "pending_invites": json.RawMessage(`[null]`)},
	} {
		if err := migrateV5toV6At(bad, t0); err == nil {
			t.Errorf("%v migrated", bad)
		}
	}
}

// lifecycleState is a valid state with two pairings and an all_friends
// set plus a set listing the first pairing.
func lifecycleState(t *testing.T) (*State, string, string) {
	t.Helper()
	s := validState(t)
	id2, _ := NewID()
	s.Pairings = append(s.Pairings, Pairing{
		ID: id2, Kind: KindPair, Slot: SlotB, Rendezvous: "r",
		PartnerPublicKey: pubKey(t), PairSecret: PairSecret{2},
		ForwarderPort: s.NextForwarderPort(0, 0), Status: StatusActive,
		CreatedAt: t0, Hold: NewHold(t0),
	})
	s.Recovery = Recovery{HouseholdKey: testHouseholdKey, CreatedAt: t0}
	all, _ := NewID()
	one, _ := NewID()
	base := BackupSet{Source: SetSourceBox, Sources: []string{"/data"}, Schedule: Schedule{Interval: 24 * time.Hour, At: "02:00"},
		Retention: DefaultRetention(), CreatedAt: t0}
	a, o := base, base
	a.ID, a.Label, a.AllFriends, a.AllFriendsSince = all, "All", true, t0
	o.ID, o.Label, o.Destinations = one, "One", []SetDestination{{PairingID: s.Pairings[0].ID, AddedAt: t0}}
	s.Sets = []BackupSet{a, o}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	return s, s.Pairings[0].ID, id2
}

func unpairedRecord() *Unpair {
	return &Unpair{At: t0, By: UnpairByMe, Reason: ReasonUnpaired, GraceDays: 30}
}

// TestGoesToActiveOnly: an all_friends set and every helper ignore an
// unpaired pairing (contracts §22.10.2).
func TestGoesToActiveOnly(t *testing.T) {
	s, p1, p2 := lifecycleState(t)
	all := &s.Sets[0]
	if !s.GoesTo(all, p1) || !s.GoesTo(all, p2) || len(s.SetsFor(p2)) != 1 || len(s.SetsFor(p1)) != 2 {
		t.Fatal("active pairings")
	}
	q, _ := s.Pairing(p2)
	q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.GoesTo(all, p2) || all.GoesTo(q) || len(s.SetsFor(p2)) != 0 {
		t.Error("an all_friends set goes to an unpaired pairing")
	}
	if got := s.ActivePairings(); len(got) != 1 || got[0].ID != p1 || s.PairingActive(p2) || !s.PairingActive(p1) {
		t.Errorf("ActivePairings %v", got)
	}
	if s.GoesTo(all, "0123456789abcdef0123456789abcdef") {
		t.Error("GoesTo an unknown pairing")
	}
	// A destination may not name an unpaired pairing.
	s.Sets[1].Destinations = append(s.Sets[1].Destinations, SetDestination{PairingID: p2, AddedAt: t0})
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "unpaired") {
		t.Errorf("a destination naming an unpaired pairing: %v", err)
	}
}

// TestLifecycleValidate: the §22.10.2 rules, one change at a time.
func TestLifecycleValidate(t *testing.T) {
	own := func(s *State) [32]byte { return s.PrivateKey.PublicKey() }
	cases := []struct {
		name string
		ok   bool
		mut  func(s *State, p1, p2 string)
	}{
		{"unpaired with record", true, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
		}},
		{"unpaired without record", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status = StatusUnpaired
		}},
		{"active with record", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Unpair = unpairedRecord()
		}},
		{"unknown status", false, func(s *State, _, p2 string) { q, _ := s.Pairing(p2); q.Status = "gone" }},
		{"bad by", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			q.Unpair.By = "them"
		}},
		{"bad reason", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			q.Unpair.Reason = "bored"
		}},
		{"grace too short", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			q.Unpair.GraceDays = 6
		}},
		{"grace too long", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			q.Unpair.GraceDays = 366
		}},
		{"no at", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			q.Unpair.At = time.Time{}
		}},
		{"bad notify", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			q.Unpair.Notify = "maybe"
		}},
		{"grace setting 6", false, func(s *State, _, _ string) { s.Settings.UnpairGraceDays = 6 }},
		{"grace setting 365", true, func(s *State, _, _ string) { s.Settings.UnpairGraceDays = 365 }},
		{"candidate on active", true, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.ReplaceCandidate = &ReplaceCandidate{PublicKey: pubKey(t), PairSecret: PairSecret{9}, Rendezvous: "r", ReceivedAt: t0, Proof: ProofVerified}
		}},
		{"candidate on pairing the partner ended", true, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			q.Unpair.By = UnpairByPartner
			q.ReplaceCandidate = &ReplaceCandidate{PublicKey: pubKey(t), PairSecret: PairSecret{9}, Rendezvous: "r", ReceivedAt: t0, Proof: ProofNone}
		}},
		{"candidate on pairing this box ended", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			q.ReplaceCandidate = &ReplaceCandidate{PublicKey: pubKey(t), PairSecret: PairSecret{9}, Rendezvous: "r", ReceivedAt: t0, Proof: ProofNone}
		}},
		{"candidate after deletion", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			q.Unpair.By, q.Unpair.DeletedAt = UnpairByPartner, t0
			q.ReplaceCandidate = &ReplaceCandidate{PublicKey: pubKey(t), PairSecret: PairSecret{9}, Rendezvous: "r", ReceivedAt: t0, Proof: ProofNone}
		}},
		{"candidate with a partner's key", false, func(s *State, p1, p2 string) {
			q, _ := s.Pairing(p2)
			o, _ := s.Pairing(p1)
			q.ReplaceCandidate = &ReplaceCandidate{PublicKey: o.PartnerPublicKey, PairSecret: PairSecret{9}, Rendezvous: "r", ReceivedAt: t0, Proof: ProofNone}
		}},
		{"candidate with our own key", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.ReplaceCandidate = &ReplaceCandidate{PublicKey: own(s), PairSecret: PairSecret{9}, Rendezvous: "r", ReceivedAt: t0, Proof: ProofNone}
		}},
		{"candidate without secret", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.ReplaceCandidate = &ReplaceCandidate{PublicKey: pubKey(t), Rendezvous: "r", ReceivedAt: t0, Proof: ProofNone}
		}},
		{"candidate bad proof", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.ReplaceCandidate = &ReplaceCandidate{PublicKey: pubKey(t), PairSecret: PairSecret{9}, Rendezvous: "r", ReceivedAt: t0, Proof: "maybe"}
		}},
		{"identity zero", false, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.PartnerIdentity = &PartnerIdentity{RegisteredAt: t0}
		}},
		{"identity ok", true, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.PartnerIdentity = &PartnerIdentity{PublicKey: [32]byte{1}, RegisteredAt: t0}
		}},
		{"identity push bad", false, func(s *State, _, p2 string) { q, _ := s.Pairing(p2); q.IdentityPush = "x" }},
		{"fetch_needed without adoption", false, func(s *State, _, _ string) { s.Sets[1].FetchNeeded = true }},
		{"fetch_needed adopted", true, func(s *State, _, _ string) { s.Sets[1].FetchNeeded, s.Sets[1].AdoptedAt = true, t0 }},
		{"merge_pending unknown", false, func(s *State, _, _ string) { s.Sets[1].MergePending = []string{strings.Repeat("e", 32)} }},
		{"merge_pending twice", false, func(s *State, p1, _ string) { s.Sets[1].MergePending = []string{p1, p1} }},
		{"merge_pending unpaired ok", true, func(s *State, _, p2 string) {
			q, _ := s.Pairing(p2)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			s.Sets[1].MergePending = []string{p2}
		}},
		{"retired ok", true, func(s *State, _, _ string) {
			s.RetiredBlobs = []RetiredBlob{{Rendezvous: "r", PairID: [32]byte{1}, Slot: SlotA, Blob: []byte{1}, Since: t0}}
		}},
		{"retired bad slot", false, func(s *State, _, _ string) {
			s.RetiredBlobs = []RetiredBlob{{Rendezvous: "r", Slot: "c", Blob: []byte{1}, Since: t0}}
		}},
		{"retired empty", false, func(s *State, _, _ string) {
			s.RetiredBlobs = []RetiredBlob{{Rendezvous: "r", Slot: SlotA, Since: t0}}
		}},
		{"without_proof on a pair invite", false, func(s *State, _, _ string) {
			id, _ := NewID()
			s.PendingInvites = append(s.PendingInvites, PendingInvite{ID: id, Kind: KindPair, InviteSecret: InviteSecret{1},
				SecretShare: SecretShare{1}, Rendezvous: "r", CreatedAt: t0, ExpiresAt: t0.Add(day), WithoutProof: true})
		}},
		{"without_proof on a replace invite", true, func(s *State, _, p2 string) {
			id, _ := NewID()
			s.PendingInvites = append(s.PendingInvites, PendingInvite{ID: id, Kind: KindReplace, ReplacesPairingID: p2,
				InviteSecret: InviteSecret{1}, SecretShare: SecretShare{1}, Rendezvous: "r", CreatedAt: t0, ExpiresAt: t0.Add(day), WithoutProof: true})
		}},
		{"two pairings, one key (unpaired too)", false, func(s *State, p1, p2 string) {
			q, _ := s.Pairing(p2)
			o, _ := s.Pairing(p1)
			q.Status, q.Unpair = StatusUnpaired, unpairedRecord()
			q.PartnerPublicKey = o.PartnerPublicKey
		}},
	}
	for _, c := range cases {
		s, p1, p2 := lifecycleState(t)
		c.mut(s, p1, p2)
		err := s.Validate()
		if (err == nil) != c.ok {
			t.Errorf("%s: Validate = %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// TestLifecycleRoundTripAndClone: every v6 field survives the file, the
// candidate's pair secret is on disk only in the file (never printed), and
// Clone copies every new pointer and slice.
func TestLifecycleRoundTripAndClone(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir)
	var p1, p2 string
	if err := st.Update(func(s *State) error {
		ls, a, b := lifecycleState(t)
		*s, p1, p2 = *ls, a, b
		s.Settings.UnpairGraceDays = 45
		q, _ := s.Pairing(p2)
		q.Status = StatusUnpaired
		q.Unpair = &Unpair{At: t0, By: UnpairByPartner, Reason: ReasonReplaced, GraceDays: 45, DroppedSets: []string{s.Sets[1].ID},
			NotifiedAt: t0.Add(1), Notify: NotifyUnsupported, PartnerUnpairedAt: t0.Add(2), CancelRequestedAt: t0.Add(3),
			CancelError: "Bob ended the pairing too", ApprovedAt: time.Time{}, DeletedAt: time.Time{}, PartnerDeletedAt: t0.Add(4)}
		q.ReplaceCandidate = &ReplaceCandidate{PublicKey: pubKey(t), DisplayName: "bwf on new-box", Software: "bwf/0.7",
			PairSecret: PairSecret{0xca, 0xfe}, ProtoVersion: 1, QuotaReceivedBytes: 77, Rendezvous: "http://r", ReceivedAt: t0, Proof: ProofVerified}
		q.PartnerIdentity = &PartnerIdentity{PublicKey: [32]byte{7, 7}, RegisteredAt: t0}
		o, _ := s.Pairing(p1)
		o.IdentityPush, o.PartnerReplacedAt, o.BlockedAt, o.HoldAdoptedAt = IdentityConflict, t0.Add(5), t0.Add(6), t0.Add(7)
		s.RetiredBlobs = []RetiredBlob{{Rendezvous: "http://r", PairID: [32]byte{3}, Slot: SlotB, Blob: []byte("sealed"), Since: t0}}
		s.Sets[1].AdoptedAt, s.Sets[1].FetchNeeded, s.Sets[1].FetchedAt, s.Sets[1].FetchedFrom = t0, true, t0.Add(8), p1
		s.Sets[1].MergePending = []string{p2}
		s.Sets[1].Destinations = []SetDestination{{PairingID: p1, AddedAt: t0}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := st.Get()
	got := mustOpen(t, dir).Get()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip:\n got %+v\nwant %+v", got.Pairings, want.Pairings)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	q, _ := want.Pairing(p2)
	secret := q.ReplaceCandidate.PairSecret.Base64Secret()
	if !bytes.Contains(raw, []byte(`"pair_secret": "`+secret+`"`)) {
		t.Error("the candidate's pair secret is not on disk")
	}
	if printed := strings.Join([]string{
		func() string { b, _ := json.Marshal(q.ReplaceCandidate); return string(b) }(),
		sprintAll(q.ReplaceCandidate), sprintAll(want),
	}, " "); strings.Contains(printed, secret) {
		t.Error("a printed candidate shows its pair secret")
	}
	for _, w := range []string{`"unpair_grace_days": 45`, `"by": "partner"`, `"reason": "replaced"`, `"retired_blobs": [`,
		`"merge_pending": [`, `"identity_push": "conflict"`, `"proof": "verified"`} {
		if !bytes.Contains(raw, []byte(w)) {
			t.Errorf("no %s on disk", w)
		}
	}

	// Clone isolates every new pointer and slice.
	c := want.Clone()
	cq, _ := c.Pairing(p2)
	cq.Unpair.DroppedSets[0] = "changed"
	cq.Unpair.GraceDays = 9
	cq.ReplaceCandidate.DisplayName = "changed"
	cq.PartnerIdentity.PublicKey[0] = 0
	c.RetiredBlobs[0].Blob[0] = 'X'
	c.Sets[1].MergePending[0] = "changed"
	if q.Unpair.DroppedSets[0] == "changed" || q.Unpair.GraceDays == 9 || q.ReplaceCandidate.DisplayName == "changed" ||
		q.PartnerIdentity.PublicKey[0] == 0 || want.RetiredBlobs[0].Blob[0] == 'X' || want.Sets[1].MergePending[0] == "changed" {
		t.Error("Clone shares lifecycle data")
	}

	// RemovePairing drops the pairing from merge_pending.
	s := want.Clone()
	s.RemovePairing(p2)
	if slices.Contains(s.Sets[1].MergePending, p2) {
		t.Error("merge_pending keeps a removed pairing")
	}
	if err := s.Validate(); err != nil {
		t.Error(err)
	}
}

func sprintAll(v any) string {
	return strings.Join([]string{
		jsonOf(v),
		func() string { return fmtAll(v) }(),
	}, " ")
}

func jsonOf(v any) string { b, _ := json.Marshal(v); return string(b) }

func fmtAll(v any) string { return fmt.Sprintf("%v %+v %#v %s %x", v, v, v, v, v) }
