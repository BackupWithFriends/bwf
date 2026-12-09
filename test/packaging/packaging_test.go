// Package packaging checks the files under packaging/, scripts/ and tools/
// for the facts the rest of bwf depends on (contracts §27.15.2). Normal
// gate: no containers, no network; it only reads files.
package packaging

import (
	"bufio"
	"encoding/xml"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/tray"
)

// root is the repository's top directory.
const root = "../.."

func read(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// unitLines are a unit file's KEY=VALUE lines, in order, without
// comments.
func unitLines(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, ";") {
			out = append(out, l)
		}
	}
	return out
}

// TestBoxUnit: the box service's settings that bwf's behaviour relies
// on (contracts §27.5.2).
func TestBoxUnit(t *testing.T) {
	lines := unitLines(read(t, "packaging/linux/bwfd.service"))
	has := func(l string) bool { return slices.Contains(lines, l) }
	for _, want := range []string{
		// The account the package creates (bwf.sysusers).
		"User=bwf", "Group=bwf",
		// The data directory, the system socket that bwf and bwf-tray
		// fall back to (localapi.SystemSocketPath), and the group that
		// may use it.
		"Environment=BWF_DATA=/var/lib/bwf",
		"Environment=BWF_SOCKET=" + localapi.SystemSocketPath,
		"Environment=BWF_SOCKET_GROUP=bwf",
		// bwfd refuses a data directory others can read; the socket's
		// directory lets the group in.
		"StateDirectoryMode=0700", "RuntimeDirectoryMode=0750", "UMask=0077",
		// Backups of home directories read them; restores never write there.
		"ProtectHome=read-only",
	} {
		if !has(want) {
			t.Errorf("bwfd.service lacks %q", want)
		}
	}
	for _, l := range lines {
		// WireGuard's route and address discovery uses netlink.
		if strings.HasPrefix(l, "RestrictAddressFamilies=") && !strings.Contains(l, "AF_NETLINK") {
			t.Errorf("RestrictAddressFamilies without AF_NETLINK: %s", l)
		}
		// ProcSubset=pid would hide /proc/net, which the sign-in link's
		// account check reads; PrivateNetwork would cut the box off.
		if strings.HasPrefix(l, "ProcSubset=") || strings.HasPrefix(l, "PrivateNetwork=") {
			t.Errorf("bwfd.service must not set %s", l)
		}
	}
	// The socket's chown to the group needs @chown, which must come after
	// the ~@privileged line (a later line adds back what an earlier one
	// removed).
	priv, chown := slices.Index(lines, "SystemCallFilter=~@privileged"), slices.Index(lines, "SystemCallFilter=@chown")
	if priv < 0 || chown < 0 || chown < priv {
		t.Errorf("SystemCallFilter=@chown must follow SystemCallFilter=~@privileged (lines %d, %d)", priv, chown)
	}
}

// TestUserUnit: the laptop's per-user unit runs a client-mode bwfd and
// starts with the user's session only (contracts §27.6.1).
func TestUserUnit(t *testing.T) {
	lines := unitLines(read(t, "packaging/linux/bwfd.user.service"))
	if !slices.Contains(lines, "ExecStart=/usr/bin/bwfd --mode client") {
		t.Errorf("the user unit does not run bwfd --mode client: %q", lines)
	}
	for _, l := range lines {
		if k, v, ok := strings.Cut(l, "="); ok && (k == "WantedBy" || k == "RequiredBy") && v != "default.target" {
			t.Errorf("the user unit installs into %s", l)
		}
	}
}

// TestSysusers: the sysusers file creates the account the unit runs as,
// and the group the socket is given to.
func TestSysusers(t *testing.T) {
	var users []string
	for _, l := range unitLines(read(t, "packaging/linux/bwf.sysusers")) {
		f := strings.Fields(l)
		if len(f) >= 2 && f[0] == "u" {
			users = append(users, f[1])
		}
	}
	if !slices.Equal(users, []string{"bwf"}) {
		t.Fatalf("sysusers accounts %q, want [bwf]", users)
	}
	lines := unitLines(read(t, "packaging/linux/bwfd.service"))
	for _, want := range []string{"User=" + users[0], "Group=" + users[0], "Environment=BWF_SOCKET_GROUP=" + users[0]} {
		if !slices.Contains(lines, want) {
			t.Errorf("bwfd.service lacks %q (the sysusers account)", want)
		}
	}
}

// TestLaunchAgent: the macOS postinstall writes the same LaunchAgent the
// tray's "Start at login" writes, byte for byte, so the tray reads it as
// its own (contracts §27.11.1).
func TestLaunchAgent(t *testing.T) {
	want, err := tray.LaunchAgentPlist("/Applications/bwf.app/Contents/MacOS/bwf-tray", []string{"--start-bwfd"})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, "packaging/macos/com.backupwithfriends.bwf-tray.plist.in"); got != want {
		t.Errorf("the LaunchAgent template differs from tray.LaunchAgentPlist:\n%s\nwant:\n%s", got, want)
	}
	// postinstall installs it under that name.
	if !strings.Contains(read(t, "packaging/macos/postinstall"), "LABEL=com.backupwithfriends.bwf-tray") {
		t.Error("postinstall does not name the agent com.backupwithfriends.bwf-tray")
	}
}

