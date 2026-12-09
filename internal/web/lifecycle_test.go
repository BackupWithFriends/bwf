package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// lifecycleCalls counts the recorded POSTs whose path ends in suffix;
// it clears the record (fakeAPI.Calls).
func lifecycleCalls(e *env, suffix string) int {
	n := 0
	for _, c := range e.api.Calls() {
		if c.Method == http.MethodPost && strings.HasSuffix(c.Path, suffix) {
			n++
		}
	}
	return n
}

// TestLifecycleWeb: the friend page's Lifecycle section and its pages
// (contracts §22.13): unpair needs the confirmation and the password;
// replace shows the invite once; the confirmation needs the ticked
// "words match" and the password, and sends the shown key.
func TestLifecycleWeb(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	friend := "/friends/" + partnerID
	p := b.Get(friend)
	if strings.Contains(p.Body, "not available in this version") || !strings.Contains(p.Body, `id="lifecycle"`) {
		t.Fatalf("no Lifecycle section on the friend page")
	}
	if _, ok := p.Forms()["block-form"]; !ok {
		t.Error("no block form")
	}

	// Unpair: the page explains, the form needs both.
	up := b.Get(friend + "/unpair")
	if up.Status != 200 || !strings.Contains(up.Body, "read-only") || !strings.Contains(up.Body, "grace period of 30 days") {
		t.Fatalf("unpair page: %d", up.Status)
	}
	if r := b.Submit(up, "unpair-form", url.Values{"password": {testPassword}, "confirm": nil}); r.Status != http.StatusBadRequest {
		t.Errorf("unpair without the confirmation: %d", r.Status)
	}
	if r := b.Submit(b.Get(friend+"/unpair"), "unpair-form", url.Values{"password": {"wrong"}, "confirm": {"yes"}}); r.Status != http.StatusForbidden {
		t.Errorf("unpair with a wrong password: %d", r.Status)
	}
	if n := lifecycleCalls(e, "/unpair"); n != 0 {
		t.Fatalf("%d unpair calls before a valid form", n)
	}
	r := b.Submit(b.Get(friend+"/unpair"), "unpair-form", url.Values{"password": {testPassword}, "confirm": {"yes"}})
	if r.Status != 200 || lifecycleCalls(e, "/unpair") != 1 {
		t.Fatalf("unpair: %d, %d calls", r.Status, lifecycleCalls(e, "/unpair"))
	}
	if !strings.Contains(r.Body, "You ended the pairing") {
		t.Error("the friend page does not show the ended pairing")
	}
	if _, ok := r.Forms()["unpair-undo-form"]; !ok {
		t.Error("no undo form")
	}
	// Delete now: the typed name and the password.
	dn := b.Get(friend + "/unpair/delete")
	if r := b.Submit(dn, "delete-now-form", url.Values{"password": {testPassword}, "confirm_name": {"somebody"}}); r.Status != http.StatusBadRequest {
		t.Errorf("delete now with a wrong name: %d", r.Status)
	}
	if n := lifecycleCalls(e, "/unpair/delete"); n != 0 {
		t.Fatalf("%d delete calls with a wrong name", n)
	}
	if r := b.Submit(b.Get(friend+"/unpair/delete"), "delete-now-form", url.Values{"password": {testPassword}, "confirm_name": {xssName}}); r.Status != 200 || lifecycleCalls(e, "/unpair/delete") != 1 {
		t.Errorf("delete now: %d", r.Status)
	}

	// Replace: the invite once, in the POST's answer.
	rp := b.Get(friend + "/replace")
	// No identity stored here: the page offers the explicit checkbox.
	if !strings.Contains(rp.Body, `name="without_proof"`) {
		t.Error("no without_proof checkbox without an identity")
	}
	if r := b.Submit(rp, "replace-form", url.Values{"password": {"wrong"}, "without_proof": {"yes"}}); r.Status != http.StatusForbidden || strings.Contains(r.Body, secretInvite) {
		t.Errorf("replace with a wrong password: %d", r.Status)
	}
	r = b.Submit(b.Get(friend+"/replace"), "replace-form", url.Values{"password": {testPassword}, "without_proof": {"yes"}})
	if r.Status != 200 || !strings.Contains(r.Body, secretInvite) || !strings.Contains(r.Body, "new server") {
		t.Fatalf("replace: %d", r.Status)
	}
	if strings.Contains(r.Body, "invite-message") || strings.Contains(r.Body, "invite-link") {
		t.Error("a replace invite has the pairing message or link (contracts §34)")
	}
	if strings.Contains(b.Get(friend).Body, secretInvite) {
		t.Error("the invite is shown again")
	}

	// A candidate: the confirm page.
	e.api.mu.Lock()
	e.api.status.Partners[0].Replace = &localapi.ReplaceView{Candidate: &localapi.CandidateView{
		PublicKey: "candidatekey", DisplayName: "Alice's new server", Software: "bwf/test",
		VerificationPhrase: "one two three four five six", Proof: "none", ExpiresAt: time.Now().Add(time.Hour)}}
	e.api.mu.Unlock()
	cp := b.Get(friend + "/replace/confirm")
	for _, want := range []string{"one two three four five six", "Alice&#39;s new server", "NOT checked"} {
		if !strings.Contains(cp.Body, want) {
			t.Errorf("confirm page lacks %q", want)
		}
	}
	if r := b.Submit(cp, "replace-confirm-form", url.Values{"password": {testPassword}, "words_match": nil}); r.Status != http.StatusBadRequest {
		t.Errorf("confirm without the ticked words: %d", r.Status)
	}
	if r := b.Submit(b.Get(friend+"/replace/confirm"), "replace-confirm-form", url.Values{"password": {"wrong"}, "words_match": {"yes"}}); r.Status != http.StatusForbidden {
		t.Errorf("confirm with a wrong password: %d", r.Status)
	}
	if n := lifecycleCalls(e, "/replace/confirm"); n != 0 {
		t.Fatalf("%d confirm calls before a valid form", n)
	}
	b.Submit(b.Get(friend+"/replace/confirm"), "replace-confirm-form", url.Values{"password": {testPassword}, "words_match": {"yes"}})
	var body string
	for _, c := range e.api.Calls() {
		if strings.HasSuffix(c.Path, "/replace/confirm") {
			body = c.Body
		}
	}
	if !strings.Contains(body, `"public_key":"candidatekey"`) || !strings.Contains(body, `"words_match":true`) {
		t.Errorf("confirm body: %s", body)
	}

	// The grace setting needs the password and the range.
	st := b.Get("/settings")
	if r := b.Submit(st, "grace-form", url.Values{"unpair_grace_days": {"3"}, "password": {testPassword}}); r.Status != http.StatusBadRequest {
		t.Errorf("grace 3: %d", r.Status)
	}
	if r := b.Submit(b.Get("/settings"), "grace-form", url.Values{"unpair_grace_days": {"60"}, "password": {"wrong"}}); r.Status != http.StatusForbidden {
		t.Errorf("grace with a wrong password: %d", r.Status)
	}
	b.Submit(b.Get("/settings"), "grace-form", url.Values{"unpair_grace_days": {"60"}, "password": {testPassword}})
	e.api.mu.Lock()
	put := e.api.lastSettingsPut
	e.api.mu.Unlock()
	if !strings.Contains(put, `"unpair_grace_days":60`) {
		t.Errorf("settings put: %s", put)
	}
}

