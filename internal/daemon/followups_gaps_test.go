package daemon

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/storage"
)

// Test gaps found by the review of the owner follow-ups (contracts §23.3, §23.4, §23.6, §23.2.5).

// TestFirstHoldValueAfterUpgrade: Bob's box first plays a box older than
// S3 (no POST /v1/hold), so Alice's box cannot push; she shortens her
// hold to 7 days. Once Bob's box is upgraded, her first push is the first
// value his box learns. Bob's box holds none of her data, so 7 days apply
// there at once (contracts §25.6, which replaced §23.4's first-value
// rule; M7's rule would make it wait 30 days).
// TestFirstHoldValueAfterUpgradeWithData is the case §23.4 differed on.
func TestFirstHoldValueAfterUpgrade(t *testing.T) {
	t.Parallel()
	a, b, _ := followPair(t, nil, func(c *Config) { c.HoldUnsupported = true })
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 7}); err != nil {
		t.Fatal(err)
	}
	if q, _ := b.d.store.Get().Pairing(alice); q.Hold.Theirs.Known {
		t.Fatalf("setup: Bob's server learned a value without POST /v1/hold: %+v", q.Hold.Theirs)
	}
	b.stop()
	b.cfg.HoldUnsupported = false
	b.start()
	pollUntil(t, 60*time.Second, "Bob's server learns Alice's first value", func() bool {
		q, _ := b.d.store.Get().Pairing(alice)
		return q.Hold.Theirs.Known
	})
	q, _ := b.d.store.Get().Pairing(alice)
	if r := q.Hold.Theirs; r.Value.Days != 7 || r.Pending != nil {
		t.Fatalf("Alice's first value on Bob's server: %+v", r)
	}
}

// TestFirstHoldValueAfterUpgradeWithData: as above, but Bob's box
// already holds Alice's data when it learns her first value: the 7 days
// wait for the old 30 (contracts §25.6.2: after the first data even the
// first value learned follows C1..C3; §23.4 applied it at once).
func TestFirstHoldValueAfterUpgradeWithData(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, nil, func(c *Config) { c.HoldUnsupported = true })
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	data, name := blob("before the push", 3000)
	if code, st := call(t, fwd, "POST", "/data/"+name, data); code != 200 {
		t.Fatalf("save: %s", st)
	}
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 7}); err != nil {
		t.Fatal(err)
	}
	b.stop()
	b.cfg.HoldUnsupported = false
	b.start()
	pollUntil(t, 60*time.Second, "Bob's server learns Alice's first value", func() bool {
		q, _ := b.d.store.Get().Pairing(alice)
		return q.Hold.Theirs.Known
	})
	q, _ := b.d.store.Get().Pairing(alice)
	if q.Hold.FirstDataAt.IsZero() {
		t.Fatal("Bob's server did not record Alice's first data")
	}
	if r := q.Hold.Theirs; r.Value.Days != 30 || r.Pending == nil || r.Pending.Value.Days != 7 {
		t.Fatalf("Alice's first value on Bob's server, after her data: %+v", r)
	}
}

// TestGraceLeadMovesAlert: the grace_ending_* lead comes from
// alerts.grace_ending_lead_days, and --alert-grace-lead wins over it
// (contracts §23.6): the alert is off just outside the lead in force and
// on just inside it.
func TestGraceLeadMovesAlert(t *testing.T) {
	t.Parallel()
	d := lcDaemon()
	a := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	p := unpairedPairing(a, 30) // deleted at a + 30 days
	day := 24 * time.Hour
	theirs := func(st *state.State, daysLeft float64) alert.Reading {
		now := a.Add(30*day - time.Duration(daysLeft*float64(day)))
		return readings(d.lifecycleObservations(st, p, now))[alert.Key{Condition: alert.GraceEndingTheirData}].Reading
	}
	st := &state.State{}
	st.Settings.Alerts.GraceEndingLeadDays = 12
	if r := theirs(st, 12.5); r != alert.Off {
		t.Errorf("setting 12 days, 12.5 days left: %v", r)
	}
	if r := theirs(st, 11.5); r != alert.On {
		t.Errorf("setting 12 days, 11.5 days left: %v", r)
	}
	three := 3
	d.cfg.AlertOverrides = AlertOverrides{GraceLeadDays: &three, GraceLeadSource: SourceFlag}
	if r := theirs(st, 3.5); r != alert.Off {
		t.Errorf("flag 3 days, 3.5 days left: %v", r)
	}
	if r := theirs(st, 2.5); r != alert.On {
		t.Errorf("flag 3 days, 2.5 days left: %v", r)
	}
}

