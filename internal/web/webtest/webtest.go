// Package webtest is a small browser for tests of the web UI (contracts
// §20.15): an HTTPS client with a cookie jar that trusts exactly one
// certificate, by its SHA-256 fingerprint, as a user checks it; and
// helpers to read pages and submit their forms by id.
//
// It is imported only by _test.go files and test/e2e; never by bwfd.
package webtest

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// Browser is an HTTPS client with cookies, pinned to one certificate.
type Browser struct {
	t    testing.TB
	base *url.URL
	hc   *http.Client
	// PollInterval is how often Until reloads; default 250 ms.
	PollInterval time.Duration
}

// fingerprint is the SHA-256 of DER bytes in the "3A:7F:..." form.
func fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(sum))
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// NewBrowser returns a browser for baseURL ("https://127.0.0.1:8420")
// that accepts only the certificate with this SHA-256 fingerprint
// (uppercase hex pairs joined with ":", as GET /v1/web reports it). For a
// device's plain HTTP pages (contracts §25.1) baseURL is
// "http://127.0.0.1:8420" and the fingerprint empty.
func NewBrowser(t testing.TB, baseURL, certSHA256 string) *Browser {
	t.Helper()
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		t.Fatalf("webtest: base URL %q must be https://host:port or http://host:port", baseURL)
	}
	// Over plain HTTP (a device's pages on loopback, contracts §25.1)
	// there is no certificate to pin.
	if u.Scheme == "http" && certSHA256 != "" {
		t.Fatalf("webtest: a plain HTTP URL %q has no certificate fingerprint", baseURL)
	}
	if u.Scheme == "https" && certSHA256 == "" {
		t.Fatalf("webtest: an HTTPS URL %q needs the certificate fingerprint", baseURL)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.ToUpper(certSHA256)
	tr := &http.Transport{
		Proxy: nil,
		TLSClientConfig: &tls.Config{
			// The certificate is self-signed: no chain to verify. It is
			// pinned instead, as a user compares the fingerprint.
			InsecureSkipVerify: true,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("webtest: no server certificate")
				}
				if got := fingerprint(cs.PeerCertificates[0].Raw); got != want {
					return errors.New("webtest: the server certificate's fingerprint is " + got + ", want " + want)
				}
				return nil
			},
		},
		ForceAttemptHTTP2: true,
	}
	b := &Browser{t: t, base: u, PollInterval: 250 * time.Millisecond}
	b.hc = &http.Client{Transport: tr, Jar: jar, Timeout: 7 * time.Minute}
	t.Cleanup(tr.CloseIdleConnections)
	return b
}

// HTTPClient returns the browser's client (cookies and pinning), for
// requests the helpers do not cover.
func (b *Browser) HTTPClient() *http.Client { return b.hc }

// resolve makes a path or URL absolute against the base URL.
func (b *Browser) resolve(ref string) string {
	u, err := b.base.Parse(ref)
	if err != nil {
		b.t.Fatalf("webtest: bad URL %q: %v", ref, err)
	}
	return u.String()
}

// do sends req and reads the answer into a Page. Redirects are followed.
func (b *Browser) do(req *http.Request) *Page {
	b.t.Helper()
	resp, err := b.hc.Do(req)
	if err != nil {
		b.t.Fatalf("webtest: %s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		b.t.Fatalf("webtest: reading %s: %v", req.URL.Path, err)
	}
	return &Page{Status: resp.StatusCode, URL: resp.Request.URL.String(), Header: resp.Header, Body: string(body)}
}

// Get loads a page by path ("/friends") or URL.
func (b *Browser) Get(path string) *Page {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodGet, b.resolve(path), nil)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.do(req)
}

