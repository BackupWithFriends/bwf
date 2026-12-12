package state

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// Schema v8 (contracts §24.14): the laptop app, slice 1. A data directory
// has a role: a box (as before) or a device (a laptop that backs up to its
// home box). A box records its enrolled devices and pending enrolments; a
// device records its link to its box and its own backup settings.

// Roles and device limits (contracts §24.2, §24.14.1).
const (
	RoleBox    = "box"
	RoleDevice = "device"

	// MaxDeviceSets is the most device sets per box, with or without a
	// device (contracts §25.4). It is a technical ceiling against resource
	// abuse, not a product limit: it bounds the enrolled devices too (one
	// set each). It replaces slice 1's 32 devices.
	MaxDeviceSets = 1024
	// MaxDeviceWindow bounds a device's backup window (its schedule's
	// jitter, contracts §25.5); a box set's jitter stays at most
	// MaxScheduleJitter.
	MaxDeviceWindow = 12 * time.Hour
	// MaxPendingEnrolments is the most enrolments waiting at once.
	MaxPendingEnrolments = 4
	// MaxDeviceRuns is how many session runs the box keeps per device.
	MaxDeviceRuns = 10
	// MaxDeviceHistory is how many runs a device keeps in its history.
	MaxDeviceHistory = 50
	// MaxBoxCandidates bounds the box candidates a device persists.
	MaxBoxCandidates = 8
	// DefaultDeviceBackupOldDays is the device_backup_old alert's default.
	DefaultDeviceBackupOldDays = 7
	// MaxDeviceBackupOldDays bounds the alert's period.
	MaxDeviceBackupOldDays = 365
	// DefaultDeviceWebListen is the web UI's listen default on a device:
	// loopback only (contracts §24.13.1).
	DefaultDeviceWebListen = "127.0.0.1:8420"

	SetSourceBox    = "box"
	SetSourceDevice = "device"
)

// Device link states (contracts §24.3.6). They are also the localapi
// values.
const (
	LinkConfirmNeeded = "confirm_needed"
	LinkWaitingBox    = "waiting_box"
	LinkActive        = "active"
	LinkRevoked       = "revoked"
)

// Values of a device run (box side) and of the device's history.
const (
	DeviceRunBackup = "backup"
	DeviceRunRead   = "read"

	RunResultOK        = "ok"
	RunResultWarning   = "warning"
	RunResultFailed    = "failed"
	RunResultCancelled = "cancelled"

	HistoryScheduled = "scheduled"
	HistoryCatchUp   = "catch_up"
	HistoryNow       = "now"
	HistoryRetry     = "retry"
)

// EnrolRoot is the HKDF output of a device code's secret (contracts §29),
// kept by the box instead of the code. A secret (§0.3); it
// mirrors pairing.EnrolRoot (internal/state may not import pairing).
type EnrolRoot [32]byte

const redactedEnrolRoot = "(enrolment root)"

func (r EnrolRoot) IsZero() bool                  { return r == EnrolRoot{} }
func (r EnrolRoot) String() string                { return redactedEnrolRoot }
func (r EnrolRoot) Format(f fmt.State, verb rune) { io.WriteString(f, redactedEnrolRoot) }
func (r EnrolRoot) LogValue() slog.Value          { return slog.StringValue(redactedEnrolRoot) }
func (r EnrolRoot) MarshalText() ([]byte, error)  { return []byte(redactedEnrolRoot), nil }
func (r EnrolRoot) Base64Secret() string          { return base64.StdEncoding.EncodeToString(r[:]) }
func ParseEnrolRoot(s string) (EnrolRoot, error) {
	var r EnrolRoot
	if err := decodeSecret(s, r[:]); err != nil {
		return EnrolRoot{}, errors.New("enrol_root: " + err.Error())
	}
	return r, nil
}

// Device is one enrolled device, on its box (contracts §24.14.1).
type Device struct {
	ID           string // local, 32 hex
	Name         string // unique among devices, enrolments and set labels; = its set's label
	PublicKey    tunnel.PublicKey
	DeviceSecret PairSecret // the link's root secret (secret)
	Rendezvous   string     // the enrolment's rendezvous
	ProtoVersion int        // the enrolment protocol agreed
	SetID        string     // its device set
	Software     string
	OS           string
	Arch         string
	CreatedAt    time.Time
	EnrolledAt   time.Time
	// FirstConnectedAt and LastSeenAt: zero until the device connects.
	// LastSeenAt is persisted at most every 10 minutes, at revoke and at
	// stop (contracts §24.5.1).
	FirstConnectedAt   time.Time
	LastSeenAt         time.Time
	ConfirmedEndpoint  string // last authenticated address, "" if none
	OurBlobCounter     uint64
	PartnerBlobCounter uint64
	// BackupOldDays: -1 off, 0 the box setting, 1..365 (contracts §24.8.5).
	BackupOldDays int
	// QuotaBytes: 0 = none (contracts §24.7.5).
	QuotaBytes uint64
	// Runs are the device's last sessions, newest first (§24.8.3).
	Runs []DeviceRun
	// JoinNoticeDismissedAt (schema v10, contracts §29): when the owner
	// dismissed "X joined"; zero while it shows (JoinNoticeDays after
	// EnrolledAt).
	JoinNoticeDismissedAt time.Time
	// ConfirmNeeded (schema v10, contracts §29.12): the device joined
	// with a code that continues an earlier set; it gets no session (so
	// not the set's password) until the owner confirms it, at the latest
	// ConfirmBy, after which the box revokes it.
	ConfirmNeeded bool
}

// JoinNotice says whether the box still shows that the device joined. A
// device that waits for confirmation always shows.
func (d *Device) JoinNotice(now time.Time) bool {
	if d.ConfirmNeeded {
		return true
	}
	return d.JoinNoticeDismissedAt.IsZero() && now.Before(d.EnrolledAt.AddDate(0, 0, JoinNoticeDays))
}

// ConfirmBy is when an unconfirmed device is revoked.
func (d *Device) ConfirmBy() time.Time { return d.EnrolledAt.AddDate(0, 0, ConfirmDays) }

// DeviceRun is one session of a device, as the box recorded it.
type DeviceRun struct {
	StartedAt    time.Time
	EndedAt      time.Time
	Kind         string // DeviceRunBackup | DeviceRunRead
	Result       string // ok | warning | failed | cancelled
	Snapshot     string // 64 hex or ""
	FilesNew     int64
	FilesChanged int64
	BytesAdded   int64
	Error        string
	Warning      string
}

