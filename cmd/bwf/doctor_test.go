package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/restic/restictest"
)

// doctorDaemon is a bwfd that answers GET /v1/doctor and GET /v1/web.
func doctorDaemon(t *testing.T, doc localapi.Doctor, ws localapi.WebStatus) (socket string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket = filepath.Join(dir, "bwfd.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /v1/doctor", func(w http.ResponseWriter, r *http.Request) { reply(w, doc) })
	mux.HandleFunc("GET /v1/web", func(w http.ResponseWriter, r *http.Request) { reply(w, ws) })
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket
}

// doctorCLI runs bwf with injected system calls.
func doctorCLI(t *testing.T, env map[string]string, h *doctorHooks, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb strings.Builder
	c := &cli{getenv: func(k string) string { return env[k] }, stdin: strings.NewReader(""), out: &out, errw: &errb, doc: h}
	code = c.exec(args)
	return code, out.String(), errb.String()
}

func check(id, status, msg, fix string) localapi.DoctorCheck {
	return localapi.DoctorCheck{ID: id, Status: status, Message: msg, Fix: fix}
}

// TestDoctorOutput: the words, the fix and next lines, the summary line
// and the exit status: 0 with todo, 1 with fail.
func TestDoctorOutput(t *testing.T) {
	todo := localapi.Doctor{Role: "device", DataDir: "/data", Checks: []localapi.DoctorCheck{
		check("restic", "ok", "restic 0.18.1 (bundled) at /bin/restic", ""),
		check("link", "todo", "Not connected to a server yet", "Ask your server for a connection code, then run: bwf connect CODE"),
		check("box", "skip", "Not checked: not connected to a server yet", ""),
	}}
	sock := doctorDaemon(t, todo, localapi.WebStatus{})
	code, out, errs := doctorCLI(t, nil, nil, "--socket", sock, "doctor")
	want := `bwf doctor: this computer (data folder /data)
  OK    bwfd is running (data folder /data)
  OK    restic 0.18.1 (bundled) at /bin/restic
  TODO  Not connected to a server yet
        Next: ask your server for a connection code, then run: bwf connect CODE
  SKIP  Not checked: not connected to a server yet
No problem found.
`
	if code != 0 || out != want || errs != "" {
		t.Fatalf("todo: exit %d, stderr %q, output:\n%s\nwant:\n%s", code, errs, out, want)
	}

	fail := localapi.Doctor{Role: "device", DataDir: "/data", Checks: []localapi.DoctorCheck{
		check("folders", "warn", "Missing: /a, /b", "Create them, or change the list: bwf backup edit --source …"),
		check("web", "fail", "The web pages are not listening: address already in use", "Choose another address: bwf settings --web-listen 127.0.0.1:PORT, then restart bwf"),
	}}
	sock = doctorDaemon(t, fail, localapi.WebStatus{})
	code, out, errs = doctorCLI(t, nil, nil, "--socket", sock, "doctor")
	for _, w := range []string{
		"  WARN  Missing: /a, /b\n        Fix: create them, or change the list: bwf backup edit --source …\n",
		"  FAIL  The web pages are not listening: address already in use\n        Fix: choose another address: bwf settings --web-listen 127.0.0.1:PORT, then restart bwf\n",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in\n%s", w, out)
		}
	}
	if code != 1 || errs != "" || !strings.HasSuffix(out, "1 problem found.\n") {
		t.Errorf("fail: exit %d, stderr %q, output:\n%s", code, errs, out)
	}

	two := localapi.Doctor{Role: "box", DataDir: "/data", Checks: []localapi.DoctorCheck{
		check("friends", "warn", "Bob is not connected", ""), check("folders", "warn", "Missing: /a", ""),
	}}
	sock = doctorDaemon(t, two, localapi.WebStatus{})
	code, out, _ = doctorCLI(t, nil, nil, "--socket", sock, "doctor")
	if code != 0 || !strings.HasPrefix(out, "bwf doctor: this server ") || !strings.HasSuffix(out, "No problem found; 2 things to look at.\n") {
		t.Errorf("warn only: exit %d:\n%s", code, out)
	}

	if code, _, errs := doctorCLI(t, nil, nil, "--socket", sock, "doctor", "extra"); code != 2 || !strings.Contains(errs, "takes no arguments") {
		t.Errorf("a stray argument: exit %d, %q", code, errs)
	}
}

