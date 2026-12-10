package daemon

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/state"
)

// Regression tests for the M5 review findings on the liveness ping.

// TestLivenessSurvivesBusyStore: the partner's state store is busy (a
// state write stuck behind slow disk writeback) for many liveness
// intervals. The ping is a hello, and the partner's hello handler must not
// wait for the store, so the ping keeps being answered and the working
// tunnel is not declared down.
func TestLivenessSurvivesBusyStore(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", m5Config(nil))
	b := w.newBox("Bob", m5Config(nil))
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	m := a.manager(t, a.onlyPartner().ID)
	before := len(eventsOf(t, a, evDisconnected))

	// Hold Bob's store for 4 s: 3 misses at 0.5 s + 0.3 s would declare
	// the tunnel down after about 1.5 s if the answers waited for it.
	held, release := make(chan struct{}), make(chan struct{})
	go b.d.store.Update(func(*state.State) error {
		close(held)
		<-release
		return errNoChange
	})
	<-held
	released := false
	unblock := func() {
		if !released {
			released = true
			close(release)
		}
	}
	t.Cleanup(unblock)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if up, _ := m.tunnelUp(); !up {
			unblock()
			t.Fatal("Alice declared the tunnel down while Bob's store was busy")
		}
		time.Sleep(100 * time.Millisecond)
	}
	unblock()
	if got := eventsOf(t, a, evDisconnected); len(got) != before {
		t.Fatalf("disconnected events while Bob's store was busy: %+v", got)
	}
	if a.onlyPartner().Connection != localapi.Connected {
		t.Fatal("Alice not connected after Bob's store was released")
	}
}

// TestOnHelloRecordsSoftware: a changed software string in a partner's
// hello still reaches the state (written after the answer), and an
// unchanged one writes nothing.
func TestOnHelloRecordsSoftware(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	id := a.onlyPartner().ID
	// Bob's own hellos keep arriving with the real string and can write
	// it back between this hello and the check: send it again each time.
	pollUntil(t, 15*time.Second, "the new software string stored", func() bool {
		a.d.onHello(id, control.HelloRequest{Software: "bwf/9.9.9", ControlVersions: []int{1}}, 1)
		return pairingOf(t, a).PartnerSoftware == "bwf/9.9.9"
	})
}

// TestApplyKeepsWorkingPathAfterLivenessDown: while the liveness mark is
// set (tunnelUp false until the next successful hello), a handshake newer
// than the mark proves that the path works, so a new partner blob is not
// installed over it (contracts §13.3). A handshake older than the mark
// does not: then the addresses are installed, as the down-path needs.
func TestApplyKeepsWorkingPathAfterLivenessDown(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	slow := func(c *Config) {
		m5Config(nil)(c)
		// waitTunnelDown must not notice the mark set by hand below and
		// run the down-path while the test calls apply itself.
		c.Timing.UpPoll = time.Hour
	}
	a := w.newBox("Alice", slow)
	b := w.newBox("Bob", slow)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	// Bob stays up, so Alice's liveness pings are answered and do not
	// touch the mark; only the connectivity check's hello clears it, and
	// that check has finished.
	m := a.manager(t, a.onlyPartner().ID)
	// Let Alice's fetch loop settle first. It parks for UpPoll (an hour
	// here) only once it sees the tunnel up; a FetchChecking timer armed
	// while the tunnel was still coming up fires once more, and if the
	// mark set below is in place then, that fetch calls apply with the
	// blob's own addresses (when nothing was installed yet) and installs
	// them besides the test's call (seen under load: installs 0 -> 2).
	// After FetchChecking, plus FirstInstallYield for an apply already
	// under way, plus slack for a loaded host, the loop is parked.
	time.Sleep(a.d.timing.FetchChecking + a.d.timing.FirstInstallYield + 2*time.Second)
	if up, _ := m.tunnelUp(); !up {
		t.Fatal("the tunnel went down while the fetch loop settled")
	}
	m.mu.Lock()
	installed := append([]netip.AddrPort(nil), m.installed...)
	m.mu.Unlock()
	bogus := pairing.Candidate{Addr: "127.0.0.2:9", Source: pairing.SourceObserved}
	var cands []pairing.Candidate
	for _, ap := range installed {
		cands = append(cands, pairing.Candidate{Addr: ap.String(), Source: pairing.SourceObserved})
	}
	cands = append(cands, bogus)
	ctx := context.Background()

	setMark := func(at time.Time) {
		m.mu.Lock()
		m.liveDown, m.liveDownAt = downByLiveness, at
		m.mu.Unlock()
	}
	t.Cleanup(func() {
		m.mu.Lock()
		m.liveDown = ""
		m.mu.Unlock()
	})
	installs := func() int { return len(eventsOf(t, a, evInstalled)) }

	// The mark was set a minute ago; the handshake of the connection is
	// newer: the path works, nothing is installed.
	setMark(time.Now().Add(-time.Minute))
	if up, _ := m.tunnelUp(); up {
		t.Fatal("tunnelUp is true with the liveness mark set")
	}
	n := installs()
	m.apply(ctx, cands)
	if got := installs(); got != n {
		ps, err := a.d.tun.PeerStats(m.pub)
		t.Fatalf("a new blob was installed over a working path (handshake newer than the liveness mark; last handshake %s, err %v)",
			ps.LastHandshake.Format(time.RFC3339Nano), err)
	}

	// The mark is newer than the last handshake: the path is not proven,
	// so the addresses are installed.
	mark := time.Now()
	setMark(mark)
	m.apply(ctx, cands)
	if got := installs(); got != n+1 {
		ps, err := a.d.tun.PeerStats(m.pub)
		t.Fatalf("installs %d -> %d: want one install when no handshake followed the mark (mark %s, last handshake %s, err %v)",
			n, got, mark.Format(time.RFC3339Nano), ps.LastHandshake.Format(time.RFC3339Nano), err)
	}
}

