package e2e

// Helpers for the M5b slice 3 tests (contracts §21): delayed deletion,
// freeze, put back, delete propagation, repair and set purge.
//
// Like the S1 and S2 helpers these talk to the local API with raw JSON, so
// that this package compiles whatever the state of the implementation.
// Two things are not raw, because the contract gives them only as Go
// names: the daemon.Timing fields of §21.13 (set by reflection, so that a
// missing field is one clear failure and not a build error for every
// test) and storage.MinPurgeHold (hold_floor_test.go, the one file that
// names it).

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// holdDay is what one hold "day" lasts in these tests (Timing.HoldDay,
// §21.13). The default hold of 30 days is then 15 s, the minimum of 7
// days 3.5 s.
const holdDay = 500 * time.Millisecond

// holdWindow is Timing.HoldBurstWindow in these tests.
const holdWindow = 30 * time.Second

// setTiming sets one duration field of daemon.Timing by name.
func setTiming(t *testing.T, tm *daemon.Timing, field string, d time.Duration) {
	t.Helper()
	f := reflect.ValueOf(tm).Elem().FieldByName(field)
	if !f.IsValid() || f.Type() != reflect.TypeOf(d) {
		t.Fatalf("S3 is not implemented: daemon.Timing has no time.Duration field %s (contracts §21.13)", field)
	}
	f.Set(reflect.ValueOf(d))
}

// tuneHoldTiming shortens the S3 timers (§21.13): a hold day of 500 ms,
// a purge pass every 500 ms and a 30 s burst window.
func tuneHoldTiming(t *testing.T, tm *daemon.Timing) {
	t.Helper()
	setTiming(t, tm, "HoldDay", holdDay)
	setTiming(t, tm, "HoldPurge", 500*time.Millisecond)
	setTiming(t, tm, "HoldBurstWindow", holdWindow)
}

// startHoldBox starts a box with restic, the M5 and S2 fast timers and
// the S3 timers, a forwarder on w.loopbackAddr(n) and a manual endpoint.
// mod may change the config last.
func (w *world) startHoldBox(name string, n int, mod func(*daemon.Config)) *box {
	w.t.Helper()
	lowerPurgeFloor(w.t)
	bin := s2Restic(w.t)
	b := w.startBox(name, func(c *daemon.Config) {
		tm := fastHealthTiming(w.t)
		tuneS2Timing(w.t, &tm)
		tuneHoldTiming(w.t, &tm)
		c.Timing = &tm
		c.ResticPath = bin
		if mod != nil {
			mod(c)
		}
	})
	b.putSettings(map[string]any{"forwarder_bind": w.loopbackAddr(n)})
	b.setManualEndpoint()
	// Fail at once, not by timeouts, when S3 is not there.
	if code, _ := b.rawAPI(http.MethodGet, "/v1/hold", nil); code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		w.t.Fatalf("S3 is not implemented: GET /v1/hold = %d (contracts §21.10.2)", code)
	}
	return b
}

// startHoldWebBox is startHoldBox with the web UI on a free loopback port.
func (w *world) startHoldWebBox(name string, n int) *box {
	w.t.Helper()
	return w.startHoldBox(name, n, func(c *daemon.Config) {
		c.WebUI = true
		c.WebAddr = "127.0.0.1:0"
	})
}

// ---------------------------------------------------------------------
// The hold view of a partner (localapi.HoldView, §21.10.1) as raw JSON.

// holdView returns Partner.Hold of the named partner.
func (b *box) holdView(partner string) map[string]any {
	b.w.t.Helper()
	p := b.rawPartner(partner)
	h, _ := p["hold"].(map[string]any)
	if h == nil {
		b.w.t.Fatalf("%s: friend %q has no hold object: %s", b.name, partner, dump(p))
	}
	return h
}

// holdArea returns HoldView.Here ("here": the partner's data on this box)
// or HoldView.There ("there": this box's data on the partner's box).
func (b *box) holdArea(partner, which string) map[string]any {
	b.w.t.Helper()
	h := b.holdView(partner)
	a, _ := h[which].(map[string]any)
	if a == nil {
		b.w.t.Fatalf("%s: hold.%s missing: %s", b.name, which, dump(h))
	}
	return a
}

