//go:build netsim

package netsim

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The topology mirrors test/vmlab (same addresses, same NAT rulesets):
//
//	internet (this process' root namespace, bridge "wan"
//	          172.31.250.10 / fdbf:5000:250::10, rendezvous here)
//	   |                          |
//	 ns bwf-ra  wan .11/::11    ns bwf-rb  wan .12/::12     (eth0)
//	            lan 10.99.1.1 / fdbf:5000:a::1    10.99.2.1 / fdbf:5000:b::1   (eth1)
//	   |                          |
//	 ns bwf-ba  10.99.1.10      ns bwf-bb  10.99.2.10
const (
	nsRouterA = "bwf-ra"
	nsRouterB = "bwf-rb"
	nsBoxA    = "bwf-ba"
	nsBoxB    = "bwf-bb"

	rvAddr4 = "172.31.250.10"
	rvAddr6 = "fdbf:5000:250::10"
	// rvAddr6Alt is a second IPv6 address of the rendezvous host, not in
	// DNS, which the kernel prefers as source towards the homes.
	rvAddr6Alt = "fdbf:5000:250::99"
	// rvName resolves to both rendezvous addresses through a private
	// /etc/hosts (installHosts), like rv.bwf.lab in test/vmlab. The daemon
	// derives its echo targets from the rendezvous host, so an IPv4 literal
	// here would mean no IPv6 discovery at all.
	rvName  = "rv.bwf.lab"
	rvHTTP  = "http://" + rvName + ":8080"
	boxPort = 41820 // the boxes' UDP port
	// fwdPort is the public UDP port a "forward" router passes to the box's
	// boxPort. It differs from boxPort on purpose: outbound traffic keeps
	// boxPort (port-preserving masquerade), so the echo sees the box at
	// <wan>:41820, which is NOT forwarded. Only the manual endpoint
	// <wan>:51820 reaches the box unsolicited, so the "port forward" row
	// passes only if the manual endpoint is published and used.
	fwdPort  = 51820
	wanBr    = "wan"
	routerA4 = "172.31.250.11"
	routerB4 = "172.31.250.12"
)

// home describes one side's addresses.
type home struct {
	routerNS, boxNS string
	wan4, wan6      string // router wan addresses (without prefix)
	lanNet4         string // "10.99.1"
	lan6            string // "fdbf:5000:a" (prefix, /64)
	peerLan6        string // the other home's /64
	peerWan6        string // the other router's wan v6 address
	vethWan         string // router end on the bridge, in the root namespace
}

var (
	homeA = home{nsRouterA, nsBoxA, routerA4, "fdbf:5000:250::11", "10.99.1", "fdbf:5000:a", "fdbf:5000:b::/64", "fdbf:5000:250::12", "vwana"}
	homeB = home{nsRouterB, nsBoxB, routerB4, "fdbf:5000:250::12", "10.99.2", "fdbf:5000:b", "fdbf:5000:a::/64", "fdbf:5000:250::11", "vwanb"}
)

func (h home) box4() string { return h.lanNet4 + ".10" }

// run runs a command and fails the test with its output if it fails.
func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := runErr(nil, name, args...)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return out
}

