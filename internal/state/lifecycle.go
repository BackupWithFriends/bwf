package state

// Schema v6 (contracts §22.10): the lifecycle of a pairing. Unpair with a
// grace period (pairings[].status "unpaired" and its unpair record), the
// recovery identity a friend stores for its partner, the replace
// candidate waiting for the friend's confirmation, block, the outbox of
// sealed retired endpoint blobs, the replace invite's without_proof flag,
// and what an adopted backup set still has to bring home (fetch, merge).

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// Pairing status values (contracts §22.2). StatusActive is in state.go.
const StatusUnpaired = "unpaired"

// Unpair record values (contracts §22.10.1).
const (
	// UnpairByMe: this box's owner ended the pairing (the initiator).
	UnpairByMe = "me"
	// UnpairByPartner: this box learned it from the partner.
	UnpairByPartner = "partner"
	// ReasonUnpaired and ReasonReplaced: why the pairing ended. A box
	// whose friend replaced it with another box learns "replaced" from the
	// friend's retired blob (§22.5.7).
	ReasonUnpaired = "unpaired"
	ReasonReplaced = "replaced"
	// NotifyUnsupported: the partner runs a bwf without the lifecycle and
	// was never told (§22.3.2).
	NotifyUnsupported = "unsupported"
)

// Grace period limits (contracts §22.2): whole days of Timing.HoldDay.
const (
	DefaultUnpairGraceDays = 30
	MinGraceDays           = 7
	MaxGraceDays           = 365
)

// Values of Pairing.IdentityPush: the owner's last answer from the friend
// to its recovery identity registration (contracts §22.4.2).
const (
	IdentityRegistered  = "registered"
	IdentityConflict    = "conflict"
	IdentityUnsupported = "unsupported"
)

// Values of ReplaceCandidate.Proof (contracts §22.5.4).
const (
	ProofVerified = "verified"
	ProofNone     = "none"
)

// MaxRetiredBlobs bounds the retired blob outbox. Each pairing adds at
// most two (its removal, a replacement), and entries leave on success or
// after RetiredBlobTTL.
const MaxRetiredBlobs = 256

// RetiredBlobTTL: an outbox entry that could not be published for this
// long is dropped (contracts §22.3.6).
const RetiredBlobTTL = 7 * 24 * time.Hour

// IdentityKeySize is the size of a recovery identity's public key
// (Ed25519).
const IdentityKeySize = 32

// Unpair is a pairing's unpair record (contracts §22.10.1). Every time in
// it is this box's own clock (§21.2 G5).
type Unpair struct {
	At        time.Time // when this box recorded the unpair
	By        string    // UnpairByMe or UnpairByPartner
	Reason    string    // ReasonUnpaired or ReasonReplaced
	GraceDays int       // Settings.UnpairGraceDays when recorded
	// DroppedSets are the sets whose destinations lost the pairing (for
	// undo).
	DroppedSets []string
	// NotifiedAt (by me): the partner answered 200 to POST /v1/unpair.
	NotifiedAt time.Time
	// Notify is "" or NotifyUnsupported.
	Notify string
	// PartnerUnpairedAt (by me): the partner reported it ended it too.
	PartnerUnpairedAt time.Time
	// CancelRequestedAt: the initiator asked to undo; CancelError the
	// partner's refusal.
	CancelRequestedAt time.Time
	CancelError       string
	// ApprovedAt: this box's owner chose "delete now".
	ApprovedAt time.Time
	// OverrideFreeze (schema v7, contracts §23.2.3): the approval was
	// given over a freeze; the area is deleted although it is frozen.
	// Only together with ApprovedAt.
	OverrideFreeze bool
	// DeletedAt: the partner's area on this box is gone.
	DeletedAt time.Time
	// PartnerDeletedAt: our data on the partner's box is gone, as the
	// partner said (or its retired blob).
	PartnerDeletedAt time.Time
}

// PartnerIdentity is the partner's recovery identity, stored here as its
// storer (contracts §22.4.2): write-once.
type PartnerIdentity struct {
	PublicKey    [IdentityKeySize]byte
	RegisteredAt time.Time
}

