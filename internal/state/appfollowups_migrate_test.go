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
)

// TestV8StateFileMigrates: testdata/state-v8-laptop.json (box A, with a
// device, its set going to every friend and a pending enrolment),
// state-v8-laptop-friend.json (box B, holding A's data) and
// state-v8-device.json (the device, whose v8 web.listen is ":8420") were
// written by real bwfds built from 2a0ac02 (contracts §25.8), in a
// private network namespace with neutral names. Each loads as v10 with
// the stated defaults (v10: the pending enrolment is dropped), keeps .v8.bak byte for byte, keeps every v8 field, and
// a second open changes nothing.
func TestV8StateFileMigrates(t *testing.T) {
	for _, name := range []string{"state-v8-laptop.json", "state-v8-laptop-friend.json", "state-v8-device.json"} {
		t.Run(name, func(t *testing.T) {
			fixture, err := os.ReadFile(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(fixture, []byte(`"schema_version": 8,`)) {
				t.Fatal("the fixture is not a v8 file")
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
			bak, err := os.ReadFile(path + ".v8.bak")
			if err != nil || !bytes.Equal(bak, fixture) {
				t.Fatalf("backup missing or different: %v", err)
			}
			if runtime.GOOS != "windows" {
				if fi, _ := os.Stat(path + ".v8.bak"); fi.Mode().Perm() != 0o600 {
					t.Error("backup mode")
				}
			}
			if s.Settings.DeviceDefaultQuotaBytes != 0 {
				t.Errorf("device_default_quota_bytes %d", s.Settings.DeviceDefaultQuotaBytes)
			}
			for _, p := range s.Pairings {
				if !p.Hold.FirstDataAt.IsZero() {
					t.Errorf("the migration set first_data_at for %s", p.PartnerDisplayName)
				}
			}
			switch name {
			case "state-v8-laptop.json":
				// v10 drops the pending enrolment (an old-format code).
				if s.Role != RoleBox || len(s.Devices) != 1 || len(s.PendingEnrolments) != 0 || len(s.Pairings) != 1 {
					t.Fatalf("box A: role %s, %d devices, %d enrolments, %d pairings", s.Role, len(s.Devices), len(s.PendingEnrolments), len(s.Pairings))
				}
				dv := s.Devices[0]
				b, ok := s.BackupSet(dv.SetID)
				if !ok || !b.AllFriends || b.Source != SetSourceDevice || dv.Name != "Laptop A" || dv.QuotaBytes != 0 {
					t.Errorf("the v8 device set keeps every friend: %+v %+v", dv, b)
				}
				if !dv.JoinNoticeDismissedAt.Equal(dv.EnrolledAt) {
					t.Errorf("a v8 device's join notice is not dismissed: %v", dv.JoinNoticeDismissedAt)
				}
				if box, devs := s.CountSets(); box != 1 || devs != 1 {
					t.Errorf("CountSets = %d, %d", box, devs)
				}
			case "state-v8-laptop-friend.json":
				if s.Role != RoleBox || len(s.Pairings) != 1 || s.Pairings[0].PartnerDisplayName != "Box A" {
					t.Fatalf("box B: %+v", s.Pairings)
				}
			case "state-v8-device.json":
				if s.Role != RoleDevice || s.DeviceLink == nil || s.DeviceLink.DeviceName != "Laptop A" || s.Device == nil {
					t.Fatalf("device: role %s link %+v", s.Role, s.DeviceLink)
				}
				if s.Settings.Web.Listen != DefaultDeviceWebListen {
					t.Errorf("a v8 device's web.listen \":8420\" became %q, want %q", s.Settings.Web.Listen, DefaultDeviceWebListen)
				}
				if s.Device.Schedule.Jitter <= 0 || s.Device.Schedule.ValidateDevice() != nil {
					t.Errorf("device schedule %+v", s.Device.Schedule)
				}
			}

			// Written back as v9 and, apart from the v9 additions (and a
			// device's listen address), unchanged.
			after, _ := os.ReadFile(path)
			var got map[string]any
			if err := json.Unmarshal(after, &got); err != nil {
				t.Fatal(err)
			}
			if got["schema_version"].(float64) != SchemaVersion {
				t.Fatalf("schema %v", got["schema_version"])
			}
			if _, ok := got["settings"].(map[string]any)["device_default_quota_bytes"]; !ok {
				t.Error("device_default_quota_bytes not written")
			}
			stripV9(got)
			stripV10(got)
			if _, ok := before["pending_enrolments"]; ok {
				before["pending_enrolments"] = []any{}
			}
			delete(got, "schema_version")
			delete(before, "schema_version")
			if name == "state-v8-device.json" {
				before["settings"].(map[string]any)["web"].(map[string]any)["listen"] = DefaultDeviceWebListen
			}
			if !reflect.DeepEqual(got, before) {
				a, _ := json.MarshalIndent(before, "", " ")
				c, _ := json.MarshalIndent(got, "", " ")
				t.Errorf("v8 content changed:\n%s\n---\n%s", a, c)
			}

			// A second open makes no new backup.
			mustOpen(t, dir)
			again, _ := os.ReadFile(path)
			bak2, _ := os.ReadFile(path + ".v8.bak")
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
			if !slices.Equal(baks, []string{"state.json.v8.bak"}) {
				t.Errorf("backups %v", baks)
			}
		})
	}
}
