package daemon

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/backupwithfriends/bwf/internal/discovery"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
)

// Network discovery in the daemon (plan §7.2 to §7.4, contracts §13.3).
//
// One loop per daemon asks the configured rendezvous's UDP echo, from the
// WireGuard socket, which addresses this box appears as, and classifies
// the NAT. Its results feed every pairing: the observed addresses go into
// each endpoint blob (localCandidates), and the classification into the
// "not connected" explanations and bwf diagnose.
//
// Schedule: at startup; every ProbeDown (25 s) while any partner's tunnel
// is down, which also keeps the shared socket's NAT mapping alive; every
// ProbeUp (30 min) otherwise, or ProbeFailed (5 min) after a round that
// got no echo answer; and at once when a pairing starts, a tunnel goes
// down, or the rendezvous setting changes (kickDiscovery). When the
// observed addresses change, every pairing republishes its blob.
//
// The rendezvous used is the effective one at the start of each round
// (Daemon.rendezvous: the --rendezvous flag, else the state setting), so
// "bwf settings --rendezvous" takes effect for discovery at once, as it
// does for status, diagnose and new invites. Existing pairings keep
// publishing at the rendezvous stored with them (contracts §12.5).

// netState is the daemon's view of its own network. Guarded by its mutex.
type netState struct {
	mu sync.Mutex
	// report is the latest classification; zero At until the first one.
	report discovery.Report
	// servers are the echo addresses in use, when they were found, and
	// for which rendezvous (rendezvous.Address.String()). A cache entry
	// for another rendezvous is never used.
	servers    discovery.EchoServers
	serversAt  time.Time
	serversFor string
	// rvErr says why the rendezvous rvAddr could not be used for discovery
	// the last time it was tried; "" when it worked. rvAddr is "" until
	// the first try.
	rvErr  string
	rvAddr string
	// info is the rendezvous's latest /v1/info answer, and infoErr the
	// error of the latest attempt to get it ("" if it worked).
	info    rendezvous.Info
	infoErr string
	// published are the observed addresses this box currently publishes.
	published []netip.AddrPort
	// answered is set once an echo has answered in this run; until then
	// published is empty for lack of information, not because this box
	// has no public address (see manager.publish).
	answered bool

	kick      chan struct{} // capacity 1: "probe now"
	firstOnce sync.Once
	firstDone chan struct{} // closed after the first discovery attempt
}

func newNetState() *netState {
	return &netState{kick: make(chan struct{}, 1), firstDone: make(chan struct{})}
}

// kickDiscovery asks the discovery loop to probe now.
func (d *Daemon) kickDiscovery() {
	select {
	case d.net.kick <- struct{}{}:
	default:
	}
}

// discoveryLoop runs until ctx ends. It replaces M2's rendezvous check
// loop: it also fetches /v1/info, and logs when the rendezvous becomes
// usable or stops being usable.
func (d *Daemon) discoveryLoop(ctx context.Context) {
	for {
		ok := false
		if addr, _, err := d.rendezvous(); err != nil {
			// Not possible: New and the settings API validate the address.
			d.log.Error("invalid meeting point address; address discovery is paused", "err", err)
		} else {
			ok = d.discoverOnce(ctx, addr, false)
		}
		if ctx.Err() != nil {
			return
		}
		wait := d.timing.ProbeUp
		switch {
		case d.anyPartnerDown():
			wait = d.timing.ProbeDown
		case !ok:
			wait = d.timing.ProbeFailed
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-d.net.kick:
			t.Stop()
		}
	}
}

// discoverOnce finds the echo servers if needed (or if refresh is set),
// classifies the network, and publishes changes. Problems are recorded in
// netState.rvErr. It reports whether an echo answered.
func (d *Daemon) discoverOnce(ctx context.Context, addr rendezvous.Address, refresh bool) bool {
	defer d.net.firstOnce.Do(func() { close(d.net.firstDone) })

	servers, err := d.echoServers(ctx, addr, refresh)
	if err != nil {
		if ctx.Err() == nil {
			d.setRendezvousErr(addr, err)
		}
		return false
	}
	r := discovery.Classify(ctx, d.prober, servers)
	if ctx.Err() != nil {
		return false
	}
	answered := r.IPv4.Available || r.IPv6.Available
	if !answered {
		// No echo answered: ask /v1/info and DNS again next round, in
		// case the rendezvous moved or changed its echo ports.
		d.net.mu.Lock()
		d.net.serversAt = time.Time{}
		d.net.mu.Unlock()
	}
	d.setRendezvousErr(addr, nil)
	d.setReport(r)
	return answered
}

// echoServers returns the cached echo addresses, or fetches /v1/info and
// resolves the rendezvous host when there are none for addr, when they are
// older than ProbeUp, or when refresh is set.
func (d *Daemon) echoServers(ctx context.Context, addr rendezvous.Address, refresh bool) (discovery.EchoServers, error) {
	d.net.mu.Lock()
	servers, at, forAddr := d.net.servers, d.net.serversAt, d.net.serversFor
	d.net.mu.Unlock()
	if !refresh && forAddr == addr.String() && !at.IsZero() && time.Since(at) < d.timing.ProbeUp {
		return servers, nil
	}
	ictx, cancel := context.WithTimeout(ctx, infoTimeout)
	info, err := d.client(addr).Info(ictx)
	cancel()
	if err == nil {
		err = info.CheckVersion(addr.HostPort())
	}
	d.net.mu.Lock()
	if err != nil {
		d.net.infoErr = err.Error()
	} else {
		d.net.info, d.net.infoErr = info, ""
	}
	d.net.mu.Unlock()
	if err != nil {
		return discovery.EchoServers{}, err
	}
	rctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	servers, err = discovery.ResolveEchoServers(rctx, addr.Host, info.EchoPorts)
	cancel()
	if err != nil {
		return discovery.EchoServers{}, err
	}
	d.net.mu.Lock()
	d.net.servers, d.net.serversAt, d.net.serversFor = servers, time.Now(), addr.String()
	d.net.mu.Unlock()
	return servers, nil
}

