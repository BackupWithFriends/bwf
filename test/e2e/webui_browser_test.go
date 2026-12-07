package e2e

// A small browser for the M6 web UI tests (contracts §20.15).
//
// It drives the UI the way a person's browser does: a cookie jar, TLS
// pinned to the certificate fingerprint the box prints (as a user checks
// it), redirects followed, and forms submitted from what the page really
// contains (hidden fields such as csrf and challenge_id come from the
// HTML, never from the test). It never runs JavaScript: a page that needs
// a script to submit its forms fails here.
//
// Every HTML page it fetches is also linted for the no-JavaScript rule
// (§20.9): no inline script, no on* handler, no style attribute, every
// POST form has an id, a csrf field and a submit control.
//
// This file is independent of internal/web/webtest on purpose: the tests
// check the UI from outside.

import (
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// wbrowser is one browser profile (its own cookie jar).
type wbrowser struct {
	t    testing.TB
	base string // https://127.0.0.1:port
	fp   string // pinned certificate SHA-256, "3A:7F:..."
	tr   *http.Transport
	jar  *cookiejar.Jar
	u    *url.URL

	mu   sync.Mutex
	seen []string // every URL requested, redirects included
}

// seenRT records every request URL.
type seenRT struct {
	b    *wbrowser
	next http.RoundTripper
}

func (s seenRT) RoundTrip(r *http.Request) (*http.Response, error) {
	s.b.mu.Lock()
	s.b.seen = append(s.b.seen, r.URL.String())
	s.b.mu.Unlock()
	return s.next.RoundTrip(r)
}

func fingerprintOf(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, c := range sum {
		parts[i] = fmt.Sprintf("%02X", c)
	}
	return strings.Join(parts, ":")
}

// newWBrowser returns a browser for base that trusts exactly the
// certificate with fingerprint fp (base http:// with fp "": a device's
// plain HTTP pages, contracts §25.1).
func newWBrowser(t testing.TB, base, fp string) *wbrowser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	b := &wbrowser{t: t, base: base, fp: strings.ToUpper(fp), jar: jar, u: u}
	b.tr = &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // the pin below replaces the CA check
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return fmt.Errorf("no certificate")
			}
			if got := fingerprintOf(cs.PeerCertificates[0].Raw); got != b.fp {
				return fmt.Errorf("certificate fingerprint %s, pinned %s", got, b.fp)
			}
			return nil
		},
	}}
	t.Cleanup(b.tr.CloseIdleConnections)
	return b
}

func (b *wbrowser) client(follow, useJar bool) *http.Client {
	c := &http.Client{Transport: seenRT{b, b.tr}, Timeout: 6 * time.Minute}
	if useJar {
		c.Jar = b.jar
	}
	if !follow {
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return c
}

// reqOpt tunes one request.
type reqOpt struct {
	noFollow bool        // keep the 3xx answer
	noJar    bool        // no cookie jar (a fresh, cookie-less client)
	cookie   string      // raw Cookie header (with noJar)
	host     string      // Host header override
	hdr      http.Header // extra headers; an empty value deletes the default
	plain    bool        // no browser-like Origin/Sec-Fetch-Site on POST
}

// wpage is one answer.
type wpage struct {
	b      *wbrowser
	Status int
	URL    string // final URL
	Header http.Header
	Body   string
	doc    *html.Node
}

func (b *wbrowser) send(method, path string, form url.Values, o reqOpt) *wpage {
	b.t.Helper()
	target := path
	if !strings.HasPrefix(path, "http") {
		target = b.base + path
	}
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, target, body)
	if err != nil {
		b.t.Fatal(err)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if !o.plain {
			// What a browser sends for a form on the page itself.
			req.Header.Set("Origin", b.base)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
	}
	if o.host != "" {
		req.Host = o.host
	}
	if o.cookie != "" {
		req.Header.Set("Cookie", o.cookie)
	}
	for k, vs := range o.hdr {
		req.Header.Del(k)
		for _, v := range vs {
			if v != "" {
				req.Header.Add(k, v)
			}
		}
	}
	resp, err := b.client(!o.noFollow, !o.noJar).Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	p := &wpage{b: b, Status: resp.StatusCode, URL: resp.Request.URL.String(), Header: resp.Header, Body: string(raw)}
	if strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		doc, err := html.Parse(strings.NewReader(p.Body))
		if err != nil {
			b.t.Fatalf("%s: html: %v", target, err)
		}
		p.doc = doc
		p.lint()
	}
	return p
}

