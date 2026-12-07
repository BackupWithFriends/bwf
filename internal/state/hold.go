package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

// Schema v5 (contracts §21.9): the delete hold of every pairing
// (delayed deletion, which replaces the plan's prune window, §21.2), the
// owner's set purges (§21.6.2), the burst alert threshold (§21.7), the
// scrub's damaged object names (§21.8.4) and the mirror's last delete
// propagation (§21.8.3).

// Hold limits and defaults (contracts §21.2, §21.9).
const (
	// DefaultHoldDays is the hold setting of a new pairing, and the value
	// assumed for a partner that has not sent its own yet.
	DefaultHoldDays = 30
	// MinHoldDays and MaxHoldDays bound a numeric hold setting. The
	// maximum is provisional (contracts §21.16 item 15).
	MinHoldDays = 7
	MaxHoldDays = 365
	// DefaultHoldBurstPercent is the burst alert's threshold (§21.7).
	DefaultHoldBurstPercent = 20
	// MaxSetPurgesPerPairing bounds the set purges recorded per friend
	// (contracts §23.5.5: a friend stores at most MaxSetsPerFriendCeiling
	// sets for this box).
	MaxSetPurgesPerPairing = MaxSetsPerFriendCeiling
	// MaxScrubCorruptObjects bounds the damaged object names kept per
	// repository in a scrub record (the control report shows the first
	// 16).
	MaxScrubCorruptObjects = 64
)

// HoldValue is one hold setting: exactly one of Days (MinHoldDays to
// MaxHoldDays) or UntilApproved (contracts §21.2). The zero value is not
// valid.
type HoldValue struct {
	Days          int
	UntilApproved bool
}

// DefaultHold is DefaultHoldDays.
func DefaultHold() HoldValue { return HoldValue{Days: DefaultHoldDays} }

// Valid reports whether v is a hold setting.
func (v HoldValue) Valid() bool {
	if v.UntilApproved {
		return v.Days == 0
	}
	return v.Days >= MinHoldDays && v.Days <= MaxHoldDays
}

// Less reports whether v is a shorter hold than o: every number of days is
// shorter than "until approved", and fewer days are shorter than more.
func (v HoldValue) Less(o HoldValue) bool {
	switch {
	case v.UntilApproved:
		return false
	case o.UntilApproved:
		return true
	}
	return v.Days < o.Days
}

// String is the setting in words, for messages and events.
func (v HoldValue) String() string {
	if v.UntilApproved {
		return "until approved"
	}
	if v.Days == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", v.Days)
}

// Longer returns the longer of two hold settings (the effective hold).
func Longer(a, b HoldValue) HoldValue {
	if a.Less(b) {
		return b
	}
	return a
}

// HoldPending is a shortening that has not taken effect yet. EffectiveAt
// is zero while it waits for an approval on the box that applies it (the
// value in force is "until approved", whose period never runs out).
type HoldPending struct {
	Value       HoldValue
	RecordedAt  time.Time
	EffectiveAt time.Time
}

// HoldRecord is one side's hold setting for a pairing as this box
// applies it (contracts §21.2). Every time in it is this box's own clock.
type HoldRecord struct {
	// Known (the partner's record only): the partner has sent its
	// setting. Until then Value is DefaultHold.
	Known   bool
	Value   HoldValue // in force
	Since   time.Time // when Value took effect here
	Pending *HoldPending
}

// NewHoldRecord is a record in force since t with the default setting.
func NewHoldRecord(t time.Time) HoldRecord {
	return HoldRecord{Value: DefaultHold(), Since: t.UTC()}
}

// Target is the value the record is heading for: the pending value, or
// the value in force. A box sends the target of its own record to its
// partner, never the pending times.
func (r HoldRecord) Target() HoldValue {
	if r.Pending != nil {
		return r.Pending.Value
	}
	return r.Value
}

// Promote applies a pending change that is due at t: its effective time
// has come, or (for one waiting for an approval) this box approved at or
// after the change was recorded. approvedAt is the latest approval on
// this box for the pairing (Hold.ApprovedThrough), zero for never. It
// reports whether the record changed.
func (r *HoldRecord) Promote(t, approvedAt time.Time) bool {
	p := r.Pending
	if p == nil {
		return false
	}
	switch {
	case !p.EffectiveAt.IsZero() && !t.Before(p.EffectiveAt):
		r.Value, r.Since = p.Value, p.EffectiveAt
	case p.EffectiveAt.IsZero() && !approvedAt.IsZero() && !approvedAt.Before(p.RecordedAt):
		r.Value, r.Since = p.Value, approvedAt
	default:
		return false
	}
	r.Pending = nil
	return true
}

