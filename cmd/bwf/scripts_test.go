package main

// bwf for scripts and agents (contracts §31): the connection code and the
// invite on stdin, --json, --timeout, set run --wait, restore status, and
// the clear refusals.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

const testCode = "bwfdev1:ibaueq2eivdeoscjjjfuytkoj5ifcustkrkvmv2ylfnfwxc5lzpq@rv.example.org"

func fast(t *testing.T) {
	t.Helper()
	oldE, oldP := enrolPoll, pollInterval
	t.Cleanup(func() { enrolPoll, pollInterval = oldE, oldP })
	enrolPoll, pollInterval = time.Millisecond, 4*time.Millisecond
}

func jsonReply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func TestConnectCodeOnStdin(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	f.Set("GET /v1/enrol", 200, localapi.DeviceEnrolment{State: localapi.LinkNone})
	f.Set("POST /v1/enrol", 200, localapi.DeviceEnrolment{State: localapi.LinkWaitingBox, BoxName: "Home", DeviceName: "Laptop"})
	for _, c := range []struct {
		name     string
		args     []string
		stdin    string
		terminal bool
		code     int
	}{
		{"dash", []string{"connect", "-"}, testCode + "\n", true, 0},
		{"no argument, a pipe", []string{"connect"}, "  " + testCode + "\n", false, 0},
		{"argument", []string{"connect", testCode}, "", true, 0},
		{"no argument, a terminal", []string{"connect"}, "", true, 2},
		{"empty input", []string{"connect", "-"}, "\n", false, 2},
	} {
		withTerminal(t, c.terminal)
		before := len(calls(f, "POST", "/v1/enrol"))
		code, out, errs := runCLI(t, env, c.stdin, c.args...)
		if code != c.code {
			t.Errorf("%s: exit %d %q %q", c.name, code, out, errs)
			continue
		}
		got := calls(f, "POST", "/v1/enrol")
		if c.code == 0 && (len(got) != before+1 || !strings.Contains(got[len(got)-1], testCode) || strings.Contains(got[len(got)-1], " ")) {
			t.Errorf("%s: posted %q", c.name, got)
		}
		if c.code != 0 && len(got) != before {
			t.Errorf("%s: posted %q", c.name, got)
		}
	}
}

func inviteFake(t *testing.T) (*localapitest.Server, map[string]string) {
	t.Helper()
	f := localapitest.New(t)
	at := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	f.Set("POST /v1/invites", 200, localapi.InviteInfo{ID: "i1", Invite: "bwf1:SECRET", Kind: "pair", QuotaBytes: 5 << 30,
		ExpiresAt: at, State: localapi.InviteWaiting})
	return f, map[string]string{"BWF_SOCKET": f.Socket}
}

func TestInviteJSON(t *testing.T) {
	_, env := inviteFake(t)
	code, out, errs := runCLI(t, env, "", "invite", "--quota", "5G", "--json")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d %q", code, errs)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil || strings.Count(out, "}\n") != 1 {
		t.Fatalf("not one JSON object: %q %v", out, err)
	}
	if got["invite"] != "bwf1:SECRET" || got["id"] != "i1" || got["expires_at"] != "2026-12-09T14:00:00Z" {
		t.Errorf("fields: %v", got)
	}
	if code, _, _ := runCLI(t, env, "", "invite", "--quota", "5G", "--json", "--wait"); code != 2 {
		t.Errorf("--json --wait: exit %d", code)
	}
}

