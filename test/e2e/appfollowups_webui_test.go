package e2e

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Owner follow-ups after laptop app slice 1 (contracts §25.1, §25.2,
// §25.3, §25.5, §25.9): the device's web UI over plain HTTP on loopback,
// the box's "add a device" form, and the device's backup window.

// TestAppFollowupsDeviceWebPlain: a device's UI is plain HTTP on
// 127.0.0.1 (no certificate, no TLS), its session cookie is bwf_session
// without Secure, only localhost and loopback literals pass the Host
// check, a cross-origin form post is refused, and the stored listen
// address cannot leave loopback. A box's UI stays HTTPS.
func TestAppFollowupsDeviceWebPlain(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHomeWeb("box-a", 2)
	d := w.startDevice("device-1", true, nil)

	base, fp := d.webInfo()
	if !strings.HasPrefix(base, "http://127.0.0.1:") || fp != "" {
		t.Fatalf("the device's UI is at %s (fingerprint %q), want plain HTTP on 127.0.0.1", base, fp)
	}
	_, m := d.call(http.MethodGet, "/v1/web", nil)
	if m["scheme"] != "http" || m["cert_sha256"] != nil && m["cert_sha256"] != "" || asBool(m["allow_remote"]) {
		t.Errorf("GET /v1/web on the device: %s", dump(m))
	}
	if abase, afp := a.webInfo(); !strings.HasPrefix(abase, "https://") || afp == "" {
		t.Errorf("the box's UI is at %s (fingerprint %q), want HTTPS", abase, afp)
	}
	host := strings.TrimPrefix(base, "http://")
	_, port, _ := net.SplitHostPort(host)
	// No TLS on the device's port.
	if c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", host, &tls.Config{InsecureSkipVerify: true}); err == nil {
		c.Close()
		t.Error("a TLS handshake with the device's UI succeeded")
	}

	br, _ := w.uiSetup(d)
	if br.cookie() == "" {
		t.Fatal("no bwf_session cookie after the setup")
	}
	fresh := newWBrowser(t, base, "")
	p := fresh.getNoFollow("/login")
	sc := strings.Join(p.Header.Values("Set-Cookie"), "\n")
	if !regexp.MustCompile(`^bwf_session=[^;]+; Path=/; HttpOnly; SameSite=Strict$`).MatchString(sc) {
		t.Errorf("the device's session cookie: %q", sc)
	}
	for h, ok := range map[string]bool{
		"localhost:" + port:      true,
		"127.0.0.1:" + port:      true,
		"192.168.1.5:" + port:    false,
		"device.example:" + port: false,
	} {
		p := fresh.send(http.MethodGet, "/login", nil, reqOpt{noFollow: true, host: h})
		if (p.Status != http.StatusMisdirectedRequest) != ok {
			t.Errorf("Host %s: %d", h, p.Status)
		}
	}
	// A form posted from another origin (or the HTTPS one) is refused.
	for _, origin := range []string{"https://" + host, "http://evil.example"} {
		p := br.send(http.MethodPost, "/logout", url.Values{}, reqOpt{hdr: http.Header{"Origin": {origin}}, noFollow: true})
		if p.Status != http.StatusForbidden {
			t.Errorf("POST /logout with Origin %s: %d", origin, p.Status)
		}
	}
	if !br.signedIn() {
		t.Fatal("a refused cross-origin post signed the browser out")
	}
	// The stored listen address stays on loopback.
	if code, m := d.call(http.MethodPut, "/v1/settings", map[string]any{"web": map[string]any{"listen": ":8420"}}); code != http.StatusBadRequest {
		t.Errorf("PUT web.listen :8420 on a device = %d %v, want 400", code, m)
	}
}

