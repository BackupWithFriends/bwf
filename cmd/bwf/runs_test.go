package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/restic/restictest"
)

// TestRunWarningsAndRestoreCancel: `bwf status` and `bwf set show` show a
// backup's warning (a missing source), and `bwf restore --cancel` stops a
// running restore. A fake restic stands in.
func TestRunWarningsAndRestoreCancel(t *testing.T) {
	bin := restictest.Fake(t, `case "$1" in version) echo "restic 0.18.0 compiled with go1.24.0 on linux/amd64"; exit 0;; esac
cat >/dev/null
repo="$2"; shift 2
while [ "$1" = "--no-lock" ] || [ "$1" = "--no-cache" ]; do shift; done
case "$1" in
init) mkdir -p "$repo/snapshots"; echo cfg > "$repo/config";;
backup) id=$(printf '%064d' $$); echo x > "$repo/snapshots/$id"; echo '{"message_type":"summary","snapshot_id":"'$id'"}';;
restore) trap 'kill $! 2>/dev/null; exit 130' INT; sleep 60 & wait;;
snapshots) for f in "$repo"/snapshots/*; do echo '[{"id":"'$(basename "$f")'","time":"2026-01-01T00:00:00Z","paths":["/data"]}]'; break; done;;
esac
exit 0
`)
	socket, _ := startDaemonWith(t, func(c *daemon.Config) { c.ResticPath = bin })
	env := map[string]string{"BWF_SOCKET": socket}
	src, gone := t.TempDir(), filepath.Join(t.TempDir(), "usb")
	os.Mkdir(gone, 0o755)
	if code, out, errs := runCLI(t, env, "", "set", "create", "--label", "Photos", "--source", src, "--source", gone); code != 0 {
		t.Fatalf("set create: %d %s %s", code, out, errs)
	}
	os.Remove(gone)
	if code, out, errs := runCLI(t, env, "", "set", "run", "Photos"); code != 0 {
		t.Fatalf("set run: %d %s %s", code, out, errs)
	}
	var out string
	for i := 0; ; i++ {
		_, out, _ = runCLI(t, env, "", "status")
		if strings.Contains(out, "last success") {
			break
		}
		if i > 200 {
			t.Fatalf("no backup: %s", out)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !regexp.MustCompile(`(?m)^    warning: .*did not exist`).MatchString(out) || !strings.Contains(out, gone) {
		t.Errorf("bwf status does not show the missing source:\n%s", out)
	}
	if _, show, _ := runCLI(t, env, "", "set", "show", "Photos"); !strings.Contains(show, gone) {
		t.Errorf("bwf set show does not show the missing source:\n%s", show)
	}

	code, out, errs := runCLI(t, env, "", "restore", "Photos", "--target", filepath.Join(t.TempDir(), "out"))
	m := regexp.MustCompile(`bwf restore --cancel (\S+)\)`).FindStringSubmatch(out)
	if code != 0 || m == nil {
		t.Fatalf("restore: %d %q %q", code, out, errs)
	}
	time.Sleep(300 * time.Millisecond)
	code, out, errs = runCLI(t, env, "", "restore", "--cancel", m[1])
	if code != 0 || !strings.Contains(out, "being stopped") {
		t.Fatalf("restore --cancel: %d %q %q", code, out, errs)
	}
	for i := 0; ; i++ {
		_, out, _ = runCLI(t, env, "", "restore", "--cancel", m[1])
		if strings.Contains(out, "already ended (failed)") {
			break
		}
		if i > 200 {
			t.Fatalf("the restore did not stop: %s", out)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code, _, _ := runCLI(t, env, "", "restore", "Photos", "--cancel", m[1]); code == 0 {
		t.Error("restore SET --cancel JOB accepted")
	}
}
