package state

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// The on-disk form uses plain string fields. Secrets are written through
// their explicit Base64Secret methods, never through encoding/json's
// marshalling of the secret types (which would write a placeholder).
// The round-trip test catches any slip.

type diskState struct {
	SchemaVersion  int                 `json:"schema_version"`
	PrivateKey     string              `json:"private_key"`
	DisplayName    string              `json:"display_name"`
	Settings       diskSettings        `json:"settings"`
	Pairings       []diskPairing       `json:"pairings"`
	PendingInvites []diskPendingInvite `json:"pending_invites"`
	AlertOutbox    []diskAlertNotice   `json:"alert_outbox"`  // schema v2
	Recovery       diskRecovery        `json:"recovery"`      // schema v3
	Sets           []diskSet           `json:"sets"`          // schema v3
	WebAdmin       diskWebAdmin        `json:"web_admin"`     // schema v4
	SetPurges      []diskSetPurge      `json:"set_purges"`    // schema v5
	RetiredBlobs   []diskRetiredBlob   `json:"retired_blobs"` // schema v6
	// Schema v8 (contracts §24.14).
	Role              string                 `json:"role"`
	Devices           []diskDevice           `json:"devices"`
	PendingEnrolments []diskPendingEnrolment `json:"pending_enrolments"`
	DeviceLink        *diskDeviceLink        `json:"device_link"`
	Device            *diskDeviceConfig      `json:"device"`
}

// diskRecovery: the household key is a secret (contracts §19.2.1).
type diskRecovery struct {
	HouseholdKey     string `json:"household_key"` // secret
	CreatedAt        string `json:"created_at,omitempty"`
	SheetShownAt     string `json:"sheet_shown_at,omitempty"`
	SheetConfirmedAt string `json:"sheet_confirmed_at,omitempty"`
}

type diskSet struct {
	ID              string               `json:"id"`
	Label           string               `json:"label"`
	Sources         []string             `json:"sources"`
	Excludes        []string             `json:"excludes"`
	Destinations    []diskSetDestination `json:"destinations"`
	AllFriends      bool                 `json:"all_friends"`
	AllFriendsSince string               `json:"all_friends_since,omitempty"`
	Schedule        diskSchedule         `json:"schedule"`
	Retention       diskRetention        `json:"retention"`
	CreatedAt       string               `json:"created_at"`
	Paused          bool                 `json:"paused"`
	Run             *diskSetRun          `json:"run,omitempty"` // slice 2
	// Schema v6 (contracts §22.10.1).
	AdoptedAt    string   `json:"adopted_at,omitempty"`
	FetchNeeded  bool     `json:"fetch_needed"`
	FetchedAt    string   `json:"fetched_at,omitempty"`
	FetchedFrom  string   `json:"fetched_from"`
	MergePending []string `json:"merge_pending"`
	// Schema v8 (contracts §24.14.1).
	Source          string `json:"source"`
	DeviceID        string `json:"device_id"`
	DeviceRevokedAt string `json:"device_revoked_at,omitempty"`
}

type diskSetDestination struct {
	PairingID string `json:"pairing_id"`
	AddedAt   string `json:"added_at"`
}

// diskSchedule: durations are whole seconds.
type diskSchedule struct {
	IntervalS int64  `json:"interval_s"`
	At        string `json:"at"`
	JitterS   int64  `json:"jitter_s"`
}

type diskRetention struct {
	KeepDaily   int `json:"keep_daily"`
	KeepWeekly  int `json:"keep_weekly"`
	KeepMonthly int `json:"keep_monthly"`
	KeepYearly  int `json:"keep_yearly"`
}