// TestTrimOutbox: over the limit, a "started" and its "cleared" both still
// pending for a destination cancel out there (but never the notice first
// in line, which may be in flight, and never a "cleared" whose "started"
// is no longer pending); only then are the oldest dropped.
func TestTrimOutbox(t *testing.T) {
	t.Parallel()
	both := []string{state.DestWebhook, state.DestEmail}
	notice := func(id int, partner, cond, st string, pending ...string) state.AlertNotice {
		return state.AlertNotice{ID: testID(id), PartnerID: partner, Condition: cond, State: st, Pending: pending}
	}
	ids := func(out []state.AlertNotice) []int {
		var r []int
		for _, n := range out {
			var x int
			fmt.Sscanf(n.ID, "%x", &x)
			r = append(r, x)
		}
		return r
	}
	in := []state.AlertNotice{
		notice(1, "p1", alert.Unreachable, state.AlertStarted, both...), // head: kept
		notice(2, "p1", alert.Unreachable, state.AlertCleared, both...),
		notice(3, "p2", alert.QuotaMyData, state.AlertCleared, state.DestWebhook), // its started was sent: kept
		notice(4, "p2", alert.QuotaMyData, state.AlertStarted, both...),
		notice(5, "p2", alert.QuotaMyData, state.AlertCleared, state.DestEmail), // cancels 4 for email only
		notice(6, "p3", alert.Unreachable, state.AlertStarted, both...),
	}
	orig := fmt.Sprint(in)
	out, dropped := trimOutbox(in, 4)
	if fmt.Sprint(in) != orig {
		t.Fatal("trimOutbox modified its input")
	}
	// 1 and 2 cannot cancel (1 is first in line for both destinations);
	// 4 and 5 cancel for email, so 5 goes and 4 keeps the webhook. That
	// leaves 5 notices, one over the limit: the oldest is dropped.
	if got := ids(out); !slices.Equal(got, []int{2, 3, 4, 6}) || dropped != 1 {
		t.Fatalf("kept %v, dropped %d; want [2 3 4 6] and 1 dropped", got, dropped)
	}
	if !slices.Equal(out[2].Pending, []string{state.DestWebhook}) {
		t.Fatalf("notice 4 pending %v, want only the webhook (cancelled for email)", out[2].Pending)
	}

	// Under the limit nothing changes.
	if out, dropped := trimOutbox(in, 10); len(out) != len(in) || dropped != 0 {
		t.Fatalf("under the limit: %d kept, %d dropped", len(out), dropped)
	}

	// Pairs behind the head cancel, so nothing has to be dropped.
	in = []state.AlertNotice{
		notice(1, "p1", alert.Unreachable, state.AlertStarted, state.DestWebhook),
		notice(2, "p2", alert.QuotaMyData, state.AlertStarted, state.DestWebhook),
		notice(3, "p2", alert.QuotaMyData, state.AlertCleared, state.DestWebhook),
		notice(4, "p1", alert.Unreachable, state.AlertCleared, state.DestWebhook),
	}
	if out, dropped := trimOutbox(in, 2); !slices.Equal(ids(out), []int{1, 4}) || dropped != 0 {
		t.Fatalf("kept %v, dropped %d; want [1 4], none dropped", ids(out), dropped)
	}
}

