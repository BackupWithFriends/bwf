package restic

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/restic/restictest"
)

// TestEveryOperationKeepsThePasswordOffArgv runs every exported operation
// against a recording fake restic: none puts the password in its argv,
// its environment or, as the kernel shows them, /proc/<pid>/cmdline and
// environ; each gets exactly the password and a newline on standard input.
// (A review found that only command() and some operations were checked.)
func TestEveryOperationKeepsThePasswordOffArgv(t *testing.T) {
	ctx := context.Background()
	for _, repo := range []Repo{
		{URL: "/data/sets/x/repo", Password: testPassword},
		{URL: "rest:http://127.0.0.1:1/sets/x/", Password: testPassword, NoLock: true, NoCache: true, KeyHint: strings.Repeat("ab", 32)},
	} {
		ops := map[string]func(r *Restic) error{
			"init":   func(r *Restic) error { return r.Init(ctx, repo) },
			"unlock": func(r *Restic) error { return r.Unlock(ctx, repo) },
			"backup": func(r *Restic) error {
				_, err := r.Backup(ctx, repo, BackupOptions{Host: "bwf", Tags: []string{"bwf-set"}, Sources: []string{"/srv"}})
				return err
			},
			"forget": func(r *Restic) error { return r.ForgetPrune(ctx, repo, Retention{KeepDaily: 1}) },
			"check":  func(r *Restic) error { return r.Check(ctx, repo, "5%") },
			"snapshots": func(r *Restic) error {
				_, err := r.Snapshots(ctx, repo)
				return err
			},
			"snapshots-warn": func(r *Restic) error {
				_, _, err := r.SnapshotsWithWarnings(ctx, repo)
				return err
			},
			"restore": func(r *Restic) error { return r.Restore(ctx, repo, "latest", "/tmp/t", []string{"/srv/a"}) },
			"restore-warn": func(r *Restic) error {
				_, err := r.RestoreWithWarnings(ctx, repo, "latest", "/tmp/t", nil)
				return err
			},
		}
		for name, op := range ops {
			dir := t.TempDir()
			r := &Restic{Path: recorder(t, dir, "[]", 0), Env: Env{CacheDir: filepath.Join(dir, "cache")}}
			if err := op(r); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, f := range []string{"argv", "env", "proc_cmdline", "proc_environ"} {
				if runtime.GOOS != "linux" && strings.HasPrefix(f, "proc_") {
					continue
				}
				b, err := os.ReadFile(filepath.Join(dir, f))
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if strings.Contains(string(b), testPassword) {
					t.Errorf("%s (%s): the password is in %s", name, repo.URL, f)
				}
			}
			if in, _ := os.ReadFile(filepath.Join(dir, "stdin")); string(in) != testPassword+"\n" {
				t.Errorf("%s: stdin = %q", name, in)
			}
			argv, _ := os.ReadFile(filepath.Join(dir, "argv"))
			args := strings.Split(strings.TrimSpace(string(argv)), "\n")
			if repo.NoCache && (!slices.Contains(args, "--no-cache") || !slices.Contains(args, "--no-lock") || !slices.Contains(args, "--key-hint")) {
				t.Errorf("%s: a friend's repository without --no-lock, --no-cache or --key-hint: %q", name, args)
			}
		}
	}
}

// TestBackupWarnings: restic's per-file errors (JSON on standard error)
// fill Warnings and FirstWarning, after exit 3 as after exit 0, and a
// skipped missing source (restic 0.18 says so in plain text and exits 0
// when another source exists, measured) is in Missing.
func TestBackupWarnings(t *testing.T) {
	ctx := context.Background()
	repo := Repo{URL: "/r", Password: testPassword}
	partial := restictest.Fake(t, `cat >/dev/null
echo '{"message_type":"error","error":{"message":"/srv/a/x: open /srv/a/x: permission denied"},"during":"archival","item":"/srv/a/x"}' >&2
echo '{"message_type":"error","error":{"message":"/srv/a/y: open /srv/a/y: permission denied"},"during":"archival","item":"/srv/a/y"}' >&2
echo '{"message_type":"exit_error","code":3,"message":"Warning: at least one source file could not be read"}' >&2
echo '{"message_type":"summary","snapshot_id":"abcd"}'
exit 3
`)
	res, err := (&Restic{Path: partial}).Backup(ctx, repo, BackupOptions{Sources: []string{"/srv/a"}})
	if err != nil || !res.Partial || res.Warnings != 2 || res.FirstWarning != "/srv/a/x: open /srv/a/x: permission denied" || len(res.Missing) != 0 {
		t.Errorf("exit 3: %+v %v", res, err)
	}
	missing := restictest.Fake(t, `cat >/dev/null
echo '/srv/gone does not exist, skipping' >&2
printf '/srv/also gone does not exist, skipping' >&2
echo '{"message_type":"summary","snapshot_id":"abcd"}'
exit 0
`)
	res, err = (&Restic{Path: missing}).Backup(ctx, repo, BackupOptions{Sources: []string{"/srv/a", "/srv/gone", "/srv/also gone"}})
	if err != nil || res.Partial || res.Warnings != 0 || !slices.Equal(res.Missing, []string{"/srv/gone", "/srv/also gone"}) {
		t.Errorf("missing source: %+v %v", res, err)
	}
}