// TestDoctorTimes: a time follows the message, "never" for a box that was
// never seen.
func TestDoctorTimes(t *testing.T) {
	at := time.Date(2026, 12, 8, 9, 30, 0, 0, time.Local)
	doc := localapi.Doctor{Role: "device", DataDir: "/data", Checks: []localapi.DoctorCheck{
		{ID: "box", Status: "fail", Message: "Home is not reachable: no answer"},
		{ID: "last_backup", Status: "ok", Message: "Last backup", At: at},
	}}
	sock := doctorDaemon(t, doc, localapi.WebStatus{})
	_, out, _ := doctorCLI(t, nil, nil, "--socket", sock, "doctor")
	if !strings.Contains(out, "Home is not reachable: no answer (never)\n") || !strings.Contains(out, "Last backup (2026-12-08 09:30 ") {
		t.Errorf("times:\n%s", out)
	}
}

// TestDoctorJSON: --json prints the DoctorReport, the client's bwfd check
// first, and still exits 1 for a failure.
func TestDoctorJSON(t *testing.T) {
	doc := localapi.Doctor{Role: "device", DataDir: "/data", Checks: []localapi.DoctorCheck{
		check("web", "fail", "The web pages are not listening: x", "Choose another address"),
	}}
	sock := doctorDaemon(t, doc, localapi.WebStatus{})
	code, out, _ := doctorCLI(t, nil, nil, "--socket", sock, "doctor", "--json")
	var rep localapi.DoctorReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if code != 1 || rep.Role != "device" || rep.DataDir != "/data" || rep.Socket != sock || rep.Failed != 1 ||
		len(rep.Checks) != 2 || rep.Checks[0].ID != "bwfd" || rep.Checks[0].Status != "ok" || rep.Checks[1].ID != "web" {
		t.Errorf("exit %d, report %+v", code, rep)
	}
	// A not-running bwfd still gives a report, with checks never null.
	dir := t.TempDir()
	fake := restictest.Fake(t, "echo 'restic 0.18.1 compiled with go1.24.0 on linux/amd64'\n")
	code, out, _ = doctorCLI(t, map[string]string{"BWF_DATA": dir, "BWF_RESTIC": fake}, &doctorHooks{goos: "darwin", free: okDisk}, "doctor", "--json")
	rep = localapi.DoctorReport{}
	if err := json.Unmarshal([]byte(out), &rep); err != nil || code != 1 || rep.Checks == nil || rep.Failed != 1 || rep.Role != "" {
		t.Errorf("not running: exit %d, %v, %+v", code, err, rep)
	}
}

func okDisk(string) (uint64, uint64, error) { return 100e9, 200e9, nil }

// TestDoctorWebProbe: the page the daemon says it serves is asked for
// /login: an answer below 500 is ok (a redirect is not followed), an
// error or a closed port is a failure.
func TestDoctorWebProbe(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	status := http.StatusOK
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		code := status
		mu.Unlock()
		if code == http.StatusFound {
			http.Redirect(w, r, "/elsewhere", code)
			return
		}
		w.WriteHeader(code)
	}))
	defer hs.Close()
	webDoc := localapi.Doctor{Role: "device", DataDir: "/data", Checks: []localapi.DoctorCheck{
		check("web", "ok", "bwf's pages are served at http://x/", "")}}
	run := func(addr string) string {
		ws := localapi.WebStatus{Enabled: true, Scheme: "http", Addresses: []string{addr}}
		sock := doctorDaemon(t, webDoc, ws)
		_, out, _ := doctorCLI(t, nil, nil, "--socket", sock, "doctor")
		return out
	}
	for _, code := range []int{http.StatusOK, http.StatusFound, http.StatusForbidden} {
		mu.Lock()
		status = code
		mu.Unlock()
		if out := run(strings.TrimPrefix(hs.URL, "http://")); !strings.Contains(out, "  OK    bwf's pages answer at "+hs.URL+"/\n") {
			t.Errorf("status %d:\n%s", code, out)
		}
	}
	mu.Lock()
	for _, p := range paths {
		if p != "/login" {
			t.Errorf("probe asked for %q", p)
		}
	}
	status = http.StatusInternalServerError
	mu.Unlock()
	if out := run(strings.TrimPrefix(hs.URL, "http://")); !strings.Contains(out, "  FAIL  bwf's pages at "+hs.URL+"/ answer with an error (HTTP 500)") {
		t.Errorf("500:\n%s", out)
	}
	// A closed port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := ln.Addr().String()
	ln.Close()
	out := run(closed)
	if !strings.Contains(out, "  FAIL  bwfd listens at http://"+closed+"/, but nothing answers there: ") || !strings.Contains(out, "1 problem found.") {
		t.Errorf("closed port:\n%s", out)
	}
}

