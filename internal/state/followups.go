package state

// Owner follow-ups after M7 (contracts §23), schema v7: the storing box's
// owner removes a friend's data and the friend is told (removal records on
// the storer, the newest partner removal on the friend), the burst alert's
// fixed amounts and week window, the first hold value learned applies at
// once (HoldRecord.Learn), the set limit per friend, and the configurable
// forwarder base port and grace-ending lead.

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Set limit per friend (contracts §23.5.1).
const (
	// DefaultMaxSetsPerFriend is settings.max_sets_per_friend's default:
	// the most set repositories this box accepts per friend ("default" is
	// extra).
	DefaultMaxSetsPerFriend = 64
	// MaxSetsPerFriendCeiling is a copy of storage.MaxSetsCeiling's
	// default (a test compares them): the setting's upper bound.
	MaxSetsPerFriendCeiling = 1024
	// LegacySetsPerFriend is a copy of storage.LegacyMaxSets: what an
	// M5b..M7 box accepts per friend, and the owner's assumption when it
	// knows nothing about a friend (§23.5.4 rule 3).
	LegacySetsPerFriend = 15
)

// Forwarder base port (contracts §23.6.2).
const (
	MinForwarderFirstPort = 1024
)

// Burst alert settings (contracts §23.3.1). 0 turns each off.
const (
	DefaultHoldBurstBytes       = 10 << 30
	MinHoldBurstBytes           = 1 << 20
	MaxHoldBurstBytes           = 1<<53 - 1
	DefaultHoldBurstSnapshots   = 100
	MaxHoldBurstSnapshots       = 1_000_000
	DefaultHoldBurstWeekPercent = 20
)

// Grace-ending lead (contracts §23.6.2), in hold days.
const (
	DefaultGraceEndingLeadDays = 7
	MinGraceEndingLeadDays     = 1
	MaxGraceEndingLeadDays     = 365
)

// Removal records (contracts §23.2.5).
const (
	// MaxRemovalRecords bounds pairings[].removals (newest last).
	MaxRemovalRecords = 8
	// MaxRemovalID is the largest removal id (2^53-1: exact in JSON
	// numbers everywhere).
	MaxRemovalID = 1<<53 - 1
	// RemovalKeepDays: a delivered removal record (storer) is dropped,
	// and a partner removal (friend) stops being shown, this many hold
	// days after it was written or learned. An undelivered record is
	// kept until it is delivered.
	RemovalKeepDays = 30

	// Kinds: held files purged (removal (a)), or the whole area (b, c).
	RemovalHeld = "held"
	RemovalArea = "area"

	// What a removal went past, in this order (Removal.Overrode).
	OverrodeOwnerFreeze  = "owner_freeze"
	OverrodeStorerFreeze = "storer_freeze"
	OverrodeHold         = "hold"
	OverrodeGrace        = "grace"

	// RemovalNotifyUnsupported: the friend's bwf does not know
	// POST /v1/removal (an M7 or older box); the record is not sent
	// again.
	RemovalNotifyUnsupported = "unsupported"
)

// AlertNoticeState is the State of a one-off notice in the alert outbox
// (contracts §23.12): it has no on/off state and is sent exactly once.
const AlertNoticeState = "notice"

// overrodeOrder is the order of Removal.Overrode values.
var overrodeOrder = []string{OverrodeOwnerFreeze, OverrodeStorerFreeze, OverrodeHold, OverrodeGrace}

// ValidOverrode reports whether v is one of the four Overrode values.
func ValidOverrode(v string) bool { return slices.Contains(overrodeOrder, v) }

// ValidRemovalKind reports whether k is RemovalHeld or RemovalArea.
func ValidRemovalKind(k string) bool { return k == RemovalHeld || k == RemovalArea }

// NormalizeOverrode returns the known values of in, each once, in the
// order of contracts §23.2.5 (never nil). Unknown values are dropped.
func NormalizeOverrode(in []string) []string {
	out := []string{}
	for _, v := range overrodeOrder {
		if slices.Contains(in, v) {
			out = append(out, v)
		}
	}
	return out
}