// TestUnreachableThreshold: the "unreachable" alert starts only once the
// partner has been away for unreachable_after, not as soon as it is not
// connected; it is unknown while the first check of a run is going on.
func TestUnreachableThreshold(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	cfg := state.DefaultAlertSettings() // 3 days
	for _, c := range []struct {
		name               string
		connected, checked bool
		away               time.Duration
		want               alert.Reading
	}{
		{"just under the threshold", false, true, cfg.UnreachableAfter - time.Second, alert.Off},
		{"at the threshold", false, true, cfg.UnreachableAfter, alert.On},
		{"well over", false, true, 10 * 24 * time.Hour, alert.On},
		{"a short blip", false, true, time.Minute, alert.Off},
		{"connected", true, true, 10 * 24 * time.Hour, alert.Off},
		{"first check still running", false, false, 10 * 24 * time.Hour, alert.Unknown},
	} {
		o := unreachableObservation(cfg, "Bob", c.connected, c.checked, now.Add(-c.away), now)
		if o.Reading != c.want || o.Key.Condition != alert.Unreachable {
			t.Errorf("%s: %+v, want reading %v", c.name, o, c.want)
		}
		if o.Reading == alert.On && !strings.Contains(o.Message, "Bob has not been reachable for") {
			t.Errorf("%s: message %q", c.name, o.Message)
		}
	}
	off := cfg
	off.UnreachableAfter = 0
	if o := unreachableObservation(off, "Bob", false, true, now.Add(-30*24*time.Hour), now); o.Reading != alert.Off {
		t.Errorf("turned off: %+v", o)
	}
}

// TestQuotaHysteresis: a quota alert starts at the threshold and, once
// active, clears only below the threshold minus quotaClearMargin, so a
// repository hovering at the threshold does not start and clear it around
// every backup.
func TestQuotaHysteresis(t *testing.T) {
	t.Parallel()
	const f = "%s %d%% %s %s"
	obs := func(used uint64, active bool) alert.Reading {
		return quotaObservation(alert.QuotaTheirData, "default", used, 1000, 90, active, f, "Bob").Reading
	}
	if obs(899, false) != alert.Off || obs(900, false) != alert.On {
		t.Error("start threshold is not 90 %")
	}
	if obs(895, true) != alert.On || obs(880, true) != alert.On {
		t.Error("an active alert cleared within the margin")
	}
	if obs(879, true) != alert.Off {
		t.Error("an active alert did not clear below 88 %")
	}
	// Absurd partner numbers give a bounded percentage.
	o := quotaObservation(alert.QuotaMyData, "default", 1<<62, 1, 90, false, f, "Bob")
	if o.Reading != alert.On || !strings.HasPrefix(o.Message, "Bob 999% ") {
		t.Errorf("huge usage: %+v", o)
	}
}

