// Package discovery finds out how this box can be reached (plan §7.2,
// §7.4, contracts §13.4). It asks the rendezvous UDP echo servers which
// public address the WireGuard socket appears as, classifies the local
// network's NAT, and turns the result into plain-language explanations.
//
// Everything here goes through the box's one shared UDP socket
// (tunnel.SharedBind), so the addresses learned are exactly the ones
// WireGuard peers will see.
//
// The package keeps no secrets and logs nothing secret: echo nonces are
// random and single-use, and the addresses involved are the user's own.
package discovery

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/backupwithfriends/bwf/internal/echo"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// MaxOutstanding is the number of probes that may wait for an answer at the
// same time. More are refused with ErrTooManyProbes, which bounds the
// memory the probe handler can be made to look through.
const MaxOutstanding = 64

// ErrTooManyProbes is returned by Probe when MaxOutstanding probes are
// already waiting.
var ErrTooManyProbes = errors.New("discovery: too many probes outstanding")

// retransmitSchedule is when Probe sends its request, measured from the
// start of the probe (contracts §13.4): 0, 250 ms, 750 ms, 1.75 s and
// 3.75 s, so the gaps double. Every send carries the same nonce, so a late
// answer to an early send still counts. A variable only so that tests can
// shorten it.
var retransmitSchedule = []time.Duration{
	0,
	250 * time.Millisecond,
	750 * time.Millisecond,
	1750 * time.Millisecond,
	3750 * time.Millisecond,
}

// sender is the part of tunnel.SharedBind that the Prober uses. Tests use
// their own implementation to inject answers.
type sender interface {
	SendProbe(dst netip.AddrPort, payload []byte) error
	SetProbeHandler(h tunnel.ProbeHandler)
	LocalPort() uint16
}

// Prober sends rendezvous echo requests from the WireGuard socket and
// matches the answers to the requests by nonce and by sender address. It
// must be the only user of SharedBind.SetProbeHandler.
//
// It is safe for concurrent use.
type Prober struct {
	bind sender
	log  *slog.Logger

	mu      sync.Mutex
	closed  bool
	waiters map[[echo.NonceSize]byte]*waiter
	done    chan struct{} // closed by Close
}

// waiter is one outstanding probe.
type waiter struct {
	server netip.AddrPort      // the echo server asked, unmapped; answers must come from here
	ch     chan netip.AddrPort // capacity 1; receives the observed address
}

// NewProber returns a Prober that sends from bind and receives the echo
// answers that bind hands to its probe handler. logger may be nil.
func NewProber(bind *tunnel.SharedBind, logger *slog.Logger) *Prober {
	return newProber(bind, logger)
}

func newProber(bind sender, logger *slog.Logger) *Prober {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	p := &Prober{
		bind:    bind,
		log:     logger,
		waiters: make(map[[echo.NonceSize]byte]*waiter),
		done:    make(chan struct{}),
	}
	bind.SetProbeHandler(p.handle)
	return p
}

// Probe asks the echo server at server (an IP and port; resolve names
// first) which address our shared socket appears as. It sends one request
// at each time in the retransmit schedule (0 to 3.75 s, all with the same
// fresh nonce) and returns the first matching answer, or ctx's error.
// Callers use a timeout of about 5 s.
//
// It fails at once if the request cannot be sent at all (for example
// there is no socket for server's address family), with ErrTooManyProbes
// if MaxOutstanding probes are waiting, and with net.ErrClosed after
// Close.
func (p *Prober) Probe(ctx context.Context, server netip.AddrPort) (netip.AddrPort, error) {
	server = unmap(server)
	if !server.IsValid() || server.Port() == 0 {
		return netip.AddrPort{}, errors.New("discovery: invalid echo server address")
	}
	nonce, err := echo.RandomNonce()
	if err != nil {
		return netip.AddrPort{}, err
	}
	w := &waiter{server: server, ch: make(chan netip.AddrPort, 1)}

	p.mu.Lock()
	switch {
	case p.closed:
		p.mu.Unlock()
		return netip.AddrPort{}, net.ErrClosed
	case len(p.waiters) >= MaxOutstanding:
		p.mu.Unlock()
		return netip.AddrPort{}, ErrTooManyProbes
	}
	p.waiters[nonce] = w
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.waiters, nonce)
		p.mu.Unlock()
	}()

	req := echo.NewRequest(nonce)
	start := time.Now()
	for i, at := range retransmitSchedule {
		if wait := time.Until(start.Add(at)); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case obs := <-w.ch:
				t.Stop()
				return obs, nil
			case <-ctx.Done():
				t.Stop()
				return netip.AddrPort{}, ctx.Err()
			case <-p.done:
				t.Stop()
				return netip.AddrPort{}, net.ErrClosed
			case <-t.C:
			}
		}
		if err := p.bind.SendProbe(server, req); err != nil {
			if i == 0 || errors.Is(err, net.ErrClosed) {
				// The first send failing means this can never work (no
				// socket for this family, no route); later failures may
				// be transient, and earlier sends may still be answered.
				return netip.AddrPort{}, err
			}
			p.log.Debug("echo probe retransmission failed", "server", server, "err", err)
		}
	}
	select {
	case obs := <-w.ch:
		return obs, nil
	case <-ctx.Done():
		return netip.AddrPort{}, ctx.Err()
	case <-p.done:
		return netip.AddrPort{}, net.ErrClosed
	}
}

// handle is the SharedBind probe handler. It runs on a WireGuard receive
// goroutine, so it only parses, looks up and does a non-blocking send.
//
// A box never answers echo requests (it is not an echo server), so it
// cannot be used to reflect traffic at someone else. An answer counts only
// if its nonce is one we are waiting for and it comes from the server that
// nonce was sent to: the nonce is random and unguessable, and the source
// check stops one echo server from answering for another (which would
// break the NAT mapping test).
func (p *Prober) handle(src netip.AddrPort, payload []byte) {
	nonce, observed, err := echo.ParseResponse(payload)
	if err != nil {
		return // a request, garbage or a damaged answer
	}
	src = unmap(src)
	p.mu.Lock()
	w := p.waiters[nonce]
	p.mu.Unlock()
	if w == nil || src != w.server {
		return
	}
	// A socket of one family is always seen as that family. A mismatch
	// means something translated the packet (NAT64), and the answer would
	// not be an address a partner could send to.
	if observed.Addr().Is4() != w.server.Addr().Is4() || observed.Port() == 0 {
		return
	}
	select {
	case w.ch <- observed:
	default: // already answered (a retransmission's answer)
	}
}

// Close detaches the probe handler and makes every waiting Probe return
// net.ErrClosed. Closing twice is not an error.
func (p *Prober) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	p.bind.SetProbeHandler(nil)
	close(p.done)
	return nil
}

// unmap returns ap with an IPv4-mapped IPv6 address turned into IPv4.
func unmap(ap netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}