// ReplaceCandidate is a new box that answered a replace invite for the
// pairing and waits for the friend's confirmation (contracts §22.5.4).
// PairSecret is a secret.
type ReplaceCandidate struct {
	PublicKey          tunnel.PublicKey
	DisplayName        string
	Software           string
	PairSecret         PairSecret
	ProtoVersion       int
	QuotaReceivedBytes uint64
	Rendezvous         string
	ReceivedAt         time.Time
	Proof              string // ProofVerified or ProofNone
}

// RetiredBlob is one sealed retired endpoint blob waiting to be published
// (contracts §22.3.6, §22.5.5). It holds ciphertext only; the keys that
// sealed it are not kept.
type RetiredBlob struct {
	Rendezvous string
	PairID     [32]byte
	Slot       string // the writer's slot, "a" or "b"
	Blob       []byte // sealed
	Since      time.Time
}

// GraceDays returns the unpair grace setting (0 in a state built in code
// means the default).
func (s Settings) GraceDays() int {
	if s.UnpairGraceDays == 0 {
		return DefaultUnpairGraceDays
	}
	return s.UnpairGraceDays
}

// Active reports whether the pairing is active (not unpaired).
func (p *Pairing) Active() bool { return p.Status == StatusActive }

// ActivePairings returns pointers into s to its active pairings.
func (s *State) ActivePairings() []*Pairing {
	var out []*Pairing
	for i := range s.Pairings {
		if s.Pairings[i].Active() {
			out = append(out, &s.Pairings[i])
		}
	}
	return out
}

// PairingActive reports whether the pairing with the given id exists and
// is active.
func (s *State) PairingActive(id string) bool {
	p, ok := s.Pairing(id)
	return ok && p.Active()
}

// clone deep-copies the unpair record.
func (u *Unpair) clone() *Unpair {
	if u == nil {
		return nil
	}
	c := *u
	c.DroppedSets = slices.Clone(u.DroppedSets)
	return &c
}

// cloneLifecycle deep-copies a pairing's M7 pointers.
func (p *Pairing) cloneLifecycle() {
	p.Unpair = p.Unpair.clone()
	if p.PartnerIdentity != nil {
		c := *p.PartnerIdentity
		p.PartnerIdentity = &c
	}
	if p.ReplaceCandidate != nil {
		c := *p.ReplaceCandidate
		p.ReplaceCandidate = &c
	}
}

// cloneRetired deep-copies the outbox.
func cloneRetired(rs []RetiredBlob) []RetiredBlob {
	out := slices.Clone(rs)
	for i := range out {
		out[i].Blob = slices.Clone(out[i].Blob)
	}
	return out
}

// validateLifecycle checks a pairing's M7 fields (contracts §22.10.2).
// own is this box's key; keys holds every pairing's partner key.
func (p *Pairing) validateLifecycle(own tunnel.PublicKey, keys map[tunnel.PublicKey]bool) error {
	switch p.Status {
	case StatusActive:
		if p.Unpair != nil {
			return errors.New("an active pairing has an unpair record")
		}
	case StatusUnpaired:
		u := p.Unpair
		switch {
		case u == nil:
			return errors.New("an unpaired pairing has no unpair record")
		case u.By != UnpairByMe && u.By != UnpairByPartner:
			return fmt.Errorf("invalid unpair.by %q", u.By)
		case u.Reason != ReasonUnpaired && u.Reason != ReasonReplaced:
			return fmt.Errorf("invalid unpair.reason %q", u.Reason)
		case u.GraceDays < MinGraceDays || u.GraceDays > MaxGraceDays:
			return fmt.Errorf("unpair.grace_days must be from %d to %d", MinGraceDays, MaxGraceDays)
		case u.At.IsZero():
			return errors.New("unpair.at is not set")
		case u.Notify != "" && u.Notify != NotifyUnsupported:
			return fmt.Errorf("invalid unpair.notify %q", u.Notify)
		case len(u.CancelError) > MaxRunError:
			return errors.New("unpair.cancel_error is too long")
		}
		for _, id := range u.DroppedSets {
			if !validID(id) {
				return errors.New("unpair.dropped_sets: ids must be 32 lowercase hex characters")
			}
		}
		if len(u.DroppedSets) > MaxSets+MaxDeviceSets {
			return errors.New("unpair.dropped_sets is too long")
		}
		// A replace candidate may wait on a pairing the partner ended,
		// until anything is deleted (§22.3.4), never on one this box
		// ended. blocked_at may stay on an unpaired pairing: a blocked
		// pairing can be unpaired (§22.3.8).
		if p.ReplaceCandidate != nil && (u.By == UnpairByMe || !u.ApprovedAt.IsZero() || !u.DeletedAt.IsZero()) {
			return errors.New("a replace candidate on a pairing this box ended or whose data was deleted")
		}
	default:
		return fmt.Errorf("invalid status %q", p.Status)
	}
	switch p.IdentityPush {
	case "", IdentityRegistered, IdentityConflict, IdentityUnsupported:
	default:
		return fmt.Errorf("invalid identity_push %q", p.IdentityPush)
	}
	if id := p.PartnerIdentity; id != nil {
		if id.PublicKey == ([IdentityKeySize]byte{}) {
			return errors.New("partner_identity.public_key is all zero")
		}
		if id.RegisteredAt.IsZero() {
			return errors.New("partner_identity.registered_at is not set")
		}
	}
	if c := p.ReplaceCandidate; c != nil {
		switch {
		case c.PublicKey.IsZero():
			return errors.New("replace_candidate.public_key is not set")
		case c.PublicKey == own:
			return errors.New("replace_candidate.public_key is our own key")
		case keys[c.PublicKey]:
			return errors.New("replace_candidate.public_key belongs to a pairing")
		case c.PairSecret.IsZero():
			return errors.New("replace_candidate.pair_secret is not set")
		case c.Rendezvous == "":
			return errors.New("replace_candidate.rendezvous is empty")
		case c.ReceivedAt.IsZero():
			return errors.New("replace_candidate.received_at is not set")
		case c.Proof != ProofVerified && c.Proof != ProofNone:
			return fmt.Errorf("invalid replace_candidate.proof %q", c.Proof)
		}
	}
	return nil
}

