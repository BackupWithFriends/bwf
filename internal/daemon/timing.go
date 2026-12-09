package daemon

import (
	"errors"
	"math/rand/v2"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/scrub"
)

// MaxEnrolCode is a device code's longest life and its default: the
// rendezvous mailbox's life, which is never extended (contracts §29).
const MaxEnrolCode = localapi.MaxCodeLife

// Timing holds the daemon's connection schedule (plan §6.3, §7.3,
// contracts §12.5 and §13.3). DefaultTiming is the production schedule.
// FastTiming shrinks the daemon's own intervals for the network
// simulation and VM tests (bwfd reads BWF_TEST_FAST_TIMERS=1).
//
// Nothing here changes WireGuard's own timers, and the schedule keeps
// clear of them: a live tunnel's last handshake is up to about 145 s old
// (wireguard-go rekeys 120 s after a handshake, on the next 25 s
// keepalive), so TunnelUpWindow (180 s) is a constant, not part of
// Timing; and waits tuned to wireguard-go's 5 s RekeyTimeout (the hello
// interval and attempt timeout, the first-install yield) keep their
// values in FastTiming.
type Timing struct {
	// ConnectCheck is how long a new or restarted pairing, or a tunnel that
	// went down, tries before it shows "not connected" (plan §6.3).
	ConnectCheck time.Duration
	// HelloInterval is the pause between hello attempts during the
	// connectivity check; each attempt's TCP connection makes WireGuard
	// send a handshake initiation.
	HelloInterval time.Duration
	// HelloRetry is the pause between hello attempts after the check gave
	// up. Together with the persistent keepalive it keeps handshakes going
	// while the tunnel is down.
	HelloRetry time.Duration
	// HelloAttemptTimeout bounds one hello.
	HelloAttemptTimeout time.Duration
	// Publish is how often each pairing republishes its endpoint blob
	// (plan §7.3), besides publishing whenever its candidates change.
	Publish time.Duration
	// PublishRetry is the pause after a failed publish.
	PublishRetry time.Duration
	// FirstPublishWait bounds how long a pairing's first publish waits for
	// the first network classification, so that the first blob already
	// carries the observed addresses.
	FirstPublishWait time.Duration
	// FetchChecking is the partner-blob fetch interval during the
	// connectivity check (it ends ConnectCheck after the tunnel went down).
	FetchChecking time.Duration
	// FetchDown is the fetch interval while the tunnel is down (plan §7.3:
	// 30 s), and FetchLongDown the interval once it has been down for
	// LongDownAfter (5 min after an hour).
	FetchDown     time.Duration
	FetchLongDown time.Duration
	LongDownAfter time.Duration
	// FetchUp is the fetch interval while the tunnel is up; it installs
	// nothing and only keeps the stored partner counter current
	// (contracts §5.3).
	FetchUp time.Duration
	// UpPoll is how often a manager looks at the tunnel while it is up.
	UpPoll time.Duration
	// ProbeDown is how often the rendezvous echo is probed while any
	// partner's tunnel is down (plan §7.3: every 25 s, which also keeps
	// the NAT mapping of the shared socket alive), and ProbeUp how often
	// otherwise (contracts §11.2: every 30 minutes).
	ProbeDown time.Duration
	ProbeUp   time.Duration
	// ProbeFailed caps the wait after a round in which the rendezvous
	// could not be used or no echo answered, when ProbeUp would otherwise
	// apply (M2 retried the rendezvous check every 5 minutes).
	ProbeFailed time.Duration
	// FirstInstallYield: when installing a partner's addresses, the box
	// with the larger public key waits this long first, so that the two
	// boxes' handshake initiations do not cross (DECISIONS.md, M0/M2).
	// Keep it at half of FetchChecking: right after pairing both boxes
	// fetch in step, and the yield must put the larger key's install
	// between two of the smaller key's fetches, not on one of them.
	FirstInstallYield time.Duration

	// Liveness ping (contracts §18.2, approved after M3): while a partner
	// is connected, its control API is called every LivenessInterval
	// (with jitter), each call bounded by LivenessTimeout; LivenessMisses
	// unanswered calls in a row declare the tunnel down. FastTiming keeps
	// the production values, so that the network simulation and the VM
	// lab measure the production recovery time.
	LivenessInterval time.Duration
	LivenessTimeout  time.Duration
	LivenessMisses   int

	// StatusPoll is how often the partner's GET /v1/status is fetched
	// while connected (also right after connecting), and StatusStale the
	// age after which the cached report is shown as stale (contracts
	// §18.3).
	StatusPoll  time.Duration
	StatusStale time.Duration

	// AlertCheck is how often the alert conditions are evaluated;
	// AlertRetry is the first wait after a failed delivery, doubling up to
	// AlertRetryMax (contracts §18.5).
	AlertCheck    time.Duration
	AlertRetry    time.Duration
	AlertRetryMax time.Duration

	// M5b slice 2 (contracts §19.10, §19.11; test hooks, §19.14).
	//
	// MirrorInterval is how often each set's copy on each friend gets a
	// round without another reason (rounds also follow every local
	// backup and prune, and a connect). A failed round is retried after
	// MirrorRetry, doubling up to MirrorRetryMax.
	MirrorInterval time.Duration
	MirrorRetry    time.Duration
	MirrorRetryMax time.Duration
	// ScrubInterval is the shortest time between two scrub passes over a
	// partner's area on this box; ScrubRate the box-wide scrub read rate
	// in bytes per second.
	ScrubInterval time.Duration
	ScrubRate     int64
	// The delete hold (contracts §21.13): HoldDay is one "day" of a hold
	// setting (tests shrink it); HoldPurge the interval of the purge
	// passes; HoldBurstWindow the burst alert's window; HoldPushRetry the
	// first retry of a failed push of this box's hold wishes (doubling up
	// to StatusPoll).
	HoldDay         time.Duration
	HoldPurge       time.Duration
	HoldBurstWindow time.Duration
	HoldPushRetry   time.Duration
	// HoldBurstWeekWindow is the burst alert's second window (contracts
	// §23.3.4, §23.14): 7 days, also in FastTiming.
	HoldBurstWeekWindow time.Duration
	// The lifecycle (contracts §22.14): ReplaceConfirm is how long a
	// replace candidate waits for the friend's confirmation; UnpairRetry
	// the first retry of a failed unpair, cancel or identity push
	// (doubling up to StatusPoll).
	ReplaceConfirm time.Duration
	UnpairRetry    time.Duration

	// Devices (contracts §24.18).
	// Device codes (contracts §29): EnrolCode is a code's default life
	// (10 minutes to MaxEnrolCode with expires_seconds); EnrolPost how
	// long a device keeps trying to post its answer (confirm_needed);
	// EnrolWait how long a device waits for its box after its answer
	// (waiting_box), longer than MaxEnrolCode: a box that was offline may
	// read the answer until the code expires.
	EnrolCode             time.Duration
	EnrolPost             time.Duration
	EnrolWait             time.Duration
	NetWatch              time.Duration // the device's net watch tick
	WakeGap               time.Duration // the wake rule (§24.5.5)
	EventHelloTimeout     time.Duration // the hello after a network event
	EventFastWindow       time.Duration // fast fetches after an event
	LocalAddrWatch        time.Duration // the box re-reads its local candidates
	DeviceFetchDown       time.Duration // the box fetches a device's slot
	DeviceFetchLongDown   time.Duration // the same, after LongDownAfter
	DeviceKeepaliveWindow time.Duration // the box's keepalive after a newer blob
	SessionLease          time.Duration // a session's lease
	SessionRenew          time.Duration // the device renews
	DeviceRunRetry        time.Duration // a failed run's retry
	DeviceSnapshotLag     time.Duration // §24.10 step 4
	DeviceClockSkew       time.Duration // §24.10 step 4
	// DeviceConfirmPoll: how often a device that waits for its owner's
	// confirmation asks the box again (contracts §29.12).
	DeviceConfirmPoll time.Duration
}

