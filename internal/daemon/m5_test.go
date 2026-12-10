package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// ---- Timing

func TestTimingM5(t *testing.T) {
	t.Parallel()
	d := DefaultTiming()
	// contracts §18.8
	if d.LivenessInterval != 25*time.Second || d.LivenessTimeout != 10*time.Second || d.LivenessMisses != 3 ||
		d.StatusPoll != 5*time.Minute || d.StatusStale != 15*time.Minute || d.AlertCheck != time.Minute ||
		d.AlertRetry != 30*time.Second || d.AlertRetryMax != time.Hour {
		t.Fatalf("DefaultTiming = %+v", d)
	}
	// FastTiming keeps the production liveness, so that netsim and the VM
	// lab measure the real recovery time.
	f := FastTiming()
	if f.LivenessInterval != d.LivenessInterval || f.LivenessTimeout != d.LivenessTimeout || f.LivenessMisses != d.LivenessMisses {
		t.Fatalf("FastTiming changed the liveness ping: %+v", f)
	}
	if f.StatusPoll >= d.StatusPoll || f.AlertCheck >= d.AlertCheck || f.AlertRetry >= d.AlertRetry {
		t.Fatalf("FastTiming is not faster: %+v", f)
	}
	if got := (Timing{LivenessInterval: time.Second}).withDefaults(); got.LivenessInterval != time.Second ||
		got.LivenessMisses != 3 || got.AlertRetryMax != time.Hour {
		t.Fatalf("withDefaults = %+v", got)
	}
}

// ---- Liveness state machine (fake clock)

// livenessScript runs runLiveness against scripted pings on a fake clock.
// Each step is one ping: its result and how long it took. It returns the
// waits runLiveness asked for and the down calls, with the fake time of
// each.
type livenessRun struct {
	waits []time.Duration
	downs []string
	at    []time.Duration // fake time of each down
}

func runScript(t *testing.T, misses int, connected func(poll int) bool, steps []struct {
	err  error
	took time.Duration
}) livenessRun {
	t.Helper()
	var run livenessRun
	var now time.Duration // fake time since start
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fired := make(chan time.Time, 1)
	i, polls := 0, 0
	runLiveness(ctx, livenessDeps{
		interval: 25 * time.Second, timeout: 10 * time.Second, misses: misses,
		now: func() time.Time { return time.Unix(0, 0).Add(now) },
		after: func(d time.Duration) <-chan time.Time {
			run.waits = append(run.waits, d)
			now += d
			fired <- time.Time{}
			return fired
		},
		jitter: func(d time.Duration) time.Duration { return d },
		connected: func() bool {
			polls++
			if polls > 1000 {
				t.Fatal("runaway loop")
			}
			return connected(polls)
		},
		ping: func(context.Context) error {
			if i >= len(steps) {
				cancel() // script done
				return context.Canceled
			}
			s := steps[i]
			i++
			now += s.took
			return s.err
		},
		reply: func(error) {},
		down: func(reason string) {
			run.downs = append(run.downs, reason)
			run.at = append(run.at, now)
		},
	})
	return run
}

type step = struct {
	err  error
	took time.Duration
}

var (
	errTimeout = context.DeadlineExceeded
	answered   = &control.ResponseError{Op: "hello", Status: 500}
)

// TestLivenessNoFlap: one or two unanswered pings in a row do nothing; any
// answer (even an HTTP error) resets the count.
func TestLivenessNoFlap(t *testing.T) {
	t.Parallel()
	always := func(int) bool { return true }
	run := runScript(t, 3, always, []step{
		{nil, time.Second}, {errTimeout, 10 * time.Second}, {nil, time.Second},
		{errTimeout, 10 * time.Second}, {errTimeout, 10 * time.Second}, {answered, time.Second},
		{errTimeout, 10 * time.Second}, {errTimeout, 10 * time.Second}, {nil, 9 * time.Second},
	})
	if len(run.downs) != 0 {
		t.Fatalf("declared down: %v", run.downs)
	}
}

// TestLivenessDownAfterMisses: three unanswered pings in a row declare the
// tunnel down once; pings are spaced start to start, so the third miss
// comes 2 intervals plus one timeout after the first ping.
func TestLivenessDownAfterMisses(t *testing.T) {
	t.Parallel()
	always := func(int) bool { return true }
	run := runScript(t, 3, always, []step{
		{nil, time.Second},
		{errTimeout, 10 * time.Second}, {errTimeout, 10 * time.Second}, {errTimeout, 10 * time.Second},
		{nil, time.Second}, {errTimeout, 10 * time.Second}, {errTimeout, 10 * time.Second},
	})
	if !slices.Equal(run.downs, []string{downByLiveness}) {
		t.Fatalf("downs = %v", run.downs)
	}
	// Pings at 25, 50, 75, 100 s; the third miss (the ping at 100 s) ends
	// at 110 s: 60 s after the first missed ping started.
	if run.at[0] != 110*time.Second {
		t.Fatalf("down at %v, want 110s", run.at[0])
	}
	// Start to start: after a 10 s timeout the next wait is 15 s.
	if run.waits[0] != 25*time.Second || run.waits[1] != 24*time.Second || run.waits[2] != 15*time.Second {
		t.Fatalf("waits = %v", run.waits)
	}
}