// PendingEnrolment is a device code waiting for its device, or a device's
// reply waiting for the box owner's confirmation (contracts §24.3.5).
type PendingEnrolment struct {
	ID           string
	Name         string
	SetID        string   // reattach target, or ""
	AllFriends   bool     // for a new set
	Destinations []string // pairing ids, for a new set
	EnrolRoot    EnrolRoot
	ShareA       SecretShare
	MessageA     []byte
	Rendezvous   string
	CreatedAt    time.Time
	ExpiresAt    time.Time
	Candidate    *EnrolCandidate // nil while waiting
	// QuotaBytes (schema v9, contracts §25.2) is the new device's storage
	// limit, resolved at add (the request's, else the box's default for
	// new devices): 0 = none. The confirm copies it to the device.
	QuotaBytes uint64
}

// EnrolCandidate is the device that answered a code.
type EnrolCandidate struct {
	PublicKey    tunnel.PublicKey
	DeviceSecret PairSecret // secret
	ProtoVersion int
	Software     string
	OS           string
	Arch         string
	ReceivedAt   time.Time
}

// DeviceLink is a device's link to its box (device role).
type DeviceLink struct {
	State              string
	BoxPublicKey       tunnel.PublicKey
	BoxName            string
	DeviceName         string
	DeviceSecret       PairSecret // secret
	Rendezvous         string
	ProtoVersion       int
	SetID              string
	CreatedAt          time.Time
	ExpiresAt          time.Time // confirm_needed only
	ConfirmedAt        time.Time
	FirstConnectedAt   time.Time
	LastSeenAt         time.Time
	RevokedAt          time.Time
	OurBlobCounter     uint64
	PartnerBlobCounter uint64
	BoxCandidates      []BoxCandidate
	ConfirmedEndpoint  string
	Setup              *DeviceSetup // until slot b is posted
}

// BoxCandidate is one address of the box from its last accepted blob.
type BoxCandidate struct {
	Addr   string
	Source string // manual | observed | portmap | local
}

// DeviceSetup holds the sealed slot b until it is posted.
type DeviceSetup struct {
	MessageB []byte
}

// DeviceConfig is a device's own backup settings and record (device role).
type DeviceConfig struct {
	Sources  []string
	Excludes []string
	Schedule Schedule
	Paused   bool
	Run      DeviceRunState
	History  []DeviceHistoryEntry // newest first
}

// DeviceRunState is the device's persistent run record (§24.9.5).
type DeviceRunState struct {
	LastRunAt      time.Time
	LastSuccessAt  time.Time
	LastError      string
	Warning        string
	MissingSources []string
}

// DeviceHistoryEntry is one run in the device's history.
type DeviceHistoryEntry struct {
	ID           string
	Kind         string // scheduled | catch_up | now | retry
	StartedAt    time.Time
	EndedAt      time.Time
	Result       string // ok | warning | failed | cancelled
	Snapshot     string
	FilesNew     int64
	FilesChanged int64
	BytesAdded   int64
	Error        string
	Warning      string
}

// IsDevice reports whether the state belongs to a device.
func (s *State) IsDevice() bool { return s.Role == RoleDevice }

// Device returns a pointer into s to the device with the given id.
func (s *State) DeviceByID(id string) (*Device, bool) {
	for i := range s.Devices {
		if s.Devices[i].ID == id {
			return &s.Devices[i], true
		}
	}
	return nil, false
}

// PendingEnrolment returns a pointer into s to the enrolment with the
// given id.
func (s *State) PendingEnrolmentByID(id string) (*PendingEnrolment, bool) {
	for i := range s.PendingEnrolments {
		if s.PendingEnrolments[i].ID == id {
			return &s.PendingEnrolments[i], true
		}
	}
	return nil, false
}

// DeviceForSet returns the device that writes the given set, if any.
func (s *State) DeviceForSet(setID string) (*Device, bool) {
	for i := range s.Devices {
		if s.Devices[i].SetID == setID {
			return &s.Devices[i], true
		}
	}
	return nil, false
}

// RemoveDevice removes the device with the given id and, in the same
// change, clears its set's device_id and sets device_revoked_at to now.
// Every path that removes a device must use it, or Validate fails.
func (s *State) RemoveDevice(id string, now time.Time) bool {
	i := slices.IndexFunc(s.Devices, func(d Device) bool { return d.ID == id })
	if i < 0 {
		return false
	}
	setID := s.Devices[i].SetID
	s.Devices = slices.Delete(s.Devices, i, i+1)
	if b, ok := s.BackupSet(setID); ok && b.DeviceID == id {
		b.DeviceID = ""
		b.DeviceRevokedAt = now.UTC()
	}
	return true
}

// IsDeviceSet reports whether the set is written by a device.
func (b *BackupSet) IsDeviceSet() bool { return b.Source == SetSourceDevice }

// DeviceBackupOldDaysInForce returns the device_backup_old period that
// applies to a device (0 = off): its own value when 1..365, -1 = off, and
// 0 = the box setting.
func (s *State) DeviceBackupOldDaysInForce(d *Device) int {
	switch {
	case d.BackupOldDays > 0:
		return d.BackupOldDays
	case d.BackupOldDays < 0:
		return 0
	}
	return s.Settings.Alerts.DeviceBackupOldDays
}

// AddDeviceRun puts r first in the device's runs, keeping at most
// MaxDeviceRuns.
func (d *Device) AddDeviceRun(r DeviceRun) {
	d.Runs = append([]DeviceRun{r}, d.Runs...)
	if len(d.Runs) > MaxDeviceRuns {
		d.Runs = d.Runs[:MaxDeviceRuns]
	}
}

// AddHistory puts e first in the device's history, keeping at most
// MaxDeviceHistory.
func (c *DeviceConfig) AddHistory(e DeviceHistoryEntry) {
	c.History = append([]DeviceHistoryEntry{e}, c.History...)
	if len(c.History) > MaxDeviceHistory {
		c.History = c.History[:MaxDeviceHistory]
	}
}