// flagWriter records what was written, and by whom it was read when the
// daemon was asked about the invite.
type flagWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *flagWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *flagWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestInviteWaitPrintsFirstAndTimesOut(t *testing.T) {
	fast(t)
	f, env := inviteFake(t)
	out := &flagWriter{}
	seenAtFirstPoll := make(chan string, 1)
	f.Handle("GET /v1/invites/i1", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		select {
		case seenAtFirstPoll <- out.String():
		default:
		}
		jsonReply(w, localapi.InviteInfo{ID: "i1", State: localapi.InviteWaiting})
	})
	var errb strings.Builder
	c := &cli{getenv: func(k string) string { return env[k] }, stdin: strings.NewReader(""), out: out, errw: &errb}
	code := c.exec([]string{"invite", "--quota", "5G", "--wait", "--timeout", "100ms"})
	if code != exitTimeout || !strings.Contains(errb.String(), "timed out after 100ms waiting for your friend") {
		t.Fatalf("exit %d %q", code, errb.String())
	}
	if seen := <-seenAtFirstPoll; !strings.Contains(seen, "bwf1:SECRET") {
		t.Errorf("the invite was not printed before the first poll: %q", seen)
	}
	// --timeout without --wait is refused.
	if code, _, _ := runCLI(t, env, "", "invite", "--quota", "5G", "--timeout", "1m"); code != 2 {
		t.Errorf("--timeout alone: exit %d", code)
	}
}

func TestAcceptJSON(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	p := localapi.Partner{ID: "p1", Name: "Alice", DisplayName: "Alice", VerificationPhrase: "one two three four five six", Connection: localapi.Connected}
	f.Set("POST /v1/accept", 200, p)
	f.Set("GET /v1/partners/p1", 200, p)
	code, out, errs := runCLI(t, env, "bwf1:SECRET\n", "accept", "-", "--quota", "5G", "--json")
	var got map[string]any
	if code != 0 || errs != "" || json.Unmarshal([]byte(out), &got) != nil || !strings.HasPrefix(out, "{") || !strings.HasSuffix(out, "}\n") {
		t.Fatalf("exit %d %q %q", code, out, errs)
	}
	if got["name"] != "Alice" || got["id"] != "p1" || got["verification_phrase"] != "one two three four five six" || got["connection"] != localapi.Connected {
		t.Errorf("fields: %v", got)
	}
	// --no-wait: the same single object, at once.
	code, out, _ = runCLI(t, env, "bwf1:SECRET\n", "accept", "--quota", "5G", "--json", "--no-wait")
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil {
		t.Errorf("--no-wait: %d %q", code, out)
	}
}

func TestClientAddWaitTimeout(t *testing.T) {
	fast(t)
	f, env := addFake(t, time.Hour)
	f.Set("GET /v1/devices/enrolments/e1", 200, localapi.Enrolment{ID: "e1", Name: "Client A", State: localapi.EnrolWaiting})
	code, out, errs := runCLI(t, env, "", "client", "add", "Client A", "--home-only", "--wait", "--timeout", "50ms")
	if code != exitTimeout || !strings.Contains(errs, "timed out after 50ms waiting for the client to use the connection code") {
		t.Fatalf("exit %d %q %q", code, out, errs)
	}
	if !strings.Contains(out, "Connection code for Client A: "+testCode) {
		t.Errorf("the code was not printed first: %q", out)
	}
}

