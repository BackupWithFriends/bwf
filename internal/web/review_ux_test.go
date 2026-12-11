package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// setFake replaces the fake's first set by fn's result.
func (f *fakeAPI) editSet(fn func(*localapi.Set)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.status.Sets[0])
}

// The wizard's folders step starts the first backup (a POST, so no GET
// changes anything); a set never backed up is never shown with a check
// mark, and Home says when no copy is off-site yet.
func TestFirstBackupAndNeverBackedUp(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: true})
	b := e.browser()
	p := b.Submit(b.Get("/setup"), "setup-form", url.Values{"token": {e.setupToken()}, "password": {testPassword}, "password2": {testPassword}})
	p = b.Submit(p, "name-form", url.Values{"display_name": {"Kitchen"}})
	e.api.Calls()
	b.Submit(p, "folders-form", url.Values{"sources": {"/home/me"}, "label": {"Home"}})
	if !apiCalled(e, "POST", "/v1/sets/"+setID+"/run") {
		t.Error("the folders step did not start the first backup")
	}

	e2 := newEnv(t, envOpts{})
	e2.api.editSet(func(s *localapi.Set) {
		s.Run.LastSuccessAt = time.Time{}
		s.Run.State = localapi.RunIdle
		for i := range s.Destinations {
			s.Destinations[i].Mirror = localapi.MirrorState{State: localapi.MirrorWaiting}
		}
	})
	b2 := e2.browser()
	e2.login(b2)
	for _, path := range []string{"/", "/sets", "/sets/" + setID} {
		txt := b2.Get(path).Body
		if strings.Contains(txt, "✓ Idle") || !strings.Contains(txt, "Not backed up yet") {
			t.Errorf("%s: a set never backed up is not shown as such", path)
		}
	}
	if txt := b2.Get("/").Body; !strings.Contains(txt, "no copy of this set is on a friend") {
		t.Error("Home does not say that no copy is off-site yet")
	}
	// While a backup runs, no "Back up now" (it would only answer 409).
	e2.api.editSet(func(s *localapi.Set) { s.Run.State = localapi.RunRunning })
	if p := b2.Get("/sets/" + setID); p.Forms()["run-form"].Fields != nil || !strings.Contains(p.Body, "first backup") {
		t.Error("the set page offers Back up now while running, or does not say it is the first backup")
	}
}

// Pages speak web, not CLI: the sheet banner, the expired confirmation,
// and the printed sheet; and a note says when the sheet predates a
// friend.
func TestWebWordingForTheSheet(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.api.mu.Lock()
	e.api.status.Recovery.Confirmed = false
	e.api.status.Recovery.Warning = "Your recovery sheet is not confirmed. Run: bwf recovery show, then bwf recovery confirm."
	e.api.status.Recovery.SheetShownAt = e.api.status.Partners[0].CreatedAt.Add(-time.Hour)
	e.api.errs["POST /v1/recovery/confirm"] = localapi.ErrorBody{Error: "conflict", Message: "there is no valid confirmation challenge; ask for a new one: bwf recovery confirm"}
	e.api.errStatus["POST /v1/recovery/confirm"] = 409
	e.api.mu.Unlock()
	b := e.browser()
	e.login(b)
	for _, path := range []string{"/", "/sets", "/recovery"} {
		p := b.Get(path)
		if strings.Contains(p.Body, "bwf recovery") || !strings.Contains(p.Body, "Show and confirm your recovery sheet") {
			t.Errorf("%s: the sheet banner is not in web words", path)
		}
		if path != "/sets" && !strings.Contains(p.Body, "does not list") {
			t.Errorf("%s: no note that the printed sheet predates a friend", path)
		}
	}
	p := b.Submit(b.Get("/recovery"), "sheet-form", url.Values{"password": {testPassword}})
	if !strings.Contains(p.Body, "Bring the household key back from a recovery") {
		t.Error("the printed sheet does not name the web path for recovery")
	}
	p = b.Submit(p, "challenge-form", nil)
	p = b.Submit(p, "confirm-form", url.Values{"word1": {"a"}, "word2": {"b"}, "word3": {"c"}, "word4": {"d"}})
	if p.Status != 409 || strings.Contains(p.Body, "bwf recovery") || strings.Contains(p.Body, "<h1>Conflict") ||
		p.Forms()["new-words-form"].Fields == nil {
		t.Errorf("expired confirmation: %d, without web words or a new-words form", p.Status)
	}
	// The new-words button works from there (the grant still has 2).
	if p = b.Submit(p, "new-words-form", nil); p.Status != 200 || p.Forms()["confirm-form"].Fields == nil {
		t.Errorf("new words after an expired confirmation: %d", p.Status)
	}
}

