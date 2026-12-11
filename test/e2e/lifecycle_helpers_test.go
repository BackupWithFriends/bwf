package e2e

// Helpers for the M7 tests (contracts §22): unpair with a grace period,
// replace device and recovery onto a new box.
//
// Like the S1 to S3 helpers, these talk to the local API with raw JSON
// and read the new Timing and Config fields by reflection, so that this
// package compiles whatever the state of the implementation: a missing
// hook is one clear failure, never a build error for every e2e test.
//
// Three things the contract leaves open are handled here, and listed in
// the report of the test author:
//   - UnpairView, CandidateView and ReplaceView have untagged Go fields in
//     §22.11, so their JSON names are not defined. jn matches keys with
//     case and underscores ignored ("TheirDataDeleteAt" matches
//     "their_data_delete_at").
//   - §22.13 names no form ids and no field names for the lifecycle
//     pages. The web tests find forms by the path they post to and tick
//     every checkbox of a form that must be confirmed.
//   - the old box that comes back is a daemon started on the saved data
//     directory of the lost one.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// lifeDay is what one "day" lasts in the M7 tests: the hold day of the
// S3 tests (Timing.HoldDay), which §22.14 makes the unit of the grace
// period too.
const lifeDay = holdDay

// notBuilt is the prefix of the failures that mean "M7 is not there".
const notBuilt = "M7 is not implemented: "

// setConfigBool sets a bool field of daemon.Config by name.
func setConfigBool(t *testing.T, c *daemon.Config, field string, v bool) {
	t.Helper()
	f := reflect.ValueOf(c).Elem().FieldByName(field)
	if !f.IsValid() || f.Kind() != reflect.Bool {
		t.Fatalf(notBuilt+"daemon.Config has no bool field %s (contracts §22.14)", field)
	}
	f.SetBool(v)
}

// setLifeTiming is setTiming with the M7 failure message.
func setLifeTiming(t *testing.T, tm *daemon.Timing, field string, d time.Duration) {
	t.Helper()
	f := reflect.ValueOf(tm).Elem().FieldByName(field)
	if !f.IsValid() || f.Type() != reflect.TypeOf(d) {
		t.Fatalf(notBuilt+"daemon.Timing has no time.Duration field %s (contracts §22.14)", field)
	}
	f.Set(reflect.ValueOf(d))
}

// startLifeBox starts a box for the M7 tests: the S3 box (restic, fast
// timers, a forwarder on w.loopbackAddr(n)) with the M7 timers shortened
// (§22.14): a candidate waits candidateWait for its confirmation and the
// unpair, cancel and identity pushes retry after one second.
func (w *world) startLifeBox(name string, n int, mod func(*daemon.Config)) *box {
	w.t.Helper()
	return w.startHoldBox(name, n, func(c *daemon.Config) {
		setLifeTiming(w.t, c.Timing, "ReplaceConfirm", candidateWait)
		setLifeTiming(w.t, c.Timing, "UnpairRetry", time.Second)
		if mod != nil {
			mod(c)
		}
	})
}

// startLifeWebBox is startLifeBox with the web UI on a free loopback port.
func (w *world) startLifeWebBox(name string, n int, mod func(*daemon.Config)) *box {
	w.t.Helper()
	return w.startLifeBox(name, n, func(c *daemon.Config) {
		c.WebUI = true
		c.WebAddr = "127.0.0.1:0"
		if mod != nil {
			mod(c)
		}
	})
}

// candidateWait is Timing.ReplaceConfirm in these tests (default 24 h).
// Long enough for any test that confirms, short enough for the expiry
// test (which sets its own).
const candidateWait = 90 * time.Second

// ---------------------------------------------------------------------
// Reading JSON with the names of §22.11 whatever their spelling.

func normKey(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "_", ""))
}

// jn walks nested objects by key, ignoring case and underscores in the
// names. It returns nil when a step is missing.
func jn(v any, path ...string) any {
	for _, k := range path {
		m, _ := v.(map[string]any)
		if m == nil {
			return nil
		}
		var next any
		found := false
		for mk, mv := range m {
			if normKey(mk) == normKey(k) {
				next, found = mv, true
				break
			}
		}
		if !found {
			return nil
		}
		v = next
	}
	return v
}

func jstr(v any, path ...string) string { s, _ := jn(v, path...).(string); return s }
func jbool(v any, path ...string) bool  { b, _ := jn(v, path...).(bool); return b }
func jtime(v any, path ...string) time.Time {
	return asTime(jn(v, path...))
}

