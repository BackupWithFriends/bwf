package daemon

// The box's manager of one device link (contracts §24.5.1): it publishes
// the box's candidates in slot a, fetches the device's slot b, installs
// the device's candidates when a newer blob arrives while the device is
// not connected, and keeps the peer's keepalive on only while the device
// is connected or for DeviceKeepaliveWindow after such an install. The box
// never dials a device: no hello, no liveness ping, no status poll.

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/backupwithfriends/bwf/internal/discovery"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

var deviceBlobOpts = pairing.BlobOptions{DeviceLink: true}

type devLink struct {
	d      *Daemon
	id     string
	name   string
	pub    tunnel.PublicKey
	addr   netip.Addr
	keys   pairing.PairKeys
	rv     *rendezvous.Client
	hs     *handshakeClock
	cancel context.CancelFunc
	done   chan struct{}
	kick   chan struct{} // capacity 1: republish now (candidates changed)

	mu           sync.Mutex
	published    []pairing.Candidate
	installedAt  time.Time // monotonic: the last install from a newer blob
	keepaliveOn  bool
	lastControl  time.Time // monotonic
	endpoint     netip.AddrPort
	seenAt       time.Time // wall: last connected moment
	persistedAt  time.Time // wall: last last_seen_at write
	wasConnected bool
}

func (d *Daemon) startDevLink(dv state.Device) {
	d.stopDevLink(dv.ID)
	rv, err := d.clientFor(dv.Rendezvous)
	if err != nil {
		d.log.Error("client has an invalid meeting point address", "device", dv.Name, "err", err)
		return
	}
	ctx, cancel := context.WithCancel(d.runCtx)
	l := &devLink{d: d, id: dv.ID, name: dv.Name, pub: dv.PublicKey, addr: tunnel.DeriveAddress(dv.PublicKey),
		keys: deviceKeys(dv), rv: rv, hs: newHandshakeClock(time.Now()), cancel: cancel,
		done: make(chan struct{}), kick: make(chan struct{}, 1), seenAt: dv.LastSeenAt}
	d.devs.mu.Lock()
	d.devs.links[dv.ID] = l
	d.devs.mu.Unlock()
	if !d.spawn(func() { l.run(ctx) }) {
		cancel()
		close(l.done)
	}
}

func (d *Daemon) stopDevLink(id string) {
	d.devs.mu.Lock()
	l := d.devs.links[id]
	delete(d.devs.links, id)
	d.devs.mu.Unlock()
	if l != nil {
		l.cancel()
		<-l.done
		l.persistSeen(true)
	}
}

func (d *Daemon) devLinkFor(id string) *devLink {
	d.devs.mu.Lock()
	defer d.devs.mu.Unlock()
	return d.devs.links[id]
}

// republishDevices asks every device link to publish again.
func (d *Daemon) republishDevices() {
	d.devs.mu.Lock()
	defer d.devs.mu.Unlock()
	for _, l := range d.devs.links {
		select {
		case l.kick <- struct{}{}:
		default:
		}
	}
}

func (l *devLink) run(ctx context.Context) {
	defer close(l.done)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); l.publishLoop(ctx) }()
	go func() { defer wg.Done(); l.fetchLoop(ctx) }()
	wg.Wait()
}

func (l *devLink) sawControl() {
	l.mu.Lock()
	l.lastControl = time.Now()
	l.mu.Unlock()
}

// controlFresh: the device's liveness ping (every LivenessInterval) or
// another control request reached the box lately, so the device has the
// box now and is not only within the up window of an old handshake.
func (l *devLink) controlFresh() bool {
	grace := l.d.timing.LivenessInterval + 5*time.Second
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.lastControl.IsZero() && time.Since(l.lastControl) < grace
}

// installDeviceBlob is the box's decision for a device's blob (§24.5.1):
// a newer blob (or, at start, the last one while it is young) is
// installed unless the device is plainly fine: connected, its liveness
// reaching the box (fresh), and still at an address it publishes (held).
// A laptop that moved publishes its new addresses at once, while the box
// still counts it as connected for the up window after its last
// handshake; waiting for that would cost minutes. The caller stores the
// counter only when it installs, so a blob skipped here is still newer
// at the next fetch.
func installDeviceBlob(newer, startInstall, up, fresh, held bool) bool {
	if !newer && !startInstall {
		return false
	}
	return !(up && fresh && held)
}

