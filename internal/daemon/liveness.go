package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/backupwithfriends/bwf/internal/control"
)

// The in-tunnel liveness ping (contracts §18.2; approved by the owner after
// M3 as a departure from plan §7.3).
//
// Plan §7.3 counts a tunnel as up while its last handshake is under 3
// minutes old. Behind ordinary NAT an address change breaks the path
// without WireGuard noticing, so recovery waited for that window to run
// out (about 3.5 minutes, DECISIONS.md M3). While a partner is connected,
// each manager now calls the partner's control API every LivenessInterval;
// LivenessMisses unanswered calls in a row declare the tunnel down at once,
// and the normal down-path (checkLoop) reconnects. The handshake window
// stays as the fallback.

// livenessCounter is the ping's state machine: it counts unanswered pings
// in a row. One slow or lost answer never declares the tunnel down; only
// limit misses in a row do. Any answer resets the count.
type livenessCounter struct {
	limit  int
	misses int
}

// answered records an answer.
func (c *livenessCounter) answered() { c.misses = 0 }

// missed records an unanswered ping and reports whether that makes limit
// in a row, which declares the tunnel down. The count then starts again.
func (c *livenessCounter) missed() bool {
	c.misses++
	if c.misses >= c.limit {
		c.misses = 0
		return true
	}
	return false
}

// Why a liveness run ended.
const (
	downByLiveness = "liveness" // LivenessMisses unanswered pings in a row
	downByVersion  = "version"  // the partner answered with a version mismatch
)

// livenessDeps is what runLiveness needs, so that tests can drive it with
// a fake clock and a scripted ping.
type livenessDeps struct {
	interval, timeout time.Duration
	misses            int
	// now and after are the clock (time.Now and time.After in
	// production).
	now   func() time.Time
	after func(d time.Duration) <-chan time.Time
	// jitter spreads the interval (jitter in production, ±10 %).
	jitter func(d time.Duration) time.Duration
	// connected reports whether the partner is connected now; pings are
	// sent only then.
	connected func() bool
	// ping makes one control call within ctx.
	ping func(ctx context.Context) error
	// reply is called for every answer (err is nil, a *VersionError or a
	// *ResponseError).
	reply func(err error)
	// down is called when the tunnel is declared down; runLiveness then
	// waits for the next connected period.
	down func(reason string)
}

// runLiveness pings while the partner is connected, until ctx ends.
//
// Pings start one interval apart (start to start), whatever each took: a
// ping that times out does not delay the next. So after the path breaks,
// the tunnel is declared down after (misses-1) intervals plus one timeout
// from the first unanswered ping: 2 × 25 s + 10 s = 60 s, plus up to one
// interval until that first ping. With the ±10 % jitter on every wait,
// that is about 55 to 92 s after the path broke.
func runLiveness(ctx context.Context, l livenessDeps) {
	c := livenessCounter{limit: l.misses}
	wait := l.jitter(l.interval)
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.after(wait):
		}
		wait = l.jitter(l.interval)
		if !l.connected() {
			// A new connected period starts with a clean count.
			c.answered()
			continue
		}
		start := l.now()
		pctx, cancel := context.WithTimeout(ctx, l.timeout)
		err := l.ping(pctx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		wait = max(0, wait-l.now().Sub(start))
		if control.Answered(err) {
			c.answered()
			l.reply(err)
			var ve *control.VersionError
			if errors.As(err, &ve) {
				// The tunnel works, but the boxes cannot talk any more
				// (the partner was replaced by an incompatible version):
				// hand over to the connectivity check, which reports it.
				l.down(downByVersion)
			}
			continue
		}
		if c.missed() {
			l.down(downByLiveness)
		}
	}
}

// livenessLoop runs the manager's liveness ping for as long as the
// manager runs.
func (m *manager) livenessLoop(ctx context.Context) {
	runLiveness(ctx, m.livenessDeps())
}

// livenessDeps is the production wiring of runLiveness. The jitter keeps
// many pairings' pings (and those of boxes started together) from running
// in step.
func (m *manager) livenessDeps() livenessDeps {
	t := m.d.timing
	return livenessDeps{
		interval:  t.LivenessInterval,
		timeout:   t.LivenessTimeout,
		misses:    t.LivenessMisses,
		now:       time.Now,
		after:     time.After,
		jitter:    jitter,
		connected: m.connected,
		ping: func(ctx context.Context) error {
			_, err := m.d.control.Hello(ctx, m.addr)
			return err
		},
		reply: func(error) { m.recordReply(0) },
		down:  m.declareDown,
	}
}

// connected reports whether the partner is connected: the tunnel is up
// and a hello succeeded since it came up (Partner.Connection "connected").
func (m *manager) connected() bool {
	up, _ := m.tunnelUp()
	m.mu.Lock()
	defer m.mu.Unlock()
	return up && m.helloOK
}

// declareDown ends the connected state. For downByLiveness (the ping went
// unanswered) it marks the tunnel down: tunnelUp is false from now on
// until the connectivity check's next successful hello, so the forwarder
// answers 503 at once and checkLoop runs the down-path without waiting
// for the handshake window. For downByVersion (the partner answered with
// a version mismatch) the tunnel stays up and checkLoop only runs the
// connectivity check again, which reports the mismatch.
func (m *manager) declareDown(reason string) {
	m.mu.Lock()
	already := m.liveDown != ""
	if reason == downByLiveness && m.liveDown != downByLiveness {
		m.liveDownAt = time.Now()
	}
	m.liveDown = reason
	m.helloOK = false
	m.mu.Unlock()
	if already {
		return
	}
	if reason == downByLiveness {
		m.d.log.Info("the friend did not answer the liveness checks; the tunnel is down",
			"partner", m.partnerName(), "misses", m.d.timing.LivenessMisses)
	}
	select {
	case m.liveDownCh <- struct{}{}:
	default:
	}
}

// pathWorks reports whether WireGuard completed a handshake with the
// partner recently enough to trust the path: within the up window and,
// while the liveness mark is set, after the mark was set. apply uses it,
// not tunnelUp, to decide whether installing addresses would overwrite a
// working endpoint.
//
// Without the liveness mark the two agree. With it, tunnelUp stays false
// until the connectivity check's hello succeeds, so that the forwarder
// keeps refusing (and checkLoop's down-path runs once); but a handshake
// after the mark proves the path works again (usually the one the
// down-path's own install started), and installing a new blob's
// addresses over it would make WireGuard try every candidate again
// (contracts §13.3, and the larger key's FirstInstallYield re-check).
func (m *manager) pathWorks() bool {
	now := time.Now() // before the read: see handshakeClock.observe
	st, err := m.d.tun.PeerStats(m.pub)
	if err != nil {
		return false
	}
	age, ok := m.hs.observe(st.LastHandshake, now)
	if !ok || age >= m.d.upWindow() {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.liveDown == downByLiveness {
		return age < now.Sub(m.liveDownAt)
	}
	return true
}

// recordReply notes an answered control call: when (for the status and
// the "unreachable" alert) and, if version > 0, the agreed control API
// version.
func (m *manager) recordReply(version int) {
	now := m.d.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastReply = now
	if version > 0 {
		m.controlVersion = version
	}
}
