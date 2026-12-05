package state

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestRunAndScrubRoundTrip: the slice 2 records (sets[].run,
// pairings[].health.scrub) survive a save and a load, and a file written
// by slice 1 (without them) still loads (schema v3 grows additively).
func TestRunAndScrubRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir)
	ts := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	var want *State
	if err := st.Update(func(s *State) error {
		populate(t, s)
		s.Pairings[0].Setup = nil
		pid := s.Pairings[0].ID
		b := testSet(5, "Runs", pid)
		b.Run = SetRun{
			LastRunAt: ts, LastSuccessAt: ts.Add(time.Minute), LastError: "", Snapshots: 3, SizeBytes: 12345,
			LastPruneAt: ts, LastCheckAt: ts, LastReadCheckAt: ts, LocalCorrupt: 2, LocalCorruptAt: ts,
			Warning: "restic could not read 1 source file", MissingSources: []string{"/srv/gone"},
			CheckError: "check failed", ReadCheckError: "read check failed", PrunePostponedAt: ts,
			Mirrors:      []SetMirror{{PairingID: pid, LastMirroredAt: ts, NewestSnapshotAt: ts, NewestSnapshot: strings.Repeat("ab", 32)}},
			ActiveAlerts: []ActiveAlert{{Condition: "backup_old", Repository: b.ID, Since: ts, Message: "old"}},
		}
		s.Sets = append(s.Sets, b)
		s.Pairings[0].Health.Scrub = []ScrubRecord{{Repository: "default", LastPassAt: ts, Checked: 10, Corrupt: 1}, {Repository: b.ID, LastPassAt: ts, Checked: 4}}
		want = s.Clone()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := mustOpen(t, dir).Get()
	if !reflect.DeepEqual(got.Sets, want.Sets) || !reflect.DeepEqual(got.Pairings[0].Health.Scrub, want.Pairings[0].Health.Scrub) {
		t.Fatalf("round trip differs:\n got %+v\nwant %+v", got.Sets[0].Run, want.Sets[0].Run)
	}
	raw, _ := os.ReadFile(st.Path())
	for _, k := range []string{`"run": {`, `"last_success_at"`, `"mirrors": [`, `"newest_snapshot_mirrored_at"`, `"scrub": [`, `"checked_files": 10`, `"corrupt_files": 1`,
		`"missing_sources": [`, `"check_error"`, `"read_check_error"`, `"prune_postponed_at"`, `"warning"`} {
		if !bytes.Contains(raw, []byte(k)) {
			t.Errorf("state.json lacks %s", k)
		}
	}

	// The same file as slice 1 wrote it: no run, no scrub.
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	for _, s := range top["sets"].([]any) {
		delete(s.(map[string]any), "run")
	}
	for _, p := range top["pairings"].([]any) {
		delete(p.(map[string]any)["health"].(map[string]any), "scrub")
	}
	old, _ := json.MarshalIndent(top, "", "  ")
	dir2 := t.TempDir()
	if err := os.WriteFile(dir2+"/state.json", old, 0o600); err != nil {
		t.Fatal(err)
	}
	s1 := mustOpen(t, dir2).Get()
	if len(s1.Sets) != len(want.Sets) || s1.Pairings[0].Health.Scrub != nil {
		t.Fatalf("slice 1 file: %+v", s1.Sets)
	}
	for _, b := range s1.Sets {
		if !reflect.DeepEqual(b.Run, SetRun{}) {
			t.Errorf("slice 1 set %s: run %+v", b.Label, b.Run)
		}
	}
}

func TestRunValidate(t *testing.T) {
	ids := map[string]bool{strings.Repeat("a", 32): true}
	ok := SetRun{Mirrors: []SetMirror{{PairingID: strings.Repeat("a", 32)}}}
	if err := ok.validate(ids); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]SetRun{
		"unknown pairing": {Mirrors: []SetMirror{{PairingID: strings.Repeat("b", 32)}}},
		"twice":           {Mirrors: []SetMirror{{PairingID: strings.Repeat("a", 32)}, {PairingID: strings.Repeat("a", 32)}}},
		"bad snapshot":    {Mirrors: []SetMirror{{PairingID: strings.Repeat("a", 32), NewestSnapshot: "x"}}},
		"long error":      {LastError: strings.Repeat("x", MaxRunError+1)},
		"long warning":    {Warning: strings.Repeat("x", MaxRunError+1)},
		"long check":      {CheckError: strings.Repeat("x", MaxRunError+1)},
		"many missing":    {MissingSources: make([]string, MaxSetSources+1)},
		"negative":        {Snapshots: -1},
	} {
		if err := r.validate(ids); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := validateScrub([]ScrubRecord{{Repository: "default", Checked: 1, Corrupt: 2}}); err == nil {
		t.Error("corrupt > checked accepted")
	}
}
