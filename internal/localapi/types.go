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
	ID                 string    `json:"id"`
	Name               string    `json:"name"` // alias if set, else the display name
	DisplayName        string    `json:"display_name"`
	Kind               string    `json:"kind"`
	Slot               string    `json:"slot"`
	PublicKey          string    `json:"public_key"`
	TunnelAddress      string    `json:"tunnel_address"`
	VerificationPhrase string    `json:"verification_phrase"`
	QuotaOfferedBytes  uint64    `json:"quota_offered_bytes"`
	QuotaReceivedBytes uint64    `json:"quota_received_bytes"`
	Forwarder          string    `json:"forwarder"` // "127.0.0.1:8431"
	RepoURL            string    `json:"repo_url"`  // "rest:http://127.0.0.1:8431/"
	Connection         string    `json:"connection"`
	LastHandshakeAt    time.Time `json:"last_handshake_at,omitzero"`
	Endpoint           string    `json:"endpoint,omitempty"`
	FirstConnectedAt   time.Time `json:"first_connected_at,omitzero"`
	PartnerSoftware    string    `json:"partner_software,omitempty"`
	ProtoVersion       int       `json:"proto_version"`
	LastError          string    `json:"last_error,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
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

// Diagnosis is the answer to GET /v1/diagnose.
type Diagnosis struct {
	Rendezvous     RendezvousDiagnosis `json:"rendezvous"`
	UDPPort        uint16              `json:"udp_port"`
	ManualEndpoint string              `json:"manual_endpoint,omitempty"`
	IPv4           FamilyDiagnosis     `json:"ipv4"` // M3 fills Observed and Mapping
	IPv6           FamilyDiagnosis     `json:"ipv6"`
	Summary        string              `json:"summary"` // plain sentences, plan §7.4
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
	Available bool     `json:"available"`
	Observed  []string `json:"observed,omitempty"`
	Mapping   string   `json:"mapping"` // "unknown" | "stable" | "varies"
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
