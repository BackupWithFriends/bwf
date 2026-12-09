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
		"On the laptop, choose \"Connect to a box…\" in the bwf tray menu and type the code, or run: bwf enrol bwfdev1:ibaueq2eivdeoscjjjfuytkoj5ifcustkrkvmv2ylfnfwxc5lzpq@rv.example.org\n",
		"When the laptop shows six words, confirm them here with: bwf device confirm \"Laptop A\" (or on the Devices page of the web UI).\n",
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
	old := enrolPoll
	t.Cleanup(func() { enrolPoll = old })
	enrolPoll = time.Millisecond
	f, env := addFake(t, 24*time.Hour)
	f.Set("GET /v1/devices/enrolments/e1", 200, localapi.Enrolment{ID: "e1", Name: "Laptop A", State: localapi.EnrolConfirmNeeded,
		PublicKey: "pk", Words: "one two three four five six", OS: "linux", Arch: "amd64", Software: "bwf 1"})
	f.Set("POST /v1/devices/enrolments/e1/confirm", 200, localapi.Device{ID: "d1", Name: "Laptop A", SetID: "s1234567890"})
	code, out, errs := runCLI(t, env, "y\n", "device", "add", "Laptop A", "--home-only", "--wait")
	if code != 0 {
		t.Fatalf("exit %d %q %q", code, out, errs)
	}
	if !strings.Contains(out, "Waiting for the device to answer") || !strings.Contains(out, "Its words: one two three four five six") ||
		!strings.Contains(errs, "Does the device show exactly these six words? [y/N]") || !strings.Contains(out, "Laptop A is added") {
		t.Errorf("out %q, errs %q", out, errs)
	}
	if p := calls(f, "POST", "/v1/devices/enrolments/e1/confirm"); len(p) != 1 || !strings.Contains(p[0], `"words_match":true`) {
		t.Errorf("confirm posts %q", p)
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