// Submit posts the form with this id from p: its hidden fields (csrf,
// challenge_id, ...), its defaults (checked boxes, selected options, input
// values, textarea text), then values overriding them (a key in values
// replaces every value of that field; an empty list removes it). Method
// and action come from the form. Like a browser, it sends an Origin
// header for the page's origin.
func (b *Browser) Submit(p *Page, formID string, values url.Values) *Page {
	b.t.Helper()
	f, ok := p.Forms()[formID]
	if !ok {
		b.t.Fatalf("webtest: no form %q on %s (status %d)%s", formID, p.URL, p.Status, p.problem())
	}
	fields := url.Values{}
	for k, v := range f.Fields {
		fields[k] = append([]string(nil), v...)
	}
	for k, v := range values {
		if len(v) == 0 {
			delete(fields, k)
			continue
		}
		fields[k] = append([]string(nil), v...)
	}
	pageURL, err := url.Parse(p.URL)
	if err != nil {
		b.t.Fatal(err)
	}
	action := pageURL
	if f.Action != "" {
		if action, err = pageURL.Parse(f.Action); err != nil {
			b.t.Fatalf("webtest: form %q has a bad action %q", formID, f.Action)
		}
	}
	method := strings.ToUpper(f.Method)
	if method == "" {
		method = http.MethodGet
	}
	var req *http.Request
	if method == http.MethodGet {
		action.RawQuery = fields.Encode()
		req, err = http.NewRequest(http.MethodGet, action.String(), nil)
	} else {
		req, err = http.NewRequest(method, action.String(), strings.NewReader(fields.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", pageURL.Scheme+"://"+pageURL.Host)
		}
	}
	if err != nil {
		b.t.Fatal(err)
	}
	return b.do(req)
}

// Until reloads p's URL until cond holds or the timeout passes (checking p
// itself first). It polls every PollInterval (250 ms by default) instead
// of waiting for the page's meta refresh. On timeout it fails the test
// with the last page's status, #flash and #form-error.
func (b *Browser) Until(p *Page, timeout time.Duration, cond func(*Page) bool) *Page {
	b.t.Helper()
	deadline := time.Now().Add(timeout)
	cur := p
	for {
		if cond(cur) {
			return cur
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("webtest: %s did not reach the expected state within %v (status %d)%s",
				p.URL, timeout, cur.Status, cur.problem())
		}
		time.Sleep(b.PollInterval)
		cur = b.Get(p.URL)
	}
}

// Page is one answer.
type Page struct {
	Status int
	URL    string // after redirects
	Header http.Header
	Body   string

	doc *html.Node
}

// Form is a form of a page.
type Form struct {
	ID, Method, Action string
	// Fields are what the browser would send without changes.
	Fields url.Values
}

// root parses the body once.
func (p *Page) root() *html.Node {
	if p.doc == nil {
		doc, err := html.Parse(strings.NewReader(p.Body))
		if err != nil {
			doc = &html.Node{Type: html.DocumentNode}
		}
		p.doc = doc
	}
	return p.doc
}

// problem is the page's #flash and #form-error, for failure messages.
func (p *Page) problem() string {
	var out string
	for _, id := range []string{"flash", "form-error", "restore-error", "last-error"} {
		if t, ok := p.ByID(id); ok {
			out += "; #" + id + ": " + strings.Join(strings.Fields(t), " ")
		}
	}
	if out == "" && p.Status >= 400 {
		if t, ok := p.firstText("main"); ok {
			out = "; page: " + strings.Join(strings.Fields(t), " ")
		}
	}
	return out
}

func (p *Page) firstText(tag string) (string, bool) {
	n := find(p.root(), func(n *html.Node) bool { return n.Type == html.ElementNode && n.Data == tag })
	if n == nil {
		return "", false
	}
	return text(n), true
}

// find returns the first node (depth first) that matches.
func find(n *html.Node, match func(*html.Node) bool) *html.Node {
	if match(n) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := find(c, match); f != nil {
			return f
		}
	}
	return nil
}

