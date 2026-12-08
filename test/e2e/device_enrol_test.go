package e2e

// Enrolment of a laptop (contracts §24.3, §24.19.2 item 1): the box makes
// a code, the device enters it, both users compare six words, both
// confirm. And what must fail: a wrong or invented code, a reused code, an
// expired code, a tampered or replayed exchange, a device that does not
// like the words.

import (
	"bytes"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/daemon"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/tunnel"
)

// codeShape is the displayed code with the rendezvous this world uses
// (§24.3.2: "k7qpm-x2rta@host:port" when the rendezvous is not the
// default).
var codeShape = regexp.MustCompile(`^[0-9a-hjkmnp-tv-z]{5}-[0-9a-hjkmnp-tv-z]{5}@127\.0\.0\.1:\d+$`)

// squash collapses runs of white space, for comparing words in output.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// canonicalCode is the code without its group separator and host.
func canonicalCode(display string) string {
	c, _, _ := strings.Cut(display, "@")
	return strings.ReplaceAll(c, "-", "")
}

// TestDeviceEnrolWithWords is the whole enrolment through the real CLI on
// both sides: `bwf device add --no-wait`, `bwf enrol CODE` (answer y),
// `bwf device confirm` (answer y). The two screens show the same six
// words, which are the words of both WireGuard keys (§2.2); until both
// users confirmed nothing is enrolled and the device is not connected; a
// confirmation with another key or without "words match" is refused; and
// neither the code nor any secret ends up in a log or state file.
func TestDeviceEnrolWithWords(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", false, nil)

	out := a.mustCLI("", "device", "add", "Laptop A", "--no-wait")
	m := codeLine.FindStringSubmatch(out)
	if m == nil || !codeShape.MatchString(m[1]) {
		t.Fatalf("bwf device add printed no code like k7qpm-x2rta@127.0.0.1:PORT:\n%s", out)
	}
	code := m[1]
	if len(a.devices()) != 0 {
		t.Errorf("a device is enrolled before anything was entered on the laptop")
	}
	pend := a.pendingEnrolments()
	if len(pend) != 1 {
		t.Fatalf("pending enrolments = %v, want one", pend)
	}
	id, _ := pend[0].(map[string]any)["id"].(string)
	if st, _ := pend[0].(map[string]any)["state"].(string); st != "waiting" {
		t.Errorf("a code nobody entered is %q, want waiting", st)
	}
	if c := jstr(pend[0].(map[string]any), "code"); c != "" {
		t.Errorf("the code is shown again by GET /v1/devices (only POST /v1/devices has it, §24.11.2)")
	}

	// The laptop: bwf enrol CODE. It asks, and waits for the box.
	enrol := d.startCLI("enrol", code)
	enrol.waitOutput(t, regexp.MustCompile(`\[y/N\]`), 60*time.Second)
	cand := a.waitEnrolState(id, "confirm_needed", 30*time.Second)

	// What the two users compare.
	words := jstr(cand, "words")
	if len(strings.Fields(words)) != 6 {
		t.Fatalf("the box shows %q, want six words", words)
	}
	if shown := squash(enrol.out.String()); !strings.Contains(shown, words) {
		t.Errorf("the laptop does not show the box's words %q:\n%s", words, shown)
	}
	for _, want := range []string{a.name, "Laptop A"} {
		if !strings.Contains(enrol.out.String(), want) {
			t.Errorf("the laptop's prompt does not name %q:\n%s", want, enrol.out.String())
		}
	}
	boxKey, _ := tunnel.ParsePublicKey(jstr(a.mustAPI("GET", "/v1/status", nil), "box", "public_key"))
	devKey, err := tunnel.ParsePublicKey(jstr(cand, "public_key"))
	if err != nil {
		t.Fatalf("the candidate's public key: %v", err)
	}
	if want, _ := pairing.VerificationPhrase(boxKey, devKey); want != words {
		t.Errorf("the words are %q, VerificationPhrase of the two keys is %q", words, want)
	}
	for _, f := range []string{"os", "arch", "software"} {
		if jstr(cand, f) == "" {
			t.Errorf("the box does not show the device's %s", f)
		}
	}

	// The device's user confirms; the box has not: still nothing enrolled,
	// no tunnel (the device sends no packet before its own confirmation,
	// and the box adds no peer before its own).
	enrol.send("y")
	d.waitLinkState("waiting_box", 30*time.Second)
	time.Sleep(3 * time.Second)
	if len(a.devices()) != 0 {
		t.Errorf("the box lists a device before its admin confirmed")
	}
	if c := jstr(d.deviceSelf(), "box", "connection"); c == "connected" {
		t.Errorf("the device is connected to the box before the box confirmed")
	}

	// A confirmation must carry the candidate's key and "words match".
	if c, m := a.confirmEnrolment(id, devKey.String()[:len(devKey.String())-4]+"AAA=", true); c != 409 && c != 400 {
		t.Errorf("confirm with another key = %d %v, want 409", c, m)
	}
	if c, m := a.confirmEnrolment(id, boxKey.String(), true); c != 409 {
		t.Errorf("confirm with the box's own key = %d %v, want 409", c, m)
	}
	if c, m := a.confirmEnrolment(id, devKey.String(), nil); c != 400 {
		t.Errorf("confirm without words_match = %d %v, want 400", c, m)
	}
	if c, m := a.confirmEnrolment(id, devKey.String(), false); c != 400 {
		t.Errorf("confirm with words_match false = %d %v, want 400", c, m)
	}
	if len(a.devices()) != 0 {
		t.Fatalf("a refused confirmation enrolled the device")
	}

	// The box's admin confirms on the CLI, answering y.
	conf, e, code2 := a.cli("y\n", "device", "confirm", "Laptop A")
	if code2 != 0 {
		t.Fatalf("bwf device confirm: exit %d\n%s\n%s", code2, conf, e)
	}
	if !strings.Contains(squash(conf+e), words) {
		t.Errorf("bwf device confirm does not show the words %q:\n%s%s", words, conf, e)
	}
	if o, c := enrol.wait(t, 90*time.Second); c != 0 {
		t.Fatalf("bwf enrol exited %d:\n%s", c, o)
	}
	d.waitLinkState("active", 30*time.Second)

	dev := a.device("Laptop A")
	setID := deviceSetID(t, dev)
	set := a.getSet(setID)
	if jstr(set, "source") != "device" || jstr(set, "label") != "Laptop A" || jstr(set, "device_id") != jstr(dev, "id") {
		t.Errorf("the device's set = %v, want source device, label Laptop A, device_id %s", set, jstr(dev, "id"))
	}
	if jstr(d.deviceSelf(), "set_id") != setID {
		t.Errorf("the device's set id %q differs from the box's %q", jstr(d.deviceSelf(), "set_id"), setID)
	}
	waitFor(t, 30*time.Second, "the box to see the device connected", func() string {
		if c := jstr(a.device("Laptop A"), "connection"); c != "connected" {
			return "connection = " + c
		}
		return ""
	})
	if n := len(a.pendingEnrolments()); n != 0 {
		t.Errorf("%d enrolments still pending after the confirmation", n)
	}
	// A box with a new device lists it in its status.
	if l, _ := a.mustAPI("GET", "/v1/status", nil)["devices"].([]any); len(l) != 1 {
		t.Errorf("GET /v1/status devices = %v, want one", l)
	}

	// Secrets: the code, in either form, is in no log and no file of
	// either side (it is not stored, §24.3.2).
	forms := canaryForms(canonicalCode(code))
	for k, v := range canaryForms(strings.SplitN(code, "@", 2)[0]) {
		forms["display-"+k] = v
	}
	if got := leaks(forms, "the logs", []byte(w.logs.String())); len(got) > 0 {
		t.Errorf("the enrolment code is logged: %v", got)
	}
	for _, x := range []*box{a, d} {
		if got := treeContains(t, x.dataDir, forms); len(got) > 0 {
			t.Errorf("%s: the enrolment code is on disk: %v", x.name, got)
		}
	}
	// The same goes for what the CLI printed on the device after the code.
	if strings.Contains(a.eventsText(), canonicalCode(code)) || strings.Contains(d.eventsText(), canonicalCode(code)) {
		t.Errorf("an event carries the enrolment code")
	}
}

