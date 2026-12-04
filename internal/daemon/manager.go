package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/rendezvous"
	"github.com/bwf/bwf/internal/state"
	"github.com/bwf/bwf/internal/tunnel"
)

// Pairing manager intervals (contracts §12.5, plan §7.3). Variables so that
// tests in this package can shorten them.
var (
	helloAttemptTimeout   = 10 * time.Second
	helloInterval         = 5 * time.Second  // during the connectivity check
	helloRetryInterval    = 30 * time.Second // after the check gave up
	versionRetryInterval  = time.Hour        // after a control API version mismatch
	fetchIntervalChecking = 2 * time.Second
	fetchIntervalDown     = 30 * time.Second
	fetchIntervalLongDown = 5 * time.Minute // after an hour down
	longDownAfter         = time.Hour
	upPollInterval        = 5 * time.Second // how often to look at the tunnel while it is up
	publishRetryInterval  = 30 * time.Second
	resolveTimeout        = 5 * time.Second
	noAddressPoll         = 250 * time.Millisecond // during the check, while no partner address is known
	firstInstallYield     = time.Second            // see apply
	upFetchInterval       = PublishInterval        // see fetchLoop
	// unconfirmedGiveUp: an acceptor pairing whose partner has never
	// published an endpoint blob, and never connected, is removed this long
	// after it was made. The inviter publishes its blob seconds after it
	// reads our reply, and its invite expires at most 24 h after our
	// accept, so after 48 h it will never read it: it was cancelled or
	// expired first (contracts §12.3).
	unconfirmedGiveUp = 48 * time.Hour
)

// manager runs one pairing: it publishes our endpoint blob, fetches the
// partner's, installs the partner's addresses while the tunnel is down,
// and runs the connectivity check (handshake plus control hello).
//
// A manager is tied to one partner key and pair secret. A replace (M7)
// stops the old manager and starts a new one.
type manager struct {
	d    *Daemon
	id   string           // local pairing ID
	pub  tunnel.PublicKey // partner's box key
	addr netip.Addr       // partner's tunnel address
	slot pairing.Slot     // our slot
	keys pairing.PairKeys
	rv   *rendezvous.Client

	cancel    context.CancelFunc
	done      chan struct{} // closed when every goroutine of the manager has stopped
	republish chan struct{} // capacity 1: "our candidates changed"
	refetch   chan struct{} // capacity 1: "fetch the partner's blob now"

	mu        sync.Mutex
	checking  bool   // the connectivity check is in its first ConnectCheck period
	helloOK   bool   // a hello succeeded and the tunnel has not gone down since
	lastError string // shown as Partner.LastError; in memory only
	// installed is the address set this process installed for the
	// partner; nil until the first install, and reset when the tunnel goes
	// down so that the next fetch installs again.
	installed []netip.AddrPort
	// confirmed is the last endpoint seen while the tunnel was up; it goes
	// first in the next install (contracts §13.3).
	confirmed netip.AddrPort
	// replayLogged remembers rejected blob counters, so each is logged once.
	replayLogged map[uint64]bool
	// keepaliveOn is whether the peer's persistent keepalive is on. The
	// daemon adds peers with it off (Daemon.addPeer); see install.
	keepaliveOn bool
}

// startManager starts (or restarts) the manager for a pairing.
func (d *Daemon) startManager(p state.Pairing) {
	d.stopManager(p.ID)

	rv, err := d.clientFor(p.Rendezvous)
	if err != nil {
		// Validated when the pairing was stored; cannot happen.
		d.log.Error("pairing has an invalid rendezvous address", "partner", p.PartnerDisplayName, "err", err)
		return
	}
	slot, err := pairing.ParseSlot(p.Slot)
	if err != nil {
		d.log.Error("pairing has an invalid slot", "partner", p.PartnerDisplayName)
		return
	}
	ctx, cancel := context.WithCancel(d.runCtx)
	m := &manager{
		d:            d,
		id:           p.ID,
		pub:          p.PartnerPublicKey,
		addr:         tunnel.DeriveAddress(p.PartnerPublicKey),
		slot:         slot,
		keys:         pairing.DerivePairKeys(pairing.PairSecret(p.PairSecret)),
		rv:           rv,
		cancel:       cancel,
		done:         make(chan struct{}),
		republish:    make(chan struct{}, 1),
		refetch:      make(chan struct{}, 1),
		checking:     true, // the check starts at once
		replayLogged: make(map[uint64]bool),
	}

	d.mu.Lock()
	d.managers[p.ID] = m
	d.mu.Unlock()

	if !d.spawn(func() { m.run(ctx) }) {
		cancel()
		close(m.done)
	}
}

