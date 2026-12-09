package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stable fails the test if cond's counts change within d.
func stable(t *testing.T, d time.Duration, what string, counts func() string) {
	t.Helper()
	want := counts()
	time.Sleep(d)
	if got := counts(); got != want {
		t.Errorf("%s changed during %v: %s -> %s", what, d, want, got)
	}
}

// TestAlertUnreachable: B stops; A's "friend unreachable" alert starts
// exactly once, not before unreachable_after_s has passed (the liveness
// ping notices B is gone within seconds: that alone must not alert), and
// after the first delivery attempts failed (the receiver answers 500
// twice). A restart of A does not send it again, and when B is back it
// clears exactly once.
func TestAlertUnreachable(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startHealthBox("Alice's NAS", 2)
	b := w.startHealthBox("Bob's Pi", 3)
	w.pair(a, b, 10_000_000, 10_000_000)

	// Well above the time the liveness ping takes to declare B down
	// (about 3 × 2 s + 1 s), so that an alert raised on "not connected"
	// alone would come visibly too early.
	const unreachableAfter = 30 * time.Second
	wh := newWebhook(t)
	wh.fail = 2 // delivery must be retried with back-off
	a.putSettings(alertSettings(wh.URL, map[string]any{"unreachable_after_s": int(unreachableAfter / time.Second)}))
	// The webhook URL is a secret: never returned in full.
	if _, s := a.rawAPI(http.MethodGet, "/v1/settings", nil); strings.Contains(dump(s), wh.URL) {
		t.Errorf("GET /v1/settings returns the webhook URL in full: %v", s)
	}
	if _, st := a.rawAPI(http.MethodGet, "/v1/status", nil); strings.Contains(dump(st), wh.URL) {
		t.Errorf("GET /v1/status returns the webhook URL in full")
	}

	port := b.status().Box.UDPPort
	// The last reply from B can be up to one ping interval (2 s, +10 %)
	// before the stop; the threshold counts from it.
	earliest := time.Now().Add(unreachableAfter - 3*time.Second)
	b.stop()
	waitFor(t, 90*time.Second, "unreachable alert started", func() string {
		if wh.count("unreachable", "started") < 1 {
			return "no started delivery yet: " + dump(wh.all())
		}
		return ""
	})
	m := wh.all()[0]
	if m.Partner == "" || m.Event == "" || m.Time == "" || m.Message == "" || strings.Contains(m.Message, wh.URL) {
		t.Errorf("webhook body incomplete or leaking the URL: %+v", m)
	}
	if at := asTime(m.Time); at.Before(earliest) {
		t.Errorf("the unreachable alert started at %v, %v before unreachable_after_s allows", at, earliest.Sub(at))
	}

	// A restarts while B is still away: the persisted alert state keeps it
	// from announcing the same condition again.
	aPort := a.status().Box.UDPPort
	a.stop()
	a.cfg.UDPPort = &aPort
	a.start()
	stable(t, 15*time.Second, "alerts after A's restart", func() string { return dump(wh.all()) })
	// "Last seen" survives the restart (the persisted last_seen_at), so
	// bwf status does not show "never" for a partner seen minutes ago.
	if seen := asTime(a.rawPartner(b.name)["last_liveness_reply_at"]); seen.IsZero() {
		t.Errorf("after A's restart with B away, last_liveness_reply_at is empty")
	}

	at := time.Now()
	b.cfg.UDPPort = &port
	b.start()
	a.waitPartner(b.name, 90*time.Second, at)
	waitFor(t, 60*time.Second, "unreachable alert cleared", func() string {
		if wh.count("unreachable", "cleared") < 1 {
			return "no cleared delivery yet: " + dump(wh.all())
		}
		return ""
	})
	stable(t, 10*time.Second, "alerts after the clear", func() string { return dump(wh.all()) })
	if got := strings.Join(wh.sequence(), ", "); got != "unreachable started, unreachable cleared" {
		t.Errorf("deliveries: %s; want exactly the unreachable started and cleared", got)
	}
}

// fillRepo uploads one object of n bytes through the forwarder, as restic
// would store a pack, so that the partner's usage rises by about n.
func fillRepo(t *testing.T, repoURL string, n int) {
	t.Helper()
	fwd := strings.TrimPrefix(strings.TrimSuffix(repoURL, "/"), "rest:http://")
	body := make([]byte, n)
	sum := sha256.Sum256(body)
	r, err := rawHTTP(netDial, fwd, "POST", "/data/"+hex.EncodeToString(sum[:]), body, time.Minute)
	if err != nil || r.Status != http.StatusOK {
		t.Fatalf("filling the repository: %+v, %v", r, err)
	}
}

