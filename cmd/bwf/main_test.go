package main

import (
	"encoding/json"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/version"
)

func TestParseArgsInterspersed(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	q := fs.String("quota", "", "")
	j := fs.Bool("json", false, "")
	pos, err := parseArgs(fs, []string{"one", "--quota", "5G", "two", "--json", "--", "--three"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pos, []string{"one", "two", "--three"}) || *q != "5G" || !*j {
		t.Fatalf("pos=%v quota=%q json=%v", pos, *q, *j)
	}
}

// fakeDaemon is a minimal bwfd local API on a unix socket that records
// what it was asked.
type fakeDaemon struct {
	socket string
	mu     sync.Mutex
	reqs   []string // "METHOD PATH BODY"
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeDaemon{socket: filepath.Join(dir, "bwfd.sock")}
	ln, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	partner := localapi.Partner{
		ID: "p1", Name: "Alice's NAS", DisplayName: "Alice's NAS", Kind: "pair",
		VerificationPhrase: "tiger noodle tractor tennis cotton violin",
		QuotaOfferedBytes:  2e9, QuotaReceivedBytes: 1e9,
		RepoURL: "rest:http://127.0.0.1:8431/", Connection: localapi.Connected,
	}
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body))))
		f.mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/status":
			reply(w, 200, localapi.Status{Box: localapi.BoxStatus{DisplayName: "Bob's Pi"},
				Partners: []localapi.Partner{partner}})
		case r.Method == "POST" && r.URL.Path == "/v1/invites":
			reply(w, 200, localapi.InviteInfo{ID: "i1", Invite: "bwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com",
				QuotaBytes: 5e11, ExpiresAt: time.Now().Add(24 * time.Hour), State: localapi.InviteWaiting})
		case r.Method == "POST" && r.URL.Path == "/v1/accept":
			reply(w, 200, partner)
		case r.Method == "GET" && r.URL.Path == "/v1/partners/p1":
			reply(w, 200, partner)
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/v1/partners/"):
			reply(w, 501, localapi.ErrorBody{Error: "not_implemented", Message: "unpair is not implemented yet (milestone M7)"})
		default:
			reply(w, 404, localapi.ErrorBody{Error: "unknown_api", Message: "unknown"})
		}
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return f
}

func (f *fakeDaemon) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

