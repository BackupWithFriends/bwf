package discovery

import (
	"net/netip"
	"strings"
	"testing"
	"time"
)

// report builds a Report from per-family answers (zero = no answer).
func report(v4 []netip.AddrPort, direct bool, v6 []netip.AddrPort) Report {
	r := Report{At: time.Unix(1764790000, 0)}
	fill := func(fr *FamilyReport, obs []netip.AddrPort) {
		fr.Probed = len(obs) > 0
		fr.Observed = obs
		var answers []netip.AddrPort
		for _, o := range obs {
			if o.IsValid() {
				answers = append(answers, o)
			}
		}
		fr.Available = len(answers) > 0
		fr.Mapping = mappingOf(answers)
	}
	fill(&r.IPv4, v4)
	if v6 == nil {
		v6 = []netip.AddrPort{{}, {}} // asked, no answer: "no IPv6"
	}
	fill(&r.IPv6, v6)
	r.IPv4.Direct = direct
	return r
}

var (
	ap       = netip.MustParseAddrPort
	natA     = ap("198.51.100.7:41820")
	natB     = ap("198.51.100.7:52001")
	pub6     = ap("[2001:db8:a::10]:41820")
	none     = netip.AddrPort{}
	ordinary = report([]netip.AddrPort{natA, natA}, false, nil)
	restrict = report([]netip.AddrPort{natA, natB}, false, nil)
	public4  = report([]netip.AddrPort{natA, natA}, true, nil)
	noAnswer = report([]netip.AddrPort{none, none}, false, nil)
	withV6   = report([]netip.AddrPort{natA, natB}, false, []netip.AddrPort{pub6, pub6})
	bob      = PartnerHints{Name: "Bob", Published: true}
)

func TestNotConnected(t *testing.T) {
	cases := []struct {
		name string
		s    Situation
		want []string // substrings, in order
		not  []string
	}{
		{
			// The plan §7.4 example, word for word apart from the CLI hint.
			name: "plan example: restrictive, no IPv6",
			s:    Situation{Local: restrict, UDPPort: 41820, Partner: bob},
			want: []string{
				"Could not connect to Bob. A connection needs at least one of you to have a public IPv4 address, or both of you to have IPv6. ",
				"Your network: restrictive NAT, no IPv6. ",
				"Fix: forward UDP port 41820 on your router to this server and enter your public address under Settings",
				"or ask Bob to do the same.",
				"bwf keeps trying in the background.",
			},
			not: []string{"not supported"},
		},
		{
			name: "both restrictive: unsupported",
			s:    Situation{Local: restrict, UDPPort: 41820, Partner: PartnerHints{Name: "Bob", Published: true, IPv4Varies: true}},
			want: []string{"Both of your networks use restrictive NAT", "not supported", "carrier-grade NAT",
				"Your network: restrictive NAT, no IPv6.", "Bob's network: restrictive NAT, no IPv6.", "forward UDP port 41820"},
		},
		{
			name: "friend restrictive, we are ordinary",
			s:    Situation{Local: ordinary, UDPPort: 41820, Partner: PartnerHints{Name: "Bob", Published: true, IPv4Varies: true}},
			want: []string{"Bob's network uses restrictive NAT", "Your network: ordinary NAT, no IPv6.", "forward UDP port 41820"},
		},
		{
			name: "ordinary: probably the friend's side",
			s:    Situation{Local: ordinary, UDPPort: 41820, Partner: bob},
			want: []string{"Your network allows hole punching (ordinary NAT)", "Bob's network: no IPv6.", "forward UDP port 41820"},
		},
		{
			name: "both IPv6",
			s:    Situation{Local: withV6, UDPPort: 41820, Partner: PartnerHints{Name: "Bob", Published: true, IPv6: true}},
			want: []string{"You both have IPv6", "Your network: restrictive NAT, IPv6.", "Bob's network: IPv6.", "IPv6 firewall"},
		},
		{
			name: "we have IPv6, the friend does not",
			s:    Situation{Local: withV6, UDPPort: 41820, Partner: bob},
			want: []string{needSentence, "Your network: restrictive NAT, IPv6."},
			not:  []string{"You both have IPv6"},
		},
		{
			name: "our manual endpoint",
			s:    Situation{Local: restrict, ManualEndpoint: "home.example.org:41820", UDPPort: 41820, Partner: bob},
			want: []string{"to reach it at home.example.org:41820 (manual endpoint)", "UDP port 41820 on your router is forwarded"},
		},
		{
			name: "partner's manual endpoint",
			s:    Situation{Local: ordinary, UDPPort: 41820, Partner: PartnerHints{Name: "Bob", Published: true, Manual: true}},
			want: []string{"Bob's server publishes a manual address", "Bob's network: port forward or public address, no IPv6."},
		},
		{
			name: "friend never published",
			s:    Situation{Local: ordinary, UDPPort: 41820, Partner: PartnerHints{Name: "Bob"}},
			want: []string{"Bob's server has not published its addresses", "Your network: ordinary NAT, no IPv6."},
			not:  []string{"Bob's network"},
		},
		{
			name: "meeting point unusable before any check",
			s:    Situation{RendezvousErr: "connection refused", UDPPort: 41820, Partner: PartnerHints{Name: "Bob"}},
			want: []string{"cannot use the meeting point (connection refused)", "bwf settings --rendezvous"},
		},
		{
			// The partner's blob arrived, so the rendezvous works for
			// HTTP; only the echo is missing. Not a rendezvous problem.
			name: "no echo, friend published",
			s:    Situation{RendezvousErr: "the meeting point offers no UDP address echo", UDPPort: 41820, Partner: bob},
			want: []string{needSentence, "Your network: not checked yet."},
			not:  []string{"cannot use the meeting point"},
		},
		{
			name: "public IPv4",
			s:    Situation{Local: public4, UDPPort: 41820, Partner: bob},
			want: []string{"This server has a public IPv4 address", "Your network: public IPv4 address, no IPv6.", "allow incoming UDP port 41820"},
		},
		{
			name: "UDP blocked",
			s:    Situation{Local: noAnswer, UDPPort: 41820, Partner: bob},
			want: []string{"does not answer this server's UDP probes", "Your network: no IPv4 answer from the meeting point, no IPv6."},
		},
		{
			name: "not checked yet, no name",
			s:    Situation{UDPPort: 41820, Partner: PartnerHints{Published: true}},
			want: []string{"Could not connect to your friend.", needSentence, "Your network: not checked yet.", "ask your friend to do the same"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NotConnected(tc.s)
			rest := got
			for _, w := range tc.want {
				i := strings.Index(rest, w)
				if i < 0 {
					t.Fatalf("message lacks (or has out of order) %q:\n%s", w, got)
				}
				rest = rest[i+len(w):]
			}
			for _, n := range tc.not {
				if strings.Contains(got, n) {
					t.Fatalf("message contains %q:\n%s", n, got)
				}
			}
			if !strings.HasPrefix(got, "Could not connect to ") || !strings.HasSuffix(got, "bwf keeps trying in the background.") {
				t.Fatalf("message frame wrong:\n%s", got)
			}
			if strings.Contains(got, "  ") {
				t.Fatalf("double space:\n%s", got)
			}
		})
	}
}

