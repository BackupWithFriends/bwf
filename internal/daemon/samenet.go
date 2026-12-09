package daemon

import (
	"context"
	"net/netip"
	"slices"

	"github.com/backupwithfriends/bwf/internal/discovery"
	"github.com/backupwithfriends/bwf/internal/pairing"
)

// Two partner boxes on the same network (DECISIONS.md, "Owner decisions
// after M8"; contracts §13.3.1).
//
// A box normally gives a partner only its manual endpoint and the
// addresses the rendezvous observed (localCandidates). Two boxes behind
// the same router then send their handshakes to the router's public
// address, which reaches the other box only if the router sends traffic
// from inside back in (hairpin NAT), and many routers do not. So when both
// boxes appear at the same public IPv4 address, each also publishes its
// IPv4 LAN candidates to the other (the ones it gives its own devices,
// localAddrs), and each tries the other's LAN candidates first.
//
// The match is only as good as the partner's word: its blob is its own,
// and it knows this box's public address, so a partner that wants this
// box's LAN addresses can claim to share it. What it gets is the private
// IPv4 addresses (or an IPv4 local_endpoint setting) and nothing else; a
// partner can already make this box send handshakes to private addresses
// of its own choosing (protocol.md §12.3), so that part is not new.
//
// Both sides apply the same rule (sameNetwork) to the same data: the
// writer before it publishes, with its own observed addresses and those
// in the partner's latest blob; the reader before it installs, with its
// own observed addresses and those in the blob it read. The reader's
// check is what drops the LAN candidates of a blob that is out of date
// (this box moved, or the partner moved and has not republished yet): as
// soon as the public addresses differ, they are not used.
//
// Chicken and egg: both boxes first publish observed addresses only. Each
// sees the match in the other's blob and republishes with its LAN
// candidates (manager.notePartner kicks the republish), and one side's LAN
// candidates are enough to connect: WireGuard answers an initiation at the
// address it came from.

// sameNetwork reports whether two boxes are behind the same router: some
// IPv4 address the rendezvous observed for one is also observed for the
// other. Ports are ignored (a NAT gives each box its own port).
//
// Only exact, usable IPv4 addresses count (discovery.Usable: never
// loopback, link-local or unspecified, so single-host tests, where every
// box observes loopback, never match). Private addresses count: two boxes
// behind one NAT in a lab or company network whose "internet" is private
// share that NAT's address; two boxes in such a network that observe
// different private addresses do not match. IPv6 is left out on purpose:
// it has no NAT, so two boxes on one IPv6 network already reach each
// other directly at their observed IPv6 addresses, which are published
// anyway (and with privacy addresses the addresses never match exactly).
func sameNetwork(own, partner []netip.AddrPort) bool {
	for _, o := range own {
		a := o.Addr().Unmap()
		if !a.Is4() || !discovery.Usable(a) {
			continue
		}
		for _, p := range partner {
			if p.Addr().Unmap() == a {
				return true
			}
		}
	}
	return false
}

// lanForPartner drops the IPv6 local candidates from a device's
// candidate list before it goes to a partner. The match is IPv4, and so is
// the LAN path it opens; on IPv6 the observed addresses already work
// between boxes on one network. An IPv6 interface address can also be a
// stable global address, which says more about this box than the
// observed (often temporary) one, so it stays with the box's own devices.
func lanForPartner(cands []pairing.Candidate) []pairing.Candidate {
	return slices.DeleteFunc(cands, func(c pairing.Candidate) bool {
		ap, err := netip.ParseAddrPort(c.Addr)
		return c.Source == pairing.SourceLocal && err == nil && !ap.Addr().Unmap().Is4()
	})
}

// observedOf returns the observed addresses among a partner's candidates.
func observedOf(cands []pairing.Candidate) []netip.AddrPort {
	var out []netip.AddrPort
	for _, c := range cands {
		if c.Source != pairing.SourceObserved {
			continue
		}
		if ap, err := netip.ParseAddrPort(c.Addr); err == nil {
			out = append(out, ap)
		}
	}
	return out
}

// sameNetworkAs reports whether this box and the writer of cands are
// behind the same router, by this box's current observed addresses.
func (d *Daemon) sameNetworkAs(cands []pairing.Candidate) bool {
	_, _, own := d.netSnapshot()
	return sameNetwork(own, observedOf(cands))
}

// partnerCandidateSet is the address set to install for a partner
// (contracts §13.3): candidateSet's order, with the partner's LAN
// candidates (source "local") in front when sameNet holds, and without
// them otherwise. At most maxInstalled.
//
// The confirmed endpoint stays as candidateSet places it, also when it
// was a LAN address and the boxes are no longer on one network: like any
// old address it costs a stray initiation per attempt, while the
// partner's current addresses are tried at the same time.
func partnerCandidateSet(ctx context.Context, confirmed netip.AddrPort, cands []pairing.Candidate, sameNet, allowLoopback bool) []netip.AddrPort {
	var local, other []pairing.Candidate
	for _, c := range cands {
		if c.Source == pairing.SourceLocal {
			local = append(local, c)
		} else {
			other = append(other, c)
		}
	}
	set := candidateSet(confirmed, resolveCandidates(ctx, other), allowLoopback)
	if !sameNet {
		return set
	}
	var out []netip.AddrPort
	for _, ap := range resolveCandidates(ctx, local) {
		ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
		if ap.Port() == 0 || !peerAddrOK(ap.Addr(), allowLoopback) || slices.Contains(out, ap) {
			continue
		}
		out = append(out, ap)
	}
	for _, ap := range set {
		if !slices.Contains(out, ap) {
			out = append(out, ap)
		}
	}
	if len(out) > maxInstalled {
		out = out[:maxInstalled]
	}
	return out
}

// notePartner records what the partner's latest blob says about its
// network: the hints for the "not connected" explanation and its observed
// addresses, which decide whether this box publishes its LAN candidates
// to it. When those addresses change, it asks for a republish; publish
// sends nothing if the candidates stay the same.
func (m *manager) notePartner(name string, cands []pairing.Candidate) {
	m.setHints(name, cands)
	obs := observedOf(cands)
	m.mu.Lock()
	changed := !slices.Equal(obs, m.partnerObserved)
	m.partnerObserved = obs
	m.mu.Unlock()
	if !changed {
		return
	}
	select {
	case m.republish <- struct{}{}:
	default:
	}
}