// approval is the body of an approval of what the box's hold view shows
// now (contracts §21.5.2): through is the view's as_of; confirm_burst
// confirms the burst alert, as the page's checkbox and the prompt do.
func (b *box) approval(partner string, confirmBurst bool) map[string]any {
	b.w.t.Helper()
	h := b.holdView(partner)
	asOf, _ := h["as_of"].(string)
	if asOf == "" {
		b.w.t.Fatalf("%s: hold.as_of missing: %s", b.name, dump(h))
	}
	body := map[string]any{"through": asOf}
	if confirmBurst {
		body["confirm_burst"] = true
	}
	return body
}

func asBool(v any) bool { b, _ := v.(bool); return b }

func asInt(v any) int64 { f, _ := v.(float64); return int64(f) }

// holdValue renders a HoldValue ({"days": n} or {"until_approved": true})
// as "30d" or "until_approved"; "" for anything else.
func holdValue(v any) string {
	m, _ := v.(map[string]any)
	if m == nil {
		return ""
	}
	if asBool(m["until_approved"]) {
		return "until_approved"
	}
	if d := asInt(m["days"]); d > 0 {
		return fmt.Sprintf("%dd", d)
	}
	return ""
}

// settingOf reads a HoldSetting object: its value in force, its pending
// change's value ("" if none), and the pending change's times (effective
// is zero while the change waits for an approval).
func settingOf(v any) (value, pending string, recorded, effective time.Time) {
	m, _ := v.(map[string]any)
	if m == nil {
		return
	}
	value = holdValue(m["value"])
	if p, _ := m["pending"].(map[string]any); p != nil {
		pending = holdValue(p["value"])
		recorded = asTime(p["recorded_at"])
		effective = asTime(p["effective_at"])
	}
	return
}

// partnerID returns the pairing id of the named partner, the {ref} of the
// hold endpoints.
func (b *box) partnerID(name string) string { return b.partner(name).ID }

// setHold is PUT /v1/partners/{ref}/hold.
func (b *box) setHold(partner string, body any) (int, map[string]any) {
	b.w.t.Helper()
	return b.rawAPI(http.MethodPut, "/v1/partners/"+b.partnerID(partner)+"/hold", body)
}

// mustSetHold is setHold that fails unless it answers 2xx.
func (b *box) mustSetHold(partner string, body any) map[string]any {
	b.w.t.Helper()
	code, m := b.setHold(partner, body)
	if code/100 != 2 {
		b.w.t.Fatalf("%s: PUT hold %v = %d %v", b.name, body, code, m)
	}
	return m
}

// holdAction is POST /v1/partners/{ref}/hold/<action> (approve, freeze,
// unfreeze, put-back).
func (b *box) holdAction(partner, action string, body any) (int, map[string]any) {
	b.w.t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	return b.rawAPI(http.MethodPost, "/v1/partners/"+b.partnerID(partner)+"/hold/"+action, body)
}

func (b *box) mustHoldAction(partner, action string, body any) map[string]any {
	b.w.t.Helper()
	code, m := b.holdAction(partner, action, body)
	if code/100 != 2 {
		b.w.t.Fatalf("%s: POST hold/%s %v = %d %v", b.name, action, body, code, m)
	}
	return m
}

// waitHoldArea waits until cond is true for the box's hold area.
func (b *box) waitHoldArea(partner, which string, budget time.Duration, what string, cond func(a map[string]any) bool) map[string]any {
	b.w.t.Helper()
	var last map[string]any
	waitFor(b.w.t, budget, b.name+": "+what, func() string {
		last = b.holdArea(partner, which)
		if cond(last) {
			return ""
		}
		return dump(last)
	})
	return last
}