// stopManager stops a pairing's manager, if any, and waits for it.
func (d *Daemon) stopManager(id string) {
	d.mu.Lock()
	m := d.managers[id]
	delete(d.managers, id)
	d.mu.Unlock()
	if m != nil {
		m.cancel()
		<-m.done
	}
}

// managerFor returns a pairing's manager, or nil.
func (d *Daemon) managerFor(id string) *manager {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.managers[id]
}

// republishAll asks every manager to publish its endpoint blob again,
// because our own candidates changed (for example the manual endpoint).
func (d *Daemon) republishAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, m := range d.managers {
		select {
		case m.republish <- struct{}{}:
		default:
		}
	}
}

// identifyPartner maps a caller's tunnel address to its pairing ID, for the
// control API.
func (d *Daemon) identifyPartner(remote netip.Addr) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, m := range d.managers {
		if m.addr == remote {
			return id, true
		}
	}
	return "", false
}

// onHello records the partner's software string after it said hello to us.
func (d *Daemon) onHello(id string, req control.HelloRequest, _ int) {
	err := d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(id)
		if !ok || p.PartnerSoftware == req.Software {
			return errNoChange
		}
		p.PartnerSoftware = req.Software
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		d.log.Warn("could not record the partner's software version", "err", err)
	}
}

// errNoChange aborts a store.Update that has nothing to write.
var errNoChange = errors.New("no change")

// run starts the manager's three loops and waits for them.
func (m *manager) run(ctx context.Context) {
	defer close(m.done)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); m.publishLoop(ctx) }()
	go func() { defer wg.Done(); m.fetchLoop(ctx) }()
	go func() { defer wg.Done(); m.checkLoop(ctx) }()
	wg.Wait()
}

// partnerName returns the partner's current display name, for logs.
func (m *manager) partnerName() string {
	if p, ok := m.d.store.Get().Pairing(m.id); ok {
		return p.PartnerDisplayName
	}
	return "(removed partner)"
}

// ---- Publishing our endpoint blob

// publishLoop publishes at start, every PublishInterval, and whenever our
// candidates change. A failed publish is retried after 30 s.
func (m *manager) publishLoop(ctx context.Context) {
	for {
		wait := PublishInterval
		if err := m.publish(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, errPairingGone) {
				return
			}
			m.d.log.Warn("could not publish this box's addresses for a partner; will retry",
				"partner", m.partnerName(), "err", err)
			wait = publishRetryInterval
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-m.republish:
			t.Stop()
		}
	}
}

// errPairingGone means the pairing was removed while a manager was using it.
var errPairingGone = errors.New("the pairing no longer exists")

// publish seals and uploads one endpoint blob (contracts §12.5): build the
// candidates, persist the next counter, seal, PUT.
func (m *manager) publish(ctx context.Context) error {
	cands := m.d.localCandidates()
	now := m.d.now()
	var counter uint64
	err := m.d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(m.id)
		if !ok {
			return errPairingGone
		}
		counter = pairing.NextCounter(p.OurBlobCounter, now)
		p.OurBlobCounter = counter
		return nil
	})
	if err != nil {
		return err
	}
	body, err := pairing.SealEndpointBlob(m.keys.SealKey(m.slot), m.keys.PairID, m.slot, pairing.EndpointBlob{
		Candidates: cands,
		Timestamp:  now,
		Counter:    counter,
	})
	if err != nil {
		return err
	}
	if err := m.rv.PutEndpoint(ctx, m.keys.PairID, rendezvous.Slot(m.slot), body); err != nil {
		return err
	}
	m.d.log.Debug("published this box's addresses", "partner", m.partnerName(), "candidates", len(cands))
	return nil
}

// localCandidates returns the addresses this box publishes to its
// partners. In M2 that is the manual endpoint, if set. M3 appends the
// addresses observed by the rendezvous echo here (and calls republishAll
// when they change); M9 appends port mappings.
func (d *Daemon) localCandidates() []pairing.Candidate {
	var cands []pairing.Candidate
	if ep := d.store.Get().Settings.ManualEndpoint; ep != "" {
		cands = append(cands, pairing.Candidate{Addr: ep, Source: pairing.SourceManual})
	}
	return cands
}

// ---- Fetching the partner's blob and installing its addresses