// DefaultTiming is the production schedule.
func DefaultTiming() Timing {
	return Timing{
		ConnectCheck:        ConnectCheckTimeout,
		HelloInterval:       5 * time.Second,
		HelloRetry:          30 * time.Second,
		HelloAttemptTimeout: 10 * time.Second,
		Publish:             PublishInterval,
		PublishRetry:        30 * time.Second,
		FirstPublishWait:    6 * time.Second,
		FetchChecking:       2 * time.Second,
		FetchDown:           30 * time.Second,
		FetchLongDown:       5 * time.Minute,
		LongDownAfter:       time.Hour,
		FetchUp:             PublishInterval,
		UpPoll:              5 * time.Second,
		ProbeDown:           25 * time.Second,
		ProbeUp:             30 * time.Minute,
		ProbeFailed:         5 * time.Minute,
		FirstInstallYield:   time.Second,
		LivenessInterval:    25 * time.Second,
		LivenessTimeout:     10 * time.Second,
		LivenessMisses:      3,
		StatusPoll:          5 * time.Minute,
		StatusStale:         15 * time.Minute,
		AlertCheck:          time.Minute,
		AlertRetry:          30 * time.Second,
		AlertRetryMax:       time.Hour,
		MirrorInterval:      time.Hour,
		MirrorRetry:         30 * time.Second,
		MirrorRetryMax:      time.Hour,
		ScrubInterval:       scrub.DefaultInterval,
		ScrubRate:           scrub.DefaultRate,
		HoldDay:             24 * time.Hour,
		HoldPurge:           time.Hour,
		HoldBurstWindow:     24 * time.Hour,
		HoldPushRetry:       30 * time.Second,
		HoldBurstWeekWindow: 7 * 24 * time.Hour,
		ReplaceConfirm:      24 * time.Hour,
		UnpairRetry:         30 * time.Second,

		EnrolCode:             MaxEnrolCode,
		EnrolPost:             time.Hour,
		EnrolWait:             MaxEnrolCode + time.Hour + 10*time.Minute,
		NetWatch:              5 * time.Second,
		WakeGap:               10 * time.Second,
		EventHelloTimeout:     3 * time.Second,
		EventFastWindow:       2 * time.Minute,
		LocalAddrWatch:        60 * time.Second,
		DeviceFetchDown:       30 * time.Second,
		DeviceFetchLongDown:   60 * time.Second,
		DeviceKeepaliveWindow: 10 * time.Minute,
		SessionLease:          10 * time.Minute,
		DeviceConfirmPoll:     time.Minute,
		SessionRenew:          2 * time.Minute,
		DeviceRunRetry:        30 * time.Minute,
		DeviceSnapshotLag:     24 * time.Hour,
		DeviceClockSkew:       10 * time.Minute,
	}
}

