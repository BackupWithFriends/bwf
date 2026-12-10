package tray

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Autostart is the "Start at login" entry for this user (contracts
// §26.10).
type Autostart interface {
	Enabled() (bool, error)
	Enable() error // writes the entry for the running executable and its arguments (--socket, --log-file)
	Disable() error
}

// errUnwritable refuses a path or argument that an entry cannot hold.
var errUnwritable = errors.New("this program's path cannot be written to a start-at-login entry")

// errUnsupported is Enable on a system without an implementation.
var errUnsupported = errors.New("start at login is not supported on this system")

// unsupportedAutostart is the entry on other systems: never on.
type unsupportedAutostart struct{}

func (unsupportedAutostart) Enabled() (bool, error) { return false, nil }
func (unsupportedAutostart) Enable() error          { return errUnsupported }
func (unsupportedAutostart) Disable() error         { return nil }

// brokenAutostart reports err (for example no home directory) from
// every call.
type brokenAutostart struct{ err error }

func (b brokenAutostart) Enabled() (bool, error) { return false, b.err }
func (b brokenAutostart) Enable() error          { return b.err }
func (b brokenAutostart) Disable() error         { return b.err }

// checkArgs refuses control characters (newlines included) in the
// program's path and arguments: no entry format can carry them safely.
func checkArgs(exe string, args []string) error {
	if exe == "" {
		return errUnwritable
	}
	for _, s := range append([]string{exe}, args...) {
		if strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return errUnwritable
		}
	}
	return nil
}

// ---- Linux: XDG autostart

// desktopQuote quotes one Exec argument (Desktop Entry spec, "The Exec
// key"): inside double quotes ", `, $ and \ get a backslash and % is
// doubled; then the whole value is escaped as a string value (\ → \\).
func desktopQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '`', '$', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '%':
			b.WriteString("%%")
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return strings.ReplaceAll(b.String(), `\`, `\\`)
}

// DesktopEntry is the XDG autostart file that runs exe with args.
func DesktopEntry(exe string, args []string) (string, error) {
	if err := checkArgs(exe, args); err != nil {
		return "", err
	}
	q := []string{desktopQuote(exe)}
	for _, a := range args {
		q = append(q, desktopQuote(a))
	}
	return "[Desktop Entry]\n" +
		"Type=Application\n" +
		"Name=bwf tray\n" +
		"Comment=Backup With Friends: backup status in the system tray\n" +
		"Exec=" + strings.Join(q, " ") + "\n" +
		"Terminal=false\n" +
		"X-GNOME-Autostart-enabled=true\n", nil
}

// desktopEnabled: a desktop's own "disable" (Hidden=true or
// X-GNOME-Autostart-enabled=false) reads as off.
func desktopEnabled(b []byte) bool {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if (k == "Hidden" && v == "true") || (k == "X-GNOME-Autostart-enabled" && v == "false") {
			return false
		}
	}
	return true
}

// xdgAutostartPath is $XDG_CONFIG_HOME/autostart/bwf-tray.desktop
// ($XDG_CONFIG_HOME when absolute, else ~/.config).
func xdgAutostartPath(getenv func(string) string, home string) string {
	cfg := getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(cfg) {
		cfg = filepath.Join(home, ".config")
	}
	return filepath.Join(cfg, "autostart", "bwf-tray.desktop")
}

// newDesktopAutostart is the Linux entry at path.
func newDesktopAutostart(path, exe string, args []string) Autostart {
	return &fileAutostart{path: path, enabled: desktopEnabled, content: func() (string, error) {
		return DesktopEntry(exe, args)
	}}
}

// ---- macOS: a LaunchAgent

// launchAgentLabel names the agent and its file.
const launchAgentLabel = "com.backupwithfriends.bwf-tray"

// xmlEscape escapes text for a plist <string>.
var xmlEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

// LaunchAgentPlist is the LaunchAgent that runs exe with args at login.
// No KeepAlive, so that "Quit tray" stays quit.
func LaunchAgentPlist(exe string, args []string) (string, error) {
	if err := checkArgs(exe, args); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + launchAgentLabel + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, a := range append([]string{exe}, args...) {
		b.WriteString("\t\t<string>" + xmlEscape.Replace(a) + "</string>\n")
	}
	b.WriteString(`	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>ProcessType</key>
	<string>Interactive</string>
	<key>LimitLoadToSessionType</key>
	<string>Aqua</string>
</dict>
</plist>
`)
	return b.String(), nil
}

// launchAgentPath is ~/Library/LaunchAgents/com.backupwithfriends.bwf-tray.plist.
func launchAgentPath(home string) string {
	return filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
}

// newLaunchAgentAutostart is the macOS entry at path. launchd reads it
// at the next login; launchctl is not called.
func newLaunchAgentAutostart(path, exe string, args []string) Autostart {
	return &fileAutostart{path: path, enabled: func([]byte) bool { return true }, content: func() (string, error) {
		return LaunchAgentPlist(exe, args)
	}}
}

// ---- Windows: the Run registry value

// windowsQuote quotes one argument by the CommandLineToArgvW rules:
// quoted when empty or holding a space, tab or "; a " gets a backslash,
// and the backslashes before a " or before the closing quote are
// doubled. (syscall.EscapeArg's rules, as a pure function tested on
// every system.)
func windowsQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes+1))
			slashes = 0
		default:
			slashes = 0
		}
		b.WriteByte(c)
	}
	b.WriteString(strings.Repeat(`\`, slashes))
	b.WriteByte('"')
	return b.String()
}

// RunKey and RunValueName are the Windows start-at-login entry: a value
// in the user's Run key (HKCU). The MSI writes the same value
// (packaging/windows/bwf-user.wxs; test/packaging checks that they agree).
const (
	RunKey       = `Software\Microsoft\Windows\CurrentVersion\Run`
	RunValueName = "bwf-tray"
)

// RunValue is the data of the Run registry value that starts exe with
// args.
func RunValue(exe string, args []string) (string, error) {
	if err := checkArgs(exe, args); err != nil {
		return "", err
	}
	q := []string{windowsQuote(exe)}
	for _, a := range args {
		q = append(q, windowsQuote(a))
	}
	return strings.Join(q, " "), nil
}

// ---- the file-based entries (Linux and macOS)

// fileAutostart is an entry that is one file: checked when it exists
// (and enabled says so); enabling writes it atomically, disabling
// removes it.
type fileAutostart struct {
	path    string
	content func() (string, error)
	enabled func([]byte) bool
}

func (f *fileAutostart) Enabled() (bool, error) {
	b, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return f.enabled(b), nil
}

// Enable writes the entry: a temporary file in the same directory, then
// a rename over the old one. A missing directory is made 0700; the file
// is 0644 (nothing in it is secret).
func (f *fileAutostart) Enable() error {
	content, err := f.content()
	if err != nil {
		return err
	}
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".bwf-tray-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // after a successful rename: nothing
	_, err = tmp.WriteString(content)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("writing %s: %w", f.path, err)
	}
	return os.Rename(tmp.Name(), f.path)
}

// Disable removes the entry; a missing one is not an error.
func (f *fileAutostart) Disable() error {
	if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