// TestLifecycleFriendStates renders the friend page's Lifecycle section
// in each state, so every template branch runs.
func TestLifecycleFriendStates(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	friend := "/friends/" + partnerID
	at := time.Now().Add(-time.Hour)
	later := time.Now().Add(20 * 24 * time.Hour)
	cases := []struct {
		name string
		set  func(p *localapi.Partner)
		want []string
		no   []string
	}{
		{"blocked", func(p *localapi.Partner) { p.BlockedAt = at }, []string{"Blocked", "unblock-form"}, []string{`id="block-form"`}},
		{"identity and candidate", func(p *localapi.Partner) {
			p.RecoveryIdentity = localapi.RecoveryIdentityView{Here: true, RegisteredAt: at}
			p.Replace = &localapi.ReplaceView{InviteID: inviteID, Candidate: &localapi.CandidateView{PublicKey: "k", DisplayName: "n", Proof: "verified"}}
		}, []string{"registered its recovery identity", "/replace/confirm", "replace invite is pending"}, nil},
		{"replaced here", func(p *localapi.Partner) {
			p.Replace = &localapi.ReplaceView{ReplacedAt: at}
		}, []string{"was replaced on"}, nil},
		{"ended by me", func(p *localapi.Partner) {
			p.Status = localapi.StatusUnpaired
			p.Unpair = &localapi.UnpairView{At: at, By: "me", Reason: "unpaired", TheirDataDeleteAt: &later, MyDataDeleteAt: &later, CanUndo: true, CanDeleteNow: true}
		}, []string{"You ended the pairing", "will be deleted", "unpair-undo-form", "/unpair/delete"}, []string{"/replace\"", `id="unpair-form"`, `id="block-form"`}},
		{"ended by the friend, frozen", func(p *localapi.Partner) {
			p.Status = localapi.StatusUnpaired
			p.Unpair = &localapi.UnpairView{At: at, By: "partner", Reason: "unpaired", TheirDataFrozen: "partner", CanDeleteNow: false}
		}, []string{"ended the pairing on", "kept while it is frozen", "/replace\""}, []string{"unpair-undo-form"}},
		{"replaced elsewhere, deleted", func(p *localapi.Partner) {
			p.Status = localapi.StatusUnpaired
			p.Unpair = &localapi.UnpairView{At: at, By: "partner", Reason: "replaced", TheirDataDeleted: true, MyDataDeleted: true, CanForget: true}
		}, []string{"replaced this server", "was deleted", "is gone", "forget-form"}, []string{"/replace\""}},
	}
	for _, c := range cases {
		e.api.mu.Lock()
		p := &e.api.status.Partners[0]
		p.Status, p.Unpair, p.Replace, p.BlockedAt, p.RecoveryIdentity = localapi.StatusActive, nil, nil, time.Time{}, localapi.RecoveryIdentityView{}
		c.set(p)
		e.api.mu.Unlock()
		pg := b.Get(friend)
		if pg.Status != 200 {
			t.Fatalf("%s: %d", c.name, pg.Status)
		}
		for _, w := range c.want {
			if !strings.Contains(pg.Body, w) {
				t.Errorf("%s: no %q", c.name, w)
			}
		}
		for _, w := range c.no {
			if strings.Contains(pg.Body, w) {
				t.Errorf("%s: unexpected %q", c.name, w)
			}
		}
	}
}