// TestMSIRunValue: the MSI's start-at-login entry is the tray's own Run
// value, and it starts the tray with --start-bwfd (contracts §27.10).
func TestMSIRunValue(t *testing.T) {
	var doc struct {
		Values []struct {
			Root  string `xml:"Root,attr"`
			Key   string `xml:"Key,attr"`
			Name  string `xml:"Name,attr"`
			Value string `xml:"Value,attr"`
		} `xml:"Product>Directory>Directory>Directory>Directory>Component>RegistryValue"`
	}
	if err := xml.Unmarshal([]byte(read(t, "packaging/windows/bwf.wxs")), &doc); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, v := range doc.Values {
		if v.Key != tray.RunKey {
			continue
		}
		found = true
		if v.Root != "HKCU" || v.Name != tray.RunValueName {
			t.Errorf("Run value %s\\%s name %q, want HKCU and %q", v.Root, v.Key, v.Name, tray.RunValueName)
		}
		if v.Value != `"[INSTALLDIR]bwf-tray.exe" --start-bwfd` {
			t.Errorf("Run value data %q", v.Value)
		}
	}
	if !found {
		t.Error("the MSI writes no Run value")
	}
}

// TestMSIUpgrade: the MSI is a major upgrade that also replaces an
// installed copy of the same version (development builds of one base
// share a ProductVersion), and refuses a downgrade. msi-build.sh checks
// the built Upgrade table (contracts §27.10).
func TestMSIUpgrade(t *testing.T) {
	var doc struct {
		Upgrade []struct {
			Same      string `xml:"AllowSameVersionUpgrades,attr"`
			Downgrade string `xml:"DowngradeErrorMessage,attr"`
		} `xml:"Product>MajorUpgrade"`
	}
	if err := xml.Unmarshal([]byte(read(t, "packaging/windows/bwf.wxs")), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Upgrade) != 1 || doc.Upgrade[0].Same != "yes" || doc.Upgrade[0].Downgrade == "" {
		t.Errorf("MajorUpgrade = %+v, want one with AllowSameVersionUpgrades=\"yes\" and a DowngradeErrorMessage", doc.Upgrade)
	}
	if !strings.Contains(read(t, "packaging/build/msi-build.sh"), "WIX_SAME_VERSION_UPGRADE_DETECTED") {
		t.Error("msi-build.sh does not check the same-version upgrade row")
	}
}