// candidatesHold: ep is one of the published candidates.
func candidatesHold(cands []pairing.Candidate, ep netip.AddrPort) bool {
	for _, c := range cands {
		if ap, err := netip.ParseAddrPort(c.Addr); err == nil && ap.Addr().Unmap() == ep.Addr().Unmap() && ap.Port() == ep.Port() {
			return true
		}
	}
	return false
}

// connected: a handshake within the up window, or a control request in
// the last minute.
func (l *devLink) connected() (bool, netip.AddrPort) {
	now := time.Now()
	st, err := l.d.tun.PeerStats(l.pub)
	if err != nil {
		return false, netip.AddrPort{}
	}
	age, ok := l.hs.observe(st.LastHandshake, now)
	l.mu.Lock()
	recent := !l.lastControl.IsZero() && now.Sub(l.lastControl) < deviceRecentControl
	l.mu.Unlock()
	return (ok && age < l.d.upWindow()) || recent, st.Endpoint
}

// status is the device's connection for the views: connected, its
// endpoint, and when it was last seen.
func (l *devLink) status() (bool, netip.AddrPort, time.Time) {
	up, ep := l.connected()
	l.mu.Lock()
	defer l.mu.Unlock()
	if up {
		return true, ep, l.d.now().UTC()
	}
	return false, netip.AddrPort{}, l.seenAt
}

// tick updates the keepalive and last_seen_at (every UpPoll).
func (l *devLink) tick() {
	up, ep := l.connected()
	now := time.Now()
	l.mu.Lock()
	want := up || (!l.installedAt.IsZero() && now.Sub(l.installedAt) < l.d.timing.DeviceKeepaliveWindow)
	change := want != l.keepaliveOn
	first := up && !l.wasConnected
	l.wasConnected = up
	if up {
		l.seenAt = l.d.now().UTC()
		if ep.IsValid() {
			l.endpoint = ep
		}
	}
	l.mu.Unlock()
	if change {
		ka := time.Duration(0)
		if want {
			ka = deviceKeepalive
		}
		if err := l.d.tun.SetPeerKeepalive(l.pub, ka); err == nil {
			l.mu.Lock()
			l.keepaliveOn = want
			l.mu.Unlock()
		}
	}
	if first {
		l.onConnected()
	}
	l.persistSeen(false)
}

// onConnected records the first connection ever, as an event.
func (l *devLink) onConnected() {
	first := false
	now := l.d.now().UTC()
	l.mu.Lock()
	ep := l.endpoint
	l.mu.Unlock()
	_ = l.d.store.Update(func(s *state.State) error {
		dv, ok := s.DeviceByID(l.id)
		if !ok {
			return errNoChange
		}
		if dv.FirstConnectedAt.IsZero() {
			dv.FirstConnectedAt, first = now, true
		}
		dv.LastSeenAt = now
		if ep.IsValid() {
			dv.ConfirmedEndpoint = ep.String()
		}
		return nil
	})
	l.mu.Lock()
	l.persistedAt = now
	l.mu.Unlock()
	if first {
		l.d.event(evDevices, l.id, l.name, "%s connected for the first time.", l.name)
	}
	l.d.log.Info("client connected", "device", l.name, "endpoint", ep)
}

// persistSeen writes last_seen_at at most every 10 minutes (or now).
func (l *devLink) persistSeen(force bool) {
	l.mu.Lock()
	seen, at, ep := l.seenAt, l.persistedAt, l.endpoint
	l.mu.Unlock()
	if seen.IsZero() || (!force && seen.Sub(at) < deviceSeenPersist) || !seen.After(at) {
		return
	}
	_ = l.d.store.Update(func(s *state.State) error {
		dv, ok := s.DeviceByID(l.id)
		if !ok || !seen.After(dv.LastSeenAt) {
			return errNoChange
		}
		dv.LastSeenAt = seen
		if ep.IsValid() {
			dv.ConfirmedEndpoint = ep.String()
		}
		return nil
	})
	l.mu.Lock()
	l.persistedAt = seen
	l.mu.Unlock()
}

