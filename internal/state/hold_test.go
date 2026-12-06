package state

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Tests of schema v5 (contracts §21.2, §21.9, §21.14).

var (
	t0  = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	day = 24 * time.Hour
)

func days(n int) HoldValue { return HoldValue{Days: n} }

var untilApproved = HoldValue{UntilApproved: true}

func TestHoldValueOrderAndValidity(t *testing.T) {
	for _, v := range []HoldValue{days(7), days(30), days(365), untilApproved} {
		if !v.Valid() {
			t.Errorf("%v not valid", v)
		}
	}
	for _, v := range []HoldValue{{}, days(6), days(366), days(-1), {Days: 7, UntilApproved: true}} {
		if v.Valid() {
			t.Errorf("%+v valid", v)
		}
	}
	if !days(7).Less(days(8)) || days(8).Less(days(7)) || days(7).Less(days(7)) {
		t.Error("days order")
	}
	if !days(365).Less(untilApproved) || untilApproved.Less(days(365)) || untilApproved.Less(untilApproved) {
		t.Error("until_approved is not the longest")
	}
	if Longer(days(7), days(30)) != days(30) || Longer(days(60), days(30)) != days(60) ||
		Longer(untilApproved, days(365)) != untilApproved || Longer(days(7), untilApproved) != untilApproved {
		t.Error("Longer is not the maximum")
	}
}

// The §21.2 rules as a table: each step is a change (or a promotion
// check) at a time, and the record that must result.
func TestHoldChangeRules(t *testing.T) {
	type step struct {
		at       time.Duration // after t0
		v        *HoldValue    // nil: no change, only check
		approved time.Duration // approval time after t0; <0: never
		changed  bool
		value    HoldValue // in force after the step
		since    time.Duration
		pending  *HoldPending // relative times are added to t0 below
	}
	pend := func(v HoldValue, rec, eff time.Duration) *HoldPending {
		p := &HoldPending{Value: v, RecordedAt: t0.Add(rec)}
		if eff >= 0 {
			p.EffectiveAt = t0.Add(eff)
		}
		return p
	}
	ptr := func(v HoldValue) *HoldValue { return &v }
	tests := []struct {
		name  string
		start HoldValue
		steps []step
	}{
		{"C1 re-send of the value in force", days(30), []step{
			{at: day, v: ptr(days(30)), approved: -1, changed: false, value: days(30), since: 0},
		}},
		{"C2 lengthening applies at once", days(30), []step{
			{at: day, v: ptr(days(60)), approved: -1, changed: true, value: days(60), since: day},
		}},
		{"C2 to until_approved at once", days(30), []step{
			{at: day, v: ptr(untilApproved), approved: -1, changed: true, value: untilApproved, since: day},
		}},
		{"C3 shortening waits the old period", days(30), []step{
			{at: day, v: ptr(days(7)), approved: -1, changed: true, value: days(30), since: 0, pending: pend(days(7), day, 31*day)},
			{at: 31*day - time.Nanosecond, approved: -1, value: days(30), since: 0, pending: pend(days(7), day, 31*day)},
			{at: 31 * day, approved: -1, changed: true, value: days(7), since: 31 * day},
		}},
		{"C1 re-send of a pending value does not restart the delay", days(30), []step{
			{at: day, v: ptr(days(7)), approved: -1, changed: true, value: days(30), pending: pend(days(7), day, 31*day)},
			{at: 20 * day, v: ptr(days(7)), approved: -1, changed: false, value: days(30), pending: pend(days(7), day, 31*day)},
		}},
		{"C2 lengthening cancels a pending shortening", days(30), []step{
			{at: day, v: ptr(days(7)), approved: -1, changed: true, value: days(30), pending: pend(days(7), day, 31*day)},
			{at: 2 * day, v: ptr(days(30)), approved: -1, changed: true, value: days(30), since: 2 * day},
		}},
		{"chained shortening counts from the value in force", days(60), []step{
			{at: day, v: ptr(days(30)), approved: -1, changed: true, value: days(60), pending: pend(days(30), day, 61*day)},
			{at: 2 * day, v: ptr(days(7)), approved: -1, changed: true, value: days(60), pending: pend(days(7), 2*day, 62*day)},
		}},
		{"leaving until_approved waits for an approval", untilApproved, []step{
			{at: day, v: ptr(days(30)), approved: -1, changed: true, value: untilApproved, pending: pend(days(30), day, -1)},
			{at: 400 * day, approved: -1, value: untilApproved, pending: pend(days(30), day, -1)},
		}},
		{"an approval before the change does not count", untilApproved, []step{
			{at: day, v: ptr(days(30)), approved: day - time.Second, changed: true, value: untilApproved, pending: pend(days(30), day, -1)},
		}},
		{"an approval at the change completes it", untilApproved, []step{
			{at: day, v: ptr(days(30)), approved: -1, changed: true, value: untilApproved, pending: pend(days(30), day, -1)},
			{at: 2 * day, approved: day, changed: true, value: days(30), since: day},
		}},
		{"an approval after the change completes it", untilApproved, []step{
			{at: day, v: ptr(days(7)), approved: -1, changed: true, value: untilApproved, pending: pend(days(7), day, -1)},
			{at: 3 * day, approved: 2 * day, changed: true, value: days(7), since: 2 * day},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := HoldRecord{Value: tc.start, Since: t0}
			for i, s := range tc.steps {
				var approved time.Time
				if s.approved >= 0 {
					approved = t0.Add(s.approved)
				}
				var changed bool
				if s.v != nil {
					changed = r.Change(*s.v, t0.Add(s.at), approved, day)
				} else {
					changed = r.Promote(t0.Add(s.at), approved)
				}
				if changed != s.changed {
					t.Errorf("step %d: changed %v, want %v", i, changed, s.changed)
				}
				if r.Value != s.value || (s.since != 0 || i == 0) && !r.Since.Equal(t0.Add(s.since)) && s.pending == nil {
					t.Errorf("step %d: value %v since %v, want %v since %v", i, r.Value, r.Since, s.value, t0.Add(s.since))
				}
				if !reflect.DeepEqual(r.Pending, s.pending) {
					t.Errorf("step %d: pending %+v, want %+v", i, r.Pending, s.pending)
				}
				if err := r.validate("x", false); err != nil {
					t.Errorf("step %d: %v", i, err)
				}
			}
		})
	}
}