// Removal is one removal by this box's owner of the partner's data here,
// kept so that the partner can be told (storer side, contracts §23.2.5).
type Removal struct {
	ID           int64 // removal_seq when written; strictly increasing
	At           time.Time
	Kind         string // RemovalHeld or RemovalArea
	Files        int64
	Bytes        int64
	Overrode     []string // NormalizeOverrode order
	PairingEnded bool
	// NotifiedAt: the partner answered the push; Notify is "" or
	// RemovalNotifyUnsupported.
	NotifiedAt time.Time
	Notify     string
}

// Undelivered reports whether the record still has to be pushed.
func (r Removal) Undelivered() bool { return r.NotifiedAt.IsZero() && r.Notify == "" }

// PartnerRemoval is the newest removal notice learned from the partner:
// what the partner's owner removed of this box's data there (friend side,
// contracts §23.2.5).
type PartnerRemoval struct {
	ID           int64
	At           time.Time // the partner's clock; display only
	LearnedAt    time.Time // this box's clock
	Kind         string
	Files        int64
	Bytes        int64
	Overrode     []string
	PairingEnded bool
	DismissedAt  time.Time // zero until the user dismisses it
}

// AddRemoval appends a removal record with the next id (RemovalSeq+1) and
// returns it. When the list grows past MaxRemovalRecords the oldest is
// dropped; dropped reports it if it had not been delivered (the caller
// logs it).
func (p *Pairing) AddRemoval(r Removal) (added Removal, dropped *Removal) {
	p.RemovalSeq++
	r.ID = p.RemovalSeq
	r.At = r.At.UTC()
	r.Overrode = NormalizeOverrode(r.Overrode)
	p.Removals = append(p.Removals, r)
	if len(p.Removals) > MaxRemovalRecords {
		old := p.Removals[0]
		p.Removals = slices.Delete(p.Removals, 0, 1)
		if old.Undelivered() {
			dropped = &old
		}
	}
	return r, dropped
}

// ExpireRemovals drops the delivered removal records (told, or marked
// unsupported) written RemovalKeepDays hold days or more before now. A
// record not delivered yet stays however old it is, so that the partner
// is told when its box comes back (contracts §23.2.5); MaxRemovalRecords
// and the pairing's removal bound them. It reports whether anything was
// dropped.
func (p *Pairing) ExpireRemovals(now time.Time, day time.Duration) bool {
	keep := time.Duration(RemovalKeepDays) * day
	n := len(p.Removals)
	p.Removals = slices.DeleteFunc(p.Removals, func(r Removal) bool { return !r.Undelivered() && !now.Before(r.At.Add(keep)) })
	return len(p.Removals) != n
}

// UndeliveredRemoval reports whether a removal record still waits to be
// pushed to the partner.
func (p *Pairing) UndeliveredRemoval() bool {
	return slices.ContainsFunc(p.Removals, Removal.Undelivered)
}

// SetsPerFriend is settings.max_sets_per_friend in force (0 in a state
// built in code means the default).
func (s Settings) SetsPerFriend() int {
	if s.MaxSetsPerFriend == 0 {
		return DefaultMaxSetsPerFriend
	}
	return s.MaxSetsPerFriend
}

// FirstForwarderPort is settings.forwarder_first_port in force (0 means
// the default).
func (s Settings) FirstForwarderPort() uint16 {
	if s.ForwarderFirstPort == 0 {
		return DefaultForwarderFirstPort
	}
	return s.ForwarderFirstPort
}

// GraceLeadDays is alerts.grace_ending_lead_days in force (0 means the
// default).
func (a AlertSettings) GraceLeadDays() int {
	if a.GraceEndingLeadDays == 0 {
		return DefaultGraceEndingLeadDays
	}
	return a.GraceEndingLeadDays
}

// BurstOff reports whether every burst setting is 0, which turns the burst
// alerts off (contracts §23.3.2).
func (a AlertSettings) BurstOff() bool {
	return a.HoldBurstPercent <= 0 && a.HoldBurstBytes <= 0 && a.HoldBurstSnapshots <= 0 && a.HoldBurstWeekPercent <= 0
}

// Learn records a hold value the partner sent (contracts §23.4): the first
// value this box ever learns from the partner (Known false) applies at
// once, whatever it is; every later one goes through Change (C1..C3). It
// is used for Hold.Theirs only. It reports whether the record changed.
func (r *HoldRecord) Learn(v HoldValue, t, approvedAt time.Time, day time.Duration) bool {
	if !r.Known {
		r.Value, r.Since, r.Pending, r.Known = v, t.UTC(), nil, true
		return true
	}
	return r.Change(v, t, approvedAt, day)
}