// TestMyDataObservations: the "my data" conditions come from the
// partner's report, but only for repositories this box knows ("default"
// and its own sets there, contracts §19.7), so a partner cannot grow the
// state with made-up ids; the quota alert is pairing-wide, on the
// report's totals against the smaller of the reported and the agreed
// quota; and a last snapshot time in the future is not believed.
func TestMyDataObservations(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	cfg := state.DefaultAlertSettings()
	p := state.Pairing{PartnerDisplayName: "Bob", QuotaReceivedBytes: 1000, FirstConnectedAt: now.Add(-time.Hour)}
	recent := now.Add(-time.Hour)
	report := &control.StatusResponse{Repositories: []control.RepoStatus{
		{ID: "made-up-1", Initialized: true, UsedBytes: 450, QuotaBytes: 1_000_000},
		{ID: "default", Initialized: true, UsedBytes: 500, QuotaBytes: 1_000_000, LastSnapshotAt: &recent},
		{ID: "made-up-2", Initialized: true},
	}}
	obs, seen := myDataObservations(cfg, &state.State{}, p, report, now)
	if !slices.Equal(seen, []string{"my_data/default"}) {
		t.Errorf("seen = %v", seen)
	}
	reading := map[alert.Key]alert.Reading{}
	for _, o := range obs {
		if o.Key.Repository != "default" && o.Key.Repository != "" {
			t.Errorf("observation for an unknown repository: %+v", o)
		}
		reading[o.Key] = o.Reading
	}
	// quota, snapshot_old, not_initialized and (M5b slice 2)
	// scrub_corrupt_my_data, unknown without a scrub report.
	if len(obs) != 4 {
		t.Errorf("observations = %+v", obs)
	}
	if r := reading[alert.Key{Condition: alert.ScrubCorruptMyData, Repository: "default"}]; r != alert.Unknown {
		t.Errorf("scrub without a report: %v, want unknown", r)
	}
	// 950 (the M5-style total: the entries summed) of the agreed 1000 is
	// over 90 %, whatever the partner claims.
	if r := reading[alert.Key{Condition: alert.QuotaMyData, Repository: ""}]; r != alert.On {
		t.Errorf("quota against the agreed quota: %v, want on", r)
	}
	if r := reading[alert.Key{Condition: alert.SnapshotOld, Repository: "default"}]; r != alert.Off {
		t.Errorf("snapshot an hour old: %v, want off", r)
	}

	// A snapshot "a year from now" cannot keep the alert off (or clear it).
	future := now.Add(365 * 24 * time.Hour)
	if o := snapshotObservation(cfg, p, "default", true, &future, now); o.Reading != alert.Unknown {
		t.Errorf("snapshot in the future: %+v, want unknown", o)
	}
	skew := now.Add(time.Minute) // a little clock skew is fine
	if o := snapshotObservation(cfg, p, "default", true, &skew, now); o.Reading != alert.Off {
		t.Errorf("snapshot a minute ahead: %+v, want off", o)
	}
	if got := agreedQuota(0, 1000); got != 1000 {
		t.Errorf("agreedQuota(0, 1000) = %d", got)
	}
}

// TestFutureSnapshotWarning: the dashboard warns about a reported last
// snapshot in the future.
func TestFutureSnapshotWarning(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	future := now.Add(48 * time.Hour)
	v := localapi.DataView{Repositories: []localapi.RepoStatus{{ID: "default", Initialized: true, QuotaBytes: 10, LastSnapshotAt: &future}}}
	ws := warningsFor(localapi.SideMyData, "Bob", v, false, 90, now)
	if len(ws) != 1 || ws[0].Code != localapi.WarnSnapshotInFuture {
		t.Fatalf("warnings = %+v", ws)
	}
}

