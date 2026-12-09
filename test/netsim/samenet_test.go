//go:build netsim

package netsim

// Two partner boxes on the same network (contracts §13.3.1, DECISIONS.md
// "Owner decisions after M8").
//
// TestSameNetwork/same_router puts a third box, carol, behind alice's
// router, on a second LAN subnet that the router routes to alice's
// without NAT:
//
//	router A  eth1 10.99.1.1/24  -> alice 10.99.1.10 (bwf-ba)
//	          eth2 10.99.3.1/24  -> carol 10.99.3.10 (bwf-bc)
//
// Both are masqueraded to 172.31.250.11 towards the WAN, so the
// rendezvous sees the same public address for both (with different
// ports). The routers here do no hairpin NAT: a packet from inside to the
// router's own WAN address is delivered to the router itself (there is no
// DNAT rule, and conntrack does not match it to the other box's mapping),
// so the observed addresses alone never connect the two. IPv6 is dropped
// by the router (nov6), so the LAN IPv4 addresses are the only path, and
// each box must reach the other at exactly its LAN address.
//
// TestSameNetwork/different_routers is the ordinary pair behind two cone
// NATs: they connect over the routers' WAN addresses, and neither box
// ever publishes (or installs) a LAN address, which is checked in the
// daemons' debug logs ("published this server's addresses" lists the
// candidates).

import (
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const nsBoxC = "bwf-bc"

// homeA2 is carol's place behind router A. Only the fields startBox and
// box4 use are set: carol has no IPv6 (router A drops it in this test).
var homeA2 = home{routerNS: nsRouterA, boxNS: nsBoxC, wan4: routerA4, lanNet4: "10.99.3"}

// addSecondBox creates carol's namespace behind router A and lets her
// subnet through the router: to and from alice's LAN without NAT, and
// masqueraded (cone, like the LAN) towards the WAN. Call after setNAT,
// which flushes the ruleset.
func (tp *topology) addSecondBox() {
	t := tp.t
	t.Helper()
	exec.Command("ip", "netns", "del", nsBoxC).Run()
	run(t, "ip", "netns", "add", nsBoxC)
	t.Cleanup(func() { exec.Command("ip", "netns", "del", nsBoxC).Run() })
	inNS(t, nsBoxC, "ip link set lo up")
	run(t, "ip", "-n", nsRouterA, "link", "add", "eth2", "type", "veth", "peer", "name", "eth0", "netns", nsBoxC)
	inNS(t, nsRouterA, fmt.Sprintf("ip addr add %s.1/24 dev eth2; ip link set eth2 up", homeA2.lanNet4))
	inNS(t, nsBoxC, fmt.Sprintf("ip addr add %[1]s.10/24 dev eth0; ip link set eth0 up; ip route add default via %[1]s.1", homeA2.lanNet4))
	rules := fmt.Sprintf(`add rule inet bwf_fw forward iifname "eth2" accept
add rule inet bwf_fw forward iifname "eth1" oifname "eth2" accept
add rule ip bwf_nat postrouting oifname "eth0" ip saddr %s.0/24 masquerade
`, homeA2.lanNet4)
	if out, err := runErr([]byte(rules), "ip", "netns", "exec", nsRouterA, "nft", "-f", "-"); err != nil {
		t.Fatalf("second server rules on %s: %v\n%s", nsRouterA, err, out)
	}
}

func TestSameNetwork(t *testing.T) {
	t.Run("same_router", runSameRouter)
	t.Run("different_routers", runDifferentRouters)
}

// logDir is where a test's process logs go (kept under BWF_NETSIM_LOGDIR
// if set), as newWorld does.
func logDir(t *testing.T) string {
	dir := t.TempDir()
	if keep := os.Getenv(envLogDir); keep != "" {
		dir = filepath.Join(keep, strings.ReplaceAll(t.Name(), "/", "_"))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runSameRouter(t *testing.T) {
	tp := newTopology(t)
	dir := logDir(t)
	rv := startRendezvous(t, dir)
	tp.setNAT(homeA, ModeCone, true)
	tp.addSecondBox()
	// Bob's home is not used; router B stays without rules.
	w := &world{t: t, tp: tp, rv: rv, budget: envDuration(envDeadline, 150*time.Second)}
	w.alice = startBox(t, dir, "alice", homeA)
	w.bob = startBox(t, dir, "carol", homeA2)
	t.Cleanup(w.dumpOnFailure)
	pair(t, w.alice, w.bob)
	t.Log("paired")

	if ok, last := w.waitConnected(time.Time{}); !ok {
		t.Fatalf("not connected within %v (no hairpin NAT: only the LAN addresses work): %s", w.budget, last)
	}
	for _, x := range []*box{w.alice, w.bob} {
		y := w.other(x)
		want := netip.AddrPortFrom(netip.MustParseAddr(y.h.box4()), boxPort)
		if got := partnerEndpoint(t, x); got != want {
			t.Errorf("%s reaches %s at %v, want its LAN address %v", x.name, y.name, got, want)
		} else {
			t.Logf("%s reaches %s at its LAN address %v", x.name, y.name, got)
		}
		// Each box published its LAN address to the other (the log check
		// that different_routers relies on can see it).
		if n := publishedWith(t, x, x.h.box4()); n == 0 {
			t.Errorf("%s: no published candidate list contains its LAN address %s", x.name, x.h.box4())
		}
	}
}

func runDifferentRouters(t *testing.T) {
	w := newWorld(t, nat{ModeCone, true}, nat{ModeCone, true}, nil)
	if ok, last := w.waitConnected(time.Time{}); !ok {
		t.Fatalf("not connected within %v: %s", w.budget, last)
	}
	for _, x := range []*box{w.alice, w.bob} {
		y := w.other(x)
		if got := partnerEndpoint(t, x); got.Addr() != netip.MustParseAddr(y.h.wan4) {
			t.Errorf("%s reaches %s at %v, want its router's WAN address %s", x.name, y.name, got, y.h.wan4)
		}
	}
	// Give each box time for a few more publishes and fetches after
	// connecting, then check that no box ever published, or was told, a
	// LAN address.
	time.Sleep(10 * time.Second)
	for _, x := range []*box{w.alice, w.bob} {
		if publishedWith(t, x, "") == 0 {
			t.Fatalf("%s: no \"published this server's addresses\" line in the log (is it at debug level?)", x.name)
		}
		if n := publishedWith(t, x, "10.99."); n > 0 {
			t.Errorf("%s published a LAN address %d times to a friend behind another router", x.name, n)
		}
		y := w.other(x)
		b, err := os.ReadFile(x.d.log)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), y.h.box4()) {
			t.Errorf("%s's log mentions %s's LAN address %s", x.name, y.name, y.h.box4())
		}
	}
}

// publishedWith counts the lines of box x's log that record a publish of
// its candidate list and contain sub ("" counts every publish).
func publishedWith(t *testing.T, x *box, sub string) int {
	t.Helper()
	b, err := os.ReadFile(x.d.log)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "published this server's addresses") && strings.Contains(l, sub) {
			n++
		}
	}
	return n
}