type diskSettings struct {
	Rendezvous     string            `json:"rendezvous"`
	UDPPort        uint16            `json:"udp_port"`
	ManualEndpoint string            `json:"manual_endpoint"`
	ForwarderBind  string            `json:"forwarder_bind"`
	Alerts         diskAlertSettings `json:"alerts"` // schema v2
	Web            diskWebSettings   `json:"web"`    // schema v4
	// UnpairGraceDays: schema v6; absent (0) in a file means the default.
	UnpairGraceDays int `json:"unpair_grace_days"`
	// Schema v7 (contracts §23.8.1).
	MaxSetsPerFriend   int    `json:"max_sets_per_friend"`
	ForwarderFirstPort uint16 `json:"forwarder_first_port"`
	// Schema v8 (contracts §24.14.1).
	LocalEndpoint       string `json:"local_endpoint"`
	DeviceStoreCapBytes uint64 `json:"device_store_cap_bytes"`
	// Schema v9 (contracts §25.8).
	DeviceDefaultQuotaBytes uint64 `json:"device_default_quota_bytes"`
}

// diskAlertSettings: thresholds are whole seconds (contracts §18.7).
type diskAlertSettings struct {
	WebhookURL        string           `json:"webhook_url"` // secret
	SMTP              diskSMTPSettings `json:"smtp"`
	UnreachableAfterS int64            `json:"unreachable_after_s"`
	SnapshotMaxAgeS   int64            `json:"snapshot_max_age_s"`
	QuotaPercent      int              `json:"quota_percent"`
	HoldBurstPercent  int              `json:"hold_burst_percent"` // schema v5
	// Schema v7 (contracts §23.3.1, §23.6.2).
	HoldBurstBytes       int64 `json:"hold_burst_bytes"`
	HoldBurstSnapshots   int64 `json:"hold_burst_snapshots"`
	HoldBurstWeekPercent int   `json:"hold_burst_week_percent"`
	GraceEndingLeadDays  int   `json:"grace_ending_lead_days"`
	// Schema v8 (contracts §24.15).
	DeviceBackupOldDays int `json:"device_backup_old_days"`
}

type diskSMTPSettings struct {
	Host     string `json:"host"`
	Port     uint16 `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"` // secret
	From     string `json:"from"`
	To       string `json:"to"`
	Insecure bool   `json:"insecure"`
}

type diskHealth struct {
	LastSeenAt      string            `json:"last_seen_at,omitempty"`
	InitializedSeen []string          `json:"initialized_seen"`
	ActiveAlerts    []diskActiveAlert `json:"active_alerts"`
	Scrub           []diskScrubRecord `json:"scrub,omitempty"` // schema v3, slice 2
}

type diskActiveAlert struct {
	Condition  string `json:"condition"`
	Repository string `json:"repository"`
	Since      string `json:"since"`
	Message    string `json:"message"`
}

type diskAlertNotice struct {
	ID         string   `json:"id"`
	PartnerID  string   `json:"partner_id"`
	Partner    string   `json:"partner"`
	Condition  string   `json:"condition"`
	Repository string   `json:"repository"`
	State      string   `json:"state"`
	Since      string   `json:"since"`
	Time       string   `json:"time"`
	Message    string   `json:"message"`
	Pending    []string `json:"pending"`
}

type diskPairing struct {
	ID                 string     `json:"id"`
	Kind               string     `json:"kind"`
	Slot               string     `json:"slot"`
	Rendezvous         string     `json:"rendezvous"`
	PartnerPublicKey   string     `json:"partner_public_key"`
	PartnerDisplayName string     `json:"partner_display_name"`
	PartnerSoftware    string     `json:"partner_software"`
	Alias              string     `json:"alias"`
	PairSecret         string     `json:"pair_secret"`
	ProtoVersion       int        `json:"proto_version"`
	QuotaOfferedBytes  uint64     `json:"quota_offered_bytes"`
	QuotaReceivedBytes uint64     `json:"quota_received_bytes"`
	ForwarderPort      uint16     `json:"forwarder_port"`
	Status             string     `json:"status"`
	CreatedAt          string     `json:"created_at"`
	FirstConnectedAt   string     `json:"first_connected_at,omitempty"`
	PartnerBlobCounter uint64     `json:"partner_blob_counter"`
	OurBlobCounter     uint64     `json:"our_blob_counter"`
	Setup              *diskSetup `json:"setup"`
	Health             diskHealth `json:"health"` // schema v2
	Hold               diskHold   `json:"hold"`   // schema v5
	// Schema v6 (contracts §22.10.1).
	Unpair            *diskUnpair    `json:"unpair"`
	PartnerIdentity   *diskIdentity  `json:"partner_identity"`
	IdentityPush      string         `json:"identity_push"`
	ReplaceCandidate  *diskCandidate `json:"replace_candidate"` // holds a secret
	PartnerReplacedAt string         `json:"partner_replaced_at,omitempty"`
	BlockedAt         string         `json:"blocked_at,omitempty"`
	HoldAdoptedAt     string         `json:"hold_adopted_at,omitempty"`
	// Schema v7 (contracts §23.8.1).
	PartnerMaxSets int                 `json:"partner_max_sets"`
	RemovalSeq     int64               `json:"removal_seq"`
	Removals       []diskRemoval       `json:"removals"`
	PartnerRemoval *diskPartnerRemoval `json:"partner_removal"`
}

