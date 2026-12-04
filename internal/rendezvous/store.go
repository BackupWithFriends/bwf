package rendezvous

import (
	"bytes"
	"net/netip"
	"time"
)

// Memory accounting (contracts §6.5). These are upper bounds on what each
// item really costs on the heap (map entry, struct, slice header and the
// allocator's rounding), measured with TestMemoryChargesCoverHeap, so that
// MaxMemoryBytes really bounds the memory held. Bodies are copied to their
// exact length before they are stored (see readBody) and charged at their
// capacity on top of costPerEntry.
const (
	costPerEntry     = 512      // per stored mailbox slot or endpoint entry, plus cap(body)
	costPerTombstone = 256      // per deleted mailbox
	costPerWaiter    = 24 << 10 // per parked long poll (two goroutines, the connection's buffers)
)

// endpointShareNum/endpointShareDen is the part of MaxMemoryBytes that
// endpoint entries may use. The rest is kept for mailboxes and long polls,
// so that filling the endpoint store (entries live for EndpointTTL) can
// never stop new pairings (contracts §6.5).
const (
	endpointShareNum = 3
	endpointShareDen = 4
)

// mailbox is one pairing mailbox: two write-once slots, or a tombstone
// after DELETE.
type mailbox struct {
	slots     [2][]byte     // index 0 is slot a, 1 is slot b; nil means empty
	owners    [2]netip.Addr // quotaKey of each slot's writer
	expires   time.Time     // first write + MailboxTTL; never extended
	tombstone bool          // deleted: GET and PUT answer 410 until expires
}

// endpoint is one stored endpoint blob.
type endpoint struct {
	body    []byte
	owner   netip.Addr // quotaKey of the last writer
	expires time.Time  // last write + EndpointTTL
}

// entryCost is what one stored body is charged.
func entryCost(body []byte) int64 { return int64(cap(body)) + costPerEntry }

// slotKey names one mailbox slot, for the long-poll registry.
type slotKey struct {
	id   [32]byte
	slot Slot
}

// waitSet is the set of long polls parked on one mailbox slot. ch is closed
// (once) when the slot is written or the mailbox is deleted.
type waitSet struct {
	ch chan struct{}
	n  int // parked waiters still referring to this set
}

// The methods below are the in-memory store. They all require s.mu to be
// held, and their names end in "Locked" to say so.

// mailboxLocked returns the live mailbox for id, or nil. An expired mailbox
// (or tombstone) is removed on the way, so expiry never depends on the
// sweeper's timing.
func (s *Server) mailboxLocked(id [32]byte, now time.Time) *mailbox {
	mb := s.mailboxes[id]
	if mb == nil {
		return nil
	}
	if !now.Before(mb.expires) {
		s.removeMailboxLocked(id, mb)
		return nil
	}
	return mb
}

// removeMailboxLocked forgets a mailbox or tombstone and releases its
// memory.
func (s *Server) removeMailboxLocked(id [32]byte, mb *mailbox) {
	s.releaseSlotsLocked(mb)
	if mb.tombstone {
		s.memory -= costPerTombstone
	}
	delete(s.mailboxes, id)
}

// releaseSlotsLocked releases the memory of a mailbox's stored slots, from
// the total and from each writer's quota, and empties them.
func (s *Server) releaseSlotsLocked(mb *mailbox) {
	for i, b := range mb.slots {
		if b != nil {
			s.releaseLocked(mb.owners[i], entryCost(b))
		}
	}
	mb.slots = [2][]byte{}
	mb.owners = [2]netip.Addr{}
}

// chargeLocked adds c bytes to the total and to owner's quota.
func (s *Server) chargeLocked(owner netip.Addr, c int64) {
	s.memory += c
	s.usage[owner] += c
}

// releaseLocked takes c bytes off the total and off owner's quota.
func (s *Server) releaseLocked(owner netip.Addr, c int64) {
	s.memory -= c
	if s.usage[owner] -= c; s.usage[owner] <= 0 {
		delete(s.usage, owner)
	}
}

// quotaAllowsLocked reports whether owner may store add more bytes. free
// is what the write releases from the same owner (an overwrite of its own
// entry).
func (s *Server) quotaAllowsLocked(owner netip.Addr, add, free int64) bool {
	return s.usage[owner]-free+add <= s.cfg.MaxBytesPerClient
}

// endpointLocked returns the live endpoint entry for (id, slot), or nil,
// removing it if expired.
func (s *Server) endpointLocked(k slotKey, now time.Time) *endpoint {
	ep := s.endpoints[k]
	if ep == nil {
		return nil
	}
	if !now.Before(ep.expires) {
		s.releaseLocked(ep.owner, entryCost(ep.body))
		s.endpointMemory -= entryCost(ep.body)
		delete(s.endpoints, k)
		return nil
	}
	return ep
}

