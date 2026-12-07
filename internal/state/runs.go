package state

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// What M5b slice 2 adds to schema v3 (contracts §19.3.1: v3 grows
// additively until M5b is released). Every field is optional with a zero
// default, so a v3 file written by slice 1 loads unchanged.
//
//   - sets[].run: the restic runner's record of a set (§19.9), its mirror
//     record per friend (§19.10) and its own alerts (backup_old,
//     local_corrupt), which belong to no pairing;
//   - pairings[].health.scrub: the last scrub pass over the partner's area
//     on this box (§19.11).

// Limits of the slice 2 records.
const (
	// MaxRunError bounds a stored restic error message (bytes).
	MaxRunError = 2000
	// MaxSetAlerts bounds a set's own active alerts (two conditions
	// today).
	MaxSetAlerts = 8
	// MaxScrubRecords bounds a pairing's scrub records: one per
	// repository of its area (default and at most MaxSetsPerFriendCeiling
	// sets, contracts §23.5.5).
	MaxScrubRecords = 1 + MaxSetsPerFriendCeiling
	// MaxScrubCorruptObjectsPerPairing bounds the damaged object names kept
	// in all of a pairing's scrub records together (contracts §23.5.5);
	// beyond it scrub keeps counts only.
	MaxScrubCorruptObjectsPerPairing = 1024
)

// SetRun is what the runner and the mirror remember about a set across
// restarts. Live state (running now, the next slot, a round in progress)
// is in memory only.
type SetRun struct {
	LastRunAt     time.Time // when the last backup attempt started
	LastSuccessAt time.Time // when the last successful backup ended
	LastError     string    // restic's message of the last failed attempt; "" after a success
	Snapshots     int       // snapshots in the local repository after the last run
	SizeBytes     uint64    // the local repository's size on disk after the last run
	// LastPruneAt is when the last successful forget --prune ended, and
	// LastCheckAt and LastReadCheckAt the last successful restic check
	// and check --read-data-subset.
	LastPruneAt     time.Time
	LastCheckAt     time.Time
	LastReadCheckAt time.Time
	// LocalCorrupt is how many local files the last mirror round found
	// damaged (their content does not match their name); LocalCorruptAt
	// when that round ran (zero if none ever did).
	LocalCorrupt   int
	LocalCorruptAt time.Time
	// Warning is set by a backup that succeeded but left something out:
	// files restic could not read (exit code 3) or sources that did not
	// exist (restic skips them and exits 0). MissingSources lists the
	// latter (they raise the source_missing alert). Both are cleared by
	// the next backup without them.
	Warning        string
	MissingSources []string
	// CheckError and ReadCheckError are restic's message from the last
	// failed check and read check (raising check_failed); each is cleared
	// by the next clean run of the same check.
	CheckError     string
	ReadCheckError string
	// PrunePostponedAt is when the retention was first postponed because
	// a mirror round held the set; zero after it ran.
	PrunePostponedAt time.Time
	// Mirrors is the mirror record per friend, in no particular order;
	// entries name existing pairings (RemovePairing strips them).
	Mirrors []SetMirror
	// ActiveAlerts are the set's own alert conditions that are on
	// (backup_old, local_corrupt; Repository is the set id).
	ActiveAlerts []ActiveAlert
	// Device sets only (schema v8, contracts §24.10): the arrival time on
	// this box's disk of the newest snapshot whose claimed time matches its
	// arrival, and how many snapshots do not match (excluded from
	// retention). Both are refreshed after each session and retention.
	LastSnapshotArrivedAt time.Time
	TimeMismatch          int
}

// SetMirror is a set's mirror record for one friend (contracts §19.10).
type SetMirror struct {
	PairingID string
	// LastMirroredAt is when the last complete round ended: the friend
	// held every local object then.
	LastMirroredAt time.Time
	// NewestSnapshotAt is the local file time of the newest snapshot known
	// to be on the friend, and NewestSnapshot its id.
	NewestSnapshotAt time.Time
	NewestSnapshot   string
	// LastPropagatedAt is when a round last finished deleting on the
	// friend everything a local prune had removed (schema v5, contracts
	// §21.8.3); zero before the first.
	LastPropagatedAt time.Time
}

