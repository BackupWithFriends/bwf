package web

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/web/webtest"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestRoleRouteTables: each role serves its own pages and none of the
// other role's (contracts §24.13.1); the shared pages are on both.
func TestRoleRouteTables(t *testing.T) {
	shared := []string{"GET /setup", "GET /login", "GET /settings", "POST /settings/network", "POST /settings/web",
		"POST /settings/password", "GET /diagnostics", "GET /restores/0123456789abcdef0123456789abcdef", "GET /static/style.css"}
	boxOnly := []string{"GET /devices", "GET /devices/new", "POST /devices/new", "GET /devices/0123456789abcdef0123456789abcdef",
		"GET /clients/connections/0123456789abcdef0123456789abcdef", "GET /devices/0123456789abcdef0123456789abcdef/revoke",
		"POST /devices/0123456789abcdef0123456789abcdef/edit", "POST /devices/0123456789abcdef0123456789abcdef/dismiss", "POST /devices/0123456789abcdef0123456789abcdef/confirm",
		"GET /sets", "GET /friends", "GET /recovery", "GET /welcome/name", "GET /welcome/sheet", "POST /settings/devices",
		"POST /settings/alerts", "POST /settings/web/acme"}
	deviceOnly := []string{"GET /welcome/connect", "POST /welcome/connect", "POST /welcome/connect/cancel",
		"POST /backup/now", "GET /backup", "POST /backup", "GET /history", "GET /snapshots", "GET /snapshots/0123abcd",
		"GET /restore", "POST /restore", "POST /settings/forget"}
	both := []string{"GET /", "GET /welcome", "GET /welcome/folders", "POST /welcome/folders"}
	for _, device := range []bool{false, true} {
		s := &Server{device: device}
		mux := http.NewServeMux()
		s.routes(mux) // registration only: no handler runs
		served := func(mr string) bool {
			var method, path string
			for i := range mr {
				if mr[i] == ' ' {
					method, path = mr[:i], mr[i+1:]
					break
				}
			}
			_, pattern := mux.Handler(httptest.NewRequest(method, path, nil))
			return pattern != ""
		}
		for _, r := range append(append([]string{}, shared...), both...) {
			if !served(r) {
				t.Errorf("client=%v: %s is not served", device, r)
			}
		}
		for _, r := range boxOnly {
			if served(r) == device {
				t.Errorf("client=%v: server page %s served=%v", device, r, served(r))
			}
		}
		for _, r := range deviceOnly {
			if served(r) != device {
				t.Errorf("client=%v: client page %s served=%v", device, r, served(r))
			}
		}
	}
}

// TestValidSnapPath: browse and restore paths are absolute, clean paths
// inside a snapshot.
func TestValidSnapPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/": true, "/home/a/b": true, "/C/Users/a": true, "/home/a b/c": true,
		"": false, "relative/dir": false, "/home/../etc": false, "/home/a/": false, "/home//a": false, "/a\x00b": false, "/a\nb": false,
	} {
		if got := validSnapPath(p); got != want {
			t.Errorf("validSnapPath(%q) = %v, want %v", p, got, want)
		}
	}
}

// TestWithCaches: the "skip caches and the trash" patterns are added once
// and removed again; other excludes stay.
func TestWithCaches(t *testing.T) {
	c := cachePatterns()
	if len(c) == 0 {
		t.Skip("no home directory")
	}
	ex := withCaches([]string{"*.tmp"}, true)
	if !skipsCaches(ex) || len(ex) != 1+len(c) || ex[0] != "*.tmp" {
		t.Fatalf("with caches: %v", ex)
	}
	if again := withCaches(ex, true); len(again) != len(ex) {
		t.Errorf("added twice: %v", again)
	}
	if off := withCaches(ex, false); len(off) != 1 || off[0] != "*.tmp" || skipsCaches(off) {
		t.Errorf("without caches: %v", off)
	}
}

// foldersEnv is a device with a link and the given saved sources.
func foldersEnv(t *testing.T, sources []string, sg *localapi.FolderSuggestion) (*env, *webtest.Browser) {
	t.Helper()
	e := pendingEnv(t, localapi.LinkActive)
	e.api.status.Device.Sources = sources
	e.api.suggestion = sg
	b := e.browser()
	e.login(b)
	e.api.Calls() // the sign-in may have shown the page already
	return e, b
}

func suggestionCalls(e *env) (n int) {
	for _, c := range e.api.Calls() {
		if c.Method == "GET" && c.Path == "/v1/device/suggestions" {
			n++
		}
	}
	return n
}

