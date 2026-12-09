//go:build netsim

package netsim

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Environment knobs.
const (
	envDeadline = "BWF_NETSIM_DEADLINE" // per-test connect budget, a Go duration (default 150s)
	envWindow   = "BWF_NETSIM_WINDOW"   // how long the "must not connect" case watches (default 60s)
	envRecover  = "BWF_NETSIM_RECOVER"  // budget to reconnect after an address change (default 180s)
	envLogDir   = "BWF_NETSIM_LOGDIR"   // keep the daemon and rendezvous logs under this directory
)

// defaultRecover is the reconnect budget after an address change. Behind
// ordinary Linux conntrack NAT the unchanged side drops packets from the
// new address, so WireGuard roaming does not help and the daemons must
// notice the dead tunnel and exchange addresses through the rendezvous
// again. Since M5 the in-tunnel liveness ping (contracts §18.2: 25 s
// interval, 10 s timeout, 3 misses) declares the tunnel down about 55 to
// 92 s after the path breaks (with jitter), instead of waiting for plan
// §7.3's 180 s handshake window; one fetch-and-handshake round follows.
// Measured at M5: 84 to 88 s (one side) and 86 to 93 s (both sides),
// against 192 s before. 180 s leaves over a minute of margin and still fails if recovery
// falls back to the 180 s handshake window.
const defaultRecover = 180 * time.Second

func envDuration(name string, def time.Duration) time.Duration {
	if v := os.Getenv(name); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// nat is one router's configuration.
type nat struct {
	mode string
	nov6 bool // additionally drop all forwarded IPv6
}

// expectation is what a scenario must show.
type expectation int

const (
	// mustConnect: both boxes reach "connected" within the deadline.
	mustConnect expectation = iota
	// connectOrDiagnose: plan §7.5 "may fail": either both boxes connect, or
	// a box shows the diagnostic telling one side to forward a port.
	connectOrDiagnose
	// mustNotConnect: unsupported; never connected, and the diagnostic must
	// say what to do (forward a port).
	mustNotConnect
)

// scenario is one row of plan §7.5.
type scenario struct {
	name   string
	a, b   nat
	manual map[string]bool // box name -> publish "<router wan>:51820" (the forwarded port) as the manual endpoint
	expect expectation
	overV6 bool // mustConnect only: both boxes must see the partner at an IPv6 address
}

// forwardDiagnostic matches the plan §7.4 fix that tells a user to forward
// a port (discovery.Situation.fixForward).
var forwardDiagnostic = regexp.MustCompile(`(?i)forward UDP port \d+ on your router`)

// unsupportedDiagnostic matches the both-sides-restrictive wording of
// discovery.NotConnected: the combination is not supported, and carrier-grade
// NAT is named. A merely one-sided "restrictive NAT" message does not match.
var unsupportedDiagnostic = regexp.MustCompile(`(?is)not supported.*carrier-grade NAT`)

func TestRows(t *testing.T) {
	rows := []scenario{
		// Row 1: ordinary NAT / ordinary NAT, IPv4 only: works by hole punching.
		{name: "cone_cone_v4", a: nat{ModeCone, true}, b: nat{ModeCone, true}, expect: mustConnect},
		// Row 2: port forward / anything. Bob's router forwards UDP 51820 to his
		// box's 41820 and he publishes <wan>:51820 as manual endpoint; Alice is
		// symmetric, so punching alone could not work, and Bob's observed
		// address (<wan>:41820) is not forwarded: only the manual endpoint
		// works, and the row checks that Alice reached Bob there.
		{name: "forward_b_symmetric_a", a: nat{ModeSymmetricNo6, true}, b: nat{ModeForward, true},
			manual: map[string]bool{"bob": true}, expect: mustConnect},
		// Row 3: IPv6 / IPv6, with both IPv4 sides restrictive (symmetric), no forward.
		{name: "v6_v6_symmetric_v4", a: nat{ModeSymmetric, false}, b: nat{ModeSymmetric, false}, expect: mustConnect, overV6: true},
		// Row 4: restrictive NAT, no v6 / ordinary NAT: may fail, but then the
		// diagnostic must tell one side to forward a port.
		{name: "symmetric_a_cone_b_nov6", a: nat{ModeSymmetricNo6, true}, b: nat{ModeCone, true}, expect: connectOrDiagnose},
		// Row 5: CGNAT no v6 / CGNAT no v6: unsupported, clear message.
		{name: "cgnat_cgnat", a: nat{ModeCGNAT, true}, b: nat{ModeCGNAT, true}, expect: mustNotConnect},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) { runRow(t, r) })
	}
}

// TestAddressChange covers a single-sided and a both-sided change of the
// routers' public IPv4 address while connected (plan §7.3, §16). The homes
// are plain cone NATs without IPv6 so that IPv4 is the only path.
func TestAddressChange(t *testing.T) {
	t.Run("one_side", func(t *testing.T) { runAddressChange(t, false) })
	t.Run("both_sides", func(t *testing.T) { runAddressChange(t, true) })
}

