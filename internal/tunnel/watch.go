package tunnel

import (
	"context"
	"net"
	"sync"
	"time"
)

// This file lets the daemon wait for "the partner is reachable", which for
// WireGuard means "a handshake completed".
//
// wireguard-go has no callback for completed handshakes; the only way to
// learn about them from outside the device package is the UAPI "get"
// output (last_handshake_time_*). So a small poller reads it while anybody
// is subscribed, and wakes subscribers whose peer's handshake time moved
// forward. It runs only while there are subscribers and stops at Close.
//
// PeerStats remains the source of truth: a notification only says "look
// again", and several handshakes between two looks give one notification.

// handshakePollInterval is how often the poller reads the device state. A
// UAPI read of a handful of peers is cheap, and the daemon's checks work in
// seconds, so half a second is plenty.
const handshakePollInterval = 500 * time.Millisecond

// handshakeWatcher holds the subscribers of one Tunnel.
type handshakeWatcher struct {
	mu      sync.Mutex
	subs    map[*handshakeSub]struct{}
	running bool          // a poller goroutine is running
	closed  bool          // the tunnel is closed
	done    chan struct{} // closed when the tunnel is closed
}

// handshakeSub is one subscription.
type handshakeSub struct {
	pub  PublicKey
	last time.Time     // last handshake time already reported (or seen at subscription)
	ch   chan struct{} // buffered (1): a pending wake-up is never lost or duplicated
}

func (w *handshakeWatcher) init() {
	w.subs = make(map[*handshakeSub]struct{})
	w.done = make(chan struct{})
}

// close stops the poller and closes every subscriber's channel.
func (w *handshakeWatcher) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	close(w.done)
	for sub := range w.subs {
		close(sub.ch)
	}
	w.subs = nil
}

// NotifyHandshake subscribes to completed handshakes with the peer pub. The
// returned channel receives a value when the peer's LastHandshake moves
// past the value it had when NotifyHandshake was called (or past the last
// notified value). Notifications are coalesced: read PeerStats to see the
// current state. Rekeys (about every two minutes while traffic flows) also
// notify, so "became reachable" is the caller's own up/down bookkeeping:
// for example "was down, and now LastHandshake is within 180 s".
//
// The peer need not be configured yet. If it is removed and added again,
// its next handshake notifies again.
//
// Call stop when done; it is safe to call more than once. The channel is
// closed when the tunnel is closed, so a receive on it never blocks forever.
// The tunnel never blocks on a slow subscriber.
func (t *Tunnel) NotifyHandshake(pub PublicKey) (ch <-chan struct{}, stop func()) {
	sub := &handshakeSub{pub: pub, ch: make(chan struct{}, 1)}
	if s, err := t.PeerStats(pub); err == nil {
		sub.last = s.LastHandshake
	}

	w := &t.watch
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		close(sub.ch)
		return sub.ch, func() {}
	}
	w.subs[sub] = struct{}{}
	if !w.running {
		w.running = true
		go t.pollHandshakes()
	}
	stop = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.subs, sub) // a no-op after close, when subs is nil
	}
	return sub.ch, stop
}

// pollHandshakes is the poller goroutine. It exits at Close or when the
// last subscriber has stopped.
func (t *Tunnel) pollHandshakes() {
	w := &t.watch
	ticker := time.NewTicker(handshakePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-w.done:
			return
		case <-ticker.C:
		}

		// Read the device without holding w.mu.
		peers, err := t.allPeers()

		w.mu.Lock()
		if w.closed || len(w.subs) == 0 {
			w.running = false
			w.mu.Unlock()
			return
		}
		if err == nil {
			for sub := range w.subs {
				p, ok := peers[sub.pub]
				if !ok {
					// Forget a removed peer, so that its next
					// handshake after being re-added notifies.
					sub.last = time.Time{}
					continue
				}
				if p.stats.LastHandshake.After(sub.last) {
					sub.last = p.stats.LastHandshake
					select {
					case sub.ch <- struct{}{}:
					default: // a wake-up is already pending
					}
				}
			}
		}
		w.mu.Unlock()
	}
}

// WaitHandshake blocks until the peer pub has completed a handshake later
// than after, and returns its stats at that point. Pass the time just before
// the action that should lead to a handshake (for example SetPeerCandidates),
// or the zero time to accept any handshake so far.
//
// It returns ErrUnknownPeer if the peer is not (or no longer) configured,
// ctx's error if ctx ends first, and net.ErrClosed if the tunnel is closed.
func (t *Tunnel) WaitHandshake(ctx context.Context, pub PublicKey, after time.Time) (PeerStats, error) {
	ch, stop := t.NotifyHandshake(pub)
	defer stop()
	for {
		// Check the state first: the handshake may already have happened.
		s, err := t.PeerStats(pub)
		if err != nil {
			return PeerStats{}, err
		}
		if s.LastHandshake.After(after) {
			return s, nil
		}
		select {
		case <-ctx.Done():
			return PeerStats{}, ctx.Err()
		case _, ok := <-ch:
			if !ok {
				return PeerStats{}, net.ErrClosed
			}
		}
	}
}