// tunnelUp reports whether the partner completed a handshake within
// TunnelUpWindow, and returns the peer's stats.
func (m *manager) tunnelUp() (bool, tunnel.PeerStats) {
	st, err := m.d.tun.PeerStats(m.pub)
	if err != nil || st.LastHandshake.IsZero() {
		return false, st
	}
	return time.Since(st.LastHandshake) < TunnelUpWindow, st
}

// fetchLoop fetches the partner's blob while the tunnel is down: every 2 s
// during the connectivity check, every 30 s otherwise, and every 5 minutes
// after an hour down. While the tunnel is up it installs nothing (plan
// §7.3), but still fetches every 10 minutes: that keeps the stored
// partner counter close to the partner's latest, so that the rendezvous
// cannot later serve a blob from days ago as if it were new (contracts
// §5.3).
func (m *manager) fetchLoop(ctx context.Context) {
	var downSince, lastUpFetch time.Time
	for {
		var wait time.Duration
		if up, _ := m.tunnelUp(); up {
			downSince = time.Time{}
			wait = upPollInterval
			if time.Since(lastUpFetch) >= upFetchInterval {
				lastUpFetch = time.Now()
				m.fetch(ctx) // apply installs nothing while the tunnel is up
			}
		} else {
			if downSince.IsZero() {
				downSince = time.Now()
			}
			m.fetch(ctx)
			switch {
			case m.isChecking():
				wait = fetchIntervalChecking
			case time.Since(downSince) > longDownAfter:
				wait = fetchIntervalLongDown
			default:
				wait = fetchIntervalDown
			}
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-m.refetch:
			t.Stop()
		}
	}
}

// fetch gets, opens and checks the partner's blob, and installs its
// candidates when appropriate (contracts §5.3, §12.5).
func (m *manager) fetch(ctx context.Context) {
	other := m.slot.Other()
	body, err := m.rv.GetEndpoint(ctx, m.keys.PairID, rendezvous.Slot(other))
	if errors.Is(err, rendezvous.ErrNotFound) {
		m.checkUnconfirmed() // nothing published yet
		return
	}
	if err != nil {
		if ctx.Err() == nil {
			m.d.log.Debug("could not fetch the partner's addresses", "partner", m.partnerName(), "err", err)
		}
		return
	}
	blob, err := pairing.OpenEndpointBlob(m.keys.SealKey(other), m.keys.PairID, other, body)
	if err != nil {
		// Someone other than the partner wrote it, or it was damaged.
		m.d.log.Warn("ignoring the partner's endpoint blob", "partner", m.partnerName(), "err", err)
		return
	}

	p, ok := m.d.store.Get().Pairing(m.id)
	if !ok {
		return
	}
	switch err := pairing.CheckCounter(p.PartnerBlobCounter, blob.Counter); {
	case err == nil:
		err := m.d.store.Update(func(s *state.State) error {
			p, ok := s.Pairing(m.id)
			if !ok {
				return errPairingGone
			}
			if blob.Counter <= p.PartnerBlobCounter {
				return errNoChange // a concurrent fetch got there first
			}
			p.PartnerBlobCounter = blob.Counter
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			m.d.log.Warn("could not store the partner's blob counter", "partner", m.partnerName(), "err", err)
			return
		}
		m.apply(ctx, blob.Candidates)
	case errors.Is(err, pairing.ErrUnchanged):
		// The blob we already accepted. Use it only if this process has
		// installed nothing yet, for example right after a restart.
		if !m.hasInstalled() {
			m.apply(ctx, blob.Candidates)
		}
	case errors.Is(err, pairing.ErrReplay):
		m.mu.Lock()
		first := !m.replayLogged[blob.Counter]
		m.replayLogged[blob.Counter] = true
		m.mu.Unlock()
		if first {
			m.d.log.Warn("rejected an old endpoint blob from the partner (replay or rollback)",
				"partner", m.partnerName(), "counter", blob.Counter, "last_accepted", p.PartnerBlobCounter)
		}
	}
}

// unconfirmed reports whether p is an acceptor pairing that the inviter
// has not been seen to complete: no partner blob was ever accepted and the
// tunnel never came up. The inviter publishes its blob as soon as it has
// stored the pairing, so this is normally true for seconds only.
func unconfirmed(p *state.Pairing) bool {
	return p.Slot == state.SlotB && p.Setup == nil && p.PartnerBlobCounter == 0 && p.FirstConnectedAt.IsZero()
}

// checkUnconfirmed removes an acceptor pairing that the inviter never
// completed, unconfirmedGiveUp after it was made (contracts §12.3). That
// happens when the inviter cancelled the invite, or it expired, after our
// reply was posted but before the inviter's box read it. (An acceptor
// pairing whose reply was never posted is handled by the setup retry.)
func (m *manager) checkUnconfirmed() {
	p, ok := m.d.store.Get().Pairing(m.id)
	if !ok || !unconfirmed(p) || m.d.now().Sub(p.CreatedAt) < unconfirmedGiveUp {
		return
	}
	m.d.log.Warn("the partner's box never completed the pairing (its invite was cancelled or expired before it read this box's reply); removing the pairing",
		"partner", p.PartnerDisplayName, "partner_id", p.ID)
	// removePairing stops this manager and waits for it, so it cannot run
	// on the manager's own goroutine.
	m.d.spawn(func() {
		if err := m.d.removePairing(m.id); err != nil {
			m.d.log.Warn("could not remove the pairing", "err", err)
		}
	})
}

func (m *manager) hasInstalled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installed != nil
}