// Mirror returns a pointer into r to the record for pairingID, adding an
// empty one if there is none.
func (r *SetRun) Mirror(pairingID string) *SetMirror {
	for i := range r.Mirrors {
		if r.Mirrors[i].PairingID == pairingID {
			return &r.Mirrors[i]
		}
	}
	r.Mirrors = append(r.Mirrors, SetMirror{PairingID: pairingID})
	return &r.Mirrors[len(r.Mirrors)-1]
}

// FindMirror returns the record for pairingID, if any.
func (r SetRun) FindMirror(pairingID string) (SetMirror, bool) {
	for _, m := range r.Mirrors {
		if m.PairingID == pairingID {
			return m, true
		}
	}
	return SetMirror{}, false
}

// ScrubRecord is the last scrub pass's result for one repository of a
// partner's area on this box (contracts §19.11).
type ScrubRecord struct {
	Repository string // "default" or a set id
	LastPassAt time.Time
	Checked    int
	Corrupt    int
	// CorruptObjects names damaged objects ("data/<64 hex>"), at most
	// MaxScrubCorruptObjects (schema v5, contracts §21.8.4); fewer than
	// Corrupt when there is more damage than names kept.
	CorruptObjects []string
}

// validate checks a set's run record against the pairings.
func (r SetRun) validate(pairingIDs map[string]bool) error {
	for _, f := range []struct{ name, v string }{
		{"last_error", r.LastError}, {"warning", r.Warning}, {"check_error", r.CheckError}, {"read_check_error", r.ReadCheckError},
	} {
		if len(f.v) > MaxRunError {
			return fmt.Errorf("run: %s is longer than %d bytes", f.name, MaxRunError)
		}
	}
	if len(r.MissingSources) > MaxSetSources {
		return fmt.Errorf("run: more than %d missing sources", MaxSetSources)
	}
	if r.Snapshots < 0 || r.LocalCorrupt < 0 {
		return errors.New("run: negative count")
	}
	seen := map[string]bool{}
	for _, m := range r.Mirrors {
		if !pairingIDs[m.PairingID] {
			return errors.New("run: a mirror record names no pairing")
		}
		if seen[m.PairingID] {
			return errors.New("run: a mirror record is listed twice")
		}
		seen[m.PairingID] = true
		if m.NewestSnapshot != "" && !validObjectID(m.NewestSnapshot) {
			return errors.New("run: a mirror record's newest snapshot is not a snapshot id")
		}
	}
	if len(r.ActiveAlerts) > MaxSetAlerts {
		return fmt.Errorf("run: %d active alerts, at most %d", len(r.ActiveAlerts), MaxSetAlerts)
	}
	keys := map[string]bool{}
	for _, a := range r.ActiveAlerts {
		if a.Condition == "" {
			return errors.New("run: active alert without a condition")
		}
		if keys[a.Condition+"/"+a.Repository] {
			return errors.New("run: duplicate active alert")
		}
		keys[a.Condition+"/"+a.Repository] = true
	}
	return nil
}

// validateScrub checks a pairing's scrub records.
func validateScrub(recs []ScrubRecord) error {
	if len(recs) > MaxScrubRecords {
		return fmt.Errorf("health: %d scrub records, at most %d", len(recs), MaxScrubRecords)
	}
	seen := map[string]bool{}
	names := 0
	for _, r := range recs {
		if names += len(r.CorruptObjects); names > MaxScrubCorruptObjectsPerPairing {
			return fmt.Errorf("health: scrub records list more than %d damaged objects", MaxScrubCorruptObjectsPerPairing)
		}
		if r.Repository == "" || seen[r.Repository] {
			return errors.New("health: a scrub record has no repository, or one listed twice")
		}
		seen[r.Repository] = true
		if r.Checked < 0 || r.Corrupt < 0 || r.Corrupt > r.Checked {
			return errors.New("health: a scrub record has impossible counts")
		}
		if len(r.CorruptObjects) > MaxScrubCorruptObjects || len(r.CorruptObjects) > r.Corrupt {
			return fmt.Errorf("health: a scrub record lists more damaged objects than it counts, or more than %d", MaxScrubCorruptObjects)
		}
		for _, n := range r.CorruptObjects {
			if !ValidObjectName(n) {
				return errors.New("health: a scrub record names a damaged object that is not <type>/<64 hex>")
			}
		}
	}
	return nil
}

