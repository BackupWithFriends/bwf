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
	"sync/atomic"
	"time"

	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/discovery"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// Pairing manager constants that are not part of the connection schedule
// (the schedule is Daemon.timing, see timing.go). Variables so that tests
// in this package can shorten them.
var (
	versionRetryInterval = time.Hour              // after a control API version mismatch
	resolveTimeout       = 5 * time.Second        // one DNS lookup
	noAddressPoll        = 250 * time.Millisecond // during the check, while no partner address is known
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
	refetch   chan struct{} // capacity 1: "fetch the friend's blob now"
	rebind    chan struct{} // capacity 1: "the forwarder bind setting changed"
	// mirrorWake (capacity 1): "a set going to this friend wants a mirror
	// round" (mirror.go).
	mirrorWake chan struct{}
	// holdKick (capacity 1): "check whether this box's hold wishes must be
	// pushed to the partner" (hold_api.go). holdForce makes the next check
	// push even when the report agrees (the first report after a
	// connect, a change by the user); holdPushErr is the last push error.
	holdKick    chan struct{}
	holdForce   bool
	holdPushErr string
	// lcKick (capacity 1): "check the lifecycle calls to the friend":
	// the unpair notification, the undo request and the recovery
	// identity push (lifecycle_manager.go). identityForce makes the next
	// check push the identity even when the report agrees; identityAt is
	// when a conflict was last answered (retried once a day).
	lcKick        chan struct{}
	identityForce bool
	// rmKick (capacity 1): "push the undelivered removal records"
	// (removal.go).
	rmKick chan struct{}
	// stopUnpairCall cancels the POST /v1/unpair in flight, if any: an
	// undo requested meanwhile must not let it reach the partner late
	// (for example once a partner that was down comes back; §22.3.7).
	stopUnpairCall context.CancelFunc
	identityAt     time.Time
	// mirrorCancel cancels the mirror round in flight, if any (nil
	// otherwise).
	mirrorCancel context.CancelFunc

	// hs measures the age of the partner's last handshake on the
	// monotonic clock (handshake.go); every "is the tunnel up" decision
	// goes through it.
	hs *handshakeClock

	mu        sync.Mutex
	checking  bool   // the connectivity check is in its first ConnectCheck period
	helloOK   bool   // a hello succeeded and the tunnel has not gone down since
	lastError string // shown as Partner.LastError; in memory only
	// installed is the address set this process installed for the
	// partner; nil until the first install, and reset when the tunnel goes
	// down so that the next fetch installs again.
	installed []netip.AddrPort
	// confirmed is the last endpoint seen while the tunnel was up; it
	// heads its address family in the next install (contracts §13.3).
	confirmed netip.AddrPort
	// rejecting is set while the partner's slot holds a blob we reject
	// (one that fails to open, or a replay). Only the first rejection of
	// such a run is logged at Warn and recorded as an event, so that
	// garbage served on every fetch cannot flood the logs or push the real
	// connection events out of the event ring. Cleared when a blob is
	// accepted again.
	rejecting bool
	// published is the candidate list of our last successful publish, so
	// that a republish request that changes nothing sends nothing.
	published []pairing.Candidate
	// keepaliveOn is whether the peer's persistent keepalive is on. The
	// daemon adds peers with it off (Daemon.addPeer); see install.
	keepaliveOn bool
	// hints is what the partner's latest blob says about its network, for
	// the "not connected" explanation. Published is false until a blob
	// from the partner has been read in this process.
	hints discovery.PartnerHints
	// partnerObserved are the observed addresses in the partner's latest
	// blob, and installedSameNet whether the last apply found both boxes
	// behind the same router (samenet.go).
	partnerObserved  []netip.AddrPort
	installedSameNet bool
	// fwdAddr is where the pairing's restic forwarder listens (invalid
	// while it does not), and fwdErr why it cannot listen (storage.go).
	fwdAddr netip.AddrPort
	fwdErr  string
	// fwdToken, in a system install, is the token the forwarder requires
	// (HTTP Basic bwf:TOKEN, contracts §35.4): 32 random bytes made when
	// the manager starts, in memory only. "" outside a system install
	// (no token). Set before the manager's goroutines start; never
	// changed.
	fwdToken string
	// storageErr is why the partner's repository on this box cannot be
	// served; "" while it is (storage.go).
	storageErr string

	// liveDown is set when the liveness ping ended the connected state
	// (liveness.go): "liveness" (unanswered pings: tunnelUp is false while
	// it is set) or "version" (the partner answered with a version
	// mismatch: the tunnel itself works, so tunnelUp is unaffected and only
	// the connectivity check runs again). The next successful hello of the
	// connectivity check clears it. liveDownCh wakes waitTunnelDown.
	liveDown   string
	liveDownCh chan struct{}
	// liveDownAt is when the liveness mark was set (monotonic clock).
	// While the mark is set, a handshake newer than this proves that the
	// path works again, and apply installs nothing over it (pathWorks).
	liveDownAt time.Time
	// partnerSoftware mirrors the pairing's partner_software, so that the
	// control API's hello handler can compare without the state store
	// (onHello).
	partnerSoftware string
	// lastReply is when the partner last answered a control call (wall
	// clock, for the status and the "unreachable" alert), and
	// controlVersion the version the last hello agreed.
	lastReply      time.Time
	controlVersion int
	// versionErr is the last control API version mismatch, "" if none;
	// it is reported once per distinct message (event version_mismatch).
	versionErr string
	// firstCheckDone is set once the manager's first connectivity check
	// has connected or given up; until then the "unreachable" alert is
	// unknown (a restarted box is still reconnecting).
	firstCheckDone bool
	// report is the partner's last GET /v1/status answer (health.go),
	// fetched at reportAt; reportErr is why the last fetch failed.
	// reportAskedAt is when the request that brought report was sent: the
	// report describes the partner at that time or later (set purges use
	// it, setpurge.go).
	report        *control.StatusResponse
	reportAt      time.Time
	reportAskedAt time.Time
	reportErr     string
	// reportGen counts the drops of the cached report (dropReport): a
	// status request asked before a drop must not store its answer
	// (contracts §22.3.7: a report from before a resume could unpair the
	// pairing again). Atomic: it is read inside state writes, where
	// m.mu must not be taken.
	reportGen atomic.Uint64
	// resyncWarned: the partner's "cannot resume" to a resync was
	// reported once (lifecycle_manager.go).
	resyncWarned bool
}

