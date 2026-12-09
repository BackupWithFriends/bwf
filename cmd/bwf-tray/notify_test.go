package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/backupwithfriends/bwf/internal/tray"
)

// TestNotifyFlags: --notifications and --notify-after-days write the
// settings file named after the socket and exit without a tray; bad
// values and combinations exit 2; a newer tray's file is left alone.
func TestNotifyFlags(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "bwfd.sock")
	env := map[string]string{"BWF_SOCKET": sock}
	be := &quitBackend{clicks: make(chan tray.ItemID), quit: make(chan struct{})}
	sys, out, errb := testSystem(t, env, be)
	cfg, _ := sys.configDir()
	path := tray.SettingsPath(cfg, sock)

	if code := run([]string{"--notify-after-days", "5"}, sys); code != 0 || out.String() != "bwf-tray notifies when nothing was backed up for 5 days.\n" {
		t.Fatalf("days: %d %q %q", code, out, errb)
	}
	s, err := tray.ReadSettings(path)
	if err != nil || s.Notify != (tray.NotifySettings{On: true, AfterDays: 5}) || s.Memory != nil {
		t.Errorf("after days: %+v %v", s, err)
	}
	out.Reset()
	if code := run([]string{"--notifications", "off", "--socket", sock}, sys); code != 0 || out.String() != "Notifications off.\n" {
		t.Fatalf("off: %d %q %q", code, out, errb)
	}
	if s, err := tray.ReadSettings(path); err != nil || s.Notify != (tray.NotifySettings{On: false, AfterDays: 5}) {
		t.Errorf("after off: %+v %v", s, err)
	}
	out.Reset()
	if code := run([]string{"--notifications", "on", "--notify-after-days", "1"}, sys); code != 0 ||
		out.String() != "Notifications on.\nbwf-tray notifies when nothing was backed up for 1 day.\n" {
		t.Fatalf("both: %d %q %q", code, out, errb)
	}
	if len(be.models) != 0 {
		t.Error("a tray was shown")
	}
	if fi, err := os.Stat(path); err != nil || (fi.Mode().Perm() != 0o600 && os.PathSeparator == '/') {
		t.Errorf("file: %v %v", fi, err)
	}

	for _, bad := range [][]string{
		{"--notifications", "yes"}, {"--notifications", ""}, {"--notify-after-days", "0"},
		{"--notify-after-days", "366"}, {"--notify-after-days", "x"},
		{"--notifications", "on", "--start-bwfd"}, {"--notify-after-days", "3", "--stop-bwfd"},
	} {
		errb.Reset()
		if code := run(bad, sys); code != 2 || !strings.Contains(errb.String(), "usage: bwf-tray") {
			t.Errorf("%v: %d %q", bad, code, errb)
		}
	}

	// A newer tray's file: not overwritten, exit 1.
	newer := `{"version": 2, "notifications": true}`
	os.WriteFile(path, []byte(newer), 0o600)
	errb.Reset()
	if code := run([]string{"--notifications", "off"}, sys); code != 1 || !strings.Contains(errb.String(), "could not change the settings") {
		t.Errorf("newer: %d %q", code, errb)
	}
	if b, _ := os.ReadFile(path); string(b) != newer {
		t.Errorf("overwritten: %s", b)
	}
}

// TestOsascriptArgs: the title and the body are arguments of their own,
// whatever they hold, and never part of the script.
func TestOsascriptArgs(t *testing.T) {
	title := `Backup "failed"`
	body := `It said \"no\"' end run` + "\ndo shell script \"x\""
	got := osascriptArgs(title, body)
	want := []string{"-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)",
		"-e", "end run", title, body}
	if !slices.Equal(got, want) {
		t.Errorf("args %q", got)
	}
	for _, a := range got[:6] {
		if strings.Contains(a, "failed") || strings.Contains(a, "said") {
			t.Errorf("text in the script: %q", a)
		}
	}
}

func TestDBusBodyEscape(t *testing.T) {
	if got := dbusBody(`Bob & Carol's <b>box</b> > 1`); got != `Bob &amp; Carol's &lt;b&gt;box&lt;/b&gt; &gt; 1` {
		t.Errorf("%q", got)
	}
}

// TestUTF16Cut: the Windows balloon's texts are cut by UTF-16 units,
// never inside a surrogate pair.
func TestUTF16Cut(t *testing.T) {
	if got := string(utf16.Decode(utf16Cut("short", 10))); got != "short" {
		t.Errorf("%q", got)
	}
	if got := string(utf16.Decode(utf16Cut("abcdefgh", 5))); got != "abcd…" {
		t.Errorf("%q", got)
	}
	// "abc" then an emoji (two units): cutting at 5 would split it.
	u := utf16Cut("abc\U0001F600def", 5)
	if len(u) > 5 || string(utf16.Decode(u)) != "abc…" {
		t.Errorf("%q (%d units)", string(utf16.Decode(u)), len(u))
	}
}

// TestSystrayVersionPinned: the Windows notifier relies on the library's
// window class and icon id, which only this version is known to have.
func TestSystrayVersionPinned(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "fyne.io/systray" {
			if f[1] != "v1.12.2" {
				t.Fatalf("fyne.io/systray is %s, not v1.12.2: check notify_windows.go: it relies on the library's window class and icon id", f[1])
			}
			return
		}
	}
	t.Fatal("fyne.io/systray is not in go.mod: check notify_windows.go: it relies on the library's window class and icon id")
}