// world is a built topology with its rendezvous and two paired boxes.
type world struct {
	t      *testing.T
	tp     *topology
	alice  *box
	bob    *box
	rv     *proc
	budget time.Duration
}

// newWorld builds the network, starts everything, pairs the boxes and
// registers failure diagnostics.
func newWorld(t *testing.T, a, b nat, manual map[string]bool) *world {
	t.Helper()
	tp := newTopology(t)
	dir := t.TempDir()
	if keep := os.Getenv(envLogDir); keep != "" {
		// Keep the process logs after the test, one directory per test.
		dir = filepath.Join(keep, strings.ReplaceAll(t.Name(), "/", "_"))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rv := startRendezvous(t, dir)
	tp.setNAT(homeA, a.mode, a.nov6)
	tp.setNAT(homeB, b.mode, b.nov6)
	w := &world{t: t, tp: tp, rv: rv, budget: envDuration(envDeadline, 150*time.Second)}
	w.alice = startBox(t, dir, "alice", homeA)
	w.bob = startBox(t, dir, "bob", homeB)
	// Registered after the processes, so it runs before they are stopped.
	t.Cleanup(w.dumpOnFailure)
	for _, x := range []*box{w.alice, w.bob} {
		if manual[x.name] {
			x.mustCLI("settings", "--manual-endpoint", manualEndpoint(x).String())
		}
	}
	pair(t, w.alice, w.bob)
	t.Log("paired")
	return w
}

// dumpOnFailure prints everything useful for a failed test (the brief's
// "helpful failure output").
func (w *world) dumpOnFailure() {
	t := w.t
	if !t.Failed() {
		return
	}
	var b strings.Builder
	for _, x := range []*box{w.alice, w.bob} {
		out, err := x.cli("status")
		fmt.Fprintf(&b, "===== %s: bwf status (err=%v) =====\n%s\n", x.name, err, out)
		fmt.Fprintf(&b, "===== %s: bwf diagnose =====\n%s\n", x.name, x.diagnoseText())
	}
	b.WriteString(w.tp.dumpNetwork())
	for _, x := range []*box{w.alice, w.bob} {
		fmt.Fprintf(&b, "===== %s: last 100 lines of bwfd log =====\n%s\n", x.name, x.d.tail(100))
	}
	fmt.Fprintf(&b, "===== meeting point: last 20 lines =====\n%s\n", w.rv.tail(20))
	t.Log("\n" + b.String())
}

// connectedState reports whether both boxes see their partner connected
// with a handshake after since. The string says what was seen.
func (w *world) connectedState(since time.Time) (bool, string) {
	var parts []string
	ok := true
	for _, x := range []*box{w.alice, w.bob} {
		p, err := x.partner()
		if err != nil {
			return false, fmt.Sprintf("%s: %v", x.name, err)
		}
		parts = append(parts, fmt.Sprintf("%s: %s endpoint=%q last_handshake=%s", x.name, p.Connection, p.Endpoint, ago(p.LastHandshakeAt)))
		if p.Connection != localapi.Connected || p.LastHandshakeAt.IsZero() || !p.LastHandshakeAt.After(since) {
			ok = false
		}
	}
	return ok, strings.Join(parts, "; ")
}

// manualEndpoint is the manual endpoint a box publishes in rows with a
// port forward: its router's WAN address and the forwarded port.
func manualEndpoint(x *box) netip.AddrPort {
	return netip.AddrPortFrom(netip.MustParseAddr(x.h.wan4), fwdPort)
}

// other returns the partner box of x.
func (w *world) other(x *box) *box {
	if x == w.alice {
		return w.bob
	}
	return w.alice
}

// partnerEndpoint returns the address at which box x currently reaches its
// partner, failing the test if it cannot be read or is not one address.
func partnerEndpoint(t *testing.T, x *box) netip.AddrPort {
	t.Helper()
	p, err := x.partner()
	if err != nil {
		t.Fatalf("%s: status: %v", x.name, err)
	}
	ap, err := netip.ParseAddrPort(p.Endpoint)
	if err != nil {
		t.Fatalf("%s: friend endpoint %q is not one address: %v", x.name, p.Endpoint, err)
	}
	return ap
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return time.Since(t).Round(time.Second).String() + " ago"
}

// waitConnected polls until connectedState holds or the budget runs out.
func (w *world) waitConnected(since time.Time) (bool, string) {
	start := time.Now()
	last := ""
	for time.Since(start) < w.budget {
		ok, s := w.connectedState(since)
		last = s
		if ok {
			w.t.Logf("connected after %v (%s)", time.Since(start).Round(100*time.Millisecond), s)
			return true, s
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false, last
}

// gaveUpWith returns the per-partner explanation of box x if its
// connectivity check has given up (state "disconnected") and the
// explanation matches re; otherwise "". Only that state counts: "bwf
// diagnose" prints general advice for a restrictive NAT at any time, also
// while the first check is still running, so it says nothing about the
// outcome of the connection attempt.
func gaveUpWith(x *box, re *regexp.Regexp) string {
	p, err := x.partner()
	if err != nil || p.Connection != localapi.Disconnected || !re.MatchString(p.LastError) {
		return ""
	}
	return p.LastError
}

// forwardAdvice returns the explanation of whichever box gave up and tells
// one side to forward a port, with its bwf diagnose output, or "".
func (w *world) forwardAdvice() string {
	for _, x := range []*box{w.alice, w.bob} {
		if msg := gaveUpWith(x, forwardDiagnostic); msg != "" {
			return x.name + ": " + msg + "\n" + x.diagnoseText()
		}
	}
	return ""
}

func runRow(t *testing.T, r scenario) {
	w := newWorld(t, r.a, r.b, r.manual)
	switch r.expect {
	case mustConnect:
		if ok, last := w.waitConnected(time.Time{}); !ok {
			t.Fatalf("not connected within %v: %s", w.budget, last)
		}
		if r.overV6 {
			for _, x := range []*box{w.alice, w.bob} {
				if ep := partnerEndpoint(t, x); !ep.Addr().Is6() {
					t.Errorf("%s: friend endpoint %v, want an IPv6 address", x.name, ep)
				}
			}
		}
		// A box with a manual endpoint must have been reached there.
		for _, x := range []*box{w.alice, w.bob} {
			if !r.manual[x.name] {
				continue
			}
			y := w.other(x)
			if got, want := partnerEndpoint(t, y), manualEndpoint(x); got != want {
				t.Errorf("%s reaches %s at %v, want the manual endpoint %v", y.name, x.name, got, want)
			} else {
				t.Logf("%s reaches %s at its manual endpoint %v", y.name, x.name, got)
			}
		}

	case connectOrDiagnose:
		// Succeeds as soon as either outcome shows. Both boxes must be
		// polled for the advice: only the restrictive side knows.
		start := time.Now()
		for time.Since(start) < w.budget {
			if ok, s := w.connectedState(time.Time{}); ok {
				t.Logf("outcome: connected (%s)", s)
				return
			}
			if adv := w.forwardAdvice(); adv != "" {
				t.Logf("outcome: did not connect, diagnostic tells one side to forward a port:\n%s", adv)
				return
			}
			time.Sleep(time.Second)
		}
		t.Fatalf("neither connected nor a 'forward a port' diagnostic within %v", w.budget)

	case mustNotConnect:
		// Watch for the window: the pair must never reach "connected", and
		// by the end BOTH boxes must have given up with the "unsupported"
		// explanation (each sees restrictive NAT on both sides) that also
		// tells the user to forward a port.
		window := envDuration(envWindow, 60*time.Second)
		start := time.Now()
		advice := func() (string, bool) {
			var b strings.Builder
			for _, x := range []*box{w.alice, w.bob} {
				msg := gaveUpWith(x, unsupportedDiagnostic)
				if msg == "" || !forwardDiagnostic.MatchString(msg) {
					return "", false
				}
				fmt.Fprintf(&b, "%s: %s\n", x.name, msg)
			}
			return b.String(), true
		}
		adv, ok := "", false
		for time.Since(start) < window || !ok && time.Since(start) < w.budget {
			if c, s := w.connectedState(time.Time{}); c {
				t.Fatalf("connected, but CGNAT/CGNAT without IPv6 is unsupported: %s", s)
			}
			adv, ok = advice()
			if ok && time.Since(start) >= window {
				break
			}
			time.Sleep(time.Second)
		}
		if !ok {
			t.Fatalf("never connected (good), but within %v not both servers gave up with a diagnostic matching %v and %v",
				w.budget, unsupportedDiagnostic, forwardDiagnostic)
		}
		t.Logf("never connected; diagnostics:\n%s", adv)
	}
}

func runAddressChange(t *testing.T, both bool) {
	w := newWorld(t, nat{ModeCone, true}, nat{ModeCone, true}, nil)
	if ok, last := w.waitConnected(time.Time{}); !ok {
		t.Fatalf("no initial connection within %v: %s", w.budget, last)
	}
	// Let the first session settle, then move the address(es).
	time.Sleep(3 * time.Second)
	changed := time.Now()
	w.tp.changeWanAddr(homeA, routerA4, "172.31.250.21")
	if both {
		w.tp.changeWanAddr(homeB, routerB4, "172.31.250.22")
	}
	w.budget = envDuration(envRecover, defaultRecover)
	if ok, last := w.waitConnected(changed); !ok {
		t.Fatalf("no new handshake within %v of the address change: %s", w.budget, last)
	}
	// The partner of a changed router must now reach it at its new address.
	newA := netip.MustParseAddr("172.31.250.21")
	ep := partnerEndpoint(t, w.bob)
	t.Logf("bob sees alice at %v", ep)
	if ep.Addr() != newA {
		t.Errorf("bob reaches alice at %v, want the new address %v", ep, newA)
	}
	if both {
		newB := netip.MustParseAddr("172.31.250.22")
		ep := partnerEndpoint(t, w.alice)
		t.Logf("alice sees bob at %v", ep)
		if ep.Addr() != newB {
			t.Errorf("alice reaches bob at %v, want the new address %v", ep, newB)
		}
	}
}
