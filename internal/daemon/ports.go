package daemon

// A new device's ports (owner decision after M8, contracts §27.6.2): two
// people's bwfd on one computer must not want the same ports. When a data
// directory becomes a device (a new one, or an empty box converted with
// --mode device), bwfd picks a random free UDP port and the first free
// web port on loopback from 8420 on, and stores both, so that they stay
// the same at every start. Existing data directories and boxes keep
// their ports; --udp-port, --web and their variables still win for the
// run they are given to.

import (
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"strconv"

	"github.com/backupwithfriends/bwf/internal/state"
)

const (
	// deviceUDPMin and deviceUDPMax bound a new device's random UDP port:
	// the dynamic range (RFC 6335), away from the box default 41820.
	deviceUDPMin = 49152
	deviceUDPMax = 65535
	// deviceUDPTries is how many random ports are tried before giving up.
	deviceUDPTries = 64
	// deviceWebPorts is how many web ports are tried from
	// state.DefaultWebPort on (8420 to 8499).
	deviceWebPorts = 80
)

// portProbe says whether a port is free now; tests replace it.
type portProbe struct {
	// udpFree: a UDP socket can be bound to the port on every address
	// (as the tunnel binds it).
	udpFree func(port uint16) bool
	// tcpFree: a TCP listener can be opened on addr (host:port), as the
	// web UI opens it.
	tcpFree func(addr string) bool
	// intN is rand.IntN.
	intN func(n int) int
}

// realProbe binds the ports for a moment.
var realProbe = portProbe{
	udpFree: func(port uint16) bool {
		c, err := net.ListenPacket("udp", ":"+strconv.Itoa(int(port)))
		if err != nil {
			return false
		}
		c.Close()
		return true
	},
	tcpFree: func(addr string) bool {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return false
		}
		l.Close()
		return true
	},
	intN: rand.IntN,
}

// devicePorts picks a new device's UDP port and web listen address. ok is
// false for a part that found nothing free; the caller then keeps the
// default for it.
func (p portProbe) devicePorts() (udp uint16, udpOK bool, web string, webOK bool) {
	for range deviceUDPTries {
		port := uint16(deviceUDPMin + p.intN(deviceUDPMax-deviceUDPMin+1))
		if p.udpFree(port) {
			udp, udpOK = port, true
			break
		}
	}
	host := netip.MustParseAddrPort(state.DefaultDeviceWebListen).Addr().String()
	for i := range deviceWebPorts {
		addr := net.JoinHostPort(host, strconv.Itoa(state.DefaultWebPort+i))
		if p.tcpFree(addr) {
			web, webOK = addr, true
			break
		}
	}
	return udp, udpOK, web, webOK
}

// chooseDevicePorts stores a new device's ports (see the file comment).
func (d *Daemon) chooseDevicePorts(store *state.Store) error {
	probe := realProbe
	if d.cfg.hooks.ports != nil {
		probe = *d.cfg.hooks.ports
	}
	udp, udpOK, web, webOK := probe.devicePorts()
	if !udpOK {
		d.log.Warn("no free UDP port found for this new client; keeping the default", "udp_port", state.DefaultUDPPort)
	}
	if !webOK {
		d.log.Warn("no free web port found for this new client; keeping the default", "web", state.DefaultDeviceWebListen)
	}
	err := store.Update(func(s *state.State) error {
		if udpOK {
			s.Settings.UDPPort = udp
		}
		if webOK {
			s.Settings.Web.Listen = web
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("store the new client's ports: %w", err)
	}
	st := store.Get()
	d.log.Info("a new client: its ports are chosen and stored",
		"udp_port", st.Settings.UDPPort, "web", st.Settings.Web.Listen)
	return nil
}