// startManager starts (or restarts) the manager for a pairing.
func (d *Daemon) startManager(p state.Pairing) {
	d.stopManager(p.ID)

	rv, err := d.clientFor(p.Rendezvous)
	if err != nil {
		// Validated when the pairing was stored; cannot happen.
		d.log.Error("pairing has an invalid meeting point address", "partner", p.Name(), "err", err)
		return
	}
	slot, err := pairing.ParseSlot(p.Slot)
	if err != nil {
		d.log.Error("pairing has an invalid slot", "partner", p.Name())
		return
	}
	ctx, cancel := context.WithCancel(d.runCtx)
	m := &manager{
		d:         d,
		id:        p.ID,
		pub:       p.PartnerPublicKey,
		addr:      tunnel.DeriveAddress(p.PartnerPublicKey),
		slot:      slot,
		keys:      pairing.DerivePairKeys(pairing.PairSecret(p.PairSecret)),
		rv:        rv,
		cancel:    cancel,
		done:      make(chan struct{}),
		republish: make(chan struct{}, 1),
		refetch:   make(chan struct{}, 1),
		rebind:    make(chan struct{}, 1),
		checking:  true, // the check starts at once

		mirrorWake: make(chan struct{}, 1),
		holdKick:   make(chan struct{}, 1),
		lcKick:     make(chan struct{}, 1),
		rmKick:     make(chan struct{}, 1),
		hs:         newHandshakeClock(time.Now()),

		liveDownCh:      make(chan struct{}, 1),
		partnerSoftware: p.PartnerSoftware,
	}
	if d.cfg.SystemInstall {
		m.fwdToken = newForwarderToken()
	}

	d.mu.Lock()
	d.managers[p.ID] = m
	d.mu.Unlock()

	if !d.spawn(func() { m.run(ctx) }) {
		cancel()
		close(m.done)
		return
	}
	// A new manager's tunnel is down: probe the echo now and then every
	// ProbeDown until it is up.
	d.kickDiscovery()
}

// stopManager stops a pairing's manager, if any, and waits for it. That
// also stops its forwarder, and the partner's repository stops being
// served (its files stay): storageLoop removes it before the manager is
// done, so a repository cannot be registered again after this returns.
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
//
// The partner's liveness ping is a hello (liveness.go), so the answer must
// never wait for the state store: a state write in progress (an fsync
// stuck behind heavy disk writeback on a small box) would otherwise delay
// every answer, and three delayed answers in a row make the partner
// declare a working tunnel down. So the string is compared with the
// manager's in-memory copy, and only a real change is written, by a
// separate goroutine, after the answer has gone out.
func (d *Daemon) onHello(id string, req control.HelloRequest, _ int) {
	m := d.managerFor(id)
	if m == nil {
		return // the pairing is being removed
	}
	m.mu.Lock()
	same := m.partnerSoftware == req.Software
	m.partnerSoftware = req.Software
	m.mu.Unlock()
	if same {
		return
	}
	d.spawn(func() { m.saveSoftware() })
}

// saveSoftware writes the manager's in-memory copy of the partner's
// software string to the state. It reads the copy inside the update, so
// when several saves race, the last one to run writes the latest value.
func (m *manager) saveSoftware() {
	err := m.d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(m.id)
		m.mu.Lock()
		sw := m.partnerSoftware
		m.mu.Unlock()
		if !ok || sw == "" || p.PartnerSoftware == sw {
			return errNoChange
		}
		p.PartnerSoftware = sw
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		m.d.log.Warn("could not record the friend's software version", "partner", m.partnerName(), "err", err)
	}
}

// errNoChange aborts a store.Update that has nothing to write.
var errNoChange = errors.New("no change")

