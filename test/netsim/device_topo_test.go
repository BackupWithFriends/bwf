//go:build netsim

package netsim

// The roaming laptop's network (contracts §24.19.3): a device namespace
// that moves between two networks, as a laptop does. It extends the
// topology of topo_test.go without changing it:
//
//	bwf-ba  box A, on home A's LAN (10.99.1.0/24, behind router A)
//	bwf-dv  the device. Its single interface eth0 is a veth whose other
//	        end is eth2 on a router:
//	          router A, 10.99.3.0/24: "at home". Routed to the box's LAN
//	          without NAT, so that the box's LAN address (its local
//	          candidate, 10.99.1.10) is reachable directly. Going out to
//	          the WAN it is masqueraded like the LAN.
//	          router B, 10.99.4.0/24: "in a hotel". Everything is NATed.
//
// Moving the device is deleting its veth and creating a new one on the
// other router: the daemon keeps running, sees its interface addresses
// change and must find its box again.

import (
	"fmt"
	"os/exec"
	"strings"
)

const (
	nsDevice    = "bwf-dv"
	devNetHome  = "10.99.3" // on router A (eth2 = .1, the device = .10)
	devNetHotel = "10.99.4" // on router B
)

// deviceNet is the /24 prefix ("10.99.3") the device uses behind router h.
func deviceNet(h home) string {
	if h.routerNS == nsRouterA {
		return devNetHome
	}
	return devNetHotel
}

// addDeviceNS creates the device's namespace (removed at the end of the
// test, with its veth).
func (tp *topology) addDeviceNS() {
	t := tp.t
	t.Helper()
	exec.Command("ip", "netns", "del", nsDevice).Run()
	run(t, "ip", "netns", "add", nsDevice)
	t.Cleanup(func() { exec.Command("ip", "netns", "del", nsDevice).Run() })
	inNS(t, nsDevice, "ip link set lo up")
}

// addDeviceRules lets the device's subnet behind router h through the
// firewall and NAT it towards the WAN in the router's NAT mode. It must be
// called after setNAT, which flushes the ruleset.
func (tp *topology) addDeviceRules(h home, mode string) {
	t := tp.t
	t.Helper()
	masq := "masquerade"
	switch mode {
	case ModeSymmetric, ModeSymmetricNo6, ModeCGNAT:
		masq = "masquerade random,fully-random"
	}
	rules := fmt.Sprintf(`add rule inet bwf_fw forward iifname "eth2" accept
add rule ip bwf_nat postrouting oifname "eth0" ip saddr %s.0/24 %s
`, deviceNet(h), masq)
	if out, err := runErr([]byte(rules), "ip", "netns", "exec", h.routerNS, "nft", "-f", "-"); err != nil {
		t.Fatalf("device rules on %s: %v\n%s", h.routerNS, err, out)
	}
}

// attachDevice plugs the device into router h's network.
func (tp *topology) attachDevice(h home) {
	t := tp.t
	t.Helper()
	net := deviceNet(h)
	run(t, "ip", "-n", h.routerNS, "link", "add", "eth2", "type", "veth", "peer", "name", "eth0", "netns", nsDevice)
	inNS(t, h.routerNS, fmt.Sprintf("ip addr add %s.1/24 dev eth2; ip link set eth2 up", net))
	inNS(t, nsDevice, fmt.Sprintf("ip addr add %[1]s.10/24 dev eth0; ip link set eth0 up; ip route add default via %[1]s.1", net))
	t.Logf("device attached to %s (%s.10)", h.routerNS, net)
}

// detachDevice unplugs the device (it has no network until attachDevice).
func (tp *topology) detachDevice() {
	t := tp.t
	t.Helper()
	if out, err := runErr(nil, "ip", "-n", nsDevice, "link", "del", "eth0"); err != nil && !strings.Contains(out, "Cannot find") {
		t.Fatalf("detaching the device: %v\n%s", err, out)
	}
}

// moveDevice moves the device to another network.
func (tp *topology) moveDevice(to home) {
	tp.detachDevice()
	tp.attachDevice(to)
}
