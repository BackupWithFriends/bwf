package state

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestPeek(t *testing.T) {
	dir := t.TempDir()
	if _, err := Peek(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no file: %v", err)
	}
	box := `{"schema_version":9,"future_key":{"x":1},"pairings":[{"id":"a"},{"id":"b"}],
"pending_invites":[{}],"sets":[{"source":"box"},{"source":""},{"source":"device"}],
"devices":[{},{}],"pending_enrolments":[{}],"recovery":{"household_key":"abc"},"role":"box"}`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(box), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Peek(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := Summary{Role: "box", Friends: 2, PendingInvites: 1, BoxSets: 2, DeviceSets: 1, Devices: 2, PendingEnrolments: 1, HouseholdKey: true}
	if got != want {
		t.Errorf("server: %+v, want %+v", got, want)
	}
	dev := `{"role":"device","device_link":{"box_name":"Home","state":"active"},"recovery":{"household_key":""}}`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(dev), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ = Peek(dir)
	if got.Role != "device" || got.BoxName != "Home" || got.LinkState != "active" || got.HouseholdKey {
		t.Errorf("client: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ = Peek(dir); got.Role != "box" {
		t.Errorf("empty role read as %q", got.Role)
	}
	st := &State{Pairings: make([]Pairing, 3), Sets: []BackupSet{{Source: SetSourceDevice}, {}}, DeviceLink: &DeviceLink{BoxName: "Home", State: "active"}}
	fs := Summary{}.FromState(st)
	if fs.Friends != 3 || fs.DeviceSets != 1 || fs.BoxSets != 1 || fs.Role != "box" || fs.BoxName != "Home" {
		t.Errorf("FromState: %+v", fs)
	}
}

func TestHolds(t *testing.T) {
	for _, c := range []struct {
		s    Summary
		want string
	}{
		{Summary{}, "nothing"},
		{Summary{Friends: 1}, "1 friend"},
		{Summary{Friends: 2, BoxSets: 3}, "2 friends and 3 backup sets"},
		{Summary{Friends: 2, PendingInvites: 1, BoxSets: 3, DeviceSets: 1, Devices: 2, PendingEnrolments: 1, HouseholdKey: true},
			"2 friends, 1 pending invite, 3 backup sets, 1 client's backups, 2 clients, 1 client being added and the household key"},
		{Summary{DeviceSets: 2}, "2 clients' backups"},
	} {
		if got := c.s.Holds(); got != c.want {
			t.Errorf("Holds(%+v) = %q, want %q", c.s, got, c.want)
		}
	}
}
