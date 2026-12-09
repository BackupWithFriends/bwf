package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestHealthVersionMismatch is the plan §16 version-mismatch test: B's test
// hook offers only control version 99, which A does not speak. The pairing
// itself works (pairing has its own version), but the boxes never become
// connected, and both sides say why in plain words, naming both lists: in
// the partner's last_error, in bwf diagnose and as an event.
func TestHealthVersionMismatch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	fast := func(c *daemon.Config) {
		tm := fastHealthTiming(t)
		c.Timing = &tm
	}
	a := w.startBox("Alice's NAS", fast)
	b := w.startBox("Bob's Pi", func(c *daemon.Config) {
		fast(c)
		c.ControlVersions = []int{99} // test hook: no version in common with A
	})
	a.setManualEndpoint()
	b.setManualEndpoint()

	inv, err := a.api.CreateInvite(ctx(t), 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(ctx(t), inv.Invite, 1_000_000); err != nil {
		t.Fatal(err)
	}
	if ii := a.waitInvite(inv.ID, 15*time.Second); ii.State != localapi.InvitePaired {
		t.Fatalf("invite = %+v: pairing itself must work", ii)
	}

	// Each box names its own list first, as control.VersionError prints
	// it: A speaks [1], B (the test hook) [99].
	says := map[*box]string{
		a: "this server supports [1], the friend's server supports [99]",
		b: "this server supports [99], the friend's server supports [1]",
	}
	for _, bx := range []*box{a, b} {
		other := b
		if bx == b {
			other = a
		}
		bx := bx
		mentions := func(s string) bool {
			return strings.Contains(s, "control API version") && strings.Contains(s, says[bx])
		}
		waitFor(t, 75*time.Second, bx.name+" reports the version mismatch", func() string {
			p := bx.rawPartner(other.name)
			if p["connection"] == localapi.Connected {
				t.Fatalf("%s: connected despite no common control version: %v", bx.name, p)
			}
			if s, _ := p["last_error"].(string); !mentions(s) {
				return "last_error does not say " + says[bx] + ": " + dump(p["last_error"])
			}
			_, ev := bx.rawAPI(http.MethodGet, "/v1/events", nil)
			if !mentions(dump(ev)) {
				return "no event naming both lists: " + dump(ev)
			}
			_, dg := bx.rawAPI(http.MethodGet, "/v1/diagnose", nil)
			parts, _ := dg["partners"].([]any)
			if len(parts) != 1 || !mentions(dump(parts[0])) {
				return "diagnose does not name both lists: " + dump(dg["partners"])
			}
			return ""
		})
	}
	if !strings.Contains(w.logs.String(), "99") {
		t.Log("note: the daemon logs never mention version 99")
	}
}