// Change records the setting v at t (contracts §21.2): the user changed
// this box's own setting, or the partner sent its own. day is the length
// of one hold day (Timing.HoldDay, 24 h). It reports whether the record
// changed.
//
//   - (C1) v equal to the target changes nothing: a re-send never
//     restarts, extends or shortens a delay.
//   - (C2) v at least as long as the value in force applies at once (and
//     cancels a pending shortening).
//   - (C3) a shorter v waits: until t plus the old period in force, or,
//     when the value in force is "until approved", until the next
//     approval on this box. A newer shortening replaces a pending one and
//     counts its delay again from t.
func (r *HoldRecord) Change(v HoldValue, t, approvedAt time.Time, day time.Duration) bool {
	t = t.UTC()
	promoted := r.Promote(t, approvedAt)
	if v == r.Target() {
		return promoted
	}
	if !v.Less(r.Value) {
		r.Value, r.Since, r.Pending = v, t, nil
		return true
	}
	p := &HoldPending{Value: v, RecordedAt: t}
	if !r.Value.UntilApproved {
		p.EffectiveAt = t.Add(time.Duration(r.Value.Days) * day)
	}
	r.Pending = p
	return true
}

// SetAtOnce records v at t with no delay, whatever its direction, and
// drops a pending change (contracts §25.6.2): used while this box holds
// none of the partner's data. A value equal to the one in force with
// nothing pending changes nothing. It reports whether the record changed.
func (r *HoldRecord) SetAtOnce(v HoldValue, t, approvedAt time.Time) bool {
	promoted := r.Promote(t.UTC(), approvedAt)
	if v == r.Value && r.Pending == nil {
		return promoted
	}
	r.Value, r.Since, r.Pending = v, t.UTC(), nil
	return true
}

// InForce is the value in force at t (after promoting a due change).
func (r HoldRecord) InForce(t, approvedAt time.Time) HoldValue {
	r.Promote(t, approvedAt)
	return r.Value
}

// Hold is a pairing's delete hold (contracts §21.2, §21.5): both sides'
// settings as this box applies them, the freeze flags and the last
// approval. A freeze flag is set while its time is not zero.
type Hold struct {
	// Mine is this box's own setting for the pairing: what it asks the
	// partner to hold for its data there, and the floor it applies to the
	// partner's data here.
	Mine HoldRecord
	// Theirs is the partner's setting as this box learned it.
	Theirs HoldRecord
	// FrozenHereAt: this box's owner froze the partner's data here.
	FrozenHereAt time.Time
	// FrozenByPartnerAt: the partner froze its own data here (pushed).
	FrozenByPartnerAt time.Time
	// FreezeThereAt: this box asks the partner to freeze this box's data
	// there (its wish, pushed to the partner).
	FreezeThereAt time.Time
	// ApprovedThrough is this box's latest approval for the partner's data
	// here: files held at or before it are released.
	ApprovedThrough time.Time
	// FirstDataAt (schema v9, contracts §25.6.1) is when this box's area
	// for the partner first held backup data: a non-empty file under
	// data/, index/ or snapshots/ of any of its repositories, served or
	// held. Zero until then. It is set once and never cleared (deleting
	// the data must not reopen the window of Apply), and it is about this
	// box's area only: the partner's own flag is its business.
	FirstDataAt time.Time
}

// HoldsData reports whether this box's area for the partner has ever held
// backup data (FirstDataAt is set).
func (h Hold) HoldsData() bool { return !h.FirstDataAt.IsZero() }

// Apply records a hold value for one of the pairing's records on this box
// (contracts §25.6.2): rec is &h.Mine (this box's user changed its own
// setting) or &h.Theirs (the partner sent its own). While this box's area
// for the partner has never held data, the value applies at once
// (SetAtOnce), whatever its direction: there is nothing here yet that a
// shorter hold could expose. Once it has, Change's rules C1..C3 apply.
//
// areaEmpty is the caller's knowledge of the disk: true only when the
// area is served and its scan found no data. Unknown (the area is not
// served yet, as during a start before its scan) is not empty: the rule
// fails closed, so a pending shortening of a box updated from v8, whose
// first_data_at the scan has not set yet, is never applied early. It
// reports whether the record changed.
func (h *Hold) Apply(rec *HoldRecord, v HoldValue, t time.Time, day time.Duration, areaEmpty bool) bool {
	if h.ChangesAtOnce(areaEmpty) {
		return rec.SetAtOnce(v, t, h.ApprovedThrough)
	}
	return rec.Change(v, t, h.ApprovedThrough, day)
}