// apply installs the partner's addresses, only while the tunnel is down
// and only when the set changed (contracts §12.5, §13.3). While the tunnel
// is up, WireGuard roaming already follows the partner, and overwriting a
// working endpoint would make it send to every candidate again.
func (m *manager) apply(ctx context.Context, cands []pairing.Candidate) {
	if up, _ := m.tunnelUp(); up {
		return
	}
	m.mu.Lock()
	confirmed := m.confirmed
	m.mu.Unlock()

	set := candidateSet(confirmed, resolveCandidates(ctx, cands))
	if len(set) == 0 {
		return
	}
	m.mu.Lock()
	same := slices.Equal(set, m.installed)
	first := !m.keepaliveOn
	m.mu.Unlock()
	if same {
		return
	}
	if first && bytes.Compare(m.d.ownPub[:], m.pub[:]) > 0 {
		// Crossed handshakes (DECISIONS.md, M0 and M2): if both boxes
		// install each other's address at the same moment, both send an
		// initiation, both initiations are lost to each other, and
		// WireGuard recovers only after its 5 s RekeyTimeout. That is
		// common right after pairing, when both fetch on the same 2 s
		// rhythm. So on the first install the box with the larger public
		// key lets the other go first, and installs only if no handshake
		// arrived meanwhile.
		if !sleep(ctx, firstInstallYield) {
			return
		}
		if up, _ := m.tunnelUp(); up {
			return
		}
	}
	if err := m.install(set); err != nil {
		m.d.log.Warn("could not install the partner's addresses", "partner", m.partnerName(), "err", err)
		return
	}
	m.mu.Lock()
	m.installed = set
	m.mu.Unlock()
	m.d.log.Info("installed the partner's addresses", "partner", m.partnerName(), "addresses", set)
}

// install gives WireGuard a new address set for the partner and makes it
// send a handshake there at once. The first time, the peer's keepalive is
// still off (Daemon.addPeer), and AddPeer with the addresses turns it on:
// wireguard-go sends a keepalive, and so a handshake, when a keepalive is
// switched on. Later, SetPeerCandidates does the same kick itself.
func (m *manager) install(set []netip.AddrPort) error {
	m.mu.Lock()
	on := m.keepaliveOn
	m.mu.Unlock()
	if on {
		return m.d.tun.SetPeerCandidates(m.pub, set)
	}
	if err := m.d.tun.AddPeer(tunnel.PeerConfig{
		PublicKey:    m.pub,
		PresharedKey: m.keys.WireGuardPSK,
		Candidates:   set,
	}); err != nil {
		return err
	}
	m.mu.Lock()
	m.keepaliveOn = true
	m.mu.Unlock()
	return nil
}

// enableKeepalive turns the peer's persistent keepalive on without touching
// its address, once the partner has reached us by itself.
func (m *manager) enableKeepalive() {
	m.mu.Lock()
	on := m.keepaliveOn
	m.mu.Unlock()
	if on {
		return
	}
	if err := m.d.tun.AddPeer(tunnel.PeerConfig{PublicKey: m.pub, PresharedKey: m.keys.WireGuardPSK}); err != nil {
		m.d.log.Warn("could not turn on the keepalive for the partner", "partner", m.partnerName(), "err", err)
		return
	}
	m.mu.Lock()
	m.keepaliveOn = true
	m.mu.Unlock()
}

// hasAddress reports whether WireGuard knows any address for the partner,
// installed by us or learned from the partner's own packets.
func (m *manager) hasAddress() bool {
	st, err := m.d.tun.PeerStats(m.pub)
	return err == nil && (st.Endpoint.IsValid() || len(st.Candidates) > 0)
}

