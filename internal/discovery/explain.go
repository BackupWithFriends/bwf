package discovery

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// IPv4Kind is the plain-language class of this box's IPv4 network.
type IPv4Kind string

const (
	IPv4NotChecked  IPv4Kind = "not checked"  // never classified, or the rendezvous has no IPv4 echo
	IPv4NoAnswer    IPv4Kind = "no answer"    // asked, but no echo port answered
	IPv4Public      IPv4Kind = "public"       // no NAT: the observed address is our own
	IPv4Ordinary    IPv4Kind = "ordinary NAT" // mapping stable: hole punching works from this side
	IPv4Restrictive IPv4Kind = "restrictive NAT"
	IPv4UnknownNAT  IPv4Kind = "unknown NAT" // only one echo port answered
)

// IPv4Kind classifies the IPv4 side of the report.
func (r Report) IPv4Kind() IPv4Kind {
	f := r.IPv4
	switch {
	case r.At.IsZero() || !f.Probed:
		return IPv4NotChecked
	case !f.Available:
		return IPv4NoAnswer
	case f.Direct && f.Mapping != MappingVaries:
		return IPv4Public
	case f.Mapping == MappingStable:
		return IPv4Ordinary
	case f.Mapping == MappingVaries:
		return IPv4Restrictive
	default:
		return IPv4UnknownNAT
	}
}

// Describe is the short network summary used after "Your network:", for
// example "restrictive NAT, no IPv6" (plan §7.4).
func (r Report) Describe() string {
	if r.At.IsZero() {
		return "not checked yet"
	}
	var v4 string
	switch r.IPv4Kind() {
	case IPv4Public:
		v4 = "public IPv4 address"
	case IPv4Ordinary:
		v4 = "ordinary NAT"
	case IPv4Restrictive:
		v4 = "restrictive NAT"
	case IPv4UnknownNAT:
		v4 = "NAT of unknown type"
	case IPv4NoAnswer:
		v4 = "no IPv4 answer from the meeting point"
	default:
		v4 = "IPv4 not checked"
	}
	switch {
	case r.HasIPv6():
		return v4 + ", IPv6"
	case !r.IPv6.Probed:
		// The rendezvous has no IPv6 address, so nothing was asked.
		return v4 + ", IPv6 not checked"
	default:
		return v4 + ", no IPv6"
	}
}

// PartnerHints is what this box knows about a partner's network from the
// partner's endpoint blob. The blob carries addresses only, so the hints
// are inferred from them (see NewPartnerHints).
type PartnerHints struct {
	// Name is the partner's display name; "" reads as "your friend".
	Name string
	// Published: a blob from the partner has been read in this process.
	Published bool
	// IPv6: the partner publishes a routable IPv6 address.
	IPv6 bool
	// Manual: the partner publishes a manual address (a port forward or a
	// public address it typed in).
	Manual bool
	// IPv4Varies: the partner publishes two different observed IPv4
	// addresses, which is what ObservedCandidates gives behind a NAT whose
	// mapping varies: the partner's NAT is restrictive.
	IPv4Varies bool
}

// NewPartnerHints infers the hints from a partner's published candidates:
// its observed addresses (source "observed") and its manual addresses
// (source "manual", as written; names are allowed).
func NewPartnerHints(name string, observed []netip.AddrPort, manual []string) PartnerHints {
	h := PartnerHints{Name: name, Published: true, Manual: len(manual) > 0}
	var v4 []netip.AddrPort
	for _, ap := range observed {
		a := ap.Addr().Unmap()
		switch {
		case !Usable(a):
		case a.Is6():
			h.IPv6 = true
		default:
			if !slices.Contains(v4, ap) {
				v4 = append(v4, ap)
			}
		}
	}
	h.IPv4Varies = len(v4) >= 2
	for _, m := range manual {
		if ap, err := netip.ParseAddrPort(m); err == nil && ap.Addr().Is6() && !ap.Addr().Is4In6() && Usable(ap.Addr()) {
			h.IPv6 = true
		}
	}
	return h
}

// describe is the short summary after "<name>'s network:", or ""
// when nothing is known.
func (h PartnerHints) describe() string {
	if !h.Published {
		return ""
	}
	var parts []string
	switch {
	case h.Manual:
		parts = append(parts, "port forward or public address")
	case h.IPv4Varies:
		parts = append(parts, "restrictive NAT")
	}
	if h.IPv6 {
		parts = append(parts, "IPv6")
	} else {
		parts = append(parts, "no IPv6")
	}
	return strings.Join(parts, ", ")
}