// infoTimeout bounds the /v1/info request of a discovery round.
var infoTimeout = 10 * time.Second

// setRendezvousErr records whether the rendezvous could be used, and logs
// and records an event when that changes.
func (d *Daemon) setRendezvousErr(addr rendezvous.Address, err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	d.net.mu.Lock()
	old := d.net.rvErr
	// The first result for this rendezvous (at start, or after the setting
	// changed) is always logged.
	first := d.net.rvAddr != addr.String()
	d.net.rvAddr = addr.String()
	d.net.rvErr = msg
	if err != nil {
		// Forget the echo servers, so that the next round asks /v1/info
		// again (the ports or the address may have changed).
		d.net.serversAt = time.Time{}
	}
	d.net.mu.Unlock()
	switch {
	case err != nil && (msg != old || first):
		d.log.Warn("cannot use the meeting point for address discovery; will retry", "rendezvous", addr.String(), "err", err)
		d.event(evRendezvous, "", "", "The meeting point %s cannot be used: %s.", addr.HostPort(), msg)
	case err == nil && (old != "" || first):
		d.log.Info("meeting point reachable", "rendezvous", addr.String())
		d.event(evRendezvous, "", "", "The meeting point %s is reachable.", addr.HostPort())
	}
}

// setReport stores a classification. If the observed addresses changed,
// every pairing republishes its blob. A round in which no echo port
// answered at all keeps the addresses published before: that is most
// likely a passing problem (and if the box is offline, publishing fails
// anyway), while publishing an empty list would make partners forget
// where we are.
func (d *Daemon) setReport(r discovery.Report) {
	obs := r.ObservedCandidates()
	if d.cfg.hooks.publishLoopback {
		obs = r.AllObserved()
	}
	anyAnswer := r.IPv4.Available || r.IPv6.Available

	d.net.mu.Lock()
	oldDesc := d.net.report.Describe()
	firstReport := d.net.report.At.IsZero()
	d.net.report = r
	changed := anyAnswer && !slices.Equal(obs, d.net.published)
	if changed {
		d.net.published = obs
	}
	if anyAnswer {
		d.net.answered = true
	}
	d.net.mu.Unlock()

	if desc := r.Describe(); desc != oldDesc || firstReport {
		d.log.Info("network checked", "network", desc,
			"ipv4_mapping", r.IPv4.Mapping, "ipv6", r.HasIPv6(), "observed", r.AllObserved())
		d.event(evNetwork, "", "", "Your network: %s.", desc)
	}
	if changed {
		d.log.Info("this server's public addresses changed; republishing", "observed", obs)
		d.event(evAddress, "", "", "This server now appears as %s.", joinAddrs(obs, "nothing usable"))
		d.republishAll()
	}
}

// netSnapshot returns the latest report, the rendezvous error and the
// observed addresses currently published.
func (d *Daemon) netSnapshot() (discovery.Report, string, []netip.AddrPort) {
	d.net.mu.Lock()
	defer d.net.mu.Unlock()
	return d.net.report, d.net.rvErr, slices.Clone(d.net.published)
}

// discoveryAnswered reports whether an echo has answered in this run, so
// that the published observed addresses are this run's findings.
func (d *Daemon) discoveryAnswered() bool {
	d.net.mu.Lock()
	defer d.net.mu.Unlock()
	return d.net.answered
}

// waitFirstDiscovery waits until the first discovery attempt finished, at
// most max. It reports false if ctx ended.
func (d *Daemon) waitFirstDiscovery(ctx context.Context, max time.Duration) bool {
	t := time.NewTimer(max)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-d.net.firstDone:
	case <-t.C:
	}
	return true
}

// anyPartnerDown reports whether any pairing's tunnel is down (or still
// being checked), which is when the echo is probed every ProbeDown.
func (d *Daemon) anyPartnerDown() bool {
	d.mu.Lock()
	ms := make([]*manager, 0, len(d.managers))
	for _, m := range d.managers {
		ms = append(ms, m)
	}
	d.mu.Unlock()
	for _, m := range ms {
		if up, _ := m.tunnelUp(); !up || m.isChecking() {
			return true
		}
	}
	return false
}

// situation collects what discovery.NotConnected and discovery.Summary
// need, except the partner.
func (d *Daemon) situation() discovery.Situation {
	r, rvErr, _ := d.netSnapshot()
	st := d.store.Get()
	return discovery.Situation{
		Local:          r,
		RendezvousErr:  rvErr,
		ManualEndpoint: st.Settings.ManualEndpoint,
		UDPPort:        d.tun.LocalPort(),
	}
}

// joinAddrs prints addresses for messages.
func joinAddrs(list []netip.AddrPort, empty string) string {
	if len(list) == 0 {
		return empty
	}
	s := make([]string, len(list))
	for i, a := range list {
		s[i] = a.String()
	}
	return strings.Join(s, ", ")
}