// ---------------------------------------------------------------------
// Partners by pairing id (an unpaired pairing may or may not be in the
// status list; GET /v1/partners/{ref} matches it by id, §22.11).

// pj is GET /v1/partners/{id}; the status is 404 once the record is gone.
func (b *box) pj(id string) (int, map[string]any) {
	b.w.t.Helper()
	return b.call(http.MethodGet, "/v1/partners/"+id, nil)
}

// mustPJ is pj that fails unless the pairing exists.
func (b *box) mustPJ(id string) map[string]any {
	b.w.t.Helper()
	code, p := b.pj(id)
	if code != http.StatusOK {
		b.w.t.Fatalf("%s: GET /v1/partners/%s = %d %v", b.name, id, code, p)
	}
	return p
}

// pstatus is the pairing's "status" ("active" or "unpaired"); "gone" when
// the record does not exist.
func (b *box) pstatus(id string) string {
	b.w.t.Helper()
	code, p := b.pj(id)
	if code == http.StatusNotFound {
		return "gone"
	}
	if code != http.StatusOK {
		b.w.t.Fatalf("%s: GET /v1/partners/%s = %d", b.name, id, code)
	}
	s, _ := p["status"].(string)
	return s
}

// waitPJ waits until cond holds for the pairing's JSON (a missing record
// is passed to cond as nil).
func (b *box) waitPJ(id string, budget time.Duration, what string, cond func(p map[string]any) bool) map[string]any {
	b.w.t.Helper()
	var last map[string]any
	waitFor(b.w.t, budget, b.name+": "+what, func() string {
		code, p := b.pj(id)
		if code != http.StatusOK {
			p = nil
		}
		last = p
		if cond(p) {
			return ""
		}
		return dump(p)
	})
	return last
}

// waitStatus waits for pstatus(id) == want.
func (b *box) waitStatus(id, want string, budget time.Duration) {
	b.w.t.Helper()
	waitFor(b.w.t, budget, b.name+": pairing "+id[:8]+" to be "+want, func() string {
		if s := b.pstatus(id); s != want {
			return "status " + s
		}
		return ""
	})
}

// pairingIDs lists the ids GET /v1/status shows as partners.
func (b *box) pairingIDs() []string {
	b.w.t.Helper()
	var ids []string
	for _, p := range b.status().Partners {
		ids = append(ids, p.ID)
	}
	return ids
}

// ---------------------------------------------------------------------
// The lifecycle routes (§22.11).

// failIfNotBuilt fails the test at once, with one clear message, when a
// lifecycle route answers like an unbuilt one (the 501 of M2, or no route).
func (b *box) failIfNotBuilt(method, path string, code int, text string) {
	b.w.t.Helper()
	if code == http.StatusNotImplemented || (code == http.StatusNotFound && strings.Contains(text, "unknown")) {
		b.w.t.Fatalf(notBuilt+"%s %s = %d %s", method, path, code, text)
	}
}

// requireM7 fails the test at once, with one message, when the lifecycle
// routes are not built: undoing the unpair of an active pairing is
// harmless (it answers 409 or 200), the 501 or unknown action of the
// unbuilt route is not.
func (b *box) requireM7(pairingID string) {
	b.w.t.Helper()
	code, text := b.apiText(http.MethodPost, "/v1/partners/"+pairingID+"/unpair/cancel", map[string]any{})
	b.failIfNotBuilt(http.MethodPost, "/v1/partners/{id}/unpair/cancel", code, text)
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented {
		b.w.t.Fatalf(notBuilt+"POST /v1/partners/{id}/unpair/cancel = %d %s", code, text)
	}
}

// lifeCall is call for a lifecycle route, with the not-built check.
func (b *box) lifeCall(method, path string, body any) (int, map[string]any) {
	b.w.t.Helper()
	code, text := b.apiText(method, path, body)
	b.failIfNotBuilt(method, path, code, text)
	var m map[string]any
	_ = json.Unmarshal([]byte(text), &m)
	return code, m
}

// mustLife is lifeCall that fails unless the call answers 2xx.
func (b *box) mustLife(method, path string, body any) map[string]any {
	b.w.t.Helper()
	code, m := b.lifeCall(method, path, body)
	if code/100 != 2 {
		b.w.t.Fatalf("%s: %s %s = %d %v", b.name, method, path, code, m)
	}
	return m
}