// ChangesAtOnce reports whether a hold change applies at once here
// (contracts §25.6.2): no first data recorded and the area known empty.
func (h Hold) ChangesAtOnce(areaEmpty bool) bool {
	return !h.HoldsData() && areaEmpty
}

// NewHold is the hold of a new pairing at t: both settings the default.
func NewHold(t time.Time) Hold {
	return Hold{Mine: NewHoldRecord(t), Theirs: NewHoldRecord(t)}
}

// Promote applies every due pending change of both records at t and
// reports whether anything changed.
func (h *Hold) Promote(t time.Time) bool {
	a := h.Mine.Promote(t, h.ApprovedThrough)
	b := h.Theirs.Promote(t, h.ApprovedThrough)
	return a || b
}

// Effective is the hold this box applies to the partner's data here at
// t: the longer of both settings in force.
func (h Hold) Effective(t time.Time) HoldValue {
	return Longer(h.Mine.InForce(t, h.ApprovedThrough), h.Theirs.InForce(t, h.ApprovedThrough))
}

// FrozenHere reports whether the partner's data here is frozen, by
// either side.
func (h Hold) FrozenHere() bool { return !h.FrozenHereAt.IsZero() || !h.FrozenByPartnerAt.IsZero() }

// clone deep-copies the pending pointers.
func (h Hold) clone() Hold {
	if p := h.Mine.Pending; p != nil {
		c := *p
		h.Mine.Pending = &c
	}
	if p := h.Theirs.Pending; p != nil {
		c := *p
		h.Theirs.Pending = &c
	}
	return h
}

// validate checks a hold record (contracts §21.9).
func (r HoldRecord) validate(name string, mayBeKnown bool) error {
	if !r.Value.Valid() {
		return fmt.Errorf("hold.%s: invalid value", name)
	}
	if r.Since.IsZero() {
		return fmt.Errorf("hold.%s: since is not set", name)
	}
	if r.Known && !mayBeKnown {
		return fmt.Errorf("hold.%s: known is set on this box's own record", name)
	}
	if p := r.Pending; p != nil {
		switch {
		case !p.Value.Valid():
			return fmt.Errorf("hold.%s: invalid pending value", name)
		case !p.Value.Less(r.Value):
			return fmt.Errorf("hold.%s: a pending value must be shorter than the value in force", name)
		case p.RecordedAt.IsZero():
			return fmt.Errorf("hold.%s: pending recorded_at is not set", name)
		case r.Value.UntilApproved != p.EffectiveAt.IsZero():
			return fmt.Errorf("hold.%s: pending effective_at must be empty exactly when the value in force is until_approved", name)
		case !p.EffectiveAt.IsZero() && !p.EffectiveAt.After(p.RecordedAt):
			return fmt.Errorf("hold.%s: pending effective_at must be after recorded_at", name)
		}
	}
	return nil
}

func (h Hold) validate() error {
	if err := h.Mine.validate("mine", false); err != nil {
		return err
	}
	return h.Theirs.validate("theirs", true)
}

// SetPurge is the owner's record of deleting a set's copy on one friend
// after the set's definition is gone (contracts §21.6.2).
type SetPurge struct {
	SetID     string
	PairingID string
	// RequestedAt is when the purge was asked for; ObjectsGoneAt when a
	// listing on the friend first found no object left (zero before).
	RequestedAt   time.Time
	ObjectsGoneAt time.Time
}

// SetPurge returns a pointer into s to the purge of setID on pairingID.
func (s *State) SetPurge(setID, pairingID string) (*SetPurge, bool) {
	for i := range s.SetPurges {
		if s.SetPurges[i].SetID == setID && s.SetPurges[i].PairingID == pairingID {
			return &s.SetPurges[i], true
		}
	}
	return nil, false
}

// objectNameRE is a damaged object's name in a scrub record: the type and
// the object id, without a fan-out directory.
var objectNameRE = regexp.MustCompile(`^(data|index|keys|snapshots)/[0-9a-f]{64}$`)

// ValidObjectName reports whether s names a restic object as
// "<type>/<64 hex>" (scrub records, contracts §21.8.4).
func ValidObjectName(s string) bool { return objectNameRE.MatchString(s) }