// Error pages have plain headings, and errors shown on pages carry
// neither Go transport details nor API field prefixes.
func TestPlainErrors(t *testing.T) {
	if got := plainError(`the friend's connection went down during the round (read the config: Get "http://[fd39::1]:8000/sets/ab/config": context canceled)`); got != "the friend's connection went down during the round" {
		t.Errorf("plainError: %q", got)
	}
	e := newEnv(t, envOpts{})
	e.api.mu.Lock()
	e.api.errs["POST /v1/sets/"+setID+"/run"] = localapi.ErrorBody{Error: "conflict", Message: "a backup of this set is already running"}
	e.api.errStatus["POST /v1/sets/"+setID+"/run"] = 409
	e.api.errs["POST /v1/sets/"+setID+"/restore"] = localapi.ErrorBody{Error: "bad_request", Message: "target: must be an absolute path"}
	e.api.mu.Unlock()
	b := e.browser()
	e.login(b)
	p := b.Submit(b.Get("/sets/"+setID), "run-form", nil)
	if p.Status != 409 || strings.Contains(p.Body, "<h1>Conflict") || !strings.Contains(p.Body, "<h1>Could not do that now") {
		t.Errorf("409 heading: %d", p.Status)
	}
	p = b.Submit(b.Get("/sets/"+setID+"/restore"), "restore-form", url.Values{"target": {"x"}})
	if !strings.Contains(p.Body, "Must be an absolute path") || strings.Contains(p.Body, "target: must") {
		t.Errorf("400 message keeps the field prefix: %d", p.Status)
	}
	if p := b.Get("/no/such/page"); !strings.Contains(p.Body, "<h1>Not found") {
		t.Error("404 heading")
	}
}

// Pages that reload by themselves do so slowly and can be stopped; the
// verification phrase comes first and stays on the page after reloads.
func TestRefreshCanBeStopped(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.api.mu.Lock()
	e.api.status.Partners[0].Connection = localapi.Connecting
	e.api.status.Partners[0].CreatedAt = time.Now().Add(-time.Minute)
	e.api.restoreState = "running"
	e.api.mu.Unlock()
	e.api.editSet(func(s *localapi.Set) { s.Run.State = localapi.RunRunning })
	b := e.browser()
	e.login(b)
	for _, path := range []string{"/friends/" + partnerID, "/invites/" + inviteID, "/sets/" + setID, "/restores/" + jobID} {
		p := b.Get(path)
		n, ok := p.MetaRefresh()
		if !ok || n < 10 {
			t.Errorf("%s: refresh %d %v, want at least 10 s", path, n, ok)
		}
		if p.Attr("refresh-off", "href") != path+"?refresh=0" {
			t.Errorf("%s: no stop link", path)
		}
		off := b.Get(path + "?refresh=0")
		if _, ok := off.MetaRefresh(); ok || off.Status != 200 {
			t.Errorf("%s?refresh=0 still reloads: %d", path, off.Status)
		}
	}
	p := b.Get("/friends/" + partnerID)
	if i, j := strings.Index(p.Body, "verification-phrase"), strings.Index(p.Body, `id="connection"`); i < 0 || i > j {
		t.Error("the verification phrase is not first")
	}
	if !strings.Contains(p.Body, "You paired") {
		t.Error("a recent pairing does not ask to compare the phrase")
	}
}

// A set that does not fit in a friend's space: the friend card says so
// next to the meter, the set page links to the set's edit page, and no
// "507" or "full" wording that suggests asking for more space.
func TestDoesNotFit(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.api.mu.Lock()
	e.api.status.Partners[0].Alerts = []localapi.Alert{{PartnerID: partnerID, Partner: xssName, Condition: "quota_my_data", Since: time.Now(), Message: "does not fit"}}
	e.api.mu.Unlock()
	e.api.editSet(func(s *localapi.Set) {
		s.Destinations[0].Mirror = localapi.MirrorState{State: localapi.MirrorQuotaFull, FilesBehind: 3, BytesBehind: 2e6}
	})
	b := e.browser()
	e.login(b)
	for _, path := range []string{"/", "/friends"} {
		if p := b.Get(path); !strings.Contains(p.Body, "Your data does not fit in this space") {
			t.Errorf("%s: the friend card does not say the data does not fit", path)
		}
	}
	p := b.Get("/sets/" + setID)
	if !strings.Contains(p.Body, "Does not fit in the space they offer you") || !strings.Contains(p.Body, `href="/sets/`+setID+`/edit">Edit the set`) {
		t.Error("the set page does not say the set does not fit, or has no edit link")
	}
}

