package e2e

// The web UI of both roles for laptops (contracts §24.13, §24.19.2 item
// 7, task test 6), driven as a browser would: no JavaScript, forms
// submitted with what the page offers, redirects followed.
//
// §24.13 gives paths, templates and the data each page shows, but no
// element ids and no field names. The tests therefore find a form by the
// path it posts to, and fields by their type (the first text field, the
// password field, the checkbox), and read what a person reads: the visible
// text. Contract ambiguities this left are listed in the report.

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/daemon"
)

// startHomeWeb is startHome with the web UI on a free loopback port.
func (w *world) startHomeWeb(name string, n int) *box {
	w.t.Helper()
	bin := s2Restic(w.t)
	b := w.startBox(name, func(c *daemon.Config) {
		c.Timing = devTiming(w.t, nil)
		c.ResticPath = bin
		c.WebUI = true
		c.WebAddr = "127.0.0.1:0"
	})
	b.putSettings(map[string]any{"forwarder_bind": w.loopbackAddr(n)})
	b.setManualEndpoint()
	return b
}

// findForm returns the first form of the page that posts (or gets) to a
// path ending in suffix.
func devFindForm(p *wpage, suffix string) (string, *wform) {
	for key, f := range p.forms() {
		act := f.action
		if i := strings.IndexAny(act, "?#"); i >= 0 {
			act = act[:i]
		}
		if strings.HasSuffix(act, suffix) {
			return key, f
		}
	}
	return "", nil
}

// mustForm is findForm that fails the test when there is none.
func devMustForm(t *testing.T, p *wpage, suffix string) (string, *wform) {
	t.Helper()
	key, f := devFindForm(p, suffix)
	if f == nil {
		var acts []string
		for _, ff := range p.forms() {
			acts = append(acts, ff.action)
		}
		t.Fatalf("%s (%d): no form posting to ...%s; forms post to %v; %s", p.URL, p.Status, suffix, acts, p.notice())
	}
	return key, f
}

// fill returns the values a person would enter: typed into the form's first
// empty text field (or textarea), the admin password into its password
// field, and the checkbox that is not ticked by default ticked when tick is
// true (every checkbox that is ticked by default stays).
func fill(f *wform, typed, password string, tick bool) url.Values {
	over := url.Values{}
	done := false
	for _, fl := range f.fields {
		switch {
		case fl.typ == "password" && fl.name != "":
			over.Set(fl.name, password)
		case fl.typ == "checkbox" && fl.name != "" && !fl.checked:
			if tick {
				v := fl.value
				if v == "" {
					v = "on"
				}
				over.Set(fl.name, v)
			}
		case (fl.typ == "text" || fl.typ == "textarea") && fl.name != "" && fl.value == "" && !done && typed != "":
			over.Set(fl.name, typed)
			done = true
		}
	}
	return over
}

// settle follows a page's meta refresh, as a browser does, until cond holds.
func settle(br *wbrowser, p *wpage, what string, cond func(*wpage) bool) *wpage {
	return br.until(p, 60*time.Second, what, cond)
}