// ValidID reports whether id is a pairing or set id: 32 lowercase hex
// characters.
func ValidID(id string) bool { return validID(id) }

// validateHoldState checks what schema v5 adds outside the pairings.
func (s *State) validateHoldState(pairingIDs map[string]bool) error {
	if p := s.Settings.Alerts.HoldBurstPercent; p < 0 || p > 100 {
		return errors.New("state: settings.alerts.hold_burst_percent must be from 0 to 100")
	}
	seen := map[[2]string]bool{}
	per := map[string]int{}
	for i, sp := range s.SetPurges {
		if !validID(sp.SetID) || !validID(sp.PairingID) {
			return fmt.Errorf("state: set purge %d: ids must be 32 lowercase hex characters", i)
		}
		if !pairingIDs[sp.PairingID] {
			return fmt.Errorf("state: set purge %d: names no pairing", i)
		}
		k := [2]string{sp.SetID, sp.PairingID}
		if seen[k] {
			return fmt.Errorf("state: set purge %d: listed twice", i)
		}
		seen[k] = true
		if per[sp.PairingID]++; per[sp.PairingID] > MaxSetPurgesPerPairing {
			return fmt.Errorf("state: more than %d set purges for one pairing", MaxSetPurgesPerPairing)
		}
		if sp.RequestedAt.IsZero() {
			return fmt.Errorf("state: set purge %d: requested_at is not set", i)
		}
	}
	return nil
}

// ---- On disk

type diskHoldValue struct {
	Days          int  `json:"days,omitempty"`
	UntilApproved bool `json:"until_approved,omitempty"`
}

type diskHoldPending struct {
	Value       diskHoldValue `json:"value"`
	RecordedAt  string        `json:"recorded_at"`
	EffectiveAt *string       `json:"effective_at"` // null: waits for an approval
}

type diskHoldRecord struct {
	Known   *bool            `json:"known,omitempty"` // theirs only
	Value   diskHoldValue    `json:"value"`
	Since   string           `json:"since"`
	Pending *diskHoldPending `json:"pending"`
}

type diskHold struct {
	Mine              diskHoldRecord `json:"mine"`
	Theirs            diskHoldRecord `json:"theirs"`
	FrozenHereAt      string         `json:"frozen_here_at,omitempty"`
	FrozenByPartnerAt string         `json:"frozen_by_partner_at,omitempty"`
	FreezeThereAt     string         `json:"freeze_there_at,omitempty"`
	ApprovedThrough   string         `json:"approved_through,omitempty"`
	FirstDataAt       string         `json:"first_data_at,omitempty"` // v9
}

type diskSetPurge struct {
	SetID         string `json:"set_id"`
	PairingID     string `json:"pairing_id"`
	RequestedAt   string `json:"requested_at"`
	ObjectsGoneAt string `json:"objects_gone_at,omitempty"`
}

func encodeHoldRecord(r HoldRecord, theirs bool) diskHoldRecord {
	d := diskHoldRecord{Value: diskHoldValue(r.Value), Since: formatOptTime(r.Since)}
	if theirs {
		k := r.Known
		d.Known = &k
	}
	if p := r.Pending; p != nil {
		dp := &diskHoldPending{Value: diskHoldValue(p.Value), RecordedAt: formatOptTime(p.RecordedAt)}
		if !p.EffectiveAt.IsZero() {
			e := formatTime(p.EffectiveAt)
			dp.EffectiveAt = &e
		}
		d.Pending = dp
	}
	return d
}

func decodeHoldRecord(d diskHoldRecord) (HoldRecord, error) {
	r := HoldRecord{Value: HoldValue(d.Value), Known: d.Known != nil && *d.Known}
	var err error
	if r.Since, err = parseOptTime(d.Since); err != nil {
		return HoldRecord{}, fmt.Errorf("since: %w", err)
	}
	if dp := d.Pending; dp != nil {
		p := &HoldPending{Value: HoldValue(dp.Value)}
		if p.RecordedAt, err = parseOptTime(dp.RecordedAt); err != nil {
			return HoldRecord{}, fmt.Errorf("pending.recorded_at: %w", err)
		}
		if dp.EffectiveAt != nil {
			if p.EffectiveAt, err = parseTime(*dp.EffectiveAt); err != nil {
				return HoldRecord{}, fmt.Errorf("pending.effective_at: %w", err)
			}
		}
		r.Pending = p
	}
	return r, nil
}