// TestDeviceEnrolDeviceDeclines: the laptop's user sees other words and
// answers n. The enrolment ends on the laptop, the box can decline the
// candidate, nothing is enrolled, and the code cannot be used again.
func TestDeviceEnrolDeviceDeclines(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", false, nil)

	enr := a.mustAddDevice("Laptop A", nil)
	id, code := jstr(enr, "id"), jstr(enr, "code")
	e := d.startCLI("enrol", code)
	e.waitOutput(t, regexp.MustCompile(`\[y/N\]`), 60*time.Second)
	a.waitEnrolState(id, "confirm_needed", 30*time.Second)
	e.send("n")
	if o, c := e.wait(t, 30*time.Second); c == 0 {
		t.Errorf("bwf enrol exits 0 although the user answered n:\n%s", o)
	}
	if c, m := d.call(http.MethodGet, "/v1/enrol", nil); c == 200 && jstr(m, "state") != "none" {
		t.Errorf("the device keeps a link after the user declined: %v", m)
	}
	// The box's admin sees the same words and declines.
	if _, e2, c := a.cli("", "device", "cancel", "Laptop A"); c != 0 {
		t.Fatalf("bwf device cancel: exit %d %s", c, e2)
	}
	if n := len(a.devices()); n != 0 {
		t.Errorf("%d devices enrolled after both declined", n)
	}
	if got := a.waitEnrolState(id, "declined", 10*time.Second); got == nil {
		t.Errorf("the enrolment does not end as declined")
	}
	if n := len(a.mustAPI("GET", "/v1/sets", nil)["sets"].([]any)); n != 0 {
		t.Errorf("a declined enrolment left %d sets on the box", n)
	}
	// The code is spent.
	if c, m := d.enrol(code); c != http.StatusUnprocessableEntity {
		t.Errorf("a declined code worked again: %d %v", c, m)
	}
}