// validateRetired checks the retired blob outbox.
func (s *State) validateRetired() error {
	if len(s.RetiredBlobs) > MaxRetiredBlobs {
		return fmt.Errorf("state: %d retired blobs, at most %d", len(s.RetiredBlobs), MaxRetiredBlobs)
	}
	for i, r := range s.RetiredBlobs {
		switch {
		case r.Rendezvous == "":
			return fmt.Errorf("state: retired blob %d: rendezvous is empty", i)
		case r.Slot != SlotA && r.Slot != SlotB:
			return fmt.Errorf("state: retired blob %d: invalid slot", i)
		case len(r.Blob) == 0:
			return fmt.Errorf("state: retired blob %d: blob is empty", i)
		case r.Since.IsZero():
			return fmt.Errorf("state: retired blob %d: since is not set", i)
		}
	}
	return nil
}

// validateSetLifecycle checks a set's M7 fields: fetch_needed only on an
// adopted set; merge_pending names existing pairings, once each.
func (b *BackupSet) validateSetLifecycle(pairingIDs map[string]bool) error {
	if b.FetchNeeded && b.AdoptedAt.IsZero() {
		return errors.New("fetch_needed is set on a set that was not adopted")
	}
	seen := map[string]bool{}
	for _, id := range b.MergePending {
		if !pairingIDs[id] {
			return errors.New("merge_pending names no pairing")
		}
		if seen[id] {
			return errors.New("merge_pending lists a pairing twice")
		}
		seen[id] = true
	}
	if b.FetchedFrom != "" && !validID(b.FetchedFrom) {
		return errors.New("fetched_from must be a pairing id")
	}
	return nil
}

// ---- On disk

type diskUnpair struct {
	At                string   `json:"at"`
	By                string   `json:"by"`
	Reason            string   `json:"reason"`
	GraceDays         int      `json:"grace_days"`
	DroppedSets       []string `json:"dropped_sets"`
	NotifiedAt        string   `json:"notified_at,omitempty"`
	Notify            string   `json:"notify"`
	PartnerUnpairedAt string   `json:"partner_unpaired_at,omitempty"`
	CancelRequestedAt string   `json:"cancel_requested_at,omitempty"`
	CancelError       string   `json:"cancel_error"`
	ApprovedAt        string   `json:"approved_at,omitempty"`
	DeletedAt         string   `json:"deleted_at,omitempty"`
	PartnerDeletedAt  string   `json:"partner_deleted_at,omitempty"`
	OverrideFreeze    bool     `json:"override_freeze"` // schema v7
}