type diskSetup struct {
	InviteSecret string `json:"invite_secret"`
	Rendezvous   string `json:"rendezvous"`
	MessageB     string `json:"message_b"`
}

type diskPendingInvite struct {
	ID                string `json:"id"`
	InviteSecret      string `json:"invite_secret"`
	Rendezvous        string `json:"rendezvous"`
	Kind              string `json:"kind"`
	ReplacesPairingID string `json:"replaces_pairing_id"`
	OfferedQuotaBytes uint64 `json:"offered_quota_bytes"`
	SecretShare       string `json:"secret_share"`
	MessageA          string `json:"message_a"`
	CreatedAt         string `json:"created_at"`
	ExpiresAt         string `json:"expires_at"`
	WithoutProof      bool   `json:"without_proof"` // schema v6
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, errors.New("not an RFC 3339 time")
	}
	return t.UTC(), nil
}

// encode serialises s as indented JSON with a trailing newline.
func encode(s *State, schema int) ([]byte, error) {
	d := diskState{
		SchemaVersion:  schema,
		PrivateKey:     s.PrivateKey.Base64Secret(),
		DisplayName:    s.DisplayName,
		Settings:       encodeSettings(s.Settings),
		Pairings:       []diskPairing{},
		PendingInvites: []diskPendingInvite{},
		AlertOutbox:    []diskAlertNotice{},
		Recovery:       encodeRecovery(s.Recovery),
		Sets:           []diskSet{},
		WebAdmin:       encodeWebAdmin(s.WebAdmin),
		SetPurges:      encodeSetPurges(s.SetPurges),
		RetiredBlobs:   encodeRetired(s.RetiredBlobs),
	}
	for _, b := range s.Sets {
		d.Sets = append(d.Sets, encodeSet(b))
	}
	encodeDevices(s, &d)
	for _, p := range s.Pairings {
		dp := diskPairing{
			ID: p.ID, Kind: p.Kind, Slot: p.Slot, Rendezvous: p.Rendezvous,
			PartnerPublicKey:   p.PartnerPublicKey.String(),
			PartnerDisplayName: p.PartnerDisplayName,
			PartnerSoftware:    p.PartnerSoftware,
			Alias:              p.Alias,
			PairSecret:         p.PairSecret.Base64Secret(),
			ProtoVersion:       p.ProtoVersion,
			QuotaOfferedBytes:  p.QuotaOfferedBytes,
			QuotaReceivedBytes: p.QuotaReceivedBytes,
			ForwarderPort:      p.ForwarderPort,
			Status:             p.Status,
			CreatedAt:          formatTime(p.CreatedAt),
			PartnerBlobCounter: p.PartnerBlobCounter,
			OurBlobCounter:     p.OurBlobCounter,
			Health:             encodeHealth(p.Health),
			Hold:               encodeHold(p.Hold),
			Unpair:             encodeUnpair(p.Unpair),
			PartnerIdentity:    encodeIdentity(p.PartnerIdentity),
			IdentityPush:       p.IdentityPush,
			ReplaceCandidate:   encodeCandidate(p.ReplaceCandidate),
			PartnerReplacedAt:  formatOptTime(p.PartnerReplacedAt),
			BlockedAt:          formatOptTime(p.BlockedAt),
			HoldAdoptedAt:      formatOptTime(p.HoldAdoptedAt),
			PartnerMaxSets:     p.PartnerMaxSets,
			RemovalSeq:         p.RemovalSeq,
			Removals:           encodeRemovals(p.Removals),
			PartnerRemoval:     encodePartnerRemoval(p.PartnerRemoval),
		}
		if !p.FirstConnectedAt.IsZero() {
			dp.FirstConnectedAt = formatTime(p.FirstConnectedAt)
		}
		if p.Setup != nil {
			dp.Setup = &diskSetup{
				InviteSecret: p.Setup.InviteSecret.Base64Secret(),
				Rendezvous:   p.Setup.Rendezvous,
				MessageB:     base64.StdEncoding.EncodeToString(p.Setup.MessageB),
			}
		}
		d.Pairings = append(d.Pairings, dp)
	}
	for _, p := range s.PendingInvites {
		d.PendingInvites = append(d.PendingInvites, diskPendingInvite{
			ID: p.ID, InviteSecret: p.InviteSecret.Base64Secret(),
			Rendezvous: p.Rendezvous, Kind: p.Kind,
			ReplacesPairingID: p.ReplacesPairingID,
			OfferedQuotaBytes: p.OfferedQuotaBytes,
			SecretShare:       p.SecretShare.Base64Secret(),
			MessageA:          base64.StdEncoding.EncodeToString(p.MessageA),
			CreatedAt:         formatTime(p.CreatedAt),
			ExpiresAt:         formatTime(p.ExpiresAt),
			WithoutProof:      p.WithoutProof,
		})
	}
	for _, n := range s.AlertOutbox {
		d.AlertOutbox = append(d.AlertOutbox, diskAlertNotice{
			ID: n.ID, PartnerID: n.PartnerID, Partner: n.Partner,
			Condition: n.Condition, Repository: n.Repository, State: n.State,
			Since: formatTime(n.Since), Time: formatTime(n.Time),
			Message: n.Message, Pending: nonNil(n.Pending),
		})
	}
	out, err := json.MarshalIndent(&d, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("state: encode: %w", err)
	}
	return append(out, '\n'), nil
}