// TestDeviceEnrolBoxDeclines: the laptop's user confirms, the box's admin
// does not. The device never connects, the box never adds a peer, and
// nothing reaches the box from the device.
func TestDeviceEnrolBoxDeclines(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", false, nil)

	enr := a.mustAddDevice("Laptop A", nil)
	id := jstr(enr, "id")
	code, de := d.enrol(jstr(enr, "code"))
	if code/100 != 2 {
		t.Fatalf("enrol = %d %v", code, de)
	}
	a.waitEnrolState(id, "confirm_needed", 30*time.Second)
	if c, m := d.call(http.MethodPost, "/v1/enrol/confirm", map[string]any{"box_public_key": jstr(de, "box_public_key"), "words_match": true}); c/100 != 2 {
		t.Fatalf("device confirm = %d %v", c, m)
	}
	if c, m := a.call(http.MethodDelete, "/v1/devices/enrolments/"+id, nil); c/100 != 2 || jstr(m, "state") != "declined" {
		t.Fatalf("declining the candidate = %d %v", c, m)
	}
	time.Sleep(8 * time.Second)
	if c := jstr(d.deviceSelf(), "box", "connection"); c == "connected" {
		t.Errorf("the device connected to a box that declined it")
	}
	if st := jstr(d.deviceSelf(), "link", "state"); st == "active" {
		t.Errorf("the device link is active after the box declined")
	}
	if len(a.devices()) != 0 {
		t.Errorf("a declined device is listed")
	}
}

