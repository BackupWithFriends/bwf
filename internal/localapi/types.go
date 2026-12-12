// Package localapi holds the local API between bwfd and its clients (the
// bwf CLI, tests, and the web UI): the request and response types,
// a Client that talks to bwfd over its unix socket, quota parsing, and the
// default data directory and socket paths (contracts §11.3).
//
// It contains no daemon logic; internal/daemon serves the API. It imports
// no other bwf package (contracts §0.2), so that cmd/bwf stays small.
//
// The socket's file mode is the only authentication: whoever can open the
// socket is the box's administrator. It is 0600 for bwfd's own account, or
// 0660 for a group given with --socket-group (contracts §27.4.1).
package localapi

import "time"

// Status is the answer to GET /v1/status.
type Status struct {
	Box            BoxStatus    `json:"box"`
	Partners       []Partner    `json:"partners"`
	PendingInvites []InviteInfo `json:"pending_invites"`
	// Sets are this box's backup sets (contracts §19.4); never null.
	Sets []Set `json:"sets"`
	// Recovery is the household key's state, with the recovery warning.
	Recovery RecoveryStatus `json:"recovery"`
	// Restic says whether this box can run restic for its backup sets
	// (contracts §19.9).
	Restic ResticStatus `json:"restic"`
	// Warnings are box-wide warnings (Side ""), such as restic missing;
	// never null.
	Warnings []Warning `json:"warnings"`
	// Role is "box" or "device" (contracts §24.11.1); absent from an
	// older daemon, which is a box.
	Role string `json:"role,omitempty"`
	// RoleChoice is true while a system install may still choose to be
	// a client (contracts §35.7): the first-run wizard and bwf setup ask
	// first whether this computer is a server or a client (POST
	// /v1/role).
	RoleChoice bool `json:"role_choice,omitempty"`
	// Box role: the enrolled devices and the pending enrolments; never
	// null on a box.
	Devices           []Device    `json:"devices,omitempty"`
	PendingEnrolments []Enrolment `json:"pending_enrolments,omitempty"`
	// Device role: this device.
	Device *DeviceSelf `json:"device,omitempty"`
}

// BoxStatus describes this box.
type BoxStatus struct {
	PublicKey     string `json:"public_key"`
	TunnelAddress string `json:"tunnel_address"`
	DisplayName   string `json:"display_name"`
	UDPPort       uint16 `json:"udp_port"` // the port actually in use
	Rendezvous    string `json:"rendezvous"`
	// RendezvousSource says where Rendezvous came from: "flag", "env",
	// "config" (set by the program embedding the daemon) or "state".
	RendezvousSource string `json:"rendezvous_source"`
	Software         string `json:"software"`
	// DataDir is the data directory (absolute); it is set when bwfd
	// starts (--data, BWF_DATA) and cannot change while it runs.
	DataDir string `json:"data_dir"`
}

// Invite states.
const (
	InviteWaiting   = "waiting"
	InvitePaired    = "paired"
	InviteFailed    = "failed"
	InviteExpired   = "expired"
	InviteCancelled = "cancelled"
)

// InviteInfo describes an invite this box made.
type InviteInfo struct {
	ID string `json:"id"`
	// Invite is the invite string. It is only in the answer to
	// POST /v1/invites, never in GET or status: it is a secret.
	Invite     string    `json:"invite,omitempty"`
	Kind       string    `json:"kind"`
	QuotaBytes uint64    `json:"quota_bytes"`
	ExpiresAt  time.Time `json:"expires_at"`
	State      string    `json:"state"`                // one of the Invite* states
	PartnerID  string    `json:"partner_id,omitempty"` // when paired
	Error      string    `json:"error,omitempty"`      // when failed
	// Replaces is the pairing id a replace invite is for, and
	// WithoutProof whether it was made without a recovery identity to
	// check (contracts §22.5.2).
	Replaces     string `json:"replaces,omitempty"`
	WithoutProof bool   `json:"without_proof,omitempty"`
}

// Connection states of a partner.
const (
	Connecting   = "connecting"
	Connected    = "connected"
	Disconnected = "disconnected"
)