// runCLI runs the CLI with the given stdin and environment.
func runCLI(t *testing.T, env map[string]string, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb strings.Builder
	code = run(args, func(k string) string { return env[k] }, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

func TestCLICommands(t *testing.T) {
	f := newFakeDaemon(t)
	env := map[string]string{"BWF_SOCKET": f.socket}

	// Global flag before or after the command.
	code, out, errs := runCLI(t, nil, "", "--socket", f.socket, "status")
	if code != 0 || !strings.Contains(out, "This server: Bob's Pi") || !strings.Contains(out, "Alice's NAS") {
		t.Fatalf("status: %d %q %q", code, out, errs)
	}
	if code, _, errs := runCLI(t, nil, "", "status", "--socket", f.socket); code != 0 {
		t.Fatalf("status with a trailing global flag: %d %q", code, errs)
	}
	// --data finds <data>/bwfd.sock.
	if code, _, errs := runCLI(t, map[string]string{"BWF_DATA": filepath.Dir(f.socket)}, "", "status"); code != 0 {
		t.Fatalf("status via BWF_DATA: %d %q", code, errs)
	}

	code, out, _ = runCLI(t, env, "", "invite", "--quota", "500G")
	if code != 0 || !strings.Contains(out, "\nbwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com\n") ||
		!strings.Contains(out, "You offer 500 GB") {
		t.Fatalf("invite: %d %q", code, out)
	}

	// accept reads the invite from stdin when it is missing or "-".
	pollInterval = time.Millisecond
	code, out, errs = runCLI(t, env, "  bwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com\n", "accept", "--quota", "2G")
	if code != 0 || !strings.Contains(out, "Verification phrase: tiger noodle") || !strings.Contains(out, "Connected.") {
		t.Fatalf("accept: %d %q %q", code, out, errs)
	}
	code, _, _ = runCLI(t, env, "bwf1:x@y", "accept", "-", "--quota", "2G", "--no-wait")
	if code != 0 {
		t.Fatalf("accept -: %d", code)
	}

	// partner REF unpair is bwf unpair REF; an older bwfd answers 501.
	code, _, errs = runCLI(t, env, "", "friend", "p1", "unpair", "--yes")
	if code != 1 || !strings.Contains(errs, "milestone M7") || !strings.Contains(errs, "not available in this version yet") {
		t.Fatalf("friend unpair: %d %q", code, errs)
	}
	code, out, _ = runCLI(t, env, "", "friend", "p1")
	if code != 0 || !strings.Contains(out, "restic -r rest:http://127.0.0.1:8431/ init") {
		t.Fatalf("friend: %d %q", code, out)
	}

	// An unknown API path means a version mismatch between bwf and bwfd.
	code, _, errs = runCLI(t, env, "", "diagnose")
	if code != 1 || !strings.Contains(errs, "different versions") {
		t.Fatalf("diagnose against an old daemon: %d %q", code, errs)
	}

	want := []string{
		"GET /v1/status", "GET /v1/status", "GET /v1/status",
		`POST /v1/invites {"quota_bytes":500000000000}`,
		`POST /v1/accept {"invite":"bwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com","quota_bytes":2000000000}`,
		"GET /v1/partners/p1",
		`POST /v1/accept {"invite":"bwf1:x@y","quota_bytes":2000000000}`,
		"GET /v1/partners/p1",
		"POST /v1/partners/p1/unpair {}",
		"GET /v1/partners/p1",
		"GET /v1/diagnose",
	}
	if got := f.requests(); !slices.Equal(got, want) {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestCLIUsageAndErrors(t *testing.T) {
	cases := []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "no command given"},
		{[]string{"frobnicate"}, 2, "unknown command"},
		{[]string{"invite"}, 2, "needs --quota"},
		{[]string{"invite", "--quota", "5X"}, 2, "unknown unit"},
		{[]string{"accept", "--quota", "1G"}, 2, "no invite given"},
		{[]string{"friend"}, 2, "usage: bwf friend"},
		{[]string{"friend", "x", "explode"}, 2, "unknown friend action"},
		{[]string{"status", "--bogus"}, 2, "flag provided but not defined"},
		{[]string{"--socket", "/nonexistent/bwfd.sock", "status"}, 1, "bwfd is not running (no socket at /nonexistent/bwfd.sock)"},
	}
	for _, tc := range cases {
		code, _, errs := runCLI(t, nil, "", tc.args...)
		if code != tc.code || !strings.Contains(errs, tc.want) {
			t.Errorf("bwf %v: code %d, stderr %q; want %d and %q", tc.args, code, errs, tc.code, tc.want)
		}
	}
	if code, out, _ := runCLI(t, nil, "", "--help"); code != 0 || !strings.Contains(out, "usage: bwf") {
		t.Errorf("--help: %d %q", code, out)
	}
	if code, out, _ := runCLI(t, nil, "", "version"); code != 0 || !strings.HasPrefix(out, "bwf/") {
		t.Errorf("version: %d %q", code, out)
	}
}

// TestVersionCommit: "bwf version" prints the software string and, when
// stamped, the commit's first 12 characters (contracts §27.4.6). Serial:
// it sets the version package's variables.
func TestVersionCommit(t *testing.T) {
	oldV, oldC := version.Version, version.Commit
	t.Cleanup(func() { version.Version, version.Commit = oldV, oldC })
	version.Version, version.Commit = "9.8.7", ""
	if code, out, _ := runCLI(t, nil, "", "version"); code != 0 || out != "bwf/9.8.7\n" {
		t.Errorf("without commit: %d %q", code, out)
	}
	version.Commit = "fedcba9876543210fedcba9876543210fedcba98"
	if code, out, _ := runCLI(t, nil, "", "version"); code != 0 || out != "bwf/9.8.7 (commit fedcba987654)\n" {
		t.Errorf("with commit: %d %q", code, out)
	}
}
