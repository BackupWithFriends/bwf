package packaging

// The website in deploy/site and its nginx config (contracts §34): no
// third-party anything, and the invite page's script never sends the
// invite anywhere.

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// sitePages are the site's HTML files, relative to the repository.
func sitePages(t *testing.T) map[string]string {
	t.Helper()
	pages := map[string]string{}
	dir := filepath.Join(root, "deploy", "site")
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".html") {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			pages[rel] = string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return pages
}

var (
	tagRe      = regexp.MustCompile(`(?is)<(script|link|img|iframe|object|embed|source|audio|video)\b[^>]*>`)
	urlAttrRe  = regexp.MustCompile(`(?is)\b(src|href|srcset|data)\s*=\s*["']([^"']*)["']`)
	inlineJSRe = regexp.MustCompile(`(?is)<script\b[^>]*>\s*[^<\s]`)
	onAttrRe   = regexp.MustCompile(`(?is)<[a-z][^>]*\son[a-z]+\s*=`)
)

func TestSiteNoExternalResources(t *testing.T) {
	pages := sitePages(t)
	if _, ok := pages[filepath.Join("deploy", "site", "i", "index.html")]; !ok {
		t.Fatal("deploy/site/i/index.html is missing")
	}
	if _, err := os.Stat(filepath.Join(root, "deploy", "site", "i", "invite.js")); err != nil {
		t.Fatal(err)
	}
	for name, body := range pages {
		for _, tag := range tagRe.FindAllString(body, -1) {
			for _, m := range urlAttrRe.FindAllStringSubmatch(tag, -1) {
				u := m[2]
				local := strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//")
				if !local && !strings.HasPrefix(u, "data:") {
					t.Errorf("%s: %s loads %q (only files of this site)", name, tag, u)
				}
			}
		}
		if inlineJSRe.MatchString(body) {
			t.Errorf("%s: inline script", name)
		}
		if loc := onAttrRe.FindString(body); loc != "" {
			t.Errorf("%s: event handler attribute in %q", name, loc)
		}
		if strings.Contains(body, "<style") || strings.Contains(body, " style=") {
			t.Errorf("%s: inline style", name)
		}
	}
	// Only the invite page has a script.
	for name, body := range pages {
		has := strings.Contains(body, "<script")
		if want := strings.HasSuffix(name, filepath.Join("i", "index.html")); has != want {
			t.Errorf("%s: has a script: %v", name, has)
		}
	}
}

func TestInvitePageScript(t *testing.T) {
	js := read(t, "deploy/site/i/invite.js")
	page := read(t, "deploy/site/i/index.html")
	// It sends nothing anywhere and keeps nothing.
	for _, bad := range []string{"fetch(", "XMLHttpRequest", "sendBeacon", "WebSocket", "EventSource", "new Image",
		"console.", "innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "localStorage", "sessionStorage",
		"indexedDB", "document.cookie", "eval(", "Function(", "http://", "https://backupwithfriends"} {
		if strings.Contains(js, bad) {
			t.Errorf("invite.js uses %s", bad)
		}
	}
	if !strings.Contains(page, `<script src="/i/invite.js" defer></script>`) {
		t.Error("index.html does not load /i/invite.js")
	}
	// The ids the script uses exist on the page.
	for _, m := range regexp.MustCompile(`\$\("([a-z-]+)"\)`).FindAllStringSubmatch(js, -1) {
		if !strings.Contains(page, `id="`+m[1]+`"`) {
			t.Errorf("invite.js uses #%s, which the page does not have", m[1])
		}
	}
	// The server's own page that it opens is the web UI's first stop for
	// an invite link (internal/web: GET /accept/link).
	if !strings.Contains(js, `u.pathname = "/accept/link"`) || !strings.Contains(js, "u.hash") || strings.Contains(js, "u.search = \"?") {
		t.Error("invite.js does not open /accept with the invite after the #")
	}
	if !strings.Contains(page, `http-equiv="Content-Security-Policy"`) || !strings.Contains(page, "script-src 'self'") {
		t.Error("index.html has no CSP meta")
	}
	for _, link := range []string{`href="/#how"`, `href="/#safe"`, `href="/#faq"`, `href="/#fit"`} {
		if !strings.Contains(page, link) {
			t.Errorf("index.html does not link %s", link)
		}
	}
}

// TestSiteNginxInvitePage: /i and /i/ carry every header of the site, with
// a script allowed only there.
func TestSiteNginxInvitePage(t *testing.T) {
	conf := read(t, "deploy/nginx/backupwithfriends.com.conf")
	block := func(start string) string {
		i := strings.Index(conf, start)
		if i < 0 {
			t.Fatalf("no %q", start)
		}
		j := strings.Index(conf[i:], "\n    }")
		return conf[i : i+j]
	}
	for _, loc := range []string{"location = /i {", "location ^~ /i/ {"} {
		b := block(loc)
		for _, want := range []string{
			`add_header X-Content-Type-Options    "nosniff" always;`,
			`add_header Referrer-Policy           "no-referrer" always;`,
			`add_header Content-Security-Policy   "default-src 'none'; script-src 'self';`,
			`connect-src 'none'`,
			`frame-ancestors 'none'`,
			`add_header Permissions-Policy`,
			`add_header Strict-Transport-Security`,
		} {
			if !strings.Contains(b, want) {
				t.Errorf("%s has no %s", loc, want)
			}
		}
	}
	// The rest of the site allows no script.
	for _, l := range strings.Split(conf, "\n") {
		if strings.Contains(l, "Content-Security-Policy") && !strings.Contains(l, "script-src 'self'") && strings.Contains(l, "script-src") {
			t.Errorf("a CSP allows scripts other than the invite page's: %s", l)
		}
	}
	if site := block("server_name             backupwithfriends.com;"); strings.Contains(site[:strings.Index(site, "location")], "script-src") {
		t.Error("the site's own CSP allows scripts")
	}
}
