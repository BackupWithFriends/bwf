package state

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/pairing"
)

// TestV2StateFileMigrates: a schema v2 file written by a real M5 bwfd
// loads (as v3 then, now as v4; contracts §19.3.3, §20.12). testdata/state-v2-m5.json was made by
// building bwfd, bwf and bwf-rendezvous from the M5 commit (1a94230) in a
// temporary git worktree, running a loopback rendezvous and two daemons
// (BWF_TEST_FAST_TIMERS=1, manual endpoints on the host's LAN address),
// pairing them with "bwf invite"/"bwf accept" (A offers 500 GB, B 300 GB),
// letting them connect, initialising B's repository on A with restic
// through B's forwarder, and setting an alert webhook and an SMTP
// password on A (both read from standard input), then stopping both and
// copying A's state.json. Its keys are throwaway test keys.
func TestV2StateFileMigrates(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "state-v2-m5.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(fixture, []byte(`"schema_version": 2,`)) {
		t.Fatal("the fixture is not a v2 file")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	st := mustOpen(t, dir)
	s := st.Get()

	// Everything M5 stored is unchanged.
	if s.DisplayName != "Fixture A" || s.Settings.ManualEndpoint != "192.168.0.2:41901" ||
		s.Settings.ForwarderBind != "127.0.0.1" || s.Settings.UDPPort != 41820 {
		t.Errorf("settings %+v, name %q", s.Settings, s.DisplayName)
	}
	a := s.Settings.Alerts
	if a.WebhookURL.Reveal() != "https://hooks.example.org/services/T000/B000/fixture-token" ||
		a.SMTP.Password.Reveal() != "fixture-smtp-password" || a.SMTP.Host != "smtp.example.org" ||
		a.SMTP.Username != "fixture" || a.SMTP.From != "bwf@example.org" || a.SMTP.To != "owner@example.org" ||
		a.SMTP.Port != 587 || a.UnreachableAfter != 72*time.Hour || a.SnapshotMaxAge != 7*24*time.Hour || a.QuotaPercent != 90 {
		t.Errorf("alert settings changed: %+v", a)
	}
	if len(s.Pairings) != 1 {
		t.Fatalf("%d pairings", len(s.Pairings))
	}
	p := s.Pairings[0]
	created, _ := time.Parse(time.RFC3339Nano, "2026-12-04T21:59:53.830334379Z")
	seen, _ := time.Parse(time.RFC3339Nano, "2026-12-04T21:59:55.836487068Z")
	if p.ID != "04c6b9350cdbdbd13e370bab5ed6aedf" || p.Kind != KindPair || p.Slot != SlotA ||
		p.PartnerDisplayName != "Fixture B" || p.PartnerSoftware != "bwf/0.0.0-dev" || p.ForwarderPort != 8431 ||
		p.QuotaOfferedBytes != 500e9 || p.QuotaReceivedBytes != 300e9 || p.ProtoVersion != 1 ||
		p.PartnerBlobCounter != 1796421593831 || p.OurBlobCounter != 1796421593831 ||
		!p.CreatedAt.Equal(created) || p.PartnerPublicKey.String() != "3CVHNg1MVKA/eF6zstmh7z/WC0UiN7fizRnF0uxrqyQ=" {
		t.Errorf("pairing changed: %+v", p)
	}
	if !p.Health.LastSeenAt.Equal(seen) || !slices.Equal(p.Health.InitializedSeen, []string{"their_data/default"}) ||
		len(p.Health.ActiveAlerts) != 0 {
		t.Errorf("health changed: %+v", p.Health)
	}
	// The keys are the fixture's: compare against the raw file.
	var raw struct {
		PrivateKey string `json:"private_key"`
		Pairings   []struct {
			PairSecret string `json:"pair_secret"`
		} `json:"pairings"`
	}
	if err := json.Unmarshal(fixture, &raw); err != nil {
		t.Fatal(err)
	}
	if s.PrivateKey.Base64Secret() != raw.PrivateKey || p.PairSecret.Base64Secret() != raw.Pairings[0].PairSecret {
		t.Error("keys changed")
	}

	// What v3 adds is empty.
	if !s.Recovery.HouseholdKey.IsZero() || !s.Recovery.CreatedAt.IsZero() || len(s.Sets) != 0 {
		t.Errorf("recovery %+v, sets %v", s.Recovery, s.Sets)
	}

	// The v2 file is kept byte for byte, mode 0600.
	bak := path + ".v2.bak"
	got, err := os.ReadFile(bak)
	if err != nil || !bytes.Equal(got, fixture) {
		t.Fatalf("v2 backup missing or different: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(bak); fi.Mode().Perm() != 0o600 {
			t.Errorf("backup mode %v", fi.Mode().Perm())
		}
	}
	after, _ := os.ReadFile(path)
	for _, want := range []string{`"schema_version": 4,`, `"sets": []`, `"household_key": ""`, `"password_hash": ""`} {
		if !bytes.Contains(after, []byte(want)) {
			t.Errorf("not written back as v4 (no %s)", want)
		}
	}
	if _, err := os.Stat(path + ".v3.bak"); err == nil {
		t.Error("a v3 backup was made for a v2 file")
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
		t.Errorf("data directory holds %d entries, want state.json and its v2 backup", len(ents))
	}
}