// ConvertToDevice turns an empty box state into a device state (contracts
// §24.2.1): it reports false and changes nothing when the box is not
// empty. The box-only settings go back to their defaults and the web UI
// listens on loopback.
func (s *State) ConvertToDevice() bool {
	if s.Role == RoleDevice {
		return true
	}
	if !s.EmptyBox() {
		return false
	}
	s.Role = RoleDevice
	s.Settings.ManualEndpoint = ""
	s.Settings.LocalEndpoint = ""
	s.Settings.ForwarderBind = DefaultForwarderBind
	s.Settings.ForwarderFirstPort = DefaultForwarderFirstPort
	s.Settings.MaxSetsPerFriend = DefaultMaxSetsPerFriend
	s.Settings.UnpairGraceDays = DefaultUnpairGraceDays
	s.Settings.DeviceStoreCapBytes = 0
	s.Settings.DeviceDefaultQuotaBytes = 0
	s.Settings.Alerts = DefaultAlertSettings()
	s.Settings.Web.Listen = DefaultDeviceWebListen
	s.AlertOutbox = nil
	s.RetiredBlobs = nil
	return true
}

// EmptyBox reports whether this is a box state that ConvertToDevice
// would convert: a box with no friends, invites, sets, devices,
// enrolments, household key or set purges.
func (s *State) EmptyBox() bool {
	return s.Role != RoleDevice && len(s.Pairings) == 0 && len(s.PendingInvites) == 0 && len(s.Sets) == 0 &&
		len(s.Devices) == 0 && len(s.PendingEnrolments) == 0 && s.Recovery.HouseholdKey.IsZero() && len(s.SetPurges) == 0
}

// cloneDevices deep-copies the v8 slices and pointers.
func (s *State) cloneDevices(c *State) {
	c.Devices = slices.Clone(s.Devices)
	for i := range c.Devices {
		c.Devices[i].Runs = slices.Clone(c.Devices[i].Runs)
	}
	c.PendingEnrolments = slices.Clone(s.PendingEnrolments)
	for i := range c.PendingEnrolments {
		p := &c.PendingEnrolments[i]
		p.Destinations = slices.Clone(p.Destinations)
		p.MessageA = slices.Clone(p.MessageA)
		if p.Candidate != nil {
			cp := *p.Candidate
			p.Candidate = &cp
		}
	}
	if s.DeviceLink != nil {
		l := *s.DeviceLink
		l.BoxCandidates = slices.Clone(l.BoxCandidates)
		if l.Setup != nil {
			su := DeviceSetup{MessageB: slices.Clone(l.Setup.MessageB)}
			l.Setup = &su
		}
		c.DeviceLink = &l
	}
	if s.Device != nil {
		d := *s.Device
		d.Sources = slices.Clone(d.Sources)
		d.Excludes = slices.Clone(d.Excludes)
		d.Run.MissingSources = slices.Clone(d.Run.MissingSources)
		d.History = slices.Clone(d.History)
		c.Device = &d
	}
}

// ---------------------------------------------------------------------------
// Validation (contracts §24.14.2)

var validRunResults = []string{RunResultOK, RunResultWarning, RunResultFailed, RunResultCancelled}

func validHexID64(s string) bool { return s == "" || validObjectID(s) }

