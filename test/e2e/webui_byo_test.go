package e2e

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWebUIBringYourOwnCommands (contracts §20.10, §20.15): the restic
// commands the friend page shows work when pasted. Box B's page for A
// gives env, init, backup and restore blocks; only /path/to/data and
// /path/to/restore are replaced; the result runs under sh -ec with a
// private HOME; the restore equals the data. The password file is 0600; a
// second paste of env and init stops at restic init and keeps the file.
func TestWebUIBringYourOwnCommands(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startWebBox("alice", 2, true)
	b := w.startWebBox("bob", 3, true)
	// Pairing is set-up the harness does through the API; this test is
	// about the page after it. A offers B 1 GiB; B offers A nothing.
	_, pb := w.pair(a, b, 1<<30, 1<<30)

	br, _ := w.uiSetup(b)
	friends := br.get("/friends")
	page := br.get("/friends/" + friends.linkMatching(friendLinkRe)[1])
	if page.Status != 200 {
		t.Fatalf("friend page: %d", page.Status)
	}
	if got := friendLinkRe.FindStringSubmatch("/friends/" + pb.ID); got == nil {
		t.Logf("pairing id %q", pb.ID)
	}
	repoURL, ok := page.textOf("repo-url")
	if !ok || repoURL == "" {
		t.Fatalf("friend page has no #repo-url")
	}
	if repoURL != pb.RepoURL {
		t.Errorf("#repo-url = %q, the API's repo_url is %q", repoURL, pb.RepoURL)
	}

	// The blocks marked data-run, in page order.
	var runIDs []string
	var blocks []string
	for _, e := range page.all("data-run", "") {
		if e.Tag != "pre" {
			continue
		}
		runIDs = append(runIDs, e.Attrs["id"])
		blocks = append(blocks, e.Text)
	}
	want := []string{"byo-env", "byo-init", "byo-backup", "byo-restore"}
	if strings.Join(runIDs, ",") != strings.Join(want, ",") {
		t.Fatalf("pre[data-run] ids = %v, want %v", runIDs, want)
	}
	cron, ok := page.textOf("byo-cron")
	if !ok {
		t.Fatalf("no pre#byo-cron")
	}
	if page.byID("byo-cron") == nil || nhas(page.byID("byo-cron"), "data-run") {
		t.Errorf("byo-cron must not have data-run")
	}
	// Nothing the partner chose may be in a command.
	for _, blk := range append(blocks, cron) {
		if strings.Contains(blk, "alice") {
			t.Errorf("a command contains the partner's display name: %q", blk)
		}
	}

	data := t.TempDir()
	genTree(t, data, 1<<20, 63)
	restored := t.TempDir()
	home := t.TempDir()
	sub := func(s string) string {
		s = strings.ReplaceAll(s, "/path/to/data", data)
		return strings.ReplaceAll(s, "/path/to/restore", restored)
	}
	script := sub(strings.Join(blocks, "\n"))
	out, err := runShell(t, home, script)
	if err != nil {
		t.Fatalf("the pasted commands failed: %v\nscript:\n%s\noutput:\n%s", err, script, out)
	}
	compareTrees(t, data, filepath.Join(restored, data))

	files, _ := filepath.Glob(filepath.Join(home, ".config", "bwf-restic", "*.password"))
	if len(files) != 1 {
		t.Fatalf("password files %v, want exactly one", files)
	}
	fi, err := os.Stat(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("password file mode %v, want 0600", fi.Mode().Perm())
	}
	pw1, _ := os.ReadFile(files[0])
	if len(bytes.TrimSpace(pw1)) == 0 {
		t.Errorf("password file is empty")
	}
	if !strings.Contains(files[0], pb.ID[:8]) {
		t.Errorf("password file %s is not named after the first 8 digits of the pairing id %s", files[0], pb.ID[:8])
	}

	// Pasting env and init again: restic init refuses (the repository
	// exists) and the password file is untouched.
	again := sub(blocks[0] + "\n" + blocks[1])
	out2, err := runShell(t, home, again)
	if err == nil {
		t.Errorf("a second restic init succeeded:\n%s", out2)
	}
	pw2, _ := os.ReadFile(files[0])
	if !bytes.Equal(pw1, pw2) {
		t.Errorf("the password file changed on the second paste")
	}

	// byo-cron: five time fields, then a command with the repository.
	fields := strings.Fields(cron)
	if len(fields) < 7 {
		t.Fatalf("cron line %q has too few fields", cron)
	}
	for _, f := range fields[:5] {
		if strings.Trim(f, "0123456789*/,-") != "" {
			t.Errorf("cron time field %q is not a cron field in %q", f, cron)
		}
	}
	if !strings.Contains(strings.Join(fields[5:], " "), "RESTIC_REPOSITORY='"+repoURL+"'") {
		t.Errorf("cron command lacks RESTIC_REPOSITORY='%s': %q", repoURL, cron)
	}
}
