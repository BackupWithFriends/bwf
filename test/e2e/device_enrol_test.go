package e2e

// Enrolment of a laptop (contracts §24.3, §24.19.2 item 1, §29): the box
// makes a code, the device enters it and joins; both show the same six
// words for information. And what must fail: a wrong, old or invented
// code, a reused code, an expired or cancelled code, a tampered or
// replayed exchange.

import (
	"bytes"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/daemon"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/tunnel"
)

// codeShape is the displayed code with the rendezvous this world uses
// (§29: "bwfdev1:<52 base32>@host:port").
var codeShape = regexp.MustCompile(`^bwfdev1:[a-z2-7]{52}@127\.0\.0\.1:\d+$`)

// squash collapses runs of white space, for comparing words in output.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// canonicalCode is the code's secret part, without prefix and host.
func canonicalCode(display string) string {
	c, _, _ := strings.Cut(display, "@")
	return strings.TrimPrefix(c, pairing.DeviceCodePrefix)
}

// TestDeviceEnrolWithWords is the whole enrolment through the real CLI on
// both sides (contracts §29): `bwf device add` returns at once with the
// code, `bwf enrol CODE` returns at once, and the laptop joins with no
// confirmation. The two screens show the same six words, which are the
// words of both WireGuard keys (§2.2), for information; the box records
// an event that says how to remove the laptop; `bwf device confirm` only
// says it is no longer needed; and neither the code nor any secret ends up
// in a log or state file.
func TestDeviceEnrolWithWords(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", false, nil)

	out := a.mustCLI("", "device", "add", "Laptop A")
	m := codeLine.FindStringSubmatch(out)
	if m == nil || !codeShape.MatchString(m[1]) {
		t.Fatalf("bwf device add printed no code like bwfdev1:...@127.0.0.1:PORT:\n%s", out)
	}
	code := m[1]
	if !strings.Contains(out, "The laptop joins as soon as it uses the code") || !strings.Contains(out, "(in 24 hours)") {
		t.Errorf("bwf device add does not say what happens next:\n%s", out)
	}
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

	// The laptop: bwf enrol CODE returns at once; nothing asks.
	eo, ee, ec := d.cli("", "enrol", code)
	if ec != 0 || strings.Contains(eo+ee, "[y/N]") {
		t.Fatalf("bwf enrol: exit %d\n%s\n%s", ec, eo, ee)
	}
	done := a.waitEnrolState(id, "done", 30*time.Second)
	words := jstr(done, "words")
	if len(strings.Fields(words)) != 6 {
		t.Fatalf("the box shows %q, want six words", words)
	}
	if !strings.Contains(squash(eo), words) {
		t.Errorf("the laptop does not show the box's words %q:\n%s", words, eo)
	}
	for _, want := range []string{a.name, "Laptop A", "bwf enrol status"} {
		if !strings.Contains(eo, want) {
			t.Errorf("bwf enrol does not say %q:\n%s", want, eo)
		}
	}
	boxKey, _ := tunnel.ParsePublicKey(jstr(a.mustAPI("GET", "/v1/status", nil), "box", "public_key"))
	devKey, err := tunnel.ParsePublicKey(jstr(done, "public_key"))
	if err != nil {
		t.Fatalf("the enrolled public key: %v", err)
	}
	if want, _ := pairing.VerificationPhrase(boxKey, devKey); want != words {
		t.Errorf("the words are %q, VerificationPhrase of the two keys is %q", words, want)
	}
	for _, f := range []string{"os", "arch", "software"} {
		if jstr(done, f) == "" {
			t.Errorf("the box does not show the device's %s", f)
		}
	}
	d.waitLinkState("active", 60*time.Second)

	dev := a.device("Laptop A")
	if jstr(dev, "words") != words {
		t.Errorf("the box's device view shows the words %q, want %q", jstr(dev, "words"), words)
	}
	if so := a.mustCLI("", "device", "show", "Laptop A"); !strings.Contains(squash(so), words) {
		t.Errorf("bwf device show does not show the words:\n%s", so)
	}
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
		t.Errorf("%d enrolments still pending after the device joined", n)
	}
	if l, _ := a.mustAPI("GET", "/v1/status", nil)["devices"].([]any); len(l) != 1 {
		t.Errorf("GET /v1/status devices = %v, want one", l)
	}
	if ev := a.eventsText(); !strings.Contains(ev, "Laptop A ("+runtime.GOOS+"/"+runtime.GOARCH+") joined this box with its device code.") ||
		!strings.Contains(ev, `Not yours? Remove it: bwf device revoke \"Laptop A\"`) {
		t.Errorf("no join event:\n%s", ev)
	}
	// The join notice: in bwf status until the owner hides it.
	if so := a.mustCLI("", "status"); !strings.Contains(so, "notice: Laptop A ("+runtime.GOOS+"/"+runtime.GOARCH+") connected on ") {
		t.Errorf("bwf status shows no join notice:\n%s", so)
	}
	// And in bwf doctor, as a warning with the way out.
	if do, _, _ := a.cli("", "doctor"); !strings.Contains(do, "Laptop A ("+runtime.GOOS+"/"+runtime.GOARCH+") joined this box with its device code") ||
		!strings.Contains(do, `bwf device dismiss "Laptop A"`) {
		t.Errorf("bwf doctor shows no join check:\n%s", do)
	}
	// The laptop's bwf enrol status shows the same words.
	if es := d.mustCLI("", "enrol", "status"); !strings.Contains(squash(es), words) {
		t.Errorf("bwf enrol status does not show the words:\n%s", es)
	}
	a.mustCLI("", "device", "dismiss", "Laptop A")
	if so := a.mustCLI("", "status"); strings.Contains(so, "notice: Laptop A") {
		t.Errorf("bwf status shows a dismissed notice:\n%s", so)
	}
	// An ordinary device needs no confirmation; the old routes are gone.
	if co, ce, cc := a.cli("", "device", "confirm", "Laptop A"); cc != 0 || !strings.Contains(co, "Laptop A needs no confirmation") {
		t.Errorf("bwf device confirm: %d %q %q", cc, co, ce)
	}
	if c, _ := a.call(http.MethodPost, "/v1/devices/enrolments/"+id+"/confirm", map[string]any{"words_match": true}); c != http.StatusGone {
		t.Errorf("POST .../confirm = %d, want 410", c)
	}
	if c, _ := d.call(http.MethodPost, "/v1/enrol/confirm", map[string]any{"words_match": true}); c != http.StatusGone {
		t.Errorf("POST /v1/enrol/confirm = %d, want 410", c)
	}

	// Secrets: the code, in either form, is in no log and no file of
	// either side (it is not stored, §24.3.2, §29).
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
	if strings.Contains(a.eventsText(), canonicalCode(code)) || strings.Contains(d.eventsText(), canonicalCode(code)) {
		t.Errorf("an event carries the enrolment code")
	}
}