// ---- Publishing (slot a)

func (l *devLink) publishLoop(ctx context.Context) {
	l.d.waitFirstDiscovery(ctx, l.d.timing.FirstPublishWait)
	failing := false
	onlyIfChanged := false
	for {
		wait := jitter(l.d.timing.Publish)
		if err := l.publish(ctx, onlyIfChanged); err != nil {
			if ctx.Err() != nil || errors.Is(err, errPairingGone) {
				return
			}
			if !failing {
				l.d.log.Warn("could not publish this server's addresses for a client; will retry", "device", l.name, "err", err)
			}
			failing = true
			wait = max(jitter(l.d.timing.PublishRetry), rendezvousBackoff(err))
		} else {
			failing = false
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
			onlyIfChanged = false
		case <-l.kick:
			t.Stop()
			onlyIfChanged = !failing
		}
	}
}

// boxDeviceCandidates are what the box publishes to a device: its manual
// endpoint, its observed addresses (at most 4), its local candidates (at
// most 3); at most 8 (§24.5.3).
func (d *Daemon) boxDeviceCandidates() []pairing.Candidate {
	var out []pairing.Candidate
	if ep := d.store.Get().Settings.ManualEndpoint; ep != "" {
		out = append(out, pairing.Candidate{Addr: ep, Source: pairing.SourceManual})
	}
	_, _, observed := d.netSnapshot()
	for i, ap := range observed {
		if i == 4 {
			break
		}
		out = append(out, pairing.Candidate{Addr: ap.String(), Source: pairing.SourceObserved})
	}
	for _, ap := range d.localAddrs() {
		if len(out) == pairing.MaxCandidates {
			break
		}
		out = append(out, pairing.Candidate{Addr: ap.String(), Source: pairing.SourceLocal})
	}
	return out
}

func (l *devLink) publish(ctx context.Context, onlyIfChanged bool) error {
	cands := l.d.boxDeviceCandidates()
	l.mu.Lock()
	same := slices.Equal(cands, l.published)
	l.mu.Unlock()
	if onlyIfChanged && same {
		return nil
	}
	now := l.d.now()
	var counter uint64
	if err := l.d.store.Update(func(s *state.State) error {
		dv, ok := s.DeviceByID(l.id)
		if !ok {
			return errPairingGone
		}
		counter = pairing.NextCounter(dv.OurBlobCounter, now)
		dv.OurBlobCounter = counter
		return nil
	}); err != nil {
		return err
	}
	body, err := pairing.SealEndpointBlob(l.keys.SealKey(pairing.SlotA), l.keys.PairID, pairing.SlotA,
		pairing.EndpointBlob{Candidates: cands, Timestamp: now, Counter: counter}, deviceBlobOpts)
	if err != nil {
		return err
	}
	// Shared pacing of every device link (contracts §25.4).
	if err := l.d.devs.rvPace.Wait(ctx); err != nil {
		return err
	}
	if err := l.rv.PutEndpoint(ctx, l.keys.PairID, rendezvous.SlotA, body); err != nil {
		return err
	}
	l.mu.Lock()
	l.published = cands
	l.mu.Unlock()
	return nil
}

// ---- Fetching (slot b)

func (l *devLink) fetchLoop(ctx context.Context) {
	t := l.d.timing
	first := true
	var lastUpFetch, holdUntil time.Time
	for {
		l.tick()
		up, _ := l.connected()
		wait := t.UpPoll
		due := false
		// The slow cadence only while the device's own liveness reaches
		// the box: a handshake alone stays "connected" for the up window
		// after the laptop left the network (§24.5.1).
		if up && l.controlFresh() {
			due = time.Since(lastUpFetch) >= t.FetchUp
		} else {
			l.mu.Lock()
			seen := l.seenAt
			l.mu.Unlock()
			interval := t.DeviceFetchDown
			if !seen.IsZero() && l.d.now().Sub(seen) > t.LongDownAfter {
				interval = t.DeviceFetchLongDown
			}
			due = time.Since(lastUpFetch) >= interval
			wait = min(wait, interval)
		}
		if (due || first) && !time.Now().Before(holdUntil) {
			lastUpFetch = time.Now()
			if b := l.fetch(ctx, first); b > 0 {
				holdUntil = time.Now().Add(b)
			}
			first = false
		}
		tm := time.NewTimer(jitter(wait))
		select {
		case <-ctx.Done():
			tm.Stop()
			return
		case <-tm.C:
		}
	}
}