// TestReadWarnings: snapshot files restic ignores, and errors of a restore
// that still exits 0, come back as warnings.
func TestReadWarnings(t *testing.T) {
	ctx := context.Background()
	repo := Repo{URL: "/r", Password: testPassword}
	snaps := restictest.Fake(t, `cat >/dev/null
echo 'Ignoring "21a287d6f0ac8684008edf7a1cc292652ea866552177cd96c0124753652094db": failed to load snapshot 21a287d6: LoadRaw(<snapshot/21a287d6f0>): invalid data returned' >&2
echo '[]'
`)
	l, w, err := (&Restic{Path: snaps}).SnapshotsWithWarnings(ctx, repo)
	if err != nil || len(l) != 0 || len(w) != 1 || !strings.HasPrefix(w[0], "Ignoring \"21a287d6") {
		t.Errorf("snapshots: %v %q %v", l, w, err)
	}
	rest := restictest.Fake(t, `cat >/dev/null
echo 'error: /t/x: permission denied' >&2
echo 'restoring snapshot 21a287d6 to /t'
`)
	w, err = (&Restic{Path: rest}).RestoreWithWarnings(ctx, repo, "latest", "/t", nil)
	if err != nil || len(w) != 1 || w[0] != "error: /t/x: permission denied" {
		t.Errorf("restore: %q %v", w, err)
	}
	// Bounded.
	many := restictest.Fake(t, "cat >/dev/null\nfor i in $(seq 1 100); do echo \"Ignoring \\\"$i\\\": bad\" >&2; done\necho '[]'\n")
	if _, w, _ := (&Restic{Path: many}).SnapshotsWithWarnings(ctx, repo); len(w) != maxWarnings {
		t.Errorf("%d warnings kept, want %d", len(w), maxWarnings)
	}
}

// TestURLInEnvKeepsTheTokenOffArgv: a device's session URL (with the
// forwarder token, contracts §24.5.2) reaches restic in its environment
// only, for every operation a device runs.
func TestURLInEnvKeepsTheTokenOffArgv(t *testing.T) {
	ctx := context.Background()
	const token = "tok3n-tok3n-tok3n-tok3n-tok3n-tok3n-tok3n12"
	repo := Repo{URL: "rest:http://bwf:" + token + "@127.0.0.1:1/", Password: testPassword, URLInEnv: true}
	ops := map[string]func(r *Restic) error{
		"unlock": func(r *Restic) error { return r.Unlock(ctx, repo) },
		"backup": func(r *Restic) error {
			_, err := r.Backup(ctx, repo, BackupOptions{Host: "bwf-device", Sources: []string{"/srv"}})
			return err
		},
		"snapshots": func(r *Restic) error {
			_, _, err := r.SnapshotsWithWarnings(ctx, repo)
			return err
		},
		"ls": func(r *Restic) error {
			_, _, err := r.Ls(ctx, repo, "latest", "/srv", 10)
			return err
		},
		"restore": func(r *Restic) error {
			_, err := r.RestoreWithWarnings(ctx, repo, "latest", "/tmp/t", nil)
			return err
		},
	}
	for name, op := range ops {
		dir := t.TempDir()
		r := &Restic{Path: recorder(t, dir, "[]", 0), Env: Env{CacheDir: filepath.Join(dir, "cache")}}
		_ = op(r) // ls of "[]" may not parse; only the command line matters
		for _, f := range []string{"argv", "proc_cmdline"} {
			if runtime.GOOS != "linux" && strings.HasPrefix(f, "proc_") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, f))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if strings.Contains(string(b), token) {
				t.Errorf("%s: the token is in %s", name, f)
			}
		}
		env, _ := os.ReadFile(filepath.Join(dir, "env"))
		if !strings.Contains(string(env), "RESTIC_REPOSITORY="+repo.URL) {
			t.Errorf("%s: RESTIC_REPOSITORY not set: %s", name, env)
		}
	}
}

