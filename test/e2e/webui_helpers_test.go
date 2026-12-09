package e2e

// Helpers for the M6 web UI end-to-end tests (contracts §20.15): starting
// boxes that serve the UI, reading the setup token from the log as a user
// would, and the first-run wizard driven through wbrowser.
//
// Apart from the per-box set-up the harness always does (rendezvous,
// forwarder bind address, manual endpoint), the UI tests make local API
// calls only to read GET /v1/web (address and fingerprint) and
// POST /v1/web/setup-token (the cross-check with the log).

import (
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

const webTestPassword = "correct horse battery staple 1"

var (
	hex32Re     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	tokenRe     = regexp.MustCompile(`^[a-z2-7]{4}(-[a-z2-7]{4}){7}$`)
	setupTokKV  = regexp.MustCompile(`setup_token=([^ \n]+)`)
	wordLabelRe = regexp.MustCompile(`Word (\d+)`)
)

// startWebBox starts a box that serves the web UI on a free loopback
// port. withRestic gives it restic (and a forwarder on w.loopbackAddr(n)),
// as startS2Box does.
func (w *world) startWebBox(name string, n int, withRestic bool) *box {
	w.t.Helper()
	var bin string
	if withRestic {
		bin = s2Restic(w.t)
	}
	b := w.startBox(name, func(c *daemon.Config) {
		tm := fastHealthTiming(w.t)
		tuneS2Timing(w.t, &tm)
		c.Timing = &tm
		if withRestic {
			c.ResticPath = bin
		}
		c.WebUI = true
		c.WebAddr = "127.0.0.1:0"
	})
	if withRestic {
		b.putSettings(map[string]any{"forwarder_bind": w.loopbackAddr(n)})
	}
	b.setManualEndpoint()
	return b
}

// webInfo waits until the UI listens and returns its base URL and the
// certificate fingerprint from GET /v1/web ("" over plain HTTP, a
// device's pages on loopback, contracts §25.1).
func (b *box) webInfo() (base, fp string) {
	b.w.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		code, m := b.call(http.MethodGet, "/v1/web", nil)
		if code == 200 {
			if addrs, _ := m["addresses"].([]any); len(addrs) > 0 {
				if a, _ := addrs[0].(string); a != "" {
					fp, _ := m["cert_sha256"].(string)
					if scheme, _ := m["scheme"].(string); scheme == "http" {
						if fp != "" {
							b.w.t.Fatalf("%s: plain HTTP with a cert_sha256: %v", b.name, m)
						}
						return "http://" + a, ""
					}
					if fp == "" {
						b.w.t.Fatalf("%s: /v1/web has no cert_sha256: %v", b.name, m)
					}
					return "https://" + a, fp
				}
			}
		}
		if time.Now().After(deadline) {
			b.w.t.Fatalf("%s: the web UI does not listen: %d %v", b.name, code, m)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// browser returns a new browser for the box's UI.
func (b *box) browser() *wbrowser {
	b.w.t.Helper()
	base, fp := b.webInfo()
	return newWBrowser(b.w.t, base, fp)
}

// logSetupToken reads the one-time setup token from this box's log line,
// as a user reads it from the log (§20.7).
func (w *world) logSetupToken(b *box) string {
	w.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, line := range strings.Split(w.logs.String(), "\n") {
			if strings.Contains(line, "box="+b.name+" ") && strings.Contains(line, "setup_token=") {
				if m := setupTokKV.FindStringSubmatch(line); m != nil {
					tok := strings.Trim(m[1], `"`)
					if !tokenRe.MatchString(tok) {
						w.t.Fatalf("%s: setup token %q is not 8 groups of 4 base32 characters", b.name, tok)
					}
					return tok
				}
			}
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("%s: no setup token line in the log", b.name)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// uiSetup does the first-run sign-up through the browser: reads the token
// from the log, checks it equals `bwf web token` (POST /v1/web/setup-token),
// opens the UI root (which must lead to the setup page) and sets the
// password. It returns the signed-in browser, on the wizard's first page.
func (w *world) uiSetup(b *box) (*wbrowser, string) {
	w.t.Helper()
	tok := w.logSetupToken(b)
	if _, m := b.call(http.MethodPost, "/v1/web/setup-token", struct{}{}); m["token"] != tok {
		w.t.Fatalf("%s: setup-token over the socket %v differs from the log's %q", b.name, m["token"], tok)
	}
	br := b.browser()
	p := br.get("/")
	if !strings.HasSuffix(p.URL, "/setup") || p.Status != 200 {
		w.t.Fatalf("%s: GET / before a password ended at %s (%d), want /setup", b.name, p.URL, p.Status)
	}
	p = p.submit("setup-form", url.Values{"token": {tok}, "password": {webTestPassword}, "password2": {webTestPassword}})
	if p.Status != 200 || !strings.Contains(p.URL, "/welcome") {
		w.t.Fatalf("%s: setup ended at %s (%d) %s", b.name, p.URL, p.Status, p.notice())
	}
	if br.cookie() == "" {
		w.t.Fatalf("%s: no session cookie after setup", b.name)
	}
	return br, tok
}

// uiWizardName is W1.
func (w *world) uiWizardName(br *wbrowser, p *wpage, name string) *wpage {
	w.t.Helper()
	if !strings.HasSuffix(p.URL, "/welcome/name") {
		w.t.Fatalf("wizard should start at /welcome/name, is at %s", p.URL)
	}
	f := p.formOf("name-form")
	field := f.textName()
	if field == "" {
		w.t.Fatalf("name-form has no text field: %+v", f.fields)
	}
	return p.submit("name-form", url.Values{field: {name}})
}

// uiWizardFolders is W2 with one folder, copied to every friend: the
// "every friend" box is not ticked by default (contracts §26.2.2), so it
// is ticked here explicitly, as a person who wants that does.
func (w *world) uiWizardFolders(p *wpage, label, src string) *wpage {
	w.t.Helper()
	if !strings.HasSuffix(p.URL, "/welcome/folders") {
		w.t.Fatalf("expected /welcome/folders, at %s", p.URL)
	}
	f := p.formOf("folders-form")
	if fl := f.field("all_friends"); fl == nil || fl.checked {
		w.t.Errorf("all_friends should be offered and not checked by default in the wizard (§26.2.2): %+v", fl)
	}
	return p.submit("folders-form", url.Values{"label": {label}, "sources": {src}, "all_friends": {"1"}})
}

// sheetWords reads the key words of a sheet page: position (1..32) -> word.
func sheetWords(t *testing.T, p *wpage) map[int]string {
	t.Helper()
	if p.Status != 200 || p.byID("sheet") == nil {
		t.Fatalf("not a sheet page: %s (%d) %s", p.URL, p.Status, p.notice())
	}
	words := map[int]string{}
	for _, e := range p.all("data-key-pos", "") {
		pos, err := strconv.Atoi(e.Attrs["data-key-pos"])
		if err != nil || e.Text == "" {
			t.Fatalf("bad key word element %+v", e)
		}
		words[pos] = e.Text
	}
	if len(words) != 32 {
		t.Fatalf("sheet shows %d key words, want 32", len(words))
	}
	return words
}

// uiWizardSheet is W3: show the sheet, read it, confirm it by typing the
// four requested words from what the page shows. It returns the key words
// and the page the wizard lands on.
func (w *world) uiWizardSheet(p *wpage) (map[int]string, *wpage) {
	w.t.Helper()
	if !strings.HasSuffix(p.URL, "/welcome/sheet") {
		w.t.Fatalf("expected /welcome/sheet, at %s", p.URL)
	}
	sheet := p.submit("sheet-form", nil) // the session is fresh: no password field (§20.6)
	words := sheetWords(w.t, sheet)
	if !strings.Contains(sheet.Header.Get("Cache-Control"), "no-store") {
		w.t.Errorf("the sheet page is not no-store: %q", sheet.Header.Get("Cache-Control"))
	}
	if sheet.location() != "" {
		w.t.Errorf("the sheet answer redirects to %s", sheet.location())
	}
	ch := sheet.submit("challenge-form", nil)
	if ch.Status != 200 {
		w.t.Fatalf("challenge: %d %s", ch.Status, ch.notice())
	}
	cf := ch.formOf("confirm-form")
	vals := url.Values{}
	for i := 1; i <= 4; i++ {
		name := "word" + strconv.Itoa(i)
		fl := cf.field(name)
		if fl == nil {
			w.t.Fatalf("confirm-form has no %s", name)
		}
		if fl.value != "" {
			w.t.Errorf("confirm input %s is pre-filled", name)
		}
		m := wordLabelRe.FindStringSubmatch(ch.labelFor(fl.id))
		if m == nil {
			w.t.Fatalf("label of %s is %q, want \"Word N (row .., word ..)\"", name, ch.labelFor(fl.id))
		}
		pos, _ := strconv.Atoi(m[1])
		word, ok := words[pos]
		if !ok {
			w.t.Fatalf("asked for key word %d, which the sheet does not have", pos)
		}
		vals.Set(name, word)
	}
	// A wrong word first: refused with positions, never the words, and the
	// same challenge stays open (§20.8).
	bad := url.Values{}
	for k := range vals {
		bad.Set(k, "zzzz")
	}
	wrong := ch.submit("confirm-form", bad)
	if wrong.Status != 422 && wrong.Status != 200 {
		w.t.Errorf("wrong confirmation: status %d", wrong.Status)
	}
	if wrong.formOf("confirm-form") == nil || strings.Contains(wrong.Body, words[1]+" "+words[2]+" "+words[3]) {
		w.t.Errorf("wrong confirmation page is unexpected")
	}
	next := wrong.submit("confirm-form", vals)
	if next.Status != 200 {
		w.t.Fatalf("confirm: %d %s", next.Status, next.notice())
	}
	return words, next
}

// uiSetFolder makes a directory of random files for a box's set.
func uiSetFolder(t *testing.T, seed int64) string {
	t.Helper()
	dir := t.TempDir()
	genTree(t, dir, 3<<20, seed)
	return dir
}

// resticDir is the directory of the restic binary, for PATH.
func resticDir(t *testing.T) string {
	t.Helper()
	bin, err := filepath.Abs(findRestic(t))
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(bin)
}

// runShell runs script with sh -ec in dir with a clean environment.
func runShell(t *testing.T, home, script string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", "-ec", script)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PATH=" + resticDir(t) + string(os.PathListSeparator) + "/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var _ = hex32Re
