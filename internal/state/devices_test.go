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

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// TestV7StateFileMigrates: testdata/state-v7-followups.json was written by
// a real bwfd built from ac332e7 (contracts §24.14.3): Box A paired with
// Box B, a household key and a set mirrored to B after a restic backup,
// B's hold for A set to 14 days (pending on A), an alert webhook on
// example.invalid, an SMTP password and a web admin password.
func TestV7StateFileMigrates(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "state-v7-followups.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(fixture, []byte(`"schema_version": 7,`)) {
		t.Fatal("the fixture is not a v7 file")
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

	bak, err := os.ReadFile(path + ".v7.bak")
	if err != nil || !bytes.Equal(bak, fixture) {
		t.Fatalf("backup missing or different: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path + ".v7.bak"); fi.Mode().Perm() != 0o600 {
			t.Error("backup mode")
		}
	}
	if s.Role != RoleBox || len(s.Devices) != 0 || len(s.PendingEnrolments) != 0 || s.DeviceLink != nil || s.Device != nil {
		t.Errorf("v8 defaults: role %q devices %d enrolments %d link %v device %v",
			s.Role, len(s.Devices), len(s.PendingEnrolments), s.DeviceLink, s.Device)
	}
	if s.Settings.LocalEndpoint != "" || s.Settings.DeviceStoreCapBytes != 0 || s.Settings.Alerts.DeviceBackupOldDays != DefaultDeviceBackupOldDays {
		t.Errorf("v8 settings %+v", s.Settings)
	}
	if s.DisplayName != "Box A" || len(s.Pairings) != 1 || s.Pairings[0].PartnerDisplayName != "Box B" {
		t.Fatalf("pairings: %s %d", s.DisplayName, len(s.Pairings))
	}
	p := s.Pairings[0]
	if p.PairSecret.IsZero() || p.Hold.Theirs.Pending == nil || p.Hold.Theirs.Pending.Value.Days != 14 {
		t.Errorf("pairing secrets or hold: %+v", p.Hold)
	}
	if len(s.Sets) != 1 || s.Sets[0].Source != SetSourceBox || s.Sets[0].DeviceID != "" || s.Sets[0].Label != "Documents" {
		t.Fatalf("sets: %+v", s.Sets)
	}
	b := s.Sets[0]
	if b.Run.LastSuccessAt.IsZero() || b.Run.Snapshots != 1 || len(b.Run.Mirrors) != 1 || b.Run.Mirrors[0].NewestSnapshot == "" {
		t.Errorf("set run: %+v", b.Run)
	}
	// Secrets, compared with the input by Reveal.
	rec := before["recovery"].(map[string]any)
	alerts := before["settings"].(map[string]any)["alerts"].(map[string]any)
	smtp := alerts["smtp"].(map[string]any)
	web := before["web_admin"].(map[string]any)
	if s.Recovery.HouseholdKey.Reveal() != rec["household_key"] || s.Recovery.HouseholdKey.IsZero() {
		t.Error("household key differs")
	}
	if s.Settings.Alerts.WebhookURL.Reveal() != alerts["webhook_url"] || !strings.Contains(s.Settings.Alerts.WebhookURL.Reveal(), "example.invalid") {
		t.Error("webhook differs")
	}
	if s.Settings.Alerts.SMTP.Password.Reveal() != smtp["password"] || s.Settings.Alerts.SMTP.Password.IsZero() {
		t.Error("SMTP password differs")
	}
	if s.WebAdmin.PasswordHash.Reveal() != web["password_hash"] || s.WebAdmin.PasswordHash.IsZero() {
		t.Error("web admin hash differs")
	}

	// Written back as v8 and, apart from the v8 additions, unchanged.
	after, _ := os.ReadFile(path)
	var got map[string]any
	if err := json.Unmarshal(after, &got); err != nil {
		t.Fatal(err)
	}
	if got["schema_version"].(float64) != SchemaVersion || got["role"] != "box" {
		t.Fatalf("schema %v role %v", got["schema_version"], got["role"])
	}
	for _, set := range got["sets"].([]any) {
		if set.(map[string]any)["source"] != "box" {
			t.Error("a set's source is not box on disk")
		}
	}
	stripV8(got)
	delete(got, "schema_version")
	delete(before, "schema_version")
	if !reflect.DeepEqual(got, before) {
		a, _ := json.MarshalIndent(before, "", " ")
		c, _ := json.MarshalIndent(got, "", " ")
		t.Errorf("v7 content changed:\n%s\n---\n%s", a, c)
	}

	// A second open makes no new backup.
	mustOpen(t, dir)
	again, _ := os.ReadFile(path)
	bak2, _ := os.ReadFile(path + ".v7.bak")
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
	if !slices.Equal(baks, []string{"state.json.v7.bak"}) {
		t.Errorf("backups %v", baks)
	}
}