// NextForwarderPort returns the smallest port >= base that no pairing uses
// and that is not skip (the web UI's TCP port; 0 skips nothing). It
// returns 0 if every port up to 65535 is taken (contracts §23.6.2).
func (s *State) NextForwarderPort(base, skip uint16) uint16 {
	if base == 0 {
		base = DefaultForwarderFirstPort
	}
	used := make(map[uint16]bool, len(s.Pairings)+1)
	for _, p := range s.Pairings {
		used[p.ForwarderPort] = true
	}
	if skip != 0 {
		used[skip] = true
	}
	for port := int(base); port <= 65535; port++ {
		if !used[uint16(port)] {
			return uint16(port)
		}
	}
	return 0
}

// validateFollowupSettings checks the v7 settings' ranges (contracts
// §23.3.1, §23.6.2). 0 means the default for the set limit, the base port
// and the grace lead (a state built in code), and off for the burst
// settings.
func validateFollowupSettings(s Settings) error {
	if n := s.MaxSetsPerFriend; n != 0 && (n < 1 || n > MaxSetsPerFriendCeiling) {
		return fmt.Errorf("state: settings.max_sets_per_friend must be from 1 to %d", MaxSetsPerFriendCeiling)
	}
	if p := s.ForwarderFirstPort; p != 0 && p < MinForwarderFirstPort {
		return fmt.Errorf("state: settings.forwarder_first_port must be from %d to 65535", MinForwarderFirstPort)
	}
	a := s.Alerts
	if b := a.HoldBurstBytes; b != 0 && (b < MinHoldBurstBytes || b > MaxHoldBurstBytes) {
		return fmt.Errorf("state: settings.alerts.hold_burst_bytes must be 0 or from %d to %d", MinHoldBurstBytes, int64(MaxHoldBurstBytes))
	}
	if n := a.HoldBurstSnapshots; n < 0 || n > MaxHoldBurstSnapshots {
		return fmt.Errorf("state: settings.alerts.hold_burst_snapshots must be from 0 to %d", MaxHoldBurstSnapshots)
	}
	if w := a.HoldBurstWeekPercent; w < 0 || w > 100 {
		return errors.New("state: settings.alerts.hold_burst_week_percent must be from 0 to 100")
	}
	if g := a.GraceEndingLeadDays; g != 0 && (g < MinGraceEndingLeadDays || g > MaxGraceEndingLeadDays) {
		return fmt.Errorf("state: settings.alerts.grace_ending_lead_days must be from %d to %d", MinGraceEndingLeadDays, MaxGraceEndingLeadDays)
	}
	return nil
}

// validateOverrode checks a stored overrode list: known values, each at
// most once.
func validateOverrode(vs []string) error {
	seen := map[string]bool{}
	for _, v := range vs {
		if !ValidOverrode(v) || seen[v] {
			return errors.New("overrode holds an unknown or repeated value")
		}
		seen[v] = true
	}
	return nil
}

