// Package state is the box's persistent state: one JSON file, state.json,
// holding the WireGuard private key, settings, pairings and pending invites
// (contracts §9). It is written atomically and with mode 0600, because it
// contains secrets.
package state

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/bwf/bwf/internal/tunnel"
)

// Schema and defaults (contracts §9.3).
const (
	SchemaVersion        = 1
	FileName             = "state.json"
	DefaultRendezvous    = "rv.backupwithfriends.com"
	DefaultUDPPort       = 41820
	DefaultForwarderBind = "127.0.0.1"
	FirstForwarderPort   = 8431
)

// Valid values of the string-typed enum fields.
const (
	KindPair     = "pair"
	KindReplace  = "replace"
	SlotA        = "a"
	SlotB        = "b"
	StatusActive = "active"
)

// State is the whole persistent state.
type State struct {
	PrivateKey     tunnel.PrivateKey
	DisplayName    string
	Settings       Settings
	Pairings       []Pairing
	PendingInvites []PendingInvite
}

// Settings are the box-wide settings.
type Settings struct {
	Rendezvous     string
	UDPPort        uint16
	ManualEndpoint string // "" or host:port
	ForwarderBind  string // IP literal
}

// Pairing is one confirmed (or being-confirmed) partnership.
type Pairing struct {
	ID                 string // random 32 hex chars, local only
	Kind               string // "pair" | "replace"
	Slot               string // "a" | "b"
	Rendezvous         string
	PartnerPublicKey   tunnel.PublicKey
	PartnerDisplayName string
	PartnerSoftware    string
	Alias              string
	PairSecret         PairSecret
	ProtoVersion       int
	QuotaOfferedBytes  uint64
	QuotaReceivedBytes uint64
	ForwarderPort      uint16
	Status             string
	CreatedAt          time.Time
	FirstConnectedAt   time.Time // zero until first hello
	PartnerBlobCounter uint64
	OurBlobCounter     uint64
	Setup              *PairingSetup // acceptor only, until slot b is posted
}

// PairingSetup is kept on the acceptor until its slot b PUT succeeds.
type PairingSetup struct {
	InviteSecret InviteSecret
	Rendezvous   string
	MessageB     []byte
}

// PendingInvite is an invite this box issued and that is not yet used.
type PendingInvite struct {
	ID                string
	InviteSecret      InviteSecret
	Rendezvous        string
	Kind              string
	ReplacesPairingID string
	OfferedQuotaBytes uint64
	SecretShare       SecretShare
	MessageA          []byte
	CreatedAt         time.Time
	ExpiresAt         time.Time
}

// NewID returns 16 random bytes as 32 lowercase hex characters.
func NewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("state: read random id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// Clone returns a deep copy of s.
func (s *State) Clone() *State {
	c := *s
	c.Pairings = slices.Clone(s.Pairings)
	for i := range c.Pairings {
		if su := c.Pairings[i].Setup; su != nil {
			cp := *su
			cp.MessageB = slices.Clone(su.MessageB)
			c.Pairings[i].Setup = &cp
		}
	}
	c.PendingInvites = slices.Clone(s.PendingInvites)
	for i := range c.PendingInvites {
		c.PendingInvites[i].MessageA = slices.Clone(c.PendingInvites[i].MessageA)
	}
	return &c
}

// Pairing returns a pointer into s to the pairing with the given ID.
func (s *State) Pairing(id string) (*Pairing, bool) {
	for i := range s.Pairings {
		if s.Pairings[i].ID == id {
			return &s.Pairings[i], true
		}
	}
	return nil, false
}

// NextForwarderPort returns the smallest port >= FirstForwarderPort that no
// pairing uses. It returns 0 if every port up to 65535 is taken.
func (s *State) NextForwarderPort() uint16 {
	used := make(map[uint16]bool, len(s.Pairings))
	for _, p := range s.Pairings {
		used[p.ForwarderPort] = true
	}
	for port := FirstForwarderPort; port <= 65535; port++ {
		if !used[uint16(port)] {
			return uint16(port)
		}
	}
	return 0
}

// validID reports whether id is 32 lowercase hex characters.
func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 16 && hex.EncodeToString(b) == id
}

