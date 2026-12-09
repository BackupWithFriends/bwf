package localapi

// The delete hold (contracts §21.10).

import "time"

// HoldValue is a hold setting: exactly one of Days (7..365) or
// UntilApproved.
type HoldValue struct {
	Days          int  `json:"days,omitempty"`
	UntilApproved bool `json:"until_approved,omitempty"`
}

// HoldPending is a setting that is not in force yet.
type HoldPending struct {
	Value      HoldValue `json:"value"`
	RecordedAt time.Time `json:"recorded_at"`
	// EffectiveAt nil: at the next approval on the storing box.
	EffectiveAt *time.Time `json:"effective_at"`
}

// HoldSetting is one side's setting.
type HoldSetting struct {
	// Known false: the partner never sent it (the default is assumed).
	Known   bool         `json:"known"`
	Value   HoldValue    `json:"value"` // in force
	Since   time.Time    `json:"since"`
	Pending *HoldPending `json:"pending"`
}

// HoldArea is one direction: the partner's data on this box ("here"), or
// this box's data on the partner's box ("there", from its report).
type HoldArea struct {
	// Supported: there: the partner's report has the hold; here: true.
	Supported        bool        `json:"supported"`
	Effective        HoldValue   `json:"effective"`
	StorerSetting    HoldSetting `json:"storer_setting"` // as the storing box applies it
	OwnerSetting     HoldSetting `json:"owner_setting"`
	FrozenByOwner    bool        `json:"frozen_by_owner"`
	FrozenByOwnerAt  time.Time   `json:"frozen_by_owner_at,omitzero"`
	FrozenByStorer   bool        `json:"frozen_by_storer"`
	FrozenByStorerAt time.Time   `json:"frozen_by_storer_at,omitzero"`
	ApprovedThrough  time.Time   `json:"approved_through,omitzero"`
	HeldBytes        int64       `json:"held_bytes"`
	HeldFiles        int64       `json:"held_files"`
	OldestHeldAt     time.Time   `json:"oldest_held_at,omitzero"`
	NextPurgeAt      time.Time   `json:"next_purge_at,omitzero"`
	// WaitingApproval: until_approved and something is held.
	WaitingApproval bool  `json:"waiting_approval"`
	MovedBytes      int64 `json:"moved_bytes"` // in the burst window
	MovedSnapshots  int64 `json:"moved_snapshots"`
	WindowS         int64 `json:"window_s"`
	// WeekMovedBytes is what moved within the week window, WeekWindowS
	// (contracts §23.3.4); 0 from an older storer.
	WeekMovedBytes int64 `json:"week_moved_bytes"`
	WeekWindowS    int64 `json:"week_window_s"`
	// The first-data window (contracts §25.6.3): FirstDataAt is when the
	// storing box's area for this direction first held backup data;
	// ChangesAtOnce is true while it has held none, so a hold change
	// applies there at once. "there": from the friend's report (both
	// zero from an older friend).
	FirstDataAt   time.Time `json:"first_data_at,omitzero"`
	ChangesAtOnce bool      `json:"changes_at_once"`
}

// Frozen reports whether either flag is set.
func (a HoldArea) Frozen() bool { return a.FrozenByOwner || a.FrozenByStorer }

// HoldView is Partner.Hold.
type HoldView struct {
	Mine   HoldSetting `json:"mine"`   // this box's setting for this pairing, as applied here
	Theirs HoldSetting `json:"theirs"` // the partner's, as learned here
	Here   HoldArea    `json:"here"`
	There  HoldArea    `json:"there"`
	// FreezeRequested: this box asks the partner to freeze my data there.
	FreezeRequested bool   `json:"freeze_requested"`
	PushError       string `json:"push_error,omitempty"`
	// AsOf is this box's clock when the view was read, before the held
	// counts of Here: an approval shown this view sends it as Through and
	// releases only what was held by then (contracts §21.5.2).
	AsOf time.Time `json:"as_of"`
	// BurstHere: the hold_burst_their_data alert is on for this partner;
	// an approval then needs ConfirmBurst.
	BurstHere bool `json:"burst_here"`
}

// HoldApprove is the body of POST /v1/partners/{ref}/hold/approve.
type HoldApprove struct {
	// Through (required) is the AsOf of the hold view shown to the user:
	// files held after it are not released, nor pending shortenings
	// recorded after it promoted.
	Through time.Time `json:"through"`
	// ConfirmBurst: the user was shown that the burst alert is on and
	// approves anyway (required while it is on).
	ConfirmBurst bool `json:"confirm_burst,omitempty"`
	// OverrideFreeze: delete the held files although the data is frozen
	// (contracts §23.2.2); refused with 409 while frozen without it.
	OverrideFreeze bool `json:"override_freeze,omitempty"`
}