// TestDeviceEnrolCancelled: the box's admin cancels a code nobody used;
// the laptop that enters it later is refused, nothing is enrolled, and
// no set is made.
func TestDeviceEnrolCancelled(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", false, nil)

	enr := a.mustAddDevice("Laptop A", nil)
	id, code := jstr(enr, "id"), jstr(enr, "code")
	if _, e2, c := a.cli("", "device", "cancel", "Laptop A"); c != 0 {
		t.Fatalf("bwf device cancel: exit %d %s", c, e2)
	}
	a.waitEnrolState(id, "cancelled", 10*time.Second)
	if c, m := d.enrol(code); c != http.StatusUnprocessableEntity {
		t.Errorf("a cancelled code worked: %d %v", c, m)
	}
	if c, m := d.call(http.MethodGet, "/v1/enrol", nil); c == 200 && jstr(m, "state") != "none" {
		t.Errorf("the device keeps a link after a cancelled code: %v", m)
	}
	if n := len(a.devices()); n != 0 {
		t.Errorf("%d devices enrolled with a cancelled code", n)
	}
	if n := len(a.mustAPI("GET", "/v1/sets", nil)["sets"].([]any)); n != 0 {
		t.Errorf("a cancelled code left %d sets on the box", n)
	}
}

// TestDeviceEnrolBadCodes: a code that does not parse, an invite, an
// old-style 10-character code, a well-formed code nobody made, and a real
// code with one character changed all fail with 422 and a message that
// does not echo the input; a failed guess does not use up the real code.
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
	secret, host, ok := strings.Cut(strings.TrimPrefix(real, pairing.DeviceCodePrefix), "@")
	if !ok || host == "" {
		// A code without @host would make the device use the default
		// (public) rendezvous: never in a test.
		t.Fatalf("the box's code %q has no @host although its rendezvous is not the default", real)
	}
	host = "@" + host
	flipped := []byte(secret)
	if flipped[0] == 'a' {
		flipped[0] = 'b'
	} else {
		flipped[0] = 'a'
	}
	cases := []struct{ name, code, says string }{
		{"empty", "", ""},
		{"words", "my laptop please", ""},
		{"too short", pairing.DeviceCodePrefix + secret[:51] + host, ""},
		{"an invite", inv.Invite, "invite"},
		{"an old-style code", "k7qpm-x2rta" + host, "older version of bwf"},
		{"a newer code", "bwfdev2:" + secret + host, "update bwf"},
		{"nobody made it", pairing.DeviceCodePrefix + strings.Repeat("a", 52) + host, ""},
		{"one character wrong", pairing.DeviceCodePrefix + string(flipped) + host, ""},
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
			if strings.Contains(msg, secret[:20]) {
				t.Errorf("the message echoes the secret: %q", msg)
			}
			if c.says != "" && !strings.Contains(strings.ToLower(msg), c.says) {
				t.Errorf("the message does not say %q: %q", c.says, msg)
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
	// And a device code is refused by the box's accept, saying where it
	// belongs.
	if _, err := a.api.Accept(ctx(t), real, 1000); err == nil {
		t.Errorf("a box accepted a device code as an invite")
	} else if !strings.Contains(strings.ToLower(err.Error()), "device") {
		t.Errorf("accepting a device code says %q, want it to mention the device", err)
	}
}

// TestDeviceEnrolReusedCode: a stranger's computer uses the code first
// (contracts §29, threat analysis): it joins at once, fenced to its own
// set; the box tells the owner in an event that says how to remove it,
// and the real laptop is refused. The owner revokes the stranger; the
// code stays spent.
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
	done := a.waitEnrolState(id, "done", 30*time.Second)
	if jstr(done, "words") != jstr(rde, "words") {
		t.Errorf("the box's words %q differ from the rogue's own screen %q", jstr(done, "words"), jstr(rde, "words"))
	}
	c, m := real.enrol(code)
	if c != http.StatusUnprocessableEntity {
		t.Errorf("the real laptop's enrol after the rogue = %d %v, want 422", c, m)
	}
	if cc, mm := real.call(http.MethodGet, "/v1/enrol", nil); cc == 200 && jstr(mm, "state") != "none" {
		t.Errorf("the real laptop kept a link: %v", mm)
	}
	// The rogue holds only its own, new set.
	if l := a.devices(); len(l) != 1 || jstr(l[0], "name") != "Laptop A" {
		t.Fatalf("devices %v", l)
	}
	if n := len(a.mustAPI("GET", "/v1/sets", nil)["sets"].([]any)); n != 1 {
		t.Errorf("%d sets on the box, want only the rogue's own", n)
	}
	if !strings.Contains(a.eventsText(), `Not yours? Remove it: bwf device revoke \"Laptop A\"`) {
		t.Errorf("no join event:\n%s", a.eventsText())
	}
	a.mustCLI("", "device", "revoke", "Laptop A", "--confirm-name", "Laptop A")
	if len(a.devices()) != 0 {
		t.Errorf("the rogue is still listed after the revoke")
	}
	// The real laptop gets a new code; the old one stays spent.
	if jstr(enrolDevice(t, a, real, "Laptop B", nil), "name") != "Laptop B" {
		t.Fatal("the real laptop did not enrol")
	}
	third := w.startDevice("device-3", false, nil)
	if c, m := third.enrol(code); c != http.StatusUnprocessableEntity {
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
		{a, "POST", "/v1/enrol", map[string]any{"code": "bwfdev1:zz@x"}},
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
		// Nothing ever connects.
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