// Partner describes one pairing.
type Partner struct {
	ID                 string `json:"id"`
	Name               string `json:"name"` // alias if set, else the display name
	DisplayName        string `json:"display_name"`
	Kind               string `json:"kind"`
	Slot               string `json:"slot"`
	PublicKey          string `json:"public_key"`
	TunnelAddress      string `json:"tunnel_address"`
	VerificationPhrase string `json:"verification_phrase"`
	QuotaOfferedBytes  uint64 `json:"quota_offered_bytes"`
	QuotaReceivedBytes uint64 `json:"quota_received_bytes"`
	// Forwarder is where this box's restic forwarder for the partner
	// listens: the forwarder bind setting and the pairing's port, for
	// example "127.0.0.1:8431".
	Forwarder string `json:"forwarder"`
	// RepoURL is the restic repository URL of our repository on the
	// partner's box, through the forwarder: "rest:http://127.0.0.1:8431/".
	// A wildcard bind (0.0.0.0, ::) is shown as loopback.
	RepoURL string `json:"repo_url"`
	// ForwarderError says why the forwarder cannot listen (for example
	// its port is taken by another program); "" while it listens.
	ForwarderError string `json:"forwarder_error,omitempty"`
	// StorageUsedBytes is how much the partner stores on this box now
	// (of QuotaOfferedBytes).
	StorageUsedBytes uint64 `json:"storage_used_bytes"`
	// StorageAppendOnly: the partner's deletes are refused outright.
	// Always false since deletes go to the hold (contracts §21.10.1).
	StorageAppendOnly bool `json:"storage_append_only"`
	// StorageError says why the partner's repository on this box cannot
	// be served (for example the disk is full or not writable); "" while
	// it is served. bwfd retries with back-off.
	StorageError     string    `json:"storage_error,omitempty"`
	Connection       string    `json:"connection"`
	LastHandshakeAt  time.Time `json:"last_handshake_at,omitzero"`
	Endpoint         string    `json:"endpoint,omitempty"`
	FirstConnectedAt time.Time `json:"first_connected_at,omitzero"`
	PartnerSoftware  string    `json:"partner_software,omitempty"`
	ProtoVersion     int       `json:"proto_version"`
	LastError        string    `json:"last_error,omitempty"`
	CreatedAt        time.Time `json:"created_at"`

	// Health (plan §10, contracts §18.4).

	// LastLivenessReplyAt is when the partner last answered a control
	// call (the liveness ping or the connectivity check's hello).
	LastLivenessReplyAt time.Time `json:"last_liveness_reply_at,omitzero"`
	// ControlVersion is the control API version agreed by the last hello.
	ControlVersion int `json:"control_version,omitempty"`
	// MyData is our data on the partner's box, as the partner reports it.
	MyData DataView `json:"my_data"`
	// TheirData is the partner's data on this box.
	TheirData DataView `json:"their_data"`
	// Warnings are the plan §10 warnings; never null.
	Warnings []Warning `json:"warnings"`
	// Alerts are this partner's active alert conditions; never null.
	Alerts []Alert `json:"alerts"`
	// Hold is the delete hold in both directions (contracts §21.10.1).
	Hold HoldView `json:"hold"`

	// The lifecycle (contracts §22.11). Status is StatusActive or
	// StatusUnpaired; Unpair is set while unpaired; Replace while a
	// replace is in progress or was done recently.
	Status           string               `json:"status"`
	Unpair           *UnpairView          `json:"unpair,omitempty"`
	Replace          *ReplaceView         `json:"replace,omitempty"`
	BlockedAt        time.Time            `json:"blocked_at,omitzero"`
	RecoveryIdentity RecoveryIdentityView `json:"recovery_identity"`

	// Removals (storer side) are this box's removal records for the
	// partner's data (contracts §23.2.5); never null.
	Removals []RemovalView `json:"removals"`
	// RemovedByPartner (owner side) is the partner's last removal of this
	// box's data there, as it told this box; nil if none.
	RemovedByPartner *PartnerRemovalView `json:"removed_by_partner,omitempty"`
}