// decode parses a document of the given schema. Unknown fields are rejected,
// because every field addition bumps the schema version. Errors never echo
// the document, which contains secrets.
func decode(data []byte) (*State, error) {
	var d diskState
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		// json errors can quote field names but not values; unknown-field
		// errors name the field only.
		return nil, fmt.Errorf("state.json is damaged: %w", err)
	}
	if dec.More() {
		return nil, errors.New("state.json is damaged: trailing data")
	}
	var err error
	s := &State{DisplayName: d.DisplayName, Settings: decodeSettings(d.Settings)}
	if s.PrivateKey, err = tunnel.ParsePrivateKey(d.PrivateKey); err != nil {
		return nil, fmt.Errorf("state.json is damaged: %w", err)
	}
	for i, dp := range d.Pairings {
		p := Pairing{
			ID: dp.ID, Kind: dp.Kind, Slot: dp.Slot, Rendezvous: dp.Rendezvous,
			PartnerDisplayName: dp.PartnerDisplayName,
			PartnerSoftware:    dp.PartnerSoftware, Alias: dp.Alias,
			ProtoVersion:       dp.ProtoVersion,
			QuotaOfferedBytes:  dp.QuotaOfferedBytes,
			QuotaReceivedBytes: dp.QuotaReceivedBytes,
			ForwarderPort:      dp.ForwarderPort, Status: dp.Status,
			PartnerBlobCounter: dp.PartnerBlobCounter,
			OurBlobCounter:     dp.OurBlobCounter,
		}
		if p.PartnerPublicKey, err = tunnel.ParsePublicKey(dp.PartnerPublicKey); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pairing %d: partner_public_key: not a valid key", i)
		}
		if p.PairSecret, err = ParsePairSecret(dp.PairSecret); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pairing %d: %w", i, err)
		}
		if p.CreatedAt, err = parseTime(dp.CreatedAt); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pairing %d: created_at: %w", i, err)
		}
		if dp.FirstConnectedAt != "" {
			if p.FirstConnectedAt, err = parseTime(dp.FirstConnectedAt); err != nil {
				return nil, fmt.Errorf("state.json is damaged: pairing %d: first_connected_at: %w", i, err)
			}
		}
		if dp.Setup != nil {
			su := &PairingSetup{Rendezvous: dp.Setup.Rendezvous}
			if su.InviteSecret, err = ParseInviteSecret(dp.Setup.InviteSecret); err != nil {
				return nil, fmt.Errorf("state.json is damaged: pairing %d setup: %w", i, err)
			}
			if su.MessageB, err = base64.StdEncoding.DecodeString(dp.Setup.MessageB); err != nil {
				return nil, fmt.Errorf("state.json is damaged: pairing %d setup: message_b: not valid base64", i)
			}
			p.Setup = su
		}
		if p.Health, err = decodeHealth(dp.Health); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pairing %d health: %w", i, err)
		}
		if p.Hold, err = decodeHold(dp.Hold); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pairing %d hold: %w", i, err)
		}
		if p.Unpair, err = decodeUnpair(dp.Unpair); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pairing %d unpair: %w", i, err)
		}
		if p.PartnerIdentity, err = decodeIdentity(dp.PartnerIdentity); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pairing %d partner_identity: %w", i, err)
		}
		if p.ReplaceCandidate, err = decodeCandidate(dp.ReplaceCandidate); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pairing %d replace_candidate: %w", i, err)
		}
		p.IdentityPush = dp.IdentityPush
		p.PartnerMaxSets, p.RemovalSeq = dp.PartnerMaxSets, dp.RemovalSeq
		if p.Removals, err = decodeRemovals(dp.Removals); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pairing %d: %w", i, err)
		}
		if p.PartnerRemoval, err = decodePartnerRemoval(dp.PartnerRemoval); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pairing %d partner_removal: %w", i, err)
		}
		for _, f := range []struct {
			name string
			in   string
			out  *time.Time
		}{
			{"partner_replaced_at", dp.PartnerReplacedAt, &p.PartnerReplacedAt},
			{"blocked_at", dp.BlockedAt, &p.BlockedAt},
			{"hold_adopted_at", dp.HoldAdoptedAt, &p.HoldAdoptedAt},
		} {
			if *f.out, err = parseOptTime(f.in); err != nil {
				return nil, fmt.Errorf("state.json is damaged: pairing %d %s: %w", i, f.name, err)
			}
		}
		s.Pairings = append(s.Pairings, p)
	}
	for i, dp := range d.PendingInvites {
		p := PendingInvite{
			ID: dp.ID, Rendezvous: dp.Rendezvous, Kind: dp.Kind,
			ReplacesPairingID: dp.ReplacesPairingID,
			OfferedQuotaBytes: dp.OfferedQuotaBytes,
			WithoutProof:      dp.WithoutProof,
		}
		if p.InviteSecret, err = ParseInviteSecret(dp.InviteSecret); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pending invite %d: %w", i, err)
		}
		if p.SecretShare, err = ParseSecretShare(dp.SecretShare); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pending invite %d: %w", i, err)
		}
		if p.MessageA, err = base64.StdEncoding.DecodeString(dp.MessageA); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pending invite %d: message_a: not valid base64", i)
		}
		if p.CreatedAt, err = parseTime(dp.CreatedAt); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pending invite %d: created_at: %w", i, err)
		}
		if p.ExpiresAt, err = parseTime(dp.ExpiresAt); err != nil {
			return nil, fmt.Errorf("state.json is damaged: pending invite %d: expires_at: %w", i, err)
		}
		s.PendingInvites = append(s.PendingInvites, p)
	}
	for i, dn := range d.AlertOutbox {
		n := AlertNotice{
			ID: dn.ID, PartnerID: dn.PartnerID, Partner: dn.Partner,
			Condition: dn.Condition, Repository: dn.Repository, State: dn.State,
			Message: dn.Message,
		}
		if len(dn.Pending) > 0 {
			n.Pending = dn.Pending
		}
		if n.Since, err = parseTime(dn.Since); err != nil {
			return nil, fmt.Errorf("state.json is damaged: alert notification %d: since: %w", i, err)
		}
		if n.Time, err = parseTime(dn.Time); err != nil {
			return nil, fmt.Errorf("state.json is damaged: alert notification %d: time: %w", i, err)
		}
		s.AlertOutbox = append(s.AlertOutbox, n)
	}
	if s.Recovery, err = decodeRecovery(d.Recovery); err != nil {
		return nil, fmt.Errorf("state.json is damaged: recovery: %w", err)
	}
	for i, ds := range d.Sets {
		b, err := decodeSet(ds)
		if err != nil {
			return nil, fmt.Errorf("state.json is damaged: backup set %d: %w", i, err)
		}
		s.Sets = append(s.Sets, b)
	}
	if s.WebAdmin, err = decodeWebAdmin(d.WebAdmin); err != nil {
		return nil, fmt.Errorf("state.json is damaged: web_admin: %w", err)
	}
	if s.SetPurges, err = decodeSetPurges(d.SetPurges); err != nil {
		return nil, fmt.Errorf("state.json is damaged: %w", err)
	}
	if s.RetiredBlobs, err = decodeRetired(d.RetiredBlobs); err != nil {
		return nil, fmt.Errorf("state.json is damaged: %w", err)
	}
	if err := decodeDevices(&d, s); err != nil {
		return nil, fmt.Errorf("state.json is damaged: %w", err)
	}
	return s, nil
}