// HoldActionResult is the answer of an approval.
type HoldActionResult struct {
	Released      int64 `json:"released_files,omitempty"`
	ReleasedBytes int64 `json:"released_bytes,omitempty"`
	// StillHeld: files held after Through (or not purged yet), which this
	// approval does not cover.
	StillHeld int64    `json:"still_held_files,omitempty"`
	Message   string   `json:"message"`
	Hold      HoldView `json:"hold"`
	// Overrode lists what the deletion went over ("owner_freeze",
	// "storer_freeze", "hold"); empty when it overrode nothing.
	Overrode []string `json:"overrode,omitempty"`
}

// HoldPartner is one entry of GET /v1/hold.
type HoldPartner struct {
	PartnerID string   `json:"partner_id"`
	Partner   string   `json:"partner"`
	Hold      HoldView `json:"hold"`
}

// HoldList is the answer of GET /v1/hold.
type HoldList struct {
	Partners []HoldPartner `json:"partners"` // never null
}

// HoldWhere is the body of freeze, unfreeze and put back.
type HoldWhere struct {
	Where        string   `json:"where"` // "here", "there" or (freeze, unfreeze) "both"
	Repositories []string `json:"repositories,omitempty"`
}

// Where values.
const (
	WhereHere  = "here"
	WhereThere = "there"
	WhereBoth  = "both"
)

// PutBackResult is the answer of a put back.
type PutBackResult struct {
	PutBack      int64 `json:"put_back"`
	PutBackBytes int64 `json:"put_back_bytes"`
	AlreadyThere int64 `json:"already_there"`
	Damaged      int64 `json:"damaged"`
	// Failed: held files that could not be moved back (an I/O error,
	// see the log); they stay held and are not in Remaining.
	Failed int64 `json:"failed"`
	// Remaining: call again while > 0 (each call works at most 20 s).
	Remaining int64    `json:"remaining"`
	Message   string   `json:"message"`
	Hold      HoldView `json:"hold"`
}

// SetPurge is the deletion of a set's copy on one friend (§21.6.2).
type SetPurge struct {
	SetID         string    `json:"set_id"`
	PartnerID     string    `json:"partner_id"`
	Partner       string    `json:"partner"`
	RequestedAt   time.Time `json:"requested_at"`
	ObjectsGoneAt time.Time `json:"objects_gone_at,omitzero"`
	// State: "waiting", "deleting", "held" (gone there, waiting for its
	// hold), "unsupported" or "frozen".
	State       string    `json:"state"`
	FilesLeft   int64     `json:"files_left"` // from the last purge round's listing
	HeldBytes   int64     `json:"held_bytes"` // the set's held bytes from the partner's report
	NextPurgeAt time.Time `json:"next_purge_at,omitzero"`
	LastError   string    `json:"last_error,omitempty"`
}

// Set purge states.
const (
	PurgeWaiting     = "waiting"
	PurgeDeleting    = "deleting"
	PurgeHeld        = "held"
	PurgeUnsupported = "unsupported"
	PurgeFrozen      = "frozen"
)

// SetPurgeList is the answer of the set purge endpoints.
type SetPurgeList struct {
	Purges []SetPurge `json:"purges"` // never null
}

// SetPurgeRequest is the body of POST /v1/set-purges.
type SetPurgeRequest struct {
	SetID    string   `json:"set_id"`
	Partners []string `json:"partners"`
}

// SetDeleteResult is the answer of DELETE /v1/sets/{ref}?purge_friends=true.
type SetDeleteResult struct {
	Set    Set        `json:"set"`
	Purges []SetPurge `json:"purges"`
}

// Warning codes of the delete hold (contracts §21.7).
const (
	WarnHoldFrozen          = "hold_frozen"
	WarnHoldWaitingApproval = "hold_waiting_approval"
	WarnHoldPendingChange   = "hold_pending_change"
	WarnHoldUnsupported     = "hold_unsupported"
	WarnHoldPushFailed      = "hold_push_failed"
	WarnMirrorExtraObjects  = "mirror_extra_objects"
)

// AllowPruneReplaced is the answer to the replaced allow-prune action.
const AllowPruneReplaced = "allow-prune was replaced by the delete hold: see bwf hold (deletes are held on the storing server)"