// TestMigrationBackupKept: a backup that already exists is never
// replaced or trusted blindly. A damaged (here empty) state.json.v2.bak,
// as an interrupted write by an older bwf could leave, stays as it is and
// the file being migrated is kept as state.json.v2.bak.1; and a v2 file
// migrated again (a rollback: state.json restored from the backup) keeps
// the identical backup and logs a warning that names what the restore
// lost (contracts §9.4, §19.3.3).
func TestMigrationBackupKept(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "state-v2-m5.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".v2.bak", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	open := func() *Store {
		t.Helper()
		st, err := Open(dir, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := open()
	if got, _ := os.ReadFile(path + ".v2.bak"); len(got) != 0 {
		t.Fatal("the existing backup was replaced")
	}
	got, err := os.ReadFile(path + ".v2.bak.1")
	if err != nil || !bytes.Equal(got, fixture) {
		t.Fatalf("the v2 file was not kept as .v2.bak.1: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path + ".v2.bak.1"); fi.Mode().Perm() != 0o600 {
			t.Errorf("backup mode %v", fi.Mode().Perm())
		}
	}
	if !strings.Contains(logs.String(), "migrated from schema 2 again") {
		t.Errorf("no warning for the second backup:\n%s", logs.String())
	}

	// The rollback: v3 gains a household key; the user puts the v2
	// backup back and starts the newer bwf again.
	if err := st.Update(func(s *State) error {
		s.Recovery = Recovery{HouseholdKey: testHouseholdKey, CreatedAt: time.Now().UTC()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	again := open().Get()
	if !again.Recovery.HouseholdKey.IsZero() {
		t.Fatal("the restored v2 file has a household key")
	}
	if _, err := os.Stat(path + ".v2.bak.2"); err == nil {
		t.Error("an identical backup was written again")
	}
	if l := logs.String(); !strings.Contains(l, "migrated from schema 2 again") || !strings.Contains(l, "household key") {
		t.Errorf("no rollback warning:\n%s", l)
	}
	if strings.Contains(logs.String(), testHouseholdKey.Reveal()) {
		t.Error("the warning shows the key")
	}
	// No temporary file is left behind.
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), tempPrefix) {
			t.Errorf("temporary file %s left", e.Name())
		}
	}
}

// TestQuotaAlertRewrite: the v2 to v3 migration makes active quota alerts
// on "default" pairing-wide (repository ""), and leaves every other alert
// and the outbox alone (contracts §19.3.3).
func TestQuotaAlertRewrite(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir)
	ts := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if err := st.Update(func(s *State) error {
		populate(t, s)
		s.Sets, s.Recovery = nil, Recovery{}
		s.Pairings[0].Health.ActiveAlerts = []ActiveAlert{
			{Condition: "quota_my_data", Repository: "default", Since: ts, Message: "mine full"},
			{Condition: "quota_their_data", Repository: "default", Since: ts, Message: "theirs full"},
			{Condition: "snapshot_old", Repository: "default", Since: ts, Message: "old"},
			{Condition: "unreachable", Since: ts, Message: "gone"},
		}
		s.AlertOutbox[0].Condition, s.AlertOutbox[0].Repository = "quota_my_data", "default"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Turn the file into a v2 file: v3 only added recovery and sets.
	var doc map[string]json.RawMessage
	data, _ := os.ReadFile(st.Path())
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc, "recovery")
	delete(doc, "sets")
	doc["schema_version"] = json.RawMessage("2")
	v2, _ := json.Marshal(doc)
	os.WriteFile(st.Path(), v2, 0o600)

	s := mustOpen(t, dir).Get()
	got := s.Pairings[0].Health.ActiveAlerts
	want := []ActiveAlert{
		{Condition: "quota_my_data", Repository: "", Since: ts, Message: "mine full"},
		{Condition: "quota_their_data", Repository: "", Since: ts, Message: "theirs full"},
		{Condition: "snapshot_old", Repository: "default", Since: ts, Message: "old"},
		{Condition: "unreachable", Since: ts, Message: "gone"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("active alerts after migration:\n got %+v\nwant %+v", got, want)
	}
	if s.AlertOutbox[0].Repository != "default" {
		t.Error("the outbox was changed")
	}
	if bak, _ := os.ReadFile(st.Path() + ".v2.bak"); !bytes.Equal(bak, v2) {
		t.Error("v2 backup missing")
	}
}

// setState returns a valid state with two pairings, a household key and
// no sets.
func setState(t *testing.T) *State {
	t.Helper()
	s, err := newDefaultState()
	if err != nil {
		t.Fatal(err)
	}
	populate(t, s)
	s.Pairings[0].Setup = nil
	p := s.Pairings[0]
	p.ID, p.PartnerPublicKey, p.Alias, p.ForwarderPort = strings.Repeat("b", 32), pubKey(t), "carol", 9999
	s.Pairings = append(s.Pairings, p)
	s.Sets = nil
	return s
}

// testSet returns a valid set with the given id byte, label and
// destinations.
func testSet(n byte, label string, dests ...string) BackupSet {
	ts := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	b := BackupSet{
		ID: strings.Repeat(string("0123456789abcdef"[n%16]), 30) + string("0123456789abcdef"[n/16]) + "0", Label: label,
		Sources:   []string{"/srv/" + label},
		Schedule:  Schedule{Interval: 24 * time.Hour, At: "03:17", Jitter: 30 * time.Minute},
		Retention: DefaultRetention(), CreatedAt: ts,
	}
	for _, d := range dests {
		b.Destinations = append(b.Destinations, SetDestination{PairingID: d, AddedAt: ts})
	}
	return b
}

func TestValidateSets(t *testing.T) {
	base := func(t *testing.T) *State {
		s := setState(t)
		s.Sets = []BackupSet{testSet(1, "Photos", s.Pairings[0].ID), testSet(2, "Docs")}
		return s
	}
	if err := base(t).Validate(); err != nil {
		t.Fatalf("base invalid: %v", err)
	}
	day := 24 * time.Hour
	cases := map[string]func(*State){
		"sets without key":     func(s *State) { s.Recovery.HouseholdKey = "" },
		"bad key":              func(s *State) { s.Recovery.HouseholdKey = "c2hvcnQ=" },
		"bad key base64":       func(s *State) { s.Recovery.HouseholdKey = "!!!" },
		"bad id":               func(s *State) { s.Sets[0].ID = "default" },
		"upper id":             func(s *State) { s.Sets[0].ID = strings.Repeat("A", 32) },
		"dup id":               func(s *State) { s.Sets[1].ID = s.Sets[0].ID },
		"empty label":          func(s *State) { s.Sets[0].Label = "  " },
		"untrimmed label":      func(s *State) { s.Sets[0].Label = " Photos" },
		"control in label":     func(s *State) { s.Sets[0].Label = "Pho\ntos" },
		"bidi in label":        func(s *State) { s.Sets[0].Label = "Pho‮tos" },
		"long label":           func(s *State) { s.Sets[0].Label = strings.Repeat("é", 65) },
		"dup label any case":   func(s *State) { s.Sets[1].Label = "PHOTOS" },
		"no sources":           func(s *State) { s.Sets[0].Sources = nil },
		"relative source":      func(s *State) { s.Sets[0].Sources = []string{"srv/photos"} },
		"unclean source":       func(s *State) { s.Sets[0].Sources = []string{"/srv/photos/"} },
		"dotdot source":        func(s *State) { s.Sets[0].Sources = []string{"/srv/../etc"} },
		"control in source":    func(s *State) { s.Sets[0].Sources = []string{"/srv/a\x01b"} },
		"invalid utf8 source":  func(s *State) { s.Sets[0].Sources = []string{"/srv/\xff"} },
		"long source":          func(s *State) { s.Sets[0].Sources = []string{"/" + strings.Repeat("a", MaxSourceBytes)} },
		"dup source":           func(s *State) { s.Sets[0].Sources = []string{"/a", "/a"} },
		"too many sources":     func(s *State) { s.Sets[0].Sources = manyPaths(MaxSetSources + 1) },
		"empty exclude":        func(s *State) { s.Sets[0].Excludes = []string{""} },
		"control in exclude":   func(s *State) { s.Sets[0].Excludes = []string{"*.tmp\n/etc"} },
		"long exclude":         func(s *State) { s.Sets[0].Excludes = []string{strings.Repeat("a", MaxExcludeBytes+1)} },
		"too many excludes":    func(s *State) { s.Sets[0].Excludes = manyPaths(MaxSetExcludes + 1) },
		"unknown destination":  func(s *State) { s.Sets[0].Destinations[0].PairingID = strings.Repeat("c", 32) },
		"dup destination":      func(s *State) { s.Sets[0].Destinations = append(s.Sets[0].Destinations, s.Sets[0].Destinations[0]) },
		"no added_at":          func(s *State) { s.Sets[0].Destinations[0].AddedAt = time.Time{} },
		"all friends and list": func(s *State) { s.Sets[0].AllFriends, s.Sets[0].AllFriendsSince = true, time.Now() },
		"all friends no since": func(s *State) { s.Sets[1].AllFriends = true },
		"since without flag":   func(s *State) { s.Sets[1].AllFriendsSince = time.Now() },
		"interval 5h":          func(s *State) { s.Sets[0].Schedule.Interval = 5 * time.Hour },
		"interval 8d":          func(s *State) { s.Sets[0].Schedule.Interval = 8 * day },
		"interval 36h":         func(s *State) { s.Sets[0].Schedule.Interval = 36 * time.Hour },
		"interval 0":           func(s *State) { s.Sets[0].Schedule.Interval = 0 },
		"at 24:00":             func(s *State) { s.Sets[0].Schedule.At = "24:00" },
		"at 3:17":              func(s *State) { s.Sets[0].Schedule.At = "3:17" },
		"at empty":             func(s *State) { s.Sets[0].Schedule.At = "" },
		"jitter negative":      func(s *State) { s.Sets[0].Schedule.Jitter = -time.Second },
		"jitter over 1h":       func(s *State) { s.Sets[0].Schedule.Jitter = time.Hour + time.Second },
		"jitter fractional":    func(s *State) { s.Sets[0].Schedule.Jitter = 1500 * time.Millisecond },
		"jitter = interval": func(s *State) {
			s.Sets[0].Schedule.Interval, s.Sets[0].Schedule.Jitter = time.Hour, time.Hour
		},
		"retention zero":     func(s *State) { s.Sets[0].Retention = Retention{} },
		"retention negative": func(s *State) { s.Sets[0].Retention.KeepDaily = -1 },
		"retention huge":     func(s *State) { s.Sets[0].Retention.KeepYearly = MaxRetentionKeep + 1 },
		"no created_at":      func(s *State) { s.Sets[0].CreatedAt = time.Time{} },
		"too many sets": func(s *State) {
			for i := len(s.Sets); i <= MaxSets; i++ {
				s.Sets = append(s.Sets, testSet(byte(i+10), fmt.Sprintf("set %d", i)))
			}
		},
		"16 sets to one friend": func(s *State) {
			for i := len(s.Sets); i < MaxSetsPerPartner+3; i++ { // sets 0 and 1 do not go to pairing 1
				s.Sets = append(s.Sets, testSet(byte(i+10), fmt.Sprintf("set %d", i), s.Pairings[1].ID))
			}
		},
		"16 all-friends sets": func(s *State) {
			for i := range MaxSetsPerPartner + 1 {
				b := testSet(byte(i+10), fmt.Sprintf("all %d", i))
				b.AllFriends, b.AllFriendsSince = true, b.CreatedAt
				s.Sets = append(s.Sets, b)
			}
		},
		"too many initialized_seen": func(s *State) {
			for i := range MaxInitializedSeen + 1 {
				s.Pairings[0].Health.InitializedSeen = append(s.Pairings[0].Health.InitializedSeen, "my_data/"+strings.Repeat("a", i))
			}
		},
		"too many active alerts": func(s *State) {
			for i := range MaxActiveAlerts + 1 {
				s.Pairings[0].Health.ActiveAlerts = append(s.Pairings[0].Health.ActiveAlerts,
					ActiveAlert{Condition: "snapshot_old", Repository: strings.Repeat("a", i+1)})
			}
		},
	}
	for name, mutate := range cases {
		s := base(t)
		mutate(s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), testHouseholdKey.Reveal()) {
			t.Errorf("%s: error shows the household key", name)
		}
	}

	// The limits themselves are accepted.
	ok := map[string]func(*State){
		"15 sets to one friend": func(s *State) {
			for i := len(s.Sets); i < MaxSetsPerPartner+2; i++ { // sets 0 and 1 do not go to pairing 1
				s.Sets = append(s.Sets, testSet(byte(i+10), fmt.Sprintf("set %d", i), s.Pairings[1].ID))
			}
		},
		"64 sets home only": func(s *State) {
			for i := len(s.Sets); i < MaxSets; i++ {
				s.Sets = append(s.Sets, testSet(byte(i+10), fmt.Sprintf("set %d", i)))
			}
		},
		"interval 7d, jitter 1h": func(s *State) {
			s.Sets[0].Schedule = Schedule{Interval: 7 * day, At: "23:59", Jitter: time.Hour}
		},
		"interval 1h, jitter 0": func(s *State) { s.Sets[0].Schedule = Schedule{Interval: time.Hour, At: "00:00"} },
		"retention only yearly": func(s *State) { s.Sets[0].Retention = Retention{KeepYearly: 1000} },
		"label of 64 runes":     func(s *State) { s.Sets[0].Label = strings.Repeat("é", 64) },
		"all friends":           func(s *State) { s.Sets[1].AllFriends, s.Sets[1].AllFriendsSince = true, time.Now() },
		"no key, no sets":       func(s *State) { s.Sets, s.Recovery = nil, Recovery{} },
	}
	for name, mutate := range ok {
		s := base(t)
		mutate(s)
		if err := s.Validate(); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}

	// The all_friends rule on its own: without pairings the per-pairing
	// check cannot catch a 16th all_friends set, and the first pairing
	// would then break the cap.
	allFriendsOnly := func(n int) *State {
		s := base(t)
		s.Pairings, s.PendingInvites, s.Sets = nil, nil, nil
		for i := range n {
			b := testSet(byte(i+10), fmt.Sprintf("all %d", i))
			b.AllFriends, b.AllFriendsSince = true, b.CreatedAt
			s.Sets = append(s.Sets, b)
		}
		return s
	}
	if err := allFriendsOnly(MaxSetsPerPartner).Validate(); err != nil {
		t.Errorf("%d all_friends sets, no pairing: %v", MaxSetsPerPartner, err)
	}
	if err := allFriendsOnly(MaxSetsPerPartner + 1).Validate(); err == nil || !strings.Contains(err.Error(), "go to all friends") {
		t.Errorf("%d all_friends sets, no pairing: %v", MaxSetsPerPartner+1, err)
	}
}

func manyPaths(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "/p" + strings.Repeat("x", i)
	}
	return out
}