func (b *box) unpair(id string) (int, map[string]any) {
	b.w.t.Helper()
	return b.lifeCall(http.MethodPost, "/v1/partners/"+id+"/unpair", map[string]any{})
}

func (b *box) mustUnpair(id string) map[string]any {
	b.w.t.Helper()
	code, m := b.unpair(id)
	if code/100 != 2 {
		b.w.t.Fatalf("%s: unpair = %d %v", b.name, code, m)
	}
	return m
}

func (b *box) unpairUndo(id string) (int, map[string]any) {
	b.w.t.Helper()
	return b.lifeCall(http.MethodPost, "/v1/partners/"+id+"/unpair/cancel", map[string]any{})
}

// deleteNow is POST /v1/partners/{id}/unpair/delete with §21.5.2's
// bindings; through "" takes the as_of of the pairing's own hold view.
func (b *box) deleteNow(id, through string, confirmBurst bool) (int, map[string]any) {
	b.w.t.Helper()
	if through == "" {
		through = jstr(b.mustPJ(id), "hold", "as_of")
	}
	return b.lifeCall(http.MethodPost, "/v1/partners/"+id+"/unpair/delete",
		map[string]any{"through": through, "confirm_burst": confirmBurst})
}

// holdByID is a hold action (freeze, unfreeze) on a pairing named by id,
// which also works for an unpaired one.
func (b *box) holdByID(id, action, where string) (int, map[string]any) {
	b.w.t.Helper()
	return b.rawAPI(http.MethodPost, "/v1/partners/"+id+"/hold/"+action, map[string]any{"where": where})
}

func (b *box) forget(id string) (int, map[string]any) {
	b.w.t.Helper()
	return b.lifeCall(http.MethodPost, "/v1/partners/"+id+"/forget", map[string]any{})
}

// setGrace is PUT /v1/settings with unpair_grace_days.
func (b *box) setGrace(days int) {
	b.w.t.Helper()
	code, m := b.rawAPI(http.MethodPut, "/v1/settings", map[string]any{"unpair_grace_days": days})
	if code/100 != 2 {
		b.w.t.Fatalf(notBuilt+"%s: PUT /v1/settings unpair_grace_days=%d = %d %v", b.name, days, code, m)
	}
}

// unpairOf is the "unpair" object of a Partner (nil while active).
func unpairOf(p map[string]any) map[string]any {
	m, _ := jn(p, "unpair").(map[string]any)
	return m
}

// deleteAt is UnpairView.TheirDataDeleteAt: when this box deletes the
// partner's data (zero time: null).
func deleteAt(p map[string]any) time.Time { return jtime(unpairOf(p), "their_data_delete_at") }

// ---------------------------------------------------------------------
// Events and alerts.

// eventCount counts the events of a kind whose text contains sub ("" any).
func (b *box) eventCount(kind, sub string) int {
	b.w.t.Helper()
	n := 0
	evs, _ := b.mustAPI(http.MethodGet, "/v1/events", nil)["events"].([]any)
	for _, e := range evs {
		m, _ := e.(map[string]any)
		if m == nil || m["kind"] != kind {
			continue
		}
		if sub == "" || strings.Contains(strings.ToLower(dump(m)), strings.ToLower(sub)) {
			n++
		}
	}
	return n
}

// alertSeq is the deliveries of one condition, in order, as "started" and
// "cleared" strings.
func alertSeq(h *s2Webhook, condition string) []string {
	var out []string
	for _, m := range h.all() {
		if m["condition"] == condition {
			s, _ := m["state"].(string)
			out = append(out, s)
		}
	}
	return out
}

// ---------------------------------------------------------------------
// The recovery sheet and the replace exchange.

// sheet42 returns the 42 words of the box's recovery sheet (8 rows of 5
// and 2 final words), as `bwf recovery import` takes them.
func (b *box) sheet42() []string {
	b.w.t.Helper()
	sheet := b.mustAPI(http.MethodPost, "/v1/recovery/sheet", map[string]any{})
	rows, final := sheetFromAPI(b.w.t, sheet)
	var out []string
	for _, r := range rows {
		out = append(out, r[:]...)
	}
	return append(out, final[:]...)
}