// TestUnreachableOverride: --alert-unreachable (here through its
// variable) changes when the unreachable alert starts, not only the
// settings view (contracts §23.6.3). With 2 s in force and 3 days stored,
// a stopped partner raises it within seconds; without the override the
// stored 3 days apply and it clears.
func TestUnreachableOverride(t *testing.T) {
	t.Parallel()
	two := 2 * time.Second
	w := newEchoWorld(t)
	a := w.newBox("Alice", func(c *Config) {
		m5Config(nil)(c)
		c.AlertOverrides = AlertOverrides{UnreachableAfter: &two, UnreachableSource: SourceEnv}
	})
	b := w.newBox("Bob", m5Config(nil))
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	if st := a.d.store.Get().Settings.Alerts; st.UnreachableAfter != 3*24*time.Hour {
		t.Fatalf("setup: stored unreachable_after %v", st.UnreachableAfter)
	}
	active := func() bool {
		l, err := a.api.Alerts(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range l.Active {
			if x.Condition == alert.Unreachable {
				return true
			}
		}
		return false
	}
	b.stop()
	pollUntil(t, 30*time.Second, "the unreachable alert under the 2 s override", active)
	a.stop()
	a.cfg.AlertOverrides = AlertOverrides{}
	a.start()
	pollUntil(t, 30*time.Second, "the alert off under the stored 3 days", func() bool { return !active() })
}

// TestAcceptForwarderPort: the accepting box allocates its forwarder
// port from its own stored forwarder_first_port (no flag), as the
// inviting box does (contracts §23.6.2).
func TestAcceptForwarderPort(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	port := freePort(t)
	if _, err := b.api.UpdateSettings(context.Background(), localapi.Settings{ForwarderFirstPort: &port}); err != nil {
		t.Fatal(err)
	}
	pairBoxes(t, a, b)
	if got := b.onlyPartner().Forwarder; !strings.HasSuffix(got, ":"+strconv.Itoa(int(port))) {
		t.Fatalf("Bob's forwarder %s, want port %d", got, port)
	}
}

// TestAreaRemovalFromReport: after an end and delete, (c), whose notice
// push fails, the friend learns the area removal from the status report
// of the deleted area (contracts §23.2.5 "Fallback").
func TestAreaRemovalFromReport(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, func(c *Config) { c.hooks.refuseRemovalPush = true }, nil)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	data, name := blob("report-area", 5000)
	call(t, fwd, "POST", "/data/"+name, data)
	p, _ := b.api.Partner(ctx, alice)
	if _, err := b.api.DeleteNow(ctx, alice, localapi.DeleteNowRequest{Through: &p.Hold.AsOf}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 60*time.Second, "Alice learns the area removal from the report", func() bool {
		p, _ := a.api.Partner(ctx, bob)
		return p.RemovedByPartner != nil && p.RemovedByPartner.Kind == state.RemovalArea && p.RemovedByPartner.PairingEnded
	})
	if p, _ := b.api.Partner(ctx, alice); len(p.Removals) != 1 || p.Removals[0].Notified != localapi.RemovalNotifiedPending {
		t.Fatalf("Bob's record: %+v", p.Removals)
	}
}

// TestBurstStartsAndClearsOnce: while the burst condition holds, a change
// of the criterion that makes it hold (24-hour share, then the fixed
// amount, then the week window) is no new alert: one started and one
// cleared edge per key, the first message kept (contracts §23.3.2).
func TestBurstStartsAndClearsOnce(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	d := lcDaemon()
	d.timing.HoldBurstWindow, d.timing.HoldBurstWeekWindow = 24*time.Hour, 7*24*time.Hour
	cfg := state.AlertSettings{HoldBurstPercent: 20, HoldBurstBytes: 10 << 30, HoldBurstSnapshots: 100, HoldBurstWeekPercent: 20}
	p := state.Pairing{ID: strings.Repeat("b", 32), PartnerDisplayName: "Bob", Hold: state.NewHold(time.Now().Add(-time.Hour))}
	steps := []struct {
		name          string
		moved, served int64
		week          int64
		want          burstCriterion
	}{
		{"24-hour share", 60 * mib, 40 * mib, 60 * mib, burstPct24},
		{"fixed amount", 10 << 30, 1 << 40, 10 << 30, burstBytes24},
		{"week window", 0, 70 * mib, 30 * mib, burstPct7},
		{"nothing", 0, 1 << 40, 0, burstNone},
	}
	var active []alert.Active
	edges := map[alert.Key][]string{}
	now := time.Now()
	for i, s := range steps {
		c := burstCounts{movedB: s.moved, servedB: s.served, weekB: s.week, weekKnown: true, repo: true}
		if got := burstWhich(cfg, c); got != s.want {
			t.Fatalf("%s: criterion %v, want %v", s.name, got, s.want)
		}
		area := &storage.AreaStatus{Repositories: []storage.Status{{ID: defaultRepo, MovedBytes: s.moved, UsedBytes: uint64(s.served), WeekMovedBytes: s.week}}}
		var es []alert.Edge
		active, es = alert.Diff(active, d.theirBurstObservations(cfg, p, area, now.Add(time.Duration(i)*time.Minute)), now.Add(time.Duration(i)*time.Minute))
		for _, e := range es {
			edges[e.Key] = append(edges[e.Key], e.State)
		}
		if i == 2 && (len(active) != 2 || !strings.Contains(active[0].Message, "%")) {
			t.Errorf("the first message is not kept: %+v", active)
		}
	}
	if len(edges) != 2 {
		t.Fatalf("edges: %v", edges)
	}
	for k, es := range edges {
		if len(es) != 2 || es[0] != alert.Started || es[1] != alert.Cleared {
			t.Errorf("%v: %v, want one started and one cleared", k, es)
		}
	}
}