// resolveCandidates turns blob candidates into IP addresses. Manual DNS
// names are lowercased and resolved (A and AAAA) by the receiver, each
// time (contracts §5.1). Unusable addresses are dropped one by one.
func resolveCandidates(ctx context.Context, cands []pairing.Candidate) []netip.AddrPort {
	var out []netip.AddrPort
	for _, c := range cands {
		if ap, err := netip.ParseAddrPort(c.Addr); err == nil {
			out = append(out, ap)
			continue
		}
		if c.Source != pairing.SourceManual {
			continue // Validate allows names only for manual candidates
		}
		host, portStr, err := net.SplitHostPort(c.Addr)
		if err != nil {
			continue
		}
		port, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, resolveTimeout)
		ips, err := net.DefaultResolver.LookupNetIP(rctx, "ip", strings.TrimSuffix(strings.ToLower(host), "."))
		cancel()
		if err != nil {
			continue
		}
		for _, ip := range ips {
			out = append(out, netip.AddrPortFrom(ip.Unmap(), uint16(port)))
		}
	}
	return out
}

// candidateSet orders and cleans the addresses to install (contracts
// §13.3): the last confirmed endpoint first, then IPv6, then IPv4;
// IPv4-mapped addresses unmapped; unusable and duplicate addresses
// dropped; at most tunnel.MaxCandidates.
func candidateSet(confirmed netip.AddrPort, addrs []netip.AddrPort) []netip.AddrPort {
	var v6, v4 []netip.AddrPort
	for _, ap := range addrs {
		ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
		if ap.Addr().Is4() {
			v4 = append(v4, ap)
		} else {
			v6 = append(v6, ap)
		}
	}
	ordered := make([]netip.AddrPort, 0, 1+len(addrs))
	if confirmed.IsValid() {
		ordered = append(ordered, netip.AddrPortFrom(confirmed.Addr().Unmap(), confirmed.Port()))
	}
	ordered = append(ordered, v6...)
	ordered = append(ordered, v4...)

	var out []netip.AddrPort
	seen := make(map[netip.AddrPort]bool)
	for _, ap := range ordered {
		a := ap.Addr()
		if !ap.IsValid() || ap.Port() == 0 || a.IsUnspecified() || a.IsMulticast() || a.Zone() != "" || seen[ap] {
			continue
		}
		seen[ap] = true
		out = append(out, ap)
		if len(out) == tunnel.MaxCandidates {
			break
		}
	}
	return out
}

// ---- Connectivity check

// checkLoop runs the connectivity check when the manager starts and again
// each time the tunnel goes from up to down (contracts §12.5).
func (m *manager) checkLoop(ctx context.Context) {
	for {
		m.runCheck(ctx)
		if ctx.Err() != nil {
			return
		}
		m.waitTunnelDown(ctx)
		if ctx.Err() != nil {
			return
		}
		m.d.log.Info("the tunnel to the partner is down; reconnecting", "partner", m.partnerName())
		m.mu.Lock()
		m.helloOK = false
		m.checking = true
		m.installed = nil // install the partner's addresses again
		m.mu.Unlock()
		select {
		case m.refetch <- struct{}{}:
		default:
		}
	}
}

// runCheck says hello every 5 s until it succeeds. The TCP connection
// attempt is what makes WireGuard start a handshake. After ConnectCheck
// without success it records the diagnosis as the last error and keeps
// trying every 30 s. A control API version mismatch is retried hourly.
func (m *manager) runCheck(ctx context.Context) {
	start := time.Now()
	m.setChecking(true)
	defer m.setChecking(false)
	for {
		// Without any address for the partner, a hello would only make
		// WireGuard waste its next handshake initiation (see addPeer).
		// Wait for the fetcher to install one, or for the partner to
		// reach us.
		err := errNoAddress
		if m.hasAddress() {
			err = m.hello(ctx)
		}
		if err == nil || ctx.Err() != nil {
			return
		}
		wait := helloInterval
		var ve *control.VersionError
		switch {
		case errors.As(err, &ve):
			m.setChecking(false)
			m.setLastError(err.Error())
			m.d.log.Error("cannot talk to the partner", "partner", m.partnerName(), "err", err)
			wait = versionRetryInterval
		case time.Since(start) >= m.d.connectCheck:
			if m.isChecking() {
				m.setChecking(false)
				msg := m.d.notConnectedMessage(m.id)
				m.setLastError(msg)
				m.d.log.Warn("could not connect to the partner; will keep trying", "partner", m.partnerName(), "last_attempt", err)
			}
			wait = helloRetryInterval
		case errors.Is(err, errNoAddress):
			// Checked after the timeout above, so that a partner whose
			// address never arrives is still reported after ConnectCheck.
			wait = noAddressPoll
		default:
			m.d.log.Debug("hello to the partner failed; retrying", "partner", m.partnerName(), "err", err)
		}
		if !sleep(ctx, wait) {
			return
		}
	}
}

