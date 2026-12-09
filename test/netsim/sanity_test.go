//go:build netsim

package netsim

import (
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// helperIn runs a helper mode of this binary inside a namespace.
func helperIn(ns, mode, args string) (string, error) {
	self, _ := os.Executable()
	cmd := exec.Command("ip", "netns", "exec", ns, self)
	cmd.Env = append(os.Environ(), envHelper+"="+mode, "BWF_NETSIM_ARGS="+args)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// TestNATSanity checks the simulated routers themselves, without bwf: what
// a public host sees of a box's UDP port 41820 in each mode, and that the
// forward mode really forwards. A failure here is a harness bug, not a
// product bug.
func TestNATSanity(t *testing.T) {
	requireInner(t)
	// observe has the box send from :41820 to two public ports and returns
	// the two source addresses the "internet" saw.
	observe := func(t *testing.T, tp *topology, h home) [2]string {
		var got [2]string
		var conns [2]*net.UDPConn
		for i := range conns {
			c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(rvAddr4), Port: 9001 + i})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			conns[i] = c
		}
		if out, err := helperIn(h.boxNS, "udpsend", rvAddr4+":9001 "+rvAddr4+":9002"); err != nil {
			t.Fatalf("udpsend: %v %s", err, out)
		}
		for i, c := range conns {
			_, from, err := c.ReadFromUDP(make([]byte, 64))
			if err != nil {
				t.Fatalf("nothing arrived on port %d: %v", 9001+i, err)
			}
			got[i] = from.String()
		}
		return got
	}
	for _, c := range []struct {
		mode     string
		sameMap  bool
		wantPort bool // port 41820 preserved
	}{
		{ModeCone, true, true},
		{ModeSymmetric, false, false},
	} {
		t.Run("map_"+c.mode, func(t *testing.T) {
			tp := newTopology(t)
			tp.setNAT(homeA, c.mode, false)
			got := observe(t, tp, homeA)
			t.Logf("public sees %v", got)
			if !strings.HasPrefix(got[0], routerA4+":") {
				t.Errorf("source %s is not the router's wan address", got[0])
			}
			if (got[0] == got[1]) != c.sameMap {
				t.Errorf("same mapping for both destinations = %v, want %v", got[0] == got[1], c.sameMap)
			}
			if c.wantPort && got[0] != routerA4+":41820" {
				t.Errorf("port not preserved: %s", got[0])
			}
		})
	}
	t.Run("forward", func(t *testing.T) {
		tp := newTopology(t)
		tp.setNAT(homeB, ModeForward, true)
		type res struct {
			out string
			err error
		}
		ch := make(chan res, 1)
		go func() { o, e := helperIn(nsBoxB, "udplisten", ""); ch <- res{o, e} }()
		time.Sleep(500 * time.Millisecond)
		c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP(routerB4), Port: fwdPort})
		if err != nil {
			t.Fatal(err)
		}
		c.Write([]byte("hello"))
		r := <-ch
		if r.err != nil {
			t.Fatalf("server did not receive the forwarded datagram: %v %s", r.err, r.out)
		}
		t.Logf("server saw source %s", r.out)
	})
	t.Run("v6_routed_stateful", func(t *testing.T) {
		tp := newTopology(t)
		tp.setNAT(homeA, ModeCone, false)
		tp.setNAT(homeB, ModeCone, false)
		// Unsolicited v6 from a's box to b's box must be dropped; after b's
		// box sent first (simultaneous open), a's reply path works.
		out := inNS(t, nsBoxA, "ping -6 -c3 -W1 fdbf:5000:250::10 >/dev/null && echo rv-reachable")
		if !strings.Contains(out, "rv-reachable") {
			t.Fatalf("server a cannot reach the meeting point over v6: %s", out)
		}
		if out, err := runErr(nil, "ip", "netns", "exec", nsBoxA, "ping", "-6", "-c2", "-W1", "fdbf:5000:b::10"); err == nil {
			t.Errorf("unsolicited v6 ping into home b succeeded; firewall not stateful:\n%s", out)
		}
	})
}