// TestLifecycleWebMore: the fetch form of an adopted set, the fetch job
// page (running, failed, stop), the adopt form's ticked friends, the
// burst branch of delete now, and the buttons without a page of their
// own (undo, forget, decline, block, unblock).
func TestLifecycleWebMore(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	friend := "/friends/" + partnerID

	// An adopted set without a local repository: no resume, a fetch form.
	e.api.mu.Lock()
	e.api.status.Sets[0].FetchNeeded = true
	e.api.status.Sets[0].Paused = true
	e.api.fetchState = localapi.FetchRunning
	e.api.mu.Unlock()
	sp := b.Get("/sets/" + setID)
	if _, ok := sp.Forms()["resume-form"]; ok {
		t.Error("a resume form on a set that needs its copy first")
	}
	jp := b.Submit(sp, "fetch-form", nil)
	if jp.Status != 200 || !strings.Contains(jp.Body, "Running: 12 objects") {
		t.Fatalf("fetch job page: %d", jp.Status)
	}
	if n, ok := jp.MetaRefresh(); !ok || n <= 0 {
		t.Error("a running fetch page does not refresh")
	}
	b.Submit(jp, "fetch-cancel-form", nil)
	e.api.mu.Lock()
	e.api.fetchState = localapi.FetchFailed
	e.api.mu.Unlock()
	fp := b.Get("/fetches/" + fetchID)
	if !strings.Contains(fp.Body, "Failed:") || strings.Contains(fp.Body, xssAlert) {
		t.Errorf("failed fetch page: %d (the error must be escaped)", fp.Status)
	}
	if _, ok := fp.Forms()["fetch-cancel-form"]; ok {
		t.Error("a stop form on an ended fetch")
	}

	// Adopt: every holder ticked, sent as partners.
	rp := b.Get("/recovery/remote-sets")
	b.Submit(rp, "adopt-form-"+setID, nil)
	var body string
	for _, c := range e.api.Calls() {
		if c.Path == "/v1/recovery/adopt" {
			body = c.Body
		}
	}
	if !strings.Contains(body, `"partners":["`+partnerID+`"]`) {
		t.Errorf("adopt body: %s", body)
	}
	if r := b.Submit(b.Get("/recovery/remote-sets"), "adopt-form-"+setID, url.Values{"to": nil}); r.Status != http.StatusBadRequest {
		t.Errorf("adopt with no friend ticked: %d", r.Status)
	}

	// Delete now during a burst: the warning and its checkbox.
	e.api.mu.Lock()
	p := &e.api.status.Partners[0]
	p.Status = localapi.StatusUnpaired
	p.Unpair = &localapi.UnpairView{At: time.Now(), By: "me", Reason: "unpaired", CanUndo: true, CanDeleteNow: true, CanForget: true}
	p.Hold.BurstHere = true
	p.Replace = &localapi.ReplaceView{Candidate: &localapi.CandidateView{PublicKey: "k", DisplayName: "n", Proof: "none"}}
	e.api.mu.Unlock()
	dn := b.Get(friend + "/unpair/delete")
	if !strings.Contains(dn.Body, `id="burst-warning"`) {
		t.Error("no burst warning on delete now")
	}
	if _, ok := dn.Forms()["delete-now-form"].Fields["confirm_burst"]; !ok && !strings.Contains(dn.Body, `name="confirm_burst"`) {
		t.Error("no burst checkbox on delete now")
	}
	fr := b.Get(friend)
	b.Submit(fr, "unpair-undo-form", nil)
	b.Submit(b.Get(friend), "forget-form", nil)
	b.Submit(b.Get(friend+"/replace/confirm"), "replace-decline-form", nil)
	calls := e.api.Calls()
	for _, suffix := range []string{"/unpair/cancel", "/forget", "/replace/decline"} {
		n := 0
		for _, c := range calls {
			if c.Method == http.MethodPost && strings.HasSuffix(c.Path, suffix) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: %d calls", suffix, n)
		}
	}

	// Block needs the password; unblock does not.
	e.api.mu.Lock()
	p.Status, p.Unpair, p.Replace = localapi.StatusActive, nil, nil
	e.api.mu.Unlock()
	if r := b.Submit(b.Get(friend), "block-form", url.Values{"password": {"wrong"}}); r.Status != http.StatusForbidden || lifecycleCalls(e, "/block") != 0 {
		t.Errorf("block with a wrong password: %d", r.Status)
	}
	b.Submit(b.Get(friend), "block-form", url.Values{"password": {testPassword}})
	if n := lifecycleCalls(e, "/block"); n != 1 {
		t.Errorf("block: %d calls", n)
	}
	b.Submit(b.Get(friend), "unblock-form", nil)
	if n := lifecycleCalls(e, "/unblock"); n != 1 {
		t.Errorf("unblock: %d calls", n)
	}
}