// Situation is everything the explanations need.
type Situation struct {
	// Local is this box's latest classification; a zero At means "not
	// classified yet".
	Local Report
	// RendezvousErr says why the rendezvous could not be used for
	// discovery (its /v1/info failed, it has no echo, its name does not
	// resolve); "" if it could.
	RendezvousErr string
	// ManualEndpoint is this box's manual endpoint setting, "" if none.
	ManualEndpoint string
	// UDPPort is this box's WireGuard UDP port.
	UDPPort uint16
	// Partner describes the partner, for NotConnected.
	Partner PartnerHints
}

// needSentence is the plan §7.4 rule, stated once.
const needSentence = "A connection needs at least one of you to have a public IPv4 address, or both of you to have IPv6."

// fixForward is the usual fix: forward the port and publish the address.
func (s Situation) fixForward(partner string) string {
	return fmt.Sprintf("Fix: forward UDP port %d on your router to this server and enter your public address under Settings (bwf settings --manual-endpoint ADDRESS:%d), or ask %s to do the same.",
		s.UDPPort, s.UDPPort, partner)
}

// NotConnected explains why the tunnel to a partner did not come up, in
// the style of plan §7.4:
//
//	Could not connect to Bob. A connection needs at least one of you to
//	have a public IPv4 address, or both of you to have IPv6. Your network:
//	restrictive NAT, no IPv6. Fix: forward UDP port 41820 on your router to
//	this box and enter your public address under Settings, or ask Bob to do
//	the same.
//
// The first matching case wins; see the table test for the full list.
func NotConnected(s Situation) string {
	p := s.Partner.Name
	if p == "" {
		p = "your friend"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Could not connect to %s. ", p)
	yours := fmt.Sprintf("Your network: %s. ", s.Local.Describe())
	theirs := ""
	if d := s.Partner.describe(); d != "" {
		theirs = fmt.Sprintf("%s's network: %s. ", p, d)
	}
	kind := s.Local.IPv4Kind()
	bothV6 := s.Local.HasIPv6() && s.Partner.IPv6

	switch {
	case s.Local.At.IsZero() && s.RendezvousErr != "" && !s.Partner.Published:
		fmt.Fprintf(&b, "This server cannot use the meeting point (%s), so it cannot exchange addresses with %s's server. "+
			"Check this server's internet connection and the meeting point address (bwf settings --rendezvous). ", s.RendezvousErr, p)

	case !s.Partner.Published:
		fmt.Fprintf(&b, "%s's server has not published its addresses at the meeting point yet: it may be switched off, offline, or unable to reach the meeting point. "+
			"Ask %s to check that bwf is running there and to run bwf diagnose. ", p, p)
		b.WriteString(yours)

	case s.ManualEndpoint != "":
		fmt.Fprintf(&b, "This server tells its friends to reach it at %s (manual endpoint), but no connection came through. "+
			"Check that UDP port %d on your router is forwarded to this server, and that %s is your router's current public address. ",
			s.ManualEndpoint, s.UDPPort, s.ManualEndpoint)
		b.WriteString(yours)
		b.WriteString(theirs)

	case s.Partner.Manual:
		fmt.Fprintf(&b, "%s's server publishes a manual address (a port forward), but it does not answer. "+
			"Ask %s to check that UDP port forwarding on their router points to their server and that the address is current. ", p, p)
		b.WriteString(yours)
		b.WriteString(theirs)

	case bothV6:
		fmt.Fprintf(&b, "You both have IPv6, but no connection came through: a firewall on one side is probably dropping UDP for bwf (some routers block all incoming IPv6, even replies). ")
		b.WriteString(yours)
		b.WriteString(theirs)
		fmt.Fprintf(&b, "Fix: allow UDP port %d to this server in your router's IPv6 firewall, or ask %s to do the same. "+
			"Alternatively, forward UDP port %d for IPv4 and enter your public address under Settings (bwf settings --manual-endpoint ADDRESS:%d). ",
			s.UDPPort, p, s.UDPPort, s.UDPPort)

	case kind == IPv4Restrictive && s.Partner.IPv4Varies:
		fmt.Fprintf(&b, "Both of your networks use restrictive NAT and you do not both have IPv6, so this combination cannot work without help (it is not supported; carrier-grade NAT at the internet provider is a common cause). ")
		b.WriteString(needSentence + " ")
		b.WriteString(yours)
		b.WriteString(theirs)
		b.WriteString(s.fixForward(p) + " ")
		b.WriteString("If your provider uses carrier-grade NAT, a forward on your own router does not help: ask the provider for a public IPv4 address or IPv6. ")

	case kind == IPv4Restrictive:
		b.WriteString(needSentence + " ")
		b.WriteString(yours)
		b.WriteString(theirs)
		b.WriteString(s.fixForward(p) + " ")

	case s.Partner.IPv4Varies:
		fmt.Fprintf(&b, "%s's network uses restrictive NAT, so hole punching cannot work from that side. ", p)
		b.WriteString(needSentence + " ")
		b.WriteString(yours)
		b.WriteString(theirs)
		b.WriteString(s.fixForward(p) + " ")

	case kind == IPv4Public:
		fmt.Fprintf(&b, "This server has a public IPv4 address, so %s's server should be able to reach it; a firewall on this server or in front of it may be blocking UDP port %d. ", p, s.UDPPort)
		b.WriteString(yours)
		b.WriteString(theirs)
		fmt.Fprintf(&b, "Fix: allow incoming UDP port %d to this server. ", s.UDPPort)

	case kind == IPv4NoAnswer:
		fmt.Fprintf(&b, "The meeting point does not answer this server's UDP probes, so outgoing UDP may be blocked on this network (some company and guest networks do this). ")
		b.WriteString(yours)
		b.WriteString(theirs)
		fmt.Fprintf(&b, "Fix: allow outgoing UDP from port %d on this network, or ask %s to forward UDP port %d to their server and enter their public address under Settings. ", s.UDPPort, p, s.UDPPort)

	case kind == IPv4Ordinary:
		fmt.Fprintf(&b, "Your network allows hole punching (ordinary NAT), so the obstacle is probably on %s's side, or a firewall that blocks UDP. ", p)
		b.WriteString(needSentence + " ")
		b.WriteString(yours)
		b.WriteString(theirs)
		b.WriteString(s.fixForward(p) + " ")

	default:
		b.WriteString(needSentence + " ")
		b.WriteString(yours)
		b.WriteString(theirs)
		b.WriteString(s.fixForward(p) + " ")
	}
	b.WriteString("bwf keeps trying in the background.")
	return b.String()
}

// Summary describes this box's network for "bwf diagnose" (plan §7.4):
// the classification, what each address family looks like, the manual
// endpoint, and advice when this side cannot hole punch.
func Summary(s Situation) string {
	var out []string
	r := s.Local
	if r.At.IsZero() {
		if s.RendezvousErr != "" {
			out = append(out, fmt.Sprintf("This server could not check its network: %s.", s.RendezvousErr))
		} else {
			out = append(out, "This server has not checked its network yet.")
		}
	} else {
		out = append(out, fmt.Sprintf("Your network: %s.", r.Describe()))
		obs := func(f FamilyReport) string {
			var list []string
			for _, o := range f.Observed {
				if o.IsValid() && !slices.Contains(list, o.String()) {
					list = append(list, o.String())
				}
			}
			return strings.Join(list, " and ")
		}
		switch r.IPv4Kind() {
		case IPv4Public:
			out = append(out, fmt.Sprintf("IPv4: this server has a public address (%s); friends can reach it directly unless a firewall blocks UDP port %d.", obs(r.IPv4), s.UDPPort))
		case IPv4Ordinary:
			out = append(out, fmt.Sprintf("IPv4: this server appears as %s, and the NAT keeps that port for every destination, so hole punching should work with most friends.", obs(r.IPv4)))
		case IPv4Restrictive:
			out = append(out, fmt.Sprintf("IPv4: the NAT gives this server a different public port for each destination (the two echo ports saw %s), so hole punching will not work from this side. %s", obs(r.IPv4), needSentence))
			if s.ManualEndpoint == "" {
				out = append(out, s.fixForward("your friend"))
			}
		case IPv4UnknownNAT:
			out = append(out, fmt.Sprintf("IPv4: this server appears as %s; only one echo port answered, so the NAT type is unknown.", obs(r.IPv4)))
		case IPv4NoAnswer:
			out = append(out, "IPv4: the meeting point did not answer this server's UDP probes; outgoing UDP may be blocked on this network.")
		default:
			out = append(out, "IPv4: not checked (the meeting point has no IPv4 address).")
		}
		switch {
		case r.HasIPv6():
			out = append(out, fmt.Sprintf("IPv6: yes, this server appears as %s; friends with IPv6 can connect over it.", obs(r.IPv6)))
		case r.IPv6.Available:
			out = append(out, fmt.Sprintf("IPv6: only a local address (%s), which friends cannot use.", obs(r.IPv6)))
		case r.IPv6.Probed:
			out = append(out, "IPv6: no answer over IPv6.")
		default:
			out = append(out, "IPv6: no (not checked: the meeting point has no IPv6 address, or this server has no IPv6 socket).")
		}
		if s.RendezvousErr != "" {
			out = append(out, fmt.Sprintf("The latest check of the meeting point failed: %s.", s.RendezvousErr))
		}
	}
	if s.ManualEndpoint != "" {
		out = append(out, fmt.Sprintf("Manual endpoint: %s; UDP port %d must reach this server at that address.", s.ManualEndpoint, s.UDPPort))
	} else {
		out = append(out, "No manual endpoint is set.")
	}
	return strings.Join(out, " ")
}