func runErr(stdin []byte, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// inNS runs "ip netns exec ns sh -c script" and fails on error.
func inNS(t *testing.T, ns, script string) string {
	t.Helper()
	return run(t, "ip", "netns", "exec", ns, "sh", "-ec", script)
}

// requireInner skips the test unless it runs in the unshared namespaces.
func requireInner(t *testing.T) {
	t.Helper()
	if os.Getenv(envInner) != "1" {
		t.Skip("netsim: needs 'unshare -rnm' (unprivileged user namespaces); see README.md")
	}
}

// topology is a built network.
type topology struct {
	t *testing.T
}

// newTopology builds the whole network for one test and registers its
// teardown. Every test gets a fresh one, so NAT state never leaks between
// tests.
func newTopology(t *testing.T) *topology {
	t.Helper()
	requireInner(t)
	// A private /run so "ip netns" has somewhere to put its bind mounts.
	if _, err := os.Stat("/run/netns"); err != nil {
		run(t, "mount", "-t", "tmpfs", "tmpfs", "/run")
		if err := os.MkdirAll("/run/netns", 0o755); err != nil {
			t.Fatal(err)
		}
	}
	installHosts(t)
	tp := &topology{t: t}
	t.Cleanup(tp.teardown)
	// Leftovers from an aborted run in the same namespace cannot exist (the
	// whole namespace dies with its process), but be tidy anyway.
	tp.teardown()

	run(t, "ip", "link", "set", "lo", "up")
	for _, ns := range []string{nsRouterA, nsRouterB, nsBoxA, nsBoxB} {
		run(t, "ip", "netns", "add", ns)
		inNS(t, ns, "ip link set lo up")
	}
	// The internet: a bridge in the root namespace, with the rendezvous address.
	run(t, "ip", "link", "add", wanBr, "type", "bridge")
	run(t, "ip", "addr", "add", rvAddr4+"/24", "dev", wanBr)
	run(t, "ip", "-6", "addr", "add", rvAddr6+"/64", "dev", wanBr, "nodad")
	run(t, "ip", "-6", "addr", "add", rvAddr6Alt+"/64", "dev", wanBr, "nodad")
	run(t, "ip", "link", "set", wanBr, "up")

	for _, h := range []home{homeA, homeB} {
		// router wan <-> bridge
		run(t, "ip", "link", "add", h.vethWan, "type", "veth", "peer", "name", "eth0", "netns", h.routerNS)
		run(t, "ip", "link", "set", h.vethWan, "master", wanBr, "up")
		// router lan <-> box
		run(t, "ip", "-n", h.routerNS, "link", "add", "eth1", "type", "veth", "peer", "name", "eth0", "netns", h.boxNS)

		inNS(t, h.routerNS, fmt.Sprintf(`
sysctl -qw net.ipv4.ip_forward=1 net.ipv6.conf.all.forwarding=1
ip addr add %[1]s/24 dev eth0
ip -6 addr add %[2]s/64 dev eth0 nodad
ip addr add %[3]s.1/24 dev eth1
ip -6 addr add %[4]s::1/64 dev eth1 nodad
ip link set eth0 up
ip link set eth1 up
ip -6 route add %[5]s via %[6]s
`, h.wan4, h.wan6, h.lanNet4, h.lan6, h.peerLan6, h.peerWan6))
		inNS(t, h.boxNS, fmt.Sprintf(`
ip addr add %[1]s.10/24 dev eth0
ip -6 addr add %[2]s::10/64 dev eth0 nodad
ip link set eth0 up
ip route add default via %[1]s.1
ip -6 route add default via %[2]s::1
`, h.lanNet4, h.lan6))
		// The rendezvous host needs a way back to each LAN's v6 prefix (v4 is
		// NATed). The route prefers a second address, rvAddr6Alt, as source:
		// like the VM lab's rendezvous (static address in DNS plus a SLAAC
		// address), the host has two IPv6 addresses and the kernel would pick
		// the one that is not in DNS. The echo must still answer from the
		// address it was asked on (internal/echo/reply.go).
		run(t, "ip", "-6", "route", "add", h.lan6+"::/64", "via", h.wan6, "src", rvAddr6Alt)
	}
	return tp
}

// installHosts bind-mounts a copy of /etc/hosts with rvName added over
// /etc/hosts, once per inner process. "unshare -m" gave this process a
// private mount namespace, so the host's file is untouched; the daemons
// and the CLI (started later, under "ip netns exec") inherit the mount.
func installHosts(t *testing.T) {
	t.Helper()
	if b, err := os.ReadFile("/etc/hosts"); err == nil && strings.Contains(string(b), rvName) {
		return
	}
	orig, _ := os.ReadFile("/etc/hosts")
	content := fmt.Sprintf("%s\n%s %s\n%s %s\n", orig, rvAddr4, rvName, rvAddr6, rvName)
	// /run is the private tmpfs mounted above.
	path := "/run/bwf-netsim-hosts"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, "mount", "--bind", path, "/etc/hosts")
}

func (tp *topology) teardown() {
	for _, ns := range []string{nsRouterA, nsRouterB, nsBoxA, nsBoxB} {
		exec.Command("ip", "netns", "del", ns).Run()
	}
	exec.Command("ip", "link", "del", homeA.vethWan).Run()
	exec.Command("ip", "link", "del", homeB.vethWan).Run()
	exec.Command("ip", "link", "del", wanBr).Run()
}

// NAT modes, as in test/vmlab/nat-mode.sh.
const (
	ModeCone         = "cone"
	ModeSymmetric    = "symmetric"
	ModeSymmetricNo6 = "symmetric-nov6"
	ModeForward      = "forward"
	ModeCGNAT        = "cgnat"
)