// formatOptTime formats t, or "" for the zero time (an omitted field).
func formatOptTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return formatTime(t)
}

// parseOptTime parses an optional time: "" is the zero time.
func parseOptTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return parseTime(s)
}

func encodeRecovery(r Recovery) diskRecovery {
	return diskRecovery{
		HouseholdKey:     r.HouseholdKey.Reveal(),
		CreatedAt:        formatOptTime(r.CreatedAt),
		SheetShownAt:     formatOptTime(r.SheetShownAt),
		SheetConfirmedAt: formatOptTime(r.SheetConfirmedAt),
	}
}

func decodeRecovery(d diskRecovery) (Recovery, error) {
	r := Recovery{HouseholdKey: SecretString(d.HouseholdKey)}
	var err error
	if r.CreatedAt, err = parseOptTime(d.CreatedAt); err != nil {
		return Recovery{}, fmt.Errorf("created_at: %w", err)
	}
	if r.SheetShownAt, err = parseOptTime(d.SheetShownAt); err != nil {
		return Recovery{}, fmt.Errorf("sheet_shown_at: %w", err)
	}
	if r.SheetConfirmedAt, err = parseOptTime(d.SheetConfirmedAt); err != nil {
		return Recovery{}, fmt.Errorf("sheet_confirmed_at: %w", err)
	}
	return r, nil
}