// fetch reads the device's blob. A newer one is installed while the device
// is not connected; at start an unchanged one younger than the keepalive
// window is installed once.
func (l *devLink) fetch(ctx context.Context, atStart bool) time.Duration {
	// Shared pacing of every device link (contracts §25.4).
	if l.d.devs.rvPace.Wait(ctx) != nil {
		return 0
	}
	body, err := l.rv.GetEndpoint(ctx, l.keys.PairID, rendezvous.SlotB)
	if errors.Is(err, rendezvous.ErrNotFound) {
		return 0
	}
	if err != nil {
		return rendezvousBackoff(err)
	}
	blob, err := pairing.OpenEndpointBlob(l.keys.SealKey(pairing.SlotB), l.keys.PairID, pairing.SlotB, body, deviceBlobOpts)
	if err != nil || blob.Retired != "" {
		l.d.log.Debug("ignoring a client's endpoint blob", "device", l.name, "err", err)
		return 0
	}
	st := l.d.store.Get()
	dv, ok := st.DeviceByID(l.id)
	if !ok {
		return 0
	}
	cerr := pairing.CheckCounter(dv.PartnerBlobCounter, blob.Counter)
	newer := cerr == nil
	startInstall := errors.Is(cerr, pairing.ErrUnchanged) && atStart &&
		l.d.now().Sub(blob.Timestamp) < l.d.timing.DeviceKeepaliveWindow
	up, ep := l.connected()
	if !installDeviceBlob(newer, startInstall, up, l.controlFresh(), candidatesHold(blob.Candidates, ep)) {
		return 0
	}
	if newer {
		_ = l.d.store.Update(func(s *state.State) error {
			dv, ok := s.DeviceByID(l.id)
			if !ok || blob.Counter <= dv.PartnerBlobCounter {
				return errNoChange
			}
			dv.PartnerBlobCounter = blob.Counter
			return nil
		})
	}
	// The path in use comes first (it may still work); without one, the
	// last confirmed endpoint.
	first := netip.AddrPort{}
	if up && ep.IsValid() {
		first = ep
	} else if ap, err := netip.ParseAddrPort(dv.ConfirmedEndpoint); err == nil {
		first = ap
	}
	set := deviceCandidateSet(ctx, first, blob.Candidates, l.d.cfg.AcceptLoopbackPeers)
	if len(set) == 0 {
		return 0
	}
	if err := l.d.tun.SetPeerCandidates(l.pub, set); err != nil {
		l.d.log.Warn("could not install a client's addresses", "device", l.name, "err", err)
		return 0
	}
	l.mu.Lock()
	l.installedAt = time.Now()
	l.keepaliveOn = false // SetPeerKeepalive below turns it on and kicks
	l.mu.Unlock()
	if err := l.d.tun.SetPeerKeepalive(l.pub, deviceKeepalive); err == nil {
		l.mu.Lock()
		l.keepaliveOn = true
		l.mu.Unlock()
	}
	l.d.log.Info("trying a client at its addresses", "device", l.name, "addresses", set)
	l.d.kickDiscovery()
	return 0
}

