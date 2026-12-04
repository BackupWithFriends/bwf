// Package localapi holds the local API between bwfd and its clients (the
// bwf CLI, tests, and later the web UI): the request and response types,
// a Client that talks to bwfd over its unix socket, quota parsing, and the
// default data directory and socket paths (contracts §11.3).
//
// It contains no daemon logic; internal/daemon serves the API. It imports
// no other bwf package (contracts §0.2), so that cmd/bwf stays small.
//
// The socket's file mode (0600, in a 0700 data directory) is the only
// authentication: whoever can open the socket is the box's administrator.
package localapi

import "time"

// Status is the answer to GET /v1/status.
type Status struct {
	Box            BoxStatus    `json:"box"`
	Partners       []Partner    `json:"partners"`
	PendingInvites []InviteInfo `json:"pending_invites"`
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
	// StorageAppendOnly is this box's policy for the partner's
	// repository: deletes are refused while it is true (plan §8.1).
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
}

// Settings is the body of GET and PUT /v1/settings. In a PUT, fields that
// are present are set and absent (nil) fields are left unchanged.
type Settings struct {
	DisplayName    *string `json:"display_name,omitempty"`
	Rendezvous     *string `json:"rendezvous,omitempty"`
	UDPPort        *uint16 `json:"udp_port,omitempty"` // takes effect at the next start
	ManualEndpoint *string `json:"manual_endpoint,omitempty"`
	ForwarderBind  *string `json:"forwarder_bind,omitempty"`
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
	CodePairingFailed   = "pairing_failed"
	CodeNotImplemented  = "not_implemented"
	CodeRendezvousError = "rendezvous_error"
	CodeUnknownAPI      = "unknown_api"
	CodeInternal        = "internal"
)