// DataView is one direction of a pairing's storage: a list of
// repositories ("default" and the backup sets, contracts §19.7).
type DataView struct {
	// QuotaBytes is the space for this direction, for all repositories
	// together: for my_data what the partner reports (or, before its
	// first report, what it offered at pairing); for their_data what this
	// box offers.
	QuotaBytes uint64 `json:"quota_bytes"`
	// UsedBytes is the pairing's total usage in this direction (what the
	// quota limits).
	UsedBytes uint64 `json:"used_bytes"`
	// Files and MaxFiles are the pairing's stored files and allowance.
	Files    int64 `json:"files"`
	MaxFiles int64 `json:"max_files"`
	// MaxSets is how many backup sets the storing box accepts from the
	// owner: for my_data from the partner's report (0 for a partner too
	// old to store any); for their_data this box's limit L for the
	// partner (contracts §23.5.2).
	MaxSets int `json:"max_sets,omitempty"`
	// MaxSetsReason (their_data only) is "older_partner" when L is 15
	// because the partner's bwf is older; "" otherwise.
	MaxSetsReason string `json:"max_sets_reason,omitempty"`
	// Repositories is never null; my_data is empty until the partner's
	// first report.
	Repositories []RepoStatus `json:"repositories"`
	// FetchedAt: for my_data when the partner's report was fetched (zero
	// before the first); for their_data the time of this answer.
	FetchedAt time.Time `json:"fetched_at,omitzero"`
	// Stale (my_data only): the report is older than the stale limit
	// (15 minutes by default).
	Stale bool `json:"stale"`
	// Error: for my_data why the last fetch failed; for their_data why the
	// repository cannot be served (as storage_error).
	Error string `json:"error,omitempty"`
}

// RepoStatus is one repository in a DataView (contracts §18.1, §18.4,
// §19.7). UsedBytes and Files are this repository's own; QuotaBytes and
// MaxFiles are the pairing's (the same in every entry).
type RepoStatus struct {
	ID string `json:"id"`
	// Label (my_data only) is the label of this box's backup set with
	// this id. It is local: the partner never knows it.
	Label string `json:"label,omitempty"`
	// Missing (my_data only): a set this box sends to the partner that
	// the partner's report does not list yet.
	Missing bool `json:"missing,omitempty"`
	// Orphan (my_data only): a set the partner reports that is no longer
	// sent there (deleted, or the partner removed from its destinations);
	// its data stays there until deletion exists (M5b slice 3).
	Orphan bool `json:"orphan,omitempty"`
	// RepoURL (my_data only) is the restic URL through this box's
	// forwarder, as Partner.RepoURL; for a set it ends in /sets/<id>/.
	RepoURL          string     `json:"repo_url,omitempty"`
	UsedBytes        uint64     `json:"used_bytes"`
	QuotaBytes       uint64     `json:"quota_bytes"`
	Files            int64      `json:"files"`
	MaxFiles         int64      `json:"max_files"`
	Initialized      bool       `json:"repo_initialized"`
	LastSnapshotAt   *time.Time `json:"last_snapshot_at"`
	AppendOnly       bool       `json:"append_only"`
	PruneWindowUntil *time.Time `json:"prune_window_until"`
	GraceUntil       *time.Time `json:"grace_until"`
	// Scrub is the storing box's last scrub pass over the repository
	// (contracts §19.11): for their_data this box's, for my_data the
	// partner's report; null before the first pass.
	Scrub *ScrubStatus `json:"scrub"`
	// Mirror (my_data only, for a set this box sends there) is the state
	// of the set's copy on the partner (contracts §19.10).
	Mirror *MirrorState `json:"mirror,omitempty"`
	// The holding area (contracts §21.10.1): this repository's held files
	// and what moved into the hold within the burst window.
	HeldBytes      int64 `json:"held_bytes"`
	HeldFiles      int64 `json:"held_files"`
	MovedBytes     int64 `json:"moved_bytes"`
	MovedSnapshots int64 `json:"moved_snapshots"`
	MovedKeys      int64 `json:"moved_keys"`
	// WeekMovedBytes: bytes moved into the hold within the week window
	// (contracts §23.3.4); 0 from an older storer.
	WeekMovedBytes int64 `json:"week_moved_bytes"`
	// Purge (my_data only) is the deletion of an orphan set's copy there
	// (contracts §21.6.2); nil when none is asked for.
	Purge *SetPurge `json:"purge,omitempty"`
}