// The pages agree about what is off-site: the friend page dates the
// friend's report and prefers this box's own copy state over an older
// report; the set page says when the latest backup is not there yet;
// friend cards say why a friend is not connected.
func TestCopyStateAgrees(t *testing.T) {
	e := newEnv(t, envOpts{})
	now := time.Now()
	e.api.mu.Lock()
	pt := &e.api.status.Partners[0]
	pt.Connection = localapi.Disconnected
	pt.LastError = "Could not connect to the friend; bwf keeps trying"
	pt.MyData.FetchedAt = now.Add(-4 * time.Minute)
	pt.MyData.Repositories[1].Missing = true
	pt.TheirData.Repositories = []localapi.RepoStatus{{ID: "default"}}
	e.api.mu.Unlock()
	e.api.editSet(func(s *localapi.Set) {
		s.Run.LastRunAt = now.Add(-2 * time.Minute)
		s.Run.LastSuccessAt = now.Add(-time.Minute)
		s.Destinations[0].Mirror.NewestSnapshotMirroredAt = now.Add(-10 * time.Minute)
		s.Destinations[0].Mirror.LastCompleteAt = now.Add(-5 * time.Minute)
	})
	b := e.browser()
	e.login(b)
	for _, path := range []string{"/", "/friends"} {
		if p := b.Get(path); !strings.Contains(p.Body, "Could not connect to the friend") {
			t.Errorf("%s: the card does not say why the friend is not connected", path)
		}
	}
	p := b.Get("/friends/" + partnerID)
	if !strings.Contains(p.Body, "from their server&#39;s report from") && !strings.Contains(p.Body, "from their server's report from") {
		t.Error("the friend page does not date the friend's report")
	}
	if !strings.Contains(p.Body, "Copied after their last report") || strings.Contains(p.Body, "Not there yet.") {
		t.Error("the friend page says a copied set is not there yet")
	}
	if strings.Contains(p.Body, "Their own restic repository") {
		t.Error("an empty, uninitialised default repository of the friend is shown")
	}
	p = b.Get("/sets/" + setID)
	if !strings.Contains(p.Body, "is not on") || strings.Contains(p.Body, "Last complete copy") {
		t.Error("the set page does not say the latest backup is not on the friend's server yet")
	}
	// A round that completed after the backup: the latest backup is
	// there, although its snapshot was taken before the backup ended.
	e.api.editSet(func(s *localapi.Set) {
		s.Run.LastRunAt = now.Add(-3 * time.Minute)
		s.Run.LastSuccessAt = now.Add(-time.Minute)
		s.Destinations[0].Mirror.NewestSnapshotMirroredAt = now.Add(-2 * time.Minute)
		s.Destinations[0].Mirror.LastCompleteAt = now.Add(-30 * time.Second)
	})
	if p = b.Get("/sets/" + setID); strings.Contains(p.Body, "is not on") {
		t.Error("the set page says a copied backup is not there yet")
	}
	if !strings.Contains(p.Body, ", taken ") {
		t.Error("the snapshot's time is not labelled as when it was taken")
	}
}

// The "copies only grow" note is no warning banner: it is shown once, on
// the set page.
func TestMirrorsGrowIsANote(t *testing.T) {
	e := newEnv(t, envOpts{})
	grow := localapi.Warning{Code: localapi.WarnMirrorsGrow, Message: "GROW-NOTE"}
	e.api.mu.Lock()
	e.api.status.Warnings = append(e.api.status.Warnings, grow)
	e.api.mu.Unlock()
	e.api.editSet(func(s *localapi.Set) { s.Warnings = []localapi.Warning{grow} })
	b := e.browser()
	e.login(b)
	for _, path := range []string{"/", "/sets", "/sets/" + setID, "/settings", "/friends"} {
		if p := b.Get(path); strings.Contains(p.Body, "GROW-NOTE") {
			t.Errorf("%s: the mirrors-grow note is shown as a warning", path)
		}
	}
	// Named: the friend whose bwf cannot delete yet.
	e.api.mu.Lock()
	e.api.status.Partners[0].Hold.There.Supported = false
	e.api.mu.Unlock()
	if note, _ := b.Get("/sets/" + setID).ByID("grow-note"); !strings.Contains(note, "only grow") || !strings.Contains(note, xssName) {
		t.Errorf("the set page's note that copies only grow: %q", note)
	}
	// None when every destination holds deletes.
	e.api.mu.Lock()
	e.api.status.Partners[0].Hold.There.Supported = true
	e.api.mu.Unlock()
	if _, ok := b.Get("/sets/" + setID).ByID("grow-note"); ok {
		t.Error("a grow note while the friend holds deletes")
	}
}

