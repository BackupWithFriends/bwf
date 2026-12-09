package main

// bwf device add returns at once; --wait waits; --expires (contracts §29).

import (
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/localapi/localapitest"
)

func addFake(t *testing.T, life time.Duration) (*localapitest.Server, map[string]string) {
	t.Helper()
	f := localapitest.New(t)
	at := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	f.Set("POST /v1/devices", 200, localapi.Enrolment{ID: "e1", Name: "Laptop A", State: localapi.EnrolWaiting,
		Code: "bwfdev1:ibaueq2eivdeoscjjjfuytkoj5ifcustkrkvmv2ylfnfwxc5lzpq@rv.example.org", CreatedAt: at, ExpiresAt: at.Add(life), HomeOnly: true})
	return f, map[string]string{"BWF_SOCKET": f.Socket}
}

func calls(f *localapitest.Server, method, path string) []string {
	var out []string
	for _, c := range f.Calls() {
		if c.Method == method && c.Path == path {
			out = append(out, c.Body)
		}
	}
	return out
}

func TestDeviceAddReturnsAtOnce(t *testing.T) {
	f, env := addFake(t, 24*time.Hour)
	code, out, errs := runCLI(t, env, "", "device", "add", "Laptop A", "--home-only")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	for _, want := range []string{
		"Device code for Laptop A: bwfdev1:ibaueq2eivdeoscjjjfuytkoj5ifcustkrkvmv2ylfnfwxc5lzpq@rv.example.org\n",
		"(in 24 hours).\n",
		"Copies: ",
		"Storage limit: none.\n",
		"On the laptop, choose \"Connect to a box…\" in the bwf tray menu and paste the code, or run: bwf enrol bwfdev1:ibaueq2eivdeoscjjjfuytkoj5ifcustkrkvmv2ylfnfwxc5lzpq@rv.example.org\n",
		"The laptop joins as soon as it uses the code; bwf status then shows it here. Until then anyone with the code can use it: keep it private, or cancel it with: bwf device cancel \"Laptop A\"\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
	if strings.Contains(out, "Waiting") || len(calls(f, "GET", "/v1/devices/enrolments/e1")) != 0 {
		t.Errorf("it waited: %q", out)
	}
	if p := calls(f, "POST", "/v1/devices"); len(p) != 1 || strings.Contains(p[0], "expires_seconds") {
		t.Errorf("posts %q", p)
	}
	// --no-wait is still accepted.
	if code, _, errs := runCLI(t, env, "", "device", "add", "Laptop A", "--home-only", "--no-wait"); code != 0 {
		t.Errorf("--no-wait: %d %q", code, errs)
	}
	// --json prints the enrolment, as --json --no-wait did.
	code, out, _ = runCLI(t, env, "", "device", "add", "Laptop A", "--home-only", "--json")
	if code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "{") || !strings.Contains(out, `"code": "bwfdev1:ibaueq2eivdeoscjjjfuytkoj5ifcustkrkvmv2ylfnfwxc5lzpq@rv.example.org"`) {
		t.Errorf("--json: %d %q", code, out)
	}
}

func TestDeviceAddExpires(t *testing.T) {
	f, env := addFake(t, 90*time.Minute)
	code, out, errs := runCLI(t, env, "", "device", "add", "Laptop A", "--home-only", "--expires", "90m")
	if code != 0 || !strings.Contains(out, "(in 1 hour 30 minutes).") {
		t.Fatalf("exit %d %q %q", code, out, errs)
	}
	if p := calls(f, "POST", "/v1/devices"); len(p) != 1 || !strings.Contains(p[0], `"expires_seconds":5400`) {
		t.Errorf("posts %q", p)
	}
	for _, v := range []string{"10m", "24h"} {
		if code, _, errs := runCLI(t, env, "", "device", "add", "Laptop A", "--home-only", "--expires", v); code != 0 {
			t.Errorf("--expires %s: %d %q", v, code, errs)
		}
	}
	f.ResetCalls()
	for _, v := range []string{"9m", "25h", "1d", "soon", "-1h"} {
		code, _, errs := runCLI(t, env, "", "device", "add", "Laptop A", "--home-only", "--expires", v)
		if code != 2 || !strings.Contains(errs, "--expires: give a time from 10m to 24h, like 30m, 1h or 24h") {
			t.Errorf("--expires %s: %d %q", v, code, errs)
		}
	}
	if code, _, errs := runCLI(t, env, "", "device", "add", "Laptop A", "--wait", "--no-wait"); code != 2 || !strings.Contains(errs, "give --wait or --no-wait, not both") {
		t.Errorf("--wait --no-wait: %d %q", code, errs)
	}
	if p := calls(f, "POST", "/v1/devices"); len(p) != 0 {
		t.Errorf("a refused flag still posted: %q", p)
	}
}

