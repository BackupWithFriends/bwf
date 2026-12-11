package e2e

import (
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

var (
	friendLinkRe  = regexp.MustCompile(`^/friends/([0-9a-f]{32})$`)
	setLinkRe     = regexp.MustCompile(`^/sets/([0-9a-f]{32})$`)
	inviteLinkRe  = regexp.MustCompile(`^/invites/([0-9a-f]{32})$`)
	restoreLinkRe = regexp.MustCompile(`/restores/([0-9a-f]{32})$`)
)

// TestWebUIDoneWhen is the M6 acceptance (plan §17 M6, contracts §20.15):
// two boxes, each set up through the browser alone (setup token from the
// log, password, wizard with the recovery sheet confirmed by typing words
// read from the sheet page), paired through the Invite and Accept pages,
// a set run through the UI, its copy reaching the friend, and a restore
// from the friend's copy through the UI equal to the source. The test
// makes no local API call except reading GET /v1/web and the setup token.
//
// It also checks, over everything the two browsers saw, that no secret
// appears in a page other than the sheet, in a URL or in the logs, and
// that every page works without JavaScript (the browser lints each one).
func TestWebUIDoneWhen(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startWebBox("alice", 2, true)
	b := w.startWebBox("bob", 3, true)
	srcA := uiSetFolder(t, 61)
	srcB := uiSetFolder(t, 62)

	// --- First run of both boxes, through the browser only.
	type side struct {
		box   *box
		br    *wbrowser
		token string
		words map[int]string
		land  *wpage
	}
	sides := []*side{{box: a}, {box: b}}
	for i, s := range sides {
		s.br, s.token = w.uiSetup(s.box)
		src := []string{srcA, srcB}[i]

		// S2: before the wizard is done, other pages still work (banner),
		// and "/" leads into the wizard.
		if p := s.br.get("/sets"); p.Status != 200 {
			t.Errorf("%s: /sets during the wizard: %d", s.box.name, p.Status)
		}
		p := s.br.get("/")
		if !strings.HasSuffix(p.URL, "/welcome/name") {
			t.Fatalf("%s: GET / in S2 ended at %s, want /welcome/name", s.box.name, p.URL)
		}
		p = w.uiWizardName(s.br, p, s.box.name+"-home")
		p = w.uiWizardFolders(p, "Photos-"+s.box.name, src)
		s.words, p = w.uiWizardSheet(p)
		if !strings.HasSuffix(p.URL, "/welcome/friend") {
			t.Fatalf("%s: after confirming the sheet the wizard is at %s, want /welcome/friend", s.box.name, p.URL)
		}
		for _, id := range []string{"invite-form", "accept-form", "finish-form"} {
			p.formOf(id)
		}
		s.land = p
		// The CLI-visible facts the wizard produced (read-only checks).
		if st := s.box.status(); !st.Recovery.Confirmed || len(st.Sets) != 1 || st.Box.DisplayName != s.box.name+"-home" {
			t.Errorf("%s: after the wizard: confirmed=%v sets=%d name=%q", s.box.name, st.Recovery.Confirmed, len(st.Sets), st.Box.DisplayName)
		}
	}
	brA, brB := sides[0].br, sides[1].br

	// --- Pairing through Invite / Accept.
	inv := sides[0].land.submit("invite-form", url.Values{"quota": {"2G"}})
	if inv.Status != 200 {
		t.Fatalf("invite: %d %s", inv.Status, inv.notice())
	}
	invite, ok := inv.textOf("invite-string")
	if !ok || invite == "" {
		t.Fatalf("invite page has no #invite-string")
	}
	if !strings.Contains(inv.Header.Get("Cache-Control"), "no-store") || inv.location() != "" {
		t.Errorf("invite answer must be a no-store 200, got cache %q location %q", inv.Header.Get("Cache-Control"), inv.location())
	}
	if _, ok := inv.textOf("invite-expires"); !ok {
		t.Errorf("invite page has no #invite-expires")
	}
	inviteID := inv.linkMatching(inviteLinkRe)[1]

	start := time.Now()
	acc := sides[1].land.submit("accept-form", url.Values{"invite": {invite}, "quota": {"2G"}})
	if acc.Status != 200 {
		t.Fatalf("accept: %d %s", acc.Status, acc.notice())
	}
	fm := friendLinkRe.FindStringSubmatch(strings.TrimPrefix(acc.URL, brB.base))
	if fm == nil {
		t.Fatalf("accept did not lead to the friend page: %s", acc.URL)
	}
	friendOfB := acc
	if st := friendOfB.attrOf("connection", "data-state"); st == "" {
		t.Fatalf("friend page has no #connection[data-state]")
	} else if st == "connecting" {
		if n, ok := friendOfB.metaRefresh(); !ok || n <= 0 {
			t.Errorf("friend page is connecting but has no meta refresh (no-JS auto-refresh)")
		}
	}
	friendOfB = brB.until(friendOfB, 90*time.Second, "B's connection to A", func(p *wpage) bool {
		return p.attrOf("connection", "data-state") == "connected"
	})

	invPage := brA.until(brA.get("/invites/"+inviteID), 60*time.Second, "A's invite paired", func(p *wpage) bool {
		return p.attrOf("invite-state", "data-state") == "paired"
	})
	friendsA := brA.get("/friends")
	friendOfA := brA.get("/friends/" + friendsA.linkMatching(friendLinkRe)[1])
	friendOfA = brA.until(friendOfA, 90*time.Second, "A's connection to B", func(p *wpage) bool {
		return p.attrOf("connection", "data-state") == "connected"
	})
	t.Logf("paired and connected in %v (invite page %s)", time.Since(start).Round(time.Millisecond), invPage.attrOf("invite-state", "data-state"))

	pa, _ := friendOfA.textOf("verification-phrase")
	pb, _ := friendOfB.textOf("verification-phrase")
	if pa == "" || strings.Join(strings.Fields(pa), " ") != strings.Join(strings.Fields(pb), " ") {
		t.Errorf("verification phrases differ or are missing: A %q, B %q", pa, pb)
	}
	if n := len(strings.Fields(pa)); n != 6 {
		t.Errorf("verification phrase has %d words, want 6: %q", n, pa)
	}

	// The wizard is done on both boxes (wizard=1 forms): "/" is the dashboard.
	for _, s := range sides {
		d := s.br.get("/")
		if d.Status != 200 || strings.Contains(d.URL, "/welcome") {
			t.Errorf("%s: dashboard after pairing: %s (%d)", s.box.name, d.URL, d.Status)
			continue
		}
		other := map[string]string{"alice": "bob-home", "bob": "alice-home"}[s.box.name]
		if txt := d.visibleText(); !strings.Contains(txt, other) {
			t.Errorf("%s: dashboard does not show the friend %q", s.box.name, other)
		}
		if txt := d.visibleText(); !strings.Contains(txt, "Photos-"+s.box.name) {
			t.Errorf("%s: dashboard does not show the set", s.box.name)
		}
	}

	// --- A's set: edit through the form, run, watch the mirror reach B.
	setsA := brA.get("/sets")
	setID := setsA.linkMatching(setLinkRe)[1]
	setPage := brA.get("/sets/" + setID)
	if setPage.Status != 200 {
		t.Fatalf("set page: %d", setPage.Status)
	}
	bPairingOnA := friendLinkRe.FindStringSubmatch("/friends/" + friendsA.linkMatching(friendLinkRe)[1])[1]
	if got := setPage.all("data-mirror-partner", bPairingOnA); len(got) != 1 {
		t.Fatalf("set page has %d [data-mirror-partner=%s] elements, want 1 (all_friends set, friend added later)", len(got), bPairingOnA)
	}
	edit := brA.get("/sets/" + setID + "/edit")
	edited := edit.submit("set-form", url.Values{"label": {"Family photos"}})
	if edited.Status != 200 || !strings.Contains(edited.visibleText(), "Family photos") {
		t.Fatalf("edit set: %d %s", edited.Status, edited.notice())
	}
	if len(edited.all("data-mirror-partner", bPairingOnA)) != 1 {
		t.Errorf("after editing the label the set lost its destination (edit must send every field, §20.9)")
	}
	// The wizard's folders step started the first backup; "Back up now"
	// is offered once no backup of the set is running.
	edited = brA.until(edited, 3*time.Minute, "the first backup to end", func(p *wpage) bool {
		return p.forms()["run-form"] != nil
	})
	run := edited.submit("run-form", nil)
	if run.Status != 200 && run.Status != 409 {
		t.Fatalf("run now: %d %s", run.Status, run.notice())
	}

	snapsLocal := func() (newest string, ids []string) {
		p := brA.get("/sets/" + setID + "/snapshots?from=local")
		var best time.Time
		for _, n := range p.find(func(n *html.Node) bool { return nhas(n, "data-snapshot") }) {
			id := nattr(n, "data-snapshot")
			ids = append(ids, id)
			ts := time.Time{}
			walkNodes(n, func(c *html.Node) {
				if c.Type == html.ElementNode && c.Data == "time" && ts.IsZero() {
					ts, _ = time.Parse(time.RFC3339, nattr(c, "datetime"))
				}
			})
			if newest == "" || ts.After(best) {
				newest, best = id, ts
			}
		}
		return
	}
	var newest string
	setPage = brA.until(brA.get("/sets/"+setID), 3*time.Minute, "the backup to finish and the mirror to reach B", func(p *wpage) bool {
		if p.attrOf("run-state", "data-state") != "idle" {
			return false
		}
		if _, ok := p.textOf("last-success"); !ok {
			return false
		}
		d := p.all("data-mirror-partner", bPairingOnA)
		if len(d) != 1 {
			return false
		}
		newest, _ = snapsLocal()
		return newest != "" && d[0].Attrs["data-newest-snapshot"] == newest && d[0].Attrs["data-state"] == "idle"
	})
	t.Logf("mirror at B holds snapshot %s", newest[:8])

	// While a state is not final the page must say how to follow it.
	// (Checked on the dashboard of A, which lists the same set.)
	if d := brA.get("/"); !strings.Contains(d.visibleText(), "Family photos") {
		t.Errorf("A's dashboard does not show the edited set")
	}

	// --- Restore from B's copy through the UI.
	snapsB := brA.get("/sets/" + setID + "/snapshots?from=" + bPairingOnA)
	if snapsB.Status != 200 {
		t.Fatalf("snapshots from the friend: %d %s", snapsB.Status, snapsB.notice())
	}
	if len(snapsB.all("data-snapshot", newest)) != 1 {
		t.Errorf("B's copy does not list the mirrored snapshot %s (rows: %v)", newest, snapsB.all("data-snapshot", ""))
	}
	target := filepath.Join(t.TempDir(), "restored")
	rf := brA.get("/sets/" + setID + "/restore?from=" + bPairingOnA + "&snapshot=latest")
	if rf.Status != 200 {
		t.Fatalf("restore form: %d", rf.Status)
	}
	job := rf.submit("restore-form", url.Values{"from": {bPairingOnA}, "snapshot": {"latest"}, "target": {target}})
	if job.Status != 200 || !restoreLinkRe.MatchString(job.URL) {
		t.Fatalf("restore did not lead to a job page: %s (%d) %s", job.URL, job.Status, job.notice())
	}
	if st := job.attrOf("restore-state", "data-state"); st == "running" {
		if n, ok := job.metaRefresh(); !ok || n <= 0 {
			t.Errorf("a running restore page has no meta refresh")
		}
	}
	job = brA.until(job, 3*time.Minute, "the restore to finish", func(p *wpage) bool {
		s := p.attrOf("restore-state", "data-state")
		if s == "failed" {
			t.Fatalf("restore failed: %s", p.visibleText())
		}
		return s == "done"
	})
	compareTrees(t, srcA, filepath.Join(target, filepath.Base(srcA)))

	// --- Secrets: nothing but the sheet page shows them, no URL has them,
	// the logs have none (the setup token exactly once per box).
	setAlertSecrets(t, brA)
	pages := crawl(t, []*wbrowser{brA, brB})
	secrets := map[string]string{
		"admin password": webTestPassword,
		"invite string":  invite,
	}
	for _, s := range sides {
		secrets[s.box.name+" setup token"] = s.token
		secrets[s.box.name+" session cookie"] = s.br.cookie()
	}
	for name, sec := range secrets {
		if sec == "" {
			t.Errorf("empty secret %s", name)
			continue
		}
		for u, p := range pages {
			if strings.Contains(p.Body, sec) {
				t.Errorf("%s appears in %s", name, u)
			}
		}
		for _, br := range []*wbrowser{brA, brB} {
			for _, u := range br.seen {
				if strings.Contains(u, sec) {
					t.Errorf("%s appears in a requested URL %q", name, u)
				}
			}
		}
	}
	for _, s := range sides {
		assertNoSheetWords(t, "page", pages, s.words)
		for _, u := range s.br.seen {
			for pos, word := range s.words {
				if pos%8 == 1 && strings.Contains(u, word+"+"+s.words[pos+1]) {
					t.Errorf("sheet words in a URL: %s", u)
				}
			}
		}
	}
	logs := w.logs.String()
	for name, sec := range secrets {
		n := strings.Count(logs, sec)
		want := 0
		if strings.HasSuffix(name, "setup token") {
			want = 1
		}
		if n != want {
			t.Errorf("%s appears %d times in the logs, want %d", name, n, want)
		}
	}
	for _, s := range sides {
		var seq []string
		for pos := 1; pos <= 32; pos++ {
			seq = append(seq, s.words[pos])
		}
		for i := 0; i+3 <= len(seq); i += 4 {
			if strings.Contains(logs, strings.Join(seq[i:i+4], " ")) || strings.Contains(logs, strings.Join(seq[i:i+4], ",")) {
				t.Errorf("%s: sheet words in the logs (%s ...)", s.box.name, seq[i])
			}
		}
	}
	for _, sec := range []string{alertWebhookSecret, alertSMTPSecret} {
		for u, p := range pages {
			if strings.Contains(p.Body, sec) {
				t.Errorf("alert secret appears in %s", u)
			}
		}
		if strings.Contains(logs, sec) {
			t.Errorf("alert secret appears in the logs")
		}
		for _, u := range brA.seen {
			if strings.Contains(u, sec) {
				t.Errorf("alert secret in a URL: %s", u)
			}
		}
	}
}
