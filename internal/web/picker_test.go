package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

func setRequestOf(t *testing.T, body string) localapi.SetRequest {
	t.Helper()
	var req localapi.SetRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("request %s: %v", body, err)
	}
	return req
}

// TestSetFormPickerNoJS: the picker works with form posts alone: open
// the places, open a folder, tick it, save; browsing saves nothing and
// keeps what was typed (contracts §32.1).
func TestSetFormPickerNoJS(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Get("/sets/new")
	if !strings.Contains(p.Body, "Browse the folders") || strings.Contains(p.Body, "no folder browser") {
		t.Fatal("the set form offers no folder picker")
	}
	p = b.Submit(p, "set-form", url.Values{"label": {"Pics"}, "sources": {""}, "browse": {":start"}})
	if p.Status != http.StatusOK || !strings.Contains(p.Body, "Server data (/srv)") {
		t.Fatalf("places: %d %s", p.Status, p.Body)
	}
	if got := p.Forms()["set-form"].Fields.Get("label"); got != "Pics" {
		t.Errorf("label after browsing: %q", got)
	}
	p = b.Submit(p, "set-form", url.Values{"browse": {"/srv"}})
	if !strings.Contains(p.Body, `value="/srv/photos"`) || !strings.Contains(p.Body, "about 84 GB in 31,000 files") {
		t.Fatalf("listing of /srv: %s", p.Body)
	}
	if strings.Contains(p.Body, `name="pick" value="/srv/music"`) || !strings.Contains(p.Body, "a link to <code>/mnt/music</code>") {
		t.Error("a link can be ticked, or is not explained")
	}
	if strings.Contains(p.Body, "<script>alert") {
		t.Error("a folder name is not escaped")
	}
	if _, saved := lastCall(e.api.Calls(), "POST", "/v1/sets"); saved {
		t.Fatal("browsing saved the set")
	}
	// Tick photos and open the places again: the list holds it.
	p = b.Submit(p, "set-form", url.Values{"pick": {"/srv/photos"}, "browse": {":start"}})
	if got := p.Forms()["set-form"].Fields.Get("sources"); got != "/srv/photos" {
		t.Fatalf("sources after ticking: %q", got)
	}
	if !strings.Contains(p.Body, "About 84 GB in 31,000 files") {
		t.Error("no size line for the folders chosen")
	}
	// Untick in the listing: removed.
	p = b.Submit(p, "set-form", url.Values{"browse": {"/srv"}})
	if !strings.Contains(p.Body, `value="/srv/photos" checked`) {
		t.Error("a chosen folder is not ticked in the listing")
	}
	p2 := b.Submit(p, "set-form", url.Values{"pick": nil, "browse": {":close"}})
	if got := p2.Forms()["set-form"].Fields.Get("sources"); got != "" {
		t.Errorf("sources after unticking: %q", got)
	}
	// Save with the tick.
	b.Submit(p, "set-form", url.Values{"pick": {"/srv/photos"}})
	body, ok := lastCall(e.api.Calls(), "POST", "/v1/sets")
	if !ok {
		t.Fatal("the set was not created")
	}
	req := setRequestOf(t, body)
	if !slices.Equal(*req.Sources, []string{"/srv/photos"}) || *req.Label != "Pics" {
		t.Errorf("created %s", body)
	}
	// A typed path that does not exist: the problem, and the places.
	p = b.Submit(b.Get("/sets/new"), "set-form", url.Values{"browse": {":path"}, "browse_path": {"/nowhere"}})
	if !strings.Contains(p.Body, "no such folder") || !strings.Contains(p.Body, "Server data (/srv)") {
		t.Errorf("a missing folder: %s", p.Body)
	}
}

// TestSetFormPresets: a preset fills its folders and exclusions and
// saves nothing; "how long to keep" gives the preset's numbers, and typed
// numbers count when the list was not changed (contracts §32.2).
func TestSetFormPresets(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Submit(b.Get("/sets/new"), "set-form", url.Values{"label": {"Pics"}, "preset": {"photos"}})
	f := p.Forms()["set-form"].Fields
	if f.Get("sources") != "/srv/photos" || f.Get("excludes") != "@eaDir" || !strings.Contains(p.Body, "Photos: added /srv/photos") {
		t.Fatalf("after the preset: %v", f)
	}
	if _, saved := lastCall(e.api.Calls(), "POST", "/v1/sets"); saved {
		t.Fatal("a preset saved the set")
	}
	// A preset with nothing found says so.
	if p2 := b.Submit(p, "set-form", url.Values{"preset": {"documents"}}); !strings.Contains(p2.Body, "No documents folder was found") {
		t.Error("an empty preset is not explained")
	}
	if f.Get("keep") != localapi.KeepStandard {
		t.Errorf("a new set's keep: %q", f.Get("keep"))
	}
	b.Submit(p, "set-form", url.Values{"keep": {localapi.KeepLean}})
	body, _ := lastCall(e.api.Calls(), "POST", "/v1/sets")
	if r := setRequestOf(t, body).Retention; *r.KeepDaily != 7 || *r.KeepWeekly != 4 || *r.KeepMonthly != 3 || *r.KeepYearly != 0 {
		t.Errorf("lean: %s", body)
	}
	// The list left at Standard, a number changed: custom.
	b.Submit(p, "set-form", url.Values{"keep_daily": {"5"}})
	body, _ = lastCall(e.api.Calls(), "POST", "/v1/sets")
	if r := setRequestOf(t, body).Retention; *r.KeepDaily != 5 || *r.KeepMonthly != 12 {
		t.Errorf("custom: %s", body)
	}
	// The edit form names the preset the set has.
	e.api.editSet(func(s *localapi.Set) {
		s.Retention = localapi.SetRetention{KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 3}
	})
	if got := b.Get("/sets/" + setID + "/edit").Forms()["set-form"].Fields.Get("keep"); got != localapi.KeepLean {
		t.Errorf("edit keep: %q", got)
	}
}