func encodeSet(b BackupSet) diskSet {
	d := diskSet{
		ID: b.ID, Label: b.Label,
		Sources:         nonNil(b.Sources),
		Excludes:        nonNil(b.Excludes),
		Destinations:    []diskSetDestination{},
		AllFriends:      b.AllFriends,
		AllFriendsSince: formatOptTime(b.AllFriendsSince),
		Schedule: diskSchedule{
			IntervalS: int64(b.Schedule.Interval / time.Second),
			At:        b.Schedule.At,
			JitterS:   int64(b.Schedule.Jitter / time.Second),
		},
		Retention: diskRetention{
			KeepDaily: b.Retention.KeepDaily, KeepWeekly: b.Retention.KeepWeekly,
			KeepMonthly: b.Retention.KeepMonthly, KeepYearly: b.Retention.KeepYearly,
		},
		CreatedAt: formatTime(b.CreatedAt),
		Paused:    b.Paused,
		Run:       encodeRun(b.Run),

		AdoptedAt:    formatOptTime(b.AdoptedAt),
		FetchNeeded:  b.FetchNeeded,
		FetchedAt:    formatOptTime(b.FetchedAt),
		FetchedFrom:  b.FetchedFrom,
		MergePending: nonNil(b.MergePending),

		Source:          b.Source,
		DeviceID:        b.DeviceID,
		DeviceRevokedAt: formatOptTime(b.DeviceRevokedAt),
	}
	if d.Source == "" {
		d.Source = SetSourceBox
	}
	for _, dst := range b.Destinations {
		d.Destinations = append(d.Destinations, diskSetDestination{PairingID: dst.PairingID, AddedAt: formatTime(dst.AddedAt)})
	}
	return d
}