// putBackAll calls put back repeatedly until nothing remains (each call
// works at most 20 s, §21.5.4) and returns the summed counts.
func (b *box) putBackAll(partner, where string) (putBack, damaged int64) {
	b.w.t.Helper()
	for i := 0; i < 20; i++ {
		m := b.mustHoldAction(partner, "put-back", map[string]any{"where": where, "repositories": []string{}})
		putBack += asInt(m["put_back"])
		damaged += asInt(m["damaged"])
		if asInt(m["remaining"]) == 0 {
			return
		}
	}
	b.w.t.Fatalf("%s: put back did not finish in 20 calls", b.name)
	return
}

// ---------------------------------------------------------------------
// The storing box's disk.

// areaOf is the area directory on the storing box of the named owner's
// data.
func areaOf(storing *box, owner string) string {
	return storing.repoDir(storing.partner(owner).ID)
}

// heldNames returns the objects in the holding area of one repository of
// an area ("default" or a set id), by name, mapped to the path relative to
// that repository's directory (§21.4.3).
func heldNames(area, repo string) map[string]string {
	return objectNames(filepath.Join(area, ".bwf-hold", repo))
}

// removedData returns the data, index and snapshot object names of before
// that are no longer in after.
func removedData(before, after map[string]string) map[string]string {
	out := map[string]string{}
	for n, rel := range before {
		if rel == "config" || strings.HasPrefix(rel, "keys") {
			continue
		}
		if _, ok := after[n]; !ok {
			out[n] = rel
		}
	}
	return out
}

// sha256File returns the hex SHA-256 of a file ("" if unreadable).
func sha256File(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------
// Bring-your-own restic against the default repository of a friend.

// byoRestic returns a restic runner for the default repository on the
// named partner, through this box's forwarder.
func (b *box) byoRestic(t *testing.T, partner, password string) *restic {
	t.Helper()
	u, _ := b.rawPartner(partner)["repo_url"].(string)
	if u == "" {
		t.Fatalf("%s: friend %q has no repo_url", b.name, partner)
	}
	return newRestic(t, u, password)
}

// byoChurn initialises the repository (when init is true) and makes n
// snapshots of completely different data, so that forgetting them leaves
// nothing in use.
func byoChurn(t *testing.T, r *restic, src string, init bool, n int, seed int64) {
	t.Helper()
	if init {
		r.must(time.Minute, "init")
	}
	for i := 0; i < n; i++ {
		replaceSource(t, src, 400_000, seed+int64(i))
		r.must(2*time.Minute, "backup", src)
	}
}

// byoSnapshotIDs returns the snapshot ids of the repository.
func byoSnapshotIDs(t *testing.T, r *restic) []string {
	t.Helper()
	out := r.must(time.Minute, "snapshots", "--json")
	if trim := strings.TrimSpace(out); trim == "null" || trim == "[]" || trim == "" {
		return nil
	}
	var ids []string
	for _, s := range snapshotsJSON(t, r) {
		id, _ := s["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

// byoForgetAll is what a compromised box (or a careless user) does:
// forget every snapshot by id and prune what nobody uses.
func byoForgetAll(t *testing.T, r *restic) int {
	t.Helper()
	ids := byoSnapshotIDs(t, r)
	if len(ids) == 0 {
		t.Fatal("no snapshots to forget")
	}
	r.must(3*time.Minute, append([]string{"forget", "--prune"}, ids...)...)
	return len(ids)
}

// countRepo is the number of deliveries with this condition and state for
// exactly this repository ("" is the area as a whole, §21.7).
func (h *s2Webhook) countRepo(condition, state, repo string) int {
	n := 0
	for _, m := range h.all() {
		r, _ := m["repository"].(string)
		if m["condition"] == condition && m["state"] == state && r == repo {
			n++
		}
	}
	return n
}

// perRepo returns, for one condition and state, how many deliveries each
// repository got.
func (h *s2Webhook) perRepo(condition, state string) map[string]int {
	out := map[string]int{}
	for _, m := range h.all() {
		if m["condition"] == condition && m["state"] == state {
			r, _ := m["repository"].(string)
			out[r]++
		}
	}
	return out
}