// validObjectID: 64 lowercase hex characters (a restic object id).
func validObjectID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// cloneRun deep-copies a run record.
func cloneRun(r SetRun) SetRun {
	r.Mirrors = slices.Clone(r.Mirrors)
	r.MissingSources = slices.Clone(r.MissingSources)
	r.ActiveAlerts = slices.Clone(r.ActiveAlerts)
	return r
}

// ---- On disk

type diskSetRun struct {
	LastRunAt       string            `json:"last_run_at,omitempty"`
	LastSuccessAt   string            `json:"last_success_at,omitempty"`
	LastError       string            `json:"last_error,omitempty"`
	Snapshots       int               `json:"snapshots"`
	SizeBytes       uint64            `json:"size_bytes"`
	LastPruneAt     string            `json:"last_prune_at,omitempty"`
	LastCheckAt     string            `json:"last_check_at,omitempty"`
	LastReadCheckAt string            `json:"last_read_check_at,omitempty"`
	LocalCorrupt    int               `json:"local_corrupt,omitempty"`
	LocalCorruptAt  string            `json:"local_corrupt_at,omitempty"`
	Warning         string            `json:"warning,omitempty"`
	MissingSources  []string          `json:"missing_sources,omitempty"`
	CheckError      string            `json:"check_error,omitempty"`
	ReadCheckError  string            `json:"read_check_error,omitempty"`
	PrunePostponed  string            `json:"prune_postponed_at,omitempty"`
	Mirrors         []diskSetMirror   `json:"mirrors"`
	ActiveAlerts    []diskActiveAlert `json:"active_alerts"`
	// Schema v8, device sets only.
	LastSnapshotArrivedAt string `json:"last_snapshot_arrived_at,omitempty"`
	TimeMismatch          int    `json:"time_mismatch,omitempty"`
}

type diskSetMirror struct {
	PairingID        string `json:"pairing_id"`
	LastMirroredAt   string `json:"last_mirrored_at,omitempty"`
	NewestSnapshotAt string `json:"newest_snapshot_mirrored_at,omitempty"`
	NewestSnapshot   string `json:"newest_snapshot_mirrored,omitempty"`
	LastPropagatedAt string `json:"last_propagated_at,omitempty"` // schema v5
}

type diskScrubRecord struct {
	Repository   string `json:"repository"`
	LastPassAt   string `json:"last_pass_at"`
	CheckedFiles int    `json:"checked_files"`
	CorruptFiles int    `json:"corrupt_files"`
	// CorruptObjects: schema v5 (contracts §21.8.4).
	CorruptObjects []string `json:"corrupt_objects,omitempty"`
}

func encodeRun(r SetRun) *diskSetRun {
	d := &diskSetRun{
		LastRunAt: formatOptTime(r.LastRunAt), LastSuccessAt: formatOptTime(r.LastSuccessAt),
		LastError: r.LastError, Snapshots: r.Snapshots, SizeBytes: r.SizeBytes,
		LastPruneAt: formatOptTime(r.LastPruneAt), LastCheckAt: formatOptTime(r.LastCheckAt),
		LastReadCheckAt: formatOptTime(r.LastReadCheckAt),
		LocalCorrupt:    r.LocalCorrupt, LocalCorruptAt: formatOptTime(r.LocalCorruptAt),
		Warning: r.Warning, MissingSources: slices.Clone(r.MissingSources),
		CheckError: r.CheckError, ReadCheckError: r.ReadCheckError,
		PrunePostponed: formatOptTime(r.PrunePostponedAt),
		Mirrors:        []diskSetMirror{}, ActiveAlerts: []diskActiveAlert{},
		LastSnapshotArrivedAt: formatOptTime(r.LastSnapshotArrivedAt), TimeMismatch: r.TimeMismatch,
	}
	for _, m := range r.Mirrors {
		d.Mirrors = append(d.Mirrors, diskSetMirror{
			PairingID: m.PairingID, LastMirroredAt: formatOptTime(m.LastMirroredAt),
			NewestSnapshotAt: formatOptTime(m.NewestSnapshotAt), NewestSnapshot: m.NewestSnapshot,
			LastPropagatedAt: formatOptTime(m.LastPropagatedAt),
		})
	}
	for _, a := range r.ActiveAlerts {
		d.ActiveAlerts = append(d.ActiveAlerts, diskActiveAlert{
			Condition: a.Condition, Repository: a.Repository, Since: formatTime(a.Since), Message: a.Message,
		})
	}
	return d
}

