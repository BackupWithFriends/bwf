package web

import (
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
		"GET /devices/enrolments/0123456789abcdef0123456789abcdef", "GET /devices/0123456789abcdef0123456789abcdef/revoke",
		"POST /devices/enrolments/0123456789abcdef0123456789abcdef/confirm", "POST /devices/0123456789abcdef0123456789abcdef/edit",
		"GET /sets", "GET /friends", "GET /recovery", "GET /welcome/name", "GET /welcome/sheet", "POST /settings/devices",
		"POST /settings/alerts", "POST /settings/web/acme"}
	deviceOnly := []string{"GET /welcome/enrol", "POST /welcome/enrol", "POST /welcome/enrol/confirm", "POST /welcome/enrol/cancel",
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
				t.Errorf("device=%v: %s is not served", device, r)
			}
		}
		for _, r := range boxOnly {
			if served(r) == device {
				t.Errorf("device=%v: box page %s served=%v", device, r, served(r))
			}
		}
		for _, r := range deviceOnly {
			if served(r) != device {
				t.Errorf("device=%v: device page %s served=%v", device, r, served(r))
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