// get fetches path (redirects followed).
func (b *wbrowser) get(path string) *wpage { return b.send(http.MethodGet, path, nil, reqOpt{}) }

// getNoFollow fetches path and keeps a redirect as it is.
func (b *wbrowser) getNoFollow(path string) *wpage {
	return b.send(http.MethodGet, path, nil, reqOpt{noFollow: true})
}

// location is the Location header of a redirect, "" otherwise.
func (p *wpage) location() string { return p.Header.Get("Location") }

// cookie returns the session cookie value the jar holds ("" if none):
// __Host-bwf_session over HTTPS, bwf_session over a device's plain HTTP
// (contracts §25.1.2).
func (b *wbrowser) cookie() string {
	name := "__Host-bwf_session"
	if b.u.Scheme == "http" {
		name = "bwf_session"
	}
	for _, c := range b.jar.Cookies(b.u) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// signedIn reports whether the browser's session is an authenticated one:
// a page behind the sign-in answers instead of a redirect to /login.
func (b *wbrowser) signedIn() bool {
	b.t.Helper()
	p := b.getNoFollow("/settings")
	return p.Status == 200
}

// ---------------------------------------------------------------------
// HTML helpers.

func nattr(n *html.Node, k string) string {
	for _, a := range n.Attr {
		if a.Key == k {
			return a.Val
		}
	}
	return ""
}

func nhas(n *html.Node, k string) bool {
	for _, a := range n.Attr {
		if a.Key == k {
			return true
		}
	}
	return false
}

func ntext(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			sb.WriteString(n.Data)
		}
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style") {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return sb.String()
}

func walkNodes(n *html.Node, f func(*html.Node)) {
	f(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkNodes(c, f)
	}
}

// find returns the elements for which pred holds, in document order.
func (p *wpage) find(pred func(*html.Node) bool) []*html.Node {
	var out []*html.Node
	if p.doc == nil {
		return nil
	}
	walkNodes(p.doc, func(n *html.Node) {
		if n.Type == html.ElementNode && pred(n) {
			out = append(out, n)
		}
	})
	return out
}

func (p *wpage) byID(id string) *html.Node {
	r := p.find(func(n *html.Node) bool { return nattr(n, "id") == id })
	if len(r) == 0 {
		return nil
	}
	return r[0]
}

// textOf is the trimmed text content of the element with this id.
func (p *wpage) textOf(id string) (string, bool) {
	n := p.byID(id)
	if n == nil {
		return "", false
	}
	return strings.TrimSpace(ntext(n)), true
}

// attrOf is attribute k of the element with this id ("" if absent).
func (p *wpage) attrOf(id, k string) string {
	if n := p.byID(id); n != nil {
		return nattr(n, k)
	}
	return ""
}

// welem is an element seen from a test.
type welem struct {
	Tag   string
	Attrs map[string]string
	Text  string
}

func toElem(n *html.Node) welem {
	e := welem{Tag: n.Data, Attrs: map[string]string{}, Text: strings.TrimSpace(ntext(n))}
	for _, a := range n.Attr {
		e.Attrs[a.Key] = a.Val
	}
	return e
}

// all returns the elements that have attribute attr (equal to value if
// value is not "").
func (p *wpage) all(attr, value string) []welem {
	var out []welem
	for _, n := range p.find(func(n *html.Node) bool {
		return nhas(n, attr) && (value == "" || nattr(n, attr) == value)
	}) {
		out = append(out, toElem(n))
	}
	return out
}

// links returns the href of every <a> in order.
func (p *wpage) links() []string {
	var out []string
	for _, n := range p.find(func(n *html.Node) bool { return n.Data == "a" && nhas(n, "href") }) {
		out = append(out, nattr(n, "href"))
	}
	return out
}

// linkMatching returns the first link whose href matches re (capture
// groups returned), failing the test if there is none.
func (p *wpage) linkMatching(re *regexp.Regexp) []string {
	p.b.t.Helper()
	for _, h := range p.links() {
		if m := re.FindStringSubmatch(h); m != nil {
			return m
		}
	}
	p.b.t.Fatalf("%s: no link matching %v in %v", p.URL, re, p.links())
	return nil
}

// visibleText is the page's text with whitespace collapsed.
func (p *wpage) visibleText() string {
	if p.doc == nil {
		return p.Body
	}
	return strings.Join(strings.Fields(ntext(p.doc)), " ")
}

