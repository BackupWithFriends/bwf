package e2e

import (
	"fmt"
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

// assertNoSheetWords fails when any page holds three consecutive key
// words of a sheet in order, joined by anything but letters (spaces,
// dashes, commas, quotes), in its visible text or anywhere in its HTML
// (attributes included). The sheet's words come from the same 256-word
// list as verification phrases, so a single word, or two, may appear by
// chance; three in sheet order do so with odds of 1 in 16 million.
func assertNoSheetWords(t *testing.T, what string, pages map[string]*wpage, words map[int]string) {
	t.Helper()
	res := sheetWordPatterns(words)
	for u, p := range pages {
		if pos := sheetWordLeak(res, p.Body, p.visibleText()); pos > 0 {
			t.Errorf("%s %s holds key words %d to %d of the recovery sheet (%q...)", what, u, pos, pos+2, words[pos])
		}
	}
}

// sheetWordPatterns are the patterns of assertNoSheetWords: for each key
// position 1..30, that word and the next two, in order.
func sheetWordPatterns(words map[int]string) []*regexp.Regexp {
	var res []*regexp.Regexp
	for pos := 1; pos+2 <= 32; pos++ {
		res = append(res, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(words[pos])+`[^a-z]{1,12}`+
			regexp.QuoteMeta(words[pos+1])+`[^a-z]{1,12}`+regexp.QuoteMeta(words[pos+2])+`\b`))
	}
	return res
}

// sheetWordLeak returns the first key position whose pattern matches one
// of the texts, or 0.
func sheetWordLeak(res []*regexp.Regexp, texts ...string) int {
	for i, re := range res {
		for _, txt := range texts {
			if re.MatchString(txt) {
				return i + 1
			}
		}
	}
	return 0
}

// TestSheetWordLeakPatterns: the leak check sees rows joined by spaces,
// dashes or commas and words in attributes, and not unrelated text.
func TestSheetWordLeakPatterns(t *testing.T) {
	t.Parallel()
	words := map[int]string{}
	for pos := 1; pos <= 32; pos++ {
		words[pos] = fmt.Sprintf("w%cx", 'a'+rune(pos))
	}
	res := sheetWordPatterns(words)
	for _, leak := range []string{
		"<p>wcx wdx wex wfx</p>", "<p>wcx-wdx-wex</p>", `<div data-k="wcx wdx wex wfx">`, "wjx, wkx, wlx",
		"<td>wcx</td><td>wdx</td>",
	} {
		got := sheetWordLeak(res, leak)
		if leak == "<td>wcx</td><td>wdx</td>" {
			if got != 0 {
				t.Errorf("two words in separate cells matched: %q", leak)
			}
			continue
		}
		if got == 0 {
			t.Errorf("leak not seen: %q", leak)
		}
	}
	if got := sheetWordLeak(res, "wcx wex wdx", "wcxwdxwex"); got != 0 {
		t.Errorf("out of order or joined words matched at %d", got)
	}
}