// TestDoctorWebProbeTLS: a self-signed certificate on a loopback address
// is accepted; for another host the probe accepts the certificate bwfd
// reports (its SHA-256), else verifies it.
func TestDoctorWebProbeTLS(t *testing.T) {
	hs := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer hs.Close()
	if code, err := probePage(context.Background(), hs.URL+"/login", ""); err != nil || code != 200 {
		t.Errorf("loopback https: %d, %v", code, err)
	}
	cert := hs.Certificate()
	sum := sha256.Sum256(cert.Raw)
	var parts []string
	for _, b := range sum {
		parts = append(parts, fmt.Sprintf("%02X", b))
	}
	pin := strings.Join(parts, ":")
	cs := tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
	var ce *certError
	for _, tc := range []struct {
		host, pin string
		ok        bool
	}{
		{"127.0.0.1", "", true},
		{"192.168.1.5", pin, true},
		{"192.168.1.5", strings.ToLower(strings.ReplaceAll(pin, ":", "")), true},
		{"192.168.1.5", "", false},      // self-signed: unknown authority
		{"192.168.1.5", "AA:BB", false}, // not the certificate bwfd reports
		{"example.com", "", false},      // in the certificate, but not trusted
		{"bwf.example.org", pin, true},  // a DNS name: the pin is enough
	} {
		err := verifyPeer(tc.host, tc.pin)(cs)
		if tc.ok != (err == nil) || (err != nil && !errors.As(err, &ce)) {
			t.Errorf("verifyPeer(%q, %q): %v", tc.host, tc.pin, err)
		}
	}
	// Through the whole probe, with a name that is not taken for
	// loopback ("localhost." with the dot) but reaches the test server.
	if _, err := net.DefaultResolver.LookupHost(context.Background(), "localhost."); err == nil {
		u := strings.Replace(hs.URL, "127.0.0.1", "localhost.", 1) + "/login"
		if code, err := probePage(context.Background(), u, pin); err != nil || code != 200 {
			t.Errorf("pinned: %d, %v", code, err)
		}
		if _, err := probePage(context.Background(), u, ""); !errors.As(err, &ce) {
			t.Errorf("not pinned: %v", err)
		}
	}
	for h, want := range map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "example.org": false, "192.168.1.5": false, "localhost.": false} {
		if isLoopbackHost(h) != want {
			t.Errorf("isLoopbackHost(%q) = %v", h, !want)
		}
	}
}

// TestDoctorWebProbePin: on an address that is not loopback the probe
// gets the fingerprint bwfd reports; a certificate it does not accept is
// a warning (something answers), not a failure.
func TestDoctorWebProbePin(t *testing.T) {
	webDoc := localapi.Doctor{Role: "box", DataDir: "/data", Checks: []localapi.DoctorCheck{
		check("web", "ok", "bwf's pages are served", "")}}
	ws := localapi.WebStatus{Enabled: true, Scheme: "https", Addresses: []string{"192.168.1.5:8420"},
		URLs: []string{"https://192.168.1.5:8420/"}, CertSHA256: "3A:7F", CertSelfSigned: true}
	sock := doctorDaemon(t, webDoc, ws)
	var gotURL, gotPin string
	var answer error
	h := &doctorHooks{get: func(_ context.Context, u, pin string) (int, error) {
		gotURL, gotPin = u, pin
		return 200, answer
	}}
	code, out, _ := doctorCLI(t, nil, h, "--socket", sock, "doctor")
	if code != 0 || gotURL != "https://192.168.1.5:8420/login" || gotPin != "3A:7F" ||
		!strings.Contains(out, "  OK    bwf's pages answer at https://192.168.1.5:8420/\n") {
		t.Errorf("pinned: exit %d, %s %s\n%s", code, gotURL, gotPin, out)
	}
	answer = &certError{errors.New("x509: certificate signed by unknown authority")}
	code, out, _ = doctorCLI(t, nil, h, "--socket", sock, "doctor")
	if code != 0 || !strings.Contains(out, "  WARN  Something answers at https://192.168.1.5:8420/, but its certificate is not bwfd's: x509: certificate signed by unknown authority\n        Fix: if you put a proxy") {
		t.Errorf("other certificate: exit %d\n%s", code, out)
	}
}

