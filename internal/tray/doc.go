// Package tray is the logic of bwf-tray, the manager in the system tray
// (contracts §26.3 to §26.12): what the tray shows (the model, derived
// from the daemon's status by a pure function), how often it asks
// (polling with back-off), what each menu item does, the one-time
// sign-in link of "Open bwf", the "Start at login" entry per system, and
// the single-instance lock.
//
// The trust boundary is the local API socket: the tray talks to the local
// bwfd over it with localapi.Client and to nothing else. It listens on
// nothing, reads no file of the data directory, and the daemon does not
// know it exists. Text from the daemon is cleaned before it is shown;
// the sign-in link is held only for the call that opens it and is never
// logged or shown.
//
// Drawing is behind the Backend interface: cmd/bwf-tray wires the real
// system-tray library, tests a fake. No package here imports the tray
// library.
package tray