// TestAlertQuota: A fills its repository on B to 95%. Both sides alert once
// (A: my usage on their box; B: their usage on mine), A's restart sends
// nothing new, and when the data is gone from B's disk and B restarts (the
// ledger is rebuilt by a walk), both clear exactly once.
func TestAlertQuota(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startHealthBox("Alice's NAS", 2)
	b := w.startHealthBox("Bob's Pi", 3)
	const quota = 4_000_000 // what B offers A
	pBA, _ := w.pair(b, a, quota, 10_000_000)
	pAB := a.partner(b.name)
	_ = pBA

	whA, whB := newWebhook(t), newWebhook(t)
	off := map[string]any{"unreachable_after_s": 3600}
	a.putSettings(alertSettings(whA.URL, off))
	b.putSettings(alertSettings(whB.URL, off))

	// Each side names its own direction: A gets quota_my_data (my usage on
	// their box), B gets quota_their_data (their usage on my box).
	sides := []struct {
		who, condition, says string
		wh                   *webhook
	}{
		{"A (my usage on their server)", "quota_my_data", "Your data on Bob's Pi's server", whA},
		{"B (their usage on my server)", "quota_their_data", "Alice's NAS's data on this server", whB},
	}

	fillRepo(t, pAB.RepoURL, 3_800_000)
	for _, c := range sides {
		waitFor(t, 90*time.Second, c.who+" quota alert started", func() string {
			if c.wh.count(c.condition, "started") < 1 {
				return "no " + c.condition + " started delivery: " + dump(c.wh.all())
			}
			return ""
		})
		if m := c.wh.all()[0]; !strings.HasPrefix(m.Message, c.says) {
			t.Errorf("%s: message %q does not start with %q", c.who, m.Message, c.says)
		}
	}

	aPort := a.status().Box.UDPPort
	a.stop()
	a.cfg.UDPPort = &aPort
	a.start()
	b.waitPartner(a.name, 60*time.Second, time.Now().Add(-time.Minute))
	stable(t, 15*time.Second, "alerts after A's restart", func() string { return dump(whA.all()) + dump(whB.all()) })

	// Free the space: remove the object from B's disk, restart B.
	bPartner := b.partner(a.name)
	if err := os.RemoveAll(filepath.Join(b.repoDir(bPartner.ID), "data")); err != nil {
		t.Fatal(err)
	}
	b.restart(a.name)
	for _, c := range sides {
		waitFor(t, 90*time.Second, c.who+" quota alert cleared", func() string {
			if c.wh.count(c.condition, "cleared") < 1 {
				return "no " + c.condition + " cleared delivery: " + dump(c.wh.all())
			}
			return ""
		})
	}
	stable(t, 10*time.Second, "alerts after the clear", func() string { return dump(whA.all()) + dump(whB.all()) })
	// The complete lists: nothing else, in particular no "unreachable"
	// while A and then B restarted (its threshold is an hour).
	for _, c := range sides {
		want := c.condition + " started, " + c.condition + " cleared"
		if got := strings.Join(c.wh.sequence(), ", "); got != want {
			t.Errorf("%s: deliveries %s; want %s", c.who, got, want)
		}
	}
}

// TestAlertSMTP: one alert goes out as mail through a local fake SMTP
// server (insecure mode, which exists for localhost tests only), and the
// password is never shown by the settings API.
func TestAlertSMTP(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startHealthBox("Alice's NAS", 2)
	b := w.startHealthBox("Bob's Pi", 3)
	const quota = 1_000_000
	w.pair(b, a, quota, 10_000_000)
	pAB := a.partner(b.name)

	srv := newFakeSMTP(t)
	const password = "s3cret-smtp-pw"
	b.putSettings(alertSettings("", map[string]any{
		"unreachable_after_s": 3600,
		"smtp": map[string]any{
			"host": srv.Host, "port": srv.Port, "insecure": true,
			"username": "bwf", "password": password,
			"from": "bwf@example.test", "to": "bob@example.test",
		},
	}))
	_, s := b.rawAPI(http.MethodGet, "/v1/settings", nil)
	if strings.Contains(dump(s), password) {
		t.Errorf("GET /v1/settings returns the SMTP password: %v", s)
	}

	fillRepo(t, pAB.RepoURL, 950_000)
	waitFor(t, 60*time.Second, "alert mail", func() string {
		if len(srv.mails()) < 1 {
			return "no mail yet"
		}
		return ""
	})
	stable(t, 8*time.Second, "mail count", func() string { return itoa(len(srv.mails())) })
	ms := srv.mails()
	if len(ms) != 1 || ms[0].To != "bob@example.test" || ms[0].From != "bwf@example.test" {
		t.Fatalf("mails = %+v; want exactly one from bwf@ to bob@", ms)
	}
	if d := strings.ToLower(ms[0].Data); !strings.Contains(d, "alice") || !strings.Contains(ms[0].Data, "quota_their_data") ||
		!strings.Contains(ms[0].Data, "started") {
		t.Errorf("the mail is not B's quota_their_data started alert about Alice:\n%s", ms[0].Data)
	}
	if strings.Contains(ms[0].Data, password) || strings.Contains(w.logs.String(), password) {
		t.Error("the SMTP password appears in the mail or in the daemon log")
	}
}
