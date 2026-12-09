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

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// Schema and defaults (contracts §9.3, §18.7, §19.3, §20.12, §21.9,
// §22.10).
const (
	SchemaVersion        = 10
	FileName             = "state.json"
	DefaultRendezvous    = "rv.backupwithfriends.com"
	DefaultUDPPort       = 41820
	DefaultForwarderBind = "127.0.0.1"
	// DefaultForwarderFirstPort is settings.forwarder_first_port's
	// default: the lowest port tried for a new pairing's forwarder
	// (contracts §23.6.2).
	DefaultForwarderFirstPort = 8431
)

// Valid values of the string-typed enum fields.
const (
	KindPair     = "pair"
	KindReplace  = "replace"
	SlotA        = "a"
	SlotB        = "b"
	StatusActive = "active"
)

// Alert defaults (plan §10; provisional, plan §20.5) and limits
// (contracts §18.5, §18.7).
const (
	DefaultUnreachableAfter = 3 * 24 * time.Hour
	DefaultSnapshotMaxAge   = 7 * 24 * time.Hour
	DefaultQuotaPercent     = 90
	DefaultSMTPPort         = 587
	// MaxAlertOutbox is the most undelivered notifications kept; the
	// daemon drops the oldest beyond it.
	MaxAlertOutbox = 100
)

// Alert notification states and delivery destinations.
const (
	AlertStarted = "started"
	AlertCleared = "cleared"
	DestWebhook  = "webhook"
	DestEmail    = "email"
)

// State is the whole persistent state.
type State struct {
	PrivateKey     tunnel.PrivateKey
	DisplayName    string
	Settings       Settings
	Pairings       []Pairing
	PendingInvites []PendingInvite
	// AlertOutbox holds alert notifications not yet delivered to every
	// destination they were queued for, oldest first (contracts §18.5).
	AlertOutbox []AlertNotice
	// Recovery holds the household key (schema v3, contracts §19.2).
	Recovery Recovery
	// Sets are the box's backup sets, in creation order (schema v3,
	// contracts §19.3).
	Sets []BackupSet
	// WebAdmin is the web UI's admin password and wizard markers (schema
	// v4, contracts §20.12).
	WebAdmin WebAdmin
	// SetPurges are this box's deletions of deleted sets' copies on
	// friends (schema v5, contracts §21.6.2).
	SetPurges []SetPurge
	// RetiredBlobs is the outbox of sealed retired endpoint blobs (schema
	// v6, contracts §22.3.6, §22.5.5), oldest first.
	RetiredBlobs []RetiredBlob

	// Schema v8 (contracts §24.14): the role of this data directory
	// (RoleBox or RoleDevice; "" in a state built in code means a box);
	// on a box its enrolled devices and pending enrolments; on a device
	// its link to its box and its own backup settings (nil until set).
	Role              string
	Devices           []Device
	PendingEnrolments []PendingEnrolment
	DeviceLink        *DeviceLink
	Device            *DeviceConfig
}

// Settings are the box-wide settings.
type Settings struct {
	Rendezvous     string
	UDPPort        uint16
	ManualEndpoint string // "" or host:port
	ForwarderBind  string // IP literal
	Alerts         AlertSettings
	Web            WebSettings // schema v4
	// UnpairGraceDays is the grace period of an unpair, in days (schema
	// v6, contracts §22.2): MinGraceDays to MaxGraceDays; 0 in a state
	// built in code means DefaultUnpairGraceDays (GraceDays).
	UnpairGraceDays int
	// MaxSetsPerFriend is the most set repositories this box accepts per
	// friend (schema v7, contracts §23.5): 1..MaxSetsPerFriendCeiling; 0
	// in a state built in code means DefaultMaxSetsPerFriend
	// (SetsPerFriend).
	MaxSetsPerFriend int
	// ForwarderFirstPort is the lowest port tried for a new pairing's
	// forwarder (schema v7, contracts §23.6.2): 1024..65535; 0 means
	// DefaultForwarderFirstPort (FirstForwarderPort).
	ForwarderFirstPort uint16
	// Schema v8 (contracts §24.11.1). LocalEndpoint (box): "" or an IP
	// literal host:port that replaces the automatic local candidates
	// published to the box's devices. DeviceStoreCapBytes (box): the
	// box-wide cap on all device repositories, 0 = none.
	LocalEndpoint       string
	DeviceStoreCapBytes uint64
	// DeviceDefaultQuotaBytes (box, schema v9, contracts §25.2) is the
	// storage limit a new device gets when its add request names none:
	// 0 = none. It is copied at add; a later change touches no device.
	DeviceDefaultQuotaBytes uint64
}

