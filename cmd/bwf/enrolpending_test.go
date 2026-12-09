package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// An enrolment in progress ends with one obvious action (contracts §28.1.3).

func pendingFake(t *testing.T) (*localapitest.Server, map[string]string) {
	t.Helper()
	f := localapitest.New(t)
	f.Set("GET /v1/enrol", 200, localapi.DeviceEnrolment{State: "waiting_box", BoxName: "Home", DeviceName: "laptop",
		CreatedAt: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)})
	f.Set("POST /v1/enrol/forget", 204, nil)
	f.Set("POST /v1/enrol/cancel", 204, nil)
	return f, map[string]string{"BWF_SOCKET": f.Socket}
}

func posts(f *localapitest.Server, path string) []string {
	var out []string
	for _, c := range f.Calls() {
		if c.Method == "POST" && c.Path == path {
			out = append(out, c.Body)
		}
	}
	return out
}

func TestEnrolPendingAsks(t *testing.T) {
	const q = "This computer is still connecting to Home (since "
	// y: replace_pending is sent. The new link then asks for the words; n ends it.
	withTerminal(t, true)
	f, env := pendingFake(t)
	f.Set("POST /v1/enrol", 200, localapi.DeviceEnrolment{State: "confirm_needed", BoxName: "Home", DeviceName: "laptop", Words: "a b c d e f"})
	code, _, errs := runCLI(t, env, "y\nn\n", "connect", "abcde-fghij@x")
	if !strings.Contains(errs, q) || !strings.Contains(errs, "Cancel that and use the new code? [y/N]") {
		t.Errorf("no question: %q", errs)
	}
	if p := posts(f, "/v1/enrol"); len(p) != 1 || !strings.Contains(p[0], `"replace_pending":true`) {
		t.Errorf("y: posts %q (exit %d)", p, code)
	}

	// n: nothing is sent, exit 1.
	f, env = pendingFake(t)
	f.Set("POST /v1/enrol", 200, localapi.DeviceEnrolment{State: "confirm_needed"})
	code, _, _ = runCLI(t, env, "n\n", "connect", "abcde-fghij@x")
	if code != 1 || len(posts(f, "/v1/enrol")) != 0 {
		t.Errorf("n: exit %d, posts %q", code, posts(f, "/v1/enrol"))
	}

	// No terminal: the daemon's 409 text, exit 1, no question.
	withTerminal(t, false)
	f, env = pendingFake(t)
	f.Set("POST /v1/enrol", http.StatusConflict, localapi.ErrorBody{Error: "conflict",
		Message: "this computer is still connecting to Home (since 2026-12-08T10:00:00Z): to use a new code, cancel that first: bwf connect --cancel, or Cancel and start again in bwf"})
	code, _, errs = runCLI(t, env, "", "connect", "abcde-fghij@x")
	if code != 1 || !strings.Contains(errs, "still connecting to Home") || strings.Contains(errs, "[y/N]") {
		t.Errorf("no terminal: exit %d %q", code, errs)
	}
	if p := posts(f, "/v1/enrol"); len(p) != 1 || strings.Contains(p[0], "replace_pending") {
		t.Errorf("no terminal: posts %q", p)
	}
}

func TestForgetPending(t *testing.T) {
	f, env := pendingFake(t)
	code, out, errs := runCLI(t, env, "y\n", "connect", "--forget")
	if code != 0 || !strings.Contains(errs, "This computer is still connecting to Home (since ") || !strings.Contains(errs, "Cancel it? [y/N]") ||
		strings.Contains(errs, "Forget the server?") {
		t.Fatalf("exit %d %q %q", code, out, errs)
	}
	if !strings.Contains(out, "The connection was cancelled. To connect again, ask your server for a new code: bwf connect CODE") {
		t.Errorf("out %q", out)
	}
	if len(posts(f, "/v1/enrol/forget")) != 1 {
		t.Errorf("forget calls: %v", f.Calls())
	}
	// n: nothing is sent.
	f, env = pendingFake(t)
	if code, _, _ := runCLI(t, env, "n\n", "connect", "--forget"); code != 1 || len(posts(f, "/v1/enrol/forget")) != 0 {
		t.Errorf("n: exit %d, calls %v", code, f.Calls())
	}
	// enrol status says how to start again.
	_, env = pendingFake(t)
	if code, out, _ := runCLI(t, env, "", "connect", "status"); code != 0 || !strings.Contains(out, "Connecting to Home: it connects as soon as Home is online. If it does not, ask the server for a new code and start again: bwf connect --cancel") {
		t.Errorf("status: %d %q", code, out)
	}
}
