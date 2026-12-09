package discovery

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// EchoServers are the rendezvous UDP echo addresses to probe, per address
// family, in the port order the rendezvous gave (contracts §13.4).
type EchoServers struct{ V4, V6 []netip.AddrPort }

// ErrNoEchoPorts means the rendezvous advertises no UDP echo ports, so
// nothing can be probed.
var ErrNoEchoPorts = errors.New("the meeting point offers no UDP address echo")

// lookupNetIP resolves names; a variable so that tests need no DNS.
var lookupNetIP = net.DefaultResolver.LookupNetIP

// ResolveEchoServers resolves host (A and AAAA; an IP literal is used as
// it is) and returns, per family, host's first address of that family
// combined with each echo port, in order. At most two ports are used:
// two are all the mapping test needs (plan §5.1). ports come from the
// rendezvous's /v1/info (rendezvous.Info.EchoPorts).
//
// It returns ErrNoEchoPorts if ports is empty, and the resolver's error if
// host has no address at all.
func ResolveEchoServers(ctx context.Context, host string, ports []uint16) (EchoServers, error) {
	var out EchoServers
	var usable []uint16
	for _, p := range ports {
		if p != 0 && len(usable) < 2 {
			usable = append(usable, p)
		}
	}
	if len(usable) == 0 {
		return out, ErrNoEchoPorts
	}
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		addrs, err = lookupNetIP(ctx, "ip", host)
		if err != nil {
			return out, err
		}
	}
	var v4, v6 netip.Addr
	for _, a := range addrs {
		a = a.Unmap()
		if a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() {
			continue
		}
		switch {
		case a.Is4() && !v4.IsValid():
			v4 = a
		case a.Is6() && !v6.IsValid():
			v6 = a
		}
	}
	for _, p := range usable {
		if v4.IsValid() {
			out.V4 = append(out.V4, netip.AddrPortFrom(v4, p))
		}
		if v6.IsValid() {
			out.V6 = append(out.V6, netip.AddrPortFrom(v6, p))
		}
	}
	if len(out.V4) == 0 && len(out.V6) == 0 {
		return out, errors.New("the meeting point host has no usable address")
	}
	return out, nil
}

// Mapping is the NAT mapping behaviour seen on one address family.
type Mapping string

const (
	// MappingUnknown: fewer than two echo ports answered.
	MappingUnknown Mapping = "unknown"
	// MappingStable: both echo ports saw the same address and port, so the
	// NAT (if any) keeps one public port for every destination
	// ("endpoint-independent mapping"). Hole punching works from this side.
	MappingStable Mapping = "stable"
	// MappingVaries: the two echo ports saw different addresses or ports,
	// so the NAT maps per destination. A partner would see yet another
	// port, so hole punching will not work from this side (plan §7.4).
	MappingVaries Mapping = "varies"
)

// FamilyReport is what the echo probes found for one address family.
type FamilyReport struct {
	// Probed: at least one echo server of this family was asked.
	Probed bool
	// Available: our socket for this family is open and at least one echo
	// server answered.
	Available bool
	// Observed[i] is the answer from echo port i; zero if that port did not
	// answer. Its length is the number of echo servers asked.
	Observed []netip.AddrPort
	// Mapping compares the two answers.
	Mapping Mapping
	// Direct: an answer equals one of this host's own addresses and our UDP
	// port, so nothing translates our address (for IPv4: a public address,
	// or a lab network that plays the public internet).
	Direct bool
}

// Report is the result of Classify.
type Report struct {
	IPv4, IPv6 FamilyReport
	// At is when the probes finished; zero means "never classified".
	At time.Time
}

// probeTimeout bounds each probe in Classify (contracts §13.4: "about 5 s",
// which covers the whole retransmit schedule).
var probeTimeout = 5 * time.Second

// localAddrs lists this host's own addresses, for FamilyReport.Direct. A
// variable so that tests control it.
var localAddrs = func() []netip.Addr {
	ifas, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, ifa := range ifas {
		if pfx, err := netip.ParsePrefix(ifa.String()); err == nil {
			out = append(out, pfx.Addr().Unmap())
		}
	}
	return out
}