// The partner's record before its first push is the default, and the
// first value learned is an ordinary change at its arrival (§21.2).
func TestHoldUnknownPartnerIsThirtyDays(t *testing.T) {
	h := NewHold(t0)
	if h.Theirs.Known || h.Theirs.Value != days(DefaultHoldDays) {
		t.Fatalf("theirs %+v", h.Theirs)
	}
	// Both sides choose 7 days at once: 30 days apply for the first
	// 30 days (contracts §21.16 item 5).
	h.Mine.Change(days(7), t0, time.Time{}, day)
	h.Theirs.Change(days(7), t0.Add(time.Hour), time.Time{}, day)
	h.Theirs.Known = true
	if got := h.Effective(t0.Add(29 * day)); got != days(30) {
		t.Errorf("effective after 29 days %v", got)
	}
	if got := h.Effective(t0.Add(30*day + time.Hour)); got != days(7) {
		t.Errorf("effective after 30 days %v", got)
	}
}

// G1..G5 (contracts §21.2) as properties over random change sequences of
// both records.
func TestHoldGuarantees(t *testing.T) {
	values := []HoldValue{days(7), days(10), days(30), days(60), untilApproved}
	rng := rand.New(rand.NewPCG(1, 2))
	for run := 0; run < 500; run++ {
		h := NewHold(t0)
		now := t0
		// changeAt[side] records each change: the value in force just
		// before it and when it was recorded.
		type change struct {
			at  time.Time
			old HoldValue
			v   HoldValue
		}
		var hist [2][]change
		for step := 0; step < 30; step++ {
			now = now.Add(time.Duration(rng.IntN(20*24)) * time.Hour)
			switch rng.IntN(6) {
			case 0: // approval
				h.ApprovedThrough = now
			case 1, 2: // check only
			default:
				side := rng.IntN(2)
				rec := &h.Mine
				if side == 1 {
					rec = &h.Theirs
				}
				v := values[rng.IntN(len(values))]
				before := *rec
				before.Promote(now, h.ApprovedThrough)
				target := before.Target()
				changed := rec.Change(v, now, h.ApprovedThrough, day)
				// G3: a re-send of the target changes nothing (besides a
				// promotion that was due anyway).
				if v == target {
					after := *rec
					if !reflect.DeepEqual(after.Pending, before.Pending) || after.Value != before.Value {
						t.Fatalf("run %d: re-send of %v changed the record", run, v)
					}
					continue
				}
				if !changed {
					t.Fatalf("run %d: a new value did not change the record", run)
				}
				// G4: lengthening applies at once.
				if !v.Less(before.Value) && rec.InForce(now, h.ApprovedThrough) != v {
					t.Fatalf("run %d: lengthening to %v not at once", run, v)
				}
				hist[side] = append(hist[side], change{at: now, old: before.Value, v: v})
			}
			if err := h.validate(); err != nil {
				t.Fatalf("run %d: %v", run, err)
			}
			// G2: a shortening never applies before its delay (from the
			// value in force when it was recorded).
			for side, rec := range []HoldRecord{h.Mine, h.Theirs} {
				inForce := rec.InForce(now, h.ApprovedThrough)
				for _, c := range hist[side] {
					if !c.v.Less(c.old) || inForce != c.v {
						continue
					}
					switch {
					case c.old.UntilApproved:
						if h.ApprovedThrough.Before(c.at) {
							t.Fatalf("run %d: leaving until_approved applied without an approval", run)
						}
					case now.Before(c.at.Add(time.Duration(c.old.Days) * day)):
						// A later lengthening and an equal re-shortening
						// may have made it apply legitimately; only flag
						// the case where this was the last change.
						if last := hist[side][len(hist[side])-1]; last == c && rec.Since.Before(c.at.Add(time.Duration(c.old.Days)*day)) {
							t.Fatalf("run %d: shortening to %v applied at %v, before %v", run, c.v, rec.Since, c.at.Add(time.Duration(c.old.Days)*day))
						}
					}
				}
				// G1: the effective hold is never below the minimum.
				if e := h.Effective(now); e.Less(days(MinHoldDays)) {
					t.Fatalf("run %d: effective %v", run, e)
				}
			}
		}
	}
}

