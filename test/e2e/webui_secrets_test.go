package e2e

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// Secrets the tests plant so that a leak is searchable.
const (
	alertWebhookSecret = "WEBHOOKSECRETq7Zk2x9"
	alertSMTPSecret    = "SMTPSECRETpw8Ld3m5"
)

// setAlertSecrets saves a webhook URL and an SMTP password through the
// Settings page (write-only fields, §20.9).
func setAlertSecrets(t *testing.T, br *wbrowser) {
	t.Helper()
	p := br.get("/settings")
	if p.Status != 200 {
		t.Fatalf("settings: %d", p.Status)
	}
	f := p.formOf("alerts-form")
	for _, n := range []string{"webhook_url", "smtp_password"} {
		if fl := f.field(n); fl == nil || fl.value != "" {
			t.Fatalf("alerts-form field %s must exist and be empty (write-only), is %+v", n, fl)
		}
	}
	res := p.submit("alerts-form", url.Values{
		"webhook_url":   {"https://hooks.example.test/services/" + alertWebhookSecret},
		"smtp_host":     {"smtp.example.test"},
		"smtp_port":     {"587"},
		"smtp_username": {"bwf"},
		"smtp_password": {alertSMTPSecret},
		"smtp_from":     {"bwf@example.test"},
		"smtp_to":       {"me@example.test"},
	})
	if res.Status != 200 || !strings.HasSuffix(res.URL, "/settings") || res.byID("form-error") != nil {
		t.Fatalf("saving alert settings: %s (%d) %s", res.URL, res.Status, res.notice())
	}
	for _, sec := range []string{alertWebhookSecret, alertSMTPSecret} {
		if strings.Contains(res.Body, sec) {
			t.Errorf("the Settings page shows the alert secret after saving")
		}
	}
	// Saving again with the secret fields empty must keep them (nil pointer
	// in the API call) and must not show them.
	again := res.submit("alerts-form", nil)
	if again.Status != 200 || again.byID("form-error") != nil {
		t.Errorf("re-saving alert settings with empty secret fields: %d %s", again.Status, again.notice())
	}
}

var crawlSkip = regexp.MustCompile(`^/(static/|logout)`)

// crawl follows every link on every page it reaches (GET only, the same
// host), starting from the main pages, for each browser. Pages are keyed
// "<base><path>". Diagnostics can take 15 s.
func crawl(t *testing.T, brs []*wbrowser) map[string]*wpage {
	t.Helper()
	seeds := []string{"/", "/friends", "/sets", "/sets/new", "/invite", "/accept", "/recovery", "/recovery/import",
		"/recovery/remote-sets", "/settings", "/diagnostics", "/login"}
	out := map[string]*wpage{}
	for _, br := range brs {
		queue := append([]string(nil), seeds...)
		done := map[string]bool{}
		for len(queue) > 0 && len(done) < 80 {
			path := queue[0]
			queue = queue[1:]
			if done[path] {
				continue
			}
			done[path] = true
			p := br.get(path)
			out[br.base+path] = p
			if p.Status >= 500 {
				t.Errorf("GET %s: status %d", path, p.Status)
			}
			for _, h := range p.links() {
				if strings.HasPrefix(h, "/") && !strings.HasPrefix(h, "//") && !crawlSkip.MatchString(h) {
					queue = append(queue, h)
				}
			}
		}
	}
	return out
}

// assertNoSheetWords fails when any page shows four consecutive key words
// of a sheet (a row), the way the sheet page does.
func assertNoSheetWords(t *testing.T, what string, pages map[string]*wpage, words map[int]string) {
	t.Helper()
	for u, p := range pages {
		txt := p.visibleText()
		for pos := 1; pos+3 <= 32; pos += 4 {
			row := words[pos] + " " + words[pos+1] + " " + words[pos+2] + " " + words[pos+3]
			if strings.Contains(txt, row) {
				t.Errorf("%s %s shows a row of the recovery sheet (%q...)", what, u, words[pos])
			}
		}
	}
}