// importSheet is POST /v1/recovery/import.
func (b *box) importSheet(ws []string) (int, string) {
	b.w.t.Helper()
	return b.apiText(http.MethodPost, "/v1/recovery/import", map[string]any{"words": ws})
}

// startReplace is POST /v1/partners/{id}/replace (Bob's side).
func (b *box) startReplace(id string, withoutProof bool) (int, map[string]any) {
	b.w.t.Helper()
	return b.lifeCall(http.MethodPost, "/v1/partners/"+id+"/replace", map[string]any{"without_proof": withoutProof})
}

// mustStartReplace returns the invite id and the invite string.
func (b *box) mustStartReplace(id string, withoutProof bool) (inviteID, invite string) {
	b.w.t.Helper()
	code, m := b.startReplace(id, withoutProof)
	if code/100 != 2 {
		b.w.t.Fatalf("%s: replace = %d %v", b.name, code, m)
	}
	inviteID, _ = m["id"].(string)
	invite, _ = m["invite"].(string)
	if inviteID == "" || !strings.HasPrefix(strings.ToLower(invite), "bwf1:") || m["kind"] != "replace" {
		b.w.t.Fatalf("%s: replace answer lacks id, invite or kind replace (§22.5.2): %v", b.name, redactInvite(m))
	}
	return inviteID, invite
}

func redactInvite(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	if _, ok := out["invite"]; ok {
		out["invite"] = "(invite)"
	}
	return out
}

// acceptInvite is POST /v1/accept; withoutProof nil leaves the field out.
func (b *box) acceptInvite(invite string, quota uint64, withoutProof *bool) (int, map[string]any) {
	b.w.t.Helper()
	body := map[string]any{"invite": invite, "quota_bytes": quota}
	if withoutProof != nil {
		body["without_proof"] = *withoutProof
	}
	return b.call(http.MethodPost, "/v1/accept", body)
}

// candidateOf is Partner.Replace.Candidate (nil if none).
func candidateOf(p map[string]any) map[string]any {
	m, _ := jn(p, "replace", "candidate").(map[string]any)
	return m
}

// waitCandidate waits until the pairing has a candidate and returns it.
func (b *box) waitCandidate(id string, budget time.Duration) map[string]any {
	b.w.t.Helper()
	var c map[string]any
	b.waitPJ(id, budget, "a replacement candidate", func(p map[string]any) bool {
		c = candidateOf(p)
		return c != nil
	})
	return c
}

// confirmReplace is POST /v1/partners/{id}/replace/confirm.
func (b *box) confirmReplace(id, publicKey string, wordsMatch bool) (int, map[string]any) {
	b.w.t.Helper()
	return b.lifeCall(http.MethodPost, "/v1/partners/"+id+"/replace/confirm",
		map[string]any{"public_key": publicKey, "words_match": wordsMatch})
}

// declineReplace is POST /v1/partners/{id}/replace/decline.
func (b *box) declineReplace(id string) (int, map[string]any) {
	b.w.t.Helper()
	return b.lifeCall(http.MethodPost, "/v1/partners/"+id+"/replace/decline", map[string]any{})
}

// publicKeyOf is the pairing's partner key as the API shows it.
func publicKeyOf(p map[string]any) string { s, _ := p["public_key"].(string); return s }

// waitInviteState polls GET /v1/invites/{id} until its state is want.
func (b *box) waitInviteState(id, want string, budget time.Duration) map[string]any {
	b.w.t.Helper()
	var last map[string]any
	waitFor(b.w.t, budget, b.name+": invite to be "+want, func() string {
		code, m := b.call(http.MethodGet, "/v1/invites/"+id, nil)
		last = m
		if code != 200 {
			return "GET invite = " + itoa(code)
		}
		if m["state"] != want {
			return redactInviteState(m)
		}
		return ""
	})
	return last
}

func redactInviteState(m map[string]any) string {
	return "state " + jstr(m, "state") + " error " + jstr(m, "error")
}

// ---------------------------------------------------------------------
// A household with sets, ready to be lost.

// household is Alice's box A with two sets mirrored to Bob's box B, and
// B's own set mirrored to A. Everything a replace test needs.
type household struct {
	w          *world
	a, b       *box
	aPID, bPID string // the pairing's id on A's box and on B's box
	srcP, srcD string // the sources of Photos and Documents
	idP, idD   string
	srcB       string // B's own source
	idB        string // B's own set (mirrored to A)
	words      []string
	hook       *s2Webhook // B's alert webhook
}

