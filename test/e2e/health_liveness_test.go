package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// livenessBound is how soon A must see a dead partner with fast timers.
// The point of the liveness ping (approved for M5) is to beat the 180 s
// handshake window; with a 2 s interval and 3 misses the real figure is
// about 10 s, the bound leaves room for a loaded machine.
const livenessBound = 60 * time.Second

// TestHealthLiveness: with the tunnel up, B stops answering. (The test
// stops the daemon in process: the tunnel carries no goodbye, so A sees
// the same silence as after a SIGKILL.) A must declare the tunnel down
// within about the liveness window, long before the 180 s handshake window,
// and the forwarder must answer 503 at once afterwards, not after its 10 s
// dial timeout.
func TestHealthLiveness(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startHealthBox("Alice's NAS", 2)
	b := w.startHealthBox("Bob's Pi", 3)
	pAB, _ := w.pair(a, b, 10_000_000, 10_000_000)
	fwd := strings.TrimPrefix(strings.TrimSuffix(pAB.RepoURL, "/"), "rest:http://")

	// With the tunnel up the forwarder reaches B (the repository does not
	// exist yet: 404 from B, not 503 from A).
	if r, err := rawHTTP(netDial, fwd, "GET", "/config", nil, 15*time.Second); err != nil || r.Status != http.StatusNotFound {
		t.Fatalf("forwarder with the tunnel up: %+v, %v; want 404", r, err)
	}

	// The last liveness reply moves forward while B is up.
	first := asTime(a.rawPartner(b.name)["last_liveness_reply_at"])
	if first.IsZero() {
		t.Fatalf("A's status has no last_liveness_reply_at while connected: %v", dump(a.rawPartner(b.name)))
	}
	waitFor(t, 30*time.Second, "liveness reply time advances", func() string {
		v := a.rawPartner(b.name)["last_liveness_reply_at"]
		if !asTime(v).After(first) {
			return "last_liveness_reply_at stays at " + dump(v)
		}
		return ""
	})

	killed := time.Now()
	b.stop()
	waitFor(t, livenessBound, "A declares the tunnel down", func() string {
		if a.rawPartner(b.name)["connection"] == localapi.Connected {
			return "still connected"
		}
		return ""
	})
	took := time.Since(killed)
	t.Logf("A declared the tunnel down %v after B stopped (liveness bound %v, handshake window 180 s)", took.Round(100*time.Millisecond), livenessBound)

	start := time.Now()
	r, err := rawHTTP(netDial, fwd, "GET", "/config", nil, 15*time.Second)
	if err != nil || r.Status != http.StatusServiceUnavailable {
		t.Errorf("forwarder after the tunnel went down: %+v, %v; want 503", r, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the forwarder took %v to answer 503, want immediately", d)
	}
}