// G5: no partner time is ever used: Change takes only this box's clock,
// and the push carries only a value (control.HoldRequest has no time).
// Here: the arrival time decides, whatever the partner's own since was.
func TestHoldPartnerTimesUnused(t *testing.T) {
	h := NewHold(t0)
	h.Theirs.Change(days(7), t0.Add(5*day), time.Time{}, day)
	if h.Theirs.Pending == nil || !h.Theirs.Pending.EffectiveAt.Equal(t0.Add(35*day)) {
		t.Fatalf("pending %+v", h.Theirs.Pending)
	}
}

func TestHoldValidate(t *testing.T) {
	valid := validState(t)
	base := func() *State { return valid.Clone() }
	cases := []struct {
		name string
		mod  func(h *Hold)
		want string
	}{
		{"invalid value", func(h *Hold) { h.Mine.Value = days(3) }, "invalid value"},
		{"no since", func(h *Hold) { h.Theirs.Since = time.Time{} }, "since is not set"},
		{"known on mine", func(h *Hold) { h.Mine.Known = true }, "known is set"},
		{"pending not shorter", func(h *Hold) {
			h.Mine.Pending = &HoldPending{Value: days(30), RecordedAt: t0, EffectiveAt: t0.Add(day)}
		}, "must be shorter"},
		{"pending effective_at missing", func(h *Hold) {
			h.Mine.Pending = &HoldPending{Value: days(7), RecordedAt: t0}
		}, "effective_at must be empty exactly"},
		{"pending effective_at with until_approved", func(h *Hold) {
			h.Mine.Value = untilApproved
			h.Mine.Pending = &HoldPending{Value: days(7), RecordedAt: t0, EffectiveAt: t0.Add(day)}
		}, "effective_at must be empty exactly"},
		{"pending effective_at before recorded_at", func(h *Hold) {
			h.Mine.Pending = &HoldPending{Value: days(7), RecordedAt: t0, EffectiveAt: t0}
		}, "after recorded_at"},
	}
	for _, c := range cases {
		s := base()
		c.mod(&s.Pairings[0].Hold)
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	s := base()
	s.Settings.Alerts.HoldBurstPercent = 101
	if err := s.Validate(); err == nil {
		t.Error("burst percent 101 accepted")
	}
	pid := s.Pairings[0].ID
	sid := strings.Repeat("a", 32)
	s = base()
	s.SetPurges = []SetPurge{{SetID: sid, PairingID: pid, RequestedAt: t0}, {SetID: sid, PairingID: pid, RequestedAt: t0}}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("duplicate purge: %v", err)
	}
	s.SetPurges = []SetPurge{{SetID: sid, PairingID: strings.Repeat("c", 32), RequestedAt: t0}}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "names no pairing") {
		t.Errorf("purge of no pairing: %v", err)
	}
	s.SetPurges = []SetPurge{{SetID: "x", PairingID: pid, RequestedAt: t0}}
	if err := s.Validate(); err == nil {
		t.Error("bad set id accepted")
	}
	s.SetPurges = nil
	for i := 0; i <= MaxSetPurgesPerPairing; i++ {
		id, _ := NewID()
		s.SetPurges = append(s.SetPurges, SetPurge{SetID: id, PairingID: pid, RequestedAt: t0})
	}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "set purges") {
		t.Errorf("17 purges: %v", err)
	}
	s = base()
	s.Pairings[0].Health.Scrub = []ScrubRecord{{Repository: "default", LastPassAt: t0, Checked: 5, Corrupt: 1,
		CorruptObjects: []string{"data/" + strings.Repeat("a", 64)}}}
	if err := s.Validate(); err != nil {
		t.Errorf("a valid scrub record: %v", err)
	}
	s.Pairings[0].Health.Scrub[0].CorruptObjects = []string{"data/aa/" + strings.Repeat("a", 64)}
	if err := s.Validate(); err == nil {
		t.Error("a fan-out name accepted")
	}
	s.Pairings[0].Health.Scrub[0].CorruptObjects = []string{"index/" + strings.Repeat("a", 64), "keys/" + strings.Repeat("b", 64)}
	if err := s.Validate(); err == nil {
		t.Error("more names than damaged files accepted")
	}
	// RemovePairing drops the pairing's set purges.
	s = base()
	s.SetPurges = []SetPurge{{SetID: sid, PairingID: pid, RequestedAt: t0}}
	s.RemovePairing(pid)
	if len(s.SetPurges) != 0 {
		t.Error("set purge kept after RemovePairing")
	}
}

