package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/web"
)

// TestWebACMECommand: bwf web acme against a real bwfd serving the UI. The
// certificate authority is an unreachable loopback address, so the
// attempt fails at once without leaving the host.
func TestWebACMECommand(t *testing.T) {
	kdf := web.KDFParams{MemoryKiB: 64, Time: 1, Threads: 1}
	sock, _ := startDaemonWith(t, func(c *daemon.Config) {
		c.WebUI, c.WebAddr, c.WebHostname, c.WebKDF = true, "127.0.0.1:0", "testbox", &kdf
	})
	env := map[string]string{"BWF_SOCKET": sock}

	code, out, _ := runCLI(t, env, "", "web", "acme")
	if code != 0 || !strings.Contains(out, "Let's Encrypt    off") {
		t.Fatalf("web acme while off: %d %q", code, out)
	}
	if code, _, errOut := runCLI(t, env, "", "web", "acme", "--accept-terms"); code != 2 || !strings.Contains(errOut, "give the name") {
		t.Errorf("flags without a name: %d %q", code, errOut)
	}
	code, _, errOut := runCLI(t, env, "", "web", "acme", "box.example.org", "--directory", "https://127.0.0.1:1/dir")
	if code != 1 || !strings.Contains(errOut, "accept_terms") {
		t.Errorf("without --accept-terms: %d %q", code, errOut)
	}
	code, out, errOut = runCLI(t, env, "", "web", "acme", "box.example.org", "--challenge", "http-01",
		"--directory", "https://127.0.0.1:1/dir", "--email", "me@example.org", "--accept-terms")
	if code != 0 || !strings.Contains(out, "Let's Encrypt    box.example.org (challenge http-01)") ||
		!strings.Contains(out, "authority      https://127.0.0.1:1/dir") {
		t.Fatalf("web acme NAME: %d %q %q", code, out, errOut)
	}
	// The attempt fails (nothing listens on port 1): bwf web shows it.
	var a *localapi.ACMEStatus
	for i := 0; ; i++ {
		_, out, _ = runCLI(t, env, "", "web", "acme", "--json")
		a = nil
		json.Unmarshal([]byte(out), &a)
		if a != nil && a.State == localapi.ACMEStateFailed {
			break
		}
		if i > 200 {
			t.Fatalf("no failed attempt: %s", out)
		}
		time.Sleep(25 * time.Millisecond)
	}
	_, out, _ = runCLI(t, env, "", "web")
	if !strings.Contains(out, "problem        ") || !strings.Contains(out, "self-signed certificate meanwhile") {
		t.Errorf("web status lacks the Let's Encrypt problem:\n%s", out)
	}
	code, out, _ = runCLI(t, env, "", "web", "acme", "off")
	if code != 0 || !strings.Contains(out, "Let's Encrypt    off") {
		t.Errorf("web acme off: %d %q", code, out)
	}
	if code, _, _ := runCLI(t, env, "", "web", "acme", "a.example", "b.example"); code != 2 {
		t.Errorf("two names: %d", code)
	}
}
