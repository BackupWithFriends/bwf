package pairing

import "fmt"

// VersionError means two boxes share no protocol version (contracts §4.3).
// The control and rendezvous packages have their own copies with the same
// message format.
type VersionError struct {
	Protocol string // "pair protocol", "control API" or "meeting point API"
	Ours     []int
	Theirs   []int
}

// Error names both lists, for example:
//
//	no common pair protocol version: this box supports [1], the partner's box supports [2]; update the older box
func (e *VersionError) Error() string {
	return fmt.Sprintf("no common %s version: this server supports %v, the friend's server supports %v; update the older server",
		e.Protocol, e.Ours, e.Theirs)
}

// NegotiateVersion returns the highest pair protocol version present in
// both lists. If there is none (including when either list is empty) it
// returns a *VersionError.
func NegotiateVersion(ours, theirs []int) (int, error) {
	best := 0
	for _, o := range ours {
		for _, t := range theirs {
			if o == t && o > best {
				best = o
			}
		}
	}
	if best < 1 {
		return 0, &VersionError{Protocol: "pair protocol", Ours: ours, Theirs: theirs}
	}
	return best, nil
}