func newKey(t *testing.T) tunnel.PublicKey {
	t.Helper()
	k, err := tunnel.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k.PublicKey()
}

func secret(b byte) PairSecret {
	var s PairSecret
	for i := range s {
		s[i] = b + byte(i)
	}
	return s
}

// boxWithDevice returns a valid box state (populate's pairing and set) with
// one enrolled device, its set, and one pending enrolment with a candidate.
func boxWithDevice(t *testing.T) *State {
	t.Helper()
	s, err := newDefaultState(RoleBox)
	if err != nil {
		t.Fatal(err)
	}
	populate(t, s)
	s.Pairings[0].Setup = nil
	ts := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	setID := strings.Repeat("d1", 16)
	devID := strings.Repeat("e1", 16)
	s.Sets = append(s.Sets, BackupSet{
		ID: setID, Label: "Laptop A", Source: SetSourceDevice, DeviceID: devID,
		AllFriends: true, AllFriendsSince: ts,
		Schedule: Schedule{Interval: 24 * time.Hour, At: "03:00"}, Retention: DefaultRetention(), CreatedAt: ts,
		Run: SetRun{LastSnapshotArrivedAt: ts, TimeMismatch: 2},
	})
	s.Devices = []Device{{
		ID: devID, Name: "Laptop A", PublicKey: newKey(t), DeviceSecret: secret(7), Rendezvous: "rv.example.org",
		ProtoVersion: 1, SetID: setID, Software: "bwf/test", OS: "linux", Arch: "amd64",
		CreatedAt: ts, EnrolledAt: ts, LastSeenAt: ts.Add(time.Hour), ConfirmedEndpoint: "192.168.1.20:41820",
		OurBlobCounter: 3, PartnerBlobCounter: 4, BackupOldDays: -1, QuotaBytes: 1 << 30,
		Runs: []DeviceRun{{StartedAt: ts, EndedAt: ts.Add(time.Minute), Kind: DeviceRunBackup, Result: RunResultOK,
			Snapshot: strings.Repeat("ab", 32), FilesNew: 3, BytesAdded: 100}},
	}}
	s.PendingEnrolments = []PendingEnrolment{{
		ID: strings.Repeat("f1", 16), Name: "Laptop B", AllFriends: false, Destinations: []string{s.Pairings[0].ID},
		EnrolRoot: EnrolRoot(secret(9)), ShareA: SecretShare(secret(11)), MessageA: bytes.Repeat([]byte{1}, 60),
		Rendezvous: "rv.example.org", CreatedAt: ts, ExpiresAt: ts.Add(15 * time.Minute),
		Candidate: &EnrolCandidate{PublicKey: newKey(t), DeviceSecret: secret(13), ProtoVersion: 1, Software: "bwf/test",
			OS: "darwin", Arch: "arm64", ReceivedAt: ts.Add(time.Minute)},
	}}
	s.Settings.LocalEndpoint = "192.168.1.10:41820"
	s.Settings.DeviceStoreCapBytes = 5 << 30
	if err := s.Validate(); err != nil {
		t.Fatalf("base invalid: %v", err)
	}
	return s
}

func deviceState(t *testing.T) *State {
	t.Helper()
	s, err := newDefaultState(RoleDevice)
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	s.DeviceLink = &DeviceLink{
		State: LinkActive, BoxPublicKey: newKey(t), BoxName: "Box A", DeviceName: "Laptop A", DeviceSecret: secret(21),
		Rendezvous: "rv.example.org", ProtoVersion: 1, SetID: strings.Repeat("d1", 16), CreatedAt: ts,
		ConfirmedAt: ts, FirstConnectedAt: ts, LastSeenAt: ts, OurBlobCounter: 5, PartnerBlobCounter: 6,
		BoxCandidates:     []BoxCandidate{{Addr: "192.168.1.10:41820", Source: "local"}, {Addr: "box.example.org:41820", Source: "manual"}},
		ConfirmedEndpoint: "192.168.1.10:41820",
	}
	s.Device = &DeviceConfig{
		Sources: []string{"/home/bwf/Documents"}, Excludes: []string{"*.tmp"},
		Schedule: Schedule{Interval: 24 * time.Hour, At: "11:23", Jitter: time.Hour},
		Run:      DeviceRunState{LastRunAt: ts, LastSuccessAt: ts, MissingSources: []string{"/home/bwf/gone"}},
		History: []DeviceHistoryEntry{{ID: strings.Repeat("a1", 16), Kind: HistoryScheduled, StartedAt: ts, EndedAt: ts,
			Result: RunResultWarning, Warning: "1 file unreadable"}},
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("device base invalid: %v", err)
	}
	return s
}