// Restore pages say where the files go, name the source in words, say
// that no progress is shown, and the set page links to restores started
// from the UI.
func TestRestorePagesExplain(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.api.mu.Lock()
	e.api.restoreState = "running"
	e.api.mu.Unlock()
	b := e.browser()
	e.login(b)
	f := b.Get("/sets/" + setID + "/restore")
	if !strings.Contains(f.Body, "goes into it under its own name") {
		t.Error("the restore form does not say where the files go")
	}
	// "Show where the files go": each folder with its destination, which
	// can be changed or cleared.
	pl := b.Submit(f, "restore-form", url.Values{"target": {"/restore/here"}, "action": {"plan"}})
	if e.api.lastRestore.Plan != true || !strings.Contains(pl.Body, `id="restore-folders"`) ||
		!strings.Contains(pl.Body, `value="/restore/here/music"`) {
		t.Fatalf("the plan is not shown: %+v\n%s", e.api.lastRestore, pl.Body)
	}
	// A changed destination is sent as the folder's own; one left as it
	// was follows the target, also when the target changes.
	p := b.Submit(pl, "restore-form", url.Values{"target": {"/restore/new"}, "dest": {"/restore/here/photos", "/mnt/music"}, "action": {"restore"}})
	if got := e.api.lastRestore; got.Plan || got.Target != "/restore/new" || len(got.Destinations) != 1 || got.Destinations["/srv/music"] != "/mnt/music" {
		t.Errorf("restore request %+v", got)
	}
	if !strings.Contains(p.Body, "No progress figures") || !strings.Contains(p.Body, `<table id="restore-folders">`) {
		t.Error("the running restore page does not explain progress or list the folders")
	}
	if strings.Contains(p.Body, "<dd>local</dd>") || !strings.Contains(p.Body, "<dd>this server</dd>") {
		t.Error("the restore page shows the raw source value")
	}
	if s := b.Get("/sets/" + setID); !strings.Contains(s.Body, `href="/restores/`+jobID+`"`) {
		t.Error("the set page does not link to the restore started from it")
	}
}

// "Send a test alert" answers at the top of the page, and without a
// destination it says what to do in the UI, not on the command line.
func TestAlertTestFeedback(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Submit(b.Get("/settings"), "alert-test-form", nil)
	if msg, ok := p.ByID("form-error"); !ok || !strings.Contains(msg, "not delivered") {
		t.Errorf("a failed test alert is not reported at the top: %q", msg)
	}
	e.api.mu.Lock()
	e.api.errs["POST /v1/alerts/test"] = localapi.ErrorBody{Error: "bad_request", Message: "no alert destination is configured; set one with bwf settings --alert-webhook URL"}
	e.api.mu.Unlock()
	p = b.Submit(b.Get("/settings"), "alert-test-form", nil)
	if msg, _ := p.ByID("form-error"); strings.Contains(msg, "bwf settings") || !strings.Contains(msg, "save") {
		t.Errorf("no destination: %q", msg)
	}
}

// A paused set (one brought back from a friend, say) says so on Home and
// on its page, which offers to resume it with one button.
func TestPausedSetResume(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.api.editSet(func(s *localapi.Set) { s.Paused = true; s.Run.State = localapi.RunPaused })
	b := e.browser()
	e.login(b)
	if p := b.Get("/"); !strings.Contains(p.Body, "this set is paused") {
		t.Error("Home does not warn about a paused set")
	}
	p := b.Submit(b.Get("/recovery/remote-sets"), "adopt-form-"+setID, nil)
	if msg, _ := p.ByID("flash"); !strings.Contains(msg, "Resume backups") {
		t.Errorf("adopt flash %q", msg)
	}
	e.api.Calls()
	p = b.Submit(p, "resume-form", nil)
	var body string
	for _, c := range e.api.Calls() {
		if c.Method == "PUT" && c.Path == "/v1/sets/"+setID {
			body = c.Body
		}
	}
	if strings.TrimSpace(body) != `{"paused":false}` {
		t.Errorf("resume sent %q", body)
	}
}