// Warning codes and sides (plan §10).
const (
	WarnNotInitialized  = "not_initialized"
	WarnQuotaHigh       = "quota_high"
	WarnPruneWindowOpen = "prune_window_open"
	WarnGracePeriod     = "grace_period"
	// WarnQuotaMismatch: the partner reports a quota for my data that
	// differs from the one agreed when pairing.
	WarnQuotaMismatch = "quota_mismatch"
	// WarnSnapshotInFuture: the partner reports a last snapshot time more
	// than a few minutes ahead of this box's clock (a wrong clock on one
	// of the boxes); the "last backup too old" alert cannot be evaluated.
	WarnSnapshotInFuture = "snapshot_in_future"
	// WarnSetsUnsupported: this box sends backup sets to a partner whose
	// bwf is too old to store them (its report has no max_sets).
	WarnSetsUnsupported = "sets_unsupported"
	// The follow-ups after M7 (contracts §23.12).
	WarnRemovedByPartner      = "removed_by_partner"
	WarnRemovalNotTold        = "removal_not_told"
	WarnRemovalUnsupported    = "removal_unsupported"
	WarnSetsOverLimit         = "sets_over_limit"
	WarnSetsLimitOlderPartner = "sets_limit_older_partner"

	// MaxSetsReasonOlderPartner (DataView.MaxSetsReason): this box's
	// limit for the partner is 15 because the partner's bwf cannot see
	// more.
	MaxSetsReasonOlderPartner = "older_partner"

	SideMyData    = "my_data"
	SideTheirData = "their_data"
)

// Warning is one dashboard warning about a repository.
type Warning struct {
	Code       string `json:"code"`
	Side       string `json:"side"` // SideMyData or SideTheirData
	Repository string `json:"repository"`
	Message    string `json:"message"`
}

// Alert is one active alert condition (contracts §18.5).
type Alert struct {
	PartnerID  string    `json:"partner_id"`
	Partner    string    `json:"partner"`
	Condition  string    `json:"condition"`
	Repository string    `json:"repository,omitempty"`
	Since      time.Time `json:"since"`
	Message    string    `json:"message"`
}

// AlertList is the answer to GET /v1/alerts.
type AlertList struct {
	Active       []Alert            `json:"active"`
	Pending      int                `json:"pending_deliveries"`
	Destinations []AlertDestination `json:"destinations"`
	// Dropped counts the notifications dropped undelivered since the
	// daemon started, because the outbox was full (contracts §18.5).
	Dropped int `json:"dropped_since_start"`
}

// AlertDestination is the delivery state of one destination. Target is
// redacted: the webhook URL's path and the SMTP password never appear.
type AlertDestination struct {
	Kind      string    `json:"kind"` // "webhook" or "email"
	Target    string    `json:"target"`
	LastOK    time.Time `json:"last_ok,omitzero"`
	LastError string    `json:"last_error,omitempty"`
	Pending   int       `json:"pending"`
}

// AlertTestResult is the answer to POST /v1/alerts/test.
type AlertTestResult struct {
	Results []AlertTestDelivery `json:"results"`
}

// AlertTestDelivery is one destination's result of a test alert.
type AlertTestDelivery struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
}

