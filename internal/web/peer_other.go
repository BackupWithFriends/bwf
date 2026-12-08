//go:build !linux

package web

import "net/netip"

// samePeerAccount is the peer check of the sign-in link on systems other
// than Linux (contracts §26.8.3 step 5): only the loopback check, done by
// the caller, applies. macOS and Windows do not show another account's
// process arguments to a standard user, so the URL handed to the browser
// is not visible to other accounts there (relied on, §26.9.2).
func samePeerAccount(remote, local netip.AddrPort, uid int) error { return nil }