// TestFoldersSizesJSON: the sizes for app.js need a session and change
// nothing; the estimate shows when there is a basis.
func TestFoldersSizesJSON(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	if resp := e.raw(b, "GET", "/folders/sizes?path=/srv/photos", nil, nil); resp.StatusCode == http.StatusOK && strings.Contains(bodyOf(resp), "84 GB") {
		t.Fatal("sizes without a session")
	}
	e.login(b)
	e.api.firstBackupS = 3 * 3600
	resp := e.raw(b, "GET", "/folders/sizes?path=/srv/photos", nil, nil)
	got := bodyOf(resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(got, "About 84 GB in 31,000 files") || !strings.Contains(got, "about 3 hours") {
		t.Errorf("sizes: %d %s", resp.StatusCode, got)
	}
	// The set form shows the estimate too.
	p := b.Submit(b.Get("/sets/new"), "set-form", url.Values{"preset": {"photos"}})
	if !strings.Contains(p.Body, "The first backup may take about 3 hours") {
		t.Error("no estimate on the set form")
	}
	e.api.sizesCounting = true
	p = b.Submit(p, "set-form", url.Values{"browse": {":close"}})
	if !strings.Contains(p.Body, "Counting…") {
		t.Error("no counting line")
	}
}

// TestWizardFoldersPresetAndKeep: the server wizard's folders step takes a
// preset (folders and exclusions) and how long to keep, and saves only
// with Next.
func TestWizardFoldersPresetAndKeep(t *testing.T) {
	e := newEnv(t, envOpts{empty: true})
	b := e.browser()
	e.login(b)
	p := b.Get("/welcome/folders")
	if !strings.Contains(p.Body, "Browse the folders") || p.Forms()["folders-form"].Fields.Get("keep") != localapi.KeepStandard {
		t.Fatalf("the folders step has no picker or keep list:\n%s", p.Body)
	}
	p = b.Submit(p, "folders-form", url.Values{"preset": {"photos"}})
	f := p.Forms()["folders-form"].Fields
	if f.Get("sources") != "/srv/photos" || f.Get("excludes") != "@eaDir" {
		t.Fatalf("after the preset: %v", f)
	}
	if _, saved := lastCall(e.api.Calls(), "POST", "/v1/sets"); saved {
		t.Fatal("a preset saved the set")
	}
	p = b.Submit(p, "folders-form", url.Values{"browse": {"/srv"}})
	if !strings.Contains(p.Body, `value="/srv/photos" checked`) {
		t.Error("the chosen folder is not ticked in the listing")
	}
	b.Submit(p, "folders-form", url.Values{"keep": {localapi.KeepLean}})
	body, ok := lastCall(e.api.Calls(), "POST", "/v1/sets")
	if !ok {
		t.Fatal("Next did not create the set")
	}
	req := setRequestOf(t, body)
	if !slices.Equal(*req.Sources, []string{"/srv/photos"}) || !slices.Equal(*req.Excludes, []string{"@eaDir"}) || *req.Retention.KeepMonthly != 3 {
		t.Errorf("created %s", body)
	}
}

// TestClientFoldersPickerAndPreset: a client's folders step and backup
// page take the picker and the presets; a preset's exclusions are kept
// until the save.
func TestClientFoldersPickerAndPreset(t *testing.T) {
	e, b := foldersEnv(t, []string{}, &localapi.FolderSuggestion{Sources: []string{"/srv/docs"}, Excludes: []string{}})
	p := b.Get("/welcome/folders")
	if !strings.Contains(p.Body, "Browse the folders") || strings.Contains(p.Body, "no folder browser") {
		t.Fatal("no picker on the client's folders step")
	}
	p = b.Submit(p, "folders-form", url.Values{"preset": {"home"}})
	if got := p.Forms()["folders-form"].Fields; got.Get("sources") != "/srv/docs\n/home" || !slices.Equal(got["extra_excludes"], []string{".cache", "node_modules"}) {
		t.Fatalf("after the preset: %v", got)
	}
	p = b.Submit(p, "folders-form", url.Values{"browse": {":start"}})
	if !strings.Contains(p.Body, "Server data (/srv)") {
		t.Error("no places")
	}
	if _, saved := lastCall(e.api.Calls(), "PUT", "/v1/device"); saved {
		t.Fatal("browsing saved the folders")
	}
	b.Submit(p, "folders-form", nil)
	body, ok := lastCall(e.api.Calls(), "PUT", "/v1/device")
	if !ok || !strings.Contains(body, "node_modules") || !strings.Contains(body, `"/home"`) {
		t.Errorf("saved %s", body)
	}
	// The backup page.
	p = b.Submit(b.Get("/backup"), "device-backup-form", url.Values{"preset": {"photos"}})
	if got := p.Forms()["device-backup-form"].Fields; !strings.Contains(got.Get("sources"), "/srv/photos") || !strings.Contains(got.Get("excludes"), "@eaDir") {
		t.Errorf("backup page after the preset: %v", got)
	}
}