// FastTiming is DefaultTiming with the daemon's own intervals about ten
// times shorter, for tests that run real daemons (network simulation, VM
// lab). The connectivity check is 15 s rather than 9 s so that it still
// spans two WireGuard handshake retries (5 s each) plus a crossed-handshake
// stall. Intervals tied to WireGuard's timers keep their values (see
// Timing), and so do FetchChecking and FirstInstallYield, whose 2:1 ratio
// keeps the two boxes' first installs apart (measured: with a 1 s fetch
// and a 1 s yield, half of the loopback pairings crossed and stalled 5 s).
func FastTiming() Timing {
	t := DefaultTiming()
	t.ConnectCheck = 15 * time.Second
	t.HelloRetry = 5 * time.Second
	t.Publish = time.Minute
	t.PublishRetry = 3 * time.Second
	t.FetchDown = 3 * time.Second
	t.FetchLongDown = 30 * time.Second
	t.LongDownAfter = 6 * time.Minute
	t.FetchUp = time.Minute
	t.UpPoll = time.Second
	t.ProbeDown = 2500 * time.Millisecond
	t.ProbeUp = 3 * time.Minute
	t.ProbeFailed = 30 * time.Second
	// The liveness values stay at production (see Timing).
	t.StatusPoll = time.Minute
	t.StatusStale = 3 * time.Minute
	t.AlertCheck = 5 * time.Second
	t.AlertRetry = 3 * time.Second
	t.AlertRetryMax = time.Minute
	t.MirrorInterval = time.Minute
	t.MirrorRetry = 3 * time.Second
	t.MirrorRetryMax = time.Minute
	t.ScrubInterval = time.Minute
	t.HoldPurge = time.Minute
	t.HoldPushRetry = 3 * time.Second
	t.UnpairRetry = 3 * time.Second
	// Devices (contracts §24.18, the fast column).
	t.NetWatch = time.Second
	t.EventFastWindow = 30 * time.Second
	t.LocalAddrWatch = 5 * time.Second
	t.DeviceFetchDown = 3 * time.Second
	t.DeviceFetchLongDown = 6 * time.Second
	t.DeviceKeepaliveWindow = time.Minute
	t.SessionLease = time.Minute
	t.DeviceConfirmPoll = 2 * time.Second
	t.SessionRenew = 10 * time.Second
	t.DeviceRunRetry = time.Minute
	return t
}