func TestSetRunWait(t *testing.T) {
	fast(t)
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		final localapi.SetRun
		args  []string
		code  int
		out   string
		errs  string
	}{
		{"done", localapi.SetRun{State: localapi.RunIdle, LastRunAt: t0.Add(time.Hour), LastSuccessAt: t0.Add(time.Hour)}, nil, 0, `Backup of "Docs" done.`, ""},
		{"failed", localapi.SetRun{State: localapi.RunIdle, LastRunAt: t0.Add(time.Hour), LastError: "repository is locked"}, nil, 1, "", "failed: repository is locked"},
		{"did not run", localapi.SetRun{State: localapi.RunIdle, LastRunAt: t0}, nil, 1, "", "did not run"},
		{"json", localapi.SetRun{State: localapi.RunIdle, LastRunAt: t0.Add(time.Hour), LastSuccessAt: t0.Add(time.Hour)}, []string{"--json"}, 0, `"last_success_at"`, ""},
		{"timeout", localapi.SetRun{State: localapi.RunRunning, LastRunAt: t0.Add(time.Hour)}, []string{"--timeout", "50ms"}, exitTimeout, "", "timed out after 50ms waiting for the backup of \"Docs\""},
	} {
		f := localapitest.New(t)
		env := map[string]string{"BWF_SOCKET": f.Socket}
		var gets atomic.Int32
		f.Handle("GET /v1/sets/Docs", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			s := localapi.Set{ID: "0123456789abcdef0123456789abcdef", Label: "Docs", Destinations: []localapi.SetDestination{}}
			switch n := gets.Add(1); {
			case n == 1:
				s.Run = localapi.SetRun{State: localapi.RunIdle, LastRunAt: t0}
			case n < 4:
				s.Run = localapi.SetRun{State: localapi.RunRunning, LastRunAt: t0.Add(time.Hour)}
			default:
				s.Run = c.final
			}
			jsonReply(w, s)
		})
		f.Set("POST /v1/sets/Docs/run", 200, localapi.Set{ID: "0123456789abcdef0123456789abcdef", Label: "Docs", Destinations: []localapi.SetDestination{},
			Run: localapi.SetRun{State: localapi.RunWaiting, LastRunAt: t0}})
		code, out, errs := runCLI(t, env, "", append([]string{"set", "run", "Docs", "--wait"}, c.args...)...)
		if code != c.code || !strings.Contains(out, c.out) || !strings.Contains(errs, c.errs) {
			t.Errorf("%s: exit %d %q %q", c.name, code, out, errs)
		}
	}
	// Without --wait nothing is polled and the text is the old one.
	f := localapitest.New(t)
	f.Set("POST /v1/sets/Docs/run", 200, localapi.Set{ID: "0123456789abcdef0123456789abcdef", Label: "Docs", Destinations: []localapi.SetDestination{}})
	code, out, _ := runCLI(t, map[string]string{"BWF_SOCKET": f.Socket}, "", "set", "run", "Docs")
	if code != 0 || !strings.Contains(out, "started. Follow it with") || len(calls(f, "GET", "/v1/sets/Docs")) != 0 {
		t.Errorf("no --wait: %d %q", code, out)
	}
}

func TestSetFetchAndRestoreTimeout(t *testing.T) {
	fast(t)
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	f.Set("POST /v1/sets/Docs/fetch", 200, localapi.FetchJob{ID: "j1", Kind: "fetch", State: localapi.FetchRunning})
	f.Set("GET /v1/fetches/j1", 200, localapi.FetchJob{ID: "j1", Kind: "fetch", State: localapi.FetchRunning})
	f.Set("POST /v1/sets/Docs/restore", 200, localapi.RestoreJob{ID: "r1", State: localapi.RestoreRunning, From: "local", Target: "/t"})
	f.Set("GET /v1/restores/r1", 200, localapi.RestoreJob{ID: "r1", State: localapi.RestoreRunning, From: "local", Target: "/t"})
	for _, args := range [][]string{
		{"set", "fetch", "Docs", "--from", "Bob", "--wait", "--timeout", "30ms"},
		{"restore", "Docs", "--target", "/t", "--wait", "--timeout", "30ms"},
	} {
		code, _, errs := runCLI(t, env, "", args...)
		if code != exitTimeout || !strings.Contains(errs, "timed out after 30ms") {
			t.Errorf("%v: exit %d %q", args, code, errs)
		}
	}
	if code, _, _ := runCLI(t, env, "", "restore", "Docs", "--target", "/t", "--timeout", "30ms"); code != 2 {
		t.Errorf("--timeout without --wait: %d", code)
	}
	if code, _, _ := runCLI(t, env, "", "restore", "Docs", "--target", "/t", "--wait", "--timeout", "soon"); code != 2 {
		t.Errorf("bad --timeout: %d", code)
	}
}

