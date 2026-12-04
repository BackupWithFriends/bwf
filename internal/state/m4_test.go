package state

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestM3StateFileLoadsUnchanged: M4 (storage and forwarders) uses the
// schema v1 fields forwarder_bind, forwarder_port and quota_offered_bytes
// as they are, so a state file written by an M3 build loads without a
// migration, keeps its forwarder ports and bind, and is not rewritten or
// backed up. testdata/state-v1-m3.json was generated during M4 by the
// state package as it was at the end of M3 (M4 does not change it), so it
// pins the M3 on-disk format; its keys are throwaway test keys.
func TestM3StateFileLoadsUnchanged(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "state-v1-m3.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	st := mustOpen(t, dir)
	s := st.Get()
	if s.Settings.ForwarderBind != "192.168.1.20" {
		t.Errorf("forwarder bind %q", s.Settings.ForwarderBind)
	}
	want := map[string]uint16{
		"9348de7ec2aa4587705fbeb7db57984c": 8431,
		"a22db2dc6f00654fa3190e3a5e57c0d6": 8432,
	}
	if len(s.Pairings) != len(want) {
		t.Fatalf("%d pairings", len(s.Pairings))
	}
	for _, p := range s.Pairings {
		if p.ForwarderPort != want[p.ID] {
			t.Errorf("pairing %s: forwarder port %d, want %d", p.ID, p.ForwarderPort, want[p.ID])
		}
		if p.QuotaOfferedBytes != 500000000000 {
			t.Errorf("pairing %s: quota %d", p.ID, p.QuotaOfferedBytes)
		}
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(after, fixture) {
		t.Error("loading rewrote the file")
	}
	if _, err := os.Stat(path + ".v1.bak"); err == nil {
		t.Error("loading made a migration backup")
	}
	// A write keeps the ports too.
	if err := st.Update(func(s *State) error { s.DisplayName = "renamed"; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, p := range mustOpen(t, dir).Get().Pairings {
		if p.ForwarderPort != want[p.ID] {
			t.Errorf("after a write, pairing %s: port %d", p.ID, p.ForwarderPort)
		}
	}
}

// TestForwarderPortsStable: a pairing's forwarder port is allocated once
// and never changes, across reloads and when other pairings go away; a
// freed port is reused only by a new pairing.
func TestForwarderPortsStable(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir)
	var ids []string
	for range 3 {
		err := st.Update(func(s *State) error {
			populate(t, s) // adds one pairing (and an invite) with NextForwarderPort
			p := &s.Pairings[len(s.Pairings)-1]
			p.Alias, p.Setup = "", nil
			s.PendingInvites = s.PendingInvites[:len(s.PendingInvites)-1]
			ids = append(ids, p.ID)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	ports := func(s *State) map[string]uint16 {
		m := make(map[string]uint16)
		for _, p := range s.Pairings {
			m[p.ID] = p.ForwarderPort
		}
		return m
	}
	got := ports(mustOpen(t, dir).Get())
	if got[ids[0]] != 8431 || got[ids[1]] != 8432 || got[ids[2]] != 8433 {
		t.Fatalf("allocated %v", got)
	}
	if err := st.Update(func(s *State) error {
		s.Pairings = append(s.Pairings[:1], s.Pairings[2:]...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reloaded := mustOpen(t, dir).Get()
	got = ports(reloaded)
	if len(got) != 2 || got[ids[0]] != 8431 || got[ids[2]] != 8433 {
		t.Fatalf("after removing one and reloading: %v", got)
	}
	if n := reloaded.NextForwarderPort(); n != 8432 {
		t.Fatalf("next port %d, want the freed 8432", n)
	}
}