// withDefaults fills zero fields from DefaultTiming, so that a caller may
// set only the fields it cares about.
func (t Timing) withDefaults() Timing {
	d := DefaultTiming()
	fill := func(v *time.Duration, def time.Duration) {
		if *v <= 0 {
			*v = def
		}
	}
	fill(&t.ConnectCheck, d.ConnectCheck)
	fill(&t.HelloInterval, d.HelloInterval)
	fill(&t.HelloRetry, d.HelloRetry)
	fill(&t.HelloAttemptTimeout, d.HelloAttemptTimeout)
	fill(&t.Publish, d.Publish)
	fill(&t.PublishRetry, d.PublishRetry)
	fill(&t.FirstPublishWait, d.FirstPublishWait)
	fill(&t.FetchChecking, d.FetchChecking)
	fill(&t.FetchDown, d.FetchDown)
	fill(&t.FetchLongDown, d.FetchLongDown)
	fill(&t.LongDownAfter, d.LongDownAfter)
	fill(&t.FetchUp, d.FetchUp)
	fill(&t.UpPoll, d.UpPoll)
	fill(&t.ProbeDown, d.ProbeDown)
	fill(&t.ProbeUp, d.ProbeUp)
	fill(&t.ProbeFailed, d.ProbeFailed)
	fill(&t.FirstInstallYield, d.FirstInstallYield)
	fill(&t.LivenessInterval, d.LivenessInterval)
	fill(&t.LivenessTimeout, d.LivenessTimeout)
	if t.LivenessMisses <= 0 {
		t.LivenessMisses = d.LivenessMisses
	}
	fill(&t.StatusPoll, d.StatusPoll)
	fill(&t.StatusStale, d.StatusStale)
	fill(&t.AlertCheck, d.AlertCheck)
	fill(&t.AlertRetry, d.AlertRetry)
	fill(&t.AlertRetryMax, d.AlertRetryMax)
	fill(&t.MirrorInterval, d.MirrorInterval)
	fill(&t.MirrorRetry, d.MirrorRetry)
	fill(&t.MirrorRetryMax, d.MirrorRetryMax)
	fill(&t.ScrubInterval, d.ScrubInterval)
	if t.ScrubRate <= 0 {
		t.ScrubRate = d.ScrubRate
	}
	fill(&t.HoldDay, d.HoldDay)
	fill(&t.HoldPurge, d.HoldPurge)
	fill(&t.HoldBurstWindow, d.HoldBurstWindow)
	fill(&t.HoldPushRetry, d.HoldPushRetry)
	fill(&t.HoldBurstWeekWindow, d.HoldBurstWeekWindow)
	fill(&t.ReplaceConfirm, d.ReplaceConfirm)
	fill(&t.UnpairRetry, d.UnpairRetry)
	fill(&t.EnrolCode, d.EnrolCode)
	fill(&t.EnrolPost, d.EnrolPost)
	fill(&t.EnrolWait, d.EnrolWait)
	fill(&t.NetWatch, d.NetWatch)
	fill(&t.WakeGap, d.WakeGap)
	fill(&t.EventHelloTimeout, d.EventHelloTimeout)
	fill(&t.EventFastWindow, d.EventFastWindow)
	fill(&t.LocalAddrWatch, d.LocalAddrWatch)
	fill(&t.DeviceFetchDown, d.DeviceFetchDown)
	fill(&t.DeviceFetchLongDown, d.DeviceFetchLongDown)
	fill(&t.DeviceKeepaliveWindow, d.DeviceKeepaliveWindow)
	fill(&t.SessionLease, d.SessionLease)
	fill(&t.DeviceConfirmPoll, d.DeviceConfirmPoll)
	fill(&t.SessionRenew, d.SessionRenew)
	fill(&t.DeviceRunRetry, d.DeviceRunRetry)
	fill(&t.DeviceSnapshotLag, d.DeviceSnapshotLag)
	fill(&t.DeviceClockSkew, d.DeviceClockSkew)
	return t
}

// fetchInterval is the partner-blob fetch schedule while the tunnel is
// down (plan §7.3, contracts §12.5): quick during the connectivity check,
// then FetchDown, then FetchLongDown once the tunnel has been down for
// longer than LongDownAfter.
func (t Timing) fetchInterval(checking bool, downFor time.Duration) time.Duration {
	switch {
	case checking:
		return t.FetchChecking
	case downFor > t.LongDownAfter:
		return t.FetchLongDown
	default:
		return t.FetchDown
	}
}

// jitter returns d changed by a random amount of up to ±10%, for the slow
// periodic timers (publish, fetch while down or up), so that the requests
// of many pairings spread out instead of reaching the rendezvous together.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	spread := int64(d / 10)
	return d + time.Duration(rand.Int64N(2*spread+1)-spread)
}

// Backoff after the rendezvous said it is overloaded (contracts §6.7).
var (
	// overloadBackoff is used for a 429 or 503 without a Retry-After.
	overloadBackoff = 30 * time.Second
	// maxRetryAfter caps the rendezvous's Retry-After, so that one odd
	// answer cannot silence a pairing for hours.
	maxRetryAfter = 10 * time.Minute
)

// rendezvousBackoff returns how long to hold off the next request of the
// same kind after err: the rendezvous's Retry-After for a 429 or 503 (at
// most maxRetryAfter), overloadBackoff if it sent none, and 0 for any
// other error.
func rendezvousBackoff(err error) time.Duration {
	if d, ok := rendezvous.RetryAfter(err); ok {
		return min(d, maxRetryAfter)
	}
	if errors.Is(err, rendezvous.ErrRateLimited) || errors.Is(err, rendezvous.ErrUnavailable) {
		return overloadBackoff
	}
	return 0
}