// AlertSettings say where alerts go and when they fire (plan §10,
// contracts §18.4). A zero threshold turns its alert off.
type AlertSettings struct {
	WebhookURL       SecretString // "" = no webhook; a secret (it usually carries a token)
	SMTP             SMTPSettings
	UnreachableAfter time.Duration // whole seconds
	SnapshotMaxAge   time.Duration // whole seconds
	QuotaPercent     int           // 0 = off, else 1..100
	// HoldBurstPercent is the burst alert's threshold (schema v5,
	// contracts §21.7): 0 = off, else 1..100.
	HoldBurstPercent int
	// Schema v7 (contracts §23.3.1, §23.6.2). The burst settings: 0 =
	// off. HoldBurstBytes: MinHoldBurstBytes..MaxHoldBurstBytes;
	// HoldBurstSnapshots: up to MaxHoldBurstSnapshots, per repository;
	// HoldBurstWeekPercent: 1..100 within the week window, bytes only.
	HoldBurstBytes       int64
	HoldBurstSnapshots   int64
	HoldBurstWeekPercent int
	// GraceEndingLeadDays is the grace_ending_* alerts' lead in hold
	// days: 1..365; 0 in a state built in code means
	// DefaultGraceEndingLeadDays (GraceLeadDays).
	GraceEndingLeadDays int
	// DeviceBackupOldDays is the device_backup_old alert's period in days
	// (schema v8, contracts §24.15): 0 = off, else 1..365.
	DeviceBackupOldDays int
}

// SMTPSettings configure alert email. Email is on when Host, From and To
// are all set.
type SMTPSettings struct {
	Host     string
	Port     uint16 // 0 means DefaultSMTPPort
	Username string // "" = no AUTH
	Password SecretString
	From     string
	To       string // one or more addresses, comma-separated
	Insecure bool   // no TLS at all; the daemon allows it only for a loopback host
}

// Enabled reports whether email alerts are configured.
func (s SMTPSettings) Enabled() bool { return s.Host != "" && s.From != "" && s.To != "" }

// Health is what the daemon remembers about a pairing's health across
// restarts (contracts §18.7).
type Health struct {
	// LastSeenAt is when the partner last answered, written when the
	// tunnel goes down and at most hourly while it is up; zero if never.
	LastSeenAt time.Time
	// InitializedSeen lists "<side>/<repository id>" for every repository
	// seen initialised at least once, side "my_data" or "their_data". Only
	// repositories this box knows are listed (at most MaxInitializedSeen).
	InitializedSeen []string
	// ActiveAlerts are the alert conditions currently on.
	ActiveAlerts []ActiveAlert
	// Scrub holds the last scrub pass over the partner's area on this box,
	// one record per repository (slice 2, runs.go).
	Scrub []ScrubRecord
}

// ActiveAlert is one alert condition that is on.
type ActiveAlert struct {
	Condition  string
	Repository string // "" for pairing-wide conditions
	Since      time.Time
	Message    string
}

