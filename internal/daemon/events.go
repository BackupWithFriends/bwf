package daemon

import (
	"fmt"
	"sync"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// maxEvents is how many connection events the daemon keeps in memory
// (plan §12.1 page 7, "recent connection events"). The oldest is dropped
// first. Events are not persisted: a restart starts a new list.
const maxEvents = 200

// Event kinds. They are part of the local API (localapi.Event.Kind).
const (
	evStarted       = "started"          // the daemon started
	evRendezvous    = "rendezvous"       // the rendezvous became usable, or stopped being usable
	evNetwork       = "network"          // the network classification changed
	evAddress       = "address"          // this box's observed public addresses changed
	evPublishFailed = "publish_failed"   // publishing our addresses failed (first failure of a run)
	evInstalled     = "installed"        // the partner's addresses were given to WireGuard
	evConnected     = "connected"        // tunnel up and hello answered
	evDisconnected  = "disconnected"     // no handshake within TunnelUpWindow
	evNotConnected  = "not_connected"    // the connectivity check gave up; Message says why
	evBlobRejected  = "blob_rejected"    // a partner blob failed to open or was a replay
	evForwarder     = "forwarder"        // a pairing's restic forwarder cannot listen
	evStorage       = "storage"          // a partner's repository on this box cannot be served
	evVersion       = "version_mismatch" // the partner speaks no common control API version
	evAlert         = "alert"            // an alert condition started or cleared
	evAlertDelivery = "alert_delivery"   // delivering alerts to a destination failed (first failure of a run)
	evSets          = "sets"             // a backup set was created, changed or deleted
	evRecovery      = "recovery"         // the household key was created, the recovery sheet shown or confirmed
	evRestic        = "restic"           // restic is missing, too old, or was found again (contracts §19.9)
	evBackup        = "backup"           // a set's backup, retention or check ended
	evMirror        = "mirror"           // a mirror round found local damage or repaired a friend's copy
	evScrub         = "scrub"            // scrub found damaged files in a partner's repository here
	evRestore       = "restore"          // a restore started or ended
	evHold          = "hold"             // the delete hold: settings, freeze, approval, purge, put back, slot release, set purge
)

// eventLog is a fixed-size ring of recent connection events. It holds
// what the logs hold at Info level: partner names, local pairing IDs (the
// non-secret ID shown by "bwf status") and UDP addresses. Never keys,
// pair IDs, invite strings or blob contents (contracts §0.5).
type eventLog struct {
	mu   sync.Mutex
	ring [maxEvents]localapi.Event
	next int // index of the next write
	n    int // number of stored events, up to maxEvents
}

func (l *eventLog) add(e localapi.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ring[l.next] = e
	l.next = (l.next + 1) % maxEvents
	if l.n < maxEvents {
		l.n++
	}
}

// list returns the stored events, oldest first; at most limit of the most
// recent ones if limit > 0.
func (l *eventLog) list(limit int) []localapi.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := l.n
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]localapi.Event, 0, n)
	start := (l.next - n + maxEvents) % maxEvents
	for i := range n {
		out = append(out, l.ring[(start+i)%maxEvents])
	}
	return out
}

// event records a connection event. partnerID and partner may be empty
// for box-wide events.
func (d *Daemon) event(kind, partnerID, partner, format string, args ...any) {
	d.events.add(localapi.Event{
		At:        d.now().UTC(),
		Kind:      kind,
		PartnerID: partnerID,
		Partner:   partner,
		Message:   fmt.Sprintf(format, args...),
	})
}