// TestDeviceEnrolBadCodes: a code that does not parse, an invite, a
// well-formed code nobody made, and the last character of a real code
// changed all fail with 422 and a message that does not echo the input;
// a failed guess does not use up the real enrolment.
func TestDeviceEnrolBadCodes(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", false, nil)

	inv, err := a.api.CreateInvite(ctx(t), 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	enr := a.mustAddDevice("Laptop A", nil)
	real := jstr(enr, "code")
	host := ""
	if i := strings.Index(real, "@"); i >= 0 {
		host = real[i:]
	}
	if host == "" {
		// A code without @host would make the device use the default
		// (public) rendezvous: never in a test.
		t.Fatalf("the box's code %q has no @host although its rendezvous is not the default", real)
	}
	flipped := []byte(strings.SplitN(real, "@", 2)[0])
	if flipped[len(flipped)-1] == '7' {
		flipped[len(flipped)-1] = '8'
	} else {
		flipped[len(flipped)-1] = '7'
	}
	cases := []struct{ name, code string }{
		{"empty", ""},
		{"words", "my laptop please"},
		{"nine characters", "k7qpm-x2rt" + host},
		{"eleven characters", "k7qpm-x2rtab" + host},
		{"the letter u", "k7qpm-x2rtu" + host},
		{"an invite", inv.Invite},
		{"nobody made it", "zzzzz-zzzzz" + host},
		{"one character wrong", string(flipped) + host},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, m := d.enrol(c.code)
			if code != http.StatusUnprocessableEntity {
				t.Fatalf("POST /v1/enrol %q = %d %v, want 422", c.code, code, m)
			}
			msg := jstr(m, "message")
			if msg == "" {
				t.Errorf("no message in %v", m)
			}
			if c.code != "" && len(c.code) > 8 && strings.Contains(msg, c.code) {
				t.Errorf("the message echoes the input: %q", msg)
			}
			if c.name == "an invite" && !strings.Contains(strings.ToLower(msg), "invite") {
				t.Errorf("the message for an invite does not say so: %q", msg)
			}
			if cc, mm := d.call(http.MethodGet, "/v1/enrol", nil); cc == 200 && jstr(mm, "state") != "none" {
				t.Errorf("a failed attempt left a link: %v", mm)
			}
		})
	}
	// The real code still works after the guesses.
	if code, m := d.enrol(real); code/100 != 2 {
		t.Fatalf("the real code no longer works: %d %v", code, m)
	}
	// And a device code is refused by the box's accept (§24.3.2 wording).
	if _, err := a.api.Accept(ctx(t), real, 1000); err == nil {
		t.Errorf("a box accepted a device code as an invite")
	} else if !strings.Contains(strings.ToLower(err.Error()), "device") {
		t.Logf("accepting a device code says %q (the contract suggests it mentions the device)", err)
	}
}

// TestDeviceEnrolReusedCode: a rogue computer enters the code first. The
// box shows the rogue's words and, because the real laptop's own words
// will differ, its admin does not confirm; the real laptop meanwhile gets
// "already used" (a second warning). A code used by a finished
// enrolment is refused too.
func TestDeviceEnrolReusedCode(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	rogue := w.startDevice("rogue", false, nil)
	real := w.startDevice("device-1", false, nil)

	enr := a.mustAddDevice("Laptop A", nil)
	id, code := jstr(enr, "id"), jstr(enr, "code")
	rc, rde := rogue.enrol(code)
	if rc/100 != 2 {
		t.Fatalf("the rogue's enrol = %d %v", rc, rde)
	}
	cand := a.waitEnrolState(id, "confirm_needed", 30*time.Second)
	c, m := real.enrol(code)
	if c != http.StatusUnprocessableEntity || !strings.Contains(strings.ToLower(jstr(m, "message")), "already") {
		t.Errorf("the real laptop's enrol after the rogue = %d %v, want 422 'already used'", c, m)
	}
	if cc, mm := real.call(http.MethodGet, "/v1/enrol", nil); cc == 200 && jstr(mm, "state") != "none" {
		t.Errorf("the real laptop kept a link: %v", mm)
	}
	// The words the box shows are the rogue's, and they are not the real
	// laptop's (which never got to show any).
	if jstr(cand, "words") != jstr(rde, "words") {
		t.Errorf("the box's words %q differ from the rogue's own screen %q", jstr(cand, "words"), jstr(rde, "words"))
	}
	// The admin declines the candidate. A new code is needed.
	if c, _ := a.call(http.MethodDelete, "/v1/devices/enrolments/"+id, nil); c/100 != 2 {
		t.Fatalf("declining = %d", c)
	}
	if len(a.devices()) != 0 {
		t.Errorf("the rogue was enrolled")
	}
	// A finished enrolment's code is spent as well.
	enrol2 := enrolDevice(t, a, real, "Laptop B", nil)
	if jstr(enrol2, "name") != "Laptop B" {
		t.Fatalf("enrolment of the real laptop: %v", enrol2)
	}
	// The rogue still holds its unconfirmed link, and a device with a link
	// answers 409 before it looks at a code (§24.3.6), so it cancels that
	// link first; the old code must then be refused as used (422).
	if c, m := rogue.call(http.MethodPost, "/v1/enrol/cancel", nil); c/100 != 2 {
		t.Fatalf("the rogue's cancel = %d %v", c, m)
	}
	if c, m := rogue.enrol(code); c != http.StatusUnprocessableEntity {
		t.Errorf("a code from an earlier enrolment worked: %d %v", c, m)
	}
}