// fitsLocked reports whether adding delta bytes stays within the memory
// cap. A delta of zero or less always fits.
func (s *Server) fitsLocked(delta int64) bool {
	return delta <= 0 || s.memory+delta <= s.cfg.MaxMemoryBytes
}

// endpointFitsLocked reports whether endpoint entries may grow by delta
// bytes and stay within their share of the cap.
func (s *Server) endpointFitsLocked(delta int64) bool {
	limit := s.cfg.MaxMemoryBytes / endpointShareDen * endpointShareNum
	return delta <= 0 || s.endpointMemory+delta <= limit
}

// putResult is the outcome of a mailbox PUT.
type putResult int

const (
	putCreated   putResult = iota // 201
	putIdentical                  // 200
	putConflict                   // 409
	putGone                       // 410
	putNoMemory                   // 503
	putQuota                      // 429: owner stores too much already
)

// putMailboxLocked stores body in a mailbox slot, following the write-once
// rules of contracts §6.2, and wakes long polls on that slot. owner is the
// writer's quotaKey.
func (s *Server) putMailboxLocked(id [32]byte, slot Slot, body []byte, owner netip.Addr, now time.Time) putResult {
	mb := s.mailboxLocked(id, now)
	if mb != nil && mb.tombstone {
		return putGone
	}
	if mb != nil {
		if old := mb.slots[slot.index()]; old != nil {
			if bytes.Equal(old, body) {
				return putIdentical
			}
			return putConflict
		}
	}
	cost := entryCost(body)
	if !s.fitsLocked(cost) {
		return putNoMemory
	}
	if !s.quotaAllowsLocked(owner, cost, 0) {
		return putQuota
	}
	if mb == nil {
		// The first write creates the mailbox; later writes do not extend
		// its life.
		mb = &mailbox{expires: now.Add(MailboxTTL)}
		s.mailboxes[id] = mb
	}
	mb.slots[slot.index()] = body
	mb.owners[slot.index()] = owner
	s.chargeLocked(owner, cost)
	s.wakeLocked(slotKey{id, slot})
	return putCreated
}

// deleteMailboxLocked turns an existing mailbox into a tombstone that lives
// until the mailbox's original expiry, and wakes its long polls. A mailbox
// that does not exist is left alone: creating tombstones for random IDs
// would let anyone grow memory past the cap, because DELETE is always
// served.
func (s *Server) deleteMailboxLocked(id [32]byte, now time.Time) {
	mb := s.mailboxLocked(id, now)
	if mb == nil || mb.tombstone {
		return
	}
	s.releaseSlotsLocked(mb)
	mb.tombstone = true
	s.memory += costPerTombstone
	s.wakeLocked(slotKey{id, SlotA})
	s.wakeLocked(slotKey{id, SlotB})
}

// putEndpointLocked stores or overwrites an endpoint entry, resets its
// expiry and moves it to the new writer's quota (boxes change address, so
// an entry belongs to whoever wrote it last). It refuses a write that
// would pass the memory cap, the endpoint share of it, or the writer's
// quota.
func (s *Server) putEndpointLocked(k slotKey, body []byte, owner netip.Addr, now time.Time) putResult {
	ep := s.endpointLocked(k, now)
	cost := entryCost(body)
	var old, freeOwn int64
	if ep != nil {
		old = entryCost(ep.body)
		if ep.owner == owner {
			freeOwn = old
		}
	}
	delta := cost - old
	if !s.fitsLocked(delta) || !s.endpointFitsLocked(delta) {
		return putNoMemory
	}
	if !s.quotaAllowsLocked(owner, cost, freeOwn) {
		return putQuota
	}
	if ep == nil {
		ep = &endpoint{}
		s.endpoints[k] = ep
	} else {
		s.releaseLocked(ep.owner, old)
	}
	ep.body = body
	ep.owner = owner
	ep.expires = now.Add(EndpointTTL)
	s.chargeLocked(owner, cost)
	s.endpointMemory += delta
	return putCreated
}

// wakeLocked wakes every long poll parked on k and removes k from the
// registry. Waiters still hold the set and release it themselves.
func (s *Server) wakeLocked(k slotKey) {
	if ws := s.waiters[k]; ws != nil {
		close(ws.ch)
		delete(s.waiters, k)
	}
}

// sweep removes every expired mailbox, tombstone and endpoint entry, and
// idle rate-limit buckets. It runs once a minute; tests call it directly.
func (s *Server) sweep() {
	now := s.cfg.Now()
	s.mu.Lock()
	for id := range s.mailboxes {
		s.mailboxLocked(id, now) // removes it if expired
	}
	for k := range s.endpoints {
		s.endpointLocked(k, now)
	}
	s.mu.Unlock()
	s.httpLimiter.sweep()
	s.echoLimiter.sweep()
}