// TestLivenessOnlyWhileConnected: no pings while not connected, and a new
// connected period starts with a clean count.
func TestLivenessOnlyWhileConnected(t *testing.T) {
	t.Parallel()
	conn := func(poll int) bool { return poll != 3 } // a gap after two misses
	run := runScript(t, 3, conn, []step{
		{errTimeout, 10 * time.Second}, {errTimeout, 10 * time.Second},
		{errTimeout, 10 * time.Second}, {errTimeout, 10 * time.Second},
	})
	if len(run.downs) != 0 {
		// After the gap there are only two misses in a row.
		t.Fatalf("downs = %v", run.downs)
	}
}

// TestLivenessVersionMismatch: an answer with a version mismatch is an
// answer, but ends the connected state (contracts §18.2).
func TestLivenessVersionMismatch(t *testing.T) {
	t.Parallel()
	always := func(int) bool { return true }
	run := runScript(t, 3, always, []step{
		{&control.VersionError{Protocol: "control API", Ours: []int{1}, Theirs: []int{99}}, time.Second},
	})
	if !slices.Equal(run.downs, []string{downByVersion}) {
		t.Fatalf("downs = %v", run.downs)
	}
}

// ---- Daemon-level tests

// syncBuffer is a log sink safe for concurrent writers.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// m5Config is fastConfig with fast liveness, status and alert timers.
func m5Config(logs io.Writer) func(*Config) {
	return func(c *Config) {
		fastConfig(c)
		c.Timing.LivenessInterval = 500 * time.Millisecond
		// 1 s, not less: a -race runner on CI can take over 300 ms to
		// answer, and three misses call the tunnel down (forwarder 503s).
		c.Timing.LivenessTimeout = time.Second
		c.Timing.StatusPoll = 500 * time.Millisecond
		c.Timing.StatusStale = 2 * time.Second
		c.Timing.AlertCheck = 200 * time.Millisecond
		c.Timing.AlertRetry = 200 * time.Millisecond
		c.Timing.AlertRetryMax = time.Second
		if logs != nil {
			c.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		}
	}
}

