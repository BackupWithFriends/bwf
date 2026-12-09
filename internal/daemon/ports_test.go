package daemon

// A new device's ports (owner decision after M8; ports.go).

import (
	"net"
	"net/netip"
	"strconv"
	"testing"

	"github.com/backupwithfriends/bwf/internal/state"
)

// fakeProbe: the UDP ports in busyUDP and the web addresses in busyTCP
// are taken; random numbers come from seq in turn.
func fakeProbe(seq []int, busyUDP map[uint16]bool, busyTCP map[string]bool) *portProbe {
	i := 0
	return &portProbe{
		udpFree: func(p uint16) bool { return !busyUDP[p] },
		tcpFree: func(a string) bool { return !busyTCP[a] },
		intN: func(n int) int {
			v := seq[i%len(seq)] % n
			i++
			return v
		},
	}
}

func TestDevicePortsProbe(t *testing.T) {
	t.Parallel()
	// The first two random ports are taken; 8420 and 8421 too.
	p := fakeProbe([]int{0, 1, 848},
		map[uint16]bool{deviceUDPMin: true, deviceUDPMin + 1: true},
		map[string]bool{"127.0.0.1:8420": true, "127.0.0.1:8421": true})
	udp, udpOK, web, webOK := p.devicePorts()
	if !udpOK || udp != deviceUDPMin+848 {
		t.Errorf("udp %d %v, want %d", udp, udpOK, deviceUDPMin+848)
	}
	if !webOK || web != "127.0.0.1:8422" {
		t.Errorf("web %q %v, want 127.0.0.1:8422", web, webOK)
	}
	// The top of the range is reachable.
	p = fakeProbe([]int{deviceUDPMax - deviceUDPMin}, nil, nil)
	if udp, _, web, _ := p.devicePorts(); udp != deviceUDPMax || web != "127.0.0.1:8420" {
		t.Errorf("udp %d web %q", udp, web)
	}
	// Nothing free: not ok, so the defaults stay.
	all := map[string]bool{}
	for i := range deviceWebPorts {
		all["127.0.0.1:"+strconv.Itoa(state.DefaultWebPort+i)] = true
	}
	p = &portProbe{udpFree: func(uint16) bool { return false }, tcpFree: func(a string) bool { return !all[a] }, intN: func(int) int { return 0 }}
	if _, udpOK, _, webOK := p.devicePorts(); udpOK || webOK {
		t.Errorf("nothing free, yet udp %v web %v", udpOK, webOK)
	}
}

// TestNewDevicePortsStored: a new device stores the chosen ports and
// keeps them at the next start; a new box, an existing device and an
// existing box keep theirs; an empty box converted to a device chooses.
func TestNewDevicePortsStored(t *testing.T) {
	t.Parallel()
	start := func(dir, mode string, probe *portProbe) *Daemon {
		t.Helper()
		cfg := roleConfig(t, dir, mode)
		cfg.hooks.ports = probe
		d, err := newRoleDaemon(t, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	first := fakeProbe([]int{1000}, nil, map[string]bool{"127.0.0.1:8420": true})
	other := fakeProbe([]int{2000}, nil, nil)

	dev := t.TempDir()
	s := start(dev, state.RoleDevice, first).store.Get().Settings
	if s.UDPPort != deviceUDPMin+1000 || s.Web.Listen != "127.0.0.1:8421" {
		t.Fatalf("a new client stored udp %d web %q", s.UDPPort, s.Web.Listen)
	}
	// The next start, with or without --mode, keeps them.
	for _, mode := range []string{"", state.RoleDevice} {
		s = start(dev, mode, other).store.Get().Settings
		if s.UDPPort != deviceUDPMin+1000 || s.Web.Listen != "127.0.0.1:8421" {
			t.Fatalf("restart (mode %q): udp %d web %q", mode, s.UDPPort, s.Web.Listen)
		}
	}

	// A new box keeps the box defaults.
	box := t.TempDir()
	s = start(box, "", other).store.Get().Settings
	if s.UDPPort != state.DefaultUDPPort || s.Web.Listen != "" {
		t.Fatalf("a new server stored udp %d web %q", s.UDPPort, s.Web.Listen)
	}
	// That empty box converted to a device now chooses.
	d := start(box, state.RoleDevice, first)
	if s = d.store.Get().Settings; !d.convertedToDevice || s.UDPPort != deviceUDPMin+1000 || s.Web.Listen != "127.0.0.1:8421" {
		t.Fatalf("a converted server: udp %d web %q", s.UDPPort, s.Web.Listen)
	}

	// A device made before this rule (default ports stored) keeps them.
	old := t.TempDir()
	if _, err := state.Open(old, state.Options{Role: state.RoleDevice}); err != nil {
		t.Fatal(err)
	}
	s = start(old, state.RoleDevice, other).store.Get().Settings
	if s.UDPPort != state.DefaultUDPPort || s.Web.Listen != state.DefaultDeviceWebListen {
		t.Fatalf("an existing client: udp %d web %q", s.UDPPort, s.Web.Listen)
	}
}

// TestNewDevicePortsReal: with the real probe a new device gets a UDP
// port in the dynamic range and a loopback web port from 8420 on, and a
// second new device on the same computer, while the first one's web port
// is in use, gets another. Not parallel: it binds real ports of this
// computer (8420 and up on 127.0.0.1) for a moment, which the parallel
// tests of new devices probe too.
func TestNewDevicePortsReal(t *testing.T) {
	newDev := func() state.Settings {
		t.Helper()
		d, err := newRoleDaemon(t, roleConfig(t, t.TempDir(), state.RoleDevice))
		if err != nil {
			t.Fatal(err)
		}
		return d.store.Get().Settings
	}
	a := newDev()
	if a.UDPPort < deviceUDPMin {
		t.Errorf("udp port %d, want %d to %d", a.UDPPort, deviceUDPMin, deviceUDPMax)
	}
	ap, err := netip.ParseAddrPort(a.Web.Listen)
	if err != nil || ap.Addr().String() != "127.0.0.1" || ap.Port() < state.DefaultWebPort || ap.Port() >= state.DefaultWebPort+deviceWebPorts {
		t.Fatalf("web %q", a.Web.Listen)
	}
	// The first device runs: its web port is taken.
	l, err := net.Listen("tcp", a.Web.Listen)
	if err != nil {
		t.Skipf("cannot hold %s for the test: %v", a.Web.Listen, err)
	}
	defer l.Close()
	b := newDev()
	if b.Web.Listen == a.Web.Listen {
		t.Errorf("the second client chose the first one's web address %s", a.Web.Listen)
	}
	bp, err := netip.ParseAddrPort(b.Web.Listen)
	if err != nil || bp.Port() < state.DefaultWebPort {
		t.Errorf("second web %q", b.Web.Listen)
	}
}