func decodeRun(d *diskSetRun) (SetRun, error) {
	if d == nil {
		return SetRun{}, nil // written by slice 1
	}
	r := SetRun{LastError: d.LastError, Snapshots: d.Snapshots, SizeBytes: d.SizeBytes, LocalCorrupt: d.LocalCorrupt,
		Warning: d.Warning, MissingSources: d.MissingSources, CheckError: d.CheckError, ReadCheckError: d.ReadCheckError,
		TimeMismatch: d.TimeMismatch}
	for _, f := range []struct {
		name string
		in   string
		out  *time.Time
	}{
		{"last_run_at", d.LastRunAt, &r.LastRunAt}, {"last_success_at", d.LastSuccessAt, &r.LastSuccessAt},
		{"last_prune_at", d.LastPruneAt, &r.LastPruneAt}, {"last_check_at", d.LastCheckAt, &r.LastCheckAt},
		{"last_read_check_at", d.LastReadCheckAt, &r.LastReadCheckAt}, {"local_corrupt_at", d.LocalCorruptAt, &r.LocalCorruptAt},
		{"last_snapshot_arrived_at", d.LastSnapshotArrivedAt, &r.LastSnapshotArrivedAt},
		{"prune_postponed_at", d.PrunePostponed, &r.PrunePostponedAt},
	} {
		t, err := parseOptTime(f.in)
		if err != nil {
			return SetRun{}, fmt.Errorf("run: %s: %w", f.name, err)
		}
		*f.out = t
	}
	for i, dm := range d.Mirrors {
		m := SetMirror{PairingID: dm.PairingID, NewestSnapshot: dm.NewestSnapshot}
		var err error
		if m.LastMirroredAt, err = parseOptTime(dm.LastMirroredAt); err != nil {
			return SetRun{}, fmt.Errorf("run: mirror %d: last_mirrored_at: %w", i, err)
		}
		if m.NewestSnapshotAt, err = parseOptTime(dm.NewestSnapshotAt); err != nil {
			return SetRun{}, fmt.Errorf("run: mirror %d: newest_snapshot_mirrored_at: %w", i, err)
		}
		if m.LastPropagatedAt, err = parseOptTime(dm.LastPropagatedAt); err != nil {
			return SetRun{}, fmt.Errorf("run: mirror %d: last_propagated_at: %w", i, err)
		}
		r.Mirrors = append(r.Mirrors, m)
	}
	for i, da := range d.ActiveAlerts {
		a := ActiveAlert{Condition: da.Condition, Repository: da.Repository, Message: da.Message}
		var err error
		if a.Since, err = parseTime(da.Since); err != nil {
			return SetRun{}, fmt.Errorf("run: active alert %d: since: %w", i, err)
		}
		r.ActiveAlerts = append(r.ActiveAlerts, a)
	}
	return r, nil
}

func encodeScrub(recs []ScrubRecord) []diskScrubRecord {
	if len(recs) == 0 {
		return nil
	}
	out := make([]diskScrubRecord, 0, len(recs))
	for _, r := range recs {
		out = append(out, diskScrubRecord{Repository: r.Repository, LastPassAt: formatTime(r.LastPassAt), CheckedFiles: r.Checked, CorruptFiles: r.Corrupt,
			CorruptObjects: slices.Clone(r.CorruptObjects)})
	}
	return out
}

func decodeScrub(d []diskScrubRecord) ([]ScrubRecord, error) {
	var out []ScrubRecord
	for i, dr := range d {
		r := ScrubRecord{Repository: dr.Repository, Checked: dr.CheckedFiles, Corrupt: dr.CorruptFiles}
		if len(dr.CorruptObjects) > 0 {
			r.CorruptObjects = dr.CorruptObjects
		}
		var err error
		if r.LastPassAt, err = parseTime(dr.LastPassAt); err != nil {
			return nil, fmt.Errorf("scrub record %d: last_pass_at: %w", i, err)
		}
		out = append(out, r)
	}
	return out, nil
}