// labelFor is the text of the <label for=id>.
func (p *wpage) labelFor(id string) string {
	for _, n := range p.find(func(n *html.Node) bool { return n.Data == "label" && nattr(n, "for") == id }) {
		return strings.TrimSpace(ntext(n))
	}
	return ""
}

// notice is what a person sees as the page's message: #form-error or #flash.
func (p *wpage) notice() string {
	var parts []string
	for _, id := range []string{"form-error", "flash"} {
		if s, ok := p.textOf(id); ok && s != "" {
			parts = append(parts, id+": "+s)
		}
	}
	return strings.Join(parts, "; ")
}

// metaRefresh returns the seconds of <meta http-equiv="refresh">.
func (p *wpage) metaRefresh() (int, bool) {
	for _, n := range p.find(func(n *html.Node) bool {
		return n.Data == "meta" && strings.EqualFold(nattr(n, "http-equiv"), "refresh")
	}) {
		c := nattr(n, "content")
		if i := strings.IndexAny(c, ";, "); i >= 0 {
			c = c[:i]
		}
		if s, err := strconv.Atoi(strings.TrimSpace(c)); err == nil {
			return s, true
		}
	}
	return 0, false
}

// ---------------------------------------------------------------------
// Forms.

type wfield struct {
	tag, typ, name, id, value string
	checked                   bool
}

type wform struct {
	id, action, method string
	fields             []wfield
	hasSubmit          bool
}

// forms returns the page's forms by id (forms without an id are keyed
// "#<n>").
func (p *wpage) forms() map[string]*wform {
	out := map[string]*wform{}
	for i, fn := range p.find(func(n *html.Node) bool { return n.Data == "form" }) {
		f := &wform{id: nattr(fn, "id"), action: nattr(fn, "action"), method: strings.ToLower(nattr(fn, "method"))}
		if f.method == "" {
			f.method = "get"
		}
		walkNodes(fn, func(n *html.Node) {
			if n.Type != html.ElementNode {
				return
			}
			switch n.Data {
			case "input":
				typ := strings.ToLower(nattr(n, "type"))
				if typ == "" {
					typ = "text"
				}
				if typ == "submit" {
					f.hasSubmit = true
				}
				f.fields = append(f.fields, wfield{tag: "input", typ: typ, name: nattr(n, "name"), id: nattr(n, "id"),
					value: nattr(n, "value"), checked: nhas(n, "checked")})
			case "textarea":
				f.fields = append(f.fields, wfield{tag: "textarea", typ: "textarea", name: nattr(n, "name"), id: nattr(n, "id"), value: ntext(n)})
			case "select":
				val, first, seen := "", "", false
				walkNodes(n, func(o *html.Node) {
					if o.Type == html.ElementNode && o.Data == "option" {
						v := nattr(o, "value")
						if !nhas(o, "value") {
							v = strings.TrimSpace(ntext(o))
						}
						if !seen {
							first, seen = v, true
						}
						if nhas(o, "selected") {
							val = v
						}
					}
				})
				if val == "" {
					val = first
				}
				f.fields = append(f.fields, wfield{tag: "select", typ: "select", name: nattr(n, "name"), id: nattr(n, "id"), value: val})
			case "button":
				if t := strings.ToLower(nattr(n, "type")); t == "" || t == "submit" {
					f.hasSubmit = true
				}
			}
		})
		key := f.id
		if key == "" {
			key = "#" + strconv.Itoa(i)
		}
		out[key] = f
	}
	return out
}

// defaults are the values a browser would submit untouched.
func (f *wform) defaults() url.Values {
	v := url.Values{}
	for _, fl := range f.fields {
		if fl.name == "" {
			continue
		}
		switch fl.typ {
		case "submit", "button", "image", "reset", "file":
			continue
		case "checkbox", "radio":
			if fl.checked {
				val := fl.value
				if val == "" {
					val = "on"
				}
				v.Add(fl.name, val)
			}
		default:
			v.Add(fl.name, fl.value)
		}
	}
	return v
}

func (f *wform) has(name string) bool {
	for _, fl := range f.fields {
		if fl.name == name {
			return true
		}
	}
	return false
}

// textName is the name of the form's first visible text field.
func (f *wform) textName() string {
	for _, fl := range f.fields {
		if fl.name != "" && (fl.typ == "text" || fl.typ == "textarea") {
			return fl.name
		}
	}
	return ""
}

func (f *wform) field(name string) *wfield {
	for i := range f.fields {
		if f.fields[i].name == name {
			return &f.fields[i]
		}
	}
	return nil
}