// TestLivenessJitter: runLiveness spaces its pings by the jitter
// function's result, and the production wiring uses the real ±10 %
// jitter, so that many partners' pings do not run in step.
func TestLivenessJitter(t *testing.T) {
	t.Parallel()
	var waits []time.Duration
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fired := make(chan time.Time, 1)
	pings := 0
	runLiveness(ctx, livenessDeps{
		interval: 25 * time.Second, timeout: 10 * time.Second, misses: 3,
		now: func() time.Time { return time.Unix(0, 0) },
		after: func(d time.Duration) <-chan time.Time {
			waits = append(waits, d)
			fired <- time.Time{}
			return fired
		},
		jitter:    func(d time.Duration) time.Duration { return d + 7*time.Millisecond },
		connected: func() bool { return true },
		ping: func(context.Context) error {
			if pings++; pings == 3 {
				cancel()
			}
			return nil
		},
		reply: func(error) {},
		down:  func(string) {},
	})
	for i, w := range waits {
		if w != 25*time.Second+7*time.Millisecond {
			t.Fatalf("wait %d = %v: not passed through the jitter function", i, w)
		}
	}

	m := &manager{d: &Daemon{timing: DefaultTiming()}}
	deps := m.livenessDeps()
	if deps.interval != 25*time.Second || deps.timeout != 10*time.Second || deps.misses != 3 {
		t.Fatalf("production liveness values %v %v %d", deps.interval, deps.timeout, deps.misses)
	}
	distinct := map[time.Duration]bool{}
	for range 50 {
		j := deps.jitter(deps.interval)
		if j < 22500*time.Millisecond || j > 27500*time.Millisecond {
			t.Fatalf("jitter(25s) = %v, outside ±10 %%", j)
		}
		distinct[j] = true
	}
	if len(distinct) < 10 {
		t.Fatalf("the production liveness jitter barely varies: %d distinct values in 50", len(distinct))
	}
}

// TestNotInitializedAlert: once a repository has been seen initialised
// (recorded in initialized_seen, which survives a restart), its config
// file disappearing starts the "not initialised" alert on both boxes, the
// backing-up box (not_initialized_my_data, from the partner's report) and
// the storing box (not_initialized_their_data, from its own disk); the
// file coming back clears both, once each. Nothing else is sent.
func TestNotInitializedAlert(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", m5Config(nil))
	b := w.newBox("Bob", m5Config(nil))
	inv, err := a.api.CreateInvite(context.Background(), 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(context.Background(), inv.Invite, 1_000_000); err != nil {
		t.Fatal(err)
	}
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)

	whA, whB := newWebhookReceiver(t, 0), newWebhookReceiver(t, 0)
	hour := int64(3600)
	for _, c := range []struct {
		box *testBox
		url string
	}{{a, whA.URL}, {b, whB.URL}} {
		url := c.url
		if _, err := c.box.api.UpdateSettings(context.Background(), localapi.Settings{Alerts: &localapi.AlertSettings{
			WebhookURL: &url, UnreachableAfterS: &hour,
		}}); err != nil {
			t.Fatal(err)
		}
	}

	fwd := a.onlyPartner().Forwarder
	if code, st := call(t, fwd, "POST", "/?create=true", nil); code != 200 {
		t.Fatalf("create: %s", st)
	}
	if code, st := call(t, fwd, "POST", "/config", []byte("not really a config")); code != 200 {
		t.Fatalf("config: %s", st)
	}
	pollUntil(t, 15*time.Second, "both servers saw the repository initialised", func() bool {
		return slices.Contains(pairingOf(t, a).Health.InitializedSeen, "my_data/default") &&
			slices.Contains(pairingOf(t, b).Health.InitializedSeen, "their_data/default")
	})

	// Both restart: what was seen is kept in state.json.
	a.stop()
	b.stop()
	a.start()
	b.start()
	a.waitConnected(60 * time.Second)
	b.waitConnected(60 * time.Second)

	config := filepath.Join(b.cfg.DataDir, ReposDir, pairingOf(t, b).ID, "config")
	saved, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 20*time.Second, "not_initialized started on both servers", func() bool {
		return whA.count(alert.NotInitializedMyData, alert.Started) == 1 && whB.count(alert.NotInitializedTheirData, alert.Started) == 1
	})
	if err := os.WriteFile(config, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 20*time.Second, "not_initialized cleared on both servers", func() bool {
		return whA.count(alert.NotInitializedMyData, alert.Cleared) == 1 && whB.count(alert.NotInitializedTheirData, alert.Cleared) == 1
	})
	time.Sleep(time.Second) // several alert rounds: nothing more
	for name, wr := range map[string]*webhookReceiver{"Alice": whA, "Bob": whB} {
		if got := wr.received(); len(got) != 2 {
			t.Errorf("%s received %d notifications, want exactly started and cleared: %+v", name, len(got), got)
		}
	}
	if got := whA.received(); len(got) > 0 && !strings.Contains(got[0].Message, "Your repository on Bob") {
		t.Errorf("Alice's message %q", got[0].Message)
	}
}