// TestDeviceWebFlows: "add a device" on the box and the enrolment on the
// device, as a browser would; then the device's own pages (home, backup,
// history, snapshots, browse, restore, settings), and on the box the
// device page, rename and revoke. Each role's pages are 404 on the other.
func TestDeviceWebFlows(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHomeWeb("box-a", 2)
	d := w.startDevice("device-1", true, nil)
	brA, _ := w.uiSetup(a)
	brD, _ := w.uiSetup(d)

	// --- The device starts in its own wizard, not the box's (§24.13.2).
	pd := brD.get("/")
	if !strings.HasSuffix(pd.URL, "/welcome/enrol") {
		t.Fatalf("a new device's UI leads to %s, want /welcome/enrol", pd.URL)
	}
	if addrs, _ := d.mustAPI("GET", "/v1/web", nil)["addresses"].([]any); len(addrs) == 0 || !strings.HasPrefix(addrs[0].(string), "127.0.0.1:") {
		t.Errorf("the device's web UI listens on %v, want loopback", addrs)
	}
	for _, path := range []string{"/devices", "/sets", "/partners", "/welcome/name", "/devices/new"} {
		if p := brD.get(path); p.Status != http.StatusNotFound {
			t.Errorf("a device serves the box page %s: %d", path, p.Status)
		}
	}

	// --- Box: add a device.
	pa := brA.get("/devices")
	if pa.Status != 200 || strings.Contains(pa.URL, "/welcome") {
		// The wizard stands in the way: finish it and go on.
		t.Logf("GET /devices on a fresh box ended at %s (%d); finishing the box wizard", pa.URL, pa.Status)
		p := brA.get("/")
		p = w.uiWizardName(brA, p, "Box A home")
		p = w.uiWizardFolders(p, "Box files", uiSetFolder(t, 90))
		_, _ = w.uiWizardSheet(p)
		pa = brA.get("/devices")
	}
	if pa.Status != 200 || !strings.Contains(pa.visibleText(), "Devices") {
		t.Fatalf("GET /devices = %d at %s: %s", pa.Status, pa.URL, pa.visibleText())
	}
	for _, path := range []string{"/welcome/enrol", "/backup", "/restore", "/history"} {
		if p := brA.get(path); p.Status != http.StatusNotFound {
			t.Errorf("a box serves the device page %s: %d", path, p.Status)
		}
	}
	if p := brA.send(http.MethodPost, "/backup/now", url.Values{}, reqOpt{}); p.Status != http.StatusNotFound {
		t.Errorf("a box serves POST /backup/now: %d", p.Status)
	}
	pn := brA.get("/devices/new")
	key, nf := devMustForm(t, pn, "/devices/new")
	ticked := false
	for _, fl := range nf.fields {
		if (fl.typ == "checkbox" || fl.typ == "radio") && fl.checked {
			ticked = true
		}
	}
	if ticked {
		t.Errorf("a checkbox is ticked by default on /devices/new: a new device's set is home only until friends are picked (§25.3)")
	}
	if !strings.Contains(pn.visibleText(), "on this box only") {
		t.Errorf("/devices/new does not say that the backups stay on this box only: %s", pn.visibleText())
	}
	code := pn.submit(key, fill(nf, "Laptop A", webTestPassword, false))
	if code.Status != 200 {
		t.Fatalf("POST /devices/new = %d %s", code.Status, code.notice())
	}
	if !strings.Contains(code.Header.Get("Cache-Control"), "no-store") {
		t.Errorf("the code page is not no-store: %q", code.Header.Get("Cache-Control"))
	}
	if code.location() != "" {
		t.Errorf("the code page is a redirect to %s: the code must be rendered directly", code.location())
	}
	m := regexp.MustCompile(`[0-9a-hjkmnp-tv-z]{5}-[0-9a-hjkmnp-tv-z]{5}@127\.0\.0\.1:\d+`).FindString(code.visibleText())
	if m == "" {
		t.Fatalf("the code page shows no code: %s", code.visibleText())
	}
	if !strings.Contains(strings.ToLower(code.visibleText()), "bwf enrol") {
		t.Errorf("the code page does not tell what to run on the laptop (bwf enrol): %s", code.visibleText())
	}
	if !strings.Contains(strings.ToLower(code.visibleText()), "recovery") {
		t.Errorf("the first device made the household key but the code page shows no recovery warning (§24.13.3)")
	}
	enrID := code.linkMatching(regexp.MustCompile(`/devices/enrolments/([0-9a-f]{32})`))[1]
	// The code is not shown again.
	ep := brA.get("/devices/enrolments/" + enrID)
	if ep.Status != 200 || strings.Contains(ep.Body, canonicalCode(m)) {
		t.Errorf("the enrolment page (%d) shows the code again", ep.Status)
	}
	if _, ok := ep.metaRefresh(); !ok {
		t.Errorf("a waiting enrolment page does not refresh itself")
	}

	// --- Device: enter the code.
	ek, ef := devMustForm(t, pd, "/welcome/enrol")
	if ef.textName() == "" {
		t.Fatalf("the code form has no text field: %+v", ef.fields)
	}
	dp := pd.submit(ek, url.Values{ef.textName(): {m}})
	if dp.Status != 200 {
		t.Fatalf("entering the code: %d %s", dp.Status, dp.notice())
	}
	if strings.Contains(dp.Body, canonicalCode(m)) {
		t.Errorf("the device's page fills the code back in")
	}
	cand := a.waitEnrolState(enrID, "confirm_needed", 30*time.Second)
	words := jstr(cand, "words")
	if !strings.Contains(strings.ToLower(dp.visibleText()), words) {
		t.Errorf("the device page does not show the six words %q: %s", words, dp.visibleText())
	}
	for _, want := range []string{a.name, "Laptop A"} {
		if !strings.Contains(dp.visibleText(), want) {
			t.Errorf("the device page does not name %q: %s", want, dp.visibleText())
		}
	}
	// The box page shows the same words and what the device is.
	ep = brA.get("/devices/enrolments/" + enrID)
	if !strings.Contains(strings.ToLower(ep.visibleText()), words) || !strings.Contains(ep.visibleText(), runtime.GOOS) {
		t.Errorf("the box's enrolment page lacks the words %q or the device's OS: %s", words, ep.visibleText())
	}
	cfKey, cf := devMustForm(t, ep, "/confirm")

	// --- The device's user says "They match".
	if _, no := devFindForm(dp, "/welcome/enrol/cancel"); no == nil {
		t.Errorf("the device page has no \"They do not match\" form")
	}
	mk, _ := devMustForm(t, dp, "/welcome/enrol/confirm")
	waiting := dp.submit(mk, nil)
	if waiting.Status != 200 {
		t.Fatalf("They match: %d %s", waiting.Status, waiting.notice())
	}
	d.waitLinkState("waiting_box", 20*time.Second)
	waiting = brD.get("/welcome/enrol")
	if !strings.Contains(strings.ToLower(waiting.visibleText()), "confirm on the box") && !strings.Contains(strings.ToLower(waiting.visibleText()), "now confirm") {
		t.Errorf("the waiting page does not say to confirm on the box: %s", waiting.visibleText())
	}
	if _, ok := waiting.metaRefresh(); !ok {
		t.Errorf("the waiting page does not refresh itself")
	}

	// --- The box's admin: refused without the ticked box, refused with a
	// wrong password, then confirmed.
	noTick := ep.submit(cfKey, fill(cf, "", webTestPassword, false))
	if noTick.Status != http.StatusBadRequest {
		t.Errorf("confirming without ticking \"the six words match\" = %d, want 400", noTick.Status)
	}
	badPw := ep.submit(cfKey, fill(cf, "", "not the password at all", true))
	if badPw.Status == 200 && strings.Contains(badPw.URL, "/devices/") && !strings.Contains(badPw.URL, "/enrolments/") {
		t.Errorf("confirming with a wrong password enrolled the device")
	}
	if n := len(a.devices()); n != 0 {
		t.Fatalf("%d devices enrolled by a refused confirmation", n)
	}
	done := ep.submit(cfKey, fill(cf, "", webTestPassword, true))
	if done.Status != 200 || !regexp.MustCompile(`/devices/[0-9a-f]{32}$`).MatchString(done.URL) {
		t.Fatalf("confirming ended at %s (%d) %s", done.URL, done.Status, done.notice())
	}
	devID := regexp.MustCompile(`/devices/([0-9a-f]{32})$`).FindStringSubmatch(done.URL)[1]
	d.waitLinkState("active", 60*time.Second)
	dev := a.device("Laptop A")
	setID := deviceSetID(t, dev)
	if jstr(dev, "id") != devID {
		t.Errorf("the page led to device %s, the box's device is %s", devID, jstr(dev, "id"))
	}

	// --- Device wizard step D2: folders; the first backup starts at once.
	wz := brD.get("/welcome")
	if !strings.HasSuffix(wz.URL, "/welcome/folders") {
		t.Fatalf("after enrolling, the device wizard is at %s, want /welcome/folders", wz.URL)
	}
	fk, ff := devMustForm(t, wz, "/welcome/folders")
	src := srcDir(t, 91)
	field := ff.textName()
	if field == "" {
		t.Fatalf("the folders form has no text field: %+v", ff.fields)
	}
	after := wz.submit(fk, url.Values{field: {src}})
	if after.Status != 200 || strings.Contains(after.URL, "/welcome") {
		t.Fatalf("saving the folders ended at %s (%d) %s", after.URL, after.Status, after.notice())
	}
	waitFor(t, 2*time.Minute, "the device's first backup", func() string {
		if run := d.deviceRun(); jtime(run, "last_success_at").IsZero() {
			return "run = " + dump(run)
		}
		return ""
	})
	if n := runOf(a.getSet(setID)).Snapshots; n != 1 {
		t.Errorf("the box's set has %d snapshots after the first backup, want 1", n)
	}

	// --- The device's pages.
	hp := brD.get("/")
	if hp.Status != 200 || !strings.Contains(hp.visibleText(), a.name) {
		t.Errorf("the device home (%d) does not name its box: %s", hp.Status, hp.visibleText())
	}
	bk, _ := devMustForm(t, hp, "/backup/now")
	if r := hp.submit(bk, nil); r.Status != 200 {
		t.Errorf("Back up now: %d %s", r.Status, r.notice())
	}
	waitFor(t, 2*time.Minute, "the second backup (Back up now)", func() string {
		if n := runOf(a.getSet(setID)).Snapshots; n < 2 {
			return "snapshots " + dump(n)
		}
		return ""
	})
	for _, path := range []string{"/backup", "/history", "/settings", "/diagnostics"} {
		if p := brD.get(path); p.Status != 200 {
			t.Errorf("GET %s on the device = %d", path, p.Status)
		}
	}
	if st := brD.get("/settings"); !strings.Contains(strings.ToLower(st.visibleText()), "forget") {
		t.Errorf("the device settings have no \"Forget this box\"")
	}
	if h := brD.get("/history"); !strings.Contains(strings.ToLower(h.visibleText()), "ok") {
		t.Errorf("the history page does not show the successful runs: %s", h.visibleText())
	}
	sp := brD.get("/snapshots")
	snapID := sp.linkMatching(regexp.MustCompile(`/snapshots/([0-9a-f]{8,64})`))[1]
	entries, _ := os.ReadDir(src)
	var oneFile string
	for _, e := range entries {
		// A regular file: srcDir also makes a dangling symbolic link,
		// which restores as a link whose content cannot be read.
		if e.Type().IsRegular() {
			oneFile = filepath.Join(src, e.Name())
			break
		}
	}
	bp := brD.get("/snapshots/" + snapID + "?path=" + url.QueryEscape(src))
	if bp.Status != 200 || !strings.Contains(bp.visibleText(), entries[0].Name()) {
		t.Errorf("browsing %s in snapshot %s (%d) does not list %s", src, snapID, bp.Status, entries[0].Name())
	}
	if bad := brD.get("/snapshots/" + snapID + "?path=relative/dir"); bad.Status == 200 && strings.Contains(bad.visibleText(), entries[0].Name()) {
		t.Errorf("a relative path was browsed")
	}
	if oneFile != "" {
		rp := brD.get("/restore?snapshot=" + snapID + "&include=" + url.QueryEscape(oneFile))
		rk, rf := devMustForm(t, rp, "/restore")
		target := filepath.Join(t.TempDir(), "restored")
		over := url.Values{}
		for _, fl := range rf.fields {
			if fl.name == "target" || ((fl.typ == "text") && strings.Contains(fl.name, "target")) {
				over.Set(fl.name, target)
			}
		}
		if len(over) == 0 {
			over.Set(rf.textName(), target)
		}
		rr := rp.submit(rk, over)
		jobM := regexp.MustCompile(`/restores/([0-9a-f]{8,64})`).FindStringSubmatch(rr.URL)
		if rr.Status != 200 || jobM == nil {
			t.Fatalf("starting the restore ended at %s (%d) %s", rr.URL, rr.Status, rr.notice())
		}
		waitFor(t, 2*time.Minute, "the restore job", func() string {
			_, j := d.call(http.MethodGet, "/v1/restores/"+jobM[1], nil)
			if jstr(j, "state") != "done" {
				return dump(j)
			}
			return ""
		})
		want, _ := os.ReadFile(oneFile)
		if got, err := os.ReadFile(filepath.Join(target, oneFile)); err != nil || string(got) != string(want) {
			t.Errorf("the restored file differs or is missing: %v", err)
		}
	}

	// --- The box's pages for the device.
	lp := brA.get("/devices")
	if !strings.Contains(lp.visibleText(), "Laptop A") {
		t.Errorf("the Devices page does not list the device: %s", lp.visibleText())
	}
	dpg := brA.get("/devices/" + devID)
	if dpg.Status != 200 || !strings.Contains(dpg.visibleText(), "Laptop A") {
		t.Fatalf("the device page (%d): %s", dpg.Status, dpg.visibleText())
	}
	// Rename.
	ek2, ef2 := devMustForm(t, dpg, "/edit")
	over := url.Values{}
	for _, fl := range ef2.fields {
		if (fl.typ == "text") && fl.value == "Laptop A" {
			over.Set(fl.name, "Laptop Z")
		}
	}
	if len(over) == 0 {
		t.Fatalf("the edit form has no text field holding the device's name: %+v", ef2.fields)
	}
	for _, fl := range ef2.fields {
		if fl.typ == "password" && fl.name != "" {
			over.Set(fl.name, webTestPassword)
		}
	}
	if r := dpg.submit(ek2, over); r.Status != 200 {
		t.Fatalf("renaming: %d %s", r.Status, r.notice())
	}
	if n := jstr(a.device("Laptop Z"), "name"); n != "Laptop Z" {
		t.Fatalf("the device was not renamed: %v", a.devices())
	}
	if l := jstr(a.getSet(setID), "label"); l != "Laptop Z" {
		t.Errorf("the set's label after the rename is %q, want Laptop Z", l)
	}
	d.deviceBackup(2 * time.Minute)
	snaps := snapshotsJSON(t, a.localRestic(t, setID))
	last := snaps[len(snaps)-1]
	wantTag := "bwf-label:" + base64.RawURLEncoding.EncodeToString([]byte("Laptop Z"))
	if !strings.Contains(dump(last["tags"]), wantTag) {
		t.Errorf("after the rename the newest snapshot's tags are %v, want %s", last["tags"], wantTag)
	}

	// Revoke: the name must be typed, with the password.
	rv := brA.get("/devices/" + devID + "/revoke")
	if rv.Status != 200 {
		t.Fatalf("GET revoke page = %d", rv.Status)
	}
	vk, vf := devMustForm(t, rv, "/revoke")
	if w := rv.submit(vk, fill(vf, "wrong name", webTestPassword, true)); w.Status == 200 && strings.Contains(w.URL, "/sets/") {
		t.Errorf("revoking with a wrong typed name went through")
	}
	if w := rv.submit(vk, fill(vf, "Laptop Z", "not the password at all", true)); w.Status == 200 && strings.Contains(w.URL, "/sets/") {
		t.Errorf("revoking with a wrong password went through")
	}
	if n := len(a.devices()); n != 1 {
		t.Fatalf("a refused revoke removed the device (%d left)", n)
	}
	gone := rv.submit(vk, fill(vf, "Laptop Z", webTestPassword, true))
	if gone.Status != 200 || !strings.Contains(gone.URL, "/sets/"+setID) {
		t.Fatalf("revoking ended at %s (%d) %s, want the kept set's page", gone.URL, gone.Status, gone.notice())
	}
	if n := len(a.devices()); n != 0 {
		t.Errorf("%d devices after the revoke", n)
	}
	d.waitLinkState("revoked", 90*time.Second)
	if h := brD.get("/"); !strings.Contains(strings.ToLower(h.visibleText()), "removed") {
		t.Errorf("a revoked device's home does not say it was removed: %s", h.visibleText())
	}

	// The box's Settings page has the device settings (§24.13.3: the
	// local endpoint, the cap on all device sets, the alert days).
	sp2 := brA.get("/settings")
	sk, _ := devMustForm(t, sp2, "/settings/devices")
	if r := sp2.submit(sk, url.Values{"local_endpoint": {"192.0.2.10:41820"}, "device_cap": {"2G"}, "device_alert_days": {"5"}}); r.Status != 200 {
		t.Fatalf("saving the device settings: %d %s", r.Status, r.notice())
	}
	st := a.mustAPI(http.MethodGet, "/v1/settings", nil)
	alerts, _ := st["alerts"].(map[string]any)
	if jstr(st, "local_endpoint") != "192.0.2.10:41820" || st["device_store_cap_bytes"] == nil || st["device_store_cap_bytes"].(float64) <= 0 ||
		alerts == nil || alerts["device_backup_old_days"] != float64(5) {
		t.Errorf("the device settings were not stored: %s", dump(st))
	}
	if bad := sp2.submit(sk, url.Values{"local_endpoint": {"not an address"}, "device_cap": {"2G"}, "device_alert_days": {"5"}}); bad.Status != http.StatusBadRequest {
		t.Errorf("a bad local endpoint = %d, want 400", bad.Status)
	}
}