// Settings is the body of GET and PUT /v1/settings. In a PUT, fields that
// are present are set and absent (nil) fields are left unchanged.
type Settings struct {
	DisplayName    *string `json:"display_name,omitempty"`
	Rendezvous     *string `json:"rendezvous,omitempty"`
	UDPPort        *uint16 `json:"udp_port,omitempty"` // takes effect at the next start
	ManualEndpoint *string `json:"manual_endpoint,omitempty"`
	ForwarderBind  *string `json:"forwarder_bind,omitempty"`
	// Alerts are the alert destinations and thresholds (contracts §18.4).
	Alerts *AlertSettings `json:"alerts,omitempty"`
	// Web are the web UI's settings (contracts §20.11); no secret.
	Web *WebSettings `json:"web,omitempty"`
	// UnpairGraceDays is how long an ended pairing's data is kept
	// (contracts §22.2), 7 to 365.
	UnpairGraceDays *int `json:"unpair_grace_days,omitempty"`
	// MaxSetsPerFriend is how many backup sets this box accepts from each
	// friend (contracts §23.5), 1 to 1024.
	MaxSetsPerFriend *int `json:"max_sets_per_friend,omitempty"`
	// ForwarderFirstPort is the first forwarder port given to a new
	// friend (contracts §23.6), 1024 to 65535.
	ForwarderFirstPort *uint16 `json:"forwarder_first_port,omitempty"`
	// Box role (contracts §24.11.1): LocalEndpoint is "" or an IP literal
	// host:port published to the devices as their local candidate;
	// DeviceStoreCapBytes caps all device sets together (0 = none).
	LocalEndpoint       *string `json:"local_endpoint,omitempty"`
	DeviceStoreCapBytes *uint64 `json:"device_store_cap_bytes,omitempty"`
	// DeviceDefaultQuotaBytes (box, contracts §25.2) is the storage limit
	// a new device gets when "add a client" names none (0 = none). It is
	// copied at add; changing it changes no existing device.
	DeviceDefaultQuotaBytes *uint64 `json:"device_default_quota_bytes,omitempty"`
	// Effective values (GET only): what is in force this run and where
	// it came from, when that is not the stored value above. A bwfd flag
	// or variable, or a connection code, can hide the stored meeting
	// point or UDP port; the stored value is what a PUT changes.
	// RendezvousSource is "flag", "env", "config", "enrolment" or "state".
	RendezvousEffective *string `json:"rendezvous_effective,omitempty"`
	RendezvousSource    string  `json:"rendezvous_source,omitempty"`
	UDPPortInUse        *uint16 `json:"udp_port_in_use,omitempty"`
	// Overridden (GET only) lists the settings a bwfd flag or environment
	// variable overrides for this run, as JSON paths
	// ("forwarder_first_port", "alerts.unreachable_after_s", ...): the
	// value shown is the one in force; a PUT stores the setting, which
	// applies once the override is removed (contracts §23.6.3).
	Overridden []string `json:"overridden,omitempty"`
}

// AlertSettings is the alert part of Settings. In a PUT, fields present
// are set and absent ones are unchanged. The webhook URL and the SMTP
// password are write-only: GET answers never contain them.
type AlertSettings struct {
	// WebhookURL (PUT only) sets the webhook; "" turns it off.
	WebhookURL *string `json:"webhook_url,omitempty"`
	// Webhook (GET only) is the webhook's redacted form, "https://host/…".
	Webhook string        `json:"webhook,omitempty"`
	SMTP    *SMTPSettings `json:"smtp,omitempty"`
	// Thresholds; 0 turns the alert off.
	UnreachableAfterS *int64 `json:"unreachable_after_s,omitempty"`
	SnapshotMaxAgeS   *int64 `json:"snapshot_max_age_s,omitempty"`
	QuotaPercent      *int   `json:"quota_percent,omitempty"`
	// HoldBurstPercent: alert when more than this percentage of a
	// repository moved into the hold within the burst window (contracts
	// §21.7); 0 turns it off.
	HoldBurstPercent *int `json:"hold_burst_percent,omitempty"`
	// HoldBurstBytes: also alert when at least this many bytes of one
	// repository moved into the hold within the burst window; 0 turns it
	// off (contracts §23.3.1).
	HoldBurstBytes *int64 `json:"hold_burst_bytes,omitempty"`
	// HoldBurstSnapshots: also alert when at least this many snapshot
	// files of one repository moved within the burst window; 0 off.
	HoldBurstSnapshots *int64 `json:"hold_burst_snapshots,omitempty"`
	// HoldBurstWeekPercent: also alert when more than this percentage of
	// a repository's bytes moved within 7 days; 0 off.
	HoldBurstWeekPercent *int `json:"hold_burst_week_percent,omitempty"`
	// GraceEndingLeadDays: the grace_ending alerts start this many days
	// before an ended pairing's data is deleted, 1 to 365.
	GraceEndingLeadDays *int `json:"grace_ending_lead_days,omitempty"`
	// DeviceBackupOldDays: the device_backup_old alert's period in days
	// (contracts §24.15): 0 = off, 1..365.
	DeviceBackupOldDays *int `json:"device_backup_old_days,omitempty"`
}

// SMTPSettings is the email part of AlertSettings. Email is on when host,
// from and to are set.
type SMTPSettings struct {
	Host     *string `json:"host,omitempty"` // "" turns email off
	Port     *int    `json:"port,omitempty"` // 587 by default; 465 means TLS from the start
	Username *string `json:"username,omitempty"`
	// Password (PUT only).
	Password *string `json:"password,omitempty"`
	// PasswordSet (GET only) says whether a password is stored.
	PasswordSet bool    `json:"password_set,omitempty"`
	From        *string `json:"from,omitempty"`
	To          *string `json:"to,omitempty"`       // comma-separated
	Insecure    *bool   `json:"insecure,omitempty"` // no TLS; only for a loopback host (tests)
}

