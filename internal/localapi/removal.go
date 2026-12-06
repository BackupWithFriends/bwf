package localapi

import "time"

// Removals of a partner's data by the storing box's owner (contracts
// §23.2, §23.9.1).

// Notified values of RemovalView.
const (
	RemovalNotifiedYes         = "yes"
	RemovalNotifiedPending     = "pending"
	RemovalNotifiedUnsupported = "unsupported"
)

// RemovalView is one removal record, storer side: this box's owner
// deleted the partner's data here.
type RemovalView struct {
	ID           int64     `json:"id"`
	At           time.Time `json:"at"`
	Kind         string    `json:"kind"`     // "held" | "area"
	Files        int64     `json:"files"`    // files deleted
	Bytes        int64     `json:"bytes"`    // bytes deleted
	Overrode     []string  `json:"overrode"` // never null
	PairingEnded bool      `json:"pairing_ended"`
	// Notified: "yes" (the partner's box was told), "pending" (bwfd keeps
	// trying) or "unsupported" (the partner's bwf is too old to be told).
	Notified string `json:"notified"`
}

// PartnerRemovalView is the owner side: what the partner's owner removed
// of this box's data there, as its box told this one.
type PartnerRemovalView struct {
	ID           int64    `json:"id"`
	Kind         string   `json:"kind"`
	Files        int64    `json:"files"`
	Bytes        int64    `json:"bytes"`
	Overrode     []string `json:"overrode"` // never null
	PairingEnded bool     `json:"pairing_ended"`
	// At is the partner's clock (display only); LearnedAt this box's.
	At          time.Time `json:"at"`
	LearnedAt   time.Time `json:"learned_at"`
	DismissedAt time.Time `json:"dismissed_at,omitzero"`
	// Message is worded by this box (contracts §23.2.5 step 4).
	Message string `json:"message"`
}
