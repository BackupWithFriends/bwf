package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/web"
)

// TestWebCommands: bwf web and the web flags of bwf settings against a
// real bwfd serving the UI on 127.0.0.1.
func TestWebCommands(t *testing.T) {
	kdf := web.KDFParams{MemoryKiB: 64, Time: 1, Threads: 1}
	sock, _ := startDaemonWith(t, func(c *daemon.Config) {
		c.WebUI, c.WebAddr, c.WebHostname, c.WebKDF = true, "127.0.0.1:0", "testbox", &kdf
	})
	env := map[string]string{"BWF_SOCKET": sock}

	code, out, errOut := runCLI(t, env, "", "web", "token")
	if code != 0 || !regexp.MustCompile(`^([a-z2-7]{4}-){7}[a-z2-7]{4}\n$`).MatchString(out) {
		t.Fatalf("web token: %d %q %q", code, out, errOut)
	}
	// Never from argv.
	if code, _, errOut := runCLI(t, env, "", "web", "password", "a good password here"); code != 2 || !strings.Contains(errOut, "standard input") {
		t.Errorf("password in argv: %d %q", code, errOut)
	}
	if code, _, errOut := runCLI(t, env, "short\n", "web", "password"); code != 1 || !strings.Contains(errOut, "12") {
		t.Errorf("short password: %d %q", code, errOut)
	}
	code, out, errOut = runCLI(t, env, "a good password here\n", "web", "password")
	if code != 0 || out != "Admin password set. Every web session was signed out.\n" || strings.Contains(out+errOut, "good password") {
		t.Fatalf("web password: %d %q %q", code, out, errOut)
	}
	if !strings.Contains(errOut, "shown as typed") {
		t.Errorf("prompt %q", errOut)
	}
	if code, _, errOut := runCLI(t, env, "", "web", "token"); code != 1 || !strings.Contains(errOut, "bwf web password") {
		t.Errorf("token after password: %d %q", code, errOut)
	}
	code, out, _ = runCLI(t, env, "", "web")
	for _, want := range []string{"web UI           on", "listen           127.0.0.1:0 (config)", "https://127.0.0.1:", "fingerprint", "admin password   set", "sessions         0"} {
		if !strings.Contains(out, want) {
			t.Errorf("web status lacks %q:\n%s", want, out)
		}
	}
	if code != 0 {
		t.Errorf("web status: %d", code)
	}
	code, out, _ = runCLI(t, env, "", "web", "status", "--json")
	if code != 0 || !strings.Contains(out, `"cert_sha256"`) || !strings.Contains(out, `"password_set": true`) {
		t.Errorf("web --json: %d %s", code, out)
	}
	if code, out, _ := runCLI(t, env, "", "web", "logout-all"); code != 0 || out != "Signed out 0 web session(s).\n" {
		t.Errorf("logout-all: %d %q", code, out)
	}
	if code, _, _ := runCLI(t, env, "", "web", "bogus"); code != 2 {
		t.Errorf("unknown subcommand: %d", code)
	}
	// Settings.
	code, out, errOut = runCLI(t, env, "", "settings", "--web-listen", "127.0.0.1:9000", "--web-allowed-hosts", "Backup.Home.Arpa, nas")
	if code != 0 || !strings.Contains(out, "web UI listen    127.0.0.1:0 (config)\n  stored setting 127.0.0.1:9000") || !strings.Contains(out, "meeting point    http://127.0.0.1:9 (config)\n  stored setting ") || !strings.Contains(out, "web UI names     backup.home.arpa, nas") ||
		!strings.Contains(out, "takes effect when bwfd restarts") {
		t.Errorf("settings: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := runCLI(t, env, "", "settings", "--web-listen", "backup.example:1"); code != 1 || errOut == "" {
		t.Errorf("bad listen: %d %q", code, errOut)
	}
	code, out, _ = runCLI(t, env, "", "settings", "--web-allowed-hosts", "", "--web-listen", "")
	if code != 0 || strings.Contains(out, "web UI names") || !strings.Contains(out, "web UI listen    127.0.0.1:0 (config)\nThe new") {
		t.Errorf("clear: %d %q", code, out)
	}
}