// TestMSIStopActions: before an upgrade or a removal the MSI ends the
// trays, then runs the installed tray with --stop-bwfd (a flag bwf-tray
// has), then ends what is left of bwfd, in that order, only when
// something is installed; msi-build.sh checks the built tables (owner
// decision after M8).
func TestMSIStopActions(t *testing.T) {
	var doc struct {
		Actions []struct {
			ID       string `xml:"Id,attr"`
			Property string `xml:"Property,attr"`
			Value    string `xml:"Value,attr"`
			Exe      string `xml:"ExeCommand,attr"`
			Return   string `xml:"Return,attr"`
		} `xml:"Product>CustomAction"`
		Seq []struct {
			Action string `xml:"Action,attr"`
			After  string `xml:"After,attr"`
			Cond   string `xml:",chardata"`
		} `xml:"Product>InstallExecuteSequence>Custom"`
	}
	if err := xml.Unmarshal([]byte(read(t, "packaging/windows/bwf.wxs")), &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, a := range doc.Actions {
		got[a.ID] = a.Property + "|" + a.Value + a.Exe + "|" + a.Return
	}
	want := map[string]string{
		"BwfSetTaskkill":      "BWF_TASKKILL|[System64Folder]taskkill.exe|",
		"BwfSetInstalledTray": "BWF_INSTALLED_TRAY|[INSTALLDIR]bwf-tray.exe|",
		"BwfEndTrays":         "BWF_TASKKILL|/F /IM bwf-tray.exe|ignore",
		"BwfStopBwfd":         `BWF_INSTALLED_TRAY|--stop-bwfd --data "[LocalAppDataFolder]bwf"|ignore`,
		"BwfEndBwfd":          "BWF_TASKKILL|/F /T /IM bwfd.exe|ignore",
	}
	if !maps.Equal(got, want) {
		t.Errorf("custom actions %v, want %v", got, want)
	}
	order := []string{"CostFinalize", "BwfSetTaskkill", "BwfSetInstalledTray", "BwfEndTrays", "BwfStopBwfd", "BwfEndBwfd"}
	if len(doc.Seq) != len(order)-1 {
		t.Fatalf("sequence %+v", doc.Seq)
	}
	for i, s := range doc.Seq {
		if s.Action != order[i+1] || s.After != order[i] ||
			s.Cond != "Installed OR WIX_UPGRADE_DETECTED OR WIX_SAME_VERSION_UPGRADE_DETECTED" {
			t.Errorf("sequence row %d: %+v", i, s)
		}
	}
	if !strings.Contains(read(t, "cmd/bwf-tray/main.go"), `fs.BoolVar(&o.stopBwfd, "stop-bwfd"`) {
		t.Error("bwf-tray has no --stop-bwfd flag")
	}
	if !strings.Contains(read(t, "packaging/build/msi-build.sh"), "want_ca BwfStopBwfd 114") {
		t.Error("msi-build.sh does not check the stop actions")
	}
}

// TestResticPins: five pinned restic downloads, each a SHA-256 and a name
// (contracts §27.12).
func TestResticPins(t *testing.T) {
	var names []string
	line := regexp.MustCompile(`^[0-9a-f]{64}  (restic_0\.18\.1_\S+)$`)
	sc := bufio.NewScanner(strings.NewReader(read(t, "packaging/restic/restic-0.18.1.sha256")))
	for sc.Scan() {
		m := line.FindStringSubmatch(sc.Text())
		if m == nil {
			t.Errorf("bad line %q", sc.Text())
			continue
		}
		names = append(names, m[1])
	}
	slices.Sort(names)
	want := []string{
		"restic_0.18.1_darwin_amd64.bz2", "restic_0.18.1_darwin_arm64.bz2",
		"restic_0.18.1_linux_amd64.bz2", "restic_0.18.1_linux_arm64.bz2",
		"restic_0.18.1_windows_amd64.zip",
	}
	if !slices.Equal(names, want) {
		t.Errorf("pinned %q, want %q", names, want)
	}
}

// TestToolsModule: the tools module uses the standard library only
// (contracts §27.13.4).
func TestToolsModule(t *testing.T) {
	for _, l := range strings.Split(read(t, "tools/go.mod"), "\n") {
		if f := strings.Fields(l); len(f) > 0 && (f[0] == "require" || f[0] == "replace") {
			t.Errorf("tools/go.mod has %q", l)
		}
	}
}

// TestReleaseScriptNeverPublishes: scripts/release.sh, ignoring comment
// lines, pulls only by digest-pinned reference, never uses sudo, pushes
// only into local oci-archive files, and uploads nothing.
func TestReleaseScriptNeverPublishes(t *testing.T) {
	for i, l := range strings.Split(read(t, "scripts/release.sh"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		bad := ""
		switch {
		case strings.Contains(l, "docker://"):
			bad = "docker://"
		case regexp.MustCompile(`\bsudo\b`).MatchString(l):
			bad = "sudo"
		case regexp.MustCompile(`\bpush\b`).MatchString(l) && !strings.Contains(l, "oci-archive:"):
			bad = "push outside oci-archive:"
		case strings.Contains(l, "--upload-file") || strings.Contains(l, "curl -T"):
			bad = "an upload"
		}
		if bad != "" {
			t.Errorf("scripts/release.sh:%d has %s: %s", i+1, bad, l)
		}
	}
}

// TestNoHomePaths: no file under packaging/, scripts/, tools/ or
// test/container holds an absolute path under /home/ or /Users/ (a
// developer's machine leaking into what ships; examples use /srv and ~).
func TestNoHomePaths(t *testing.T) {
	re := regexp.MustCompile(`(^|[^A-Za-z0-9_.~$])/(home|Users)/[A-Za-z0-9_.-]`)
	for _, dir := range []string{"packaging", "scripts", "tools", "test/container"} {
		filepath.WalkDir(filepath.Join(root, dir), func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for i, l := range strings.Split(string(b), "\n") {
				if re.MatchString(l) {
					t.Errorf("%s:%d: %s", p, i+1, strings.TrimSpace(l))
				}
			}
			return nil
		})
	}
}

// TestCompletionPackaged: the completion scripts exist (cmd/bwf's test
// keeps them current), the release script puts them into the deb, the rpm
// and the archives, and the rpm lists them.
func TestCompletionPackaged(t *testing.T) {
	for _, f := range []string{"bwf.bash", "_bwf", "bwf.fish", "bwf.ps1"} {
		if !strings.Contains(read(t, "packaging/completion/"+f), "bwf") {
			t.Errorf("packaging/completion/%s is empty or missing", f)
		}
	}
	rel, spec := read(t, "scripts/release.sh"), read(t, "packaging/rpm/bwf.spec.in")
	for _, want := range []string{
		"/usr/share/bash-completion/completions/bwf",
		"/usr/share/fish/vendor_completions.d/bwf.fish",
		"/usr/share/zsh/vendor-completions/_bwf",
		"/usr/share/zsh/site-functions/_bwf",
		"packaging/completion/bwf.ps1",
	} {
		if !strings.Contains(rel, want) {
			t.Errorf("scripts/release.sh does not install %s", want)
		}
	}
	for _, want := range []string{
		"%{_datadir}/bash-completion/completions/bwf",
		"%{_datadir}/zsh/site-functions/_bwf",
		"%{_datadir}/fish/vendor_completions.d/bwf.fish",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("packaging/rpm/bwf.spec.in does not list %s", want)
		}
	}
}