// run starts the manager's loops and waits for them: storage, publishing,
// fetching, the connectivity check, the restic forwarder, the liveness ping
// and the partner status poll.
func (m *manager) run(ctx context.Context) {
	defer close(m.done)
	var wg sync.WaitGroup
	if p, ok := m.d.store.Get().Pairing(m.id); ok && !p.BlockedAt.IsZero() {
		// A blocked pairing (contracts §22.5.9): the area stays served
		// for the hold loop (the partner cannot reach it: its peer is
		// removed), and one blob with no candidates is published so
		// that the old pair secret no longer reveals this box's
		// addresses. Nothing else runs.
		wg.Add(2)
		go func() { defer wg.Done(); m.storageLoop(ctx) }()
		go func() { defer wg.Done(); m.publishBlocked(ctx) }()
		wg.Wait()
		return
	}
	wg.Add(11)
	// The partner's repository on this box, routed by the partner's
	// tunnel address (contracts §17.2); measuring it can take a while, so
	// it does not hold up the other loops or other pairings.
	go func() { defer wg.Done(); m.storageLoop(ctx) }()
	go func() { defer wg.Done(); m.publishLoop(ctx) }()
	go func() { defer wg.Done(); m.fetchLoop(ctx) }()
	go func() { defer wg.Done(); m.checkLoop(ctx) }()
	go func() { defer wg.Done(); m.forwardLoop(ctx) }()
	go func() { defer wg.Done(); m.livenessLoop(ctx) }()
	go func() { defer wg.Done(); m.statusLoop(ctx) }()
	// The copies of this box's backup sets on the partner (mirror.go).
	go func() { defer wg.Done(); m.mirrorLoop(ctx) }()
	// This box's delete hold wishes for its data there (hold_api.go).
	go func() { defer wg.Done(); m.holdPushLoop(ctx) }()
	// The unpair notification, the undo and the identity push
	// (lifecycle_manager.go).
	go func() { defer wg.Done(); m.lifecycleLoop(ctx) }()
	// The removal notices to the partner (removal.go).
	go func() { defer wg.Done(); m.removalLoop(ctx) }()
	wg.Wait()
}

// partnerName returns the partner's current display name, for logs.
func (m *manager) partnerName() string {
	if p, ok := m.d.store.Get().Pairing(m.id); ok {
		return p.Name()
	}
	return "(removed friend)"
}

// ---- Publishing our endpoint blob

// publishLoop publishes at start, every Timing.Publish (10 min), and
// whenever our candidates change. A failed publish is retried after
// Timing.PublishRetry (30 s), or after the rendezvous's Retry-After if it
// said it is overloaded. Both waits get a little random jitter, so that
// many pairings do not hit the rendezvous in step.
//
// The first publish waits (at most Timing.FirstPublishWait) for the
// daemon's first network check, so that the first blob already carries
// the observed addresses; at daemon start the managers and the first
// check start together. A republish request whose candidates equal the
// last published ones is skipped: the first network check of a run
// always asks for one, usually with nothing new.
func (m *manager) publishLoop(ctx context.Context) {
	if !m.d.waitFirstDiscovery(ctx, m.d.timing.FirstPublishWait) {
		return
	}
	failing := false
	onlyIfChanged := false
	for {
		wait := jitter(m.d.timing.Publish)
		if err := m.publish(ctx, onlyIfChanged); err != nil {
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, errPairingGone) {
				return
			}
			m.d.log.Warn("could not publish this server's addresses for a friend; will retry",
				"partner", m.partnerName(), "err", err)
			if !failing {
				m.d.event(evPublishFailed, m.id, m.partnerName(), "Could not publish this server's addresses at the meeting point: %v.", err)
			}
			failing = true
			wait = max(jitter(m.d.timing.PublishRetry), rendezvousBackoff(err))
		} else {
			failing = false
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
			// Periodic, or a retry: always publish (the periodic publish
			// refreshes the blob's timestamp and counter).
			onlyIfChanged = false
		case <-m.republish:
			t.Stop()
			// After a failure, publish whatever the candidates are.
			onlyIfChanged = !failing
		}
	}
}

// errPairingGone means the pairing was removed while a manager was using it.
var errPairingGone = errors.New("the pairing no longer exists")

// publish seals and uploads one endpoint blob (contracts §12.5): build the
// candidates, persist the next counter, seal, PUT. With onlyIfChanged it
// does nothing when the candidates equal those of the last successful
// publish.
//
// Until the daemon's network check has had an echo answer in this run, it
// has no observed addresses. Publishing without them would make partners
// forget where this box is (for example after a restart while the echo is
// unreachable), so a pairing that has published before carries the
// observed addresses of its own previous blob over (previousObserved). A
// pairing's first blob is published in any case: the acceptor treats a
// pairing whose partner never published as unconfirmed (contracts §12.3).
func (m *manager) publish(ctx context.Context, onlyIfChanged bool) error {
	m.mu.Lock()
	partnerObserved := m.partnerObserved
	m.mu.Unlock()
	cands := m.d.localCandidates(partnerObserved)
	if p, ok := m.d.store.Get().Pairing(m.id); ok && p.OurBlobCounter > 0 && !m.d.discoveryAnswered() {
		cands = m.previousObserved(ctx, cands)
	}
	m.mu.Lock()
	same := slices.Equal(cands, m.published)
	m.mu.Unlock()
	if onlyIfChanged && same {
		return nil
	}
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
	m.mu.Lock()
	m.published = cands
	m.mu.Unlock()
	m.d.log.Debug("published this server's addresses", "partner", m.partnerName(), "candidates", cands)
	return nil
}

