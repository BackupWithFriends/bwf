package state

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Backup sets and the household key (contracts §19.3, schema v3).
//
// A backup set is one restic repository that this box runs, with its
// definition: what to back up (sources, excludes), when (schedule), what
// to keep (retention) and which friends get a copy (destinations, or all
// friends). The label is the user's name for the set; it is local and is
// never sent to a friend in any form (contracts §19.8). Only the set id
// travels.

// Limits of backup sets (contracts §19.3.2).
const (
	// MaxSets is the most box sets (source "box") one box defines. Device
	// sets are bounded by MaxDeviceSets instead (contracts §25.4).
	MaxSets = 64
	// MaxQuotaBytes is the largest storage limit, 2^53-1 bytes (the
	// largest integer a JSON number carries exactly; localapi.MaxQuota is
	// the same). Validate bounds the v9 quotas with it (contracts §25.8).
	MaxQuotaBytes = 1<<53 - 1
	// How many sets one friend accepts is the friend's setting, learned
	// from its report (contracts §23.5.4): the daemon checks it, not
	// Validate. See MaxSetsPerFriendCeiling and LegacySetsPerFriend.
	MaxSetLabelRunes = 64
	MaxSetSources    = 32
	MaxSetExcludes   = 64
	MaxSourceBytes   = 4096
	MaxExcludeBytes  = 1024
	// MaxRetentionKeep bounds each retention count.
	MaxRetentionKeep = 1000
	// MaxScheduleJitter bounds a schedule's random delay.
	MaxScheduleJitter = time.Hour
	// MaxInitializedSeen and MaxActiveAlerts bound a pairing's health
	// record (contracts §23.5.5, §25.4): a pairing has up to 1 +
	// MaxSetsPerFriendCeiling repositories here and 1 + MaxSets +
	// MaxDeviceSets there (every set of this box, box and device sets,
	// can go to every friend; all_friends sets are not capped on the
	// owner's side). The daemon keys health only by repositories it
	// knows, so they are never reached in normal operation.
	MaxInitializedSeen = (1 + MaxSetsPerFriendCeiling) + (1 + MaxSets + MaxDeviceSets)
	MaxActiveAlerts    = TheirDataRepoConditions*(1+MaxSetsPerFriendCeiling) +
		MyDataRepoConditions*(1+MaxSets+MaxDeviceSets) + PairingWideAlerts
	// TheirDataRepoConditions and MyDataRepoConditions count the alert
	// conditions kept per repository (internal/alert; a test recounts
	// them): quota, not_initialized, scrub_corrupt and hold_burst for the
	// partner's data here, and those plus snapshot_old for ours there.
	// PairingWideAlerts is room for the conditions without a repository.
	TheirDataRepoConditions = 4
	MyDataRepoConditions    = 5
	PairingWideAlerts       = 32
)

// Recovery is the household key and the recovery sheet's history
// (contracts §19.2).
type Recovery struct {
	// HouseholdKey is "" until generated, else the standard base64 (with
	// padding) of the 32-byte key. It is a secret: every print shows a
	// placeholder. Use household.ParseKey to read it.
	HouseholdKey     SecretString
	CreatedAt        time.Time // when the key was generated
	SheetShownAt     time.Time // when the sheet was last shown
	SheetConfirmedAt time.Time // when the user last proved holding the sheet
}