func decodeSet(d diskSet) (BackupSet, error) {
	b := BackupSet{
		ID: d.ID, Label: d.Label, AllFriends: d.AllFriends, Paused: d.Paused,
		FetchNeeded: d.FetchNeeded, FetchedFrom: d.FetchedFrom,
		Source: d.Source, DeviceID: d.DeviceID,
		Schedule: Schedule{
			Interval: time.Duration(d.Schedule.IntervalS) * time.Second,
			At:       d.Schedule.At,
			Jitter:   time.Duration(d.Schedule.JitterS) * time.Second,
		},
		Retention: Retention{
			KeepDaily: d.Retention.KeepDaily, KeepWeekly: d.Retention.KeepWeekly,
			KeepMonthly: d.Retention.KeepMonthly, KeepYearly: d.Retention.KeepYearly,
		},
	}
	// Durations far beyond any valid schedule would overflow; Validate
	// refuses them, so only keep them from wrapping here.
	if d.Schedule.IntervalS < 0 || d.Schedule.IntervalS > 1<<32 || d.Schedule.JitterS < 0 || d.Schedule.JitterS > 1<<32 {
		return BackupSet{}, errors.New("schedule: out of range")
	}
	if len(d.Sources) > 0 {
		b.Sources = d.Sources
	}
	if len(d.Excludes) > 0 {
		b.Excludes = d.Excludes
	}
	var err error
	if b.AllFriendsSince, err = parseOptTime(d.AllFriendsSince); err != nil {
		return BackupSet{}, fmt.Errorf("all_friends_since: %w", err)
	}
	if b.CreatedAt, err = parseTime(d.CreatedAt); err != nil {
		return BackupSet{}, fmt.Errorf("created_at: %w", err)
	}
	if b.Run, err = decodeRun(d.Run); err != nil {
		return BackupSet{}, err
	}
	if b.AdoptedAt, err = parseOptTime(d.AdoptedAt); err != nil {
		return BackupSet{}, fmt.Errorf("adopted_at: %w", err)
	}
	if b.FetchedAt, err = parseOptTime(d.FetchedAt); err != nil {
		return BackupSet{}, fmt.Errorf("fetched_at: %w", err)
	}
	if len(d.MergePending) > 0 {
		b.MergePending = d.MergePending
	}
	if b.DeviceRevokedAt, err = parseOptTime(d.DeviceRevokedAt); err != nil {
		return BackupSet{}, fmt.Errorf("device_revoked_at: %w", err)
	}
	for i, dd := range d.Destinations {
		dst := SetDestination{PairingID: dd.PairingID}
		if dst.AddedAt, err = parseTime(dd.AddedAt); err != nil {
			return BackupSet{}, fmt.Errorf("destination %d: added_at: %w", i, err)
		}
		b.Destinations = append(b.Destinations, dst)
	}
	return b, nil
}

// nonNil returns s, or an empty slice for nil, so that JSON shows [].
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func encodeSettings(s Settings) diskSettings {
	a := s.Alerts
	return diskSettings{
		Rendezvous: s.Rendezvous, UDPPort: s.UDPPort,
		ManualEndpoint: s.ManualEndpoint, ForwarderBind: s.ForwarderBind,
		Alerts: diskAlertSettings{
			WebhookURL: a.WebhookURL.Reveal(),
			SMTP: diskSMTPSettings{
				Host: a.SMTP.Host, Port: a.SMTP.Port, Username: a.SMTP.Username,
				Password: a.SMTP.Password.Reveal(),
				From:     a.SMTP.From, To: a.SMTP.To, Insecure: a.SMTP.Insecure,
			},
			UnreachableAfterS:    int64(a.UnreachableAfter / time.Second),
			SnapshotMaxAgeS:      int64(a.SnapshotMaxAge / time.Second),
			QuotaPercent:         a.QuotaPercent,
			HoldBurstPercent:     a.HoldBurstPercent,
			HoldBurstBytes:       a.HoldBurstBytes,
			HoldBurstSnapshots:   a.HoldBurstSnapshots,
			HoldBurstWeekPercent: a.HoldBurstWeekPercent,
			GraceEndingLeadDays:  a.GraceEndingLeadDays,
			DeviceBackupOldDays:  a.DeviceBackupOldDays,
		},
		Web:                encodeWebSettings(s.Web),
		UnpairGraceDays:    s.UnpairGraceDays,
		MaxSetsPerFriend:   s.MaxSetsPerFriend,
		ForwarderFirstPort: s.ForwarderFirstPort,

		LocalEndpoint:       s.LocalEndpoint,
		DeviceStoreCapBytes: s.DeviceStoreCapBytes,

		DeviceDefaultQuotaBytes: s.DeviceDefaultQuotaBytes,
	}
}