func TestBackupNowWaitRefusals(t *testing.T) {
	fast(t)
	for _, c := range []struct {
		name string
		link localapi.DeviceEnrolment
		want string
	}{
		{"awaiting confirm", localapi.DeviceEnrolment{State: localapi.LinkActive, BoxName: "Home", DeviceName: "Laptop", AwaitingConfirm: true}, "waiting for Home to confirm this computer"},
		{"waiting for the server", localapi.DeviceEnrolment{State: localapi.LinkWaitingBox, BoxName: "Home"}, "not connected to Home yet"},
		{"no server", localapi.DeviceEnrolment{State: localapi.LinkNone}, "not connected to a server yet"},
	} {
		f := localapitest.New(t)
		env := map[string]string{"BWF_SOCKET": f.Socket}
		f.Set("GET /v1/device", 200, localapi.DeviceSelf{Link: c.link, Sources: []string{}, Excludes: []string{}, Warnings: []localapi.Warning{}})
		start := time.Now()
		code, out, errs := runCLI(t, env, "", "backup", "now", "--wait")
		if code != 1 || out != "" || !strings.Contains(errs, c.want) || time.Since(start) > 2*time.Second {
			t.Errorf("%s: exit %d %q %q", c.name, code, out, errs)
		}
		if len(calls(f, "POST", "/v1/device/run")) != 0 {
			t.Errorf("%s: a run was started", c.name)
		}
	}
	// Without --wait the old answer stays.
	f := localapitest.New(t)
	f.Set("GET /v1/device/history", 200, localapi.DeviceHistory{Runs: []localapi.DeviceRun{}})
	f.Set("POST /v1/device/run", 200, localapi.DeviceRunInfo{State: localapi.DeviceRunWaiting})
	if code, out, _ := runCLI(t, map[string]string{"BWF_SOCKET": f.Socket}, "", "backup", "now"); code != 0 || !strings.Contains(out, "waits for the server") {
		t.Errorf("no --wait: %d %q", code, out)
	}
}

func TestBackupNowWaitTimeout(t *testing.T) {
	fast(t)
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	f.Set("GET /v1/device", 200, localapi.DeviceSelf{Link: localapi.DeviceEnrolment{State: localapi.LinkActive, BoxName: "Home"},
		Sources: []string{}, Excludes: []string{}, Warnings: []localapi.Warning{}})
	f.Set("GET /v1/device/history", 200, localapi.DeviceHistory{Runs: []localapi.DeviceRun{}})
	f.Set("POST /v1/device/run", 200, localapi.DeviceRunInfo{State: localapi.DeviceRunRunning})
	code, _, errs := runCLI(t, env, "", "backup", "now", "--wait", "--timeout", "30ms")
	if code != exitTimeout || !strings.Contains(errs, "timed out after 30ms waiting for the backup") {
		t.Errorf("exit %d %q", code, errs)
	}
}

func TestRestoreStatus(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	jobs := []localapi.RestoreJob{
		{ID: "r2", State: localapi.RestoreFailed, From: "Bob", Target: "/t2", StartedAt: at, EndedAt: at.Add(time.Minute), Error: "boom"},
		{ID: "r1", State: localapi.RestoreDone, From: "local", Target: "/t1", StartedAt: at.Add(-time.Hour), Files: 3, Bytes: 2048},
	}
	f.Set("GET /v1/restores", 200, localapi.RestoreList{Restores: jobs})
	f.Set("GET /v1/restores/r2", 200, jobs[0])
	code, out, errs := runCLI(t, env, "", "restore", "status")
	if code != 0 || !strings.Contains(out, "r2") || !strings.Contains(out, "failed") || !strings.Contains(out, "Bob") || !strings.Contains(out, "/t1") {
		t.Fatalf("list: %d %q %q", code, out, errs)
	}
	var l localapi.RestoreList
	code, out, _ = runCLI(t, env, "", "restore", "status", "--json")
	if code != 0 || json.Unmarshal([]byte(out), &l) != nil || len(l.Restores) != 2 || l.Restores[0].ID != "r2" {
		t.Errorf("list --json: %d %q", code, out)
	}
	code, out, _ = runCLI(t, env, "", "restore", "status", "r2")
	if code != 0 || !strings.Contains(out, "Restore r2: failed") || !strings.Contains(out, "error    boom") {
		t.Errorf("one: %d %q", code, out)
	}
	var j localapi.RestoreJob
	if code, out, _ = runCLI(t, env, "", "restore", "status", "r2", "--json"); code != 0 || json.Unmarshal([]byte(out), &j) != nil || j.ID != "r2" {
		t.Errorf("one --json: %d %q", code, out)
	}
	f.Set("GET /v1/restores", 200, localapi.RestoreList{Restores: []localapi.RestoreJob{}})
	if _, out, _ = runCLI(t, env, "", "restore", "status"); !strings.Contains(out, "No restores") {
		t.Errorf("empty: %q", out)
	}
}