// validState is a minimal valid state with one pairing.
func validState(t *testing.T) *State {
	t.Helper()
	dir := t.TempDir()
	st := mustOpen(t, dir)
	if err := st.Update(func(s *State) error {
		id, _ := NewID()
		s.Pairings = append(s.Pairings, Pairing{
			ID: id, Kind: KindPair, Slot: SlotA, Rendezvous: "r",
			PartnerPublicKey: pubKey(t), PairSecret: PairSecret{1},
			ForwarderPort: s.NextForwarderPort(0, 0), Status: StatusActive,
			CreatedAt: t0, Hold: NewHold(t0),
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return st.Get()
}

// A v5 file round-trips every hold field.
func TestHoldRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir)
	if err := st.Update(func(s *State) error {
		id, _ := NewID()
		h := NewHold(t0)
		h.Mine.Change(days(7), t0.Add(day), time.Time{}, day)
		h.Theirs.Value = untilApproved
		h.Theirs.Known = true
		h.Theirs.Change(days(14), t0.Add(2*day), time.Time{}, day)
		h.FrozenHereAt, h.FrozenByPartnerAt, h.FreezeThereAt, h.ApprovedThrough = t0.Add(3*day), t0.Add(4*day), t0.Add(5*day), t0.Add(day)
		s.Pairings = append(s.Pairings, Pairing{
			ID: id, Kind: KindPair, Slot: SlotA, Rendezvous: "r",
			PartnerPublicKey: pubKey(t), PairSecret: PairSecret{1},
			ForwarderPort: s.NextForwarderPort(0, 0), Status: StatusActive, CreatedAt: t0, Hold: h,
		})
		sid, _ := NewID()
		s.SetPurges = []SetPurge{{SetID: sid, PairingID: id, RequestedAt: t0, ObjectsGoneAt: t0.Add(day)}}
		s.Settings.Alerts.HoldBurstPercent = 35
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := st.Get()
	got := mustOpen(t, dir).Get()
	if !reflect.DeepEqual(got.Pairings[0].Hold, want.Pairings[0].Hold) || !reflect.DeepEqual(got.SetPurges, want.SetPurges) ||
		got.Settings.Alerts.HoldBurstPercent != 35 {
		t.Errorf("round trip:\n got %+v\nwant %+v", got.Pairings[0].Hold, want.Pairings[0].Hold)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	for _, w := range []string{`"effective_at": null`, `"known": true`, `"frozen_here_at"`, `"set_purges": [`, `"hold_burst_percent": 35`} {
		if !bytes.Contains(raw, []byte(w)) {
			t.Errorf("no %s on disk", w)
		}
	}
	// Clone copies the pending pointers.
	c := want.Clone()
	c.Pairings[0].Hold.Mine.Pending.Value = days(9)
	if want.Pairings[0].Hold.Mine.Pending.Value == days(9) {
		t.Error("Clone shares a pending change")
	}
}

// TestV4StateFileMigrates: testdata/state-v4-m6.json was made by a real
// M6 bwfd (commit 31606e6, contracts §21.9): two daemons paired, a set
// backed up and mirrored, alert secrets, a web admin password and an
// allowed host set.
func TestV4StateFileMigrates(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "state-v4-m6.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(fixture, []byte(`"schema_version": 4,`)) {
		t.Fatal("the fixture is not a v4 file")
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
	st := mustOpen(t, dir)
	s := st.Get()

	// Everything M6 stored is unchanged: compare the whole document,
	// without what v5 adds.
	after, _ := os.ReadFile(path)
	var got map[string]any
	if err := json.Unmarshal(after, &got); err != nil {
		t.Fatal(err)
	}
	if got["schema_version"].(float64) != SchemaVersion {
		t.Fatalf("schema %v", got["schema_version"])
	}
	if sp, ok := got["set_purges"].([]any); !ok || len(sp) != 0 {
		t.Errorf("set_purges %v", got["set_purges"])
	}
	alerts := got["settings"].(map[string]any)["alerts"].(map[string]any)
	if alerts["hold_burst_percent"].(float64) != DefaultHoldBurstPercent {
		t.Errorf("hold_burst_percent %v", alerts["hold_burst_percent"])
	}
	delete(alerts, "hold_burst_percent")
	// settings.web.acme belongs to the web settings (contracts §21.12.5);
	// its own tests check it.
	delete(got["settings"].(map[string]any)["web"].(map[string]any), "acme")
	for _, p := range got["pairings"].([]any) {
		delete(p.(map[string]any), "hold")
	}
	stripV6(got)
	for _, k := range []string{"schema_version", "set_purges"} {
		delete(got, k)
		delete(before, k)
	}
	if !reflect.DeepEqual(got, before) {
		a, _ := json.MarshalIndent(before, "", " ")
		b, _ := json.MarshalIndent(got, "", " ")
		t.Errorf("v4 content changed:\n%s\n---\n%s", a, b)
	}

	// The secrets survive (compared with Reveal).
	a := s.Settings.Alerts
	if a.WebhookURL.Reveal() != "https://hooks.example.test/T000/B000/fixture-webhook-secret" || a.SMTP.Password.Reveal() != "fixture-smtp-password" {
		t.Error("alert secrets changed")
	}
	if !strings.HasPrefix(s.WebAdmin.PasswordHash.Reveal(), "$argon2id$") || s.Recovery.HouseholdKey.Reveal() == "" {
		t.Error("web admin hash or household key lost")
	}
	if len(s.Settings.Web.AllowedHosts) != 1 || s.Settings.Web.AllowedHosts[0] != "box.example.test" {
		t.Errorf("allowed hosts %v", s.Settings.Web.AllowedHosts)
	}
	if len(s.Sets) != 1 || len(s.Sets[0].Run.Mirrors) != 1 || s.Sets[0].Run.Mirrors[0].LastMirroredAt.IsZero() ||
		!s.Sets[0].Run.Mirrors[0].LastPropagatedAt.IsZero() {
		t.Errorf("set run %+v", s.Sets[0].Run)
	}
	// The hold has the defaults since the migration.
	if len(s.Pairings) != 1 {
		t.Fatalf("%d pairings", len(s.Pairings))
	}
	h := s.Pairings[0].Hold
	if h.Mine.Value != DefaultHold() || h.Theirs.Value != DefaultHold() || h.Theirs.Known || h.Mine.Pending != nil ||
		h.Theirs.Pending != nil || h.FrozenHere() || !h.FreezeThereAt.IsZero() || !h.ApprovedThrough.IsZero() {
		t.Errorf("hold %+v", h)
	}
	if h.Mine.Since.Before(start) || h.Mine.Since.After(time.Now()) || h.Mine.Since != h.Mine.Since.Truncate(time.Second) {
		t.Errorf("since %v (migration started %v)", h.Mine.Since, start)
	}

	// The v4 file is kept byte for byte, mode 0600.
	bak := path + ".v4.bak"
	b, err := os.ReadFile(bak)
	if err != nil || !bytes.Equal(b, fixture) {
		t.Fatalf("v4 backup missing or different: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(bak); fi.Mode().Perm() != 0o600 {
			t.Errorf("backup mode %v", fi.Mode().Perm())
		}
	}
	// Opening again needs no migration and makes no new backup.
	fi1, _ := os.Stat(bak)
	again := mustOpen(t, dir).Get()
	if !reflect.DeepEqual(again, s) {
		t.Errorf("reloading the migrated file changed it")
	}
	fi2, _ := os.Stat(bak)
	if !fi1.ModTime().Equal(fi2.ModTime()) {
		t.Error("the backup was written again")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 2 {
		t.Errorf("data directory holds %d entries, want state.json and its v4 backup", len(ents))
	}
}

// stripV6 removes from a decoded state document what schema v6 adds
// (contracts §22.10.1), so that a test of an older migration can compare
// the rest with its fixture.
func stripV6(doc map[string]any) {
	stripV7(doc)
	delete(doc["settings"].(map[string]any), "unpair_grace_days")
	delete(doc, "retired_blobs")
	for _, p := range doc["pairings"].([]any) {
		for _, k := range []string{"unpair", "partner_identity", "identity_push", "replace_candidate", "hold_adopted_at",
			"partner_replaced_at", "blocked_at"} {
			delete(p.(map[string]any), k)
		}
	}
	if pis, ok := doc["pending_invites"].([]any); ok {
		for _, pi := range pis {
			delete(pi.(map[string]any), "without_proof")
		}
	}
	if sets, ok := doc["sets"].([]any); ok {
		for _, b := range sets {
			for _, k := range []string{"adopted_at", "fetch_needed", "fetched_at", "fetched_from", "merge_pending"} {
				delete(b.(map[string]any), k)
			}
		}
	}
}