// TestRestoreTimestampErrorIsAWarning: restic 0.18 on Windows restores
// C:\Users' permissions onto the restored C\Users and then cannot set its
// timestamp (exit 1, "There were 1 errors"; measured): every file is
// restored, so the restore succeeds with the line as a warning. Any other
// per-item error still fails it, and the message names the first one.
func TestRestoreTimestampErrorIsAWarning(t *testing.T) {
	ctx := context.Background()
	repo := Repo{URL: "/r", Password: testPassword}
	const ts = `ignoring error for \C\Users: failed to restore timestamp of "C:\\t\\C\\Users": Access is denied.`
	r := &Restic{Path: restictest.Fake(t, "cat >/dev/null\nprintf '%s\\n' '"+ts+"' >&2\necho 'Summary: Restored 4 / 5 files/dirs (402 B / 402 B) in 0:00' >&2\necho 'Fatal: There were 1 errors' >&2\nexit 1\n")}
	warns, err := r.RestoreWithWarnings(ctx, repo, "latest", `C:\t`, nil)
	if err != nil {
		t.Fatalf("a timestamp error failed the restore: %v", err)
	}
	if !slices.Contains(warns, `ignoring error for \C\Users: failed to restore timestamp of "C:\t\C\Users": Access is denied.`) {
		t.Errorf("warnings %q lack the timestamp line", warns)
	}

	const other = `ignoring error for \C\Users\x\a.txt: open C:\t\C\Users\x\a.txt: Access is denied.`
	r = &Restic{Path: restictest.Fake(t, "cat >/dev/null\nprintf '%s\\n' '"+ts+"' >&2\nprintf '%s\\n' '"+other+"' >&2\necho 'Fatal: There were 2 errors' >&2\nexit 1\n")}
	_, err = r.RestoreWithWarnings(ctx, repo, "latest", `C:\t`, nil)
	if err == nil || !strings.Contains(err.Error(), "There were 2 errors; the first: ") {
		t.Fatalf("another error: %v", err)
	}
	// Links a normal user may not create on Windows (Documents' hidden
	// junctions; measured): the restore succeeds, with a warning that
	// says why.
	const link = `ignoring error for \Documents\My Music: symlink C:\Users\me\Music \\?\C:\t\Documents\My Music: A required privilege is not held by the client.`
	r = &Restic{Path: restictest.Fake(t, "cat >/dev/null\nprintf '%s\\n' '"+link+"' >&2\nprintf '%s\\n' '"+ts+"' >&2\necho 'Fatal: There were 2 errors' >&2\nexit 1\n")}
	warns, err = r.RestoreWithWarnings(ctx, repo, "latest", `C:\t`, nil)
	if err != nil || !slices.Contains(warns, strings.Replace(link, `\\?\`, "", 1)) || !strings.Contains(warns[len(warns)-1], "1 link(s) were not restored") {
		t.Fatalf("a link error: %v %q", err, warns)
	}
	// Another exit code is a failure even with only timestamp lines.
	r = &Restic{Path: restictest.Fake(t, "cat >/dev/null\nprintf '%s\\n' '"+ts+"' >&2\necho 'Fatal: wrong password or no key found' >&2\nexit 12\n")}
	if _, err := r.RestoreWithWarnings(ctx, repo, "latest", `C:\t`, nil); err == nil {
		t.Fatal("exit 12 succeeded")
	}
}

// TestLongPathPrefix: Windows' \\?\ prefix is taken out of restic's lines.
func TestLongPathPrefix(t *testing.T) {
	var c errCollector
	c.line(`ignoring error for \Desktop\Shared: symlink \\host.lan\Data \\?\C:\r\Desktop\Shared: A required privilege is not held by the client.`)
	c.line(`ignoring error for \x: open \\?\UNC\srv\share\x: Access is denied.`)
	got := c.warningLines()
	want := []string{
		`ignoring error for \Desktop\Shared: symlink \\host.lan\Data C:\r\Desktop\Shared: A required privilege is not held by the client.`,
		`ignoring error for \x: open \\srv\share\x: Access is denied.`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") || c.linkCount() != 1 {
		t.Errorf("got %q (links %d)", got, c.linkCount())
	}
}

// TestLongPathPrefixJSON: in restic's --json lines the prefix is taken out
// of the decoded strings, so that the line still decodes (its raw form
// has \\\\?\\ too).
func TestLongPathPrefixJSON(t *testing.T) {
	var c errCollector
	c.line(`{"message_type":"error","error":{"message":"open \\\\?\\C:\\x\\a: Access is denied."},"during":"archival","item":"\\\\?\\C:\\x\\a"}`)
	c.line(`{"message_type":"error","error":{"message":"lstat \\\\?\\UNC\\srv\\s\\b: denied"},"item":"\\\\?\\UNC\\srv\\s\\b"}`)
	c.line(`{"message_type":"exit_error","code":1,"message":"Fatal: unable to open \\\\?\\C:\\r: gone"}`)
	got := c.warningLines()
	want := []string{`open C:\x\a: Access is denied.`, `lstat \\srv\s\b: denied`}
	if c.items != 2 || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("items %d, warnings %q", c.items, got)
	}
	if c.fatal != `unable to open C:\r: gone` {
		t.Errorf("fatal %q", c.fatal)
	}
}
