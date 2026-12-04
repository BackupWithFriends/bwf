package daemon

import (
	"sync"
	"time"
)

// handshakeClock measures how old a peer's last handshake is on this
// process's monotonic clock.
//
// wireguard-go reports the last handshake as Unix seconds and nanoseconds
// (tunnel.PeerStats.LastHandshake), a wall-clock time without a monotonic
// reading. Comparing it with time.Now() goes wrong when the system clock
// is stepped, which is common on boxes without a real-time clock when NTP
// first syncs: a forward step makes a working tunnel look down (and the
// daemon would reinstall, refetch and reprobe in a tight loop until the
// next rekey), a backward step makes a dead tunnel look up for the size of
// the step. WireGuard's own session timers are monotonic and unaffected.
//
// So the reported value is used only as a change key: when it differs
// from the last value seen, a new handshake has happened, and the tracker
// notes when on the monotonic clock. Ages are measured from that note.
//
// A handshake is noticed when the tracker next looks, up to one poll
// interval late. To keep the age exact in the normal case, a new value's
// wall-clock age is trusted when it lies between zero and the time since
// the previous look: the handshake cannot be older than that look, since
// the look still saw the old value. Outside that range (a clock step
// between the handshake and the look) the handshake is taken as happening
// at the look, which errs towards "up" by at most one poll interval.
type handshakeClock struct {
	mu     sync.Mutex
	value  time.Time // last LastHandshake seen; zero for none
	seenAt time.Time // monotonic: when value happened, as far as we know
	lookAt time.Time // monotonic: the previous observe
}

// newHandshakeClock returns a tracker whose first look counts from now:
// a handshake first seen later cannot be older than the tracker.
func newHandshakeClock(now time.Time) *handshakeClock {
	return &handshakeClock{lookAt: now}
}

// observe records the reported last handshake hs, read just after now
// (which must carry a monotonic reading: take time.Now() before reading
// PeerStats), and returns the age of the last handshake. ok is false when
// there has been none.
//
// Several goroutines look (the manager's loops, status requests). A
// reading taken before the latest one already recorded may be older than
// it, so it changes nothing; only the age is computed from it.
func (c *handshakeClock) observe(hs, now time.Time) (age time.Duration, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Before(c.lookAt) {
		if c.seenAt.IsZero() {
			return 0, false
		}
		return max(now.Sub(c.seenAt), 0), true
	}
	prevLook := c.lookAt
	c.lookAt = now
	if hs.IsZero() {
		// No handshake (or the peer was removed and added again).
		c.value, c.seenAt = time.Time{}, time.Time{}
		return 0, false
	}
	// Equal, not After: after a backward clock step a new handshake has an
	// earlier wall-clock time than the previous one.
	if !hs.Equal(c.value) {
		c.value = hs
		c.seenAt = now
		// now has a monotonic reading and hs does not, so this subtraction
		// uses wall-clock times: the reported age.
		wallAge := now.Sub(hs)
		if wallAge >= 0 && wallAge <= now.Sub(prevLook) {
			c.seenAt = now.Add(-wallAge)
		}
	}
	return now.Sub(c.seenAt), true
}