// TestFoldersPrefilled: with no sources the page holds the suggestions
// and says nothing is backed up yet; with sources it asks nobody
// (contracts §28.3.3).
func TestFoldersPrefilled(t *testing.T) {
	e, b := foldersEnv(t, []string{}, &localapi.FolderSuggestion{Sources: []string{"/home/u/Documents", "/home/u/Desktop"}, Excludes: []string{"/home/u/.cache"}})
	p := b.Get("/welcome/folders")
	if n := suggestionCalls(e); p.Status != 200 || n != 1 {
		t.Fatalf("status %d, calls %v\n%s", p.Status, e.api.Calls(), p.Body)
	}
	f := p.Forms()["folders-form"]
	if got := f.Fields.Get("sources"); got != "/home/u/Documents\n/home/u/Desktop" {
		t.Errorf("sources %q", got)
	}
	for _, want := range []string{"We suggest these folders for this computer. Change the list if you like: nothing is backed up until you choose Save and back up now.", "/home/u/.cache"} {
		if !strings.Contains(p.Body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if f.Fields.Get("skip_caches") == "" {
		t.Error("Skip caches is not ticked")
	}

	// Nothing exists to suggest.
	e, b = foldersEnv(t, []string{}, &localapi.FolderSuggestion{Sources: []string{}, Excludes: []string{}})
	p = b.Get("/welcome/folders")
	if !strings.Contains(p.Body, "Type the folders to back up, one full path per line.") || p.Forms()["folders-form"].Fields.Get("sources") != "" {
		t.Errorf("no suggestion:\n%s", p.Body)
	}

	// Saved sources: the page is as before, with no call.
	e, b = foldersEnv(t, []string{"/data"}, &localapi.FolderSuggestion{Sources: []string{"/home/u"}})
	p = b.Get("/welcome/folders")
	if got := p.Forms()["folders-form"].Fields.Get("sources"); got != "/data" || suggestionCalls(e) != 0 || strings.Contains(p.Body, "We suggest") {
		t.Errorf("with sources: %q, %d calls", got, suggestionCalls(e))
	}
}

// TestFoldersOlderDaemon: a 404 from an older bwfd shows the page as
// today, and nothing was saved by showing it.
func TestFoldersOlderDaemon(t *testing.T) {
	e, b := foldersEnv(t, []string{}, nil)
	p := b.Get("/welcome/folders")
	if p.Status != 200 || p.Forms()["folders-form"].Fields.Get("sources") != "" || strings.Contains(p.Body, "We suggest") {
		t.Errorf("older daemon: %d\n%s", p.Status, p.Body)
	}
	for _, c := range e.api.Calls() {
		if c.Method == "PUT" {
			t.Errorf("the page saved something: %s %s", c.Method, c.Path)
		}
	}
}

// TestSkipCachesOldDevice: a device saved with the two earlier Linux
// patterns shows the box ticked; saving it ticked stores all of them
// (contracts §28.3.1).
func TestSkipCachesOldDevice(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the earlier and new patterns differ on Linux only")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	old := []string{filepath.Join(home, ".cache"), filepath.Join(home, ".local", "share", "Trash")}
	if !skipsCaches(old) {
		t.Fatal("the earlier patterns do not show ticked")
	}
	if skipsCaches(old[:1]) {
		t.Error("one pattern shows ticked")
	}
	if got := withCaches(old, true); len(got) != 4 || !slices.Equal(got[:2], old) {
		t.Errorf("saved ticked: %v", got)
	}
	if got := withCaches(append([]string{"*.tmp"}, withCaches(nil, true)...), false); !slices.Equal(got, []string{"*.tmp"}) {
		t.Errorf("saved unticked: %v", got)
	}
}

// TestOldPathsMoved: the paths of earlier versions (/devices...,
// /welcome/enrol...) still work: a GET is sent on (308) to the new path,
// whatever the session, and a POST is still served.
func TestOldPathsMoved(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	gets := []struct {
		box      bool
		from, to string
	}{
		{true, "/devices", "/clients"},
		{true, "/devices/new", "/clients/new"},
		{true, "/devices/" + id, "/clients/" + id},
		{true, "/devices/" + id + "/revoke", "/clients/" + id + "/revoke"},
		{true, "/devices/enrolments/" + id, "/clients/connections/" + id},
		{true, "/devices?x=1", "/clients?x=1"},
		{false, "/welcome/enrol", "/welcome/connect"},
	}
	for _, c := range gets {
		s := &Server{device: !c.box}
		mux := http.NewServeMux()
		s.routes(mux)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", c.from, nil))
		if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != c.to {
			t.Errorf("GET %s: %d to %q, want 308 to %q", c.from, rec.Code, rec.Header().Get("Location"), c.to)
		}
	}
	posts := []struct {
		box  bool
		path string
	}{
		{true, "/devices/new"}, {true, "/devices/enrolments/" + id + "/cancel"}, {true, "/devices/" + id + "/edit"},
		{true, "/devices/" + id + "/dismiss"}, {true, "/devices/" + id + "/confirm"}, {true, "/devices/" + id + "/revoke"},
		{true, "/settings/devices"}, {true, "/settings/box"},
		{false, "/welcome/enrol"}, {false, "/welcome/enrol/cancel"},
	}
	for _, c := range posts {
		s := &Server{device: !c.box}
		mux := http.NewServeMux()
		s.routes(mux)
		if _, pattern := mux.Handler(httptest.NewRequest("POST", c.path, nil)); pattern == "" {
			t.Errorf("POST %s is not served", c.path)
		}
	}
	// The new settings forms.
	s := &Server{}
	mux := http.NewServeMux()
	s.routes(mux)
	for _, p := range []string{"/settings/server", "/settings/clients"} {
		if _, pattern := mux.Handler(httptest.NewRequest("POST", p, nil)); pattern == "" {
			t.Errorf("POST %s is not served", p)
		}
	}
}