func eventsOf(t *testing.T, b *testBox, kind string) []localapi.Event {
	t.Helper()
	l, err := b.api.Events(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []localapi.Event
	for _, e := range l.Events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func pollUntil(t *testing.T, budget time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v", what, budget)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestLivenessDeclaresDown: with the tunnel up, the partner stops (no
// goodbye: the same silence as after a crash). The liveness ping declares
// the tunnel down within a few intervals, long before the 180 s handshake
// window; the forwarder then answers 503 at once; and when the partner is
// back the normal down-path reconnects.
func TestLivenessDeclaresDown(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", m5Config(nil))
	b := w.newBox("Bob", m5Config(nil))
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	if a.d.upWindow() != TunnelUpWindow {
		t.Fatalf("up window %v: the test needs the production 180 s", a.d.upWindow())
	}
	fwd := a.onlyPartner().Forwarder
	pollUntil(t, 10*time.Second, "a liveness reply", func() bool { return !a.onlyPartner().LastLivenessReplyAt.IsZero() })

	stopped := time.Now()
	b.stop()
	pollUntil(t, 20*time.Second, "Alice sees Bob down", func() bool { return a.onlyPartner().Connection != localapi.Connected })
	took := time.Since(stopped)
	t.Logf("declared down %v after the friend stopped", took.Round(10*time.Millisecond))
	if took > 10*time.Second {
		t.Errorf("declared down after %v; want about 3 liveness intervals", took)
	}
	start := time.Now()
	if code, st := call(t, fwd, "GET", "/config", nil); code != http.StatusServiceUnavailable {
		t.Errorf("forwarder with the tunnel declared down: %s, want 503", st)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the forwarder took %v to answer 503", d)
	}
	ev := eventsOf(t, a, evDisconnected)
	if len(ev) != 1 || !strings.Contains(ev[0].Message, "liveness") {
		t.Errorf("disconnected events = %+v", ev)
	}
	if pairingOf(t, a).Health.LastSeenAt.IsZero() {
		t.Error("last_seen_at not recorded when the tunnel went down")
	}

	// Bob comes back (on a new port): Alice reinstalls and reconnects.
	b.start()
	a.waitConnected(60 * time.Second)
	if code, st := call(t, fwd, "GET", "/config", nil); code != http.StatusNotFound {
		t.Errorf("forwarder after reconnecting: %s, want 404 from Bob", st)
	}
}

// TestVersionMismatchReported is the plan §16 version-mismatch test: Bob's
// test hook offers only control version 99. Pairing works (it has its own
// versions), but the boxes never connect, and both say why, naming both
// lists, in the partner's last error, in diagnose and in one event.
func TestVersionMismatchReported(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", func(c *Config) {
		fastConfig(c)
		c.ControlVersions = []int{99}
	})
	pairBoxes(t, a, b)
	names := func(s string) bool {
		return strings.Contains(s, "control API version") && strings.Contains(s, "[99]") && strings.Contains(s, "[1]")
	}
	for _, x := range []*testBox{a, b} {
		pollUntil(t, 30*time.Second, "version mismatch reported", func() bool {
			s := x.status()
			return len(s.Partners) == 1 && names(s.Partners[0].LastError)
		})
		if c := x.onlyPartner().Connection; c == localapi.Connected {
			t.Fatalf("connected without a common version")
		}
	}
	time.Sleep(6 * time.Second) // more than a hello interval: still one event
	for _, x := range []*testBox{a, b} {
		ev := eventsOf(t, x, evVersion)
		if len(ev) != 1 || !names(ev[0].Message) {
			t.Errorf("version events = %+v", ev)
		}
		dg, err := x.api.Diagnose(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(dg.Partners) != 1 || !names(dg.Partners[0].Message) {
			t.Errorf("diagnose friends = %+v", dg.Partners)
		}
	}
}

// TestStatusAggregation: each side shows both directions of the pairing:
// my data on the partner's box (from its GET /v1/status) and its data on
// mine (local storage), with the plan §10 warnings, and the report turns
// stale when the partner is gone.
func TestStatusAggregation(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", m5Config(nil))
	b := w.newBox("Bob", m5Config(nil))
	// Alice offers Bob 1 MB; Bob offers Alice 100 kB.
	inv, err := a.api.CreateInvite(context.Background(), 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(context.Background(), inv.Invite, 100_000); err != nil {
		t.Fatal(err)
	}
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)

	hasWarning := func(p localapi.Partner, code, side string) bool {
		return slices.ContainsFunc(p.Warnings, func(w localapi.Warning) bool { return w.Code == code && w.Side == side })
	}
	var pa localapi.Partner
	pollUntil(t, 15*time.Second, "Alice's first report from Bob", func() bool {
		pa = a.onlyPartner()
		return !pa.MyData.FetchedAt.IsZero()
	})
	if len(pa.MyData.Repositories) != 1 || pa.MyData.QuotaBytes != 100_000 || pa.MyData.Stale || pa.ControlVersion != 1 {
		t.Fatalf("my data = %+v", pa.MyData)
	}
	r := pa.MyData.Repositories[0]
	if r.ID != "default" || r.RepoURL != pa.RepoURL || r.Initialized || r.AppendOnly || r.QuotaBytes != 100_000 || r.LastSnapshotAt != nil {
		t.Fatalf("my repository = %+v", r)
	}
	if len(pa.TheirData.Repositories) != 1 || pa.TheirData.QuotaBytes != 1_000_000 || pa.TheirData.FetchedAt.IsZero() {
		t.Fatalf("their data = %+v", pa.TheirData)
	}
	// My own default repository is not initialised: a warning. Bob's box
	// stores sets (it runs a bwf with sets), so his uninitialised default
	// repository on Alice's box is no cause for one (M6 review).
	if !hasWarning(pa, localapi.WarnNotInitialized, localapi.SideMyData) || hasWarning(pa, localapi.WarnNotInitialized, localapi.SideTheirData) {
		t.Fatalf("warnings = %+v", pa.Warnings)
	}

	// Alice initialises her repository on Bob's box and fills it to more
	// than 90 %.
	fwd := pa.Forwarder
	if code, st := call(t, fwd, "POST", "/?create=true", nil); code != 200 {
		t.Fatalf("create: %s", st)
	}
	if code, st := call(t, fwd, "POST", "/config", []byte("not really a config")); code != 200 {
		t.Fatalf("config: %s", st)
	}
	data, name := blob("alice", 85_000)
	if code, st := call(t, fwd, "POST", "/data/"+name, data); code != 200 {
		t.Fatalf("data: %s", st)
	}
	pollUntil(t, 15*time.Second, "Alice sees her data on Bob's server", func() bool {
		pa = a.onlyPartner()
		return len(pa.MyData.Repositories) == 1 && pa.MyData.Repositories[0].Initialized && pa.MyData.UsedBytes > 90_000
	})
	if hasWarning(pa, localapi.WarnNotInitialized, localapi.SideMyData) || !hasWarning(pa, localapi.WarnQuotaHigh, localapi.SideMyData) {
		t.Fatalf("Alice's warnings = %+v", pa.Warnings)
	}
	pb := b.onlyPartner()
	if len(pb.TheirData.Repositories) != 1 || !pb.TheirData.Repositories[0].Initialized || pb.TheirData.UsedBytes != pa.MyData.UsedBytes ||
		!hasWarning(pb, localapi.WarnQuotaHigh, localapi.SideTheirData) {
		t.Fatalf("Bob's view of Alice's data = %+v, warnings %+v", pb.TheirData, pb.Warnings)
	}

	// Bob goes away: the cached report stays and turns stale.
	b.stop()
	pollUntil(t, 15*time.Second, "the report turns stale", func() bool {
		pa = a.onlyPartner()
		return pa.MyData.Stale
	})
	if len(pa.MyData.Repositories) != 1 || pa.MyData.UsedBytes == 0 {
		t.Fatalf("stale report lost its data: %+v", pa.MyData)
	}
	// fetched_at is when the report was fetched, not when it is shown: it
	// stays put, and is older than the staleness limit.
	fetched := pa.MyData.FetchedAt
	time.Sleep(300 * time.Millisecond)
	if again := a.onlyPartner().MyData.FetchedAt; !again.Equal(fetched) {
		t.Fatalf("fetched_at moved from %v to %v without a fetch", fetched, again)
	}
	if age := time.Since(fetched); age <= 2*time.Second {
		t.Fatalf("a stale report fetched only %v ago (StatusStale is 2 s)", age)
	}
}

// webhookReceiver records alert deliveries; it fails the first fail
// requests with 500.
type webhookReceiver struct {
	srv  *httptest.Server
	URL  string
	mu   sync.Mutex
	got  []alert.Notification
	fail int
	hits int
}

func newWebhookReceiver(t *testing.T, fail int) *webhookReceiver {
	wr := &webhookReceiver{fail: fail}
	wr.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		wr.mu.Lock()
		defer wr.mu.Unlock()
		wr.hits++
		if wr.fail > 0 {
			wr.fail--
			w.WriteHeader(500)
			return
		}
		var n alert.Notification
		if err := json.Unmarshal(raw, &n); err != nil {
			w.WriteHeader(400)
			return
		}
		wr.got = append(wr.got, n)
	}))
	t.Cleanup(wr.srv.Close)
	wr.URL = wr.srv.URL + "/hooks/SECRET-TOKEN-4711?key=SECRET-TOKEN-4711"
	return wr
}

