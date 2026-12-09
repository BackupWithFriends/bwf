package web

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestJoinNotice: a device that joined shows on the home page, the
// devices page and its own page until the owner hides it (contracts
// §29); the button sends dismiss_join_notice and goes back.
func TestJoinNotice(t *testing.T) {
	f := newFakeAPI(t, false)
	notice := localapi.JoinNoticeText("Client X", "windows", "amd64", "2026-12-09 10:00")
	f.device = localapi.Device{ID: deviceID, Name: "Client X", SetID: setID, OS: "windows", Arch: "amd64",
		JoinNotice: notice, Runs: []localapi.DeviceRun{}, Warnings: []localapi.Warning{}, Destinations: []string{}}
	f.status.Devices = []localapi.Device{f.device}
	e := newEnv(t, envOpts{fakeData: f})
	b := e.browser()
	e.login(b)
	want := `Client X (windows/amd64) connected on 2026-12-09 10:00. Not yours? Remove it: bwf client revoke &#34;Client X&#34;`
	for _, c := range []struct{ path, back, to string }{
		{"/", "home", "/"}, {"/clients", "devices", "/clients"}, {"/clients/" + deviceID, "device", "/clients/" + deviceID},
	} {
		p := b.Get(c.path)
		if p.Status != 200 || !strings.Contains(p.Body, want) {
			t.Fatalf("%s: %d no notice:\n%s", c.path, p.Status, p.Body)
		}
		form, ok := p.Forms()["join-dismiss-"+deviceID]
		if !ok || form.Action != "/clients/"+deviceID+"/dismiss" || form.Fields.Get("back") != c.back {
			t.Fatalf("%s: dismiss form %+v", c.path, form)
		}
		res := b.Submit(p, "join-dismiss-"+deviceID, nil)
		if res.Status != 200 || !strings.HasSuffix(res.URL, c.to) || !strings.Contains(res.Body, "The notice that Client X joined is hidden.") {
			t.Fatalf("%s: dismiss: %d\n%s", c.path, res.Status, res.Body)
		}
		var req localapi.DeviceUpdate
		if err := json.Unmarshal([]byte(f.lastCall(t, "PUT", "/v1/devices/"+deviceID)), &req); err != nil || !req.DismissJoinNotice || req.Name != nil {
			t.Fatalf("%s: sent %+v %v", c.path, req, err)
		}
	}
	f.status.Devices[0].JoinNotice = ""
	f.device.JoinNotice = ""
	if p := b.Get("/"); strings.Contains(p.Body, "connected on 2026") {
		t.Errorf("a dismissed notice shows")
	}
}

// TestConfirmReattach: a device that continues an earlier set shows
// Confirm and Reject on the home and Devices pages; its page confirms it
// with the ticked box and the admin password (contracts §29.12).
func TestConfirmReattach(t *testing.T) {
	f := newFakeAPI(t, false)
	f.device = localapi.Device{ID: deviceID, Name: "Client X", SetID: setID, OS: "windows", Arch: "amd64", Words: "one two three four five six",
		ConfirmNeeded: true, ContinuesSet: "Client X", Runs: []localapi.DeviceRun{}, Warnings: []localapi.Warning{}, Destinations: []string{},
		JoinNotice: localapi.ConfirmNoticeText("Client X", "windows", "amd64", "2026-12-09 10:00", "Client X", "one two three four five six", "2026-12-16 10:00")}
	f.status.Devices = []localapi.Device{f.device}
	e := newEnv(t, envOpts{fakeData: f})
	b := e.browser()
	e.login(b)
	for _, path := range []string{"/", "/clients"} {
		p := b.Get(path)
		if !strings.Contains(p.Body, `id="join-confirm-`+deviceID+`" href="/clients/`+deviceID+`#confirm"`) ||
			!strings.Contains(p.Body, `id="join-reject-`+deviceID+`" href="/clients/`+deviceID+`/revoke"`) ||
			!strings.Contains(p.Body, "Waiting for your confirmation") {
			t.Errorf("%s:\n%s", path, p.Body)
		}
		if _, ok := p.Forms()["join-dismiss-"+deviceID]; ok {
			t.Errorf("%s: a waiting client can be hidden", path)
		}
	}
	p := b.Get("/clients/" + deviceID)
	if !strings.Contains(p.Body, "one two three four five six") {
		t.Fatalf("no words:\n%s", p.Body)
	}
	res := b.Submit(p, "device-confirm-form", url.Values{"words_match": {""}, "password": {testPassword}})
	if res.Status != 400 {
		t.Errorf("without the tick: %d", res.Status)
	}
	res = b.Submit(b.Get("/clients/"+deviceID), "device-confirm-form", url.Values{"words_match": {"yes"}, "password": {"wrong password!"}})
	for _, c := range f.Calls() {
		if c.Method == "POST" && c.Path == "/v1/devices/"+deviceID+"/confirm" {
			t.Fatalf("confirmed with a wrong password (%d)", res.Status)
		}
	}
	res = b.Submit(b.Get("/clients/"+deviceID), "device-confirm-form", url.Values{"words_match": {"yes"}, "password": {testPassword}})
	if res.Status != 200 || !strings.Contains(res.Body, "Client X is confirmed") {
		t.Fatalf("confirm: %d\n%s", res.Status, res.Body)
	}
	f.lastCall(t, "POST", "/v1/devices/"+deviceID+"/confirm")

	// The code page says a reattach code needs this confirmation; an
	// ordinary code's page does not.
	res = b.Submit(b.Get("/clients/new"), "device-new-form", url.Values{"name": {"Client X"}, "set": {setID}})
	if res.Status != 200 || !strings.Contains(res.Body, `id="code-continues"`) {
		t.Errorf("reattach code page: %d\n%s", res.Status, res.Body)
	}
	res = b.Submit(b.Get("/clients/new"), "device-new-form", url.Values{"name": {"Client Y"}})
	if res.Status != 200 || strings.Contains(res.Body, `id="code-continues"`) {
		t.Errorf("ordinary code page: %d\n%s", res.Status, res.Body)
	}
}