// validateRemovals checks a pairing's v7 fields (contracts §23.8.2).
func validateRemovals(p Pairing) error {
	if p.PartnerMaxSets < 0 || p.PartnerMaxSets > MaxSetsPerFriendCeiling {
		return fmt.Errorf("partner_max_sets must be from 0 to %d", MaxSetsPerFriendCeiling)
	}
	if p.RemovalSeq < 0 || p.RemovalSeq > MaxRemovalID {
		return errors.New("removal_seq is out of range")
	}
	if len(p.Removals) > MaxRemovalRecords {
		return fmt.Errorf("%d removal records, at most %d", len(p.Removals), MaxRemovalRecords)
	}
	var last int64
	for _, r := range p.Removals {
		if r.ID <= last || r.ID > p.RemovalSeq {
			return errors.New("removal ids must be strictly increasing and at most removal_seq")
		}
		last = r.ID
		if !ValidRemovalKind(r.Kind) {
			return errors.New("a removal record has an unknown kind")
		}
		if err := validateOverrode(r.Overrode); err != nil {
			return fmt.Errorf("a removal record's %v", err)
		}
		if r.Files < 0 || r.Bytes < 0 {
			return errors.New("a removal record has a negative count")
		}
		if r.At.IsZero() {
			return errors.New("a removal record has no time")
		}
		if r.Notify != "" && r.Notify != RemovalNotifyUnsupported {
			return errors.New("a removal record has an unknown notify value")
		}
	}
	if pr := p.PartnerRemoval; pr != nil {
		if pr.ID < 1 || pr.ID > MaxRemovalID {
			return errors.New("partner_removal.id is out of range")
		}
		if !ValidRemovalKind(pr.Kind) {
			return errors.New("partner_removal has an unknown kind")
		}
		if err := validateOverrode(pr.Overrode); err != nil {
			return fmt.Errorf("partner_removal's %v", err)
		}
		if pr.Files < 0 || pr.Bytes < 0 {
			return errors.New("partner_removal has a negative count")
		}
		if pr.LearnedAt.IsZero() {
			return errors.New("partner_removal has no learned_at")
		}
	}
	if u := p.Unpair; u != nil && u.OverrideFreeze && u.ApprovedAt.IsZero() {
		return errors.New("unpair.override_freeze is set without unpair.approved_at")
	}
	return nil
}

// cloneRemovals copies the v7 slices and pointer of a pairing.
func cloneRemovals(p *Pairing) {
	if p.Removals != nil {
		rs := make([]Removal, len(p.Removals))
		for i, r := range p.Removals {
			r.Overrode = slices.Clone(r.Overrode)
			rs[i] = r
		}
		p.Removals = rs
	}
	if p.PartnerRemoval != nil {
		pr := *p.PartnerRemoval
		pr.Overrode = slices.Clone(pr.Overrode)
		p.PartnerRemoval = &pr
	}
}

// Disk forms (schema v7).

type diskRemoval struct {
	ID           int64    `json:"id"`
	At           string   `json:"at"`
	Kind         string   `json:"kind"`
	Files        int64    `json:"files"`
	Bytes        int64    `json:"bytes"`
	Overrode     []string `json:"overrode"`
	PairingEnded bool     `json:"pairing_ended"`
	NotifiedAt   *string  `json:"notified_at"`
	Notify       string   `json:"notify"`
}

type diskPartnerRemoval struct {
	ID           int64    `json:"id"`
	At           string   `json:"at"`
	LearnedAt    string   `json:"learned_at"`
	Kind         string   `json:"kind"`
	Files        int64    `json:"files"`
	Bytes        int64    `json:"bytes"`
	Overrode     []string `json:"overrode"`
	PairingEnded bool     `json:"pairing_ended"`
	DismissedAt  string   `json:"dismissed_at,omitempty"`
}

func encodeRemovals(rs []Removal) []diskRemoval {
	out := []diskRemoval{}
	for _, r := range rs {
		d := diskRemoval{
			ID: r.ID, At: formatTime(r.At), Kind: r.Kind, Files: r.Files, Bytes: r.Bytes,
			Overrode: nonNil(r.Overrode), PairingEnded: r.PairingEnded, Notify: r.Notify,
		}
		if !r.NotifiedAt.IsZero() {
			t := formatTime(r.NotifiedAt)
			d.NotifiedAt = &t
		}
		out = append(out, d)
	}
	return out
}

