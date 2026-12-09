package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// pendingEnv is a device whose enrolment is in the given state.
func pendingEnv(t *testing.T, state string) *env {
	t.Helper()
	f := newFakeAPI(t, true)
	f.status.Role = "device"
	f.status.Device = &localapi.DeviceSelf{
		Link: localapi.DeviceEnrolment{State: state, BoxName: "Home", DeviceName: "laptop", BoxPublicKey: "k",
			CreatedAt: time.Now().Add(-2 * time.Hour)},
		Box:     localapi.DeviceBox{Name: "Home"},
		Sources: []string{}, Excludes: []string{}, Warnings: []localapi.Warning{},
	}
	return newEnv(t, envOpts{fakeData: f, configure: func(c *Config) { c.Role = RoleDevice }})
}

// TestEnrolWaitingCancelAndStartAgain: the connecting page says since when,
// and its one button is "Cancel and start again" (contracts §28.1.3).
func TestEnrolWaitingCancelAndStartAgain(t *testing.T) {
	e := pendingEnv(t, localapi.LinkWaitingBox)
	b := e.browser()
	e.login(b)
	p := b.Get("/welcome/connect")
	if p.Status != 200 {
		t.Fatalf("status %d", p.Status)
	}
	for _, want := range []string{"Connecting since ", "Cancel and start again", "choose Cancel and start again, then enter the new code", "Connecting to <strong>Home</strong>"} {
		if !strings.Contains(p.Body, want) {
			t.Errorf("page lacks %q:\n%s", want, p.Body)
		}
	}
	if strings.Contains(p.Body, "0001") {
		t.Errorf("a zero time shows:\n%s", p.Body)
	}
	if f, ok := p.Forms()["enrol-cancel-form"]; !ok || f.Action != "/welcome/connect/cancel" {
		t.Fatalf("no cancel form: %+v", f)
	}
	p = b.Submit(p, "enrol-cancel-form", url.Values{})
	if p.Status != 200 || !strings.Contains(p.Body, "Connection code") {
		t.Errorf("after the cancel: %d\n%s", p.Status, p.Body)
	}
	var posted bool
	for _, c := range e.api.Calls() {
		posted = posted || (c.Method == "POST" && c.Path == "/v1/enrol/cancel")
	}
	if !posted {
		t.Error("the cancel was not sent")
	}
}

// TestSettingsCancelPending: Settings shows "Cancel connecting to BOX" for
// a pending link; the same route forgets it.
func TestSettingsCancelPending(t *testing.T) {
	for _, st := range []string{localapi.LinkWaitingBox, localapi.LinkConfirmNeeded} {
		e := pendingEnv(t, st)
		b := e.browser()
		e.login(b)
		p := b.Get("/settings")
		if p.Status != 200 || !strings.Contains(p.Body, "Cancel connecting to Home") {
			t.Fatalf("%s: settings %d\n%s", st, p.Status, p.Body)
		}
		if f, ok := p.Forms()["forget-form"]; !ok || f.Action != "/settings/forget" {
			t.Fatalf("%s: forget form %+v", st, f)
		}
		p = b.Submit(p, "forget-form", url.Values{"confirm": {"yes"}, "password": {testPassword}})
		if p.Status != 200 || !strings.Contains(p.Body, "The connection was cancelled") {
			t.Errorf("%s: after the cancel: %d\n%s", st, p.Status, p.Body)
		}
		var forgot bool
		for _, c := range e.api.Calls() {
			forgot = forgot || (c.Method == "POST" && c.Path == "/v1/enrol/forget")
		}
		if !forgot {
			t.Errorf("%s: forget was not sent", st)
		}
	}
}