func TestNewStateRole(t *testing.T) {
	st, err := Open(t.TempDir(), Options{Role: RoleDevice})
	if err != nil {
		t.Fatal(err)
	}
	s := st.Get()
	if s.Role != RoleDevice || s.Settings.Web.Listen != DefaultDeviceWebListen {
		t.Fatalf("role %q listen %q", s.Role, s.Settings.Web.Listen)
	}
	box := mustOpen(t, t.TempDir()).Get()
	if box.Role != RoleBox || box.Settings.Web.Listen != "" {
		t.Fatalf("box role %q listen %q", box.Role, box.Settings.Web.Listen)
	}
}

func TestDeviceRoundTripAndSecrets(t *testing.T) {
	for name, build := range map[string]func(*testing.T) *State{"box": boxWithDevice, "device": deviceState} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			st := mustOpen(t, dir)
			want := build(t)
			if err := st.Update(func(s *State) error { *s = *want.Clone(); return nil }); err != nil {
				t.Fatal(err)
			}
			got := mustOpen(t, dir).Get()
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("round trip differs:\n got %+v\nwant %+v", got, want)
			}
			raw, _ := os.ReadFile(st.Path())
			printed := fmt.Sprintf("%v %+v", want, want)
			var logged bytes.Buffer
			slog.New(slog.NewTextHandler(&logged, nil)).Info("x", "s", want)
			js, _ := json.Marshal(want)
			var secrets []string
			for _, d := range want.Devices {
				secrets = append(secrets, d.DeviceSecret.Base64Secret())
			}
			for _, p := range want.PendingEnrolments {
				secrets = append(secrets, p.EnrolRoot.Base64Secret(), p.ShareA.Base64Secret(), p.Candidate.DeviceSecret.Base64Secret())
			}
			if want.DeviceLink != nil {
				secrets = append(secrets, want.DeviceLink.DeviceSecret.Base64Secret())
			}
			for _, sec := range secrets {
				if !bytes.Contains(raw, []byte(sec)) {
					t.Error("a secret is missing from state.json")
				}
				for _, out := range []string{printed, logged.String(), string(js)} {
					if strings.Contains(out, sec) {
						t.Error("a secret was printed")
					}
				}
			}
			// Clone is deep: changing the clone leaves the original.
			c := want.Clone()
			if len(c.Devices) > 0 {
				c.Devices[0].Runs[0].Result = "x"
				c.PendingEnrolments[0].Candidate.OS = "x"
				c.PendingEnrolments[0].Destinations[0] = "x"
				if want.Devices[0].Runs[0].Result == "x" || want.PendingEnrolments[0].Candidate.OS == "x" ||
					want.PendingEnrolments[0].Destinations[0] == "x" {
					t.Error("Clone shares device data")
				}
			}
			if c.DeviceLink != nil {
				c.DeviceLink.BoxCandidates[0].Addr = "x"
				c.Device.Sources[0] = "x"
				c.Device.History[0].Kind = "x"
				if want.DeviceLink.BoxCandidates[0].Addr == "x" || want.Device.Sources[0] == "x" || want.Device.History[0].Kind == "x" {
					t.Error("Clone shares device link data")
				}
			}
		})
	}
}