// TestDeviceEnrolExpired: a code is valid for Timing.EnrolCode. After it,
// the rendezvous mailbox is gone, the device's enrol says so, and the box
// records the enrolment as expired.
func TestDeviceEnrolExpired(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, func(tm *daemon.Timing) {
		setTiming(t, tm, "EnrolCode", 3*time.Second)
	})
	d := w.startDevice("device-1", false, nil)
	enr := a.mustAddDevice("Laptop A", nil)
	id, code := jstr(enr, "id"), jstr(enr, "code")
	if exp := jtime(enr, "expires_at"); time.Until(exp) > 10*time.Second || time.Until(exp) < 0 {
		t.Errorf("expires_at = %v, want about 3 s from now", exp)
	}
	a.waitEnrolState(id, "expired", 20*time.Second)
	if n := len(a.pendingEnrolments()); n != 0 {
		t.Errorf("an expired enrolment is still pending: %v", a.pendingEnrolments())
	}
	if c, m := d.enrol(code); c != http.StatusUnprocessableEntity {
		t.Errorf("an expired code was accepted: %d %v", c, m)
	}
}

// TestDeviceEnrolCaps: at most 4 enrolments wait at once (§24.2.4), names
// are unique case-insensitively, empty and over-long names are refused,
// and each role refuses the other's routes with 409 wrong_role.
func TestDeviceEnrolCaps(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", false, nil)

	for i, n := range []string{"Laptop A", "Laptop B", "Laptop C", "Laptop D"} {
		if c, m := a.addDevice(n, nil); c/100 != 2 {
			t.Fatalf("pending enrolment %d = %d %v", i+1, c, m)
		}
	}
	if c, m := a.addDevice("Laptop E", nil); c != http.StatusConflict {
		t.Errorf("a fifth pending enrolment = %d %v, want 409", c, m)
	}
	if c, m := a.addDevice("laptop a", nil); c != http.StatusConflict {
		t.Errorf("a duplicate name = %d %v, want 409", c, m)
	}
	if c, m := a.addDevice("", nil); c/100 != 4 {
		t.Errorf("an empty name = %d %v, want 4xx", c, m)
	}
	if c, m := a.addDevice(strings.Repeat("x", 200), nil); c/100 != 4 {
		t.Errorf("a 200-character name = %d %v, want 4xx", c, m)
	}
	if c, m := a.addDevice("Laptop F", map[string]any{"home_only": true, "all_friends": true}); c/100 != 4 {
		t.Errorf("home_only with all_friends = %d %v, want 4xx", c, m)
	}

	// Roles (§24.2.3).
	for _, r := range []struct {
		who          *box
		method, path string
		body         any
	}{
		{d, "POST", "/v1/devices", map[string]any{"name": "X"}},
		{d, "GET", "/v1/devices", nil},
		{d, "POST", "/v1/invites", map[string]any{"quota_bytes": 1000}},
		{d, "POST", "/v1/sets", map[string]any{"label": "x", "sources": []string{"/tmp"}}},
		{d, "PUT", "/v1/settings", map[string]any{"forwarder_bind": "127.0.0.9"}},
		{a, "POST", "/v1/enrol", map[string]any{"code": "zzzzz-zzzzz"}},
		{a, "GET", "/v1/device", nil},
		{a, "POST", "/v1/device/run", map[string]any{}},
		{a, "GET", "/v1/device/snapshots", nil},
	} {
		code, m := r.who.call(r.method, r.path, r.body)
		if code != http.StatusConflict || jstr(m, "error") != "wrong_role" {
			t.Errorf("%s %s %s = %d %v, want 409 wrong_role", r.who.name, r.method, r.path, code, m)
		}
	}
	if jstr(a.mustAPI("GET", "/v1/status", nil), "role") != "box" {
		t.Errorf("a box's status role is not \"box\"")
	}
	if jstr(d.mustAPI("GET", "/v1/status", nil), "role") != "device" {
		t.Errorf("a device's status role is not \"device\"")
	}
}