func decodeSettings(d diskSettings) Settings {
	a := d.Alerts
	return Settings{
		Rendezvous: d.Rendezvous, UDPPort: d.UDPPort,
		ManualEndpoint: d.ManualEndpoint, ForwarderBind: d.ForwarderBind,
		Alerts: AlertSettings{
			WebhookURL: SecretString(a.WebhookURL),
			SMTP: SMTPSettings{
				Host: a.SMTP.Host, Port: a.SMTP.Port, Username: a.SMTP.Username,
				Password: SecretString(a.SMTP.Password),
				From:     a.SMTP.From, To: a.SMTP.To, Insecure: a.SMTP.Insecure,
			},
			UnreachableAfter:     time.Duration(a.UnreachableAfterS) * time.Second,
			SnapshotMaxAge:       time.Duration(a.SnapshotMaxAgeS) * time.Second,
			QuotaPercent:         a.QuotaPercent,
			HoldBurstPercent:     a.HoldBurstPercent,
			HoldBurstBytes:       a.HoldBurstBytes,
			HoldBurstSnapshots:   a.HoldBurstSnapshots,
			HoldBurstWeekPercent: a.HoldBurstWeekPercent,
			GraceEndingLeadDays:  a.GraceEndingLeadDays,
			DeviceBackupOldDays:  a.DeviceBackupOldDays,
		},
		Web:                decodeWebSettings(d.Web),
		UnpairGraceDays:    d.UnpairGraceDays,
		MaxSetsPerFriend:   d.MaxSetsPerFriend,
		ForwarderFirstPort: d.ForwarderFirstPort,

		LocalEndpoint:       d.LocalEndpoint,
		DeviceStoreCapBytes: d.DeviceStoreCapBytes,

		DeviceDefaultQuotaBytes: d.DeviceDefaultQuotaBytes,
	}
}

func encodeHealth(h Health) diskHealth {
	d := diskHealth{InitializedSeen: nonNil(h.InitializedSeen), ActiveAlerts: []diskActiveAlert{}, Scrub: encodeScrub(h.Scrub)}
	if !h.LastSeenAt.IsZero() {
		d.LastSeenAt = formatTime(h.LastSeenAt)
	}
	for _, a := range h.ActiveAlerts {
		d.ActiveAlerts = append(d.ActiveAlerts, diskActiveAlert{
			Condition: a.Condition, Repository: a.Repository,
			Since: formatTime(a.Since), Message: a.Message,
		})
	}
	return d
}

func decodeHealth(d diskHealth) (Health, error) {
	h := Health{}
	if len(d.InitializedSeen) > 0 {
		h.InitializedSeen = d.InitializedSeen
	}
	var err error
	if d.LastSeenAt != "" {
		if h.LastSeenAt, err = parseTime(d.LastSeenAt); err != nil {
			return Health{}, fmt.Errorf("last_seen_at: %w", err)
		}
	}
	for i, da := range d.ActiveAlerts {
		a := ActiveAlert{Condition: da.Condition, Repository: da.Repository, Message: da.Message}
		if a.Since, err = parseTime(da.Since); err != nil {
			return Health{}, fmt.Errorf("active alert %d: since: %w", i, err)
		}
		h.ActiveAlerts = append(h.ActiveAlerts, a)
	}
	if h.Scrub, err = decodeScrub(d.Scrub); err != nil {
		return Health{}, err
	}
	return h, nil
}
