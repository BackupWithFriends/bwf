// Package rendezvous implements the rendezvous service (plan §5) and its
// client: a UDP address echo on two ports, write-once pairing mailboxes,
// and an endpoint-blob store, all held in memory with expiry.
//
// The rendezvous is deliberately dumb. Every body it stores is opaque,
// encrypted bytes. Mailbox and pair IDs are bearer tokens: they are kept as
// [32]byte map keys and are never logged, and neither are request paths or
// client IP addresses (docs/dev/contracts.md §6.8).
package rendezvous

import (
	"fmt"
	"slices"
	"time"
)

// API constants (docs/dev/contracts.md §1).
const (
	// MaxMailboxBody is the largest mailbox slot body, in bytes.
	MaxMailboxBody = 4096
	// MaxEndpointBody is the largest endpoint entry body, in bytes.
	MaxEndpointBody = 1024
	// MailboxTTL is how long a mailbox lives after its first write. A
	// deleted mailbox's tombstone lives until the same moment.
	MailboxTTL = 24 * time.Hour
	// EndpointTTL is how long an endpoint entry lives after its last write.
	EndpointTTL = 30 * 24 * time.Hour
	// MaxWait is the longest long poll the server holds.
	MaxWait = 60 * time.Second
)

// APIVersions lists the rendezvous API versions this package speaks.
// Treat it as read-only.
var APIVersions = []int{1}

// DefaultEchoPorts are the default UDP echo ports. Two ports let a box
// detect a NAT whose mapping depends on the destination (plan §7.4).
var DefaultEchoPorts = [2]uint16{41821, 41822}

// Slot is 'a' (inviter) or 'b' (acceptor). Same values as pairing.Slot.
type Slot byte

// The two slots.
const (
	SlotA Slot = 'a'
	SlotB Slot = 'b'
)

// valid reports whether s is SlotA or SlotB.
func (s Slot) valid() bool { return s == SlotA || s == SlotB }

// index returns 0 for SlotA and 1 for SlotB. Only call it on a valid slot.
func (s Slot) index() int {
	if s == SlotB {
		return 1
	}
	return 0
}

// String returns "a" or "b", or a placeholder for an invalid slot.
func (s Slot) String() string {
	if !s.valid() {
		return "(invalid slot)"
	}
	return string(rune(s))
}

// VersionError reports that this box and the rendezvous share no API
// version. It is this package's copy of the type in contracts §4.3.
type VersionError struct {
	Protocol string // "meeting point API"
	Host     string // the rendezvous, as host[:port]
	Ours     []int
	Theirs   []int
}

// Error returns, for example, "no common rendezvous API version: this box
// supports [1], the rendezvous at example.org supports [2]".
func (e *VersionError) Error() string {
	where := "the meeting point"
	if e.Host != "" {
		where = "the meeting point at " + e.Host
	}
	return fmt.Sprintf("no common %s version: this server supports %v, %s supports %v",
		e.Protocol, e.Ours, where, e.Theirs)
}

// CheckVersion returns a *VersionError if APIVersions does not contain 1.
// host names the server in the message.
func (i Info) CheckVersion(host string) error {
	if slices.Contains(i.APIVersions, 1) {
		return nil
	}
	return &VersionError{
		Protocol: "meeting point API",
		Host:     host,
		Ours:     slices.Clone(APIVersions),
		Theirs:   slices.Clone(i.APIVersions),
	}
}

// Info is the body of GET /v1/info (contracts §6.4).
type Info struct {
	Software    string   `json:"software"`
	Version     string   `json:"version"`
	APIVersions []int    `json:"api_versions"`
	EchoPorts   []uint16 `json:"echo_ports"`
	Limits      struct {
		MailboxBytes       int `json:"mailbox_bytes"`
		EndpointBytes      int `json:"endpoint_bytes"`
		MaxWaitSeconds     int `json:"max_wait_seconds"`
		MailboxTTLSeconds  int `json:"mailbox_ttl_seconds"`
		EndpointTTLSeconds int `json:"endpoint_ttl_seconds"`
	} `json:"limits"`
}