func decodeRemovals(ds []diskRemoval) ([]Removal, error) {
	var out []Removal
	for i, d := range ds {
		r := Removal{ID: d.ID, Kind: d.Kind, Files: d.Files, Bytes: d.Bytes,
			PairingEnded: d.PairingEnded, Notify: d.Notify}
		if len(d.Overrode) > 0 {
			r.Overrode = d.Overrode
		}
		var err error
		if r.At, err = parseTime(d.At); err != nil {
			return nil, fmt.Errorf("removal %d: at: %w", i, err)
		}
		if d.NotifiedAt != nil {
			if r.NotifiedAt, err = parseTime(*d.NotifiedAt); err != nil {
				return nil, fmt.Errorf("removal %d: notified_at: %w", i, err)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func encodePartnerRemoval(pr *PartnerRemoval) *diskPartnerRemoval {
	if pr == nil {
		return nil
	}
	return &diskPartnerRemoval{
		ID: pr.ID, At: formatTime(pr.At), LearnedAt: formatTime(pr.LearnedAt), Kind: pr.Kind,
		Files: pr.Files, Bytes: pr.Bytes, Overrode: nonNil(pr.Overrode),
		PairingEnded: pr.PairingEnded, DismissedAt: formatOptTime(pr.DismissedAt),
	}
}

func decodePartnerRemoval(d *diskPartnerRemoval) (*PartnerRemoval, error) {
	if d == nil {
		return nil, nil
	}
	pr := &PartnerRemoval{ID: d.ID, Kind: d.Kind, Files: d.Files, Bytes: d.Bytes, PairingEnded: d.PairingEnded}
	if len(d.Overrode) > 0 {
		pr.Overrode = d.Overrode
	}
	var err error
	if pr.At, err = parseTime(d.At); err != nil {
		return nil, fmt.Errorf("at: %w", err)
	}
	if pr.LearnedAt, err = parseTime(d.LearnedAt); err != nil {
		return nil, fmt.Errorf("learned_at: %w", err)
	}
	if pr.DismissedAt, err = parseOptTime(d.DismissedAt); err != nil {
		return nil, fmt.Errorf("dismissed_at: %w", err)
	}
	return pr, nil
}

// migrateV6toV7 adds what the owner follow-ups store (contracts §23.8.3):
// the new settings with their defaults (the burst settings 0 when
// hold_burst_percent is 0: the user had turned burst alerts off), and on
// every pairing partner_max_sets 0, removal_seq 0, removals [] and
// partner_removal null, and override_freeze false in every unpair record.
// Hold records are not touched; nothing else changes.
func migrateV6toV7(doc map[string]json.RawMessage) error {
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(doc["settings"], &settings); err != nil || settings == nil {
		return errors.New("settings is not an object")
	}
	settings["max_sets_per_friend"] = json.RawMessage(fmt.Sprint(DefaultMaxSetsPerFriend))
	settings["forwarder_first_port"] = json.RawMessage(fmt.Sprint(DefaultForwarderFirstPort))
	var alerts map[string]json.RawMessage
	if err := json.Unmarshal(settings["alerts"], &alerts); err != nil || alerts == nil {
		return errors.New("settings.alerts is not an object")
	}
	var pct int
	if err := json.Unmarshal(alerts["hold_burst_percent"], &pct); err != nil {
		return errors.New("settings.alerts.hold_burst_percent is not a number")
	}
	bytes, snaps, week := int64(DefaultHoldBurstBytes), DefaultHoldBurstSnapshots, DefaultHoldBurstWeekPercent
	if pct == 0 {
		bytes, snaps, week = 0, 0, 0
	}
	alerts["hold_burst_bytes"] = json.RawMessage(fmt.Sprint(bytes))
	alerts["hold_burst_snapshots"] = json.RawMessage(fmt.Sprint(snaps))
	alerts["hold_burst_week_percent"] = json.RawMessage(fmt.Sprint(week))
	alerts["grace_ending_lead_days"] = json.RawMessage(fmt.Sprint(DefaultGraceEndingLeadDays))
	var err error
	if settings["alerts"], err = json.Marshal(alerts); err != nil {
		return err
	}
	if doc["settings"], err = json.Marshal(settings); err != nil {
		return err
	}

	var pairings []map[string]json.RawMessage
	if raw, ok := doc["pairings"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &pairings); err != nil {
			return errors.New("pairings is not a list of objects")
		}
	}
	for _, p := range pairings {
		if p == nil {
			return errors.New("a pairing is not an object")
		}
		p["partner_max_sets"] = json.RawMessage(`0`)
		p["removal_seq"] = json.RawMessage(`0`)
		p["removals"] = json.RawMessage(`[]`)
		p["partner_removal"] = json.RawMessage(`null`)
		if raw, ok := p["unpair"]; ok && string(raw) != "null" {
			var u map[string]json.RawMessage
			if err := json.Unmarshal(raw, &u); err != nil || u == nil {
				return errors.New("a pairing's unpair is not an object")
			}
			u["override_freeze"] = json.RawMessage(`false`)
			if p["unpair"], err = json.Marshal(u); err != nil {
				return err
			}
		}
	}
	if pairings != nil {
		if doc["pairings"], err = json.Marshal(pairings); err != nil {
			return err
		}
	}
	return nil
}