func TestDeviceValidate(t *testing.T) {
	cases := map[string]func(*State){
		"bad role":                func(s *State) { s.Role = "laptop" },
		"link on a box":           func(s *State) { s.DeviceLink = &DeviceLink{} },
		"device config on a box":  func(s *State) { s.Device = &DeviceConfig{} },
		"duplicate device id":     func(s *State) { s.PendingEnrolments[0].ID = s.Devices[0].ID },
		"device name taken":       func(s *State) { s.PendingEnrolments[0].Name = "LAPTOP A" },
		"device name invalid":     func(s *State) { s.Devices[0].Name = " x" },
		"device key is own":       func(s *State) { s.Devices[0].PublicKey = s.PrivateKey.PublicKey() },
		"device key is partner's": func(s *State) { s.Devices[0].PublicKey = s.Pairings[0].PartnerPublicKey },
		"candidate key is device's": func(s *State) {
			s.PendingEnrolments[0].Candidate.PublicKey = s.Devices[0].PublicKey
		},
		"candidate key is partner's": func(s *State) {
			s.PendingEnrolments[0].Candidate.PublicKey = s.Pairings[0].PartnerPublicKey
		},
		"zero device secret":    func(s *State) { s.Devices[0].DeviceSecret = PairSecret{} },
		"device set missing":    func(s *State) { s.Devices[0].SetID = strings.Repeat("00", 16) },
		"device set other's":    func(s *State) { s.Sets[len(s.Sets)-1].DeviceID = "" },
		"backup_old_days -2":    func(s *State) { s.Devices[0].BackupOldDays = -2 },
		"backup_old_days 366":   func(s *State) { s.Devices[0].BackupOldDays = 366 },
		"too many runs":         func(s *State) { s.Devices[0].Runs = make([]DeviceRun, MaxDeviceRuns+1) },
		"run unknown result":    func(s *State) { s.Devices[0].Runs[0].Result = "expired" },
		"run bad snapshot":      func(s *State) { s.Devices[0].Runs[0].Snapshot = "abc" },
		"counter too large":     func(s *State) { s.Devices[0].OurBlobCounter = 1 << 53 },
		"device set sources":    func(s *State) { s.Sets[len(s.Sets)-1].Sources = []string{"/x"} },
		"device set revoked at": func(s *State) { s.Sets[len(s.Sets)-1].DeviceRevokedAt = time.Now() },
		"box set no sources":    func(s *State) { s.Sets[0].Sources = nil },
		"box set device id":     func(s *State) { s.Sets[0].DeviceID = s.Devices[0].ID },
		"bad set source":        func(s *State) { s.Sets[0].Source = "laptop" },
		"enrolment zero root":   func(s *State) { s.PendingEnrolments[0].EnrolRoot = EnrolRoot{} },
		"enrolment short msg":   func(s *State) { s.PendingEnrolments[0].MessageA = []byte{1} },
		"enrolment expiry":      func(s *State) { s.PendingEnrolments[0].ExpiresAt = s.PendingEnrolments[0].CreatedAt },
		"enrolment dest gone":   func(s *State) { s.PendingEnrolments[0].Destinations = []string{strings.Repeat("99", 16)} },
		"enrolment all+dests":   func(s *State) { s.PendingEnrolments[0].AllFriends = true },
		"enrolment reattach used": func(s *State) {
			s.PendingEnrolments[0].SetID = s.Sets[len(s.Sets)-1].ID
			s.PendingEnrolments[0].Destinations = nil
		},
		"enrolment name is a set label": func(s *State) { s.PendingEnrolments[0].Name = s.Sets[0].Label },
		"too many pending": func(s *State) {
			for range MaxPendingEnrolments {
				s.PendingEnrolments = append(s.PendingEnrolments, s.PendingEnrolments[0])
			}
		},
		"local endpoint name": func(s *State) { s.Settings.LocalEndpoint = "box.lan:41820" },
		"local endpoint port": func(s *State) { s.Settings.LocalEndpoint = "192.168.1.10" },
		"alert days 366":      func(s *State) { s.Settings.Alerts.DeviceBackupOldDays = 366 },
		"alert days negative": func(s *State) { s.Settings.Alerts.DeviceBackupOldDays = -1 },
	}
	for name, mut := range cases {
		s := boxWithDevice(t)
		mut(s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: Validate accepted it", name)
		}
	}
	deviceCases := map[string]func(*State){
		"device with a pairing":    func(s *State) { populate(t, s) },
		"device with a key":        func(s *State) { s.Recovery.HouseholdKey = "x" },
		"device with a retired":    func(s *State) { s.RetiredBlobs = []RetiredBlob{{}} },
		"bad link state":           func(s *State) { s.DeviceLink.State = "paired" },
		"link key is own":          func(s *State) { s.DeviceLink.BoxPublicKey = s.PrivateKey.PublicKey() },
		"link zero secret":         func(s *State) { s.DeviceLink.DeviceSecret = PairSecret{} },
		"active without set":       func(s *State) { s.DeviceLink.SetID = "" },
		"waiting with set":         func(s *State) { s.DeviceLink.State = LinkWaitingBox },
		"confirm without expiry":   func(s *State) { s.DeviceLink.State = LinkConfirmNeeded; s.DeviceLink.SetID = "" },
		"expiry while active":      func(s *State) { s.DeviceLink.ExpiresAt = time.Now() },
		"setup while active":       func(s *State) { s.DeviceLink.Setup = &DeviceSetup{} },
		"too many box candidates":  func(s *State) { s.DeviceLink.BoxCandidates = make([]BoxCandidate, 9) },
		"bad box candidate source": func(s *State) { s.DeviceLink.BoxCandidates[0].Source = "lan" },
		"bad box candidate addr":   func(s *State) { s.DeviceLink.BoxCandidates[0].Addr = "nope" },
		"relative source":          func(s *State) { s.Device.Sources = []string{"docs"} },
		"source twice":             func(s *State) { s.Device.Sources = []string{"/a", "/a"} },
		"bad schedule":             func(s *State) { s.Device.Schedule.Interval = 5 * time.Hour },
		"history kind":             func(s *State) { s.Device.History[0].Kind = "backup" },
		"history too long":         func(s *State) { s.Device.History = make([]DeviceHistoryEntry, MaxDeviceHistory+1) },
	}
	for name, mut := range deviceCases {
		s := deviceState(t)
		mut(s)
		if err := s.Validate(); err == nil {
			t.Errorf("device %s: Validate accepted it", name)
		}
	}
	// Valid variations.
	s := deviceState(t)
	s.DeviceLink.State, s.DeviceLink.SetID = LinkConfirmNeeded, ""
	s.DeviceLink.ExpiresAt = s.DeviceLink.CreatedAt.Add(15 * time.Minute)
	s.DeviceLink.Setup = &DeviceSetup{MessageB: []byte("x")}
	s.Device.Sources = nil // not configured yet
	if err := s.Validate(); err != nil {
		t.Errorf("confirm_needed link: %v", err)
	}
	s = deviceState(t)
	s.DeviceLink.State = LinkRevoked
	if err := s.Validate(); err != nil {
		t.Errorf("revoked link: %v", err)
	}
}