// newHousehold builds the household of the replace tests and waits until
// B holds A's recovery identity (otherwise the replace would need
// without_proof and the test would run the wrong path).
func newHousehold(t *testing.T, w *world, bMod func(*daemon.Config)) *household {
	t.Helper()
	findRestic(t)
	h := &household{w: w}
	h.a = w.startLifeBox("alice-nas", 2, nil)
	h.b = w.startLifeBox("bob-pi", 3, bMod)
	w.pair(h.a, h.b, 500_000_000, 500_000_000)
	h.aPID, h.bPID = h.a.partnerID(h.b.name), h.b.partnerID(h.a.name)
	h.a.requireM7(h.aPID)
	h.hook = newS2Webhook(t)
	h.b.alertsOn(h.hook, nil)

	h.srcP, h.srcD, h.srcB = srcDir(t, 201), srcDir(t, 202), srcDir(t, 203)
	h.idP = setID(t, h.a.createSet("Photos", []string{h.srcP}, h.b.name))
	h.idD = setID(t, h.a.createSet("Documents", []string{h.srcD}, h.b.name))
	h.idB = setID(t, h.b.createSet("BobFiles", []string{h.srcB}, h.a.name))
	for _, j := range []struct {
		b  *box
		id string
	}{{h.a, h.idP}, {h.a, h.idD}, {h.b, h.idB}} {
		j.b.backupNow(j.id)
	}
	h.a.waitMirrored(h.idP, remoteSet(h.b, h.a.name, h.idP), 120*time.Second)
	h.a.waitMirrored(h.idD, remoteSet(h.b, h.a.name, h.idD), 120*time.Second)
	h.b.waitMirrored(h.idB, remoteSet(h.a, h.b.name, h.idB), 120*time.Second)

	// A's recovery identity must be registered at B (§22.4.2).
	h.b.waitPJ(h.bPID, 90*time.Second, "A's recovery identity", func(p map[string]any) bool {
		return p != nil && jbool(p, "recovery_identity", "here")
	})
	h.words = h.a.sheet42()
	return h
}

// destroyA stops A and moves its data directory away (the box is lost).
// It returns the new place of the directory, from which "the old box
// comes back" can be started.
func (h *household) destroyA() string {
	t := h.w.t
	t.Helper()
	h.a.stop()
	saved := h.a.dataDir + ".lost"
	if err := os.Rename(h.a.dataDir, saved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(saved) })
	return saved
}

// newBox starts A's replacement: a box with nothing but a name.
func (h *household) newBox(name string, n int) *box {
	return h.w.startLifeBox(name, n, nil)
}

// replaceExchange runs the exchange of §22.5.1 up to the candidate: B
// makes the invite, the new box accepts it, B stores the candidate. It
// returns the candidate and B's invite id.
func (h *household) replaceExchange(a2 *box, withoutProof bool) (cand map[string]any, inviteID string) {
	t := h.w.t
	t.Helper()
	id, invite := h.b.mustStartReplace(h.bPID, withoutProof)
	var wp *bool
	if withoutProof {
		wp = &withoutProof
	}
	if code, m := a2.acceptInvite(invite, 500_000_000, wp); code/100 != 2 {
		t.Fatalf("%s: accepting the replace invite = %d %v", a2.name, code, m)
	}
	h.b.waitInviteState(id, "confirm_needed", 60*time.Second)
	return h.b.waitCandidate(h.bPID, 30*time.Second), id
}

// confirmAndWait confirms the candidate (as B's owner does after
// comparing the six words) and waits until the new box is connected.
func (h *household) confirmAndWait(a2 *box, cand map[string]any) {
	t := h.w.t
	t.Helper()
	at := time.Now()
	key, _ := cand["public_key"].(string)
	if code, m := h.b.confirmReplace(h.bPID, key, true); code/100 != 2 {
		t.Fatalf("confirm = %d %v", code, m)
	}
	a2.waitPartner(h.b.name, 90*time.Second, at)
}

// restoreAndCheck restores a set from a friend into a fresh target and
// compares it with src.
func (b *box) restoreAndCheck(setRef, from, src string) {
	b.w.t.Helper()
	target := restoreTarget(b.w.t)
	b.mustCLI("", "restore", setRef, "--from", from, "--target", target, "--wait")
	compareTrees(b.w.t, src, filepath.Join(target, filepath.Base(src)))
}
