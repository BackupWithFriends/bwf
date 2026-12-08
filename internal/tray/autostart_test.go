package tray

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDesktopEntry(t *testing.T) {
	got, err := DesktopEntry("/opt/bwf/bwf-tray", []string{"--data", "/home/u/bwf data"})
	want := "[Desktop Entry]\nType=Application\nName=bwf tray\n" +
		"Comment=Backup With Friends: backup status in the system tray\n" +
		`Exec="/opt/bwf/bwf-tray" "--data" "/home/u/bwf data"` + "\n" +
		"Terminal=false\nX-GNOME-Autostart-enabled=true\n"
	if err != nil || got != want {
		t.Errorf("entry:\n%s\nwant:\n%s", got, want)
	}
	for _, c := range []struct{ in, want string }{
		{`/a$b%c`, `"/a\\$b%%c"`},
		{`/a\b`, `"/a\\\\b"`},
		{`/a"b`, `"/a\\"b"`},
		{"/a`b", "\"/a\\\\`b\""},
		{`/a b`, `"/a b"`},
		{``, `""`},
	} {
		if got := desktopQuote(c.in); got != c.want {
			t.Errorf("desktopQuote(%q) = %s, want %s", c.in, got, c.want)
		}
	}
}

func TestLaunchAgentPlist(t *testing.T) {
	got, err := LaunchAgentPlist("/Applications/bwf/bwf-tray", []string{"--data", `/Users/u/a&b<c>"d'e`})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{
		"\t\t<string>/Applications/bwf/bwf-tray</string>\n\t\t<string>--data</string>\n",
		"<string>/Users/u/a&amp;b&lt;c&gt;&quot;d&apos;e</string>",
		"<string>com.backupwithfriends.bwf-tray</string>", "<key>RunAtLoad</key>\n\t<true/>",
		"<key>LimitLoadToSessionType</key>\n\t<string>Aqua</string>",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("plist lacks %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, "KeepAlive") {
		t.Error("KeepAlive would restart a quit tray")
	}
}

// argvW splits a command line by the CommandLineToArgvW rules (for
// arguments after the program), to check windowsQuote round-trips.
func argvW(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote, has := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			n := 0
			for i < len(s) && s[i] == '\\' {
				n++
				i++
			}
			if i < len(s) && s[i] == '"' {
				cur.WriteString(strings.Repeat(`\`, n/2))
				if n%2 == 1 {
					cur.WriteByte('"')
				} else {
					inQuote = !inQuote
				}
				has = true
			} else {
				cur.WriteString(strings.Repeat(`\`, n))
				i--
				has = true
			}
		case c == '"':
			inQuote, has = !inQuote, true
		case (c == ' ' || c == '\t') && !inQuote:
			if has {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteByte(c)
			has = true
		}
	}
	if has {
		out = append(out, cur.String())
	}
	return out
}

func TestWindowsQuote(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`C:\bwf\bwf-tray.exe`, `C:\bwf\bwf-tray.exe`},
		{`C:\Program Files\bwf\bwf-tray.exe`, `"C:\Program Files\bwf\bwf-tray.exe"`},
		{``, `""`},
		{`a"b`, `"a\"b"`},
		{`C:\bwf data\`, `"C:\bwf data\\"`},
		{`a\"b`, `"a\\\"b"`},
		{"tab\there", "\"tab\there\""},
	} {
		got := windowsQuote(c.in)
		if got != c.want {
			t.Errorf("windowsQuote(%q) = %s, want %s", c.in, got, c.want)
		}
		if back := argvW(got); len(back) != 1 || back[0] != c.in {
			t.Errorf("%s parses back as %q", got, back)
		}
	}
	v, err := RunValue(`C:\Program Files\bwf\bwf-tray.exe`, []string{"--data", `C:\bwf data`})
	if err != nil || v != `"C:\Program Files\bwf\bwf-tray.exe" --data "C:\bwf data"` {
		t.Errorf("RunValue: %s %v", v, err)
	}
}

func TestControlCharactersRefused(t *testing.T) {
	for _, bad := range [][]string{{"/opt/bwf\n/bwf-tray"}, {"/opt/bwf-tray", "--data", "/x\ny"}, {"/opt/bwf-tray", "a\x00b"}, {""}} {
		for name, f := range map[string]func(string, []string) (string, error){
			"desktop": DesktopEntry, "plist": LaunchAgentPlist, "run": RunValue,
		} {
			if _, err := f(bad[0], bad[1:]); !errors.Is(err, errUnwritable) {
				t.Errorf("%s %q: %v", name, bad, err)
			}
		}
	}
}

func TestXDGAutostartPath(t *testing.T) {
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	if got := xdgAutostartPath(getenv, "/home/u"); got != filepath.Join("/home/u", ".config", "autostart", "bwf-tray.desktop") {
		t.Error(got)
	}
	env["XDG_CONFIG_HOME"] = "relative/cfg"
	if got := xdgAutostartPath(getenv, "/home/u"); got != filepath.Join("/home/u", ".config", "autostart", "bwf-tray.desktop") {
		t.Errorf("a relative XDG_CONFIG_HOME was used: %s", got)
	}
	abs := filepath.Join(t.TempDir(), "cfg")
	env["XDG_CONFIG_HOME"] = abs
	if got := xdgAutostartPath(getenv, "/home/u"); got != filepath.Join(abs, "autostart", "bwf-tray.desktop") {
		t.Error(got)
	}
	if got := launchAgentPath("/Users/u"); got != filepath.Join("/Users/u", "Library", "LaunchAgents", "com.backupwithfriends.bwf-tray.plist") {
		t.Error(got)
	}
}

// TestFileAutostart: the Linux and macOS entries in a temporary home.
func TestFileAutostart(t *testing.T) {
	home := t.TempDir()
	for _, c := range []struct {
		name string
		path string
		a    func(path string) Autostart
	}{
		{"desktop", xdgAutostartPath(func(string) string { return "" }, home), func(p string) Autostart {
			return newDesktopAutostart(p, "/opt/bwf/bwf-tray", []string{"--socket", "/run/bwf.sock"})
		}},
		{"launchagent", launchAgentPath(home), func(p string) Autostart {
			return newLaunchAgentAutostart(p, "/opt/bwf/bwf-tray", nil)
		}},
	} {
		a := c.a(c.path)
		if on, err := a.Enabled(); on || err != nil {
			t.Fatalf("%s: on before enabling: %v %v", c.name, on, err)
		}
		if err := a.Disable(); err != nil {
			t.Errorf("%s: disabling a missing entry: %v", c.name, err)
		}
		if err := a.Enable(); err != nil {
			t.Fatal(err)
		}
		if on, err := a.Enabled(); !on || err != nil {
			t.Errorf("%s: not on after enabling: %v", c.name, err)
		}
		fi, err := os.Stat(c.path)
		if err != nil {
			t.Fatal(err)
		}
		di, _ := os.Stat(filepath.Dir(c.path))
		if runtime.GOOS != "windows" && (fi.Mode().Perm() != 0o644 || di.Mode().Perm() != 0o700) {
			t.Errorf("%s: modes %v %v", c.name, fi.Mode().Perm(), di.Mode().Perm())
		}
		// Enabling again replaces the file (a rename, not an append) and
		// leaves no temporary file.
		os.WriteFile(c.path, []byte("old content that is longer than anything else written here"+strings.Repeat("x", 2000)), 0o644)
		if err := a.Enable(); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(c.path)
		if strings.Contains(string(b), "old content") {
			t.Errorf("%s: not replaced", c.name)
		}
		ents, _ := os.ReadDir(filepath.Dir(c.path))
		if len(ents) != 1 {
			t.Errorf("%s: %d files in the directory", c.name, len(ents))
		}
		if err := a.Disable(); err != nil {
			t.Fatal(err)
		}
		if on, _ := a.Enabled(); on {
			t.Errorf("%s: on after disabling", c.name)
		}
	}
	// A desktop's own "disable" reads as off.
	p := filepath.Join(home, "hidden.desktop")
	a := newDesktopAutostart(p, "/opt/bwf/bwf-tray", nil)
	for _, line := range []string{"Hidden=true", "X-GNOME-Autostart-enabled=false", " Hidden = true "} {
		e, _ := DesktopEntry("/opt/bwf/bwf-tray", nil)
		os.WriteFile(p, []byte(strings.Replace(e, "X-GNOME-Autostart-enabled=true\n", line+"\n", 1)), 0o644)
		if on, err := a.Enabled(); on || err != nil {
			t.Errorf("%q reads as on", line)
		}
	}
	// A refused path writes nothing.
	bad := newDesktopAutostart(filepath.Join(home, "bad", "x.desktop"), "/opt/a\nb", nil)
	if err := bad.Enable(); !errors.Is(err, errUnwritable) {
		t.Errorf("refused path: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "bad")); err == nil {
		t.Error("a refused entry made its directory")
	}
	// Other systems.
	var u Autostart = unsupportedAutostart{}
	if on, err := u.Enabled(); on || err != nil || u.Enable() == nil || u.Enable().Error() != "start at login is not supported on this system" {
		t.Error("unsupported")
	}
}

func TestLock(t *testing.T) {
	dir := t.TempDir()
	p := LockPath(dir, "/run/user/1000/bwfd.sock")
	if filepath.Dir(p) != filepath.Join(dir, "bwf") || !strings.HasPrefix(filepath.Base(p), "tray-") || len(filepath.Base(p)) != len("tray-")+16+len(".lock") {
		t.Fatalf("lock path %s", p)
	}
	if LockPath(dir, "/other.sock") == p {
		t.Error("two sockets share a lock")
	}
	release, err := Lock(p)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Errorf("lock file mode %v", fi.Mode().Perm())
		}
		if di, _ := os.Stat(filepath.Dir(p)); di.Mode().Perm() != 0o700 {
			t.Errorf("lock dir mode %v", di.Mode().Perm())
		}
	}
	if _, err := Lock(p); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("second lock while held: %v", err)
	}
	release()
	release2, err := Lock(p)
	if err != nil {
		t.Errorf("lock after release: %v", err)
	} else {
		release2()
	}
}