func TestRemoveDeviceAndPairing(t *testing.T) {
	s := boxWithDevice(t)
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	dev := s.Devices[0]
	if !s.RemoveDevice(dev.ID, now) || s.RemoveDevice(dev.ID, now) {
		t.Fatal("RemoveDevice result")
	}
	b, _ := s.BackupSet(dev.SetID)
	if b.DeviceID != "" || !b.DeviceRevokedAt.Equal(now) || !b.IsDeviceSet() {
		t.Fatalf("set after revoke: %+v", b)
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("after RemoveDevice: %v", err)
	}
	// A reattach clears device_revoked_at; set without device is reusable.
	pid := s.Pairings[0].ID
	s.PendingInvites = nil // populate's replace invite names the pairing
	if !s.RemovePairing(pid) {
		t.Fatal("RemovePairing")
	}
	if len(s.PendingEnrolments[0].Destinations) != 0 {
		t.Fatal("RemovePairing left the pairing in a pending enrolment")
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("after RemovePairing: %v", err)
	}
}

func TestConvertToDevice(t *testing.T) {
	s, _ := newDefaultState(RoleBox)
	s.Settings.ManualEndpoint = "box.example.org:41820"
	if !s.ConvertToDevice() || s.Role != RoleDevice || s.Settings.Web.Listen != DefaultDeviceWebListen || s.Settings.ManualEndpoint != "" {
		t.Fatalf("conversion: %+v", s.Settings)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	full := boxWithDevice(t)
	if full.ConvertToDevice() || full.Role != RoleBox {
		t.Fatal("a box with pairings was converted")
	}
	keyOnly, _ := newDefaultState(RoleBox)
	keyOnly.Recovery.HouseholdKey = "k"
	if keyOnly.ConvertToDevice() {
		t.Fatal("a box with a household key was converted")
	}
}

func TestDeviceBackupOldDaysInForce(t *testing.T) {
	s := boxWithDevice(t)
	d := &s.Devices[0]
	for _, c := range []struct{ own, box, want int }{{-1, 7, 0}, {0, 7, 7}, {0, 0, 0}, {3, 7, 3}, {3, 0, 3}} {
		d.BackupOldDays, s.Settings.Alerts.DeviceBackupOldDays = c.own, c.box
		if got := s.DeviceBackupOldDaysInForce(d); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
}

func TestDeviceRunsBounded(t *testing.T) {
	var d Device
	for i := range MaxDeviceRuns + 5 {
		d.AddDeviceRun(DeviceRun{FilesNew: int64(i)})
	}
	if len(d.Runs) != MaxDeviceRuns || d.Runs[0].FilesNew != MaxDeviceRuns+4 {
		t.Fatalf("runs %d first %d", len(d.Runs), d.Runs[0].FilesNew)
	}
	var c DeviceConfig
	for i := range MaxDeviceHistory + 5 {
		c.AddHistory(DeviceHistoryEntry{FilesNew: int64(i)})
	}
	if len(c.History) != MaxDeviceHistory || c.History[0].FilesNew != MaxDeviceHistory+4 {
		t.Fatalf("history %d", len(c.History))
	}
}