// TestDoctorNotRunning: nothing listens. The fatal lines of bwfd's last
// start come from the log (Windows, macOS) or the journal of a failed
// unit (Linux); else the fix names the way to start it for the system;
// restic and the disk are still checked and the rest is skipped.
func TestDoctorNotRunning(t *testing.T) {
	resticBin := restictest.Fake(t, `case "$1" in version) echo "restic 0.18.1 compiled with go1.24.0 on linux/amd64";; esac
exit 0
`)
	newData := func() string { return t.TempDir() }
	env := func(data string) map[string]string {
		return map[string]string{"BWF_DATA": data, "BWF_RESTIC": resticBin, "PATH": os.Getenv("PATH")}
	}
	log := "bwfd: this data directory belongs to a server; use another --data directory\n  Use --data with another folder.\n  Or move this folder away.\n"

	t.Run("windows log", func(t *testing.T) {
		data := newData()
		if err := os.WriteFile(filepath.Join(data, "bwfd.log"), []byte("earlier line\n"+log), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, _ := doctorCLI(t, env(data), &doctorHooks{goos: "windows", free: okDisk}, "doctor")
		for _, w := range []string{
			"bwf doctor: this computer (data folder " + data + ")\n",
			"  FAIL  bwfd is not running: its last start failed: this data directory belongs to a server; use another --data directory\n",
			"        Fix: use --data with another folder.\n        Or move this folder away.\n",
			"  OK    restic 0.18.1 (BWF_RESTIC) at " + resticBin + "\n",
			"  SKIP  Not checked: bwfd is not running\n",
			"  OK    100 GB free on the disk of " + data + "\n",
			"1 problem found.\n",
		} {
			if !strings.Contains(out, w) {
				t.Errorf("missing %q in\n%s", w, out)
			}
		}
		if code != 1 || strings.Count(out, "SKIP") != 6 {
			t.Errorf("exit %d, %d skips:\n%s", code, strings.Count(out, "SKIP"), out)
		}
	})
	t.Run("a start that was followed by later lines", func(t *testing.T) {
		data := newData()
		os.WriteFile(filepath.Join(data, "bwfd.log"), []byte(log+"bwfd started\n"), 0o600)
		_, out, _ := doctorCLI(t, env(data), &doctorHooks{goos: "windows", free: okDisk}, "doctor")
		if !strings.Contains(out, "  FAIL  bwfd is not running\n        Fix: start bwf from the Start menu (it starts bwfd)\n") {
			t.Errorf("windows:\n%s", out)
		}
	})
	t.Run("per system", func(t *testing.T) {
		unit := func(loadState, active, journal string) func(context.Context, string, ...string) (string, error) {
			return func(_ context.Context, name string, args ...string) (string, error) {
				switch {
				case name == "systemctl" && strings.Contains(strings.Join(args, " "), "LoadState"):
					return loadState + "\n", nil
				case name == "systemctl":
					return active + "\n", nil
				case name == "journalctl":
					// Without -t bwfd, the user manager's own lines
					// about the unit come after bwfd's.
					if slices.Contains(args, "-t") && slices.Contains(args, "bwfd") {
						return journal, nil
					}
					return journal + "bwfd.service: Main process exited, code=exited, status=3/NOTIMPLEMENTED\nbwfd.service: Failed with result 'exit-code'.\n", nil
				}
				return "", errors.New("unexpected " + name)
			}
		}
		notFound := func(context.Context, string, ...string) (string, error) { return "", errors.New("not found") }
		boxData := newData()
		os.WriteFile(filepath.Join(boxData, "state.json"), []byte(`{"role":"box"}`), 0o600)
		for _, tc := range []struct {
			name string
			h    doctorHooks
			data string
			want string
		}{
			{"darwin", doctorHooks{goos: "darwin"}, newData(), "Fix: open bwf from Applications (it starts bwfd)"},
			{"windows", doctorHooks{goos: "windows"}, newData(), "Fix: start bwf from the Start menu (it starts bwfd)"},
			{"windows service", doctorHooks{goos: "windows", systemService: func(string) bool { return true }}, newData(),
				"FAIL  the bwf service (bwfd) is stopped\n        Fix: choose \"Start bwf\" in the tray menu, or as an administrator: sc start bwfd"},
			{"darwin service", doctorHooks{goos: "darwin", systemService: func(string) bool { return true }}, newData(),
				"Fix: choose \"Start bwf\" in the bwf menu, or: sudo launchctl kickstart system/com.backupwithfriends.bwfd"},
			{"linux unit", doctorHooks{goos: "linux", run: unit("loaded", "inactive", "")}, newData(), "Fix: start it: systemctl --user start bwfd"},
			{"linux unit failed", doctorHooks{goos: "linux", run: unit("loaded", "failed", "x\n"+log)}, newData(),
				"its last start failed: this data directory belongs to a server; use another --data directory\n        Fix: use --data with another folder."},
			{"linux unit failed without a bwfd line", doctorHooks{goos: "linux", run: unit("loaded", "failed", "systemd: failed\n")}, newData(),
				"Fix: start it: systemctl --user start bwfd"},
			{"linux server", doctorHooks{goos: "linux", run: notFound}, boxData, "Fix: start it: sudo systemctl start bwfd"},
			{"linux other", doctorHooks{goos: "linux", run: notFound}, newData(), "Fix: start it: bwfd --mode client (a client) or bwfd (a server)"},
		} {
			tc.h.free = okDisk
			code, out, _ := doctorCLI(t, env(tc.data), &tc.h, "doctor")
			if code != 1 || !strings.Contains(out, tc.want) {
				t.Errorf("%s: exit %d, want %q in\n%s", tc.name, code, tc.want, out)
			}
		}
		// A box's list of skipped checks names friends, not the link.
		_, out, _ := doctorCLI(t, env(boxData), &doctorHooks{goos: "linux", run: notFound, free: okDisk}, "doctor", "--json")
		var rep localapi.DoctorReport
		if err := json.Unmarshal([]byte(out), &rep); err != nil || rep.Role != "box" {
			t.Fatalf("%v %+v", err, rep)
		}
		var ids []string
		for _, c := range rep.Checks {
			ids = append(ids, c.ID)
		}
		if got := strings.Join(ids, ","); got != "bwfd,restic,friends,rendezvous,folders,last_backup,web,disk" {
			t.Errorf("server ids: %s", got)
		}
	})
	t.Run("restic missing and a low disk", func(t *testing.T) {
		data := newData()
		e := env(data)
		e["BWF_RESTIC"] = filepath.Join(data, "no-restic")
		low := func(string) (uint64, uint64, error) { return 500e6, 100e9, nil }
		_, out, _ := doctorCLI(t, e, &doctorHooks{goos: "darwin", free: low}, "doctor")
		if !strings.Contains(out, "  FAIL  bwfd is not running") || !strings.Contains(out, "  FAIL  restic is not available: restic was not found at ") ||
			!strings.Contains(out, "  FAIL  Only 500 MB free on the disk of "+data) {
			t.Errorf("output:\n%s", out)
		}
		if !strings.HasSuffix(out, "3 problems found.\n") {
			t.Errorf("summary:\n%s", out)
		}
	})
}

// TestDoctorPermission: a socket the account may not open is a failure
// that names the group; the local checks still run.
func TestDoctorPermission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no directory modes; the socket is protected by the profile's ACL")
	}
	if os.Geteuid() == 0 {
		t.Skip("root may open every socket")
	}
	dir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700); os.RemoveAll(dir) })
	sock := filepath.Join(dir, "bwfd.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	defer ln.Close()
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	code, out, _ := doctorCLI(t, map[string]string{"BWF_RESTIC": "/nonexistent/restic"}, &doctorHooks{goos: "linux", free: okDisk}, "--socket", sock, "doctor")
	if code != 1 || !strings.Contains(out, "  FAIL  permission denied on "+sock) || !strings.Contains(out, "group bwf") ||
		!strings.Contains(out, "  SKIP  Not checked: bwfd is not running") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

// TestDoctorStuckFix: when bwfd does not answer, the fix names what works
// on that system; the tray's Stop bwf only where the tray may lack it.
func TestDoctorStuckFix(t *testing.T) {
	for _, c := range []struct{ goos, role, want string }{
		{"windows", "device", "end bwfd in Task Manager"},
		{"darwin", "device", "end bwfd in Activity Monitor"},
		{"linux", "device", "Restart it: systemctl --user restart bwfd"},
		{"linux", "box", "Restart it: sudo systemctl restart bwfd"},
	} {
		if got := stuckFix(c.goos, c.role); !strings.Contains(got, c.want) {
			t.Errorf("%s %s: %q", c.goos, c.role, got)
		}
	}
}