// validateDevices checks the v8 rules. own is this machine's key; partner
// keys are the pairings' keys.
func (s *State) validateDevices(own tunnel.PublicKey, partnerKeys map[tunnel.PublicKey]bool, pairingIDs map[string]bool) error {
	switch s.Role {
	case RoleBox, "": // "" is a box built in code
		if s.DeviceLink != nil || s.Device != nil {
			return errors.New("state: device_link and device must be null on a box")
		}
	case RoleDevice:
		if len(s.Pairings) > 0 || len(s.PendingInvites) > 0 || len(s.Sets) > 0 || len(s.Devices) > 0 ||
			len(s.PendingEnrolments) > 0 || len(s.SetPurges) > 0 || len(s.AlertOutbox) > 0 ||
			len(s.RetiredBlobs) > 0 || !s.Recovery.HouseholdKey.IsZero() {
			return errors.New("state: a device has no pairings, invites, sets, devices, enrolments, set purges, alert outbox, retired blobs or household key")
		}
	default:
		return fmt.Errorf("state: role must be %q or %q", RoleBox, RoleDevice)
	}
	if err := validateLocalEndpoint(s.Settings.LocalEndpoint); err != nil {
		return err
	}
	if d := s.Settings.Alerts.DeviceBackupOldDays; d < 0 || d > MaxDeviceBackupOldDays {
		return fmt.Errorf("state: settings.alerts.device_backup_old_days must be from 0 to %d", MaxDeviceBackupOldDays)
	}
	if s.Role == RoleDevice {
		if err := CheckDeviceWebListen(s.Settings.Web.Listen); err != nil {
			return fmt.Errorf("state: settings.web.listen: %w", err)
		}
	}
	if len(s.PendingEnrolments) > MaxPendingEnrolments {
		return fmt.Errorf("state: at most %d pending enrolments", MaxPendingEnrolments)
	}
	if s.Settings.DeviceDefaultQuotaBytes > MaxQuotaBytes {
		return fmt.Errorf("state: settings.device_default_quota_bytes is above %d", uint64(MaxQuotaBytes))
	}
	for i, p := range s.PendingEnrolments {
		if p.QuotaBytes > MaxQuotaBytes {
			return fmt.Errorf("state: pending enrolment %d: quota_bytes is above %d", i, uint64(MaxQuotaBytes))
		}
	}
	ids := map[string]bool{}
	var names []string
	keys := map[tunnel.PublicKey]bool{}
	nameTaken := func(n string) bool {
		return slices.ContainsFunc(names, func(o string) bool { return strings.EqualFold(o, n) })
	}
	checkKey := func(k tunnel.PublicKey) error {
		switch {
		case k.IsZero():
			return errors.New("public key is not set")
		case k == own:
			return errors.New("public key is this box's own key")
		case partnerKeys[k]:
			return errors.New("public key is a partner's key")
		case keys[k]:
			return errors.New("duplicate public key")
		}
		keys[k] = true
		return nil
	}
	for i := range s.Devices {
		d := &s.Devices[i]
		fail := func(format string, args ...any) error {
			return fmt.Errorf("state: device %d: "+format, append([]any{i}, args...)...)
		}
		if !validID(d.ID) || ids[d.ID] {
			return fail("id must be 32 lowercase hex characters and unique")
		}
		ids[d.ID] = true
		if !ValidSetLabel(d.Name) || strings.TrimSpace(d.Name) != d.Name {
			return fail("invalid name")
		}
		if nameTaken(d.Name) {
			return fail("name is used twice")
		}
		names = append(names, d.Name)
		if err := checkKey(d.PublicKey); err != nil {
			return fail("%v", err)
		}
		if d.DeviceSecret.IsZero() {
			return fail("device secret is not set")
		}
		if d.Rendezvous == "" {
			return fail("rendezvous is empty")
		}
		b, ok := s.BackupSet(d.SetID)
		if !ok || !b.IsDeviceSet() || b.DeviceID != d.ID {
			return fail("set_id must name a device set whose device_id is this device")
		}
		if d.BackupOldDays < -1 || d.BackupOldDays > MaxDeviceBackupOldDays {
			return fail("backup_old_days must be -1, 0 or 1..%d", MaxDeviceBackupOldDays)
		}
		if d.CreatedAt.IsZero() || d.EnrolledAt.IsZero() {
			return fail("created_at and enrolled_at must be set")
		}
		if d.OurBlobCounter > maxCounter || d.PartnerBlobCounter > maxCounter {
			return fail("blob counter out of range")
		}
		if len(d.Runs) > MaxDeviceRuns {
			return fail("at most %d runs", MaxDeviceRuns)
		}
		for _, r := range d.Runs {
			if (r.Kind != DeviceRunBackup && r.Kind != DeviceRunRead) || !slices.Contains(validRunResults, r.Result) || !validHexID64(r.Snapshot) {
				return fail("a run has an unknown kind, result or snapshot")
			}
		}
	}
	for i := range s.PendingEnrolments {
		p := &s.PendingEnrolments[i]
		fail := func(format string, args ...any) error {
			return fmt.Errorf("state: pending enrolment %d: "+format, append([]any{i}, args...)...)
		}
		if !validID(p.ID) || ids[p.ID] {
			return fail("id must be 32 lowercase hex characters and unique")
		}
		ids[p.ID] = true
		if !ValidSetLabel(p.Name) || strings.TrimSpace(p.Name) != p.Name {
			return fail("invalid name")
		}
		if nameTaken(p.Name) {
			return fail("name is used twice")
		}
		names = append(names, p.Name)
		if p.SetID != "" {
			b, ok := s.BackupSet(p.SetID)
			if !ok || !b.IsDeviceSet() || b.DeviceID != "" {
				return fail("set_id must name a device set without a device")
			}
			if p.AllFriends || len(p.Destinations) > 0 {
				return fail("a reattach has no destinations")
			}
		}
		if p.AllFriends && len(p.Destinations) > 0 {
			return fail("destinations must be empty with all_friends")
		}
		for j, id := range p.Destinations {
			if !pairingIDs[id] || slices.Contains(p.Destinations[:j], id) {
				return fail("a destination names no pairing, or one twice")
			}
		}
		if p.EnrolRoot.IsZero() || p.ShareA.IsZero() {
			return fail("enrol_root or share_a is not set")
		}
		if len(p.MessageA) < 41 || len(p.MessageA) > 4096 {
			return fail("message_a must be 41 to 4096 bytes")
		}
		if p.Rendezvous == "" {
			return fail("rendezvous is empty")
		}
		if p.CreatedAt.IsZero() || !p.ExpiresAt.After(p.CreatedAt) {
			return fail("expires_at must be after created_at")
		}
		if c := p.Candidate; c != nil {
			if err := checkKey(c.PublicKey); err != nil {
				return fail("candidate %v", err)
			}
			if c.DeviceSecret.IsZero() || c.ReceivedAt.IsZero() {
				return fail("candidate device secret or received_at is not set")
			}
		}
	}
	// Names are also unique against set labels, except a device's own set.
	for _, b := range s.Sets {
		if b.IsDeviceSet() && b.DeviceID != "" {
			continue
		}
		for _, p := range s.PendingEnrolments {
			if strings.EqualFold(p.Name, b.Label) && p.SetID != b.ID {
				return fmt.Errorf("state: pending enrolment name %q is a set's label", p.Name)
			}
		}
	}
	if l := s.DeviceLink; l != nil {
		if s.Role != RoleDevice {
			return errors.New("state: device_link on a box")
		}
		if err := l.validate(own); err != nil {
			return err
		}
	}
	if c := s.Device; c != nil {
		if err := c.validate(); err != nil {
			return err
		}
	}
	return nil
}

// maxCounter is 2^53-1, the largest blob counter (contracts §9.2).
const maxCounter = 1<<53 - 1

func (l *DeviceLink) validate(own tunnel.PublicKey) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("state: device_link: "+format, args...)
	}
	switch l.State {
	case LinkConfirmNeeded, LinkWaitingBox, LinkActive, LinkRevoked:
	default:
		return fail("invalid state %q", l.State)
	}
	if l.BoxPublicKey.IsZero() || l.BoxPublicKey == own {
		return fail("box public key is not set or is this device's own key")
	}
	if l.DeviceSecret.IsZero() {
		return fail("device secret is not set")
	}
	if l.Rendezvous == "" || l.CreatedAt.IsZero() {
		return fail("rendezvous or created_at is not set")
	}
	if (l.State == LinkConfirmNeeded) != !l.ExpiresAt.IsZero() {
		return fail("expires_at is set exactly in confirm_needed")
	}
	switch l.State {
	case LinkActive:
		if !validID(l.SetID) {
			return fail("set_id must be set while active")
		}
	case LinkConfirmNeeded, LinkWaitingBox:
		if l.SetID != "" {
			return fail("set_id is set only once active")
		}
	case LinkRevoked:
		if l.SetID != "" && !validID(l.SetID) {
			return fail("invalid set_id")
		}
	}
	if l.Setup != nil && l.State != LinkConfirmNeeded {
		return fail("setup only in confirm_needed")
	}
	if len(l.BoxCandidates) > MaxBoxCandidates {
		return fail("at most %d box candidates", MaxBoxCandidates)
	}
	for _, c := range l.BoxCandidates {
		if !validBoxCandidate(c) {
			return fail("a box candidate is not valid")
		}
	}
	if l.OurBlobCounter > maxCounter || l.PartnerBlobCounter > maxCounter {
		return fail("blob counter out of range")
	}
	return nil
}

// validBoxCandidate checks a persisted candidate: an IP literal host:port
// for every source, or a DNS name for a manual one (contracts §5.1).
func validBoxCandidate(c BoxCandidate) bool {
	switch c.Source {
	case "observed", "portmap", "local":
		ap, err := netip.ParseAddrPort(c.Addr)
		return err == nil && ap.Port() != 0 && ap.Addr().Zone() == ""
	case "manual":
		return c.Addr != "" && len(c.Addr) <= 260 && strings.LastIndexByte(c.Addr, ':') > 0
	}
	return false
}