// merge applies overrides: a key with an empty slice removes the field
// (an unchecked box).
func merge(base, over url.Values) url.Values {
	out := url.Values{}
	for k, v := range base {
		out[k] = append([]string(nil), v...)
	}
	for k, v := range over {
		if len(v) == 0 {
			delete(out, k)
		} else {
			out[k] = append([]string(nil), v...)
		}
	}
	return out
}

// formOf returns the form with this id or fails the test.
func (p *wpage) formOf(id string) *wform {
	p.b.t.Helper()
	f, ok := p.forms()[id]
	if !ok {
		ids := []string{}
		for k := range p.forms() {
			ids = append(ids, k)
		}
		p.b.t.Fatalf("%s (status %d): no form %q; forms %v; %s", p.URL, p.Status, id, ids, p.notice())
	}
	return f
}

// submit posts the form with this id from p (hidden fields and defaults
// from the page, then over on top), following redirects.
func (p *wpage) submit(id string, over url.Values) *wpage {
	p.b.t.Helper()
	return p.submitOpt(id, over, reqOpt{})
}

func (p *wpage) submitOpt(id string, over url.Values, o reqOpt) *wpage {
	p.b.t.Helper()
	f := p.formOf(id)
	vals := merge(f.defaults(), over)
	base, _ := url.Parse(p.URL)
	act, err := base.Parse(f.action)
	if err != nil {
		p.b.t.Fatal(err)
	}
	if f.method == "post" {
		if o.hdr == nil {
			o.hdr = http.Header{}
		}
		if o.hdr.Get("Referer") == "" {
			o.hdr.Set("Referer", p.URL)
		}
		return p.b.send(http.MethodPost, act.String(), vals, o)
	}
	act.RawQuery = vals.Encode()
	return p.b.send(http.MethodGet, act.String(), nil, o)
}

// until reloads p's URL every 300 ms until cond holds, failing the test
// at timeout. It is what a person does with the page's meta refresh.
func (b *wbrowser) until(p *wpage, timeout time.Duration, what string, cond func(*wpage) bool) *wpage {
	b.t.Helper()
	deadline := time.Now().Add(timeout)
	cur := p
	for {
		if cur.Status == 200 && cond(cur) {
			return cur
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("timeout after %v waiting for %s; last page %s status %d %s", timeout, what, cur.URL, cur.Status, cur.notice())
		}
		time.Sleep(300 * time.Millisecond)
		cur = b.get(p.URL)
	}
}

// ---------------------------------------------------------------------
// No-JavaScript lint (contracts §20.9, plan §12.1 "progressive
// enhancement only").

func (p *wpage) lint() {
	t := p.b.t
	t.Helper()
	walkNodes(p.doc, func(n *html.Node) {
		if n.Type != html.ElementNode {
			return
		}
		for _, a := range n.Attr {
			if strings.HasPrefix(a.Key, "on") {
				t.Errorf("%s: <%s> has the event handler %s", p.URL, n.Data, a.Key)
			}
			if a.Key == "style" {
				t.Errorf("%s: <%s> has a style attribute (strict CSP)", p.URL, n.Data)
			}
			if (a.Key == "href" || a.Key == "src" || a.Key == "action") && strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.Val)), "javascript:") {
				t.Errorf("%s: <%s %s=javascript:...>", p.URL, n.Data, a.Key)
			}
		}
		switch n.Data {
		case "script":
			if src := nattr(n, "src"); src != "/static/app.js" || strings.TrimSpace(ntext(n)) != "" {
				t.Errorf("%s: script other than /static/app.js (src=%q)", p.URL, src)
			}
		case "style":
			t.Errorf("%s: inline <style> (strict CSP)", p.URL)
		case "link", "img":
			for _, k := range []string{"href", "src"} {
				v := nattr(n, k)
				if strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "//") {
					t.Errorf("%s: external resource %s", p.URL, v)
				}
			}
		}
	})
	for id, f := range p.forms() {
		if f.method != "post" {
			continue
		}
		switch {
		case strings.HasPrefix(id, "#"):
			t.Errorf("%s: a POST form without an id", p.URL)
		case !f.has("csrf") || f.field("csrf").value == "":
			t.Errorf("%s: POST form %s has no csrf token", p.URL, id)
		case !f.hasSubmit:
			t.Errorf("%s: POST form %s has no submit control (would need a script)", p.URL, id)
		}
	}
}