// previousObserved appends to cands the observed candidates of our own
// last blob, read back from our slot (we hold the slot's seal key too).
// If that blob cannot be read, cands is returned unchanged.
func (m *manager) previousObserved(ctx context.Context, cands []pairing.Candidate) []pairing.Candidate {
	body, err := m.rv.GetEndpoint(ctx, m.keys.PairID, rendezvous.Slot(m.slot))
	if err != nil {
		return cands
	}
	blob, err := pairing.OpenEndpointBlob(m.keys.SealKey(m.slot), m.keys.PairID, m.slot, body)
	if err != nil {
		return cands
	}
	out := slices.Clone(cands)
	for _, c := range blob.Candidates {
		if c.Source == pairing.SourceObserved && len(out) < pairing.MaxCandidates && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	if len(out) > len(cands) {
		m.d.log.Debug("no echo answer yet in this run; keeping the observed addresses of the previous blob",
			"partner", m.partnerName(), "kept", len(out)-len(cands))
	}
	return out
}

// localCandidates returns the addresses this box publishes to a partner
// whose latest blob carried the observed addresses partnerObserved (plan
// §7.2): the manual endpoint, if set, as the user typed it (a DNS name is
// resolved by the partner, contracts §5.1); then the addresses the
// rendezvous echo observed, IPv6 first (netwatch.go keeps them, and
// republishes when they change). M9 will add port mappings.
//
// This box's LAN and interface addresses are published only to a partner
// behind the same router (sameNetwork, samenet.go): then the candidates
// are those a device gets (boxDeviceCandidates: the manual endpoint, at
// most 4 observed addresses, then the LAN candidates), without the IPv6
// local ones (lanForPartner). Otherwise they would only tell the partner
// about the inside of this network. Loopback,
// link-local and unspecified observed addresses are dropped
// (discovery.Usable); private and unique-local ones are kept, because
// when the rendezvous sees them a partner can use them too (labs, company
// networks).
func (d *Daemon) localCandidates(partnerObserved []netip.AddrPort) []pairing.Candidate {
	_, _, observed := d.netSnapshot()
	if sameNetwork(observed, partnerObserved) {
		return lanForPartner(d.boxDeviceCandidates())
	}
	var cands []pairing.Candidate
	if ep := d.store.Get().Settings.ManualEndpoint; ep != "" {
		cands = append(cands, pairing.Candidate{Addr: ep, Source: pairing.SourceManual})
	}
	for _, ap := range observed {
		if len(cands) == pairing.MaxCandidates {
			break
		}
		cands = append(cands, pairing.Candidate{Addr: ap.String(), Source: pairing.SourceObserved})
	}
	return cands
}

// ---- Fetching the partner's blob and installing its addresses

// tunnelUp reports whether the partner completed a handshake within
// TunnelUpWindow, measured on the monotonic clock (handshake.go), and the
// liveness ping has not declared the tunnel down (liveness.go). It also
// returns the peer's stats.
func (m *manager) tunnelUp() (bool, tunnel.PeerStats) {
	now := time.Now() // before the read: see handshakeClock.observe
	st, err := m.d.tun.PeerStats(m.pub)
	if err != nil {
		return false, st
	}
	age, ok := m.hs.observe(st.LastHandshake, now)
	m.mu.Lock()
	liveDown := m.liveDown == downByLiveness
	m.mu.Unlock()
	return ok && age < m.d.upWindow() && !liveDown, st
}

// fetchLoop fetches the partner's blob while the tunnel is down: every 2 s
// during the connectivity check, every 30 s otherwise, and every 5 minutes
// after an hour down (Timing.fetchInterval). While the tunnel is up it
// installs nothing (plan §7.3), but still fetches every 10 minutes: that
// keeps the stored partner counter close to the partner's latest, so that
// the rendezvous cannot later serve a blob from days ago as if it were new
// (contracts §5.3).
//
// The slow intervals get a little random jitter, so that many pairings do
// not fetch in step; the 2 s check interval does not (its ratio to
// FirstInstallYield keeps the two boxes' installs apart, see Timing). If
// the rendezvous says it is overloaded (429 or 503), the next fetch waits
// at least its Retry-After.
func (m *manager) fetchLoop(ctx context.Context) {
	t := m.d.timing
	var downSince, lastUpFetch, holdUntil time.Time
	for {
		var wait time.Duration
		if up, _ := m.tunnelUp(); up {
			downSince = time.Time{}
			wait = t.UpPoll
			if time.Since(lastUpFetch) >= t.FetchUp && !time.Now().Before(holdUntil) {
				lastUpFetch = time.Now()
				// apply installs nothing while the tunnel is up
				if b := m.fetch(ctx); b > 0 {
					holdUntil = time.Now().Add(b)
				}
			}
		} else {
			if downSince.IsZero() {
				downSince = time.Now()
			}
			checking := m.isChecking()
			wait = t.fetchInterval(checking, time.Since(downSince))
			if !checking {
				wait = jitter(wait)
			}
			if hold := time.Until(holdUntil); hold > 0 {
				wait = hold // still backing off from an overloaded rendezvous
			} else if b := m.fetch(ctx); b > 0 {
				holdUntil = time.Now().Add(b)
				wait = max(wait, b)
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
// candidates when appropriate (contracts §5.3, §12.5). It returns how long
// to hold off the next fetch because the rendezvous is overloaded
// (rendezvousBackoff), usually 0.
func (m *manager) fetch(ctx context.Context) time.Duration {
	other := m.slot.Other()
	body, err := m.rv.GetEndpoint(ctx, m.keys.PairID, rendezvous.Slot(other))
	if errors.Is(err, rendezvous.ErrNotFound) {
		m.checkUnconfirmed() // nothing published yet
		return 0
	}
	if err != nil {
		if ctx.Err() == nil {
			m.d.log.Debug("could not fetch the friend's addresses", "partner", m.partnerName(), "err", err)
		}
		return rendezvousBackoff(err)
	}
	blob, err := pairing.OpenEndpointBlob(m.keys.SealKey(other), m.keys.PairID, other, body)
	if err != nil {
		// Someone other than the partner wrote it, or it was damaged.
		if m.startRejecting() {
			m.d.log.Warn("ignoring the friend's endpoint blob", "partner", m.partnerName(), "err", err)
			m.d.event(evBlobRejected, m.id, m.partnerName(), "Ignored the friend's address list: %v.", err)
		} else {
			m.d.log.Debug("the friend's slot still holds a blob that does not open; still ignoring it", "partner", m.partnerName(), "err", err)
		}
		return 0
	}

	p, ok := m.d.store.Get().Pairing(m.id)
	if !ok {
		return 0
	}
	switch err := pairing.CheckCounter(p.PartnerBlobCounter, blob.Counter); {
	case err == nil:
		m.stopRejecting()
		if m.d.cfg.LifecycleUnsupported {
			// A box older than M7 ignores the field and sees an empty
			// candidate list (contracts §22.7.2; tests only).
			blob.Retired = ""
		}
		// A retired blob ends the pairing (contracts §22.3.3, §22.5.7):
		// recorded in the same write as its counter, so a crash cannot
		// keep the counter and lose the unpair.
		var (
			ch      unpairChange
			after   state.Pairing
			unpairs bool
		)
		now := m.d.now()
		err := m.d.store.Update(func(s *state.State) error {
			p, ok := s.Pairing(m.id)
			if !ok {
				return errPairingGone
			}
			if blob.Counter <= p.PartnerBlobCounter {
				return errNoChange // a concurrent fetch got there first
			}
			p.PartnerBlobCounter = blob.Counter
			if blob.Retired == "" {
				return nil
			}
			if p.Unpair == nil {
				var err error
				if ch, err = m.d.markUnpaired(s, p, state.UnpairByPartner, blob.Retired, now, false); err != nil {
					return err
				}
				unpairs = true
			} else if p.Unpair.By == state.UnpairByMe && p.Unpair.PartnerUnpairedAt.IsZero() {
				p.Unpair.PartnerUnpairedAt = now.UTC()
			}
			// The partner publishes it only after its own deletion, or
			// when it replaced this box: our data there is gone (or no
			// longer ours).
			if p.Unpair.PartnerDeletedAt.IsZero() {
				p.Unpair.PartnerDeletedAt = now.UTC()
			}
			after = *p
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			m.d.log.Warn("could not store the friend's blob counter", "partner", m.partnerName(), "err", err)
			return 0
		}
		if blob.Retired != "" {
			if unpairs {
				m.d.afterUnpair(after, ch)
			}
			m.d.kickHold()
			return 0
		}
		m.notePartner(p.Name(), blob.Candidates)
		m.apply(ctx, blob.Candidates)
	case errors.Is(err, pairing.ErrUnchanged):
		m.stopRejecting()
		// The blob we already accepted. Use it if this process has
		// installed nothing yet (for example right after a restart);
		// while the tunnel is down if it names hosts: their addresses may
		// have changed since (dynamic DNS); and if the boxes went onto or
		// off the same network since the last install (this box's own
		// observed addresses changed, samenet.go). apply installs only a
		// set that differs from the installed one.
		m.notePartner(p.Name(), blob.Candidates)
		m.mu.Lock()
		sameNetBefore := m.installedSameNet
		m.mu.Unlock()
		if !m.hasInstalled() || hasNames(blob.Candidates) || m.d.sameNetworkAs(blob.Candidates) != sameNetBefore {
			m.apply(ctx, blob.Candidates)
		}
	case errors.Is(err, pairing.ErrReplay):
		if m.startRejecting() {
			m.d.log.Warn("rejected an old endpoint blob from the friend (replay or rollback)",
				"partner", m.partnerName(), "counter", blob.Counter, "last_accepted", p.PartnerBlobCounter)
			m.d.event(evBlobRejected, m.id, m.partnerName(), "Rejected an old address list from the friend (a replay or a rollback).")
		} else {
			m.d.log.Debug("the friend's slot still holds an old endpoint blob; still rejecting it",
				"partner", m.partnerName(), "counter", blob.Counter, "last_accepted", p.PartnerBlobCounter)
		}
	}
	return 0
}

// startRejecting marks the start (or continuation) of a run of rejected
// partner blobs. It reports whether this is the first rejection of the
// run, which alone is logged at Warn and recorded as an event.
func (m *manager) startRejecting() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	first := !m.rejecting
	m.rejecting = true
	return first
}

// stopRejecting ends a run of rejected blobs: the partner's blob opened
// and was accepted (or was the one already accepted).
func (m *manager) stopRejecting() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rejecting = false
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
	m.d.log.Warn("the friend's server never completed the pairing (its invite was cancelled or expired before it read this server's reply); removing the pairing",
		"partner", p.Name(), "partner_id", p.ID)
	// removePairing stops this manager and waits for it, so it cannot run
	// on the manager's own goroutine.
	m.d.spawn(func() {
		if err := m.d.removePairing(m.id); err != nil {
			m.d.log.Warn("could not remove the pairing", "err", err)
		}
	})
}

// setHints records what the partner's blob says about its network
// (discovery.NewPartnerHints), for the "not connected" explanation.
func (m *manager) setHints(name string, cands []pairing.Candidate) {
	var observed []netip.AddrPort
	var manual []string
	for _, c := range cands {
		switch c.Source {
		case pairing.SourceObserved:
			if ap, err := netip.ParseAddrPort(c.Addr); err == nil {
				observed = append(observed, ap)
			}
		case pairing.SourceManual:
			manual = append(manual, c.Addr)
		}
	}
	h := discovery.NewPartnerHints(name, observed, manual)
	m.mu.Lock()
	m.hints = h
	m.mu.Unlock()
}

// hasNames reports whether any candidate is a DNS name (only manual ones
// may be).
func hasNames(cands []pairing.Candidate) bool {
	for _, c := range cands {
		if _, err := netip.ParseAddrPort(c.Addr); err != nil {
			return true
		}
	}
	return false
}

func (m *manager) hasInstalled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installed != nil
}

// apply installs the partner's addresses, only while the tunnel is down
// and only when the set changed (contracts §12.5, §13.3). While the tunnel
// is up, WireGuard roaming already follows the partner, and overwriting a
// working endpoint would make it send to every candidate again. "Up" here
// is pathWorks, not tunnelUp: after the liveness ping declared the tunnel
// down, a newer handshake already proves the path works (liveness.go).
// The partner's LAN candidates are used, first, only while both boxes are
// behind the same router (partnerCandidateSet, samenet.go).
func (m *manager) apply(ctx context.Context, cands []pairing.Candidate) {
	if m.pathWorks() {
		return
	}
	sameNet := m.d.sameNetworkAs(cands)
	m.mu.Lock()
	confirmed := m.confirmed
	m.mu.Unlock()

	set := partnerCandidateSet(ctx, confirmed, cands, sameNet, m.d.cfg.AcceptLoopbackPeers)
	if len(set) == 0 {
		return
	}
	m.mu.Lock()
	same := slices.Equal(set, m.installed)
	if same {
		m.installedSameNet = sameNet
	}
	m.mu.Unlock()
	if same {
		return
	}
	if bytes.Compare(m.d.ownPub[:], m.pub[:]) > 0 {
		// Crossed handshakes (DECISIONS.md, M0, M2 and M3): if both boxes
		// install each other's addresses at the same moment, both send an
		// initiation, both initiations are lost to each other, and
		// WireGuard recovers only after its 5 s RekeyTimeout. That is
		// common right after pairing, when both fetch on the same 2 s
		// rhythm, and after an address change on both sides, when both
		// tunnels go down at the same handshake's 180 s mark and both
		// checks fetch on that rhythm again. So on every install the box
		// with the larger public key lets the other go first, and
		// installs only if no handshake arrived meanwhile. When the
		// smaller key's initiation is dropped by our NAT, it has still
		// opened the partner's NAT for ours, so ours gets through.
		if !sleep(ctx, m.d.timing.FirstInstallYield) {
			return
		}
		if m.pathWorks() {
			return
		}
	}
	if err := m.install(set); err != nil {
		m.d.log.Warn("could not install the friend's addresses", "partner", m.partnerName(), "err", err)
		return
	}
	m.mu.Lock()
	m.installed = set
	m.installedSameNet = sameNet
	m.mu.Unlock()
	m.d.log.Info("installed the friend's addresses", "partner", m.partnerName(), "addresses", set)
	m.d.event(evInstalled, m.id, m.partnerName(), "Trying the friend at %s.", joinAddrs(set, ""))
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
		m.d.log.Warn("could not turn on the keepalive for the friend", "partner", m.partnerName(), "err", err)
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

// maxAddrsPerName caps how many addresses of each family one manual DNS
// name contributes. A name normally has one or two; the cap keeps a name
// with dozens of records from filling the candidate set.
const maxAddrsPerName = 2

// resolveCandidates turns blob candidates into IP addresses. Manual DNS
// names are lowercased and resolved (A and AAAA) by the receiver, each
// time (contracts §5.1), and contribute at most maxAddrsPerName addresses
// per family. Unusable addresses are dropped later, by candidateSet.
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
		n4, n6 := 0, 0
		for _, ip := range ips {
			ip = ip.Unmap()
			n := &n6
			if ip.Is4() {
				n = &n4
			}
			if *n == maxAddrsPerName {
				continue
			}
			*n++
			out = append(out, netip.AddrPortFrom(ip, uint16(port)))
		}
	}
	return out
}

// maxInstalled is the most addresses installed for a partner at once:
// the most a partner may publish (pairing.MaxCandidates). WireGuard sends
// every handshake initiation to each address of an unconfirmed set, so
// this bounds what a partner's blob can make this box send, and where
// (the threat model in docs/protocol.md §8).
const maxInstalled = pairing.MaxCandidates

// candidateSet orders and cleans the addresses to install (contracts
// §13.3).
//
// Order: IPv6 before IPv4 (plan §7.3, "prefer IPv6"), and within its
// family the last confirmed endpoint first. The confirmed endpoint goes
// before everything only if it is IPv6 or the partner offers no IPv6.
// Order matters because WireGuard sends the same initiation to every
// address and keeps the first copy that arrives (later copies are
// replays), so the first working address usually wins; putting an IPv4
// confirmed endpoint first would keep a pair on IPv4 for good once it
// had used IPv4.
//
// Dropped: invalid addresses and port 0; duplicates (after unmapping
// IPv4-mapped IPv6); and every address that is not a plausible remote
// host (peerAddrOK): unspecified, loopback (unless allowLoopback, for
// tests on one host), link-local, multicast, the IPv4 broadcast and
// reserved ranges 0.0.0.0/8 and 240.0.0.0/4, and zoned addresses. The
// partner's blob is not trusted to point this box's handshakes at its
// own services or its LAN's link-local neighbours. Private (RFC 1918),
// shared (RFC 6598) and unique-local addresses are kept: labs and
// manual LAN endpoints need them. At most maxInstalled are kept.
func candidateSet(confirmed netip.AddrPort, addrs []netip.AddrPort, allowLoopback bool) []netip.AddrPort {
	unmap := func(ap netip.AddrPort) netip.AddrPort { return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()) }
	var v6, v4 []netip.AddrPort
	for _, ap := range addrs {
		ap = unmap(ap)
		if ap.Addr().Is4() {
			v4 = append(v4, ap)
		} else {
			v6 = append(v6, ap)
		}
	}
	confirmed = unmap(confirmed)
	var ordered []netip.AddrPort
	switch {
	case !confirmed.IsValid():
		ordered = slices.Concat(v6, v4)
	case confirmed.Addr().Is6() || len(v6) == 0:
		ordered = slices.Concat([]netip.AddrPort{confirmed}, v6, v4)
	default: // an IPv4 confirmed endpoint, and the partner offers IPv6
		ordered = slices.Concat(v6, []netip.AddrPort{confirmed}, v4)
	}

	var out []netip.AddrPort
	seen := make(map[netip.AddrPort]bool)
	for _, ap := range ordered {
		if !ap.IsValid() || ap.Port() == 0 || !peerAddrOK(ap.Addr(), allowLoopback) || seen[ap] {
			continue
		}
		seen[ap] = true
		out = append(out, ap)
		if len(out) == maxInstalled {
			break
		}
	}
	return out
}

// peerAddrOK reports whether a partner may be reached at a: a unicast
// address that can belong to a remote host (discovery.Usable), or a
// loopback address when allowLoopback is set.
func peerAddrOK(a netip.Addr, allowLoopback bool) bool {
	if allowLoopback && a.IsLoopback() {
		return true
	}
	return discovery.Usable(a)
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
		m.mu.Lock()
		reason := m.liveDown
		m.mu.Unlock()
		if reason == downByVersion {
			// The partner now answers with a control API version this box
			// does not speak (it was replaced by an incompatible bwf). The
			// tunnel works, so the network down-path (refetch, addresses
			// installed again, discovery) would only add rendezvous and
			// handshake traffic: run the connectivity check again, which
			// reports the mismatch and retries it hourly (§18.6), exactly
			// as when the mismatch is found at start.
			m.d.log.Info("the friend answered with an incompatible control API version; checking again", "partner", m.partnerName())
			m.d.event(evDisconnected, m.id, m.partnerName(), "The friend answered with an incompatible control API version; the servers cannot talk until one is updated.")
			m.persistLastSeen()
			m.mu.Lock()
			m.helloOK = false
			m.checking = true
			m.mu.Unlock()
			continue
		}
		m.d.log.Info("the tunnel to the friend is down; reconnecting", "partner", m.partnerName())
		switch reason {
		case downByLiveness:
			m.d.event(evDisconnected, m.id, m.partnerName(), "No answer from the friend to %d liveness checks in a row: the tunnel is down; reconnecting.", m.d.timing.LivenessMisses)
		default:
			m.d.event(evDisconnected, m.id, m.partnerName(), "No handshake for %d seconds: the tunnel is down; reconnecting.", int(m.d.upWindow()/time.Second))
		}
		m.persistLastSeen()
		m.mu.Lock()
		m.helloOK = false
		m.checking = true
		m.installed = nil // install the partner's addresses again
		m.mu.Unlock()
		select {
		case m.refetch <- struct{}{}:
		default:
		}
		// Our own address may be what changed: probe the echo now, and
		// republish if it did (plan §7.3).
		m.d.kickDiscovery()
	}
}

