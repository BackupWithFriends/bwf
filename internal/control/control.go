// Package control is the small JSON-over-HTTP API that paired boxes use
// with each other inside the tunnel (plan §8.2, contracts §10).
//
// It is served on the box's own tunnel address, TCP port 8001, inside the
// in-process network stack. The caller is identified by its tunnel source
// address: WireGuard only accepts packets from a partner whose source is
// that partner's own derived /128 (AllowedIPs), so the address names the
// partner. No passwords are used inside the tunnel.
//
// POST /v1/hello (M2) exchanges software versions and agrees on the
// highest common control API version; the daemon also uses it as its
// liveness ping (contracts §18.2). GET /v1/status (M5) reports the
// caller's repositories on this box (contracts §18.1). POST /v1/unpair
// answers 501 until M7.
//
// This package imports no other bwf package (contracts §0.2). It never logs
// secrets: nothing it handles is secret.
package control

import (
	"fmt"
	"slices"
)

// Port is the control API's TCP port on the tunnel address.
const Port = 8001

// Versions lists the control API versions this package speaks. Treat it as
// read-only.
var Versions = []int{1}

// maxBody is the largest request or response body, in bytes.
const maxBody = 4096

// maxVersions is the longest control_versions list accepted.
const maxVersions = 16

// maxSoftwareLen is the longest software string accepted (as in the pairing
// message, contracts §4.2).
const maxSoftwareLen = 64

// HelloRequest is the body of POST /v1/hello.
type HelloRequest struct {
	ControlVersions []int  `json:"control_versions"`
	Software        string `json:"software"`
}

// HelloResponse is the 200 answer to POST /v1/hello. ControlVersion is the
// highest version in both lists; later calls use /v{ControlVersion}/...
type HelloResponse struct {
	ControlVersion  int    `json:"control_version"`
	ControlVersions []int  `json:"control_versions"`
	Software        string `json:"software"`
}

// errorBody is the JSON form of every error answer. ControlVersions is set
// only for no_common_version, so that the client can name both lists.
type errorBody struct {
	Error           string `json:"error"`
	Message         string `json:"message"`
	ControlVersions []int  `json:"control_versions,omitempty"`
	// RetryAfterS is set only for a device's 409 busy (contracts §24.6).
	RetryAfterS int64 `json:"retry_after_s,omitempty"`
}

// VersionError reports that two boxes share no control API version. It is
// this package's copy of the type in contracts §4.3, with the same message.
type VersionError struct {
	Protocol string // "control API"
	Ours     []int
	Theirs   []int
}

// Error names both lists, for example:
//
//	no common control API version: this box supports [1], the partner's box supports [2]; update the older box
func (e *VersionError) Error() string {
	return fmt.Sprintf("no common %s version: this server supports %v, the friend's server supports %v; update the older server",
		e.Protocol, e.Ours, e.Theirs)
}

// negotiate returns the highest version present in both lists, or 0.
func negotiate(ours, theirs []int) int {
	best := 0
	for _, v := range ours {
		if v > best && slices.Contains(theirs, v) {
			best = v
		}
	}
	return best
}

// validVersions checks a control_versions list: 1 to 16 entries, each from
// 1 to 65535.
func validVersions(vs []int) bool {
	if len(vs) < 1 || len(vs) > maxVersions {
		return false
	}
	for _, v := range vs {
		if v < 1 || v > 65535 {
			return false
		}
	}
	return true
}

// validSoftware checks 1 to 64 bytes of printable ASCII. A partner's
// software string is stored and shown to the user, so it must not carry
// control characters.
func validSoftware(s string) bool {
	if len(s) < 1 || len(s) > maxSoftwareLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