// Unticking every friend asks for confirmation before the set stops
// being copied; afterwards the friend's older copy is still offered for
// snapshots and restores.
func TestLocalOnlyConfirmAndFormerCopies(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	e.api.Calls()
	p := b.Submit(b.Get("/sets/"+setID+"/edit"), "set-form", url.Values{"all_friends": nil, "dest": nil})
	for _, c := range e.api.Calls() {
		if c.Method == "PUT" {
			t.Fatal("the set was saved without confirming local-only")
		}
	}
	if p.Status != 409 || p.Forms()["set-form"].Fields == nil {
		t.Fatalf("no confirmation asked: %d", p.Status)
	}
	p = b.Submit(p, "set-form", url.Values{"all_friends": nil, "dest": nil, "confirm_local_only": {"1"}})
	if !strings.HasSuffix(p.URL, "/sets/"+setID) {
		t.Fatalf("confirmed local-only edit: %d %s", p.Status, p.URL)
	}
	// The friend no longer is a destination but still lists the set.
	e.api.editSet(func(s *localapi.Set) { s.AllFriends = false; s.Destinations = []localapi.SetDestination{} })
	p = b.Get("/sets/" + setID)
	if !strings.Contains(p.Body, "An older copy is still on") || !strings.Contains(p.Body, "/restore?from="+partnerID) {
		t.Error("the set page does not offer the older copy")
	}
	f := b.Get("/sets/" + setID + "/restore")
	if !strings.Contains(f.Body, `<option value="`+partnerID+`"`) {
		t.Error("the restore form does not offer the friend that still holds a copy")
	}
	// A friend whose report lists only other repositories holds no copy.
	e.api.mu.Lock()
	pt := &e.api.status.Partners[0]
	var others []localapi.RepoStatus
	for _, r := range pt.MyData.Repositories {
		if r.ID != setID {
			others = append(others, r)
		}
	}
	pt.MyData.Repositories = others
	e.api.mu.Unlock()
	if p := b.Get("/sets/" + setID); strings.Contains(p.Body, "An older copy is still on") {
		t.Error("a friend without the set's repository is offered as holding a copy")
	}
}

// On a phone the recovery sheet stays a table, and each row's check word
// is labelled for screen readers.
func TestSheetCheckWordLabelled(t *testing.T) {
	css := mustRead(t, "static/style.css")
	narrow := css[strings.Index(css, "@media (max-width: 40rem)"):]
	narrow = narrow[:strings.Index(narrow, "@media print")]
	if !strings.Contains(narrow, "table.words { display: table") || !strings.Contains(narrow, "table.words th, table.words td { display: table-cell") {
		t.Error("the sheet's table turns into blocks on a narrow screen")
	}
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Submit(b.Get("/recovery"), "sheet-form", url.Values{"password": {testPassword}})
	if strings.Count(p.Body, `<span class="vh">check word: </span>`) != 8 {
		t.Error("the rows' check words are not labelled")
	}
}

// A restore from a friend names the friend (the job's From is the name).
func TestRestoreFromFriendNamed(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.api.mu.Lock()
	e.api.restoreFrom = "Bob"
	e.api.mu.Unlock()
	b := e.browser()
	e.login(b)
	if p := b.Get("/restores/" + jobID); !strings.Contains(p.Body, "<dd>Bob</dd>") {
		t.Error("the restore page does not name the friend")
	}
}

// latestThere: the friend holds the latest backup when its newest
// snapshot was taken after the last (successful) run started.
func TestLatestThere(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	for _, c := range []struct {
		name                 string
		runAt, success       time.Time
		newest               string
		newestAt, completeAt time.Time
		want                 bool
	}{
		{"never backed up", time.Time{}, time.Time{}, "", time.Time{}, time.Time{}, true},
		{"nothing copied", at(0), at(2), "", time.Time{}, time.Time{}, false},
		{"nothing copied, after a failure", at(10), at(2), "", time.Time{}, at(3), false},
		{"latest copied", at(0), at(2), "s", at(0).Add(time.Second), at(3), true},
		// A round that listed the repository before the new snapshot
		// and completed after the backup: still the older snapshot.
		{"overlapping round", at(0), at(2), "s", at(-60), at(3), false},
		{"older snapshot, no round since", at(0), at(2), "s", at(-60), at(1), false},
		// The last run failed: a round completed after the success.
		{"after a failure, round since", at(10), at(2), "s", at(0), at(3), true},
		{"after a failure, no round since", at(10), at(2), "s", at(0), at(1), false},
	} {
		run := localapi.SetRun{LastRunAt: c.runAt, LastSuccessAt: c.success}
		m := localapi.MirrorState{NewestSnapshotMirrored: c.newest, NewestSnapshotMirroredAt: c.newestAt, LastCompleteAt: c.completeAt}
		if got := latestThere(run, m); got != c.want {
			t.Errorf("%s: latestThere = %v, want %v", c.name, got, c.want)
		}
	}
}