func TestDeviceAddWait(t *testing.T) {
	oldPoll, oldJoin := enrolPoll, joinWait
	t.Cleanup(func() { enrolPoll, joinWait = oldPoll, oldJoin })
	enrolPoll = time.Millisecond
	f, env := addFake(t, 24*time.Hour)
	f.Set("GET /v1/devices/enrolments/e1", 200, localapi.Enrolment{ID: "e1", Name: "Laptop A", State: localapi.EnrolDone, DeviceID: "d1",
		PublicKey: "pk", Words: "one two three four five six", OS: "linux", Arch: "amd64", Software: "bwf 1"})
	f.Set("GET /v1/devices/d1", 200, localapi.Device{ID: "d1", Name: "Laptop A", Connection: localapi.DeviceConnected})
	code, out, errs := runCLI(t, env, "", "device", "add", "Laptop A", "--home-only", "--wait")
	if code != 0 {
		t.Fatalf("exit %d %q %q", code, out, errs)
	}
	for _, want := range []string{"Waiting for the laptop to use the code", "Laptop A joined: linux/amd64, bwf 1.",
		"Its words: one two three four five six (the laptop shows the same).", "Laptop A is connected."} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
	if strings.Contains(errs, "[y/N]") {
		t.Errorf("it asked: %q", errs)
	}

	// Joined, never connected: it stops after joinWait and says where to look.
	joinWait = 0
	f.Set("GET /v1/devices/d1", 200, localapi.Device{ID: "d1", Name: "Laptop A", Connection: localapi.DeviceNeverConnected})
	if code, out, _ := runCLI(t, env, "", "device", "add", "Laptop A", "--home-only", "--wait"); code != 0 ||
		!strings.Contains(out, `Laptop A joined but has not connected yet. See it with: bwf device show "Laptop A"`) {
		t.Errorf("not connected: %d %q", code, out)
	}

	// The code expires unused: exit 1.
	f.Set("GET /v1/devices/enrolments/e1", 200, localapi.Enrolment{ID: "e1", Name: "Laptop A", State: localapi.EnrolExpired})
	if code, _, errs := runCLI(t, env, "", "device", "add", "Laptop A", "--home-only", "--wait"); code != 1 ||
		!strings.Contains(errs, "the device code for Laptop A expired before a laptop used it; make a new one") {
		t.Errorf("expired: %d %q", code, errs)
	}

	// bwfd restarted and forgot the outcome: the device list has it.
	f.SetError("GET /v1/devices/enrolments/e1", 404, "not_found", "no such enrolment")
	f.Set("GET /v1/devices", 200, localapi.DeviceList{Devices: []localapi.Device{{ID: "d1", Name: "Laptop A"}}})
	f.Set("GET /v1/devices/d1", 200, localapi.Device{ID: "d1", Name: "Laptop A", Connection: localapi.DeviceConnected})
	if code, out, errs := runCLI(t, env, "", "device", "add", "Laptop A", "--home-only", "--wait"); code != 0 || !strings.Contains(out, "Laptop A is connected.") {
		t.Errorf("after a restart: %d %q %q", code, out, errs)
	}
}

func TestDeviceConfirmGone(t *testing.T) {
	f := localapitest.New(t)
	// Without a name, as the old command was used: nothing to do.
	code, out, _ := runCLI(t, map[string]string{"BWF_SOCKET": f.Socket}, "", "device", "confirm")
	if code != 0 || !strings.Contains(out, "Confirmation is no longer needed: a laptop joins this box as soon as it uses its code.") {
		t.Errorf("%d %q", code, out)
	}
	// An unknown name is an error, not "nothing needed".
	f.Set("GET /v1/devices/Laptop B", 404, map[string]any{"error": map[string]any{"code": "not_found", "message": "no device Laptop B"}})
	if code, out, _ := runCLI(t, map[string]string{"BWF_SOCKET": f.Socket}, "", "device", "confirm", "Laptop B"); code == 0 {
		t.Errorf("unknown device: %d %q", code, out)
	}
	// An ordinary device: no confirmation, nothing sent.
	f.Set("GET /v1/devices/Laptop A", 200, localapi.Device{ID: "d1", Name: "Laptop A"})
	if code, out, _ := runCLI(t, map[string]string{"BWF_SOCKET": f.Socket}, "", "device", "confirm", "Laptop A"); code != 0 ||
		out != "Laptop A needs no confirmation: a laptop joins this box as soon as it uses its code.\n" {
		t.Errorf("ordinary: %d %q", code, out)
	}
	if b := calls(f, "POST", "/v1/devices/d1/confirm"); len(b) != 0 {
		t.Errorf("sent %v", b)
	}
}