func (wr *webhookReceiver) received() []alert.Notification {
	wr.mu.Lock()
	defer wr.mu.Unlock()
	return slices.Clone(wr.got)
}

func (wr *webhookReceiver) count(cond, st string) int {
	n := 0
	for _, x := range wr.received() {
		if x.Condition == cond && x.State == st {
			n++
		}
	}
	return n
}

// TestAlertUnreachableLifecycle: the "unreachable" alert starts once (with
// retries while the webhook fails), is not sent again after a restart,
// clears once when the partner is back, and the webhook URL appears
// nowhere: not in the log, the events, the settings, the alert list or
// the status.
func TestAlertUnreachableLifecycle(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	w := newEchoWorld(t)
	a := w.newBox("Alice", m5Config(&logs))
	b := w.newBox("Bob", m5Config(nil))
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)

	wr := newWebhookReceiver(t, 2)
	url := wr.URL
	two, off := int64(2), int64(0)
	set, err := a.api.UpdateSettings(context.Background(), localapi.Settings{Alerts: &localapi.AlertSettings{
		WebhookURL: &url, UnreachableAfterS: &two, SnapshotMaxAgeS: &off,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if set.Alerts == nil || !strings.HasSuffix(set.Alerts.Webhook, "/…") || *set.Alerts.UnreachableAfterS != 2 {
		t.Fatalf("settings answer = %+v", set.Alerts)
	}

	b.stop()
	pollUntil(t, 30*time.Second, "started delivered", func() bool { return wr.count(alert.Unreachable, alert.Started) == 1 })
	n := wr.received()[0]
	if n.Event != alert.EventAlert || n.Partner != "Bob" || n.Box != "Alice" || n.ID == "" || !strings.Contains(n.Message, "Bob") || n.Time.IsZero() {
		t.Fatalf("notification = %+v", n)
	}
	if len(eventsOf(t, a, evAlertDelivery)) != 1 {
		t.Errorf("alert_delivery events = %+v", eventsOf(t, a, evAlertDelivery))
	}
	pollUntil(t, 5*time.Second, "the destination recovered", func() bool {
		l, err := a.api.Alerts(context.Background())
		return err == nil && len(l.Destinations) == 1 && l.Destinations[0].LastError == "" && !l.Destinations[0].LastOK.IsZero()
	})
	l, err := a.api.Alerts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Active) != 1 || l.Active[0].Condition != alert.Unreachable || l.Pending != 0 || l.Destinations[0].Kind != "webhook" {
		t.Fatalf("alerts = %+v", l)
	}
	if p := a.onlyPartner(); len(p.Alerts) != 1 {
		t.Fatalf("friend alerts = %+v", p.Alerts)
	}

	// Alice restarts while Bob is away: nothing is sent again.
	a.stop()
	a.start()
	time.Sleep(5 * time.Second) // past the restarted check (3 s) and several alert rounds
	if got := wr.received(); len(got) != 1 {
		t.Fatalf("after the restart: %+v", got)
	}

	// Bob is back: the alert clears, once.
	b.start()
	a.waitConnected(60 * time.Second)
	pollUntil(t, 10*time.Second, "cleared delivered", func() bool { return wr.count(alert.Unreachable, alert.Cleared) == 1 })
	time.Sleep(time.Second)
	got := wr.received()
	if len(got) != 2 || got[1].State != alert.Cleared || got[1].Since != got[0].Since {
		t.Fatalf("deliveries = %+v", got)
	}
	if len(eventsOf(t, a, evAlert)) != 1 { // the restart lost the earlier in-memory events
		t.Errorf("alert events = %+v", eventsOf(t, a, evAlert))
	}

	// The secret appears nowhere.
	const secret = "SECRET-TOKEN-4711"
	var seen []string
	check := func(what string, v any) {
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), secret) {
			seen = append(seen, what)
		}
	}
	st, _ := a.api.Settings(context.Background())
	check("settings", st)
	al, _ := a.api.Alerts(context.Background())
	check("alerts", al)
	check("status", a.status())
	ev, _ := a.api.Events(context.Background())
	check("events", ev)
	if strings.Contains(logs.String(), secret) {
		seen = append(seen, "log")
	}
	if len(seen) > 0 {
		t.Fatalf("the webhook URL's secret appears in %v", seen)
	}
}