// AlertNotice is one alert notification waiting for delivery.
type AlertNotice struct {
	ID         string // 32 hex; the same on every delivery attempt
	PartnerID  string
	Partner    string // display name when the edge happened
	Condition  string
	Repository string
	State      string // AlertStarted, AlertCleared or (schema v7) AlertNoticeState
	Since      time.Time
	Time       time.Time
	Message    string
	Pending    []string // destinations still to deliver to: DestWebhook, DestEmail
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
	Status             string // StatusActive or StatusUnpaired (schema v6)
	CreatedAt          time.Time
	FirstConnectedAt   time.Time // zero until first hello
	PartnerBlobCounter uint64
	OurBlobCounter     uint64
	Setup              *PairingSetup // acceptor only, until slot b is posted
	Health             Health        // schema v2
	Hold               Hold          // schema v5: the delete hold (contracts §21.2)

	// Schema v6, the lifecycle (contracts §22.10.1).

	// Unpair is non-nil exactly when Status is StatusUnpaired.
	Unpair *Unpair
	// PartnerIdentity is the partner's recovery identity, stored here as
	// its storer (write-once, §22.4.2).
	PartnerIdentity *PartnerIdentity
	// IdentityPush is the owner side's last answer to its own identity
	// registration at the partner: "", IdentityRegistered,
	// IdentityConflict or IdentityUnsupported.
	IdentityPush string
	// ReplaceCandidate is a new box waiting for this box's owner to
	// confirm it as the partner's replacement (§22.5.4).
	ReplaceCandidate *ReplaceCandidate
	// PartnerReplacedAt is when this box confirmed a replacement of the
	// partner's box (§22.5.5); BlockedAt when its owner blocked the
	// partner's key (§22.5.9); HoldAdoptedAt when a replacement box (kind
	// replace) adopted its predecessor's hold wishes (§22.5.6).
	PartnerReplacedAt time.Time
	BlockedAt         time.Time
	HoldAdoptedAt     time.Time

	// Schema v7 (contracts §23.2.5, §23.5.4). PartnerMaxSets (owner
	// side): the last max_sets in the partner's report, 0 = never seen.
	// RemovalSeq and Removals (storer side): the last removal id used and
	// the removal records, at most MaxRemovalRecords, newest last.
	// PartnerRemoval (owner side): the newest removal notice learned.
	PartnerMaxSets int
	RemovalSeq     int64
	Removals       []Removal
	PartnerRemoval *PartnerRemoval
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
	// WithoutProof (replace invites, schema v6): the pairing has no
	// recovery identity and the owner chose to replace it without one
	// (contracts §22.5.2).
	WithoutProof bool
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
	for i := range c.Pairings {
		h := &c.Pairings[i].Health
		h.InitializedSeen = slices.Clone(h.InitializedSeen)
		h.ActiveAlerts = slices.Clone(h.ActiveAlerts)
		h.Scrub = slices.Clone(h.Scrub)
		for j := range h.Scrub {
			h.Scrub[j].CorruptObjects = slices.Clone(h.Scrub[j].CorruptObjects)
		}
		c.Pairings[i].Hold = c.Pairings[i].Hold.clone()
		c.Pairings[i].cloneLifecycle()
		cloneRemovals(&c.Pairings[i])
	}
	c.PendingInvites = slices.Clone(s.PendingInvites)
	for i := range c.PendingInvites {
		c.PendingInvites[i].MessageA = slices.Clone(c.PendingInvites[i].MessageA)
	}
	c.AlertOutbox = slices.Clone(s.AlertOutbox)
	for i := range c.AlertOutbox {
		c.AlertOutbox[i].Pending = slices.Clone(c.AlertOutbox[i].Pending)
	}
	c.Sets = cloneSets(s.Sets)
	c.SetPurges = cloneSetPurges(s.SetPurges)
	c.RetiredBlobs = cloneRetired(s.RetiredBlobs)
	c.Settings.Web.AllowedHosts = slices.Clone(s.Settings.Web.AllowedHosts)
	s.cloneDevices(&c)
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
	if err := s.Settings.Alerts.validate(); err != nil {
		return err
	}
	if err := s.Settings.Web.validate(); err != nil {
		return err
	}
	if err := s.WebAdmin.validate(); err != nil {
		return err
	}
	if g := s.Settings.UnpairGraceDays; g != 0 && (g < MinGraceDays || g > MaxGraceDays) {
		return fmt.Errorf("state: settings.unpair_grace_days must be from %d to %d", MinGraceDays, MaxGraceDays)
	}
	if err := validateFollowupSettings(s.Settings); err != nil {
		return err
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
		if p.Status != StatusActive && p.Status != StatusUnpaired {
			return fmt.Errorf("state: pairing %d: invalid status %q", i, p.Status)
		}
		if err := p.Health.validate(); err != nil {
			return fmt.Errorf("state: pairing %d: %w", i, err)
		}
		if err := p.Hold.validate(); err != nil {
			return fmt.Errorf("state: pairing %d: %w", i, err)
		}
		if err := validateRemovals(p); err != nil {
			return fmt.Errorf("state: pairing %d: %w", i, err)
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

	for i := range s.Pairings {
		if err := s.Pairings[i].validateLifecycle(own, keys); err != nil {
			return fmt.Errorf("state: pairing %d: %w", i, err)
		}
	}
	if err := s.validateRetired(); err != nil {
		return err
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
		if p.Kind == KindPair && p.WithoutProof {
			return fmt.Errorf("state: pending invite %d: without_proof set on a pair invite", i)
		}
		if p.InviteSecret.IsZero() || p.SecretShare.IsZero() {
			return fmt.Errorf("state: pending invite %d: secret is not set", i)
		}
		if p.Rendezvous == "" {
			return fmt.Errorf("state: pending invite %d: rendezvous is empty", i)
		}
	}

	if len(s.AlertOutbox) > MaxAlertOutbox {
		return fmt.Errorf("state: alert outbox holds %d notifications, at most %d", len(s.AlertOutbox), MaxAlertOutbox)
	}
	for i, n := range s.AlertOutbox {
		if !validID(n.ID) {
			return fmt.Errorf("state: alert notification %d: id must be 32 lowercase hex characters", i)
		}
		if n.State != AlertStarted && n.State != AlertCleared && n.State != AlertNoticeState {
			return fmt.Errorf("state: alert notification %d: invalid state %q", i, n.State)
		}
		if n.Condition == "" {
			return fmt.Errorf("state: alert notification %d: no condition", i)
		}
		for _, d := range n.Pending {
			if d != DestWebhook && d != DestEmail {
				return fmt.Errorf("state: alert notification %d: invalid destination %q", i, d)
			}
		}
	}

	if err := s.Recovery.validate(); err != nil {
		return err
	}
	if err := s.validateHoldState(ids); err != nil {
		return err
	}
	if err := s.validateSets(ids); err != nil {
		return err
	}
	return s.validateDevices(own, keys, ids)
}

// validate checks the alert settings' ranges. It never includes the
// webhook URL or the password in its errors.
func (a AlertSettings) validate() error {
	if a.UnreachableAfter < 0 || a.SnapshotMaxAge < 0 {
		return errors.New("state: alert thresholds must not be negative")
	}
	if a.UnreachableAfter%time.Second != 0 || a.SnapshotMaxAge%time.Second != 0 {
		return errors.New("state: alert thresholds must be whole seconds")
	}
	if a.QuotaPercent < 0 || a.QuotaPercent > 100 {
		return errors.New("state: settings.alerts.quota_percent must be from 0 to 100")
	}
	return nil
}

// validate checks a pairing's health record.
func (h Health) validate() error {
	if len(h.InitializedSeen) > MaxInitializedSeen {
		return fmt.Errorf("health: %d initialized_seen entries, at most %d", len(h.InitializedSeen), MaxInitializedSeen)
	}
	if len(h.ActiveAlerts) > MaxActiveAlerts {
		return fmt.Errorf("health: %d active alerts, at most %d", len(h.ActiveAlerts), MaxActiveAlerts)
	}
	seen := map[string]bool{}
	for _, a := range h.ActiveAlerts {
		if a.Condition == "" {
			return errors.New("active alert without a condition")
		}
		k := a.Condition + "/" + a.Repository
		if seen[k] {
			return fmt.Errorf("duplicate active alert %s", k)
		}
		seen[k] = true
	}
	return validateScrub(h.Scrub)
}

// Name is the friend's name for the user: the alias the owner gave it
// (contracts §33), else the display name it announced when pairing.
func (p Pairing) Name() string {
	if p.Alias != "" {
		return p.Alias
	}
	return p.PartnerDisplayName
}
