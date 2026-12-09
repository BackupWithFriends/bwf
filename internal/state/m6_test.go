package state

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

// TestV3StateFileMigrates: a schema v3 file written by a real M5b bwfd
// loads as v4 then, now as v5 (contracts §20.12, §21.9). testdata/state-v3-m5b.json was made by
// building bwfd, bwf and bwf-rendezvous from commit f800b4e in a temporary
// git worktree, running a loopback rendezvous and two daemons
// (BWF_TEST_FAST_TIMERS=1, manual endpoints on the host's LAN address),
// pairing them with "bwf invite"/"bwf accept" (2 GB each way), creating
// the set "Docs" (all friends, which made the household key) on A and
// running two backups with restic 0.18.0 (so run and run.mirrors are
// written), setting an alert webhook and an SMTP password on A (both from
// standard input), then stopping everything and copying A's state.json.
// Its keys are throwaway test keys. The set's source path was later
// replaced by a neutral one (/tmp/bwf-fixture/docs); nothing reads it but
// this test.
func TestV3StateFileMigrates(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "state-v3-m5b.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(fixture, []byte(`"schema_version": 3,`)) {
		t.Fatal("the fixture is not a v3 file")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	st := mustOpen(t, dir)
	s := st.Get()
	ts := func(v string) time.Time {
		t.Helper()
		x, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}

	// Everything M5b stored is unchanged.
	if s.DisplayName != "Box A" || s.Settings.ManualEndpoint != "192.168.0.2:57019" ||
		s.Settings.ForwarderBind != "127.0.0.1" || s.Settings.UDPPort != 41820 {
		t.Errorf("settings %+v, name %q", s.Settings, s.DisplayName)
	}
	a := s.Settings.Alerts
	if a.WebhookURL.Reveal() != "https://hooks.example.test/T000/B000/fixture-webhook-secret" ||
		a.SMTP.Password.Reveal() != "fixture-smtp-password" || a.SMTP.Host != "smtp.example.test" ||
		a.SMTP.Username != "fixture" || a.SMTP.From != "bwf@example.test" || a.SMTP.To != "me@example.test" ||
		a.SMTP.Port != 587 || a.UnreachableAfter != 72*time.Hour || a.SnapshotMaxAge != 7*24*time.Hour || a.QuotaPercent != 90 {
		t.Errorf("alert settings changed: %+v", a)
	}
	if len(s.Pairings) != 1 {
		t.Fatalf("%d pairings", len(s.Pairings))
	}
	p := s.Pairings[0]
	if p.ID != "2f299ac53ee4ccf395cf8ff36af52088" || p.Kind != KindPair || p.Slot != SlotA ||
		p.PartnerDisplayName != "Box B" || p.ForwarderPort != 8431 ||
		p.QuotaOfferedBytes != 2e9 || p.QuotaReceivedBytes != 2e9 ||
		p.PartnerBlobCounter != 1796458880525 || p.OurBlobCounter != 1796458880525 ||
		!p.CreatedAt.Equal(ts("2026-12-05T08:21:20.525024398Z")) ||
		p.PartnerPublicKey.String() != "mZVqqxDWk4GbWRCzEAlJoCX9n+ylqoVj9u4P2ijJHAE=" ||
		!p.Health.LastSeenAt.Equal(ts("2026-12-05T08:21:22.530715548Z")) {
		t.Errorf("pairing changed: %+v", p)
	}
	var raw struct {
		PrivateKey string `json:"private_key"`
		Pairings   []struct {
			PairSecret string `json:"pair_secret"`
		} `json:"pairings"`
		Recovery struct {
			HouseholdKey string `json:"household_key"`
		} `json:"recovery"`
	}
	if err := json.Unmarshal(fixture, &raw); err != nil {
		t.Fatal(err)
	}
	if s.PrivateKey.Base64Secret() != raw.PrivateKey || p.PairSecret.Base64Secret() != raw.Pairings[0].PairSecret {
		t.Error("keys changed")
	}
	if raw.Recovery.HouseholdKey == "" || s.Recovery.HouseholdKey.Reveal() != raw.Recovery.HouseholdKey ||
		!s.Recovery.CreatedAt.Equal(ts("2026-12-05T08:21:29.166675999Z")) {
		t.Error("household key changed")
	}
	// The set, its run and its mirror.
	if len(s.Sets) != 1 {
		t.Fatalf("%d sets", len(s.Sets))
	}
	set := s.Sets[0]
	if set.ID != "345aa069120b072a1427d1982fff4821" || set.Label != "Docs" || !set.AllFriends ||
		len(set.Sources) != 1 || set.Sources[0] != "/tmp/bwf-fixture/docs" ||
		set.Schedule.Interval != 24*time.Hour || set.Schedule.At != "04:04" || set.Schedule.Jitter != 30*time.Minute ||
		set.Retention.KeepDaily != 7 || set.Retention.KeepYearly != 3 {
		t.Errorf("set changed: %+v", set)
	}
	r := set.Run
	if r.Snapshots != 2 || r.SizeBytes != 207332 || !r.LastSuccessAt.Equal(ts("2026-12-05T08:21:52.093235467Z")) ||
		len(r.Mirrors) != 1 || r.Mirrors[0].PairingID != p.ID ||
		r.Mirrors[0].NewestSnapshot != "0fbad26a68f6705109ed915270321444b7e0f3a75da51a0270c29310b2b036fe" ||
		!r.Mirrors[0].LastMirroredAt.Equal(ts("2026-12-05T08:21:52.101325185Z")) {
		t.Errorf("run changed: %+v", r)
	}

	// What v4 adds has the defaults.
	if s.Settings.Web.Listen != "" || len(s.Settings.Web.AllowedHosts) != 0 || !reflect.DeepEqual(s.WebAdmin, WebAdmin{}) {
		t.Errorf("web %+v, admin %+v", s.Settings.Web, s.WebAdmin)
	}

	// The v3 file is kept byte for byte, mode 0600.
	bak := path + ".v3.bak"
	got, err := os.ReadFile(bak)
	if err != nil || !bytes.Equal(got, fixture) {
		t.Fatalf("v3 backup missing or different: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(bak); fi.Mode().Perm() != 0o600 {
			t.Errorf("backup mode %v", fi.Mode().Perm())
		}
	}
	after, _ := os.ReadFile(path)
	for _, want := range []string{`"schema_version": 10,`, `"web": {`, `"allowed_hosts": []`, `"web_admin": {`, `"password_hash": ""`} {
		if !bytes.Contains(after, []byte(want)) {
			t.Errorf("not written back as v6 (no %s)", want)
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
		t.Errorf("data directory holds %d entries, want state.json and its v3 backup", len(ents))
	}
}
