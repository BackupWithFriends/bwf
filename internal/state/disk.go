package state

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/bwf/bwf/internal/tunnel"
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
	AlertOutbox    []diskAlertNotice   `json:"alert_outbox"` // schema v2
}

type diskSettings struct {
	Rendezvous     string            `json:"rendezvous"`
	UDPPort        uint16            `json:"udp_port"`
	ManualEndpoint string            `json:"manual_endpoint"`
	ForwarderBind  string            `json:"forwarder_bind"`
	Alerts         diskAlertSettings `json:"alerts"` // schema v2
}

// diskAlertSettings: thresholds are whole seconds (contracts §18.7).
type diskAlertSettings struct {
	WebhookURL        string           `json:"webhook_url"` // secret
	SMTP              diskSMTPSettings `json:"smtp"`
	UnreachableAfterS int64            `json:"unreachable_after_s"`
	SnapshotMaxAgeS   int64            `json:"snapshot_max_age_s"`
	QuotaPercent      int              `json:"quota_percent"`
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
	}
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
		s.Pairings = append(s.Pairings, p)
	}
	for i, dp := range d.PendingInvites {
		p := PendingInvite{
			ID: dp.ID, Rendezvous: dp.Rendezvous, Kind: dp.Kind,
			ReplacesPairingID: dp.ReplacesPairingID,
			OfferedQuotaBytes: dp.OfferedQuotaBytes,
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
	return s, nil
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
			UnreachableAfterS: int64(a.UnreachableAfter / time.Second),
			SnapshotMaxAgeS:   int64(a.SnapshotMaxAge / time.Second),
			QuotaPercent:      a.QuotaPercent,
		},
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
			UnreachableAfter: time.Duration(a.UnreachableAfterS) * time.Second,
			SnapshotMaxAge:   time.Duration(a.SnapshotMaxAgeS) * time.Second,
			QuotaPercent:     a.QuotaPercent,
		},
	}
}

func encodeHealth(h Health) diskHealth {
	d := diskHealth{InitializedSeen: nonNil(h.InitializedSeen), ActiveAlerts: []diskActiveAlert{}}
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
	return h, nil
}