func TestSummary(t *testing.T) {
	cases := []struct {
		name string
		s    Situation
		want []string
		not  []string
	}{
		{"restrictive", Situation{Local: restrict, UDPPort: 41820},
			[]string{"Your network: restrictive NAT, no IPv6.", "198.51.100.7:41820 and 198.51.100.7:52001", "will not work from this side", "Fix: forward UDP port 41820", "No manual endpoint is set."}, nil},
		{"restrictive with manual", Situation{Local: restrict, UDPPort: 41820, ManualEndpoint: "203.0.113.5:41820"},
			[]string{"Manual endpoint: 203.0.113.5:41820"}, []string{"Fix:"}},
		{"ordinary", Situation{Local: ordinary, UDPPort: 41820},
			[]string{"Your network: ordinary NAT, no IPv6.", "hole punching should work"}, []string{"forward"}},
		{"ipv6", Situation{Local: withV6, UDPPort: 41820},
			[]string{"IPv6: yes, this server appears as [2001:db8:a::10]:41820"}, nil},
		{"never checked", Situation{RendezvousErr: "meeting point unreachable", UDPPort: 41820},
			[]string{"could not check its network: meeting point unreachable."}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Summary(tc.s)
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Fatalf("summary lacks %q:\n%s", w, got)
				}
			}
			for _, n := range tc.not {
				if strings.Contains(got, n) {
					t.Fatalf("summary contains %q:\n%s", n, got)
				}
			}
		})
	}
}

func TestDescribeIPv6NotChecked(t *testing.T) {
	r := Report{At: time.Now()}
	r.IPv4 = ordinary.IPv4
	if got := r.Describe(); got != "ordinary NAT, IPv6 not checked" {
		t.Fatalf("Describe = %q", got)
	}
}

func TestNewPartnerHints(t *testing.T) {
	h := NewPartnerHints("Bob", []netip.AddrPort{natA, natB, ap("127.0.0.1:1")}, nil)
	if !h.Published || !h.IPv4Varies || h.IPv6 || h.Manual {
		t.Fatalf("two observed IPv4 = %+v", h)
	}
	h = NewPartnerHints("Bob", []netip.AddrPort{natA, natA, pub6}, nil)
	if h.IPv4Varies || !h.IPv6 {
		t.Fatalf("stable + v6 = %+v", h)
	}
	h = NewPartnerHints("Bob", []netip.AddrPort{ap("[fe80::1]:1")}, []string{"home.example.org:41820"})
	if h.IPv6 || !h.Manual {
		t.Fatalf("link-local + manual name = %+v", h)
	}
	h = NewPartnerHints("Bob", nil, []string{"[2001:db8::5]:41820"})
	if !h.IPv6 || !h.Manual {
		t.Fatalf("manual v6 = %+v", h)
	}
}