// TestSetsForAndAllFriends: SetsFor lists the listed sets and the
// all-friends sets, sorted; an all-friends set also goes to a pairing
// added later.
func TestSetsForAndAllFriends(t *testing.T) {
	s := setState(t)
	p0, p1 := s.Pairings[0].ID, s.Pairings[1].ID
	b1 := testSet(3, "Three", p0)
	b2 := testSet(1, "One")
	b2.AllFriends, b2.AllFriendsSince = true, b2.CreatedAt
	b3 := testSet(2, "Two", p0, p1)
	s.Sets = []BackupSet{b1, b2, b3}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	want0 := []string{b2.ID, b3.ID, b1.ID}
	slices.Sort(want0)
	if got := s.SetsFor(p0); !slices.Equal(got, want0) {
		t.Errorf("SetsFor(p0) = %v, want %v", got, want0)
	}
	want1 := []string{b2.ID, b3.ID}
	slices.Sort(want1)
	if got := s.SetsFor(p1); !slices.Equal(got, want1) {
		t.Errorf("SetsFor(p1) = %v", got)
	}
	if got := s.SetsFor(strings.Repeat("d", 32)); !slices.Equal(got, []string{b2.ID}) {
		t.Errorf("a future pairing gets %v, want only the all-friends set", got)
	}
	if b, ok := s.BackupSet(b3.ID); !ok || b.Label != "Two" {
		t.Error("BackupSet lookup")
	}
	if _, ok := s.BackupSet("nope"); ok {
		t.Error("BackupSet found an unknown id")
	}
}