type diskIdentity struct {
	PublicKey    string `json:"public_key"` // standard base64, 32 bytes
	RegisteredAt string `json:"registered_at"`
}

type diskCandidate struct {
	PublicKey          string `json:"public_key"`
	DisplayName        string `json:"display_name"`
	Software           string `json:"software"`
	PairSecret         string `json:"pair_secret"` // secret
	ProtoVersion       int    `json:"proto_version"`
	QuotaReceivedBytes uint64 `json:"quota_received_bytes"`
	Rendezvous         string `json:"rendezvous"`
	ReceivedAt         string `json:"received_at"`
	Proof              string `json:"proof"`
}

type diskRetiredBlob struct {
	Rendezvous string `json:"rendezvous"`
	PairID     string `json:"pair_id"` // 64 hex
	Slot       string `json:"slot"`
	Blob       string `json:"blob"` // standard base64 of the sealed blob
	Since      string `json:"since"`
}

func encodeUnpair(u *Unpair) *diskUnpair {
	if u == nil {
		return nil
	}
	return &diskUnpair{
		At: formatTime(u.At), By: u.By, Reason: u.Reason, GraceDays: u.GraceDays,
		DroppedSets:       nonNil(u.DroppedSets),
		NotifiedAt:        formatOptTime(u.NotifiedAt),
		Notify:            u.Notify,
		PartnerUnpairedAt: formatOptTime(u.PartnerUnpairedAt),
		CancelRequestedAt: formatOptTime(u.CancelRequestedAt),
		CancelError:       u.CancelError,
		ApprovedAt:        formatOptTime(u.ApprovedAt),
		DeletedAt:         formatOptTime(u.DeletedAt),
		PartnerDeletedAt:  formatOptTime(u.PartnerDeletedAt),
		OverrideFreeze:    u.OverrideFreeze,
	}
}

func decodeUnpair(d *diskUnpair) (*Unpair, error) {
	if d == nil {
		return nil, nil
	}
	u := &Unpair{By: d.By, Reason: d.Reason, GraceDays: d.GraceDays, Notify: d.Notify, CancelError: d.CancelError,
		OverrideFreeze: d.OverrideFreeze}
	if len(d.DroppedSets) > 0 {
		u.DroppedSets = d.DroppedSets
	}
	var err error
	if u.At, err = parseTime(d.At); err != nil {
		return nil, fmt.Errorf("at: %w", err)
	}
	for _, f := range []struct {
		name string
		in   string
		out  *time.Time
	}{
		{"notified_at", d.NotifiedAt, &u.NotifiedAt},
		{"partner_unpaired_at", d.PartnerUnpairedAt, &u.PartnerUnpairedAt},
		{"cancel_requested_at", d.CancelRequestedAt, &u.CancelRequestedAt},
		{"approved_at", d.ApprovedAt, &u.ApprovedAt},
		{"deleted_at", d.DeletedAt, &u.DeletedAt},
		{"partner_deleted_at", d.PartnerDeletedAt, &u.PartnerDeletedAt},
	} {
		if *f.out, err = parseOptTime(f.in); err != nil {
			return nil, fmt.Errorf("%s: %w", f.name, err)
		}
	}
	return u, nil
}

func encodeIdentity(id *PartnerIdentity) *diskIdentity {
	if id == nil {
		return nil
	}
	return &diskIdentity{PublicKey: base64.StdEncoding.EncodeToString(id.PublicKey[:]), RegisteredAt: formatTime(id.RegisteredAt)}
}

