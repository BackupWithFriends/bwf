package e2e

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/netstack"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// hostilePeer is a partner's WireGuard built directly from wireguard-go,
// not through internal/tunnel, so that it can do what a real bwf box never
// does: route every address to the box it is paired with (AllowedIPs
// ::/0, so packets for other partners' addresses are sent into the
// tunnel instead of being dropped locally), and send from a tunnel
// address that is not its own (its netstack has only the address it is
// given). It is what a partner who modified their own software could
// send.
type hostilePeer struct {
	t      *testing.T
	dev    *device.Device
	net    *netstack.Net
	boxPub tunnel.PublicKey
}

// newHostilePeer starts a WireGuard device with the given key, whose
// netstack's only address is local, and whose one peer is the box (public
// key boxPub, preshared key psk, at endpoint) with AllowedIPs ::/0. No
// keepalive: the handshake starts with the first packet sent.
func newHostilePeer(t *testing.T, key tunnel.PrivateKey, psk tunnel.PresharedKey, boxPub tunnel.PublicKey, endpoint netip.AddrPort, local netip.Addr) *hostilePeer {
	t.Helper()
	tdev, tnet, err := netstack.CreateNetTUN([]netip.Addr{local}, nil, tunnel.DefaultMTU)
	if err != nil {
		t.Fatal(err)
	}
	dev := device.NewDevice(tdev, conn.NewDefaultBind(), &device.Logger{Verbosef: device.DiscardLogf, Errorf: device.DiscardLogf})
	cfg := fmt.Sprintf("private_key=%s\nlisten_port=0\npublic_key=%s\npreshared_key=%s\nendpoint=%s\nreplace_allowed_ips=true\nallowed_ip=::/0\n",
		hex.EncodeToString(key[:]), hex.EncodeToString(boxPub[:]), hex.EncodeToString(psk[:]), endpoint)
	if err := dev.IpcSet(cfg); err != nil {
		dev.Close()
		t.Fatal(err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		t.Fatal(err)
	}
	t.Cleanup(dev.Close)
	return &hostilePeer{t: t, dev: dev, net: tnet, boxPub: boxPub}
}

// stats returns the bytes sent to the box and whether a handshake with
// it has completed.
func (h *hostilePeer) stats() (txBytes uint64, handshake bool) {
	h.t.Helper()
	s, err := h.dev.IpcGet()
	if err != nil {
		h.t.Fatal(err)
	}
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		switch k {
		case "tx_bytes":
			txBytes, _ = strconv.ParseUint(v, 10, 64)
		case "last_handshake_time_sec":
			handshake = v != "0"
		}
	}
	return txBytes, handshake
}

// dial tries a TCP connection to addr:port through the hostile tunnel and
// reports whether it was accepted.
func (h *hostilePeer) dial(addr string, port string, limit time.Duration) bool {
	c, err := h.net.DialContext(ctxTimeout(h.t, limit), "tcp", "["+addr+"]:"+port)
	if err != nil {
		return false
	}
	c.Close()
	return true
}
