package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bwf/bwf/internal/alert"
	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
	"github.com/bwf/bwf/internal/storage"
)

// Alerts (plan §10, contracts §18.5).
//
// One loop evaluates every pairing's alert conditions every
// Timing.AlertCheck. A condition is on, off or unknown (alert.Reading);
// when one turns on or off, the change is stored in the pairing's
// health.active_alerts and a notification is appended to the state's
// alert_outbox, in the same state write. One delivery worker per
// destination (webhook, email) then sends the outbox in order, retrying
// with back-off. Because both the alert state and the outbox are in
// state.json, a restart neither repeats nor loses a notification.

// alertDeliveryTimeout bounds one delivery attempt (the senders have their
// own, shorter timeouts).
const alertDeliveryTimeout = time.Minute

// alertDests is the order destinations are listed in.
var alertDests = []string{state.DestWebhook, state.DestEmail}

// alertState is the daemon's in-memory delivery state, for GET /v1/alerts.
type alertState struct {
	mu    sync.Mutex
	dests map[string]*destStatus // by destination kind
	// wake has one channel per destination: "the outbox or the settings
	// changed, look again".
	wake map[string]chan struct{}
	// evaluate wakes the alert loop (thresholds changed).
	evaluate chan struct{}
	// settingsGen counts changes of the alert settings; a change ends a
	// delivery back-off.
	settingsGen atomic.Uint64
	// dropped counts notifications dropped undelivered since the start
	// because the outbox was full (GET /v1/alerts).
	dropped atomic.Int64
}

// destStatus is one destination's delivery record.
type destStatus struct {
	lastOK  time.Time
	lastErr string
	failing bool // reported once per run of failures
}

func newAlertState() *alertState {
	a := &alertState{
		dests:    make(map[string]*destStatus),
		wake:     make(map[string]chan struct{}),
		evaluate: make(chan struct{}, 1),
	}
	for _, k := range alertDests {
		a.dests[k] = &destStatus{}
		a.wake[k] = make(chan struct{}, 1)
	}
	return a
}

