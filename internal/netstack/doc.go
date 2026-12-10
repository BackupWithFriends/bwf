// Package netstack is a patched copy of wireguard-go's tun/netstack package
// (golang.zx2c4.com/wireguard, commit b3bc704ef0ee, MIT licence; tun.go keeps
// its upstream copyright header).
//
// The only change is in netTun: Close no longer closes the channel that
// WriteNotify sends on. Upstream's Close closed incomingPacket while a
// goroutine outside any lock (a gVisor timer, a gonet writer, or the WireGuard
// receive goroutine whose injected packet the stack answered) could still be
// sending on it, which panics with "send on closed channel" and is reported
// by the race detector. Here Close closes a separate done channel, and both
// Read and WriteNotify select on it. Close is also safe to call twice.
//
// Upstream pull requests #85 and #134 report the same race and are not
// merged. Drop this copy and import golang.zx2c4.com/wireguard/tun/netstack
// again once upstream ships a fix; TestCloseWhileSending fails against the
// unpatched code. The steps are in docs/dev/releasing.md, "Patched
// dependencies".
package netstack