// runCheck says hello every 5 s until it succeeds. The TCP connection
// attempt is what makes WireGuard start a handshake. After ConnectCheck
// without success it records the diagnosis as the last error and keeps
// trying every 30 s, refreshing the diagnosis each time (the network
// checks go on meanwhile). A control API version mismatch is retried
// hourly.
//
// While the tunnel is down, handshakes keep going without this loop too:
// once an address is installed the peer's persistent keepalive is on, and
// wireguard-go re-arms that timer whenever it sends an initiation, so a
// keepalive (and with it a new initiation) goes out at least every 25 s
// even after its own retries gave up.
func (m *manager) runCheck(ctx context.Context) {
	t := m.d.timing
	start := time.Now()
	gaveUp := false
	m.setChecking(true)
	defer m.setChecking(false)
	defer m.setFirstCheckDone()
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
		wait := t.HelloInterval
		var ve *control.VersionError
		switch {
		case errors.As(err, &ve):
			m.setChecking(false)
			m.setFirstCheckDone()
			m.setLastError(err.Error())
			if m.setVersionError(err.Error()) {
				// Once per run and message (contracts §18.6), not hourly.
				m.d.log.Error("cannot talk to the friend", "partner", m.partnerName(), "err", err)
				m.d.event(evVersion, m.id, m.partnerName(), "%v.", err)
			}
			wait = versionRetryInterval
		case time.Since(start) >= t.ConnectCheck:
			m.setChecking(false)
			m.setFirstCheckDone()
			msg := m.notConnectedMessage()
			m.setLastError(msg)
			if !gaveUp {
				gaveUp = true
				m.d.log.Warn("could not connect to the friend; will keep trying", "partner", m.partnerName(), "last_attempt", err)
				m.d.event(evNotConnected, m.id, m.partnerName(), "%s", msg)
			}
			wait = t.HelloRetry
		case errors.Is(err, errNoAddress):
			// Checked after the timeout above, so that a partner whose
			// address never arrives is still reported after ConnectCheck.
			wait = noAddressPoll
		default:
			m.d.log.Debug("hello to the friend failed; retrying", "partner", m.partnerName(), "err", err)
		}
		if !sleep(ctx, wait) {
			return
		}
	}
}