// deviceCandidateSet orders a device link's candidates (§24.5.1,
// §24.5.4): the confirmed endpoint, the local candidates, IPv6, IPv4; at
// most 8, every address checked as for partners (peerAddrOK).
func deviceCandidateSet(ctx context.Context, confirmed netip.AddrPort, cands []pairing.Candidate, allowLoopback bool) []netip.AddrPort {
	var local, other []pairing.Candidate
	for _, c := range cands {
		if c.Source == pairing.SourceLocal {
			local = append(local, c)
		} else {
			other = append(other, c)
		}
	}
	var v6, v4 []netip.AddrPort
	for _, ap := range resolveCandidates(ctx, other) {
		if ap.Addr().Unmap().Is4() {
			v4 = append(v4, ap)
		} else {
			v6 = append(v6, ap)
		}
	}
	ordered := []netip.AddrPort{confirmed}
	ordered = append(ordered, resolveCandidates(ctx, local)...)
	ordered = append(ordered, v6...)
	ordered = append(ordered, v4...)
	var out []netip.AddrPort
	seen := map[netip.AddrPort]bool{}
	for _, ap := range ordered {
		ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
		if !ap.IsValid() || ap.Port() == 0 || !peerAddrOK(ap.Addr(), allowLoopback) || seen[ap] {
			continue
		}
		seen[ap] = true
		out = append(out, ap)
		if len(out) == pairing.MaxCandidates {
			break
		}
	}
	return out
}

// ---- Local candidates (§24.5.3)

// skippedInterface reports interface names that never give local
// candidates: container bridges, virtual machines, VPNs.
func skippedInterface(name string) bool {
	for _, p := range []string{"docker", "br-", "veth", "virbr", "vmnet", "vboxnet", "utun", "tun", "tap", "wg", "tailscale", "zt"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// localAddrs are this machine's local candidates with the shared socket's
// port: the box's local_endpoint setting, else up to two private IPv4
// addresses and one IPv6 (unique local or global) of up, non-loopback,
// non-point-to-point interfaces (hooks.interfaces in tests). With
// AcceptLoopbackPeers (tests on one host) a loopback address is used when
// there is nothing else.
func (d *Daemon) localAddrs() []netip.AddrPort {
	port := d.tun.LocalPort()
	if le := d.store.Get().Settings.LocalEndpoint; le != "" {
		if ap, err := netip.ParseAddrPort(le); err == nil {
			return []netip.AddrPort{ap}
		}
	}
	ifs, addrs, err := d.interfaces()
	if err != nil {
		return nil
	}
	var v4, v6 []netip.AddrPort
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagPointToPoint != 0 || skippedInterface(ifc.Name) {
			continue
		}
		for _, p := range addrs[ifc.Name] {
			a := p.Addr().Unmap()
			if !discovery.Usable(a) {
				continue
			}
			switch {
			case a.Is4() && a.IsPrivate() && len(v4) < 2:
				v4 = append(v4, netip.AddrPortFrom(a, port))
			case a.Is6() && len(v6) < 1 && (a.IsPrivate() || a.IsGlobalUnicast()):
				v6 = append(v6, netip.AddrPortFrom(a, port))
			}
		}
	}
	out := append(v4, v6...)
	if len(out) == 0 && d.cfg.AcceptLoopbackPeers {
		out = []netip.AddrPort{netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)}
	}
	return out
}

// interfaces lists the interfaces and their addresses (or the test hook's).
func (d *Daemon) interfaces() ([]net.Interface, map[string][]netip.Prefix, error) {
	if d.cfg.hooks.interfaces != nil {
		return d.cfg.hooks.interfaces()
	}
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, nil, err
	}
	addrs := map[string][]netip.Prefix{}
	for _, ifc := range ifs {
		as, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range as {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				addrs[ifc.Name] = append(addrs[ifc.Name], p)
			}
		}
	}
	return ifs, addrs, nil
}

// localAddrLoop re-reads the box's local candidates every LocalAddrWatch
// and republishes the device links when they change, and the pairings:
// a partner behind the same router gets them too (samenet.go; the others'
// candidates do not change, so their republish sends nothing).
func (d *Daemon) localAddrLoop(ctx context.Context) {
	last := d.localAddrs()
	for sleep(ctx, d.timing.LocalAddrWatch) {
		now := d.localAddrs()
		if !slices.Equal(now, last) {
			last = now
			d.republishDevices()
			d.republishAll()
		}
	}
}