func TestClientRestoreRefusesFrom(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	f.Set("POST /v1/device/restore", 200, localapi.RestoreJob{ID: "r1", State: localapi.RestoreRunning, From: "box", Target: "/t"})
	code, _, errs := runCLI(t, env, "", "restore", "--from", "Bob", "--target", "/t")
	if code != 1 || !strings.Contains(errs, "restores only from its server, not from Bob") {
		t.Errorf("exit %d %q", code, errs)
	}
	if len(calls(f, "POST", "/v1/device/restore")) != 0 {
		t.Error("a restore was started")
	}
	if code, _, errs := runCLI(t, env, "", "restore", "--target", "/t"); code != 0 {
		t.Errorf("without --from: %d %q", code, errs)
	}
}

func TestHomeOnlyNote(t *testing.T) {
	const note = "stay on this server only"
	for _, c := range []struct {
		name     string
		terminal bool
		extra    []string
		want     bool
	}{
		{"no terminal", false, nil, true},
		{"no terminal, json", false, []string{"--json"}, true},
		{"terminal, json", true, []string{"--json"}, true},
		{"home-only given", false, []string{"--home-only"}, false},
		{"to given", false, []string{"--to", "bob"}, false},
	} {
		f, env := setFake(t)
		withTerminal(t, c.terminal)
		code, out, errs := runCLI(t, env, "", append([]string{"set", "create", "--label", "Docs", "--source", "/srv/docs"}, c.extra...)...)
		if code != 0 || strings.Contains(out, note) && c.extra != nil && c.extra[0] == "--json" || strings.Contains(errs, note) != c.want {
			t.Errorf("set create %s: %d %q %q", c.name, code, out, errs)
		}
		_ = f
	}
	// A terminal with friends: asked, so no note.
	_, env := setFake(t)
	withTerminal(t, true)
	if _, _, errs := runCLI(t, env, "\n", "set", "create", "--label", "Docs", "--source", "/srv/docs"); strings.Contains(errs, "stay on this server only") {
		t.Errorf("asked, still noted: %q", errs)
	}
	// client add, no terminal.
	f, env := addFake(t, time.Hour)
	withTerminal(t, false)
	code, out, errs := runCLI(t, env, "", "client", "add", "Client A")
	if code != 0 || !strings.Contains(errs, note) || !strings.Contains(errs, "bwf set edit") || strings.Contains(out, "note:") {
		t.Errorf("client add: %d %q %q", code, out, errs)
	}
	if p := calls(f, "POST", "/v1/devices"); len(p) != 1 || !strings.Contains(p[0], `"home_only":true`) {
		t.Errorf("behaviour changed: %q", p)
	}
	if code, _, errs := runCLI(t, env, "", "client", "add", "Client A", "--home-only"); code != 0 || errs != "" {
		t.Errorf("--home-only: %d %q", code, errs)
	}
}