// newBareDaemon opens a daemon without running it, for delivery tests.
func newBareDaemon(t *testing.T, dir string, logs io.Writer) *Daemon {
	t.Helper()
	tm := FastTiming()
	tm.AlertRetry = 50 * time.Millisecond
	tm.AlertRetryMax = 200 * time.Millisecond
	tm.AlertCheck = 100 * time.Millisecond
	d, err := New(Config{
		DataDir: dir, SocketPath: filepath.Join(shortSocketDir(t), "s.sock"), Timing: &tm,
		Logger: slog.New(slog.NewTextHandler(logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.lock.Unlock() })
	return d
}

// testID is a valid notice id (32 hex characters).
func testID(n int) string { return fmt.Sprintf("%032x", n) }

// TestAlertDeliveryOrderAndRetry: a "started" whose delivery fails is
// retried with back-off, and the "cleared" queued behind it is never sent
// before it; both arrive once, in order, and the outbox empties. Removing
// the destination drops what is pending for it.
func TestAlertDeliveryOrderAndRetry(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	d := newBareDaemon(t, t.TempDir(), &logs)
	wr := newWebhookReceiver(t, 3)
	now := time.Now().UTC().Truncate(time.Second)
	err := d.store.Update(func(s *state.State) error {
		s.Settings.Alerts.WebhookURL = state.SecretString(wr.URL)
		for i, st := range []string{state.AlertStarted, state.AlertCleared} {
			s.AlertOutbox = append(s.AlertOutbox, state.AlertNotice{
				ID: testID(i + 1), PartnerID: "p1", Partner: "Bob", Condition: alert.Unreachable,
				State: st, Since: now, Time: now.Add(time.Duration(i) * time.Minute), Message: "Bob is gone.", Pending: []string{state.DestWebhook},
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.deliveryLoop(ctx, state.DestWebhook) }()
	defer func() { cancel(); <-done }()

	pollUntil(t, 10*time.Second, "outbox empty", func() bool { return len(d.store.Get().AlertOutbox) == 0 })
	got := wr.received()
	if len(got) != 2 || got[0].ID != testID(1) || got[0].State != alert.Started || got[1].ID != testID(2) || got[1].State != alert.Cleared {
		t.Fatalf("deliveries = %+v", got)
	}
	if wr.hits != 5 {
		t.Errorf("%d requests, want 3 failures and 2 deliveries", wr.hits)
	}
	if ev := d.events.list(100); len(ev) != 1 || ev[0].Kind != evAlertDelivery || strings.Contains(ev[0].Message, "SECRET") {
		t.Errorf("events = %+v", ev)
	}
	if strings.Contains(logs.String(), "SECRET") {
		t.Errorf("log leaks the webhook URL:\n%s", logs.String())
	}

	// Now the webhook is removed while something is pending: dropped.
	wr.mu.Lock()
	wr.fail = 1000
	wr.mu.Unlock()
	d.store.Update(func(s *state.State) error {
		s.AlertOutbox = append(s.AlertOutbox, state.AlertNotice{
			ID: testID(3), PartnerID: "p1", Partner: "Bob", Condition: alert.Unreachable,
			State: state.AlertStarted, Since: now, Time: now, Message: "x", Pending: []string{state.DestWebhook},
		})
		return nil
	})
	d.wakeDelivery()
	time.Sleep(300 * time.Millisecond)
	if len(d.store.Get().AlertOutbox) != 1 {
		t.Fatal("a failing notice was dropped")
	}
	d.store.Update(func(s *state.State) error { s.Settings.Alerts.WebhookURL = ""; return nil })
	d.alerts.settingsGen.Add(1)
	d.wakeDelivery()
	pollUntil(t, 5*time.Second, "pending dropped", func() bool { return len(d.store.Get().AlertOutbox) == 0 })
}

// TestBackoffNotCutShort: while a delivery backs off, a new notification
// does not trigger an attempt; a settings change does.
func TestBackoffNotCutShort(t *testing.T) {
	t.Parallel()
	d := newBareDaemon(t, t.TempDir(), io.Discard)
	d.timing.AlertRetry = time.Hour // one failure, then a long wait
	d.timing.AlertRetryMax = time.Hour
	wr := newWebhookReceiver(t, 1)
	add := func(id string) {
		id = fmt.Sprintf("%032s", id)
		d.store.Update(func(s *state.State) error {
			s.Settings.Alerts.WebhookURL = state.SecretString(wr.URL)
			s.AlertOutbox = append(s.AlertOutbox, state.AlertNotice{
				ID: id, PartnerID: "p1", Partner: "Bob", Condition: alert.Unreachable,
				State: state.AlertStarted, Since: time.Now(), Time: time.Now(), Message: "x", Pending: []string{state.DestWebhook},
			})
			return nil
		})
		d.wakeDelivery()
	}
	add("b1")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.deliveryLoop(ctx, state.DestWebhook) }()
	defer func() { cancel(); <-done }()
	pollUntil(t, 5*time.Second, "first attempt", func() bool { wr.mu.Lock(); defer wr.mu.Unlock(); return wr.hits == 1 })
	add("b2")
	time.Sleep(300 * time.Millisecond)
	wr.mu.Lock()
	hits := wr.hits
	wr.mu.Unlock()
	if hits != 1 {
		t.Fatalf("a new notification cut the back-off short: %d attempts", hits)
	}
	d.alerts.settingsGen.Add(1)
	d.wakeDelivery()
	pollUntil(t, 5*time.Second, "both delivered after the settings change", func() bool { return len(wr.received()) == 2 })
}

// TestTestAlert: POST /v1/alerts/test reports each destination; with none
// it is a 400.
func TestTestAlert(t *testing.T) {
	t.Parallel()
	d := newBareDaemon(t, t.TempDir(), io.Discard)
	if _, err := d.testAlert(context.Background()); err == nil {
		t.Fatal("test alert without a destination succeeded")
	} else {
		var ae *apiError
		if !errors.As(err, &ae) || ae.status != 400 {
			t.Fatalf("err = %v", err)
		}
	}
	wr := newWebhookReceiver(t, 0)
	d.store.Update(func(s *state.State) error { s.Settings.Alerts.WebhookURL = state.SecretString(wr.URL); return nil })
	res, err := d.testAlert(context.Background())
	if err != nil || len(res.Results) != 1 || !res.Results[0].OK || strings.Contains(res.Results[0].Target, "SECRET") {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if got := wr.received(); len(got) != 1 || got[0].Event != alert.EventTest {
		t.Fatalf("received %+v", got)
	}
	if len(d.store.Get().AlertOutbox) != 0 {
		t.Fatal("the test alert went into the outbox")
	}
}

// ---- Settings

func TestApplyAlertSettings(t *testing.T) {
	t.Parallel()
	cur := state.DefaultAlertSettings()
	sp := func(s string) *string { return &s }
	ip := func(n int) *int { return &n }
	i64 := func(n int64) *int64 { return &n }
	bp := func(b bool) *bool { return &b }

	next, err := applyAlertSettings(cur, &localapi.AlertSettings{
		WebhookURL: sp(" https://hooks.example.org/x/SECRET "),
		SMTP: &localapi.SMTPSettings{Host: sp("smtp.example.org"), Port: ip(465), Username: sp("bwf"), Password: sp("pw-SECRET"),
			From: sp("bwf <bwf@example.org>"), To: sp("bob@example.org, Carol <carol@example.org>")},
		QuotaPercent: ip(80),
	})
	if err != nil {
		t.Fatal(err)
	}
	if next.WebhookURL.Reveal() != "https://hooks.example.org/x/SECRET" || next.SMTP.Port != 465 || next.SMTP.From != "bwf@example.org" ||
		next.SMTP.To != "bob@example.org, carol@example.org" || next.QuotaPercent != 80 || next.UnreachableAfter != 72*time.Hour {
		t.Fatalf("next = %+v", next)
	}
	// GET never shows the secrets.
	raw, _ := json.Marshal(alertSettingsOf(next))
	if strings.Contains(string(raw), "SECRET") || !strings.Contains(string(raw), `"password_set":true`) ||
		!strings.Contains(string(raw), `"webhook":"https://*.example.org/…"`) {
		t.Fatalf("GET form = %s", raw)
	}
	// Only the fields present change.
	n2, err := applyAlertSettings(next, &localapi.AlertSettings{SnapshotMaxAgeS: i64(0)})
	if err != nil || n2.SnapshotMaxAge != 0 || n2.WebhookURL != next.WebhookURL || n2.SMTP != next.SMTP {
		t.Fatalf("partial update = %+v, %v", n2, err)
	}

	bad := []*localapi.AlertSettings{
		{WebhookURL: sp("ftp://example.org/SECRET")},
		{QuotaPercent: ip(101)},
		{UnreachableAfterS: i64(-1)},
		{SMTP: &localapi.SMTPSettings{Port: ip(0)}},
		{SMTP: &localapi.SMTPSettings{From: sp("not an address SECRET")}},
		{SMTP: &localapi.SMTPSettings{To: sp("nobody")}},
		{SMTP: &localapi.SMTPSettings{Host: sp("smtp.example.org"), Insecure: bp(true)}},
	}
	for i, req := range bad {
		got, err := applyAlertSettings(next, req)
		if err == nil {
			t.Errorf("case %d accepted", i)
			continue
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("case %d: error leaks the value: %v", i, err)
		}
		if got != next {
			t.Errorf("case %d changed the settings", i)
		}
	}
	// Insecure is fine for a loopback host.
	if _, err := applyAlertSettings(next, &localapi.AlertSettings{SMTP: &localapi.SMTPSettings{Host: sp("127.0.0.1"), Insecure: bp(true)}}); err != nil {
		t.Fatal(err)
	}
}

// ---- Conditions

func TestObservations(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	cfg := state.DefaultAlertSettings()
	p := state.Pairing{PartnerDisplayName: "Bob", QuotaReceivedBytes: 1000, FirstConnectedAt: now.Add(-10 * 24 * time.Hour)}

	old := now.Add(-8 * 24 * time.Hour)
	fresh := now.Add(-time.Hour)
	if o := snapshotObservation(cfg, p, "default", true, &old, now); o.Reading != alert.On || !strings.Contains(o.Message, "8 days") {
		t.Errorf("old snapshot: %+v", o)
	}
	if o := snapshotObservation(cfg, p, "default", true, &fresh, now); o.Reading != alert.Off {
		t.Errorf("fresh snapshot: %+v", o)
	}
	if o := snapshotObservation(cfg, p, "default", false, nil, now); o.Reading != alert.On || !strings.Contains(o.Message, "not been set up") {
		t.Errorf("never set up: %+v", o)
	}
	young := p
	young.FirstConnectedAt = now.Add(-time.Hour)
	if o := snapshotObservation(cfg, young, "default", true, nil, now); o.Reading != alert.Off {
		t.Errorf("young pairing: %+v", o)
	}
	never := p
	never.FirstConnectedAt = time.Time{}
	if o := snapshotObservation(cfg, never, "default", true, nil, now); o.Reading != alert.Unknown {
		t.Errorf("never connected: %+v", o)
	}
	offCfg := cfg
	offCfg.SnapshotMaxAge = 0
	if o := snapshotObservation(offCfg, p, "default", true, &old, now); o.Reading != alert.Off {
		t.Errorf("turned off: %+v", o)
	}

	if o := quotaObservation(alert.QuotaMyData, "default", 900, 1000, 90, false, "%s %d%% %s %s", "Bob"); o.Reading != alert.On || !strings.HasPrefix(o.Message, "Bob 90% ") {
		t.Errorf("quota at 90%%: %+v", o)
	}
	if o := quotaObservation(alert.QuotaMyData, "default", 899, 1000, 90, false, "%s %d%% %s %s", "Bob"); o.Reading != alert.Off {
		t.Errorf("quota below: %+v", o)
	}
	if o := quotaObservation(alert.QuotaMyData, "default", 999, 1000, 0, false, "%s %d%% %s %s", "Bob"); o.Reading != alert.Off {
		t.Errorf("quota alert off: %+v", o)
	}
	if o := lostObservation(alert.NotInitializedMyData, "default", true, false, "lost"); o.Reading != alert.On {
		t.Errorf("lost: %+v", o)
	}
	if o := lostObservation(alert.NotInitializedMyData, "default", false, false, "lost"); o.Reading != alert.Off {
		t.Errorf("never initialised is not an alert: %+v", o)
	}

	for d, want := range map[time.Duration]string{
		72 * time.Hour: "3 days", 5 * time.Hour: "5 hours", 12 * time.Minute: "12 minutes", time.Second: "1 second",
	} {
		if got := humanDuration(d); got != want {
			t.Errorf("humanDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestOutboxSurvivesRestart: notifications that could not be delivered
// before a restart are delivered after it, in order, once each.
func TestOutboxSurvivesRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	wr := newWebhookReceiver(t, 1_000_000) // down until further notice
	d := newBareDaemon(t, dir, io.Discard)
	now := time.Now().UTC().Truncate(time.Second)
	d.store.Update(func(s *state.State) error {
		s.Settings.Alerts.WebhookURL = state.SecretString(wr.URL)
		for i, st := range []string{state.AlertStarted, state.AlertCleared} {
			s.AlertOutbox = append(s.AlertOutbox, state.AlertNotice{
				ID: testID(10 + i), PartnerID: "p1", Partner: "Bob", Condition: alert.Unreachable,
				State: st, Since: now, Time: now, Message: "Bob is gone.", Pending: []string{state.DestWebhook},
			})
		}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.deliveryLoop(ctx, state.DestWebhook) }()
	pollUntil(t, 5*time.Second, "a failed attempt", func() bool { wr.mu.Lock(); defer wr.mu.Unlock(); return wr.hits >= 2 })
	cancel()
	<-done
	d.lock.Unlock()

	wr.mu.Lock()
	wr.fail = 0
	wr.mu.Unlock()
	d2 := newBareDaemon(t, dir, io.Discard)
	if n := len(d2.store.Get().AlertOutbox); n != 2 {
		t.Fatalf("outbox after the restart holds %d notices", n)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() { defer close(done2); d2.deliveryLoop(ctx2, state.DestWebhook) }()
	defer func() { cancel2(); <-done2 }()
	pollUntil(t, 5*time.Second, "outbox empty", func() bool { return len(d2.store.Get().AlertOutbox) == 0 })
	got := wr.received()
	if len(got) != 2 || got[0].State != alert.Started || got[1].State != alert.Cleared || got[0].ID != testID(10) {
		t.Fatalf("deliveries = %+v", got)
	}
}

// TestDisabledAlertClears: setting a threshold to 0 clears an active alert
// of that kind even with nothing to observe (no report, partner away).
func TestDisabledAlertClears(t *testing.T) {
	t.Parallel()
	d := newBareDaemon(t, t.TempDir(), io.Discard)
	cfg := state.DefaultAlertSettings()
	cfg.SnapshotMaxAge = 0
	p := state.Pairing{ID: "p1", PartnerDisplayName: "Bob", Health: state.Health{ActiveAlerts: []state.ActiveAlert{
		{Condition: alert.SnapshotOld, Repository: "default", Since: time.Now(), Message: "old"},
		{Condition: alert.QuotaMyData, Repository: "", Since: time.Now(), Message: "full"},
	}}}
	po := d.observe(&state.State{Settings: state.Settings{Alerts: cfg}}, p, time.Now())
	next, edges := alert.Diff(activeOf(p.Health.ActiveAlerts), po.obs, time.Now())
	if len(edges) != 1 || edges[0].Key.Condition != alert.SnapshotOld || edges[0].State != alert.Cleared ||
		len(next) != 1 || next[0].Key.Condition != alert.QuotaMyData {
		t.Fatalf("edges %+v, still active %+v", edges, next)
	}
}

// TestLivenessVersionKeepsTunnel: when a liveness reply is a version
// mismatch (the partner was replaced by an incompatible bwf), the tunnel
// itself still works. The connected state ends and the connectivity check
// runs again, but tunnelUp stays true, so the forwarder keeps working and
// the network down-path (refetch, addresses installed again, discovery)
// does not run. Here the partner is compatible after all, so the check's
// hello connects again at once.
func TestLivenessVersionKeepsTunnel(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", m5Config(nil))
	b := w.newBox("Bob", m5Config(nil))
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	fwd := a.onlyPartner().Forwarder
	m := a.manager(t, a.onlyPartner().ID)
	if m == nil {
		t.Fatal("no manager")
	}

	m.declareDown(downByVersion)
	if up, _ := m.tunnelUp(); !up {
		t.Error("a version mismatch marked the working tunnel down")
	}
	if code, st := call(t, fwd, "GET", "/config", nil); code != http.StatusNotFound {
		t.Errorf("forwarder after a version mismatch: %s, want 404 from Bob (the tunnel works)", st)
	}
	pollUntil(t, 20*time.Second, "the check ran again and connected", func() bool {
		ev := eventsOf(t, a, evDisconnected)
		return len(ev) == 1 && a.onlyPartner().Connection == localapi.Connected
	})
	ev := eventsOf(t, a, evDisconnected)
	if !strings.Contains(ev[0].Message, "incompatible control API version") {
		t.Errorf("disconnected event = %+v", ev[0])
	}
	m.mu.Lock()
	left := m.liveDown
	m.mu.Unlock()
	if left != "" {
		t.Errorf("liveDown = %q after a successful hello, want cleared", left)
	}
}