// BackupSet is one backup set's definition.
type BackupSet struct {
	ID       string   // 32 lowercase hex, never changed or reused
	Label    string   // local only, never sent to a friend
	Sources  []string // absolute, clean paths on this box
	Excludes []string // restic exclude patterns
	// Destinations are the friends that get a copy; empty when AllFriends.
	Destinations []SetDestination
	// AllFriends sends the set to every pairing, also to future ones.
	AllFriends bool
	// AllFriendsSince is when AllFriends was last turned on; zero unless
	// AllFriends.
	AllFriendsSince time.Time
	Schedule        Schedule
	Retention       Retention
	CreatedAt       time.Time
	Paused          bool
	// Run is the runner's and the mirror's record (slice 2, runs.go).
	Run SetRun

	// Schema v6 (contracts §22.5.6, §22.8). AdoptedAt is when the set was
	// adopted from a friend's copy; FetchNeeded is set at adoption while
	// the box has no local repository for the set (no backup, retention,
	// check, mirror round or propagation until a fetch brings the copy
	// home); FetchedAt and FetchedFrom (a pairing id) record the fetch;
	// MergePending lists the pairings whose copies are not merged into the
	// local repository yet (§22.8.2, precondition P7).
	AdoptedAt    time.Time
	FetchNeeded  bool
	FetchedAt    time.Time
	FetchedFrom  string
	MergePending []string

	// Schema v8 (contracts §24.8.1). Source is SetSourceBox (or "" in a
	// state built in code) or SetSourceDevice; DeviceID names the enrolled
	// device that writes a device set ("" when none: revoked or adopted);
	// DeviceRevokedAt is set when the set's device was revoked.
	Source          string
	DeviceID        string
	DeviceRevokedAt time.Time
}

// SetDestination is one friend a set goes to.
type SetDestination struct {
	PairingID string
	AddedAt   time.Time // when this friend was added to the set
}

// Schedule says when a set's backup runs (contracts §19.9, built by S2).
type Schedule struct {
	// Interval is 1, 2, 3, 4, 6, 8, 12 or 24 hours, or 2 to 7 whole days.
	Interval time.Duration
	// At is "HH:MM", the local time of the first slot of a day.
	At string
	// Jitter is a random delay added to each slot: whole seconds, from 0
	// to MaxScheduleJitter, less than Interval.
	Jitter time.Duration
}

// Retention is a set's restic forget policy (--keep-daily and so on).
// The defaults are provisional (contracts §19.17).
type Retention struct {
	KeepDaily, KeepWeekly, KeepMonthly, KeepYearly int // each 0..1000, at least one > 0
}

// DefaultRetention returns the provisional default retention: 7 daily, 4
// weekly, 12 monthly, 3 yearly snapshots.
func DefaultRetention() Retention {
	return Retention{KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 12, KeepYearly: 3}
}

// BackupSet returns a pointer into s to the set with the given id.
func (s *State) BackupSet(id string) (*BackupSet, bool) {
	for i := range s.Sets {
		if s.Sets[i].ID == id {
			return &s.Sets[i], true
		}
	}
	return nil, false
}

// GoesTo reports whether the set goes to pairing p: never to an unpaired
// pairing (contracts §22.10.2); with AllFriends to every active pairing,
// else to those listed.
func (b *BackupSet) GoesTo(p *Pairing) bool {
	if p == nil || !p.Active() {
		return false
	}
	return b.listsOrAll(p.ID)
}

// listsOrAll is GoesTo without the status check: AllFriends, or listed.
func (b *BackupSet) listsOrAll(pairingID string) bool {
	if b.AllFriends {
		return true
	}
	return slices.ContainsFunc(b.Destinations, func(d SetDestination) bool { return d.PairingID == pairingID })
}

// GoesTo reports whether set b goes to the pairing with the given id
// (BackupSet.GoesTo by id; false for an unknown pairing).
func (s *State) GoesTo(b *BackupSet, pairingID string) bool {
	p, ok := s.Pairing(pairingID)
	return ok && b.GoesTo(p)
}

// SetsFor returns the ids of the sets that go to the pairing with the
// given id (AllFriends, or listed), sorted; none for an unpaired pairing
// (contracts §22.10.2). An id that names no pairing gets the sets that
// would go to a new one (the all_friends sets). It is at most MaxSets +
// MaxDeviceSets long; the friend's own limit is the daemon's check (contracts §23.5.4).
func (s *State) SetsFor(pairingID string) []string {
	if p, ok := s.Pairing(pairingID); ok && !p.Active() {
		return nil
	}
	var out []string
	for i := range s.Sets {
		if s.Sets[i].listsOrAll(pairingID) {
			out = append(out, s.Sets[i].ID)
		}
	}
	slices.Sort(out)
	return out
}

