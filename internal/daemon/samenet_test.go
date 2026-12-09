package daemon

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

func aps(ss ...string) []netip.AddrPort {
	var out []netip.AddrPort
	for _, s := range ss {
		out = append(out, netip.MustParseAddrPort(s))
	}
	return out
}

// TestSameNetwork: the match rule of the same-network rule (contracts
// §13.3.1).
func TestSameNetwork(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		own, partner []netip.AddrPort
		want         bool
	}{
		{"same public IPv4, different ports", aps("203.0.113.7:41820"), aps("203.0.113.7:1024"), true},
		{"same public IPv4, same port", aps("203.0.113.7:41820"), aps("203.0.113.7:41820"), true},
		{"different public IPv4", aps("203.0.113.7:41820"), aps("203.0.113.8:41820"), false},
		{"one of two (a NAT whose mapping varies)", aps("[2001:db8::1]:41820", "203.0.113.7:41820", "203.0.113.9:41820"), aps("198.51.100.1:41820", "203.0.113.9:5000"), true},
		{"IPv4-mapped IPv6 on one side", aps("203.0.113.7:41820"), aps("[::ffff:203.0.113.7]:41820"), true},
		{"a lab: same private NAT address", aps("172.31.250.11:41820"), aps("172.31.250.11:2000"), true},
		{"a lab: different private addresses", aps("172.31.250.11:41820"), aps("172.31.250.12:41820"), false},
		{"loopback (single-host tests)", aps("127.0.0.1:41820"), aps("127.0.0.1:41821"), false},
		{"link-local", aps("169.254.1.1:41820"), aps("169.254.1.1:41820"), false},
		{"unspecified", aps("0.0.0.0:41820"), aps("0.0.0.0:41820"), false},
		{"reserved 240/4", aps("240.0.0.1:41820"), aps("240.0.0.1:41820"), false},
		{"identical IPv6 does not count", aps("[2001:db8::1]:41820"), aps("[2001:db8::1]:41820"), false},
		{"same IPv6 /64 does not count", aps("[2001:db8::1]:41820"), aps("[2001:db8::2]:41820"), false},
		{"this server has no observed address yet", nil, aps("203.0.113.7:41820"), false},
		{"the friend published none", aps("203.0.113.7:41820"), nil, false},
	} {
		if got := sameNetwork(c.own, c.partner); got != c.want {
			t.Errorf("%s: sameNetwork(%v, %v) = %v, want %v", c.name, c.own, c.partner, got, c.want)
		}
		if got := sameNetwork(c.partner, c.own); got != c.want {
			t.Errorf("%s: not symmetric: sameNetwork(%v, %v) = %v", c.name, c.partner, c.own, got)
		}
	}
}