// Diagnosis is the answer to GET /v1/diagnose. The daemon checks the
// rendezvous and probes its echo afresh for every request.
type Diagnosis struct {
	Rendezvous     RendezvousDiagnosis `json:"rendezvous"`
	UDPPort        uint16              `json:"udp_port"`
	ManualEndpoint string              `json:"manual_endpoint,omitempty"`
	IPv4           FamilyDiagnosis     `json:"ipv4"`
	IPv6           FamilyDiagnosis     `json:"ipv6"`
	// Network is the short classification, for example "restrictive NAT,
	// no IPv6" (plan §7.4); "not checked yet" if the echo could not be
	// used.
	Network string `json:"network"`
	// CheckedAt is when the echo probes behind IPv4 and IPv6 finished.
	CheckedAt time.Time `json:"checked_at,omitzero"`
	// Summary is plain sentences about this box's network (plan §7.4).
	Summary string `json:"summary"`
	// Partners has one entry per pairing, with the explanation when the
	// partner is not connected.
	Partners []PartnerDiagnosis `json:"partners"`
	// Events are the most recent connection events, oldest first (at most
	// 20; GET /v1/events has the full list).
	Events []Event `json:"events"`
}

// PartnerDiagnosis is one partner's part of a Diagnosis.
type PartnerDiagnosis struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Connection string `json:"connection"` // as in Partner
	// Endpoint is the partner's confirmed address, or the comma-joined
	// candidates while nothing has answered (as in Partner).
	Endpoint string `json:"endpoint,omitempty"`
	// Message explains a partner that is not connected; "" when connected.
	Message string `json:"message,omitempty"`
}

// Event is one entry of the daemon's in-memory list of recent connection
// events (GET /v1/events; the web UI's diagnostics page, plan §12.1).
type Event struct {
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"` // see the daemon's event kinds (contracts §11.3)
	PartnerID string    `json:"partner_id,omitempty"`
	Partner   string    `json:"partner,omitempty"` // display name at the time
	Message   string    `json:"message"`
}

// EventList is the answer to GET /v1/events: the stored events, oldest
// first (at most 200; the daemon keeps them in memory only).
type EventList struct {
	Events []Event `json:"events"`
}

// RendezvousDiagnosis is the rendezvous part of a Diagnosis.
type RendezvousDiagnosis struct {
	Address     string   `json:"address"`
	Reachable   bool     `json:"reachable"`
	APIVersions []int    `json:"api_versions,omitempty"`
	EchoPorts   []uint16 `json:"echo_ports,omitempty"`
	Error       string   `json:"error,omitempty"`
}

// FamilyDiagnosis is the per-address-family part of a Diagnosis.
type FamilyDiagnosis struct {
	// Available: an echo server answered over this family.
	Available bool `json:"available"`
	// Observed lists the distinct addresses the echo ports saw.
	Observed []string `json:"observed,omitempty"`
	// Mapping is "unknown" (fewer than two answers), "stable" (both echo
	// ports saw the same address) or "varies" (a NAT that maps per
	// destination; hole punching will not work from this side).
	Mapping string `json:"mapping"`
	// Direct: the observed address is this host's own (no NAT).
	Direct bool `json:"direct,omitempty"`
}

// CreateInviteRequest is the body of POST /v1/invites.
type CreateInviteRequest struct {
	QuotaBytes uint64 `json:"quota_bytes"`
}

// AcceptRequest is the body of POST /v1/accept.
type AcceptRequest struct {
	Invite     string `json:"invite"`
	QuotaBytes uint64 `json:"quota_bytes"`
	// WithoutProof accepts a replace invite whose inviter cannot check a
	// recovery sheet (contracts §22.5.3).
	WithoutProof bool `json:"without_proof,omitempty"`
}