// TestDeviceEnrolTampered: the rendezvous (or anyone on the path) changes
// or replays an enrolment message. Both ends refuse it with an error that
// does not enrol anything.
func TestDeviceEnrolTampered(t *testing.T) {
	t.Parallel()
	findRestic(t)

	// flip changes one byte of every body PUT to a mailbox slot.
	flip := func(w *world, slot string) {
		w.setHook(func(r *http.Request) {
			if r.Method != http.MethodPut || !strings.HasPrefix(r.URL.Path, "/v1/mailbox/") || !strings.HasSuffix(r.URL.Path, "/"+slot) {
				return
			}
			raw, _ := io.ReadAll(r.Body)
			if len(raw) > 30 {
				raw[len(raw)-5] ^= 0x55
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			r.ContentLength = int64(len(raw))
		})
	}

	t.Run("the box's message changed", func(t *testing.T) {
		w := newWorld(t)
		a := w.startHome("box-a", 2, nil)
		d := w.startDevice("device-1", false, nil)
		flip(w, "a")
		enr := a.mustAddDevice("Laptop A", nil)
		code, m := d.enrol(jstr(enr, "code"))
		if code/100 == 2 {
			t.Fatalf("the device accepted a tampered message from the box: %v", m)
		}
		if c, mm := d.call(http.MethodGet, "/v1/enrol", nil); c == 200 && jstr(mm, "state") != "none" {
			t.Errorf("the device kept a link after a tampered message: %v", mm)
		}
		if len(a.devices()) != 0 {
			t.Errorf("a device was enrolled")
		}
	})

	t.Run("the device's message changed", func(t *testing.T) {
		w := newWorld(t)
		a := w.startHome("box-a", 2, nil)
		d := w.startDevice("device-1", false, nil)
		flip(w, "b")
		enr := a.mustAddDevice("Laptop A", nil)
		id := jstr(enr, "id")
		d.enrol(jstr(enr, "code"))
		got := a.waitEnrolState(id, "failed", 30*time.Second)
		if jstr(got, "error") == "" {
			t.Errorf("a failed enrolment has no error: %v", got)
		}
		if len(a.devices()) != 0 || len(a.pendingEnrolments()) != 0 {
			t.Errorf("a tampered reply left a device or a pending enrolment: %v %v", a.devices(), a.pendingEnrolments())
		}
		// The device's user may still confirm; nothing ever connects.
		if st := jstr(d.deviceSelf(), "link", "state"); st == "confirm_needed" {
			d.call(http.MethodPost, "/v1/enrol/confirm", map[string]any{
				"box_public_key": jstr(d.deviceSelf(), "link", "box_public_key"), "words_match": true})
		}
		time.Sleep(5 * time.Second)
		if jstr(d.deviceSelf(), "link", "state") == "active" {
			t.Errorf("the device became active after a failed enrolment")
		}
	})

	t.Run("a reply from another enrolment is replayed", func(t *testing.T) {
		w := newWorld(t)
		a := w.startHome("box-a", 2, nil)
		d1 := w.startDevice("device-1", false, nil)
		d2 := w.startDevice("device-2", false, nil)
		// Record the first enrolment's slot b.
		var mu sync.Mutex
		var recorded []byte
		var replay bool
		w.setHook(func(r *http.Request) {
			if r.Method != http.MethodPut || !strings.HasPrefix(r.URL.Path, "/v1/mailbox/") || !strings.HasSuffix(r.URL.Path, "/b") {
				return
			}
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			if replay && recorded != nil {
				raw = recorded
			} else if !replay {
				recorded = append([]byte(nil), raw...)
			}
			mu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(raw))
			r.ContentLength = int64(len(raw))
		})
		enrolDevice(t, a, d1, "Laptop A", nil)
		mu.Lock()
		replay = true
		mu.Unlock()
		enr := a.mustAddDevice("Laptop B", nil)
		d2.enrol(jstr(enr, "code"))
		got := a.waitEnrolState(jstr(enr, "id"), "failed", 30*time.Second)
		if jstr(got, "error") == "" {
			t.Errorf("replayed reply: no error in %v", got)
		}
		if n := len(a.devices()); n != 1 {
			t.Errorf("%d devices after a replayed reply, want only the first", n)
		}
	})
}