// Classify probes both echo ports of each family concurrently and reports
// the observed addresses, the mapping behaviour and whether each family
// works (plan §7.4). It never fails: a family without echo servers, or
// whose probes all fail, is reported as not available with an unknown
// mapping. It takes at most about probeTimeout.
func Classify(ctx context.Context, p *Prober, servers EchoServers) Report {
	var r Report
	var wg sync.WaitGroup
	run := func(fr *FamilyReport, list []netip.AddrPort) {
		fr.Observed = make([]netip.AddrPort, len(list))
		fr.Probed = len(list) > 0
		for i, srv := range list {
			wg.Add(1)
			go func() {
				defer wg.Done()
				pctx, cancel := context.WithTimeout(ctx, probeTimeout)
				defer cancel()
				if obs, err := p.Probe(pctx, srv); err == nil {
					fr.Observed[i] = obs // each goroutine writes its own index
				} else {
					p.log.Debug("echo probe got no answer", "server", srv, "err", err)
				}
			}()
		}
	}
	run(&r.IPv4, servers.V4)
	run(&r.IPv6, servers.V6)
	wg.Wait()

	own := localAddrs()
	port := p.bind.LocalPort()
	finish(&r.IPv4, own, port)
	finish(&r.IPv6, own, port)
	r.At = time.Now()
	return r
}

// finish fills in Available, Mapping and Direct from the observed answers.
func finish(fr *FamilyReport, own []netip.Addr, port uint16) {
	var answers []netip.AddrPort
	for _, o := range fr.Observed {
		if o.IsValid() {
			answers = append(answers, o)
		}
	}
	fr.Available = len(answers) > 0
	fr.Mapping = mappingOf(answers)
	for _, a := range answers {
		if a.Port() == port && slices.Contains(own, a.Addr()) {
			fr.Direct = true
		}
	}
}

// mappingOf compares the answers of two echo ports.
func mappingOf(answers []netip.AddrPort) Mapping {
	if len(answers) < 2 {
		return MappingUnknown
	}
	for _, a := range answers[1:] {
		if a != answers[0] {
			return MappingVaries
		}
	}
	return MappingStable
}

// Usable reports whether an address can belong to a remote host: a
// unicast address that is not loopback, link-local, unspecified, the IPv4
// broadcast address, in 0.0.0.0/8 or in the reserved 240.0.0.0/4, and has
// no zone. It decides which observed addresses are published, and the
// daemon applies it to every address a partner's blob names before
// handshakes are sent there. Private (RFC 1918), shared (RFC 6598) and
// unique-local IPv6 addresses are kept on purpose: when the rendezvous
// sees them, they are what a partner on the same side of the rendezvous
// sees too (test labs, company networks, a rendezvous inside a provider's
// network), and manual LAN endpoints use them.
func Usable(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.Zone() != "" {
		return false // also excludes 255.255.255.255
	}
	if a.Is4() {
		if b := a.As4(); b[0] == 0 || b[0] >= 240 {
			return false
		}
	}
	return true
}

// ObservedCandidates returns the distinct usable observed addresses, IPv6
// first, for the endpoint blob (plan §7.2 source "observed"). Behind a NAT
// whose mapping varies this gives two IPv4 addresses; the partner reads
// that as "restrictive NAT" (PartnerHints.IPv4Varies), and the addresses
// still help with NATs that filter by address only.
func (r Report) ObservedCandidates() []netip.AddrPort {
	return r.observed(Usable)
}

// AllObserved returns every distinct observed address, IPv6 first,
// including loopback ones (diagnostics and tests).
func (r Report) AllObserved() []netip.AddrPort {
	return r.observed(func(netip.Addr) bool { return true })
}

func (r Report) observed(keep func(netip.Addr) bool) []netip.AddrPort {
	var out []netip.AddrPort
	for _, fr := range []FamilyReport{r.IPv6, r.IPv4} {
		for _, o := range fr.Observed {
			if o.IsValid() && keep(o.Addr()) && !slices.Contains(out, o) {
				out = append(out, o)
			}
		}
	}
	return out
}

// HasIPv6 reports whether this box has working IPv6 towards the rendezvous
// with a routable (global or unique-local) address.
func (r Report) HasIPv6() bool {
	if !r.IPv6.Available {
		return false
	}
	for _, o := range r.IPv6.Observed {
		if o.IsValid() && Usable(o.Addr()) {
			return true
		}
	}
	return false
}
