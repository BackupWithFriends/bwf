package state

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/alert"
)

// stripV7 removes what schema v7 adds (contracts §23.8.1) from a decoded
// document, so that the older fixture tests can compare the rest.
func stripV7(doc map[string]any) {
	stripV8(doc)
	settings := doc["settings"].(map[string]any)
	delete(settings, "max_sets_per_friend")
	delete(settings, "forwarder_first_port")
	alerts := settings["alerts"].(map[string]any)
	for _, k := range []string{"hold_burst_bytes", "hold_burst_snapshots", "hold_burst_week_percent", "grace_ending_lead_days"} {
		delete(alerts, k)
	}
	for _, p := range doc["pairings"].([]any) {
		pm := p.(map[string]any)
		for _, k := range []string{"partner_max_sets", "removal_seq", "removals", "partner_removal"} {
			delete(pm, k)
		}
		if u, ok := pm["unpair"].(map[string]any); ok {
			delete(u, "override_freeze")
		}
	}
}

// TestLearn: the first value learned from the partner applies at once;
// later ones go through C1..C3 (contracts §23.4).
func TestLearn(t *testing.T) {
	day := 24 * time.Hour
	t0 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	d := func(n int) HoldValue { return HoldValue{Days: n} }
	ua := HoldValue{UntilApproved: true}
	for _, c := range []struct {
		name string
		v    HoldValue
	}{
		{"shorter", d(7)}, {"longer", d(90)}, {"equal", d(30)}, {"until approved", ua},
	} {
		r := NewHoldRecord(t0)
		if !r.Learn(c.v, t1, time.Time{}, day) {
			t.Errorf("%s: no change reported", c.name)
		}
		if !r.Known || r.Value != c.v || !r.Since.Equal(t1) || r.Pending != nil {
			t.Errorf("%s: first value not applied at once: %+v", c.name, r)
		}
	}

	// The second value goes through Change: a shortening waits for the
	// old period (C3), a longer one applies at once (C2), a re-send
	// changes nothing (C1).
	r := NewHoldRecord(t0)
	r.Learn(d(90), t1, time.Time{}, day)
	t2 := t1.Add(time.Hour)
	if !r.Learn(d(14), t2, time.Time{}, day) || r.Value != d(90) || r.Pending == nil ||
		r.Pending.Value != d(14) || !r.Pending.EffectiveAt.Equal(t2.Add(90*day)) {
		t.Errorf("second value, shorter: %+v %+v", r, r.Pending)
	}
	if r.Learn(d(14), t2.Add(time.Hour), time.Time{}, day) {
		t.Error("a re-send changed the record (C1)")
	}
	if !r.Learn(d(120), t2.Add(2*time.Hour), time.Time{}, day) || r.Value != d(120) || r.Pending != nil {
		t.Errorf("second value, longer: %+v", r)
	}

	// A migrated known record with a pending shortening keeps it.
	eff := t0.Add(30 * day)
	m := HoldRecord{Known: true, Value: d(30), Since: t0, Pending: &HoldPending{Value: d(14), RecordedAt: t0, EffectiveAt: eff}}
	m.Learn(d(14), t1, time.Time{}, day)
	if m.Value != d(30) || m.Pending == nil || !m.Pending.EffectiveAt.Equal(eff) {
		t.Errorf("migrated record: %+v %+v", m, m.Pending)
	}

	// Known survives Clone and a round trip, so a replace or a restart
	// never gets a second first value.
	s := &State{Pairings: []Pairing{{Hold: Hold{Theirs: HoldRecord{Known: true, Value: d(60), Since: t0}}}}}
	if c := s.Clone(); !c.Pairings[0].Hold.Theirs.Known {
		t.Error("Clone dropped known")
	}
	dir := t.TempDir()
	st := mustOpen(t, dir)
	if err := st.Update(func(s *State) error {
		populate(t, s)
		s.Pairings[0].Hold.Theirs.Learn(d(60), t1, time.Time{}, day)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := mustOpen(t, dir).Get().Pairings[0].Hold.Theirs; !got.Known || got.Value != d(60) {
		t.Errorf("after a round trip: %+v", got)
	}
}

// TestLearnIsNotChange is the mutant check of §23.15: a Learn that
// delegated to Change would delay a shorter first value.
func TestLearnIsNotChange(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	a, b := NewHoldRecord(t0), NewHoldRecord(t0)
	a.Learn(HoldValue{Days: 7}, t0, time.Time{}, time.Hour)
	b.Change(HoldValue{Days: 7}, t0, time.Time{}, time.Hour)
	if a.Value == b.Value {
		t.Fatal("Learn behaves as Change for a first value")
	}
}

func TestRemovalRecords(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	var p Pairing
	for i := range MaxRemovalRecords + 2 {
		r, dropped := p.AddRemoval(Removal{At: t0.Add(time.Duration(i) * time.Hour), Kind: RemovalHeld,
			Overrode: []string{OverrodeHold, "bogus", OverrodeOwnerFreeze, OverrodeHold}})
		if r.ID != int64(i+1) {
			t.Fatalf("id %d, want %d", r.ID, i+1)
		}
		if !slices.Equal(r.Overrode, []string{OverrodeOwnerFreeze, OverrodeHold}) {
			t.Fatalf("overrode %v", r.Overrode)
		}
		if (i >= MaxRemovalRecords) != (dropped != nil) {
			t.Fatalf("record %d: dropped %v", i, dropped)
		}
	}
	if len(p.Removals) != MaxRemovalRecords || p.Removals[0].ID != 3 || p.RemovalSeq != MaxRemovalRecords+2 {
		t.Fatalf("records %d, first %d, seq %d", len(p.Removals), p.Removals[0].ID, p.RemovalSeq)
	}
	if !p.UndeliveredRemoval() {
		t.Error("undelivered not seen")
	}
	// An undelivered record stays however old it is; a delivered one
	// (told, or unsupported) goes RemovalKeepDays hold days after its
	// time.
	day := time.Minute
	now := p.Removals[2].At.Add(RemovalKeepDays * day)
	if p.ExpireRemovals(now.Add(1000*day), day) || len(p.Removals) != MaxRemovalRecords {
		t.Fatalf("undelivered records expired: %d left", len(p.Removals))
	}
	p.Removals[0].NotifiedAt = now
	p.Removals[1].Notify = RemovalNotifyUnsupported
	p.Removals[2].NotifiedAt = now
	p.Removals[3].NotifiedAt = now
	if !p.ExpireRemovals(now, day) || len(p.Removals) != MaxRemovalRecords-3 || p.Removals[0].ID != 6 {
		t.Errorf("expire: %d left", len(p.Removals))
	}
	for i := range p.Removals {
		p.Removals[i].NotifiedAt = now
	}
	if p.UndeliveredRemoval() {
		t.Error("delivered records seen as undelivered")
	}
}

// TestValidateFollowups: every rule of contracts §23.8.2.
func TestValidateFollowups(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	base := func(t *testing.T) *State {
		s, err := newDefaultState("")
		if err != nil {
			t.Fatal(err)
		}
		populate(t, s)
		p := &s.Pairings[0]
		p.RemovalSeq = 3
		p.Removals = []Removal{
			{ID: 2, At: t0, Kind: RemovalHeld, Files: 1, Bytes: 10, Overrode: []string{OverrodeOwnerFreeze, OverrodeHold}},
			{ID: 3, At: t0, Kind: RemovalArea, PairingEnded: true, Notify: RemovalNotifyUnsupported},
		}
		p.PartnerRemoval = &PartnerRemoval{ID: 5, At: t0, LearnedAt: t0, Kind: RemovalArea, Overrode: []string{OverrodeGrace}}
		p.PartnerMaxSets = 15
		return s
	}
	if err := base(t).Validate(); err != nil {
		t.Fatalf("base invalid: %v", err)
	}
	bad := map[string]func(*State){
		"max_sets_per_friend 1025":      func(s *State) { s.Settings.MaxSetsPerFriend = 1025 },
		"max_sets_per_friend -1":        func(s *State) { s.Settings.MaxSetsPerFriend = -1 },
		"forwarder_first_port 1023":     func(s *State) { s.Settings.ForwarderFirstPort = 1023 },
		"hold_burst_bytes below 1 MiB":  func(s *State) { s.Settings.Alerts.HoldBurstBytes = MinHoldBurstBytes - 1 },
		"hold_burst_bytes above 2^53-1": func(s *State) { s.Settings.Alerts.HoldBurstBytes = MaxHoldBurstBytes + 1 },
		"hold_burst_bytes negative":     func(s *State) { s.Settings.Alerts.HoldBurstBytes = -1 },
		"hold_burst_snapshots -1":       func(s *State) { s.Settings.Alerts.HoldBurstSnapshots = -1 },
		"hold_burst_snapshots too many": func(s *State) { s.Settings.Alerts.HoldBurstSnapshots = MaxHoldBurstSnapshots + 1 },
		"hold_burst_week_percent 101":   func(s *State) { s.Settings.Alerts.HoldBurstWeekPercent = 101 },
		"hold_burst_week_percent -1":    func(s *State) { s.Settings.Alerts.HoldBurstWeekPercent = -1 },
		"grace_ending_lead_days 366":    func(s *State) { s.Settings.Alerts.GraceEndingLeadDays = 366 },
		"grace_ending_lead_days -1":     func(s *State) { s.Settings.Alerts.GraceEndingLeadDays = -1 },
		"partner_max_sets 1025":         func(s *State) { s.Pairings[0].PartnerMaxSets = 1025 },
		"partner_max_sets -1":           func(s *State) { s.Pairings[0].PartnerMaxSets = -1 },
		"removal ids not increasing":    func(s *State) { s.Pairings[0].Removals[1].ID = 2 },
		"removal id above removal_seq":  func(s *State) { s.Pairings[0].RemovalSeq = 2 },
		"removal id 0":                  func(s *State) { s.Pairings[0].Removals[0].ID = 0 },
		"removal unknown kind":          func(s *State) { s.Pairings[0].Removals[0].Kind = "set" },
		"removal unknown overrode":      func(s *State) { s.Pairings[0].Removals[0].Overrode = []string{"quota"} },
		"removal repeated overrode":     func(s *State) { s.Pairings[0].Removals[0].Overrode = []string{OverrodeHold, OverrodeHold} },
		"removal negative files":        func(s *State) { s.Pairings[0].Removals[0].Files = -1 },
		"removal negative bytes":        func(s *State) { s.Pairings[0].Removals[0].Bytes = -1 },
		"removal without at":            func(s *State) { s.Pairings[0].Removals[0].At = time.Time{} },
		"removal unknown notify":        func(s *State) { s.Pairings[0].Removals[0].Notify = "maybe" },
		"nine removals": func(s *State) {
			p := &s.Pairings[0]
			p.Removals = nil
			for i := range MaxRemovalRecords + 1 {
				p.Removals = append(p.Removals, Removal{ID: int64(i + 1), At: t0, Kind: RemovalHeld})
			}
			p.RemovalSeq = MaxRemovalRecords + 1
		},
		"partner_removal id 0":             func(s *State) { s.Pairings[0].PartnerRemoval.ID = 0 },
		"partner_removal id above 2^53-1":  func(s *State) { s.Pairings[0].PartnerRemoval.ID = MaxRemovalID + 1 },
		"partner_removal unknown kind":     func(s *State) { s.Pairings[0].PartnerRemoval.Kind = "" },
		"partner_removal unknown overrode": func(s *State) { s.Pairings[0].PartnerRemoval.Overrode = []string{"x"} },
		"partner_removal negative":         func(s *State) { s.Pairings[0].PartnerRemoval.Bytes = -1 },
		"partner_removal no learned_at":    func(s *State) { s.Pairings[0].PartnerRemoval.LearnedAt = time.Time{} },
		"override_freeze without approval": func(s *State) {
			s.Pairings[0].Status = StatusUnpaired
			s.Pairings[0].Unpair = &Unpair{At: t0, By: UnpairByMe, Reason: ReasonUnpaired, GraceDays: 30, OverrideFreeze: true}
		},
		"too many active alerts": func(s *State) {
			for i := range MaxActiveAlerts + 1 {
				s.Pairings[0].Health.ActiveAlerts = append(s.Pairings[0].Health.ActiveAlerts,
					ActiveAlert{Condition: "snapshot_old", Repository: strings.Repeat("a", i+1)})
			}
		},
		"too many scrub names in a pairing": func(s *State) {
			names := []string{}
			for i := range MaxScrubCorruptObjects {
				names = append(names, strings.Repeat("0", 60)+string("0123456789abcdef"[i/16])+string("0123456789abcdef"[i%16]))
			}
			for i := range MaxScrubCorruptObjectsPerPairing/MaxScrubCorruptObjects + 1 {
				s.Pairings[0].Health.Scrub = append(s.Pairings[0].Health.Scrub, ScrubRecord{
					Repository: scrubRepoName(i), Corrupt: len(names), CorruptObjects: names})
			}
		},
	}
	for name, mutate := range bad {
		s := base(t)
		mutate(s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	good := map[string]func(*State){
		"limits":          func(s *State) { s.Settings.MaxSetsPerFriend, s.Settings.ForwarderFirstPort = 1024, 65535 },
		"lowest":          func(s *State) { s.Settings.MaxSetsPerFriend, s.Settings.ForwarderFirstPort = 1, 1024 },
		"0 means default": func(s *State) { s.Settings.MaxSetsPerFriend, s.Settings.ForwarderFirstPort = 0, 0 },
		"burst all off":   func(s *State) { s.Settings.Alerts.HoldBurstBytes, s.Settings.Alerts.HoldBurstSnapshots = 0, 0 },
		"burst limits": func(s *State) {
			s.Settings.Alerts.HoldBurstBytes, s.Settings.Alerts.HoldBurstSnapshots = MaxHoldBurstBytes, MaxHoldBurstSnapshots
		},
		"burst bytes 1 MiB":         func(s *State) { s.Settings.Alerts.HoldBurstBytes = MinHoldBurstBytes },
		"grace lead 1 and 365":      func(s *State) { s.Settings.Alerts.GraceEndingLeadDays = 365 },
		"no removals":               func(s *State) { s.Pairings[0].Removals, s.Pairings[0].PartnerRemoval = nil, nil },
		"partner_max_sets 1024":     func(s *State) { s.Pairings[0].PartnerMaxSets = 1024 },
		"seq above the last record": func(s *State) { s.Pairings[0].RemovalSeq = 100 },
		"partner_removal max id":    func(s *State) { s.Pairings[0].PartnerRemoval.ID = MaxRemovalID },
		"1025 initialized_seen + 65": func(s *State) {
			s.Pairings[0].Health.InitializedSeen = nil
			for i := range MaxInitializedSeen {
				s.Pairings[0].Health.InitializedSeen = append(s.Pairings[0].Health.InitializedSeen, "their_data/"+scrubRepoName(i))
			}
		},
	}
	for name, mutate := range good {
		s := base(t)
		mutate(s)
		if err := s.Validate(); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
}

// scrubRepoName is a distinct valid repository id for index i.
func scrubRepoName(i int) string {
	if i == 0 {
		return "default"
	}
	const hex = "0123456789abcdef"
	b := []byte(strings.Repeat("0", 32))
	for j := 31; i > 0; j-- {
		b[j] = hex[i%16]
		i /= 16
	}
	return string(b)
}

// TestFollowupBounds: the §23.5.5 bounds, derived as the contract states.
func TestFollowupBounds(t *testing.T) {
	if MaxScrubRecords != 1025 || MaxInitializedSeen != 1090 || MaxSetPurgesPerPairing != 1024 ||
		MaxScrubCorruptObjectsPerPairing != 1024 || MaxSetsPerFriendCeiling != 1024 || LegacySetsPerFriend != 15 {
		t.Errorf("bounds %d %d %d %d", MaxScrubRecords, MaxInitializedSeen, MaxSetPurgesPerPairing, MaxScrubCorruptObjectsPerPairing)
	}
	// MaxActiveAlerts: the per-repository conditions of internal/alert,
	// counted per side.
	theirs := []string{alert.QuotaTheirData, alert.NotInitializedTheirData, alert.ScrubCorruptTheirData, alert.HoldBurstTheirData}
	mine := []string{alert.SnapshotOld, alert.QuotaMyData, alert.NotInitializedMyData, alert.ScrubCorruptMyData, alert.HoldBurstMyData}
	want := len(theirs)*(1+MaxSetsPerFriendCeiling) + len(mine)*(1+MaxSets) + 32
	if MaxActiveAlerts != want {
		t.Errorf("MaxActiveAlerts %d, derived %d", MaxActiveAlerts, want)
	}
	if want != 4457 {
		t.Errorf("derived %d, the contract says 4457", want)
	}
}

// TestMigrateV6toV7BurstOff: a file with hold_burst_percent 0 gets the new
// burst settings 0 too (contracts §23.8.3).
func TestMigrateV6toV7BurstOff(t *testing.T) {
	for _, c := range []struct {
		pct                string
		bytes, snaps, week int64
	}{
		{"0", 0, 0, 0},
		{"35", DefaultHoldBurstBytes, DefaultHoldBurstSnapshots, DefaultHoldBurstWeekPercent},
	} {
		doc := map[string]json.RawMessage{
			"settings": json.RawMessage(`{"alerts":{"hold_burst_percent":` + c.pct + `}}`),
			"pairings": json.RawMessage(`[{"unpair":{"at":"x"}},{"unpair":null}]`),
		}
		if err := migrateV6toV7(doc); err != nil {
			t.Fatal(err)
		}
		var got struct {
			MaxSets int    `json:"max_sets_per_friend"`
			Port    uint16 `json:"forwarder_first_port"`
			Alerts  struct {
				Pct   int   `json:"hold_burst_percent"`
				Bytes int64 `json:"hold_burst_bytes"`
				Snaps int64 `json:"hold_burst_snapshots"`
				Week  int64 `json:"hold_burst_week_percent"`
				Lead  int   `json:"grace_ending_lead_days"`
			} `json:"alerts"`
		}
		json.Unmarshal(doc["settings"], &got)
		a := got.Alerts
		if got.MaxSets != 64 || got.Port != 8431 || a.Bytes != c.bytes || a.Snaps != c.snaps || a.Week != c.week || a.Lead != 7 {
			t.Errorf("percent %s: %+v", c.pct, got)
		}
		var ps []map[string]json.RawMessage
		json.Unmarshal(doc["pairings"], &ps)
		if string(ps[0]["unpair"]) != `{"at":"x","override_freeze":false}` || string(ps[1]["unpair"]) != "null" {
			t.Errorf("unpair %s %s", ps[0]["unpair"], ps[1]["unpair"])
		}
		for _, p := range ps {
			if string(p["removals"]) != "[]" || string(p["partner_removal"]) != "null" || string(p["removal_seq"]) != "0" || string(p["partner_max_sets"]) != "0" {
				t.Errorf("pairing %v", p)
			}
		}
	}
}

// TestV6StateFileMigrates: testdata/state-v6-m7.json (box A) and
// state-v6-m7-storer.json (box B) were written by real M7 bwfds (commit
// 9ad306d, contracts §23.8.3): A paired with B and C, a household key and
// a set mirrored to B, holds of 60 (A) and 14 (B, pending) days, A's data
// on B frozen from A, alert webhook and SMTP password, a web admin
// password, and C unpaired by A.
func TestV6StateFileMigrates(t *testing.T) {
	for _, name := range []string{"state-v6-m7.json", "state-v6-m7-storer.json"} {
		t.Run(name, func(t *testing.T) {
			fixture, err := os.ReadFile(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(fixture, []byte(`"schema_version": 6,`)) {
				t.Fatal("the fixture is not a v6 file")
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
			s := mustOpen(t, dir).Get()

			// The backup is the input, byte for byte, 0600.
			bak, err := os.ReadFile(path + ".v6.bak")
			if err != nil || !bytes.Equal(bak, fixture) {
				t.Fatalf("backup missing or different: %v", err)
			}
			if runtime.GOOS != "windows" {
				if fi, _ := os.Stat(path + ".v6.bak"); fi.Mode().Perm() != 0o600 {
					t.Error("backup mode")
				}
			}

			// Written back as v7, and everything M7 stored is unchanged:
			// keys, pairings (the hold records and the unpair record
			// included), sets, runs, mirrors, the household key, the web
			// admin hash and the alert settings.
			after, _ := os.ReadFile(path)
			var got map[string]any
			if err := json.Unmarshal(after, &got); err != nil {
				t.Fatal(err)
			}
			if got["schema_version"].(float64) != SchemaVersion {
				t.Fatalf("schema %v", got["schema_version"])
			}
			settings := got["settings"].(map[string]any)
			alerts := settings["alerts"].(map[string]any)
			for k, want := range map[string]float64{
				"max_sets_per_friend": 64, "forwarder_first_port": 8431,
			} {
				if settings[k] != want {
					t.Errorf("%s = %v", k, settings[k])
				}
			}
			for k, want := range map[string]float64{
				"hold_burst_bytes": DefaultHoldBurstBytes, "hold_burst_snapshots": 100,
				"hold_burst_week_percent": 20, "grace_ending_lead_days": 7,
			} {
				if alerts[k] != want {
					t.Errorf("alerts.%s = %v", k, alerts[k])
				}
			}
			for _, p := range got["pairings"].([]any) {
				pm := p.(map[string]any)
				if pm["partner_max_sets"] != 0.0 || pm["removal_seq"] != 0.0 || pm["partner_removal"] != nil {
					t.Errorf("pairing v7 fields %v %v %v", pm["partner_max_sets"], pm["removal_seq"], pm["partner_removal"])
				}
				if rs, ok := pm["removals"].([]any); !ok || len(rs) != 0 {
					t.Errorf("removals %v", pm["removals"])
				}
				if u, ok := pm["unpair"].(map[string]any); ok && u["override_freeze"] != false {
					t.Errorf("unpair.override_freeze %v", u["override_freeze"])
				}
			}
			stripV7(got)
			delete(got, "schema_version")
			delete(before, "schema_version")
			if !reflect.DeepEqual(got, before) {
				a, _ := json.MarshalIndent(before, "", " ")
				b, _ := json.MarshalIndent(got, "", " ")
				t.Errorf("v6 content changed:\n%s\n---\n%s", a, b)
			}

			// The decoded state.
			if s.Settings.SetsPerFriend() != 64 || s.Settings.FirstForwarderPort() != 8431 || s.Settings.Alerts.GraceLeadDays() != 7 {
				t.Errorf("settings %+v", s.Settings)
			}
			for _, p := range s.Pairings {
				if p.PartnerMaxSets != 0 || p.RemovalSeq != 0 || p.Removals != nil || p.PartnerRemoval != nil {
					t.Errorf("pairing %s: %+v", p.PartnerDisplayName, p)
				}
				if p.Unpair != nil && p.Unpair.OverrideFreeze {
					t.Error("override_freeze set by the migration")
				}
			}
			if name == "state-v6-m7.json" {
				a := s.Settings.Alerts
				if a.WebhookURL.Reveal() != "https://hooks.example.invalid/bwf" || a.SMTP.Password.Reveal() != "smtp-secret-0123" {
					t.Error("alert secrets changed")
				}
				if s.WebAdmin.PasswordHash.Reveal() == "" || s.Recovery.HouseholdKey.Reveal() == "" || len(s.Sets) != 1 {
					t.Error("web admin hash, household key or sets lost")
				}
				b, c := s.Pairings[0], s.Pairings[1]
				// Box B: A's 60 days, B's 30 learned with a pending 14.
				if b.Hold.Mine.Value.Days != 60 || !b.Hold.Theirs.Known || b.Hold.Theirs.Value.Days != 30 ||
					b.Hold.Theirs.Pending == nil || b.Hold.Theirs.Pending.Value.Days != 14 || b.Hold.FreezeThereAt.IsZero() {
					t.Errorf("Box B's hold: %+v", b.Hold)
				}
				if c.Status != StatusUnpaired || c.Unpair == nil || c.Unpair.By != UnpairByMe || c.Unpair.GraceDays != 30 {
					t.Errorf("Box C: %s %+v", c.Status, c.Unpair)
				}
			} else {
				a := s.Pairings[0]
				if a.Hold.Mine.Pending == nil || a.Hold.Mine.Pending.Value.Days != 14 || !a.Hold.Theirs.Known ||
					a.Hold.Theirs.Value.Days != 60 || a.Hold.FrozenByPartnerAt.IsZero() {
					t.Errorf("Box A's hold on the storer: %+v", a.Hold)
				}
			}

			// A second open makes no new backup and changes nothing.
			mustOpen(t, dir)
			again, _ := os.ReadFile(path)
			bak2, _ := os.ReadFile(path + ".v6.bak")
			if !bytes.Equal(again, after) || !bytes.Equal(bak2, fixture) {
				t.Error("the second open changed the file or the backup")
			}
			entries, _ := os.ReadDir(dir)
			var baks []string
			for _, e := range entries {
				if strings.Contains(e.Name(), ".bak") {
					baks = append(baks, e.Name())
				}
			}
			if !slices.Equal(baks, []string{"state.json.v6.bak"}) {
				t.Errorf("backups %v", baks)
			}
		})
	}
}