// natRuleset returns the nftables ruleset for a router in the given mode.
// It is the ruleset of test/vmlab/nat-mode.sh with the same chains and
// comments; keep the two in step.
func natRuleset(h home, mode string, nov6 bool) string {
	lan := h.lanNet4 + ".0/24"
	masq, dnat, drop6, fwdrule := "masquerade", "", "", ""
	switch mode {
	case ModeSymmetric, ModeSymmetricNo6, ModeCGNAT:
		masq = "masquerade random,fully-random"
	case ModeForward:
		dnat = fmt.Sprintf(`iifname "eth0" udp dport %d dnat to %s:%d`, fwdPort, h.box4(), boxPort)
		fwdrule = fmt.Sprintf(`iifname "eth0" ip daddr %s udp dport %d ct status dnat accept`, h.box4(), boxPort)
	}
	if mode == ModeCGNAT || mode == ModeSymmetricNo6 || nov6 {
		drop6 = "meta nfproto ipv6 counter drop"
	}
	return fmt.Sprintf(`flush ruleset
# bwf netsim router %s, mode=%s nov6=%v
table inet bwf_fw {
  # Drop unsolicited NEW UDP arriving on the WAN before conntrack confirms it. Otherwise an
  # early peer punch (arriving before the server has a mapping) creates a local conntrack entry
  # for the 5-tuple, and masquerade then cannot preserve the server's source port. Do not remove.
  chain input {
    type filter hook input priority filter; policy accept;
    iifname "eth0" meta l4proto udp ct state new drop
  }
  chain forward {
    type filter hook forward priority filter; policy drop;
    %s
    ct state established,related accept
    ct state invalid drop
    iifname "eth1" oifname "eth0" accept
    %s
  }
}
table ip bwf_nat {
  chain prerouting {
    type nat hook prerouting priority dstnat; policy accept;
    %s
  }
  chain postrouting {
    type nat hook postrouting priority srcnat; policy accept;
    oifname "eth0" ip saddr %s %s   # only LAN traffic; never the router's own
  }
}
`, h.routerNS, mode, nov6, drop6, fwdrule, dnat, lan, masq)
}

// setNAT loads a NAT mode on a router and flushes its conntrack table.
func (tp *topology) setNAT(h home, mode string, nov6 bool) {
	t := tp.t
	t.Helper()
	rules := natRuleset(h, mode, nov6)
	if out, err := runErr([]byte(rules), "ip", "netns", "exec", h.routerNS, "nft", "-f", "-"); err != nil {
		t.Fatalf("loading %s on %s: %v\n%s\n%s", mode, h.routerNS, err, out, rules)
	}
	tp.flushConntrack(h)
	t.Logf("%s: NAT mode %s nov6=%v", h.routerNS, mode, nov6)
}

// flushConntrack empties the router's conntrack table (like conntrack -F).
func (tp *topology) flushConntrack(h home) {
	t := tp.t
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ip", "netns", "exec", h.routerNS, self)
	cmd.Env = append(os.Environ(), envHelper+"=flushct")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("flush conntrack on %s: %v\n%s", h.routerNS, err, out)
	}
}

// changeWanAddr gives the router a new IPv4 WAN address (like a DHCP lease
// change). Masquerade picks up the new source address by itself; the stale
// conntrack entries, which still say "translate to the old address", are
// flushed as the lab does.
func (tp *topology) changeWanAddr(h home, from, to string) {
	t := tp.t
	t.Helper()
	inNS(t, h.routerNS, fmt.Sprintf("ip addr del %s/24 dev eth0; ip addr add %s/24 dev eth0", from, to))
	tp.flushConntrack(h)
	t.Logf("%s: wan address %s -> %s", h.routerNS, from, to)
}

// dumpNetwork returns routing and NAT state of both routers for failure output.
func (tp *topology) dumpNetwork() string {
	var b strings.Builder
	for _, h := range []home{homeA, homeB} {
		out, _ := runErr(nil, "ip", "netns", "exec", h.routerNS, "sh", "-c", "ip -br addr; nft list ruleset; cat /proc/net/nf_conntrack 2>/dev/null | grep -i udp | head -40")
		fmt.Fprintf(&b, "--- router %s ---\n%s\n", h.routerNS, out)
	}
	return b.String()
}
