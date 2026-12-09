package web

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bwf/bwf/internal/localapi"
)

// TestJoinNotice: a device that joined shows on the home page, the
// devices page and its own page until the owner hides it (contracts
// §29); the button sends dismiss_join_notice and goes back.
func TestJoinNotice(t *testing.T) {
	f := newFakeAPI(t, false)
	notice := localapi.JoinNoticeText("Laptop X", "windows", "amd64", "2026-12-09 10:00")
	f.device = localapi.Device{ID: deviceID, Name: "Laptop X", SetID: setID, OS: "windows", Arch: "amd64",
		JoinNotice: notice, Runs: []localapi.DeviceRun{}, Warnings: []localapi.Warning{}, Destinations: []string{}}
	f.status.Devices = []localapi.Device{f.device}
	e := newEnv(t, envOpts{fakeData: f})
	b := e.browser()
	e.login(b)
	want := `Laptop X (windows/amd64) joined this box on 2026-12-09 10:00. Not yours? Remove it: bwf device revoke &#34;Laptop X&#34;`
	for _, c := range []struct{ path, back, to string }{
		{"/", "home", "/"}, {"/devices", "devices", "/devices"}, {"/devices/" + deviceID, "device", "/devices/" + deviceID},
	} {
		p := b.Get(c.path)
		if p.Status != 200 || !strings.Contains(p.Body, want) {
			t.Fatalf("%s: %d no notice:\n%s", c.path, p.Status, p.Body)
		}
		form, ok := p.Forms()["join-dismiss-"+deviceID]
		if !ok || form.Action != "/devices/"+deviceID+"/dismiss" || form.Fields.Get("back") != c.back {
			t.Fatalf("%s: dismiss form %+v", c.path, form)
		}
		res := b.Submit(p, "join-dismiss-"+deviceID, nil)
		if res.Status != 200 || !strings.HasSuffix(res.URL, c.to) || !strings.Contains(res.Body, "The notice that Laptop X joined is hidden.") {
			t.Fatalf("%s: dismiss: %d\n%s", c.path, res.Status, res.Body)
		}
		var req localapi.DeviceUpdate
		if err := json.Unmarshal([]byte(f.lastCall(t, "PUT", "/v1/devices/"+deviceID)), &req); err != nil || !req.DismissJoinNotice || req.Name != nil {
			t.Fatalf("%s: sent %+v %v", c.path, req, err)
		}
	}
	f.status.Devices[0].JoinNotice = ""
	f.device.JoinNotice = ""
	if p := b.Get("/"); strings.Contains(p.Body, "joined this box") {
		t.Errorf("a dismissed notice shows")
	}
}