// ErrorBody is the JSON form of every error answer.
type ErrorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// Error codes.
const (
	CodeBadRequest      = "bad_request"
	CodeNotFound        = "not_found"
	CodeConflict        = "conflict"
	CodeGone            = "gone" // a route of an earlier build that is no longer needed (contracts §29)
	CodePairingFailed   = "pairing_failed"
	CodeNotImplemented  = "not_implemented"
	CodeRendezvousError = "rendezvous_error"
	CodeUnknownAPI      = "unknown_api"
	CodeInternal        = "internal"
	// CodeNotMounted: a restore target inside a container that is not on a
	// mounted folder; sent again with force it is accepted (contracts §32.8).
	CodeNotMounted = "target_not_mounted"
	// CodeWrongRole: the route belongs to the other role (contracts
	// §24.2.3).
	CodeWrongRole = "wrong_role"
	// CodeAdminOnly (403): in a system install, the caller is not an
	// administrator of the computer and the route is not one of the
	// status routes (contracts §35.4). Its message is AdminOnlyText.
	CodeAdminOnly = "admin_only"
)

// AdminOnlyText is the message of a 403 admin_only (contracts §35.4).
const AdminOnlyText = "Only an administrator of this computer can do this."

// ---- Backup sets and the household key (contracts §19.4)

// SetList is the answer to GET /v1/sets.
type SetList struct {
	Sets     []Set          `json:"sets"` // never null
	Recovery RecoveryStatus `json:"recovery"`
}

// Set is one backup set. Labels are local: they appear in local answers,
// logs and events (they are the user's own), never on the wire to a
// friend.
type Set struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Sources    []string `json:"sources"`
	Excludes   []string `json:"excludes"` // never null
	AllFriends bool     `json:"all_friends"`
	// Destinations is the effective list: with all_friends, every
	// pairing; never null.
	Destinations []SetDestination `json:"destinations"`
	Schedule     SetSchedule      `json:"schedule"`
	Retention    SetRetention     `json:"retention"`
	CreatedAt    time.Time        `json:"created_at"`
	Paused       bool             `json:"paused"`
	// LocalRepo is where the box keeps the set's restic repository,
	// <data>/sets/<id>/repo; the runner (M5b slice 2) creates it.
	LocalRepo string `json:"local_repo"`
	// Run is the set's backup state (contracts §19.9).
	Run SetRun `json:"run"`
	// The recovery onto a new box (contracts §22.5.6, §22.8): when the set
	// was adopted, whether its copy must be brought home first, when and
	// from which pairing it was, the pairings whose copies are not merged
	// yet, and a running fetch or merge job.
	AdoptedAt    time.Time `json:"adopted_at,omitzero"`
	FetchNeeded  bool      `json:"fetch_needed"`
	FetchedAt    time.Time `json:"fetched_at,omitzero"`
	FetchedFrom  string    `json:"fetched_from,omitempty"`
	MergePending []string  `json:"merge_pending,omitempty"`
	FetchJob     string    `json:"fetch_job,omitempty"`
	// Warnings are the set's own warnings and notes (Side ""): restic
	// unavailable, backup_old, local_corrupt, mirrors_grow; never null.
	Warnings []Warning `json:"warnings"`
	// Devices (contracts §24.11.2): "box" or "device"; for a device set
	// the device's id and name ("" after a revoke), when it was revoked,
	// the count of excluded snapshots (§24.10) and the newest consistent
	// snapshot's arrival.
	Source                string    `json:"source,omitempty"`
	DeviceID              string    `json:"device_id,omitempty"`
	Device                string    `json:"device,omitempty"`
	DeviceRevokedAt       time.Time `json:"device_revoked_at,omitzero"`
	TimeMismatch          int       `json:"time_mismatch,omitempty"`
	LastSnapshotArrivedAt time.Time `json:"last_snapshot_arrived_at,omitzero"`
}

// SetDestination is one friend a set goes to.
type SetDestination struct {
	PartnerID string `json:"partner_id"`
	Partner   string `json:"partner"` // name (alias or display name)
	// AddedAt is when the friend was added; with all_friends the later of
	// when all_friends was turned on and when the pairing was made.
	AddedAt time.Time `json:"added_at"`
	// Mirror is the state of the set's copy on this friend (contracts
	// §19.10).
	Mirror MirrorState `json:"mirror"`
}

// SetSchedule is when a set's backup runs.
type SetSchedule struct {
	IntervalS int64  `json:"interval_s"`
	At        string `json:"at"` // HH:MM, local time
	JitterS   int64  `json:"jitter_s"`
}