// TestDeviceConfirmReattach: a laptop that continues an earlier set is
// confirmed with y, after the words are shown (contracts §29.12).
func TestDeviceConfirmReattach(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	dv := localapi.Device{ID: "d1", Name: "Laptop A", OS: "windows", Arch: "amd64", Software: "bwf 1", Words: "one two three four five six",
		ConfirmNeeded: true, ContinuesSet: "Laptop A", ConfirmBy: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)}
	f.Set("GET /v1/devices/Laptop A", 200, dv)
	f.Set("POST /v1/devices/d1/confirm", 200, localapi.Device{ID: "d1", Name: "Laptop A"})
	code, out, errs := runCLI(t, env, "n\n", "device", "confirm", "Laptop A")
	if code != 1 || !strings.Contains(out, "Its words: one two three four five six") || !strings.Contains(errs, "[y/N]") ||
		!strings.Contains(out, `bwf device revoke "Laptop A"`) || len(calls(f, "POST", "/v1/devices/d1/confirm")) != 0 {
		t.Fatalf("n: %d %q %q", code, out, errs)
	}
	code, out, errs = runCLI(t, env, "y\n", "device", "confirm", "Laptop A")
	if code != 0 || !strings.Contains(out, "Laptop A is confirmed. It continues the set Laptop A.") {
		t.Fatalf("y: %d %q %q", code, out, errs)
	}
	if b := calls(f, "POST", "/v1/devices/d1/confirm"); len(b) != 1 || !strings.Contains(b[0], `"words_match":true`) {
		t.Errorf("sent %v", b)
	}
}

func TestLifeText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		24 * time.Hour: "24 hours", time.Hour: "1 hour", 10 * time.Minute: "10 minutes",
		90 * time.Minute: "1 hour 30 minutes", 61 * time.Minute: "1 hour 1 minute", 24*time.Hour - 2*time.Second: "24 hours",
	} {
		if got := lifeText(d); got != want {
			t.Errorf("lifeText(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestEnrolReturnsAtOnce: bwf enrol CODE shows the words for information
// and returns; nothing asks, nothing confirms (contracts §29).
func TestEnrolReturnsAtOnce(t *testing.T) {
	f := localapitest.New(t)
	f.SetError("GET /v1/enrol", 404, "not_found", "this device is not enrolled with a box (bwf enrol CODE)")
	f.Set("POST /v1/enrol", 200, localapi.DeviceEnrolment{State: localapi.LinkWaitingBox, BoxName: "Home", DeviceName: "Laptop A",
		Words: "one two three four five six"})
	withTerminal(t, true)
	code, out, errs := runCLI(t, map[string]string{"BWF_SOCKET": f.Socket}, "", "enrol", "bwfdev1:x@h")
	if code != 0 || strings.Contains(errs, "[y/N]") {
		t.Fatalf("exit %d %q %q", code, out, errs)
	}
	for _, want := range []string{"Box: Home\n", "This device is called: Laptop A\n",
		"Words: one two three four five six (the box shows the same on this device's page)\n",
		"This device joined Home and connects by itself within a minute or two. Check with: bwf enrol status\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
	for _, c := range f.Calls() {
		if c.Path == "/v1/enrol/confirm" {
			t.Error("it confirmed")
		}
	}
}

// TestJoinNoticeCLI: bwf status shows a device's join notice with the way
// to hide it; bwf device dismiss hides it (contracts §29).
func TestJoinNoticeCLI(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	notice := localapi.JoinNoticeText("Laptop X", "windows", "amd64", "2026-12-09 10:00")
	f.Set("GET /v1/status", 200, localapi.Status{Role: "box", Sets: []localapi.Set{}, Warnings: []localapi.Warning{},
		Devices: []localapi.Device{{ID: "d1", Name: "Laptop X", JoinNotice: notice}}})
	code, out, errs := runCLI(t, env, "", "status")
	want := `  notice: Laptop X (windows/amd64) connected on 2026-12-09 10:00. Not yours? Remove it: bwf device revoke "Laptop X". Yours? Hide this: bwf device dismiss "Laptop X"` + "\n"
	if code != 0 || !strings.Contains(out, want) {
		t.Errorf("status: %d %q %q", code, out, errs)
	}
	f.Set("PUT /v1/devices/Laptop X", 200, localapi.Device{ID: "d1", Name: "Laptop X"})
	code, out, errs = runCLI(t, env, "", "device", "dismiss", "Laptop X")
	if code != 0 || out != "The notice that Laptop X joined is hidden. bwf device list still shows it.\n" {
		t.Errorf("dismiss: %d %q %q", code, out, errs)
	}
	if b := calls(f, "PUT", "/v1/devices/Laptop X"); len(b) != 1 || !strings.Contains(b[0], `"dismiss_join_notice":true`) {
		t.Errorf("sent %v", b)
	}
}
