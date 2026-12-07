package web

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bwf/bwf/internal/localapi"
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
		Schedule: localapi.SetSchedule{IntervalS: 86400, At: "22:30", JitterS: 3 * 3600}, BoxName: "Box A"})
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
		t.Errorf("device_new ticks a box by default:\n%s", out)
	}
	for _, want := range []string{`name="dest"`, `value="` + partnerID + `"`, `name="all_friends"`, `name="quota"`, `value="50 GB"`, "stay on this box only"} {
		if !strings.Contains(out, want) {
			t.Errorf("device_new: no %s", want)
		}
	}
	out = render("device_new.html", deviceNewForm(st, "Laptop", false, "", "", map[string]bool{partnerID: true}))
	if strings.Count(out, "checked") != 1 {
		t.Errorf("device_new does not keep the friend ticked:\n%s", out)
	}
}