// TestRemovePairingStripsDestinations: RemovePairing drops the pairing and
// its destination entries in one change, so the state stays valid.
func TestRemovePairingStripsDestinations(t *testing.T) {
	s := setState(t)
	p0, p1 := s.Pairings[0].ID, s.Pairings[1].ID
	s.PendingInvites = nil // populate's invite replaces pairing 0
	s.Sets = []BackupSet{testSet(1, "A", p0, p1), testSet(2, "B", p0)}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	// Removing the pairing without stripping leaves a dangling destination.
	bad := s.Clone()
	bad.Pairings = bad.Pairings[1:]
	if bad.Validate() == nil {
		t.Fatal("a destination naming no pairing was accepted")
	}
	if !s.RemovePairing(p0) || s.RemovePairing(p0) {
		t.Fatal("RemovePairing result")
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("after RemovePairing: %v", err)
	}
	if len(s.Pairings) != 1 || len(s.Sets[0].Destinations) != 1 || s.Sets[0].Destinations[0].PairingID != p1 ||
		len(s.Sets[1].Destinations) != 0 {
		t.Errorf("pairings %d, sets %+v", len(s.Pairings), s.Sets)
	}
}

// TestCloneSets: Clone deep-copies the sets' slices.
func TestCloneSets(t *testing.T) {
	s := setState(t)
	s.Sets = []BackupSet{testSet(1, "A", s.Pairings[0].ID)}
	s.Sets[0].Excludes = []string{"*.tmp"}
	c := s.Clone()
	c.Sets[0].Sources[0] = "/changed"
	c.Sets[0].Excludes[0] = "changed"
	c.Sets[0].Destinations[0].PairingID = "changed"
	c.Sets[0].Label = "changed"
	if s.Sets[0].Sources[0] == "/changed" || s.Sets[0].Excludes[0] == "changed" ||
		s.Sets[0].Destinations[0].PairingID == "changed" || s.Sets[0].Label == "changed" {
		t.Error("Clone shares set data")
	}
}

