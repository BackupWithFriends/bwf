//go:build netsim

package netsim

import (
	"testing"
)

// TestDeviceTopologySanity checks the device namespace's plumbing without
// any bwf process but the rendezvous: at home (router A) the device
// reaches the box's LAN address directly and the rendezvous through NAT; in
// the hotel (router B) it reaches the rendezvous and not the box's LAN
// address; and the nft additions load again after each setNAT flushes the
// ruleset. A failure here is a harness bug, not a device bug.
func TestDeviceTopologySanity(t *testing.T) {
	requireInner(t)
	tp := newTopology(t)
	startRendezvous(t, t.TempDir())
	tp.setNAT(homeA, ModeCone, true)
	tp.addDeviceRules(homeA, ModeCone)
	tp.setNAT(homeB, ModeCone, true)
	tp.addDeviceRules(homeB, ModeCone)
	tp.addDeviceNS()

	inDevice := func(script string) error {
		_, err := runErr(nil, "ip", "netns", "exec", nsDevice, "sh", "-c", script)
		return err
	}
	rendezvous := "curl -sf -m 3 " + rvHTTP + "/v1/info >/dev/null"
	lan := "ping -c 1 -W 2 " + homeA.box4() + " >/dev/null"

	tp.attachDevice(homeA)
	if err := inDevice(lan); err != nil {
		t.Errorf("at home the client cannot reach the server's LAN address: %v", err)
	}
	if err := inDevice(rendezvous); err != nil {
		t.Errorf("at home the client cannot reach the meeting point: %v", err)
	}
	tp.moveDevice(homeB)
	if err := inDevice(rendezvous); err != nil {
		t.Errorf("in the hotel the client cannot reach the meeting point: %v", err)
	}
	if err := inDevice(lan); err == nil {
		t.Errorf("in the hotel the client reaches the server's private LAN address")
	}
	// The firewall additions come back after a ruleset flush, in the modes
	// TestDeviceRoaming uses.
	tp.setNAT(homeA, ModeForward, true)
	tp.addDeviceRules(homeA, ModeForward)
	tp.setNAT(homeB, ModeSymmetricNo6, true)
	tp.addDeviceRules(homeB, ModeSymmetricNo6)
	if err := inDevice(rendezvous); err != nil {
		t.Errorf("behind a symmetric NAT the client cannot reach the meeting point: %v", err)
	}
	tp.moveDevice(homeA)
	if err := inDevice(lan); err != nil {
		t.Errorf("back home (router A in forward mode) the client cannot reach the server's LAN: %v", err)
	}
	if err := inDevice(rendezvous); err != nil {
		t.Errorf("back home the client cannot reach the meeting point: %v", err)
	}
}