// Validate checks the invariants of contracts §9.2. It never includes
// secret values in its errors.
func (s *State) Validate() error {
	if s.PrivateKey.IsZero() {
		return errors.New("state: private key is not set")
	}
	if s.DisplayName == "" {
		return errors.New("state: display name is empty")
	}
	if s.Settings.Rendezvous == "" {
		return errors.New("state: settings.rendezvous is empty")
	}
	if s.Settings.ManualEndpoint != "" {
		if _, _, err := net.SplitHostPort(s.Settings.ManualEndpoint); err != nil {
			return errors.New("state: settings.manual_endpoint is not host:port")
		}
	}
	if _, err := netip.ParseAddr(s.Settings.ForwarderBind); err != nil {
		return errors.New("state: settings.forwarder_bind is not an IP address")
	}

	own := s.PrivateKey.PublicKey()
	ids := map[string]bool{}
	keys := map[tunnel.PublicKey]bool{}
	ports := map[uint16]bool{}
	aliases := map[string]bool{}
	for i, p := range s.Pairings {
		if !validID(p.ID) {
			return fmt.Errorf("state: pairing %d: id must be 32 lowercase hex characters", i)
		}
		if ids[p.ID] {
			return fmt.Errorf("state: pairing %d: duplicate id", i)
		}
		ids[p.ID] = true
		if p.Kind != KindPair && p.Kind != KindReplace {
			return fmt.Errorf("state: pairing %d: invalid kind %q", i, p.Kind)
		}
		if p.Slot != SlotA && p.Slot != SlotB {
			return fmt.Errorf("state: pairing %d: invalid slot %q", i, p.Slot)
		}
		if p.Rendezvous == "" {
			return fmt.Errorf("state: pairing %d: rendezvous is empty", i)
		}
		if p.PartnerPublicKey.IsZero() {
			return fmt.Errorf("state: pairing %d: partner public key is not set", i)
		}
		if p.PartnerPublicKey == own {
			return fmt.Errorf("state: pairing %d: partner public key is our own key", i)
		}
		if keys[p.PartnerPublicKey] {
			return fmt.Errorf("state: pairing %d: duplicate partner public key", i)
		}
		keys[p.PartnerPublicKey] = true
		if p.PairSecret.IsZero() {
			return fmt.Errorf("state: pairing %d: pair secret is not set", i)
		}
		if p.ForwarderPort == 0 {
			return fmt.Errorf("state: pairing %d: forwarder port is not set", i)
		}
		if ports[p.ForwarderPort] {
			return fmt.Errorf("state: pairing %d: duplicate forwarder port", i)
		}
		ports[p.ForwarderPort] = true
		if p.Alias != "" {
			if aliases[p.Alias] {
				return fmt.Errorf("state: pairing %d: duplicate alias", i)
			}
			aliases[p.Alias] = true
		}
		if p.Status != StatusActive {
			return fmt.Errorf("state: pairing %d: invalid status %q", i, p.Status)
		}
		if p.Setup != nil {
			if p.Setup.InviteSecret.IsZero() {
				return fmt.Errorf("state: pairing %d: setup invite secret is not set", i)
			}
			if p.Setup.Rendezvous == "" {
				return fmt.Errorf("state: pairing %d: setup rendezvous is empty", i)
			}
		}
	}

	inviteIDs := map[string]bool{}
	for i, p := range s.PendingInvites {
		if !validID(p.ID) {
			return fmt.Errorf("state: pending invite %d: id must be 32 lowercase hex characters", i)
		}
		if inviteIDs[p.ID] {
			return fmt.Errorf("state: pending invite %d: duplicate id", i)
		}
		inviteIDs[p.ID] = true
		if p.Kind != KindPair && p.Kind != KindReplace {
			return fmt.Errorf("state: pending invite %d: invalid kind %q", i, p.Kind)
		}
		if p.Kind == KindReplace && !ids[p.ReplacesPairingID] {
			return fmt.Errorf("state: pending invite %d: replaces a pairing that does not exist", i)
		}
		if p.Kind == KindPair && p.ReplacesPairingID != "" {
			return fmt.Errorf("state: pending invite %d: replaces_pairing_id set on a pair invite", i)
		}
		if p.InviteSecret.IsZero() || p.SecretShare.IsZero() {
			return fmt.Errorf("state: pending invite %d: secret is not set", i)
		}
		if p.Rendezvous == "" {
			return fmt.Errorf("state: pending invite %d: rendezvous is empty", i)
		}
	}
	return nil
}