// TestAppFollowupsAddDeviceForm: the box's "add a device" form ticks no
// friend, says the backups stay on this box only, refuses "every friend"
// with a friend ticked, and passes the friends ticked and the storage
// limit to the enrolment (contracts §25.2, §25.3). The device's backup
// page sets a window that runs past midnight (§25.5).
func TestAppFollowupsAddDeviceForm(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHomeWeb("box-a", 2)
	b := w.startHome("box-b", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	brA, _ := w.uiSetup(a)
	pa := brA.get("/devices")
	if pa.Status != 200 || strings.Contains(pa.URL, "/welcome") {
		p := brA.get("/")
		p = w.uiWizardName(brA, p, "Box A home")
		p = w.uiWizardFolders(p, "Box files", uiSetFolder(t, 91))
		_, _ = w.uiWizardSheet(p)
	}
	pn := brA.get("/devices/new")
	key, nf := devMustForm(t, pn, "/devices/new")
	for _, fl := range nf.fields {
		if fl.typ == "checkbox" && fl.checked {
			t.Errorf("/devices/new ticks %s by default", fl.name)
		}
	}
	if !strings.Contains(pn.visibleText(), "stay on this box only") || !strings.Contains(pn.visibleText(), "Every friend, present and future") {
		t.Errorf("/devices/new does not explain the choice: %s", pn.visibleText())
	}
	var friendID string
	for _, fl := range nf.fields {
		if fl.typ == "checkbox" && fl.name == "dest" {
			friendID = fl.value
		}
	}
	if friendID == "" {
		t.Fatalf("/devices/new has no checkbox for the friend: %+v", nf.fields)
	}
	both := pn.submit(key, url.Values{"name": {"Laptop A"}, "dest": {friendID}, "all_friends": {"1"}})
	if both.Status != http.StatusBadRequest || len(a.pendingEnrolments()) != 0 {
		t.Errorf("every friend and a friend: %d, %d enrolments", both.Status, len(a.pendingEnrolments()))
	}
	code := pn.submit(key, url.Values{"name": {"Laptop A"}, "dest": {friendID}, "quota": {"2G"}})
	if code.Status != 200 {
		t.Fatalf("POST /devices/new = %d %s", code.Status, code.notice())
	}
	m := regexp.MustCompile(`[0-9a-hjkmnp-tv-z]{5}-[0-9a-hjkmnp-tv-z]{5}@127\.0\.0\.1:\d+`).FindString(code.visibleText())
	if m == "" {
		t.Fatalf("the code page shows no code: %s", code.visibleText())
	}
	pe := a.pendingEnrolments()
	if len(pe) != 1 {
		t.Fatalf("%d pending enrolments", len(pe))
	}
	e := pe[0].(map[string]any)
	if dests, _ := e["destinations"].([]any); len(dests) != 1 || dests[0] != b.name || asInt(e["quota_bytes"]) != 2e9 || asBool(e["home_only"]) {
		t.Errorf("the enrolment from the form: %s", dump(e))
	}
	if l := brA.get("/devices"); !strings.Contains(l.visibleText(), "copies: "+b.name) {
		t.Errorf("the device list does not show where the enrolment's set goes: %s", l.visibleText())
	}

	// The device enrols with that code; its page shows the limit and the
	// friend.
	d := w.startDevice("device-1", true, nil)
	brD, _ := w.uiSetup(d) // before the enrolment, as a person would
	if c, de := d.enrol(m); c/100 != 2 {
		t.Fatalf("enrol: %d %v", c, de)
	}
	id := jstr(e, "id")
	cand := a.waitEnrolState(id, "confirm_needed", 30*time.Second)
	if c, mm := d.call(http.MethodPost, "/v1/enrol/confirm", map[string]any{"box_public_key": jstr(d.deviceSelf()["box"].(map[string]any), "public_key"), "words_match": true}); c/100 != 2 {
		t.Fatalf("device confirm: %d %v", c, mm)
	}
	if c, mm := a.confirmEnrolment(id, jstr(cand, "public_key"), true); c/100 != 2 {
		t.Fatalf("box confirm: %d %v", c, mm)
	}
	d.waitLinkState("active", 60*time.Second)
	dev := a.device("Laptop A")
	if asInt(dev["quota_bytes"]) != 2e9 || asBool(dev["home_only"]) {
		t.Errorf("the device: %s", dump(dev))
	}
	dp := brA.get("/devices/" + jstr(dev, "id"))
	if !strings.Contains(dp.visibleText(), "Storage limit: 2 GB") || !strings.Contains(dp.visibleText(), "copied to "+b.name) {
		t.Errorf("the device page: %s", dp.visibleText())
	}

	// The device's backup window, past midnight.
	d.setDeviceSources(srcDir(t, 92))
	bp := brD.get("/backup")
	bk, bf := devMustForm(t, bp, "/backup")
	if !bf.has("at") || !bf.has("until") || bf.has("jitter_min") {
		t.Fatalf("the backup form's fields: %+v", bf.fields)
	}
	saved := bp.submit(bk, url.Values{"at": {"22:00"}, "until": {"01:30"}})
	if saved.Status != 200 {
		t.Fatalf("saving a window: %d %s", saved.Status, saved.notice())
	}
	sched := d.deviceSelf()["schedule"].(map[string]any)
	if sched["at"] != "22:00" || asInt(sched["jitter_s"]) != 3*3600+1800 {
		t.Errorf("the device's schedule: %s", dump(sched))
	}
	bp = brD.get("/backup")
	if f := bp.formOf(bk); f.field("until") == nil || f.field("until").value != "01:30" {
		t.Errorf("the backup form shows the window's end as %+v", f.field("until"))
	}
	if long := bp.submit(bk, url.Values{"at": {"08:00"}, "until": {"21:00"}}); long.Status != http.StatusBadRequest {
		t.Errorf("a 13-hour window: %d", long.Status)
	}
}