// RemovePairing removes the pairing with the given id and strips it from
// every set's Destinations in the same change. It reports whether the
// pairing existed. Every path that removes a pairing must use it, or
// Validate fails (a destination naming no pairing) and bwfd cannot start.
func (s *State) RemovePairing(id string) bool {
	i := slices.IndexFunc(s.Pairings, func(p Pairing) bool { return p.ID == id })
	if i < 0 {
		return false
	}
	s.Pairings = slices.Delete(s.Pairings, i, i+1)
	for j := range s.Sets {
		s.Sets[j].Destinations = slices.DeleteFunc(s.Sets[j].Destinations,
			func(d SetDestination) bool { return d.PairingID == id })
		s.Sets[j].Run.Mirrors = slices.DeleteFunc(s.Sets[j].Run.Mirrors,
			func(m SetMirror) bool { return m.PairingID == id })
		s.Sets[j].MergePending = slices.DeleteFunc(s.Sets[j].MergePending,
			func(pid string) bool { return pid == id })
	}
	s.SetPurges = slices.DeleteFunc(s.SetPurges, func(sp SetPurge) bool { return sp.PairingID == id })
	for j := range s.PendingEnrolments {
		s.PendingEnrolments[j].Destinations = slices.DeleteFunc(s.PendingEnrolments[j].Destinations,
			func(pid string) bool { return pid == id })
	}
	return true
}

// ValidSetLabel reports whether label is acceptable as a set label: the
// rule of pairing.ValidDisplayName (contracts §4.2), copied because
// internal/state may not import internal/pairing (contracts §0.2; a test
// checks that both agree). After strings.TrimSpace: 1 to 64 code points of
// valid UTF-8, no control characters, no bidirectional controls or line
// separators. Labels are stored trimmed.
func ValidSetLabel(label string) bool {
	label = strings.TrimSpace(label)
	if !utf8.ValidString(label) {
		return false
	}
	n := utf8.RuneCountInString(label)
	if n < 1 || n > MaxSetLabelRunes {
		return false
	}
	for _, r := range label {
		if unicode.IsControl(r) || isBidiOrSeparator(r) {
			return false
		}
	}
	return true
}

// isBidiOrSeparator: the runes that could reorder or break the text
// around a label in a terminal or the web UI (as internal/pairing).
func isBidiOrSeparator(r rune) bool {
	switch {
	case r == '؜', r == '‎', r == '‏', r == ' ', r == ' ':
		return true
	case r >= '‪' && r <= '‮':
		return true
	case r >= '⁦' && r <= '⁩':
		return true
	}
	return false
}

// hasControl reports whether s contains a control character.
func hasControl(s string) bool {
	return strings.ContainsFunc(s, unicode.IsControl)
}

// ValidScheduleInterval reports whether d is an allowed schedule interval:
// 1, 2, 3, 4, 6, 8, 12 or 24 hours (they divide a day), or 2 to 7 whole
// days.
func ValidScheduleInterval(d time.Duration) bool {
	switch d {
	case time.Hour, 2 * time.Hour, 3 * time.Hour, 4 * time.Hour, 6 * time.Hour,
		8 * time.Hour, 12 * time.Hour, 24 * time.Hour:
		return true
	}
	return d%(24*time.Hour) == 0 && d >= 2*24*time.Hour && d <= 7*24*time.Hour
}