func decodeIdentity(d *diskIdentity) (*PartnerIdentity, error) {
	if d == nil {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(d.PublicKey)
	if err != nil || len(b) != IdentityKeySize {
		return nil, errors.New("public_key: not 32 bytes of standard base64")
	}
	id := &PartnerIdentity{}
	copy(id.PublicKey[:], b)
	if id.RegisteredAt, err = parseTime(d.RegisteredAt); err != nil {
		return nil, fmt.Errorf("registered_at: %w", err)
	}
	return id, nil
}

func encodeCandidate(c *ReplaceCandidate) *diskCandidate {
	if c == nil {
		return nil
	}
	return &diskCandidate{
		PublicKey: c.PublicKey.String(), DisplayName: c.DisplayName, Software: c.Software,
		PairSecret:   c.PairSecret.Base64Secret(),
		ProtoVersion: c.ProtoVersion, QuotaReceivedBytes: c.QuotaReceivedBytes,
		Rendezvous: c.Rendezvous, ReceivedAt: formatTime(c.ReceivedAt), Proof: c.Proof,
	}
}

func decodeCandidate(d *diskCandidate) (*ReplaceCandidate, error) {
	if d == nil {
		return nil, nil
	}
	c := &ReplaceCandidate{DisplayName: d.DisplayName, Software: d.Software, ProtoVersion: d.ProtoVersion,
		QuotaReceivedBytes: d.QuotaReceivedBytes, Rendezvous: d.Rendezvous, Proof: d.Proof}
	var err error
	if c.PublicKey, err = tunnel.ParsePublicKey(d.PublicKey); err != nil {
		return nil, errors.New("public_key: not a valid key")
	}
	if c.PairSecret, err = ParsePairSecret(d.PairSecret); err != nil {
		return nil, err
	}
	if c.ReceivedAt, err = parseTime(d.ReceivedAt); err != nil {
		return nil, fmt.Errorf("received_at: %w", err)
	}
	return c, nil
}

func encodeRetired(rs []RetiredBlob) []diskRetiredBlob {
	out := []diskRetiredBlob{}
	for _, r := range rs {
		out = append(out, diskRetiredBlob{Rendezvous: r.Rendezvous, PairID: hex.EncodeToString(r.PairID[:]),
			Slot: r.Slot, Blob: base64.StdEncoding.EncodeToString(r.Blob), Since: formatTime(r.Since)})
	}
	return out
}

func decodeRetired(ds []diskRetiredBlob) ([]RetiredBlob, error) {
	var out []RetiredBlob
	for i, d := range ds {
		r := RetiredBlob{Rendezvous: d.Rendezvous, Slot: d.Slot}
		id, err := hex.DecodeString(d.PairID)
		if err != nil || len(id) != 32 {
			return nil, fmt.Errorf("retired blob %d: pair_id: not 64 hex characters", i)
		}
		copy(r.PairID[:], id)
		if r.Blob, err = base64.StdEncoding.DecodeString(d.Blob); err != nil {
			return nil, fmt.Errorf("retired blob %d: blob: not valid base64", i)
		}
		if r.Since, err = parseTime(d.Since); err != nil {
			return nil, fmt.Errorf("retired blob %d: since: %w", i, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// migrateV5toV6 adds what M7 stores (contracts §22.10.4): the grace
// setting (30 days), every pairing's hold_adopted_at at the migration time
// (an existing pairing has nothing to adopt) and an empty identity_push,
// without_proof false on every pending invite, and an empty retired blob
// outbox. Every pairing stays "active"; the other new fields are absent
// (null, zero). Nothing that exists is changed.
func migrateV5toV6(doc map[string]json.RawMessage) error {
	return migrateV5toV6At(doc, time.Now())
}

// migrateV5toV6At is migrateV5toV6 at a given time (tests).
func migrateV5toV6At(doc map[string]json.RawMessage, now time.Time) error {
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(doc["settings"], &settings); err != nil || settings == nil {
		return errors.New("settings is not an object")
	}
	settings["unpair_grace_days"] = json.RawMessage(fmt.Sprint(DefaultUnpairGraceDays))
	var err error
	if doc["settings"], err = json.Marshal(settings); err != nil {
		return err
	}

	at, err := json.Marshal(formatTime(now.UTC().Truncate(time.Second)))
	if err != nil {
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
		p["hold_adopted_at"] = at
		p["identity_push"] = json.RawMessage(`""`)
	}
	if pairings != nil {
		if doc["pairings"], err = json.Marshal(pairings); err != nil {
			return err
		}
	}

	var invites []map[string]json.RawMessage
	if raw, ok := doc["pending_invites"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &invites); err != nil {
			return errors.New("pending_invites is not a list of objects")
		}
	}
	for _, pi := range invites {
		if pi == nil {
			return errors.New("a pending invite is not an object")
		}
		pi["without_proof"] = json.RawMessage(`false`)
	}
	if invites != nil {
		if doc["pending_invites"], err = json.Marshal(invites); err != nil {
			return err
		}
	}
	doc["retired_blobs"] = json.RawMessage(`[]`)
	return nil
}