// errNoAddress means WireGuard knows no address for the partner yet.
var errNoAddress = errors.New("no address known for the friend yet")

// hello makes one control API hello attempt and records a success.
func (m *manager) hello(ctx context.Context) error {
	hctx, cancel := context.WithTimeout(ctx, m.d.timing.HelloAttemptTimeout)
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
		m.mu.Lock()
		m.partnerSoftware = resp.Software // the copy onHello compares with
		m.mu.Unlock()
		if !changed {
			return errNoChange
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		return fmt.Errorf("record the hello: %w", err)
	}

	m.recordReply(resp.ControlVersion)
	m.mu.Lock()
	m.liveDown = "" // the tunnel works again (liveness.go)
	m.versionErr = ""
	m.mu.Unlock()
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
		m.d.log.Info("connected to the friend", "partner", m.partnerName(),
			"endpoint", st.Endpoint, "partner_software", resp.Software, "control_version", resp.ControlVersion)
		if st.Endpoint.IsValid() {
			m.d.event(evConnected, m.id, m.partnerName(), "Connected; the friend is at %s.", st.Endpoint)
		} else {
			m.d.event(evConnected, m.id, m.partnerName(), "Connected.")
		}
	}
	return nil
}

// waitTunnelDown returns when the tunnel goes down (no handshake within
// TunnelUpWindow) or ctx ends. While the tunnel is up it remembers the
// partner's endpoint, which heads its address family in the next install
// (candidateSet).
//
// It looks first after UpPoll, never at once: the check that just ended
// with a successful hello is proof enough that the tunnel is up now. So
// whatever the up test says, checkLoop cannot go round faster than once
// per UpPoll (a guard against tight loops; the handshake tracker already
// makes the test immune to clock steps).
//
// The liveness ping (liveness.go) wakes it at once when it declares the
// tunnel down, or when the partner answered with a version mismatch (then
// it returns although the tunnel is up: the check must run again).
func (m *manager) waitTunnelDown(ctx context.Context) {
	for {
		t := time.NewTimer(m.d.timing.UpPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-m.liveDownCh:
			t.Stop()
		}
		m.mu.Lock()
		recheck := m.liveDown == downByVersion
		m.mu.Unlock()
		if recheck {
			return
		}
		up, st := m.tunnelUp()
		if !up {
			return
		}
		if st.Endpoint.IsValid() {
			m.mu.Lock()
			m.confirmed = st.Endpoint
			m.mu.Unlock()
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

// setFirstCheckDone records that the first connectivity check has
// connected or given up.
func (m *manager) setFirstCheckDone() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.firstCheckDone = true
}

// setVersionError records a control API version mismatch and reports
// whether its message is new (to be logged and recorded as an event).
func (m *manager) setVersionError(msg string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.versionErr == msg {
		return false
	}
	m.versionErr = msg
	return true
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
// connectivity check gives up (plan §7.4, discovery.NotConnected): it
// names the partner, says what both networks look like as far as this
// box knows, and what to do.
func (m *manager) notConnectedMessage() string {
	p, ok := m.d.store.Get().Pairing(m.id)
	if !ok {
		return "The pairing was removed."
	}
	if unconfirmed(p) {
		if p.Kind == state.KindReplace {
			// A replacement box waits for the friend's confirmation
			// (contracts §22.5.3).
			phrase, _ := pairing.VerificationPhrase(m.d.ownPub, p.PartnerPublicKey)
			return fmt.Sprintf("Waiting for %s to confirm the replacement. Read %s these six words: %s.",
				p.Name(), p.Name(), phrase)
		}
		return unconfirmedMessage(p.Name())
	}
	s := m.d.situation()
	m.mu.Lock()
	s.Partner = m.hints
	m.mu.Unlock()
	s.Partner.Name = p.Name()
	return discovery.NotConnected(s)
}

// unconfirmedMessage explains an acceptor pairing that the inviter has not
// completed (contracts §12.3).
func unconfirmedMessage(partner string) string {
	return fmt.Sprintf("%s has not confirmed the pairing yet: it has not picked up this server's reply to the invite. "+
		"If %s's bwfd is stopped, it completes the pairing when it starts again, unless the invite has expired by then. "+
		"If the invite was cancelled or expired, this pairing is removed automatically %d hours after it was made; "+
		"ask %s for a new invite.",
		partner, partner, int(unconfirmedGiveUp/time.Hour), partner)
}
