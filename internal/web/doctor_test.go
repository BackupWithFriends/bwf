package web

import (
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestDiagnosticsChecklist: the checklist is at the top of /diagnostics
// for both roles, without bwfd and web, with the word, the message, the
// time and the fix; hostile text is escaped; a failing call shows why.
func TestDiagnosticsChecklist(t *testing.T) {
	for _, device := range []bool{false, true} {
		f := newFakeAPI(t, true)
		if device {
			f.status.Role = "device"
			f.doctor = &localapi.Doctor{Role: "device", DataDir: "/data", Checks: []localapi.DoctorCheck{
				{ID: "restic", Status: "ok", Message: "restic 0.18.1 (bundled) at /bin/restic"},
				{ID: "link", Status: "todo", Message: "Not connected to a server yet", Fix: "Ask your server for a connection code"},
				{ID: "box", Status: "fail", Message: "Home is not reachable: no answer", Fix: "Check that Home is switched on"},
				{ID: "web", Status: "ok", Message: "bwf's pages are served at http://127.0.0.1:8420/"},
				{ID: "last_backup", Status: "ok", Message: "Last backup", At: time.Now().Add(-2 * time.Hour)},
			}}
		}
		e := newEnv(t, envOpts{fakeData: f, configure: func(c *Config) {
			if device {
				c.Role = RoleDevice
			}
		}})
		b := e.browser()
		e.login(b)
		p := b.Get("/diagnostics")
		if p.Status != 200 {
			t.Fatalf("client=%v: status %d", device, p.Status)
		}
		body := p.Body
		i := strings.Index(body, `<section id="checklist"`)
		j := strings.Index(body, "Checking the network can take")
		if i < 0 || j < i {
			t.Fatalf("client=%v: no checklist before the rest:\n%s", device, body)
		}
		list := body[i:j]
		if strings.Contains(list, "bwfd") || strings.Contains(list, "pages are served") {
			t.Errorf("client=%v: bwfd or web in the checklist:\n%s", device, list)
		}
		if strings.Contains(list, "<script") || strings.Contains(list, "<img") {
			t.Errorf("client=%v: unescaped text:\n%s", device, list)
		}
		wants := []string{`<li data-status="ok"><strong>OK</strong> restic 0.18.1`, "no relay server"}
		if device {
			wants = append(wants,
				`<li data-status="todo"><strong>TODO</strong> Not connected to a server yet`, "Next: Ask your server for a connection code",
				`<li data-status="fail"><strong>FAIL</strong> Home is not reachable: no answer`, "Fix: Check that Home is switched on",
				`<li data-status="ok"><strong>OK</strong> Last backup (`)
		} else {
			wants = append(wants, `<li data-status="warn"><strong>WARN</strong> &lt;img src=x onerror=alert(1)&gt; (`,
				"Fix: &lt;script&gt;", `<li data-status="fail"><strong>FAIL</strong> Only 800 MB free`)
		}
		for _, w := range wants {
			if !strings.Contains(list, w) {
				t.Errorf("client=%v: the checklist lacks %q:\n%s", device, w, list)
			}
		}
	}
}

// TestDiagnosticsChecklistFails: a failing call is said on the page, and
// the rest of the page is still there.
func TestDiagnosticsChecklistFails(t *testing.T) {
	f := newFakeAPI(t, false)
	f.errs["GET /v1/doctor"] = localapi.ErrorBody{Error: "internal", Message: "the checklist broke"}
	e := newEnv(t, envOpts{fakeData: f})
	b := e.browser()
	e.login(b)
	p := b.Get("/diagnostics")
	if p.Status != 200 || !strings.Contains(p.Body, "The checklist is not available: The checklist broke") ||
		!strings.Contains(p.Body, "Meeting point") {
		t.Errorf("status %d:\n%s", p.Status, p.Body)
	}
}

// TestDiagnosticsEventWords: the list of recent events names each kind in
// words on both roles, never the API's value (contracts §30).
func TestDiagnosticsEventWords(t *testing.T) {
	cases := []struct {
		device bool
		kind   string
		word   string
	}{
		{false, "rendezvous", "Meeting point"},
		{false, "devices", "Clients"},
		{false, "installed", "Friend&#39;s addresses"},
		{false, "blob_rejected", "Rejected message"},
		{true, "rendezvous", "Meeting point"},
		{true, "device", "This computer"},
		{true, "not_connected", "Not connected"},
	}
	for _, device := range []bool{false, true} {
		f := newFakeAPI(t, true)
		f.events = []localapi.Event{}
		for _, c := range cases {
			if c.device == device {
				f.events = append(f.events, localapi.Event{At: time.Now(), Kind: c.kind, Message: "something happened"})
			}
		}
		if device {
			f.status.Role = "device"
		}
		e := newEnv(t, envOpts{fakeData: f, configure: func(c *Config) {
			if device {
				c.Role = RoleDevice
			}
		}})
		b := e.browser()
		e.login(b)
		p := b.Get("/diagnostics")
		if p.Status != 200 {
			t.Fatalf("client=%v: status %d", device, p.Status)
		}
		for _, c := range cases {
			if c.device != device {
				continue
			}
			if !strings.Contains(p.Body, `<td data-label="Kind">`+c.word+`</td>`) {
				t.Errorf("client=%v: %q is not shown as %q", device, c.kind, c.word)
			}
			if strings.Contains(p.Body, `<td data-label="Kind">`+c.kind+`</td>`) {
				t.Errorf("client=%v: the raw kind %q shows", device, c.kind)
			}
		}
	}
}