// wakeDelivery makes every delivery worker look at the outbox now.
func (d *Daemon) wakeDelivery() {
	for _, c := range d.alerts.wake {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// wakeAlertCheck makes the alert loop evaluate now.
func (d *Daemon) wakeAlertCheck() {
	select {
	case d.alerts.evaluate <- struct{}{}:
	default:
	}
}

// ---- Evaluation

// alertLoop evaluates the alert conditions every Timing.AlertCheck.
func (d *Daemon) alertLoop(ctx context.Context) {
	for {
		d.evaluateAlerts()
		t := time.NewTimer(d.timing.AlertCheck)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-d.alerts.evaluate:
			t.Stop()
		}
	}
}

// pairingObservation is what one evaluation found for one pairing.
type pairingObservation struct {
	obs      []alert.Observation
	seen     []string  // "<side>/<repo>" newly seen initialised
	unseen   []string  // "<side>/<repo>" of repositories no longer known: removed from initialized_seen
	lastSeen time.Time // to persist as health.last_seen_at, zero for no change
	// gone holds the "cleared" message of alerts whose repository is no
	// longer known (contracts §19.7), replacing alert.Diff's "Resolved:
	// <started message>".
	gone map[alert.Key]string
}

// evaluateAlerts runs one evaluation and stores what changed.
func (d *Daemon) evaluateAlerts() {
	d.applyAlertRound(d.observeAlerts())
}

// alertRound is what one evaluation observed, from one snapshot of the
// state, before it is applied in a state write.
type alertRound struct {
	st     *state.State // the snapshot observed
	now    time.Time
	found  map[string]pairingObservation  // by pairing id
	setObs map[string][]alert.Observation // by set id
}

// recordedEdge is one alert edge an evaluation stored.
type recordedEdge struct {
	partnerID, partner string
	edge               alert.Edge
}

// observeAlerts evaluates every condition from a snapshot of the state.
// It reads memory and the local repositories; it writes nothing.
func (d *Daemon) observeAlerts() alertRound {
	st := d.store.Get()
	r := alertRound{st: st, now: d.now().UTC(),
		found:  make(map[string]pairingObservation, len(st.Pairings)),
		setObs: make(map[string][]alert.Observation, len(st.Sets))}
	for _, p := range st.Pairings {
		r.found[p.ID] = d.observe(st, p, r.now)
	}
	for _, b := range st.Sets {
		r.setObs[b.ID] = setObservations(d.alertSettings(st), b, r.now)
		if b.IsDeviceSet() {
			r.setObs[b.ID] = d.deviceSetObservations(st, b, r.setObs[b.ID], r.now)
		}
	}
	return r
}

// changedUnder reports whether a pairing changed, between the snapshot
// an evaluation observed (was) and the state it is applied to (cur), in
// what its alert observations depend on and other state writes change:
// its lifecycle (an unpair, a resume, a deletion step), a waiting
// replacement, a block, the identity push, or its active alerts, which
// those writes edit with their own edges (applyAlertEdges). Observations
// made before such a write are stale: "unpaired" read off from the still
// active pairing would clear the alert the unpair has just started, and
// the next round would start it again. Such a pairing is evaluated again
// next round, as one added since the snapshot is.
//
// Both are deep copies of the same state when nothing was written in
// between (state.Store.Get, Update), so an unchanged pairing compares
// equal.
func changedUnder(was, cur *state.Pairing) bool {
	return was.Status != cur.Status ||
		!reflect.DeepEqual(was.Unpair, cur.Unpair) ||
		!reflect.DeepEqual(was.ReplaceCandidate, cur.ReplaceCandidate) ||
		was.IdentityPush != cur.IdentityPush ||
		!was.BlockedAt.Equal(cur.BlockedAt) ||
		!reflect.DeepEqual(was.Health.ActiveAlerts, cur.Health.ActiveAlerts)
}

// applyAlertRound stores what an evaluation found, in one state write,
// and returns the edges it recorded.
func (d *Daemon) applyAlertRound(r alertRound) []recordedEdge {
	found, setObs, now := r.found, r.setObs, r.now
	var edges []recordedEdge
	var dropped int
	err := d.store.Update(func(s *state.State) error {
		edges, dropped = edges[:0], 0
		changed := false
		dests := configuredDests(s.Settings.Alerts)
		for i := range s.Pairings {
			p := &s.Pairings[i]
			po, ok := found[p.ID]
			if !ok {
				continue // a pairing added since the snapshot: next round
			}
			if was, _ := r.st.Pairing(p.ID); was == nil || changedUnder(was, p) {
				continue // changed since the snapshot: next round
			}
			// Forget first, then add, so the list never holds more than
			// the known repositories (state.MaxInitializedSeen).
			if n := len(p.Health.InitializedSeen); len(po.unseen) > 0 {
				p.Health.InitializedSeen = slices.DeleteFunc(p.Health.InitializedSeen,
					func(k string) bool { return slices.Contains(po.unseen, k) })
				changed = changed || len(p.Health.InitializedSeen) != n
			}
			for _, k := range po.seen {
				if !slices.Contains(p.Health.InitializedSeen, k) {
					p.Health.InitializedSeen = append(p.Health.InitializedSeen, k)
					changed = true
				}
			}
			if po.lastSeen.After(p.Health.LastSeenAt) {
				p.Health.LastSeenAt = po.lastSeen
				changed = true
			}
			next, es := alert.Diff(activeOf(p.Health.ActiveAlerts), po.obs, now)
			if len(es) == 0 {
				continue
			}
			for i, e := range es {
				if msg, ok := po.gone[e.Key]; ok && e.State == alert.Cleared {
					es[i].Message = msg
				}
			}
			changed = true
			p.Health.ActiveAlerts = storedActive(next)
			for _, e := range es {
				edges = append(edges, recordedEdge{p.ID, p.PartnerDisplayName, e})
				if len(dests) == 0 {
					continue // nowhere to send it; the state and the event remain
				}
				id, err := state.NewID()
				if err != nil {
					return err
				}
				s.AlertOutbox = append(s.AlertOutbox, state.AlertNotice{
					ID: id, PartnerID: p.ID, Partner: p.PartnerDisplayName,
					Condition: e.Key.Condition, Repository: e.Key.Repository,
					State: e.State, Since: e.Since, Time: e.Time, Message: e.Message,
					Pending: slices.Clone(dests),
				})
			}
		}
		// The sets' own conditions (no partner).
		for i := range s.Sets {
			b := &s.Sets[i]
			obs, ok := setObs[b.ID]
			if !ok {
				continue
			}
			// A write in between that edited the set's alerts itself (a
			// device revoked: clearDeviceAlert) makes these observations
			// stale, as for a pairing (changedUnder): next round.
			if was, _ := r.st.BackupSet(b.ID); was == nil || !reflect.DeepEqual(was.Run.ActiveAlerts, b.Run.ActiveAlerts) {
				continue
			}
			es, err := applySetAlerts(s, b, obs, now)
			if err != nil {
				return err
			}
			for _, e := range es {
				changed = true
				edges = append(edges, recordedEdge{"", "", e})
			}
		}
		if len(s.AlertOutbox) > state.MaxAlertOutbox {
			s.AlertOutbox, dropped = trimOutbox(s.AlertOutbox, state.MaxAlertOutbox)
		}
		if !changed {
			return errNoChange
		}
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		d.log.Warn("could not store the alert state", "err", err)
		return nil
	}
	if dropped > 0 {
		d.alerts.dropped.Add(int64(dropped))
		d.log.Warn("the alert outbox is full; dropped the oldest undelivered notifications", "dropped", dropped)
		d.event(evAlertDelivery, "", "", "The alert queue is full (%d notifications): dropped the %d oldest undelivered.", state.MaxAlertOutbox, dropped)
	}
	for _, e := range edges {
		d.log.Info("alert "+e.edge.State, "partner", e.partner, "condition", e.edge.Key.String(), "message", e.edge.Message)
		d.event(evAlert, e.partnerID, e.partner, "Alert %s (%s): %s", e.edge.State, e.edge.Key, e.edge.Message)
	}
	if len(edges) > 0 {
		d.wakeDelivery()
	}
	return edges
}

// trimOutbox brings an outbox that holds more than limit notices down to
// limit, and returns it with the number of notices dropped undelivered.
//
// First, per destination, a "started" and the "cleared" of the same alert
// that follows it cancel out when both are still pending there: that
// receiver never heard of the alert, so it needs neither, and nothing it
// believes becomes wrong. The notice first in line for a destination is
// never cancelled, since deliveryLoop may be sending it right now (it
// sends outside the store lock); a "cleared" whose "started" was sent is
// never cancelled either. Only if that is not enough are the oldest
// notices dropped (counted, logged and recorded as an event).
func trimOutbox(outbox []state.AlertNotice, limit int) ([]state.AlertNotice, int) {
	out := make([]state.AlertNotice, len(outbox))
	for i, n := range outbox {
		n.Pending = slices.Clone(n.Pending)
		out[i] = n
	}
	sameAlert := func(a, b state.AlertNotice) bool {
		return a.PartnerID == b.PartnerID && a.Condition == b.Condition && a.Repository == b.Repository
	}
	live := func() int {
		n := 0
		for _, x := range out {
			if len(x.Pending) > 0 {
				n++
			}
		}
		return n
	}
	for _, kind := range alertDests {
		head := slices.IndexFunc(out, func(n state.AlertNotice) bool { return slices.Contains(n.Pending, kind) })
		for i := range out {
			if live() <= limit {
				break
			}
			if i == head || out[i].State != state.AlertStarted || !slices.Contains(out[i].Pending, kind) {
				continue
			}
			// The next notice of the same alert pending for kind.
			for j := i + 1; j < len(out); j++ {
				if !sameAlert(out[i], out[j]) || !slices.Contains(out[j].Pending, kind) {
					continue
				}
				if out[j].State == state.AlertCleared {
					drop := func(k string) bool { return k == kind }
					out[i].Pending = slices.DeleteFunc(out[i].Pending, drop)
					out[j].Pending = slices.DeleteFunc(out[j].Pending, drop)
				}
				break
			}
		}
	}
	out = slices.DeleteFunc(out, func(n state.AlertNotice) bool { return len(n.Pending) == 0 })
	dropped := 0
	if n := len(out) - limit; n > 0 {
		out = slices.Delete(out, 0, n)
		dropped = n
	}
	return out, dropped
}

// activeOf converts stored active alerts for alert.Diff.
func activeOf(as []state.ActiveAlert) []alert.Active {
	out := make([]alert.Active, 0, len(as))
	for _, a := range as {
		out = append(out, alert.Active{Key: alert.Key{Condition: a.Condition, Repository: a.Repository}, Since: a.Since, Message: a.Message})
	}
	return out
}

// storedActive converts alert.Diff's result back for the state file.
func storedActive(as []alert.Active) []state.ActiveAlert {
	var out []state.ActiveAlert
	for _, a := range as {
		out = append(out, state.ActiveAlert{Condition: a.Key.Condition, Repository: a.Key.Repository, Since: a.Since.UTC(), Message: a.Message})
	}
	return out
}

// observe evaluates one pairing's conditions (contracts §18.5, §19.7). It
// reads only memory and the local repositories' status; it writes
// nothing.
//
// Repository conditions are evaluated only for the repositories this box
// knows the pairing has, so that what is kept in the state file
// (initialized_seen, active alerts, queued notices) is bounded by this
// box, never by what a partner chooses to report: on the my_data side
// "default" and state.SetsFor (at most 1 + state.MaxSets +
// state.MaxDeviceSets, contracts §25.4), on the
// their_data side "default" and the sets served in the partner's area
// here (at most 1 + state.MaxSetsPerFriendCeiling, contracts §23.5.5).
// An alert on a repository that stops being known reads off, with a
// message that says why, and its initialized_seen entry is forgotten.
func (d *Daemon) observe(st *state.State, p state.Pairing, now time.Time) pairingObservation {
	cfg := d.alertSettings(st) // the overrides applied (contracts §23.6.3)
	po := pairingObservation{gone: map[alert.Key]string{}}
	if p.Unpair != nil {
		return d.observeEnded(st, p, now)
	}
	name := p.PartnerDisplayName
	m := d.managerFor(p.ID)
	blocked := !p.BlockedAt.IsZero() // contracts §22.5.9: no reachability or my_data alerts

	// unreachable
	unreach := alert.Observation{Key: alert.Key{Condition: alert.Unreachable}}
	if m != nil {
		lastReply, _, _, firstDone := m.healthSnapshot()
		if !lastReply.IsZero() && lastReply.Sub(p.Health.LastSeenAt) >= lastSeenPersist {
			po.lastSeen = lastReply.UTC()
		}
		seen := latest(lastReply, p.Health.LastSeenAt, p.FirstConnectedAt, p.CreatedAt)
		unreach = unreachableObservation(cfg, name, m.connected(), firstDone, seen, now)
	}

	// The repositories this box knows, per side.
	knownMine := append([]string{defaultRepo}, st.SetsFor(p.ID)...)
	var knownTheirs []string // nil: not known (the area is not served)
	var area *storage.AreaStatus
	if d.storage != nil {
		if r := d.storage.Repo(p.ID); r != nil {
			as := r.Status()
			area = &as
			for _, rs := range as.Repositories {
				knownTheirs = append(knownTheirs, rs.ID)
			}
		}
	}

	// First the alerts and records of repositories no longer known, so
	// they are cleared before anything new starts in the same write.
	po.goneObservations(st, p, knownMine, knownTheirs)
	if !blocked {
		po.obs = append(po.obs, unreach)
	}

	// Our repositories on the partner's box, from its last report.
	if m != nil && !blocked {
		if report, _, _ := m.reportSnapshot(); report != nil {
			obs, seen := myDataObservations(cfg, st, p, report, now)
			d.quotaFullFromMirror(cfg, st, p, obs)
			d.damageFromMirror(st, p, obs)
			po.obs = append(po.obs, obs...)
			po.seen = append(po.seen, seen...)
		}
	}

	// The partner's repositories on this box.
	if area != nil {
		po.obs = append(po.obs, quotaObservation(alert.QuotaTheirData, "", area.UsedBytes, area.QuotaBytes, cfg.QuotaPercent,
			isActive(p, alert.QuotaTheirData, ""),
			"%s's data on this server uses %d%% of its quota (%s of %s).", name))
		for _, rs := range area.Repositories {
			key := localapi.SideTheirData + "/" + rs.ID
			wasInit := slices.Contains(p.Health.InitializedSeen, key)
			if rs.Initialized && !wasInit {
				po.seen = append(po.seen, key)
			}
			msg := fmt.Sprintf("%s's repository on this server is no longer initialised (its config file is gone).", name)
			if rs.ID != defaultRepo {
				msg = fmt.Sprintf("%s's backup set %s on this server is no longer initialised (its config file is gone).", name, shortID(rs.ID))
			}
			po.obs = append(po.obs, lostObservation(alert.NotInitializedTheirData, rs.ID, wasInit, rs.Initialized, msg))
		}
		po.obs = append(po.obs, d.theirScrubObservations(p, knownTheirs)...)
		po.obs = append(po.obs, d.theirBurstObservations(cfg, p, area, now)...)
	}
	po.obs = append(po.obs, holdShorteningObservation(p, now))
	po.obs = append(po.obs, d.lifecycleObservations(st, p, now)...)
	if m != nil {
		if report, _, _ := m.reportSnapshot(); report != nil {
			po.obs = append(po.obs, myBurstObservations(cfg, st, p, report, knownMine)...)
		}
	}

	// A threshold of 0 turns its alert off, and an active alert of that
	// kind clears even when there is nothing to observe (no report, the
	// partner away).
	for _, a := range p.Health.ActiveAlerts {
		if !disabled(cfg, a.Condition) {
			continue
		}
		k := alert.Key{Condition: a.Condition, Repository: a.Repository}
		if !slices.ContainsFunc(po.obs, func(o alert.Observation) bool { return o.Key == k }) {
			po.obs = append(po.obs, alert.Observation{Key: k, Reading: alert.Off})
		}
	}
	return po
}

// alertSide returns the side ("my_data" or "their_data") of a repository
// condition, or "" for a pairing-wide one.
func alertSide(condition string) string {
	switch condition {
	case alert.SnapshotOld, alert.NotInitializedMyData, alert.ScrubCorruptMyData, alert.HoldBurstMyData:
		return localapi.SideMyData
	case alert.NotInitializedTheirData, alert.ScrubCorruptTheirData, alert.HoldBurstTheirData:
		return localapi.SideTheirData
	}
	return ""
}

// goneObservations adds an "off" reading for every active alert of a
// repository that is no longer known (a set deleted, a destination
// removed, all_friends turned off, a set directory gone from this box),
// with a cleared message that says why, and marks its initialized_seen
// entry for removal. knownTheirs nil means the their_data side is not
// known now (the area is not served): nothing of that side is touched.
func (po *pairingObservation) goneObservations(st *state.State, p state.Pairing, knownMine, knownTheirs []string) {
	known := func(side, id string) bool {
		if side == localapi.SideMyData {
			return slices.Contains(knownMine, id)
		}
		return knownTheirs == nil || slices.Contains(knownTheirs, id)
	}
	why := func(side, id string) string {
		if side == localapi.SideTheirData {
			return fmt.Sprintf("Resolved: %s's backup set %s is no longer on this server.", p.PartnerDisplayName, shortID(id))
		}
		if b, ok := st.BackupSet(id); ok {
			return fmt.Sprintf("Resolved: %s is no longer sent to %s.", b.Label, p.PartnerDisplayName)
		}
		return fmt.Sprintf("Resolved: your backup set %s was deleted on this server; it is no longer sent to %s.", shortID(id), p.PartnerDisplayName)
	}
	for _, a := range p.Health.ActiveAlerts {
		side := alertSide(a.Condition)
		// Repository "" of a side condition is the whole area (the burst
		// alerts, contracts §21.7): never "gone".
		if side == "" || a.Repository == "" || known(side, a.Repository) {
			continue
		}
		k := alert.Key{Condition: a.Condition, Repository: a.Repository}
		po.obs = append(po.obs, alert.Observation{Key: k, Reading: alert.Off})
		po.gone[k] = why(side, a.Repository)
	}
	for _, k := range p.Health.InitializedSeen {
		side, id, ok := strings.Cut(k, "/")
		if !ok || (side != localapi.SideMyData && side != localapi.SideTheirData) || !known(side, id) {
			po.unseen = append(po.unseen, k)
		}
	}
}

// myDataObservations evaluates the conditions of our repositories on the
// partner's box from its report, and returns them with the repositories
// newly seen initialised ("my_data/<id>").
//
// The quota is the pairing's, on the report's totals. The repository
// conditions are evaluated only for the repositories this box knows the
// pairing has: "default" and state.SetsFor (what is kept in the state file
// must be bounded by this box, not by what a partner chooses to report).
// A known repository missing from the report reads as "not initialised,
// no snapshot", the worst case, so a partner cannot clear an alert by
// leaving an entry out (contracts §19.7).
func myDataObservations(cfg state.AlertSettings, st *state.State, p state.Pairing, report *control.StatusResponse, now time.Time) (obs []alert.Observation, seen []string) {
	name := p.PartnerDisplayName
	tot := report.Totals()
	// The quota is the partner's word; the one agreed when pairing cannot
	// change, so the smaller of the two is used: a partner cannot hide a
	// full repository by reporting a larger quota (health.go warns when
	// they differ).
	obs = append(obs, quotaObservation(alert.QuotaMyData, "", tot.UsedBytes, agreedQuota(tot.QuotaBytes, p.QuotaReceivedBytes),
		cfg.QuotaPercent, isActive(p, alert.QuotaMyData, ""),
		"Your data on %s's server uses %d%% of its quota (%s of %s).", name))

	byID := make(map[string]control.RepoStatus, len(report.Repositories))
	for _, r := range report.Repositories {
		byID[r.ID] = r
	}
	mine := st.SetsFor(p.ID)
	for _, id := range append([]string{defaultRepo}, mine...) {
		r := byID[id] // missing: zero, "not initialised, no snapshot"
		key := localapi.SideMyData + "/" + id
		wasInit := slices.Contains(p.Health.InitializedSeen, key)
		if r.Initialized && !wasInit {
			seen = append(seen, key)
		}
		obs = append(obs, myScrubObservation(p, st, id, r))
		if id == defaultRepo {
			snap := snapshotObservation(cfg, p, id, r.Initialized, r.LastSnapshotAt, now)
			if len(mine) > 0 && !wasInit && !r.Initialized {
				// A household that uses only sets never initialises
				// "default": no alert for it (contracts §19.7).
				snap = alert.Observation{Key: snap.Key, Reading: alert.Off}
			}
			obs = append(obs, snap,
				lostObservation(alert.NotInitializedMyData, id, wasInit, r.Initialized,
					fmt.Sprintf("Your repository on %s's server is no longer initialised (its config file is gone): the backup there may be lost.", name)))
			continue
		}
		b, _ := st.BackupSet(id)
		obs = append(obs, setSnapshotObservation(cfg, p, b, r.LastSnapshotAt, now),
			lostObservation(alert.NotInitializedMyData, id, wasInit, r.Initialized,
				fmt.Sprintf("Your backup set %q is no longer initialised on %s's server (its config file is gone): the copy there may be lost.", b.Label, name)))
	}
	return obs, seen
}

// destinationSince returns when set b started going to pairing p: the
// destination's added_at, or with all_friends the later of
// all_friends_since and the pairing's creation.
func destinationSince(b *state.BackupSet, p state.Pairing) time.Time {
	if b.AllFriends {
		return latest(b.AllFriendsSince, p.CreatedAt)
	}
	for _, dst := range b.Destinations {
		if dst.PairingID == p.ID {
			return dst.AddedAt
		}
	}
	return time.Time{}
}

// unreachableObservation: the partner has not been connected for
// UnreachableAfter, counted from seen (the last time it answered, or the
// pairing's first connection or creation). Until the first connectivity
// check of this run has connected or given up, the reading is unknown: a
// restarted box is still reconnecting.
func unreachableObservation(cfg state.AlertSettings, name string, connected, firstCheckDone bool, seen, now time.Time) alert.Observation {
	o := alert.Observation{Key: alert.Key{Condition: alert.Unreachable}, Reading: alert.Off}
	switch {
	case connected, cfg.UnreachableAfter <= 0:
	case !firstCheckDone:
		o.Reading = alert.Unknown
	default:
		if gone := now.Sub(seen); gone >= cfg.UnreachableAfter {
			o.Reading = alert.On
			o.Message = fmt.Sprintf("%s has not been reachable for %s (last seen %s).",
				name, humanDuration(gone), seen.UTC().Format("2006-01-02 15:04 MST"))
		}
	}
	return o
}

// isActive reports whether a pairing's alert for condition and repository
// is active.
func isActive(p state.Pairing, condition, repo string) bool {
	return slices.ContainsFunc(p.Health.ActiveAlerts, func(a state.ActiveAlert) bool {
		return a.Condition == condition && a.Repository == repo
	})
}

// agreedQuota is the quota the "my data" quota alert is measured against:
// the smaller of the partner's report and the quota agreed when pairing
// (0 for either means unknown and is ignored).
func agreedQuota(reported, agreed uint64) uint64 {
	switch {
	case reported == 0:
		return agreed
	case agreed == 0:
		return reported
	}
	return min(reported, agreed)
}

// disabled reports whether the settings turn a condition's alert off.
func disabled(cfg state.AlertSettings, condition string) bool {
	switch condition {
	case alert.Unreachable:
		return cfg.UnreachableAfter <= 0
	case alert.SnapshotOld, alert.BackupOld:
		return cfg.SnapshotMaxAge <= 0
	case alert.QuotaMyData, alert.QuotaTheirData:
		return cfg.QuotaPercent <= 0
	case alert.HoldBurstMyData, alert.HoldBurstTheirData:
		return cfg.BurstOff() // all four burst settings 0 (contracts §23.3.2)
	}
	return false
}

// snapshotObservation: our newest snapshot in the default repository on
// the partner's box (or, with none, the first connection) is older than
// the threshold.
func snapshotObservation(cfg state.AlertSettings, p state.Pairing, repo string, initialized bool, last *time.Time, now time.Time) alert.Observation {
	name := p.PartnerDisplayName
	return snapshotAge(cfg, p, repo, last, p.FirstConnectedAt, now,
		func(age time.Duration, at time.Time) string {
			return fmt.Sprintf("Your last backup on %s's server is %s old (%s).", name, humanDuration(age), at.UTC().Format("2006-01-02 15:04 MST"))
		},
		func(age time.Duration) string {
			if initialized {
				return fmt.Sprintf("No backup of yours has reached %s's server yet (paired %s ago).", name, humanDuration(age))
			}
			return fmt.Sprintf("Your repository on %s's server has not been set up yet (paired %s ago).", name, humanDuration(age))
		})
}

// setSnapshotObservation: set b's newest snapshot on the partner's box is
// older than the threshold or, with none, the set has gone there for
// longer than the threshold: counted from the later of when the partner
// became a destination and the pairing's first connection (contracts
// §19.7). The message names the set's label: it goes only to the user's
// own alert destinations, never to a friend.
func setSnapshotObservation(cfg state.AlertSettings, p state.Pairing, b *state.BackupSet, last *time.Time, now time.Time) alert.Observation {
	name := p.PartnerDisplayName
	since := time.Time{}
	if !p.FirstConnectedAt.IsZero() {
		since = latest(destinationSince(b, p), p.FirstConnectedAt)
	}
	return snapshotAge(cfg, p, b.ID, last, since, now,
		func(age time.Duration, at time.Time) string {
			return fmt.Sprintf("The last snapshot of your backup set %q on %s's server is %s old (%s).",
				b.Label, name, humanDuration(age), at.UTC().Format("2006-01-02 15:04 MST"))
		},
		func(age time.Duration) string {
			return fmt.Sprintf("Your backup set %q has no snapshot on %s's server for %s.", b.Label, name, humanDuration(age))
		})
}

// snapshotAge is the common part of the snapshot_old observations: the
// newest snapshot last (or, with none, since: the start of the wait) is
// at least the threshold old. A zero since without a snapshot is unknown.
func snapshotAge(cfg state.AlertSettings, p state.Pairing, repo string, last *time.Time, since, now time.Time,
	oldMsg func(age time.Duration, at time.Time) string, noneMsg func(age time.Duration) string) alert.Observation {
	o := alert.Observation{Key: alert.Key{Condition: alert.SnapshotOld, Repository: repo}, Reading: alert.Off}
	if cfg.SnapshotMaxAge <= 0 || p.QuotaReceivedBytes == 0 {
		return o // off, or the partner stores nothing for us
	}
	if last != nil && !last.IsZero() {
		if last.Sub(now) > maxClockSkew {
			// A time in the future is not believed: a wrong clock on one
			// box, or a partner hiding that it keeps no backups. Neither
			// starts nor clears the alert; the dashboard warns
			// (snapshot_in_future).
			o.Reading = alert.Unknown
			return o
		}
		if age := now.Sub(*last); age >= cfg.SnapshotMaxAge {
			o.Reading, o.Message = alert.On, oldMsg(age, *last)
		}
		return o
	}
	if since.IsZero() {
		o.Reading = alert.Unknown
		return o
	}
	if age := now.Sub(since); age >= cfg.SnapshotMaxAge {
		o.Reading, o.Message = alert.On, noneMsg(age)
	}
	return o
}

// maxClockSkew is how far in the future a partner's last snapshot time may
// lie (clocks differ a little) before it is not believed.
const maxClockSkew = 5 * time.Minute

// quotaClearMargin is the quota alerts' hysteresis, in percentage points:
// an alert starts at percent % and clears only below percent minus this.
// Usage moves in 4 KiB units and restic adds and removes a lock file on
// every run, so without it a repository near the threshold would start
// and clear the alert around every backup.
const quotaClearMargin = 2

// quotaObservation: used is at least percent % of quota or, while the
// alert is active, at least percent minus quotaClearMargin. format takes
// the partner name, the percentage and the two sizes.
func quotaObservation(cond, repo string, used, quota uint64, percent int, active bool, format, name string) alert.Observation {
	o := alert.Observation{Key: alert.Key{Condition: cond, Repository: repo}, Reading: alert.Off}
	if percent <= 0 {
		return o
	}
	limit := percent
	if active {
		limit = max(percent-quotaClearMargin, 1)
	}
	if overQuota(used, quota, limit) {
		o.Reading = alert.On
		o.Message = fmt.Sprintf(format, name, usePercent(used, quota),
			localapi.FormatQuota(used), localapi.FormatQuota(quota))
	}
	return o
}

// lostObservation: a repository seen initialised before is not any more.
func lostObservation(cond, repo string, wasInit, initialized bool, msg string) alert.Observation {
	o := alert.Observation{Key: alert.Key{Condition: cond, Repository: repo}, Reading: alert.Off}
	if wasInit && !initialized {
		o.Reading, o.Message = alert.On, msg
	}
	return o
}

// latest returns the latest of the times.
func latest(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(out) {
			out = t
		}
	}
	return out
}

// humanDuration prints d in its largest whole unit: "3 days", "5 hours",
// "12 minutes", "40 seconds".
func humanDuration(d time.Duration) string {
	unit := func(n int64, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	switch {
	case d >= 48*time.Hour:
		return unit(int64(d/(24*time.Hour)), "day")
	case d >= 2*time.Hour:
		return unit(int64(d/time.Hour), "hour")
	case d >= 2*time.Minute:
		return unit(int64(d/time.Minute), "minute")
	default:
		return unit(int64(d/time.Second), "second")
	}
}

// ---- Delivery

// configuredDests lists the destinations the settings enable.
func configuredDests(a state.AlertSettings) []string {
	var out []string
	if !a.WebhookURL.IsZero() {
		out = append(out, state.DestWebhook)
	}
	if a.SMTP.Enabled() {
		out = append(out, state.DestEmail)
	}
	return out
}

// sender is a configured destination.
type sender interface {
	Send(ctx context.Context, n alert.Notification) error
	Target() string
}

// senderFor builds the sender for a destination from the settings, or nil
// if it is not configured.
func (d *Daemon) senderFor(kind string, a state.AlertSettings) (sender, error) {
	switch kind {
	case state.DestWebhook:
		if a.WebhookURL.IsZero() {
			return nil, nil
		}
		return alert.Webhook{URL: a.WebhookURL.Reveal(), UserAgent: d.software}, nil
	case state.DestEmail:
		if !a.SMTP.Enabled() {
			return nil, nil
		}
		to, err := alert.ParseRecipients(a.SMTP.To)
		if err != nil {
			return nil, fmt.Errorf("email: invalid recipients: %w", err)
		}
		port := int(a.SMTP.Port)
		if port == 0 {
			port = state.DefaultSMTPPort
		}
		return alert.SMTP{
			Host: a.SMTP.Host, Port: port, Username: a.SMTP.Username,
			Password: a.SMTP.Password.Reveal(), From: a.SMTP.From, To: to,
			Insecure: a.SMTP.Insecure, ImplicitTLS: port == 465,
		}, nil
	}
	return nil, fmt.Errorf("unknown alert destination %q", kind)
}

// notification turns a stored notice into what is sent.
func notification(box string, n state.AlertNotice) alert.Notification {
	out := alert.Notification{
		ID: n.ID, Box: box, Partner: n.Partner, PartnerID: n.PartnerID,
		Condition: n.Condition, Repository: n.Repository, State: n.State,
		Since: n.Since, Time: n.Time, Message: n.Message,
	}
	out.Fill()
	return out
}

// deliveryLoop delivers the outbox to one destination, oldest first, so
// that a "cleared" never overtakes its "started". A failed delivery is
// retried after Timing.AlertRetry, doubling up to Timing.AlertRetryMax
// (with jitter), for as long as it fails; nothing behind it is sent
// meanwhile, and a new notification does not cut the wait short (only a
// change of the alert settings does). Deliveries pending for a
// destination that is no longer configured are dropped.
func (d *Daemon) deliveryLoop(ctx context.Context, kind string) {
	var (
		backoff time.Duration
		retryAt time.Time // while backing off: not before this
		gen     uint64    // the settings generation the back-off belongs to
	)
	fail := func(err error) {
		d.deliveryFailed(kind, err)
		backoff = min(max(2*backoff, d.timing.AlertRetry), d.timing.AlertRetryMax)
		retryAt = time.Now().Add(jitter(backoff))
		gen = d.alerts.settingsGen.Load()
	}
	for {
		if backoff > 0 && d.alerts.settingsGen.Load() != gen {
			backoff, retryAt = 0, time.Time{} // new settings: try them now
		}
		wait := d.timing.AlertCheck // look again now and then in any case
		if until := time.Until(retryAt); until > 0 {
			wait = until
		} else {
			st := d.store.Get()
			snd, err := d.senderFor(kind, st.Settings.Alerts)
			switch {
			case err != nil:
				fail(err)
				wait = time.Until(retryAt)
			case snd == nil:
				d.dropPending(kind)
				backoff, retryAt = 0, time.Time{}
			default:
				if n, ok := firstPending(st.AlertOutbox, kind); ok {
					dctx, cancel := context.WithTimeout(ctx, alertDeliveryTimeout)
					err := snd.Send(dctx, notification(st.DisplayName, n))
					cancel()
					if ctx.Err() != nil {
						return
					}
					if err == nil {
						err = d.delivered(kind, n.ID)
					}
					if err != nil {
						fail(err)
						wait = time.Until(retryAt)
					} else {
						backoff, retryAt = 0, time.Time{}
						wait = 0 // the next one at once
					}
				}
			}
		}
		if wait <= 0 {
			continue
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-d.alerts.wake[kind]:
			t.Stop()
		}
	}
}

// firstPending returns the oldest notice still pending for kind.
func firstPending(outbox []state.AlertNotice, kind string) (state.AlertNotice, bool) {
	for _, n := range outbox {
		if slices.Contains(n.Pending, kind) {
			return n, true
		}
	}
	return state.AlertNotice{}, false
}

// delivered removes kind from a notice's pending list (and the notice when
// nothing is pending any more), and records the success. An error means
// the notice stays queued and will be sent again (receivers can
// de-duplicate by its id); the caller backs off.
func (d *Daemon) delivered(kind, id string) error {
	err := d.store.Update(func(s *state.State) error {
		for i := range s.AlertOutbox {
			n := &s.AlertOutbox[i]
			if n.ID != id {
				continue
			}
			n.Pending = slices.DeleteFunc(n.Pending, func(k string) bool { return k == kind })
			if len(n.Pending) == 0 {
				s.AlertOutbox = slices.Delete(s.AlertOutbox, i, i+1)
			}
			return nil
		}
		return errNoChange // dropped meanwhile
	})
	if err != nil && !errors.Is(err, errNoChange) {
		return fmt.Errorf("sent, but could not record the delivery: %w", err)
	}
	d.alerts.mu.Lock()
	ds := d.alerts.dests[kind]
	recovered := ds.failing
	ds.lastOK, ds.lastErr, ds.failing = d.now().UTC(), "", false
	d.alerts.mu.Unlock()
	if recovered {
		d.log.Info("alert delivery works again", "destination", kind)
	}
	return nil
}

// deliveryFailed records a failed delivery: Warn and an event for the
// first failure of a run, Debug after that. err never contains a secret:
// the senders redact the webhook URL and never include the password.
func (d *Daemon) deliveryFailed(kind string, err error) {
	d.alerts.mu.Lock()
	ds := d.alerts.dests[kind]
	first := !ds.failing
	ds.failing, ds.lastErr = true, err.Error()
	d.alerts.mu.Unlock()
	if first {
		d.log.Warn("could not deliver an alert; will retry", "destination", kind, "err", err)
		d.event(evAlertDelivery, "", "", "Could not deliver an alert by %s; retrying: %v.", kind, err)
	} else {
		d.log.Debug("alert delivery still failing", "destination", kind, "err", err)
	}
}

// dropPending removes kind from every notice (the destination is no longer
// configured) and drops notices left with nothing pending.
func (d *Daemon) dropPending(kind string) {
	err := d.store.Update(func(s *state.State) error {
		changed := false
		out := s.AlertOutbox[:0]
		for _, n := range s.AlertOutbox {
			if slices.Contains(n.Pending, kind) {
				n.Pending = slices.DeleteFunc(slices.Clone(n.Pending), func(k string) bool { return k == kind })
				changed = true
			}
			if len(n.Pending) > 0 {
				out = append(out, n)
			}
		}
		if !changed {
			return errNoChange
		}
		s.AlertOutbox = out
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		d.log.Warn("could not update the alert outbox", "err", err)
	}
}

// ---- Local API

// alertList is GET /v1/alerts.
func (d *Daemon) alertList() localapi.AlertList {
	st := d.store.Get()
	out := localapi.AlertList{Active: []localapi.Alert{}, Destinations: []localapi.AlertDestination{}, Pending: len(st.AlertOutbox),
		Dropped: int(d.alerts.dropped.Load())}
	for _, p := range st.Pairings {
		out.Active = append(out.Active, alertsOf(p)...)
	}
	// A set's own alerts (backup_old, local_corrupt, §19.9.1) belong to
	// no partner: partner_id and partner are "".
	for _, b := range st.Sets {
		for _, a := range b.Run.ActiveAlerts {
			out.Active = append(out.Active, localapi.Alert{Condition: a.Condition, Repository: a.Repository, Since: a.Since, Message: a.Message})
		}
	}
	for _, kind := range alertDests {
		snd, err := d.senderFor(kind, st.Settings.Alerts)
		if snd == nil && err == nil {
			continue
		}
		ad := localapi.AlertDestination{Kind: kind}
		if snd != nil {
			ad.Target = snd.Target()
		}
		for _, n := range st.AlertOutbox {
			if slices.Contains(n.Pending, kind) {
				ad.Pending++
			}
		}
		d.alerts.mu.Lock()
		ds := d.alerts.dests[kind]
		ad.LastOK, ad.LastError = ds.lastOK, ds.lastErr
		d.alerts.mu.Unlock()
		if err != nil {
			ad.LastError = err.Error()
		}
		out.Destinations = append(out.Destinations, ad)
	}
	return out
}

// testAlert is POST /v1/alerts/test: one test notification to every
// configured destination, now, outside the outbox.
func (d *Daemon) testAlert(ctx context.Context) (localapi.AlertTestResult, error) {
	st := d.store.Get()
	id, err := state.NewID()
	if err != nil {
		return localapi.AlertTestResult{}, err
	}
	n := alert.NewTest(id, st.DisplayName, d.now())
	res := localapi.AlertTestResult{Results: []localapi.AlertTestDelivery{}}
	for _, kind := range alertDests {
		snd, err := d.senderFor(kind, st.Settings.Alerts)
		if snd == nil && err == nil {
			continue
		}
		r := localapi.AlertTestDelivery{Kind: kind}
		if err == nil {
			r.Target = snd.Target()
			sctx, cancel := context.WithTimeout(ctx, alertDeliveryTimeout)
			err = snd.Send(sctx, n)
			cancel()
		}
		if err != nil {
			r.Error = err.Error()
		} else {
			r.OK = true
		}
		res.Results = append(res.Results, r)
	}
	if len(res.Results) == 0 {
		return res, badRequest("no alert destination is configured; set one with bwf settings --alert-webhook URL or --alert-smtp-host ...")
	}
	return res, nil
}

// ---- Settings

// alertSettingsOf is the GET form of the alert settings: the webhook URL
// and the SMTP password are never included.
func alertSettingsOf(a state.AlertSettings) *localapi.AlertSettings {
	unreach := int64(a.UnreachableAfter / time.Second)
	snap := int64(a.SnapshotMaxAge / time.Second)
	pct := a.QuotaPercent
	burst := a.HoldBurstPercent
	burstBytes, burstSnaps, burstWeek, lead := a.HoldBurstBytes, a.HoldBurstSnapshots, a.HoldBurstWeekPercent, a.GraceLeadDays()
	devDays := a.DeviceBackupOldDays
	port := int(a.SMTP.Port)
	if port == 0 {
		port = state.DefaultSMTPPort
	}
	host, user, from, to, insecure := a.SMTP.Host, a.SMTP.Username, a.SMTP.From, a.SMTP.To, a.SMTP.Insecure
	return &localapi.AlertSettings{
		Webhook: alert.RedactURL(a.WebhookURL.Reveal()),
		SMTP: &localapi.SMTPSettings{
			Host: &host, Port: &port, Username: &user, From: &from, To: &to, Insecure: &insecure,
			PasswordSet: !a.SMTP.Password.IsZero(),
		},
		UnreachableAfterS: &unreach,
		SnapshotMaxAgeS:   &snap,
		QuotaPercent:      &pct,
		HoldBurstPercent:  &burst,

		HoldBurstBytes:       &burstBytes,
		HoldBurstSnapshots:   &burstSnaps,
		HoldBurstWeekPercent: &burstWeek,
		GraceEndingLeadDays:  &lead,
		DeviceBackupOldDays:  &devDays,
	}
}

// applyAlertSettings validates req against cur and returns the new
// settings. Nothing is changed when it returns an error. Errors never
// contain the webhook URL or the password.
func applyAlertSettings(cur state.AlertSettings, req *localapi.AlertSettings) (state.AlertSettings, error) {
	next := cur
	if req.WebhookURL != nil {
		u := strings.TrimSpace(*req.WebhookURL)
		if u != "" {
			if err := alert.ValidateWebhookURL(u); err != nil {
				return cur, badRequest(err.Error())
			}
		}
		next.WebhookURL = state.SecretString(u)
	}
	secs := func(name string, v *int64, dst *time.Duration) error {
		if v == nil {
			return nil
		}
		if *v < 0 || *v > 10*365*24*3600 {
			return badRequest(name + " must be from 0 (off) to 315360000 seconds")
		}
		*dst = time.Duration(*v) * time.Second
		return nil
	}
	if err := secs("unreachable_after_s", req.UnreachableAfterS, &next.UnreachableAfter); err != nil {
		return cur, err
	}
	if err := secs("snapshot_max_age_s", req.SnapshotMaxAgeS, &next.SnapshotMaxAge); err != nil {
		return cur, err
	}
	if req.QuotaPercent != nil {
		if *req.QuotaPercent < 0 || *req.QuotaPercent > 100 {
			return cur, badRequest("quota_percent must be from 0 (off) to 100")
		}
		next.QuotaPercent = *req.QuotaPercent
	}
	if req.HoldBurstPercent != nil {
		if *req.HoldBurstPercent < 0 || *req.HoldBurstPercent > 100 {
			return cur, badRequest("hold_burst_percent must be from 0 (off) to 100")
		}
		next.HoldBurstPercent = *req.HoldBurstPercent
	}
	// The burst additions and the grace lead (contracts §23.3.1, §23.6.2).
	if b := req.HoldBurstBytes; b != nil {
		if *b != 0 && (*b < state.MinHoldBurstBytes || *b > state.MaxHoldBurstBytes) {
			return cur, badRequest(fmt.Sprintf("hold_burst_bytes must be 0 (off) or from %d (1 MiB) to %d", state.MinHoldBurstBytes, int64(state.MaxHoldBurstBytes)))
		}
		next.HoldBurstBytes = *b
	}
	if n := req.HoldBurstSnapshots; n != nil {
		if *n < 0 || *n > state.MaxHoldBurstSnapshots {
			return cur, badRequest(fmt.Sprintf("hold_burst_snapshots must be from 0 (off) to %d", state.MaxHoldBurstSnapshots))
		}
		next.HoldBurstSnapshots = *n
	}
	if w := req.HoldBurstWeekPercent; w != nil {
		if *w < 0 || *w > 100 {
			return cur, badRequest("hold_burst_week_percent must be from 0 (off) to 100")
		}
		next.HoldBurstWeekPercent = *w
	}
	if n := req.DeviceBackupOldDays; n != nil {
		if *n < 0 || *n > state.MaxDeviceBackupOldDays {
			return cur, badRequest(fmt.Sprintf("device_backup_old_days must be from 0 (off) to %d", state.MaxDeviceBackupOldDays))
		}
		next.DeviceBackupOldDays = *n
	}
	if g := req.GraceEndingLeadDays; g != nil {
		if *g < state.MinGraceEndingLeadDays || *g > state.MaxGraceEndingLeadDays {
			return cur, badRequest(fmt.Sprintf("grace_ending_lead_days must be from %d to %d", state.MinGraceEndingLeadDays, state.MaxGraceEndingLeadDays))
		}
		next.GraceEndingLeadDays = *g
	}
	if r := req.SMTP; r != nil {
		sm := &next.SMTP
		if r.Host != nil {
			h := strings.TrimSpace(*r.Host)
			if strings.ContainsAny(h, " /@") || len(h) > 253 {
				return cur, badRequest("invalid SMTP host: use a host name or an IP address")
			}
			sm.Host = h
		}
		if r.Port != nil {
			if *r.Port < 1 || *r.Port > 65535 {
				return cur, badRequest("invalid SMTP port: use 1 to 65535 (587 for STARTTLS, 465 for TLS)")
			}
			sm.Port = uint16(*r.Port)
		}
		if r.Username != nil {
			sm.Username = strings.TrimSpace(*r.Username)
		}
		if r.Password != nil {
			sm.Password = state.SecretString(*r.Password)
		}
		if r.From != nil {
			f := strings.TrimSpace(*r.From)
			if f != "" {
				addr, err := alert.ParseSender(f)
				if err != nil {
					return cur, badRequest("invalid SMTP from address: use one email address")
				}
				f = addr
			}
			sm.From = f
		}
		if r.To != nil {
			t := strings.TrimSpace(*r.To)
			if t != "" {
				list, err := alert.ParseRecipients(t)
				if err != nil {
					return cur, badRequest("invalid SMTP to address: use one or more email addresses, separated by commas")
				}
				t = strings.Join(list, ", ")
			}
			sm.To = t
		}
		if r.Insecure != nil {
			sm.Insecure = *r.Insecure
		}
		if sm.Insecure && sm.Host != "" && !alert.IsLoopbackHost(sm.Host) {
			return cur, badRequest("insecure (unencrypted) SMTP is only allowed to this machine (localhost, 127.0.0.1, ::1); it exists for tests")
		}
	}
	return next, nil
}

// observeEnded evaluates an unpaired pairing (contracts §22.3.4, §22.9):
// only the lifecycle alerts and the two hold burst alerts.
func (d *Daemon) observeEnded(st *state.State, p state.Pairing, now time.Time) pairingObservation {
	po := pairingObservation{gone: map[alert.Key]string{}}
	cfg := d.alertSettings(st) // the overrides applied (contracts §23.6.3)
	po.obs = d.lifecycleObservations(st, p, now)
	if d.storage != nil {
		if r := d.storage.Repo(p.ID); r != nil {
			as := r.Status()
			po.obs = append(po.obs, d.theirBurstObservations(cfg, p, &as, now)...)
		}
	}
	if m := d.managerFor(p.ID); m != nil {
		if report, _, _ := m.reportSnapshot(); report != nil {
			known := append([]string{defaultRepo}, p.Unpair.DroppedSets...)
			po.obs = append(po.obs, myBurstObservations(cfg, st, p, report, known)...)
		}
	}
	return po
}