// TestPublishedCandidatesSameNetwork: what a box publishes to a partner.
// LAN candidates (source "local") go only to a partner whose latest blob
// shows the same public IPv4 address; the observed addresses are always
// there, before the local ones, because the partner's match depends on
// them.
func TestPublishedCandidatesSameNetwork(t *testing.T) {
	t.Parallel()
	cfg := roleConfig(t, t.TempDir(), state.RoleBox)
	// One interface with a private IPv4 and a global IPv6 address: the
	// IPv6 one is a device's local candidate, never a partner's.
	cfg.hooks.interfaces = func() ([]net.Interface, map[string][]netip.Prefix, error) {
		return []net.Interface{{Index: 1, Name: "eth0", Flags: net.FlagUp}},
			map[string][]netip.Prefix{"eth0": {netip.MustParsePrefix("192.168.1.20/24"), netip.MustParsePrefix("2001:db8:1::20/64")}}, nil
	}
	d, err := newRoleDaemon(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	key, err := tunnel.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	tun, err := tunnel.New(tunnel.Config{PrivateKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Close()
	d.tun = tun
	port := tun.LocalPort()
	lan := pairing.Candidate{Addr: netip.AddrPortFrom(netip.MustParseAddr("192.168.1.20"), port).String(), Source: pairing.SourceLocal}
	obs4 := pairing.Candidate{Addr: "203.0.113.7:41820", Source: pairing.SourceObserved}
	obs6 := pairing.Candidate{Addr: "[2001:db8::7]:41820", Source: pairing.SourceObserved}
	d.net.mu.Lock()
	d.net.published = aps("[2001:db8::7]:41820", "203.0.113.7:41820")
	d.net.mu.Unlock()

	for _, c := range []struct {
		name    string
		partner []netip.AddrPort
		want    []pairing.Candidate
	}{
		{"no blob from the friend yet", nil, []pairing.Candidate{obs6, obs4}},
		{"friend elsewhere", aps("198.51.100.1:41820"), []pairing.Candidate{obs6, obs4}},
		{"friend on the same IPv6 /64 only", aps("[2001:db8::8]:41820", "198.51.100.1:41820"), []pairing.Candidate{obs6, obs4}},
		{"friend behind the same router", aps("203.0.113.7:6000"), []pairing.Candidate{obs6, obs4, lan}},
	} {
		if got := d.localCandidates(c.partner); !slices.Equal(got, c.want) {
			t.Errorf("%s: localCandidates = %v, want %v", c.name, got, c.want)
		}
	}

	lan6 := pairing.Candidate{Addr: netip.AddrPortFrom(netip.MustParseAddr("2001:db8:1::20"), port).String(), Source: pairing.SourceLocal}
	if got := d.boxDeviceCandidates(); !slices.Contains(got, lan6) {
		t.Errorf("boxDeviceCandidates = %v, want the IPv6 local candidate %v for clients", got, lan6)
	}

	// This box moves: its observed address changes, and the partner's
	// blob (still the old address) no longer matches.
	d.net.mu.Lock()
	d.net.published = aps("198.51.100.99:41820")
	d.net.mu.Unlock()
	if got := d.localCandidates(aps("203.0.113.7:6000")); slices.ContainsFunc(got, func(c pairing.Candidate) bool { return c.Source == pairing.SourceLocal }) {
		t.Errorf("after a move: localCandidates = %v, has LAN candidates", got)
	}

	// The local_endpoint setting replaces the interface addresses, as for
	// devices.
	d.net.mu.Lock()
	d.net.published = aps("203.0.113.7:41820")
	d.net.mu.Unlock()
	if err := d.store.Update(func(s *state.State) error { s.Settings.LocalEndpoint = "10.1.2.3:41820"; return nil }); err != nil {
		t.Fatal(err)
	}
	want := []pairing.Candidate{obs4, {Addr: "10.1.2.3:41820", Source: pairing.SourceLocal}}
	if got := d.localCandidates(aps("203.0.113.7:6000")); !slices.Equal(got, want) {
		t.Errorf("local_endpoint: localCandidates = %v, want %v", got, want)
	}

	// The receiver of a pairing accepts such a blob (contracts §5.1).
	var ps pairing.PairSecret
	k := pairing.DerivePairKeys(ps)
	body, err := pairing.SealEndpointBlob(k.SealKey(pairing.SlotA), k.PairID, pairing.SlotA, pairing.EndpointBlob{Candidates: want, Timestamp: d.now(), Counter: 1})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := pairing.OpenEndpointBlob(k.SealKey(pairing.SlotA), k.PairID, pairing.SlotA, body); err != nil || !slices.Equal(b.Candidates, want) {
		t.Fatalf("pairing blob with LAN candidates: %+v %v", b, err)
	}
}

// TestPartnerCandidateSet: the partner's LAN candidates are installed
// first when both boxes are behind the same router, and not at all
// otherwise (contracts §13.3.1); they are filtered like every other
// address.
func TestPartnerCandidateSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cands := []pairing.Candidate{
		{Addr: "203.0.113.7:1024", Source: pairing.SourceObserved},
		{Addr: "[2001:db8::7]:41820", Source: pairing.SourceObserved},
		{Addr: "192.168.1.30:41820", Source: pairing.SourceLocal},
		{Addr: "169.254.0.5:41820", Source: pairing.SourceLocal}, // never usable
		{Addr: "[fd00::30]:41820", Source: pairing.SourceLocal},
	}
	got := partnerCandidateSet(ctx, netip.AddrPort{}, cands, true, false)
	want := aps("192.168.1.30:41820", "[fd00::30]:41820", "[2001:db8::7]:41820", "203.0.113.7:1024")
	if !slices.Equal(got, want) {
		t.Errorf("same network: %v, want %v", got, want)
	}
	got = partnerCandidateSet(ctx, netip.AddrPort{}, cands, false, false)
	want = aps("[2001:db8::7]:41820", "203.0.113.7:1024")
	if !slices.Equal(got, want) {
		t.Errorf("not the same network: %v, want %v", got, want)
	}
	// A confirmed endpoint keeps its place behind the LAN candidates, and
	// a LAN address that was confirmed is not installed twice.
	got = partnerCandidateSet(ctx, netip.MustParseAddrPort("192.168.1.30:41820"), cands, true, false)
	want = aps("192.168.1.30:41820", "[fd00::30]:41820", "[2001:db8::7]:41820", "203.0.113.7:1024")
	if !slices.Equal(got, want) {
		t.Errorf("confirmed LAN address: %v, want %v", got, want)
	}
	// After a move, a confirmed LAN address keeps its usual place (the
	// head of its family), but the blob's LAN candidates are not used.
	got = partnerCandidateSet(ctx, netip.MustParseAddrPort("192.168.1.30:41820"), cands, false, false)
	want = aps("[2001:db8::7]:41820", "192.168.1.30:41820", "203.0.113.7:1024")
	if !slices.Equal(got, want) {
		t.Errorf("confirmed LAN address, not the same network: %v, want %v", got, want)
	}
	// Loopback local candidates only with allowLoopback (tests on one host).
	lo := []pairing.Candidate{{Addr: "127.0.0.1:41820", Source: pairing.SourceLocal}, {Addr: "203.0.113.7:1024", Source: pairing.SourceObserved}}
	if got := partnerCandidateSet(ctx, netip.AddrPort{}, lo, true, false); !slices.Equal(got, aps("203.0.113.7:1024")) {
		t.Errorf("loopback local candidate installed: %v", got)
	}
	// At most maxInstalled.
	var many []pairing.Candidate
	for i := range pairing.MaxCandidates {
		many = append(many, pairing.Candidate{Addr: netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 0, byte(i + 1)}), 41820).String(), Source: pairing.SourceLocal})
		many = append(many, pairing.Candidate{Addr: netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 51, 100, byte(i + 1)}), 41820).String(), Source: pairing.SourceObserved})
	}
	if got := partnerCandidateSet(ctx, netip.AddrPort{}, many, true, false); len(got) != maxInstalled || got[0] != netip.MustParseAddrPort("10.0.0.1:41820") {
		t.Errorf("many: %v", got)
	}
}

// TestNotePartnerRepublishes: a partner blob whose observed addresses
// differ from the previous one asks for a republish (that is how each box
// of a pair on one network learns to add its LAN candidates); the same
// addresses again do not.
func TestNotePartnerRepublishes(t *testing.T) {
	t.Parallel()
	m := &manager{republish: make(chan struct{}, 1)}
	kicked := func() bool {
		select {
		case <-m.republish:
			return true
		default:
			return false
		}
	}
	blob := []pairing.Candidate{{Addr: "203.0.113.7:1024", Source: pairing.SourceObserved}, {Addr: "192.168.1.30:41820", Source: pairing.SourceLocal}}
	m.notePartner("Bob", blob)
	if !kicked() {
		t.Fatal("first blob: no republish")
	}
	if !slices.Equal(m.partnerObserved, aps("203.0.113.7:1024")) {
		t.Fatalf("partnerObserved = %v", m.partnerObserved)
	}
	m.notePartner("Bob", blob[:1])
	if kicked() {
		t.Fatal("same observed addresses: republish")
	}
	m.notePartner("Bob", []pairing.Candidate{{Addr: "198.51.100.1:1024", Source: pairing.SourceObserved}})
	if !kicked() {
		t.Fatal("friend moved: no republish")
	}
}