// ValidScheduleAt reports whether s is "HH:MM" with HH 00..23 and MM
// 00..59.
func ValidScheduleAt(s string) bool {
	if len(s) != 5 || s[2] != ':' {
		return false
	}
	for _, i := range []int{0, 1, 3, 4} {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	h := int(s[0]-'0')*10 + int(s[1]-'0')
	m := int(s[3]-'0')*10 + int(s[4]-'0')
	return h <= 23 && m <= 59
}

// Validate checks a schedule's ranges.
func (sc Schedule) Validate() error {
	switch {
	case !ValidScheduleInterval(sc.Interval):
		return errors.New("interval must be 1, 2, 3, 4, 6, 8, 12 or 24 hours, or 2 to 7 whole days")
	case !ValidScheduleAt(sc.At):
		return errors.New("at must be a time of day as HH:MM")
	case sc.Jitter < 0 || sc.Jitter > MaxScheduleJitter || sc.Jitter%time.Second != 0:
		return errors.New("jitter must be whole seconds from 0 to 1 hour")
	case sc.Jitter >= sc.Interval:
		return errors.New("jitter must be less than the interval")
	}
	return nil
}

// ValidateDevice checks a device's schedule (contracts §25.5): as
// Validate, except that the jitter, which is the device's backup window
// (each run starts at a time within [slot, slot+jitter)), may be up to
// MaxDeviceWindow instead of MaxScheduleJitter. It is still whole seconds
// and less than the interval.
func (sc Schedule) ValidateDevice() error {
	if sc.Jitter < 0 || sc.Jitter > MaxDeviceWindow || sc.Jitter%time.Second != 0 {
		return errors.New("the backup window must be whole seconds from 0 to 12 hours")
	}
	rest := sc
	rest.Jitter = 0
	if err := rest.Validate(); err != nil {
		return err
	}
	if sc.Jitter >= sc.Interval {
		return errors.New("the backup window must be shorter than the interval")
	}
	return nil
}

// Validate checks a retention policy's ranges.
func (r Retention) Validate() error {
	for _, n := range []int{r.KeepDaily, r.KeepWeekly, r.KeepMonthly, r.KeepYearly} {
		if n < 0 || n > MaxRetentionKeep {
			return fmt.Errorf("each keep count must be from 0 to %d", MaxRetentionKeep)
		}
	}
	if r.KeepDaily+r.KeepWeekly+r.KeepMonthly+r.KeepYearly == 0 {
		return errors.New("at least one keep count must be more than 0")
	}
	return nil
}

// ValidateSource checks one source path's form (not its existence: a box
// must start with a disk unmounted). The error names the problem, not the
// path.
func ValidateSource(p string) error {
	switch {
	case p == "":
		return errors.New("a source is empty")
	case len(p) > MaxSourceBytes:
		return fmt.Errorf("a source is longer than %d bytes", MaxSourceBytes)
	case !utf8.ValidString(p):
		return errors.New("a source is not valid UTF-8")
	case hasControl(p):
		return errors.New("a source contains a control character")
	case !filepath.IsAbs(p):
		return errors.New("a source must be an absolute path")
	case filepath.Clean(p) != p:
		return errors.New("a source must be a clean path (no trailing slash, no . or .. parts)")
	}
	return nil
}

// ValidateExclude checks one exclude pattern.
func ValidateExclude(x string) error {
	switch {
	case x == "":
		return errors.New("an exclude pattern is empty")
	case len(x) > MaxExcludeBytes:
		return fmt.Errorf("an exclude pattern is longer than %d bytes", MaxExcludeBytes)
	case !utf8.ValidString(x):
		return errors.New("an exclude pattern is not valid UTF-8")
	case hasControl(x):
		return errors.New("an exclude pattern contains a control character")
	}
	return nil
}

// validateRecovery checks the recovery record. Its errors never contain
// the key.
func (r Recovery) validate() error {
	if r.HouseholdKey.IsZero() {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(r.HouseholdKey.Reveal())
	if err != nil || len(b) != 32 {
		return errors.New("state: recovery.household_key must be 32 bytes of standard base64")
	}
	return nil
}

// validateSets checks the sets against the pairings (contracts §19.3.2).
// Errors name a set by its index and field; a label may appear (it is
// local), never a secret.
func (s *State) validateSets(pairingIDs map[string]bool) error {
	if len(s.Sets) > 0 && s.Recovery.HouseholdKey.IsZero() {
		return errors.New("state: backup sets exist but there is no household key")
	}
	if boxSets, deviceSets := s.CountSets(); boxSets > MaxSets {
		return fmt.Errorf("state: %d backup sets, at most %d", boxSets, MaxSets)
	} else if deviceSets > MaxDeviceSets {
		return fmt.Errorf("state: %d device sets, at most %d", deviceSets, MaxDeviceSets)
	}
	ids := map[string]bool{}
	var labels []string
	for i := range s.Sets {
		b := &s.Sets[i]
		fail := func(format string, args ...any) error {
			return fmt.Errorf("state: backup set %d: "+format, append([]any{i}, args...)...)
		}
		if !validID(b.ID) {
			return fail("id must be 32 lowercase hex characters")
		}
		if ids[b.ID] {
			return fail("duplicate id")
		}
		ids[b.ID] = true
		if !ValidSetLabel(b.Label) || strings.TrimSpace(b.Label) != b.Label {
			return fail("invalid label")
		}
		if slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(l, b.Label) }) {
			return fail("label %q is used by another set", b.Label)
		}
		labels = append(labels, b.Label)
		if err := s.validateSetDevice(b); err != nil {
			return fail("%v", err)
		}
		for j, p := range b.Sources {
			if err := ValidateSource(p); err != nil {
				return fail("sources: %v", err)
			}
			if slices.Contains(b.Sources[:j], p) {
				return fail("sources: a path is listed twice")
			}
		}
		if len(b.Excludes) > MaxSetExcludes {
			return fail("excludes: at most %d patterns", MaxSetExcludes)
		}
		for _, x := range b.Excludes {
			if err := ValidateExclude(x); err != nil {
				return fail("excludes: %v", err)
			}
		}
		if b.AllFriends {
			if len(b.Destinations) > 0 {
				return fail("destinations must be empty when all_friends is set")
			}
			if b.AllFriendsSince.IsZero() {
				return fail("all_friends_since is not set")
			}
		} else if !b.AllFriendsSince.IsZero() {
			return fail("all_friends_since is set without all_friends")
		}
		seen := map[string]bool{}
		for _, d := range b.Destinations {
			if !pairingIDs[d.PairingID] {
				return fail("a destination names no pairing")
			}
			if !s.PairingActive(d.PairingID) {
				return fail("a destination names an unpaired pairing")
			}
			if seen[d.PairingID] {
				return fail("a destination is listed twice")
			}
			seen[d.PairingID] = true
			if d.AddedAt.IsZero() {
				return fail("a destination has no added_at")
			}
		}
		if err := b.Schedule.Validate(); err != nil {
			return fail("schedule: %v", err)
		}
		if err := b.Retention.Validate(); err != nil {
			return fail("retention: %v", err)
		}
		if b.CreatedAt.IsZero() {
			return fail("created_at is not set")
		}
		if err := b.Run.validate(pairingIDs); err != nil {
			return fail("%v", err)
		}
		if err := b.validateSetLifecycle(pairingIDs); err != nil {
			return fail("%v", err)
		}
	}
	// No per-friend cap here (contracts §23.5.4): it depends on the
	// friend's report, which Validate cannot see; the daemon checks it on
	// set create, edit and adopt. Box sets are bounded by MaxSets, device
	// sets by MaxDeviceSets (contracts §25.4).
	return nil
}

// CountSets returns how many box sets and how many device sets s defines
// (contracts §25.4: MaxSets bounds the first, MaxDeviceSets the second).
func (s *State) CountSets() (boxSets, deviceSets int) {
	for i := range s.Sets {
		if s.Sets[i].IsDeviceSet() {
			deviceSets++
		} else {
			boxSets++
		}
	}
	return boxSets, deviceSets
}

// cloneSets deep-copies sets and their slices.
func cloneSets(sets []BackupSet) []BackupSet {
	out := slices.Clone(sets)
	for i := range out {
		out[i].Sources = slices.Clone(out[i].Sources)
		out[i].Excludes = slices.Clone(out[i].Excludes)
		out[i].Destinations = slices.Clone(out[i].Destinations)
		out[i].Run = cloneRun(out[i].Run)
		out[i].MergePending = slices.Clone(out[i].MergePending)
	}
	return out
}