// SetRetention is a set's restic forget policy.
type SetRetention struct {
	KeepDaily   int `json:"keep_daily"`
	KeepWeekly  int `json:"keep_weekly"`
	KeepMonthly int `json:"keep_monthly"`
	KeepYearly  int `json:"keep_yearly"`
}

// SetRequest is the body of POST /v1/sets (absent fields take their
// defaults) and PUT /v1/sets/{ref} (absent fields are unchanged). Unknown
// keys are refused.
type SetRequest struct {
	Label    *string   `json:"label,omitempty"`
	Sources  *[]string `json:"sources,omitempty"`
	Excludes *[]string `json:"excludes,omitempty"`
	// Destinations are partner references (an ID, a unique ID prefix of
	// at least 4 hex characters, an alias or a display name).
	Destinations *[]string            `json:"destinations,omitempty"`
	AllFriends   *bool                `json:"all_friends,omitempty"`
	Schedule     *SetScheduleRequest  `json:"schedule,omitempty"`
	Retention    *SetRetentionRequest `json:"retention,omitempty"`
	Paused       *bool                `json:"paused,omitempty"`
}

// SetScheduleRequest is the schedule part of a SetRequest; each field is
// optional.
type SetScheduleRequest struct {
	IntervalS *int64  `json:"interval_s,omitempty"`
	At        *string `json:"at,omitempty"`
	JitterS   *int64  `json:"jitter_s,omitempty"`
}

// SetRetentionRequest is the retention part of a SetRequest; each field
// is optional.
type SetRetentionRequest struct {
	KeepDaily   *int `json:"keep_daily,omitempty"`
	KeepWeekly  *int `json:"keep_weekly,omitempty"`
	KeepMonthly *int `json:"keep_monthly,omitempty"`
	KeepYearly  *int `json:"keep_yearly,omitempty"`
}

// RecoveryStatus is the household key's state (GET /v1/recovery).
type RecoveryStatus struct {
	Initialized  bool      `json:"initialized"` // a household key exists
	CreatedAt    time.Time `json:"created_at,omitzero"`
	SheetShownAt time.Time `json:"sheet_shown_at,omitzero"`
	Confirmed    bool      `json:"confirmed"`
	ConfirmedAt  time.Time `json:"confirmed_at,omitzero"`
	// Warning is set while a backup set exists and the sheet is not
	// confirmed.
	Warning string `json:"warning,omitempty"`
	// Miscopied and Notice (POST /v1/recovery/import only) report check
	// words copied wrong on a sheet whose key is right: their positions
	// (1..42) and what to do.
	Miscopied []int  `json:"miscopied,omitempty"`
	Notice    string `json:"notice,omitempty"`
}

// RecoverySheet is the answer to POST /v1/recovery/sheet, the only local
// API answer that contains the household key (as words).
type RecoverySheet struct {
	Format     int        `json:"format"` // 1
	Rows       [][]string `json:"rows"`   // 8 rows: 4 key words, then the row's check word
	Final      []string   `json:"final"`  // 2 final check words
	Box        string     `json:"box"`
	Rendezvous string     `json:"rendezvous"`
	Partners   []string   `json:"partners"`
	CreatedAt  time.Time  `json:"created_at"` // when the key was generated
	Text       string     `json:"text"`       // the printable sheet
}

// RecoveryChallenge is the answer to POST /v1/recovery/challenge: four
// key-word positions to type from the sheet.
type RecoveryChallenge struct {
	ID        string    `json:"challenge_id"` // 32 hex, random
	Positions []int     `json:"positions"`    // 4 distinct key-word numbers, 1..32
	ExpiresAt time.Time `json:"expires_at"`
}

// RecoveryConfirmRequest is the body of POST /v1/recovery/confirm.
type RecoveryConfirmRequest struct {
	ChallengeID string   `json:"challenge_id"`
	Words       []string `json:"words"` // in the order of Positions
}

// RecoveryConfirmResult is the answer to POST /v1/recovery/confirm.
type RecoveryConfirmResult struct {
	Confirmed bool           `json:"confirmed"`
	Wrong     []int          `json:"wrong"` // positions typed wrong; never null
	Recovery  RecoveryStatus `json:"recovery"`
}