// TestSetsRoundTrip: sets and the recovery record survive a write and a
// read, with omitted zero times, and the on-disk names of contracts
// §19.3.1.
func TestSetsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir)
	var want *State
	if err := st.Update(func(s *State) error {
		populate(t, s)
		b := testSet(5, "All", "")
		b.Destinations, b.AllFriends, b.AllFriendsSince, b.Paused = nil, true, b.CreatedAt.Add(time.Hour), true
		s.Sets = append(s.Sets, b)
		s.Recovery.SheetConfirmedAt = time.Date(2026, 12, 4, 10, 3, 0, 0, time.UTC)
		want = s.Clone()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := mustOpen(t, dir).Get()
	if !reflect.DeepEqual(got.Sets, want.Sets) || !reflect.DeepEqual(got.Recovery, want.Recovery) {
		t.Fatalf("round trip differs:\n got %+v %+v\nwant %+v %+v", got.Sets, got.Recovery, want.Sets, want.Recovery)
	}
	raw, _ := os.ReadFile(st.Path())
	for _, name := range []string{`"recovery": {`, `"household_key": `, `"sheet_shown_at": `, `"sheet_confirmed_at": `,
		`"sets": [`, `"label": "Photos"`, `"sources": [`, `"excludes": [`, `"destinations": [`, `"pairing_id": `, `"added_at": `,
		`"all_friends": true`, `"all_friends_since": `, `"schedule": {`, `"interval_s": 86400`, `"at": "03:17"`, `"jitter_s": 1800`,
		`"retention": {`, `"keep_daily": 7`, `"keep_weekly": 4`, `"keep_monthly": 12`, `"keep_yearly": 3`, `"paused": true`,
		`"excludes": []`, `"destinations": []`} {
		if !bytes.Contains(raw, []byte(name)) {
			t.Errorf("state.json lacks %s", name)
		}
	}
	// A set without all_friends has no all_friends_since key.
	if bytes.Count(raw, []byte(`"all_friends_since"`)) != 1 {
		t.Error("all_friends_since written for a set without all_friends")
	}
}

// TestValidSetLabelAgreesWithPairing: state's copy of the display-name
// rule agrees with pairing.ValidDisplayName on a table of inputs.
func TestValidSetLabelAgreesWithPairing(t *testing.T) {
	inputs := []string{
		"", " ", "Photos", "  Photos  ", "Fotos de família", "写真", "a\tb", "a\nb", "a\x00b", "a‮b", "a⁦b",
		"a b", "a؜b", "a‎b", "\xff", strings.Repeat("x", 64), strings.Repeat("x", 65),
		strings.Repeat("é", 64), strings.Repeat("é", 65), "a\u0085b", "a\u007fb", "😀 backups", " x ",
	}
	for _, in := range inputs {
		if a, b := ValidSetLabel(in), pairing.ValidDisplayName(in); a != b {
			t.Errorf("%q: ValidSetLabel %v, ValidDisplayName %v", in, a, b)
		}
	}
}