func (c *DeviceConfig) validate() error {
	if len(c.Sources) > MaxSetSources {
		return fmt.Errorf("state: device: sources: at most %d paths", MaxSetSources)
	}
	for j, p := range c.Sources {
		if err := ValidateSource(p); err != nil {
			return fmt.Errorf("state: device: sources: %v", err)
		}
		if slices.Contains(c.Sources[:j], p) {
			return errors.New("state: device: sources: a path is listed twice")
		}
	}
	if len(c.Excludes) > MaxSetExcludes {
		return fmt.Errorf("state: device: excludes: at most %d patterns", MaxSetExcludes)
	}
	for _, x := range c.Excludes {
		if err := ValidateExclude(x); err != nil {
			return fmt.Errorf("state: device: excludes: %v", err)
		}
	}
	if err := c.Schedule.ValidateDevice(); err != nil {
		return fmt.Errorf("state: device: schedule: %v", err)
	}
	if len(c.History) > MaxDeviceHistory {
		return fmt.Errorf("state: device: at most %d history entries", MaxDeviceHistory)
	}
	for _, h := range c.History {
		switch h.Kind {
		case HistoryScheduled, HistoryCatchUp, HistoryNow, HistoryRetry:
		default:
			return errors.New("state: device: a history entry has an unknown kind")
		}
		if !slices.Contains(validRunResults, h.Result) || !validHexID64(h.Snapshot) {
			return errors.New("state: device: a history entry has an unknown result or snapshot")
		}
	}
	return nil
}

// validateLocalEndpoint: "" or an IP literal host:port (no name, no zone).
func validateLocalEndpoint(s string) error {
	if s == "" {
		return nil
	}
	ap, err := netip.ParseAddrPort(s)
	if err != nil || ap.Port() == 0 || ap.Addr().Zone() != "" || ap.Addr().IsUnspecified() || ap.Addr().IsMulticast() {
		return errors.New("state: settings.local_endpoint must be an IP address with a port, such as 192.168.1.10:41820")
	}
	return nil
}

// CheckLocalEndpoint is validateLocalEndpoint for the daemon's settings
// route.
func CheckLocalEndpoint(s string) error { return validateLocalEndpoint(s) }

// validateSetDevice checks a set's v8 fields (contracts §24.8.1).
func (s *State) validateSetDevice(b *BackupSet) error {
	switch b.Source {
	case SetSourceBox, "": // "" is a box set built in code
		if b.DeviceID != "" || !b.DeviceRevokedAt.IsZero() {
			return errors.New("device_id and device_revoked_at are for device sets")
		}
		if len(b.Sources) < 1 || len(b.Sources) > MaxSetSources {
			return fmt.Errorf("sources: 1 to %d paths", MaxSetSources)
		}
	case SetSourceDevice:
		if len(b.Sources) > 0 || len(b.Excludes) > 0 {
			return errors.New("a device set has no sources or excludes")
		}
		if b.DeviceID != "" {
			d, ok := s.DeviceByID(b.DeviceID)
			if !ok || d.SetID != b.ID {
				return errors.New("device_id names no device of this set")
			}
			if !b.DeviceRevokedAt.IsZero() {
				return errors.New("device_revoked_at is set on a set that has a device")
			}
		}
	default:
		return fmt.Errorf("source must be %q or %q", SetSourceBox, SetSourceDevice)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Disk form

type diskDevice struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	PublicKey          string          `json:"public_key"`
	DeviceSecret       string          `json:"device_secret"` // secret
	Rendezvous         string          `json:"rendezvous"`
	ProtoVersion       int             `json:"proto_version"`
	SetID              string          `json:"set_id"`
	Software           string          `json:"software"`
	OS                 string          `json:"os"`
	Arch               string          `json:"arch"`
	CreatedAt          string          `json:"created_at"`
	EnrolledAt         string          `json:"enrolled_at"`
	FirstConnectedAt   *string         `json:"first_connected_at"`
	LastSeenAt         *string         `json:"last_seen_at"`
	ConfirmedEndpoint  string          `json:"confirmed_endpoint"`
	OurBlobCounter     uint64          `json:"our_blob_counter"`
	PartnerBlobCounter uint64          `json:"partner_blob_counter"`
	BackupOldDays      int             `json:"backup_old_days"`
	QuotaBytes         uint64          `json:"quota_bytes"`
	Runs               []diskDeviceRun `json:"runs"`
	// v10 (contracts §29).
	JoinNoticeDismissedAt *string `json:"join_notice_dismissed_at"`
	ConfirmNeeded         bool    `json:"confirm_needed,omitempty"`
}

type diskDeviceRun struct {
	StartedAt    string `json:"started_at"`
	EndedAt      string `json:"ended_at,omitempty"`
	Kind         string `json:"kind"`
	Result       string `json:"result"`
	Snapshot     string `json:"snapshot,omitempty"`
	FilesNew     int64  `json:"files_new"`
	FilesChanged int64  `json:"files_changed"`
	BytesAdded   int64  `json:"bytes_added"`
	Error        string `json:"error,omitempty"`
	Warning      string `json:"warning,omitempty"`
}

type diskPendingEnrolment struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	SetID        string              `json:"set_id"`
	AllFriends   bool                `json:"all_friends"`
	Destinations []string            `json:"destinations"`
	EnrolRoot    string              `json:"enrol_root"` // secret
	ShareA       string              `json:"share_a"`    // secret
	MessageA     string              `json:"message_a"`
	Rendezvous   string              `json:"rendezvous"`
	CreatedAt    string              `json:"created_at"`
	ExpiresAt    string              `json:"expires_at"`
	Candidate    *diskEnrolCandidate `json:"candidate"`
	QuotaBytes   uint64              `json:"quota_bytes"` // v9
}