// errNoAddress means WireGuard knows no address for the partner yet.
var errNoAddress = errors.New("no address known for the partner yet")

// hello makes one control API hello attempt and records a success.
func (m *manager) hello(ctx context.Context) error {
	hctx, cancel := context.WithTimeout(ctx, helloAttemptTimeout)
	defer cancel()
	resp, err := m.d.control.Hello(hctx, m.addr)
	if err != nil {
		return err
	}
	now := m.d.now()
	err = m.d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(m.id)
		if !ok {
			return errPairingGone
		}
		changed := false
		if p.FirstConnectedAt.IsZero() {
			p.FirstConnectedAt = now
			changed = true
		}
		if p.PartnerSoftware != resp.Software {
			p.PartnerSoftware = resp.Software
			changed = true
		}
		if !changed {
			return errNoChange
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		return fmt.Errorf("record the hello: %w", err)
	}

	_, st := m.tunnelUp()
	m.mu.Lock()
	wasOK := m.helloOK
	m.helloOK = true
	m.lastError = ""
	if st.Endpoint.IsValid() {
		m.confirmed = st.Endpoint
	}
	m.mu.Unlock()
	m.enableKeepalive()
	if !wasOK {
		m.d.log.Info("connected to the partner", "partner", m.partnerName(),
			"endpoint", st.Endpoint, "partner_software", resp.Software, "control_version", resp.ControlVersion)
	}
	return nil
}

// waitTunnelDown returns when the tunnel goes down (no handshake within
// TunnelUpWindow) or ctx ends. While the tunnel is up it remembers the
// partner's endpoint, which goes first in the next install.
func (m *manager) waitTunnelDown(ctx context.Context) {
	for {
		up, st := m.tunnelUp()
		if !up {
			return
		}
		if st.Endpoint.IsValid() {
			m.mu.Lock()
			m.confirmed = st.Endpoint
			m.mu.Unlock()
		}
		if !sleep(ctx, upPollInterval) {
			return
		}
	}
}

func (m *manager) setChecking(v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checking = v
}

func (m *manager) isChecking() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checking
}

func (m *manager) setLastError(s string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastError = s
}

// snapshot returns the manager's in-memory state for the local API.
func (m *manager) snapshot() (checking, helloOK bool, lastError string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checking, m.helloOK, m.lastError
}

// notConnectedMessage is the plain-language reason shown when the
// connectivity check gives up (plan §7.4). M3 replaces the middle part
// with the network classification from internal/discovery.
func (d *Daemon) notConnectedMessage(pairingID string) string {
	st := d.store.Get()
	p, ok := st.Pairing(pairingID)
	if !ok {
		return "The pairing was removed."
	}
	partner := p.PartnerDisplayName
	if unconfirmed(p) {
		return fmt.Sprintf("%s's box has not confirmed the pairing yet: it has not picked up this box's reply to the invite. "+
			"If %s's bwfd is stopped, it completes the pairing when it starts again, unless the invite has expired by then. "+
			"If the invite was cancelled or expired, this pairing is removed automatically %d hours after it was made; "+
			"ask %s for a new invite.",
			partner, partner, int(unconfirmedGiveUp/time.Hour), partner)
	}
	port := st.Settings.UDPPort
	if d.tun != nil {
		port = d.tun.LocalPort()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Could not connect to %s within %d seconds; bwf keeps trying in the background. ",
		partner, int(d.connectCheck/time.Second))
	if ep := st.Settings.ManualEndpoint; ep != "" {
		fmt.Fprintf(&b, "This box tells its partners to use %s: check that UDP port %d is forwarded to this box at that address. ", ep, port)
	} else {
		fmt.Fprintf(&b, "This box has no public address configured. Until automatic address discovery arrives, one of you must forward UDP port %d on the router to the box and enter the public address with: bwf settings --manual-endpoint HOST:PORT. ", port)
	}
	b.WriteString("Run bwf diagnose for details.")
	return b.String()
}
