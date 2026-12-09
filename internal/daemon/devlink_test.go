package daemon

import (
	"net/netip"
	"testing"

	"github.com/backupwithfriends/bwf/internal/pairing"
)

// TestCandidatesHold: the box skips a newer device blob only while the
// device is still at one of the addresses it publishes (§24.5.1); a laptop
// that moved publishes addresses without the old endpoint.
func TestCandidatesHold(t *testing.T) {
	t.Parallel()
	cands := []pairing.Candidate{
		{Addr: "192.0.2.10:41820", Source: pairing.CandidateSource("observed")},
		{Addr: "[2001:db8::10]:41820", Source: pairing.CandidateSource("observed")},
		{Addr: "10.0.0.5:41820", Source: pairing.CandidateSource("local")},
	}
	for ep, want := range map[string]bool{
		"192.0.2.10:41820":          true,
		"[::ffff:192.0.2.10]:41820": true, // a v4-mapped endpoint is the same address
		"[2001:db8::10]:41820":      true,
		"192.0.2.10:41821":          false, // another port: another NAT mapping
		"10.99.3.10:41820":          false, // the home LAN the laptop left
		"[2001:db8::11]:41820":      false,
	} {
		if got := candidatesHold(cands, netip.MustParseAddrPort(ep)); got != want {
			t.Errorf("candidatesHold(%s) = %v, want %v", ep, got, want)
		}
	}
	if candidatesHold(nil, netip.MustParseAddrPort("192.0.2.10:41820")) {
		t.Error("an empty blob holds an endpoint")
	}
}

// TestInstallDeviceBlob is the box's decision table for a device's blob.
func TestInstallDeviceBlob(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                          string
		newer, start, up, fresh, held bool
		want                          bool
	}{
		{"nothing new", false, false, false, false, false, false},
		{"nothing new, client up", false, false, true, true, true, false},
		{"newer, client away", true, false, false, false, false, true},
		{"newer, client fine where it was", true, false, true, true, true, false},
		{"newer, client moved (endpoint not published)", true, false, true, true, false, true},
		{"newer, only an old handshake (pings stopped)", true, false, true, false, true, true},
		{"newer, old handshake, moved", true, false, true, false, false, true},
		{"at start, young blob, client away", false, true, false, false, false, true},
		{"at start, client already fine", false, true, true, true, true, false},
	}
	for _, c := range cases {
		if got := installDeviceBlob(c.newer, c.start, c.up, c.fresh, c.held); got != c.want {
			t.Errorf("%s: installDeviceBlob = %v, want %v", c.name, got, c.want)
		}
	}
}
