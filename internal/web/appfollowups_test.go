package web

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestFollowupTemplates renders the pages the owner follow-ups changed
// (contracts §25.2, §25.3, §25.5) with representative data: no template
// error, and the words a person reads.
func TestFollowupTemplates(t *testing.T) {
	e := plainEnv(t)
	s := e.srv
	render := func(name string, data any) string {
		t.Helper()
		p := s.newPage(nil, "t", "")
		p.Data = data
		rec := httptest.NewRecorder()
		s.render(rec, 200, name, p)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	// The device's first folders page: the window's end, past midnight.
	out := render("device_folders.html", deviceFoldersData{
		Schedule: localapi.SetSchedule{IntervalS: 86400, At: "22:30", JitterS: 3 * 3600}, BoxName: "Server A"})
	if !strings.Contains(out, "starting between 22:30 and 01:30") {
		t.Errorf("device_folders: no window\n%s", out)
	}
	out = render("device_backup.html", deviceBackupData{Every: "1d", Choices: []string{"1d"}, At: "22:30", Until: "01:30"})
	for _, want := range []string{`name="at"`, `name="until"`, `value="01:30"`} {
		if !strings.Contains(out, want) {
			t.Errorf("device_backup: no %s", want)
		}
	}
}

// TestFollowupBoxTemplates: the box's "add a device" form ticks nothing
// and says where the backups stay; the settings page shows the default
// storage limit for new devices.
func TestFollowupBoxTemplates(t *testing.T) {
	e := newEnv(t, envOpts{})
	s := e.srv
	render := func(name string, data any) string {
		t.Helper()
		p := s.newPage(nil, "t", "")
		p.Data = data
		rec := httptest.NewRecorder()
		s.render(rec, 200, name, p)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	st := localapi.Status{Partners: []localapi.Partner{{ID: partnerID, Name: "Bob"}}}
	out := render("device_new.html", deviceNewForm(st, "", false, "50 GB", "", nil))
	if strings.Contains(out, "checked") {
		t.Errorf("device_new ticks a server by default:\n%s", out)
	}
	for _, want := range []string{`name="dest"`, `value="` + partnerID + `"`, `name="all_friends"`, `name="quota"`, `value="50 GB"`, "stay on this server only"} {
		if !strings.Contains(out, want) {
			t.Errorf("device_new: no %s", want)
		}
	}
	out = render("device_new.html", deviceNewForm(st, "Client", false, "", "", map[string]bool{partnerID: true}))
	if strings.Count(out, "checked") != 1 {
		t.Errorf("device_new does not keep the friend ticked:\n%s", out)
	}
}

// u64 prints an optional size for failure messages.
func u64(p *uint64) string {
	if p == nil {
		return "absent"
	}
	return strconv.FormatUint(*p, 10)
}

// lastCall is the body of the last call the fake received for method and
// path.
func (f *fakeAPI) lastCall(t *testing.T, method, path string) string {
	t.Helper()
	cs := f.Calls()
	for i := len(cs) - 1; i >= 0; i-- {
		if cs[i].Method == method && cs[i].Path == path {
			return cs[i].Body
		}
	}
	t.Fatalf("no %s %s call", method, path)
	return ""
}

// TestDeviceFormsKeepLimits: the box's device forms send what the owner
// chose (contracts §25.2, §25.3). "Add a device" with only a name makes a
// home-only enrolment (no friend, not every friend) with the box's
// default limit, which the form shows as exact text; a friend ticked is
// sent as the destination. Saving the Settings devices section or a
// device's page unchanged keeps each limit to the byte (1 GiB and 1.99 TB
// would come back as 1 GB and 1.9 TB if shown with FormatQuota).
func TestDeviceFormsKeepLimits(t *testing.T) {
	f := newFakeAPI(t, false)
	def, capB, devQ := uint64(1<<30), uint64(1_990_000_000_000), uint64(200<<30+(1<<29))
	f.settings.DeviceDefaultQuotaBytes = &def
	f.settings.DeviceStoreCapBytes = &capB
	f.device = localapi.Device{ID: deviceID, Name: "Client", SetID: setID, QuotaBytes: devQ, BackupOldDays: 0}
	e := newEnv(t, envOpts{fakeData: f})
	b := e.browser()
	e.login(b)

	type addReq struct {
		Name         string    `json:"name"`
		AllFriends   *bool     `json:"all_friends"`
		Destinations *[]string `json:"destinations"`
		HomeOnly     bool      `json:"home_only"`
		QuotaBytes   *uint64   `json:"quota_bytes"`
		Expires      int64     `json:"expires_seconds"`
	}
	add := func(values url.Values) addReq {
		t.Helper()
		p := b.Get("/clients/new")
		if p.Status != 200 {
			t.Fatalf("GET /devices/new: %d", p.Status)
		}
		if q := p.Forms()["device-new-form"].Fields.Get("quota"); q != "1 GiB" {
			t.Fatalf("the add form shows the default limit as %q, want 1 GiB", q)
		}
		res := b.Submit(p, "device-new-form", values)
		if res.Status != 200 || !strings.Contains(res.Body, "bwfdev1:abcdefghjk") {
			t.Fatalf("POST /devices/new: %d %s", res.Status, res.Body)
		}
		var req addReq
		if err := json.Unmarshal([]byte(f.lastCall(t, "POST", "/v1/devices")), &req); err != nil {
			t.Fatal(err)
		}
		return req
	}
	// Only a name: home only, the default limit to the byte.
	req := add(url.Values{"name": {"Client A"}})
	if !req.HomeOnly || req.Destinations != nil || req.AllFriends != nil || req.QuotaBytes == nil || *req.QuotaBytes != def {
		t.Errorf("add with only a name sent %+v (quota %v), want home only with %d bytes", req, u64(req.QuotaBytes), def)
	}
	if req.Expires != 86400 {
		t.Errorf("default code life sent %d, want 86400", req.Expires)
	}
	// One hour chosen (contracts §29).
	if req = add(url.Values{"name": {"Client C"}, "expires": {"3600"}}); req.Expires != 3600 {
		t.Errorf("1 hour sent %d", req.Expires)
	}
	// A friend ticked: that friend, not home only.
	req = add(url.Values{"name": {"Client B"}, "dest": {partnerID}})
	if req.HomeOnly || req.AllFriends != nil || req.Destinations == nil || len(*req.Destinations) != 1 || (*req.Destinations)[0] != partnerID {
		t.Errorf("add with a friend ticked sent %+v", req)
	}

	// Settings, devices section, saved unchanged.
	p := b.Get("/settings")
	if res := b.Submit(p, "devices-settings-form", nil); res.Status != 200 {
		t.Fatalf("POST /settings/devices: %d %s", res.Status, res.Body)
	}
	var set localapi.Settings
	if err := json.Unmarshal([]byte(f.lastCall(t, "PUT", "/v1/settings")), &set); err != nil {
		t.Fatal(err)
	}
	if set.DeviceDefaultQuotaBytes == nil || *set.DeviceDefaultQuotaBytes != def || set.DeviceStoreCapBytes == nil || *set.DeviceStoreCapBytes != capB {
		t.Errorf("Settings saved unchanged sent default %v and cap %v, want %d and %d",
			u64(set.DeviceDefaultQuotaBytes), u64(set.DeviceStoreCapBytes), def, capB)
	}

	// A device's page saved unchanged: nothing to change.
	before := len(f.Calls())
	p = b.Get("/clients/" + deviceID)
	if p.Status != 200 {
		t.Fatalf("GET /devices/%s: %d", deviceID, p.Status)
	}
	res := b.Submit(p, "device-edit-form", nil)
	if res.Status != 200 || !strings.Contains(res.Body, "Nothing changed") {
		t.Errorf("the client page saved unchanged: %d %s", res.Status, res.Body)
	}
	for _, c := range f.Calls()[before:] {
		if c.Method == "PUT" {
			t.Errorf("the client page saved unchanged sent %s %s %s", c.Method, c.Path, c.Body)
		}
	}
}