// walk calls fn for every element node in document order.
func walk(n *html.Node, fn func(*html.Node)) {
	if n.Type == html.ElementNode {
		fn(n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walk(c, fn)
	}
}

func attr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

// text is a node's text content.
func text(n *html.Node) string {
	var sb strings.Builder
	var rec func(*html.Node)
	rec = func(n *html.Node) {
		if n.Type == html.TextNode {
			sb.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			rec(c)
		}
	}
	rec(n)
	return sb.String()
}

func byID(root *html.Node, id string) *html.Node {
	return find(root, func(n *html.Node) bool {
		v, ok := attr(n, "id")
		return n.Type == html.ElementNode && ok && v == id
	})
}

// ByID returns the text content of the element with this id (a
// textarea's text is its value; an input's value attribute).
func (p *Page) ByID(id string) (string, bool) {
	n := byID(p.root(), id)
	if n == nil {
		return "", false
	}
	if n.Data == "input" {
		v, _ := attr(n, "value")
		return v, true
	}
	return text(n), true
}

// Attr returns an attribute of the element with this id ("" if either is
// missing), e.g. Attr("connection", "data-state").
func (p *Page) Attr(selectorID, name string) string {
	n := byID(p.root(), selectorID)
	if n == nil {
		return ""
	}
	v, _ := attr(n, name)
	return v
}

// All returns, in document order, the elements that have the attribute
// (equal to value, if value is not ""): each as a map of its attributes,
// plus "#tag" (the element name) and "#text" (its text content).
func (p *Page) All(name, value string) []map[string]string {
	var out []map[string]string
	walk(p.root(), func(n *html.Node) {
		v, ok := attr(n, name)
		if !ok || (value != "" && v != value) {
			return
		}
		m := map[string]string{"#tag": n.Data, "#text": text(n)}
		for _, a := range n.Attr {
			m[a.Key] = a.Val
		}
		out = append(out, m)
	})
	return out
}

// Forms returns the page's forms that have an id, by id.
func (p *Page) Forms() map[string]Form {
	out := map[string]Form{}
	walk(p.root(), func(n *html.Node) {
		if n.Data != "form" {
			return
		}
		id, ok := attr(n, "id")
		if !ok {
			return
		}
		f := Form{ID: id, Fields: url.Values{}}
		f.Method, _ = attr(n, "method")
		f.Action, _ = attr(n, "action")
		walk(n, func(e *html.Node) {
			name, ok := attr(e, "name")
			if !ok || name == "" {
				return
			}
			if _, disabled := attr(e, "disabled"); disabled {
				return
			}
			switch e.Data {
			case "input":
				typ, _ := attr(e, "type")
				val, hasVal := attr(e, "value")
				switch strings.ToLower(typ) {
				case "checkbox", "radio":
					if _, checked := attr(e, "checked"); checked {
						if !hasVal {
							val = "on"
						}
						f.Fields.Add(name, val)
					}
				case "submit", "button", "reset", "image", "file":
				default:
					f.Fields.Add(name, val)
				}
			case "textarea":
				f.Fields.Add(name, strings.TrimPrefix(text(e), "\n"))
			case "select":
				var first, selected *html.Node
				walk(e, func(o *html.Node) {
					if o.Data != "option" {
						return
					}
					if first == nil {
						first = o
					}
					if _, ok := attr(o, "selected"); ok && selected == nil {
						selected = o
					}
				})
				if selected == nil {
					selected = first
				}
				if selected != nil {
					v, ok := attr(selected, "value")
					if !ok {
						v = text(selected)
					}
					f.Fields.Add(name, v)
				}
			}
		})
		out[id] = f
	})
	return out
}

// MetaRefresh returns the page's <meta http-equiv="refresh"> delay.
func (p *Page) MetaRefresh() (int, bool) {
	var secs int
	found := false
	walk(p.root(), func(n *html.Node) {
		if found || n.Data != "meta" {
			return
		}
		if he, _ := attr(n, "http-equiv"); strings.EqualFold(he, "refresh") {
			c, _ := attr(n, "content")
			c, _, _ = strings.Cut(c, ";")
			if v, err := strconv.Atoi(strings.TrimSpace(c)); err == nil {
				secs, found = v, true
			}
		}
	})
	return secs, found
}