func encodeHold(h Hold) diskHold {
	return diskHold{
		Mine:              encodeHoldRecord(h.Mine, false),
		Theirs:            encodeHoldRecord(h.Theirs, true),
		FrozenHereAt:      formatOptTime(h.FrozenHereAt),
		FrozenByPartnerAt: formatOptTime(h.FrozenByPartnerAt),
		FreezeThereAt:     formatOptTime(h.FreezeThereAt),
		ApprovedThrough:   formatOptTime(h.ApprovedThrough),
		FirstDataAt:       formatOptTime(h.FirstDataAt),
	}
}

func decodeHold(d diskHold) (Hold, error) {
	var h Hold
	var err error
	if h.Mine, err = decodeHoldRecord(d.Mine); err != nil {
		return Hold{}, fmt.Errorf("mine: %w", err)
	}
	if h.Theirs, err = decodeHoldRecord(d.Theirs); err != nil {
		return Hold{}, fmt.Errorf("theirs: %w", err)
	}
	for _, f := range []struct {
		name string
		in   string
		out  *time.Time
	}{
		{"frozen_here_at", d.FrozenHereAt, &h.FrozenHereAt},
		{"frozen_by_partner_at", d.FrozenByPartnerAt, &h.FrozenByPartnerAt},
		{"freeze_there_at", d.FreezeThereAt, &h.FreezeThereAt},
		{"approved_through", d.ApprovedThrough, &h.ApprovedThrough},
		{"first_data_at", d.FirstDataAt, &h.FirstDataAt},
	} {
		if *f.out, err = parseOptTime(f.in); err != nil {
			return Hold{}, fmt.Errorf("%s: %w", f.name, err)
		}
	}
	return h, nil
}

func encodeSetPurges(ps []SetPurge) []diskSetPurge {
	out := []diskSetPurge{}
	for _, p := range ps {
		out = append(out, diskSetPurge{SetID: p.SetID, PairingID: p.PairingID,
			RequestedAt: formatTime(p.RequestedAt), ObjectsGoneAt: formatOptTime(p.ObjectsGoneAt)})
	}
	return out
}

func decodeSetPurges(d []diskSetPurge) ([]SetPurge, error) {
	var out []SetPurge
	for i, dp := range d {
		p := SetPurge{SetID: dp.SetID, PairingID: dp.PairingID}
		var err error
		if p.RequestedAt, err = parseTime(dp.RequestedAt); err != nil {
			return nil, fmt.Errorf("set purge %d: requested_at: %w", i, err)
		}
		if p.ObjectsGoneAt, err = parseOptTime(dp.ObjectsGoneAt); err != nil {
			return nil, fmt.Errorf("set purge %d: objects_gone_at: %w", i, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// migrateV4toV5 adds what M5b slice 3 stores (contracts §21.9): every
// pairing's hold with both settings at the default since the migration,
// no pending change, no freeze, no approval; the burst alert threshold;
// and no set purges. Nothing else changes.
//
// settings.web.acme (the Let's Encrypt setting, §21.12) is not written
// here: a v5 file without it decodes to the defaults (ACME off), so the
// web settings stay with their own code.
func migrateV4toV5(doc map[string]json.RawMessage) error {
	return migrateV4toV5At(doc, time.Now())
}

// migrateV4toV5At is migrateV4toV5 at a given time (tests).
func migrateV4toV5At(doc map[string]json.RawMessage, now time.Time) error {
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(doc["settings"], &settings); err != nil || settings == nil {
		return errors.New("settings is not an object")
	}
	var alerts map[string]json.RawMessage
	if err := json.Unmarshal(settings["alerts"], &alerts); err != nil || alerts == nil {
		return errors.New("settings.alerts is not an object")
	}
	alerts["hold_burst_percent"] = json.RawMessage(fmt.Sprint(DefaultHoldBurstPercent))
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
	at := now.UTC().Truncate(time.Second)
	hold, err := json.Marshal(encodeHold(NewHold(at)))
	if err != nil {
		return err
	}
	for _, p := range pairings {
		if p == nil {
			return errors.New("a pairing is not an object")
		}
		p["hold"] = hold
	}
	if pairings != nil {
		if doc["pairings"], err = json.Marshal(pairings); err != nil {
			return err
		}
	}
	doc["set_purges"] = json.RawMessage(`[]`)
	return nil
}

// cloneSetPurges copies the purge list.
func cloneSetPurges(ps []SetPurge) []SetPurge { return slices.Clone(ps) }