type diskEnrolCandidate struct {
	PublicKey    string `json:"public_key"`
	DeviceSecret string `json:"device_secret"` // secret
	ProtoVersion int    `json:"proto_version"`
	Software     string `json:"software"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	ReceivedAt   string `json:"received_at"`
}

type diskDeviceLink struct {
	State              string             `json:"state"`
	BoxPublicKey       string             `json:"box_public_key"`
	BoxName            string             `json:"box_name"`
	DeviceName         string             `json:"device_name"`
	DeviceSecret       string             `json:"device_secret"` // secret
	Rendezvous         string             `json:"rendezvous"`
	ProtoVersion       int                `json:"proto_version"`
	SetID              string             `json:"set_id"`
	CreatedAt          string             `json:"created_at"`
	ExpiresAt          *string            `json:"expires_at"`
	ConfirmedAt        *string            `json:"confirmed_at"`
	FirstConnectedAt   *string            `json:"first_connected_at"`
	LastSeenAt         *string            `json:"last_seen_at"`
	RevokedAt          *string            `json:"revoked_at"`
	OurBlobCounter     uint64             `json:"our_blob_counter"`
	PartnerBlobCounter uint64             `json:"partner_blob_counter"`
	BoxCandidates      []diskBoxCandidate `json:"box_candidates"`
	ConfirmedEndpoint  string             `json:"confirmed_endpoint"`
	Setup              *diskDeviceSetup   `json:"setup"`
}

type diskBoxCandidate struct {
	Addr   string `json:"addr"`
	Source string `json:"source"`
}

type diskDeviceSetup struct {
	MessageB string `json:"message_b"`
}

type diskDeviceConfig struct {
	Sources  []string           `json:"sources"`
	Excludes []string           `json:"excludes"`
	Schedule diskSchedule       `json:"schedule"`
	Paused   bool               `json:"paused"`
	Run      diskDeviceRunState `json:"run"`
	History  []diskHistoryEntry `json:"history"`
}

type diskDeviceRunState struct {
	LastRunAt      *string  `json:"last_run_at"`
	LastSuccessAt  *string  `json:"last_success_at"`
	LastError      string   `json:"last_error"`
	Warning        string   `json:"warning"`
	MissingSources []string `json:"missing_sources"`
}

type diskHistoryEntry struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	StartedAt    string `json:"started_at"`
	EndedAt      string `json:"ended_at,omitempty"`
	Result       string `json:"result"`
	Snapshot     string `json:"snapshot,omitempty"`
	FilesNew     int64  `json:"files_new"`
	FilesChanged int64  `json:"files_changed"`
	BytesAdded   int64  `json:"bytes_added"`
	Error        string `json:"error,omitempty"`
	Warning      string `json:"warning,omitempty"`
}

// nullTime is a time written as null when zero.
func nullTime(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := formatTime(t)
	return &s
}

func parseNullTime(p *string) (time.Time, error) {
	if p == nil {
		return time.Time{}, nil
	}
	return parseOptTime(*p)
}

func encodeDeviceRun(r DeviceRun) diskDeviceRun {
	return diskDeviceRun{
		StartedAt: formatTime(r.StartedAt), EndedAt: formatOptTime(r.EndedAt), Kind: r.Kind, Result: r.Result,
		Snapshot: r.Snapshot, FilesNew: r.FilesNew, FilesChanged: r.FilesChanged, BytesAdded: r.BytesAdded,
		Error: r.Error, Warning: r.Warning,
	}
}

func decodeDeviceRun(d diskDeviceRun) (DeviceRun, error) {
	r := DeviceRun{Kind: d.Kind, Result: d.Result, Snapshot: d.Snapshot, FilesNew: d.FilesNew,
		FilesChanged: d.FilesChanged, BytesAdded: d.BytesAdded, Error: d.Error, Warning: d.Warning}
	var err error
	if r.StartedAt, err = parseTime(d.StartedAt); err != nil {
		return r, fmt.Errorf("started_at: %w", err)
	}
	if r.EndedAt, err = parseOptTime(d.EndedAt); err != nil {
		return r, fmt.Errorf("ended_at: %w", err)
	}
	return r, nil
}

func encodeDevices(s *State, d *diskState) {
	d.Role = s.Role
	if d.Role == "" {
		d.Role = RoleBox
	}
	d.Devices = []diskDevice{}
	for _, v := range s.Devices {
		dd := diskDevice{
			ID: v.ID, Name: v.Name, PublicKey: v.PublicKey.String(), DeviceSecret: v.DeviceSecret.Base64Secret(),
			Rendezvous: v.Rendezvous, ProtoVersion: v.ProtoVersion, SetID: v.SetID, Software: v.Software,
			OS: v.OS, Arch: v.Arch, CreatedAt: formatTime(v.CreatedAt), EnrolledAt: formatTime(v.EnrolledAt),
			FirstConnectedAt: nullTime(v.FirstConnectedAt), LastSeenAt: nullTime(v.LastSeenAt),
			ConfirmedEndpoint: v.ConfirmedEndpoint, OurBlobCounter: v.OurBlobCounter,
			PartnerBlobCounter: v.PartnerBlobCounter, BackupOldDays: v.BackupOldDays, QuotaBytes: v.QuotaBytes,
			Runs: []diskDeviceRun{}, JoinNoticeDismissedAt: nullTime(v.JoinNoticeDismissedAt), ConfirmNeeded: v.ConfirmNeeded,
		}
		for _, r := range v.Runs {
			dd.Runs = append(dd.Runs, encodeDeviceRun(r))
		}
		d.Devices = append(d.Devices, dd)
	}
	d.PendingEnrolments = []diskPendingEnrolment{}
	for _, p := range s.PendingEnrolments {
		dp := diskPendingEnrolment{
			ID: p.ID, Name: p.Name, SetID: p.SetID, AllFriends: p.AllFriends, Destinations: nonNil(p.Destinations),
			EnrolRoot: p.EnrolRoot.Base64Secret(), ShareA: p.ShareA.Base64Secret(),
			MessageA: base64.StdEncoding.EncodeToString(p.MessageA), Rendezvous: p.Rendezvous,
			CreatedAt: formatTime(p.CreatedAt), ExpiresAt: formatTime(p.ExpiresAt),
			QuotaBytes: p.QuotaBytes,
		}
		if c := p.Candidate; c != nil {
			dp.Candidate = &diskEnrolCandidate{
				PublicKey: c.PublicKey.String(), DeviceSecret: c.DeviceSecret.Base64Secret(),
				ProtoVersion: c.ProtoVersion, Software: c.Software, OS: c.OS, Arch: c.Arch,
				ReceivedAt: formatTime(c.ReceivedAt),
			}
		}
		d.PendingEnrolments = append(d.PendingEnrolments, dp)
	}
	if l := s.DeviceLink; l != nil {
		dl := &diskDeviceLink{
			State: l.State, BoxPublicKey: l.BoxPublicKey.String(), BoxName: l.BoxName, DeviceName: l.DeviceName,
			DeviceSecret: l.DeviceSecret.Base64Secret(), Rendezvous: l.Rendezvous, ProtoVersion: l.ProtoVersion,
			SetID: l.SetID, CreatedAt: formatTime(l.CreatedAt), ExpiresAt: nullTime(l.ExpiresAt),
			ConfirmedAt: nullTime(l.ConfirmedAt), FirstConnectedAt: nullTime(l.FirstConnectedAt),
			LastSeenAt: nullTime(l.LastSeenAt), RevokedAt: nullTime(l.RevokedAt),
			OurBlobCounter: l.OurBlobCounter, PartnerBlobCounter: l.PartnerBlobCounter,
			BoxCandidates: []diskBoxCandidate{}, ConfirmedEndpoint: l.ConfirmedEndpoint,
		}
		for _, c := range l.BoxCandidates {
			dl.BoxCandidates = append(dl.BoxCandidates, diskBoxCandidate(c))
		}
		if l.Setup != nil {
			dl.Setup = &diskDeviceSetup{MessageB: base64.StdEncoding.EncodeToString(l.Setup.MessageB)}
		}
		d.DeviceLink = dl
	}
	if c := s.Device; c != nil {
		dc := &diskDeviceConfig{
			Sources: nonNil(c.Sources), Excludes: nonNil(c.Excludes),
			Schedule: diskSchedule{IntervalS: int64(c.Schedule.Interval / time.Second), At: c.Schedule.At,
				JitterS: int64(c.Schedule.Jitter / time.Second)},
			Paused: c.Paused,
			Run: diskDeviceRunState{LastRunAt: nullTime(c.Run.LastRunAt), LastSuccessAt: nullTime(c.Run.LastSuccessAt),
				LastError: c.Run.LastError, Warning: c.Run.Warning, MissingSources: nonNil(c.Run.MissingSources)},
			History: []diskHistoryEntry{},
		}
		for _, h := range c.History {
			dc.History = append(dc.History, diskHistoryEntry{
				ID: h.ID, Kind: h.Kind, StartedAt: formatTime(h.StartedAt), EndedAt: formatOptTime(h.EndedAt),
				Result: h.Result, Snapshot: h.Snapshot, FilesNew: h.FilesNew, FilesChanged: h.FilesChanged,
				BytesAdded: h.BytesAdded, Error: h.Error, Warning: h.Warning,
			})
		}
		d.Device = dc
	}
}

func decodeDevices(d *diskState, s *State) error {
	s.Role = d.Role
	var err error
	for i, dd := range d.Devices {
		v := Device{
			ID: dd.ID, Name: dd.Name, Rendezvous: dd.Rendezvous, ProtoVersion: dd.ProtoVersion, SetID: dd.SetID,
			Software: dd.Software, OS: dd.OS, Arch: dd.Arch, ConfirmedEndpoint: dd.ConfirmedEndpoint,
			OurBlobCounter: dd.OurBlobCounter, PartnerBlobCounter: dd.PartnerBlobCounter,
			BackupOldDays: dd.BackupOldDays, QuotaBytes: dd.QuotaBytes, ConfirmNeeded: dd.ConfirmNeeded,
		}
		fail := func(f string, err error) error { return fmt.Errorf("device %d: %s: %w", i, f, err) }
		if v.PublicKey, err = tunnel.ParsePublicKey(dd.PublicKey); err != nil {
			return fmt.Errorf("device %d: public_key: not a valid key", i)
		}
		if v.DeviceSecret, err = ParsePairSecret(dd.DeviceSecret); err != nil {
			return fmt.Errorf("device %d: device_secret: not valid", i)
		}
		if v.CreatedAt, err = parseTime(dd.CreatedAt); err != nil {
			return fail("created_at", err)
		}
		if v.EnrolledAt, err = parseTime(dd.EnrolledAt); err != nil {
			return fail("enrolled_at", err)
		}
		if v.FirstConnectedAt, err = parseNullTime(dd.FirstConnectedAt); err != nil {
			return fail("first_connected_at", err)
		}
		if v.LastSeenAt, err = parseNullTime(dd.LastSeenAt); err != nil {
			return fail("last_seen_at", err)
		}
		if v.JoinNoticeDismissedAt, err = parseNullTime(dd.JoinNoticeDismissedAt); err != nil {
			return fail("join_notice_dismissed_at", err)
		}
		for j, dr := range dd.Runs {
			r, err := decodeDeviceRun(dr)
			if err != nil {
				return fmt.Errorf("device %d run %d: %w", i, j, err)
			}
			v.Runs = append(v.Runs, r)
		}
		s.Devices = append(s.Devices, v)
	}
	for i, dp := range d.PendingEnrolments {
		p := PendingEnrolment{ID: dp.ID, Name: dp.Name, SetID: dp.SetID, AllFriends: dp.AllFriends, Rendezvous: dp.Rendezvous,
			QuotaBytes: dp.QuotaBytes}
		if len(dp.Destinations) > 0 {
			p.Destinations = dp.Destinations
		}
		fail := func(f string, err error) error { return fmt.Errorf("pending enrolment %d: %s: %w", i, f, err) }
		if p.EnrolRoot, err = ParseEnrolRoot(dp.EnrolRoot); err != nil {
			return fmt.Errorf("pending enrolment %d: enrol_root: not valid", i)
		}
		if p.ShareA, err = ParseSecretShare(dp.ShareA); err != nil {
			return fmt.Errorf("pending enrolment %d: share_a: not valid", i)
		}
		if p.MessageA, err = base64.StdEncoding.DecodeString(dp.MessageA); err != nil {
			return fmt.Errorf("pending enrolment %d: message_a: not valid base64", i)
		}
		if p.CreatedAt, err = parseTime(dp.CreatedAt); err != nil {
			return fail("created_at", err)
		}
		if p.ExpiresAt, err = parseTime(dp.ExpiresAt); err != nil {
			return fail("expires_at", err)
		}
		if dc := dp.Candidate; dc != nil {
			c := &EnrolCandidate{ProtoVersion: dc.ProtoVersion, Software: dc.Software, OS: dc.OS, Arch: dc.Arch}
			if c.PublicKey, err = tunnel.ParsePublicKey(dc.PublicKey); err != nil {
				return fmt.Errorf("pending enrolment %d: candidate public_key: not a valid key", i)
			}
			if c.DeviceSecret, err = ParsePairSecret(dc.DeviceSecret); err != nil {
				return fmt.Errorf("pending enrolment %d: candidate device_secret: not valid", i)
			}
			if c.ReceivedAt, err = parseTime(dc.ReceivedAt); err != nil {
				return fail("candidate received_at", err)
			}
			p.Candidate = c
		}
		s.PendingEnrolments = append(s.PendingEnrolments, p)
	}
	if dl := d.DeviceLink; dl != nil {
		l := &DeviceLink{
			State: dl.State, BoxName: dl.BoxName, DeviceName: dl.DeviceName, Rendezvous: dl.Rendezvous,
			ProtoVersion: dl.ProtoVersion, SetID: dl.SetID, OurBlobCounter: dl.OurBlobCounter,
			PartnerBlobCounter: dl.PartnerBlobCounter, ConfirmedEndpoint: dl.ConfirmedEndpoint,
		}
		if l.BoxPublicKey, err = tunnel.ParsePublicKey(dl.BoxPublicKey); err != nil {
			return errors.New("device_link: box_public_key: not a valid key")
		}
		if l.DeviceSecret, err = ParsePairSecret(dl.DeviceSecret); err != nil {
			return errors.New("device_link: device_secret: not valid")
		}
		if l.CreatedAt, err = parseTime(dl.CreatedAt); err != nil {
			return fmt.Errorf("device_link: created_at: %w", err)
		}
		for _, f := range []struct {
			name string
			in   *string
			out  *time.Time
		}{
			{"expires_at", dl.ExpiresAt, &l.ExpiresAt}, {"confirmed_at", dl.ConfirmedAt, &l.ConfirmedAt},
			{"first_connected_at", dl.FirstConnectedAt, &l.FirstConnectedAt}, {"last_seen_at", dl.LastSeenAt, &l.LastSeenAt},
			{"revoked_at", dl.RevokedAt, &l.RevokedAt},
		} {
			if *f.out, err = parseNullTime(f.in); err != nil {
				return fmt.Errorf("device_link: %s: %w", f.name, err)
			}
		}
		for _, c := range dl.BoxCandidates {
			l.BoxCandidates = append(l.BoxCandidates, BoxCandidate(c))
		}
		if dl.Setup != nil {
			mb, err := base64.StdEncoding.DecodeString(dl.Setup.MessageB)
			if err != nil {
				return errors.New("device_link: setup.message_b: not valid base64")
			}
			l.Setup = &DeviceSetup{MessageB: mb}
		}
		s.DeviceLink = l
	}
	if dc := d.Device; dc != nil {
		if dc.Schedule.IntervalS < 0 || dc.Schedule.IntervalS > 1<<32 || dc.Schedule.JitterS < 0 || dc.Schedule.JitterS > 1<<32 {
			return errors.New("device: schedule: out of range")
		}
		c := &DeviceConfig{
			Schedule: Schedule{Interval: time.Duration(dc.Schedule.IntervalS) * time.Second, At: dc.Schedule.At,
				Jitter: time.Duration(dc.Schedule.JitterS) * time.Second},
			Paused: dc.Paused,
			Run:    DeviceRunState{LastError: dc.Run.LastError, Warning: dc.Run.Warning},
		}
		if len(dc.Sources) > 0 {
			c.Sources = dc.Sources
		}
		if len(dc.Excludes) > 0 {
			c.Excludes = dc.Excludes
		}
		if len(dc.Run.MissingSources) > 0 {
			c.Run.MissingSources = dc.Run.MissingSources
		}
		if c.Run.LastRunAt, err = parseNullTime(dc.Run.LastRunAt); err != nil {
			return fmt.Errorf("device: run.last_run_at: %w", err)
		}
		if c.Run.LastSuccessAt, err = parseNullTime(dc.Run.LastSuccessAt); err != nil {
			return fmt.Errorf("device: run.last_success_at: %w", err)
		}
		for i, h := range dc.History {
			e := DeviceHistoryEntry{ID: h.ID, Kind: h.Kind, Result: h.Result, Snapshot: h.Snapshot, FilesNew: h.FilesNew,
				FilesChanged: h.FilesChanged, BytesAdded: h.BytesAdded, Error: h.Error, Warning: h.Warning}
			if e.StartedAt, err = parseTime(h.StartedAt); err != nil {
				return fmt.Errorf("device: history %d: started_at: %w", i, err)
			}
			if e.EndedAt, err = parseOptTime(h.EndedAt); err != nil {
				return fmt.Errorf("device: history %d: ended_at: %w", i, err)
			}
			c.History = append(c.History, e)
		}
		s.Device = c
	}
	return nil
}

// migrateV7toV8 adds what the laptop app stores (contracts §24.14.3):
// role "box", no devices, enrolments, link or device settings; every set
// gets source "box" and device_id ""; settings get local_endpoint "",
// device_store_cap_bytes 0 and alerts.device_backup_old_days 7. Nothing
// else changes.
func migrateV7toV8(doc map[string]json.RawMessage) error {
	doc["role"] = json.RawMessage(`"box"`)
	doc["devices"] = json.RawMessage(`[]`)
	doc["pending_enrolments"] = json.RawMessage(`[]`)
	doc["device_link"] = json.RawMessage(`null`)
	doc["device"] = json.RawMessage(`null`)

	var settings map[string]json.RawMessage
	if err := json.Unmarshal(doc["settings"], &settings); err != nil || settings == nil {
		return errors.New("settings is not an object")
	}
	settings["local_endpoint"] = json.RawMessage(`""`)
	settings["device_store_cap_bytes"] = json.RawMessage(`0`)
	var alerts map[string]json.RawMessage
	if err := json.Unmarshal(settings["alerts"], &alerts); err != nil || alerts == nil {
		return errors.New("settings.alerts is not an object")
	}
	alerts["device_backup_old_days"] = json.RawMessage(fmt.Sprint(DefaultDeviceBackupOldDays))
	var err error
	if settings["alerts"], err = json.Marshal(alerts); err != nil {
		return err
	}
	if doc["settings"], err = json.Marshal(settings); err != nil {
		return err
	}

	var sets []map[string]json.RawMessage
	if raw, ok := doc["sets"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &sets); err != nil {
			return errors.New("sets is not a list of objects")
		}
	}
	for _, b := range sets {
		if b == nil {
			return errors.New("a set is not an object")
		}
		b["source"] = json.RawMessage(`"box"`)
		b["device_id"] = json.RawMessage(`""`)
	}
	if sets != nil {
		if doc["sets"], err = json.Marshal(sets); err != nil {
			return err
		}
	}
	return nil
}
