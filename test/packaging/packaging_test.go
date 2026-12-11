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
	if err := xml.Unmarshal([]byte(read(t, "packaging/windows/bwf-user.wxs")), &doc); err != nil {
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

// TestMSIUpgrade: the user MSI is a major upgrade that also replaces an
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
	if err := xml.Unmarshal([]byte(read(t, "packaging/windows/bwf-user.wxs")), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Upgrade) != 1 || doc.Upgrade[0].Same != "yes" || doc.Upgrade[0].Downgrade == "" {
		t.Errorf("MajorUpgrade = %+v, want one with AllowSameVersionUpgrades=\"yes\" and a DowngradeErrorMessage", doc.Upgrade)
	}
	if !strings.Contains(read(t, "packaging/build/msi-build.sh"), "WIX_SAME_VERSION_UPGRADE_DETECTED") {
		t.Error("msi-build.sh does not check the same-version upgrade row")
	}
}

// TestMSITablesSorted: Windows Installer cannot load a table whose rows
// are not in primary-key order (error 2211/2229, msiexec 1603), and the
// pinned wixl writes the Upgrade table of a MajorUpgrade out of order.
// msi-build.sh sorts every table with msi-sort.py right after wixl,
// checks that no table's rows changed but for their order, and fails if
// a table is still out of order (DECISIONS.md, contracts §35.10).
func TestMSITablesSorted(t *testing.T) {
	mb := read(t, "packaging/build/msi-build.sh")
	w := strings.Index(mb, "wixl -a x64")
	s := strings.Index(mb, `python3 "$sorter" "$msi"`)
	d := strings.Index(mb, `diff -r "$t/rows-wixl" "$t/rows-sorted"`)
	c := strings.Index(mb, `python3 "$sorter" --check "$msi" ||`)
	e := strings.Index(mb, "msiinfo export \"$msi\" \"$1\"")
	if w < 0 || s < w || d < s || c < d || e < c {
		t.Error("msi-build.sh does not sort the tables after wixl, compare their rows and check the order before its other checks")
	}
	py := read(t, "packaging/build/msi-sort.py")
	for _, want := range []string{"--check", "MSITYPE_KEY", "sorted(range(rows), key=key)", "two rows with one key"} {
		if !strings.Contains(py, want) {
			t.Errorf("msi-sort.py lacks %q", want)
		}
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
	if err := xml.Unmarshal([]byte(read(t, "packaging/windows/bwf-user.wxs")), &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, a := range doc.Actions {
		if a.ID != "BwfStartTray" { // TestMSIStartTray
			got[a.ID] = a.Property + "|" + a.Value + a.Exe + "|" + a.Return
		}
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

// TestMSIStartTray: after an interactive install, upgrade or repair both
// MSIs start the installed tray with --open-setup (DECISIONS.md, "The
// MSIs start the tray and open the first-run page"): immediate,
// asynchronous without waiting, in the InstallUISequence after
// ExecuteAction (not elevated; skipped by /qn and /qb), never in the
// InstallExecuteSequence.
func TestMSIStartTray(t *testing.T) {
	for kind, args := range map[string]string{
		"user":   "--start-bwfd --open-setup",
		"system": `--socket "[CommonAppDataFolder]bwf\bwfd.sock" --open-setup`,
	} {
		var doc struct {
			Actions []struct {
				ID      string `xml:"Id,attr"`
				FileKey string `xml:"FileKey,attr"`
				Exe     string `xml:"ExeCommand,attr"`
				Execute string `xml:"Execute,attr"`
				Return  string `xml:"Return,attr"`
			} `xml:"Product>CustomAction"`
			UI []struct {
				Action string `xml:"Action,attr"`
				After  string `xml:"After,attr"`
				Cond   string `xml:",chardata"`
			} `xml:"Product>InstallUISequence>Custom"`
			Exec []struct {
				Action string `xml:"Action,attr"`
			} `xml:"Product>InstallExecuteSequence>Custom"`
		}
		if err := xml.Unmarshal([]byte(read(t, "packaging/windows/bwf-"+kind+".wxs")), &doc); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, a := range doc.Actions {
			if a.ID == "BwfStartTray" {
				found = true
				if got := a.FileKey + "|" + a.Exe + "|" + a.Execute + "|" + a.Return; got != "bwf_tray.exe|"+args+"|immediate|asyncNoWait" {
					t.Errorf("%s: BwfStartTray %s", kind, got)
				}
			}
		}
		if !found {
			t.Errorf("%s: no BwfStartTray", kind)
		}
		if len(doc.UI) != 1 || doc.UI[0].Action != "BwfStartTray" || doc.UI[0].After != "ExecuteAction" || doc.UI[0].Cond != `NOT REMOVE~="ALL"` {
			t.Errorf("%s: InstallUISequence %+v", kind, doc.UI)
		}
		for _, e := range doc.Exec {
			if e.Action == "BwfStartTray" {
				t.Errorf("%s: BwfStartTray is in the InstallExecuteSequence", kind)
			}
		}
	}
	if !strings.Contains(read(t, "cmd/bwf-tray/main.go"), `fs.BoolVar(&o.openSetup, "open-setup"`) {
		t.Error("bwf-tray has no --open-setup flag")
	}
	if !strings.Contains(read(t, "packaging/build/msi-build.sh"), "want_ca BwfStartTray 210") {
		t.Error("msi-build.sh does not check BwfStartTray")
	}
	if !strings.Contains(read(t, "test/winsvc/windows-service.ps1"), "NoTrayStarted 'user-install-again'") {
		t.Error("windows-service.ps1 does not check that a silent install starts no tray")
	}
}

// The two MSIs' UpgradeCodes (contracts §27.10, §35.1): fixed for ever.
const (
	userUpgradeCode   = "0606E040-E96B-488F-98FD-D33D732F376E"
	systemUpgradeCode = "BB6CFBC7-BA62-4C4E-B366-BA48D70BBFCF"
)

// wxsProduct is what the MSI tests read of a .wxs file.
type wxsProduct struct {
	UpgradeCode string `xml:"UpgradeCode,attr"`
	Package     struct {
		Scope string `xml:"InstallScope,attr"`
	} `xml:"Package"`
	Upgrade []struct {
		ID       string `xml:"Id,attr"`
		Versions []struct {
			Detect   string `xml:"OnlyDetect,attr"`
			Property string `xml:"Property,attr"`
		} `xml:"UpgradeVersion"`
	} `xml:"Upgrade"`
	Props []struct {
		ID     string `xml:"Id,attr"`
		Search []struct {
			Root string `xml:"Root,attr"`
			Key  string `xml:"Key,attr"`
			Name string `xml:"Name,attr"`
		} `xml:"RegistrySearch"`
	} `xml:"Property"`
	Conditions []struct {
		Message string `xml:"Message,attr"`
		Text    string `xml:",chardata"`
	} `xml:"Condition"`
	Actions []struct {
		ID          string `xml:"Id,attr"`
		FileKey     string `xml:"FileKey,attr"`
		Exe         string `xml:"ExeCommand,attr"`
		Execute     string `xml:"Execute,attr"`
		Impersonate string `xml:"Impersonate,attr"`
		Return      string `xml:"Return,attr"`
	} `xml:"CustomAction"`
	Seq []struct {
		Action   string `xml:"Action,attr"`
		Sequence string `xml:"Sequence,attr"`
		Before   string `xml:"Before,attr"`
		After    string `xml:"After,attr"`
		Cond     string `xml:",chardata"`
	} `xml:"InstallExecuteSequence>Custom"`
}

func readWXS(t *testing.T, path string) wxsProduct {
	t.Helper()
	var doc struct {
		Product wxsProduct `xml:"Product"`
	}
	if err := xml.Unmarshal([]byte(read(t, path)), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Product
}

// TestSystemMSI: the system MSI (packaging/windows/bwf-system.wxs,
// contracts §35.1, §35.2.1, §35.6, §35.9) is per-machine with an
// UpgradeCode of its own, installs and controls the bwfd service, runs
// bwfd firewall add and remove at fixed sequence numbers, starts the
// tray for every account on the system socket, and refuses to install
// next to the installing account's user install (and the user MSI next
// to a system install). msi-build.sh checks the built tables.
func TestSystemMSI(t *testing.T) {
	sys := readWXS(t, "packaging/windows/bwf-system.wxs")
	user := readWXS(t, "packaging/windows/bwf-user.wxs")
	if user.UpgradeCode != userUpgradeCode || sys.UpgradeCode != systemUpgradeCode {
		t.Errorf("UpgradeCodes: user %s, system %s", user.UpgradeCode, sys.UpgradeCode)
	}
	if sys.Package.Scope != "perMachine" || user.Package.Scope != "perUser" {
		t.Errorf("scopes: system %q, user %q", sys.Package.Scope, user.Package.Scope)
	}

	text := read(t, "packaging/windows/bwf-system.wxs")
	var svc struct {
		Install struct {
			Name, DisplayName, Description, Type, Start, ErrorControl, Account, Arguments string `xml:",attr"`
		} `xml:"Product>Directory>Directory>Directory>Component>ServiceInstall"`
		Control struct {
			Name, Start, Stop, Remove, Wait string `xml:",attr"`
		} `xml:"Product>Directory>Directory>Directory>Component>ServiceControl"`
		Files []struct {
			Name string `xml:"Name,attr"`
		} `xml:"Product>Directory>Directory>Directory>Component>File"`
		Values []struct {
			Root  string `xml:"Root,attr"`
			Key   string `xml:"Key,attr"`
			Name  string `xml:"Name,attr"`
			Value string `xml:"Value,attr"`
		} `xml:"Product>Directory>Directory>Directory>Component>RegistryValue"`
		Env []struct {
			Name   string `xml:"Name,attr"`
			System string `xml:"System,attr"`
		} `xml:"Product>Directory>Directory>Directory>Component>Environment"`
	}
	if err := xml.Unmarshal([]byte(text), &svc); err != nil {
		t.Fatal(err)
	}
	in := svc.Install
	if in.Name != "bwfd" || in.DisplayName != "bwf (Backup With Friends)" ||
		in.Description != "Keeps encrypted backups with your friends' computers." ||
		in.Type != "ownProcess" || in.Start != "auto" || in.ErrorControl != "normal" ||
		in.Account != "LocalSystem" || in.Arguments != "--service" {
		t.Errorf("ServiceInstall %+v", in)
	}
	if c := svc.Control; c.Name != "bwfd" || c.Start != "install" || c.Stop != "both" || c.Remove != "uninstall" || c.Wait != "yes" {
		t.Errorf("ServiceControl %+v", c)
	}
	var files []string
	for _, f := range svc.Files {
		files = append(files, f.Name)
	}
	for _, want := range []string{"bwfd.exe", "bwf.exe", "bwf-tray.exe", "restic.exe"} {
		if !slices.Contains(files, want) {
			t.Errorf("the system MSI lacks %s: %v", want, files)
		}
	}
	if !strings.Contains(text, `<Directory Id="ProgramFiles64Folder">`) {
		t.Error("the programs are not in ProgramFiles64Folder")
	}
	run := false
	for _, v := range svc.Values {
		if v.Key == tray.RunKey {
			run = true
			if v.Root != "HKLM" || v.Name != tray.RunValueName ||
				v.Value != `"[INSTALLDIR]bwf-tray.exe" --socket "[CommonAppDataFolder]bwf\bwfd.sock"` {
				t.Errorf("Run value %+v", v)
			}
		}
	}
	if !run {
		t.Error("the system MSI does not start the tray at login")
	}
	if len(svc.Env) != 1 || svc.Env[0].Name != "PATH" || svc.Env[0].System != "yes" {
		t.Errorf("PATH %+v", svc.Env)
	}
	if strings.Contains(text, "--start-bwfd") {
		t.Error("the system MSI starts the tray with --start-bwfd")
	}

	// The firewall actions: the installed bwfd.exe, deferred, not
	// impersonated, ignored, at explicit sequence numbers (wixl misplaces
	// Before="RemoveFiles"); bwfd has the subcommand.
	acts := map[string]string{}
	for _, a := range sys.Actions {
		if strings.HasPrefix(a.ID, "BwfFirewall") {
			acts[a.ID] = a.FileKey + "|" + a.Exe + "|" + a.Execute + "|" + a.Impersonate + "|" + a.Return
		}
	}
	if want := map[string]string{
		"BwfFirewallAdd":    "bwfd.exe|firewall add|deferred|no|ignore",
		"BwfFirewallRemove": "bwfd.exe|firewall remove|deferred|no|ignore",
	}; !maps.Equal(acts, want) {
		t.Errorf("firewall actions %v, want %v", acts, want)
	}
	seq := map[string]string{}
	for _, s := range sys.Seq {
		if strings.HasPrefix(s.Action, "BwfFirewall") {
			if s.Before != "" || s.After != "" {
				t.Errorf("%s is placed by Before/After, not Sequence", s.Action)
			}
			seq[s.Action] = s.Sequence + "|" + s.Cond
		}
	}
	if want := map[string]string{
		"BwfFirewallAdd":    `4010|NOT REMOVE~="ALL"`,
		"BwfFirewallRemove": `3490|REMOVE~="ALL"`,
	}; !maps.Equal(seq, want) {
		t.Errorf("firewall sequence %v, want %v", seq, want)
	}
	bwfd := read(t, "cmd/bwfd/main.go") + read(t, "cmd/bwfd/firewall.go")
	if !strings.Contains(bwfd, `args[0] == "firewall"`) || !strings.Contains(bwfd, `args[0] != "add" && args[0] != "remove"`) {
		t.Error("bwfd has no firewall add|remove")
	}

	// Each installer refuses while it sees the other (best effort).
	search := func(p wxsProduct, prop string) string {
		for _, pr := range p.Props {
			if pr.ID == prop && len(pr.Search) == 1 {
				s := pr.Search[0]
				return s.Root + `\` + s.Key + `\` + s.Name
			}
		}
		return ""
	}
	if got := search(sys, "BWF_USER_INSTALL"); got != `HKCU\Software\Backup With Friends\bwf\programs` {
		t.Errorf("the system MSI's search for a user install: %q", got)
	}
	if got := search(user, "BWF_SYSTEM_INSTALL"); got != `HKLM\Software\Backup With Friends\bwf\system` {
		t.Errorf("the user MSI's search for a system install: %q", got)
	}
	if !strings.Contains(text, `Name="system"`) || !strings.Contains(read(t, "packaging/windows/bwf-user.wxs"), `Name="programs"`) {
		t.Error("an installer does not write the marker the other looks for")
	}
	cond := func(p wxsProduct, want string) {
		t.Helper()
		for _, c := range p.Conditions {
			if strings.TrimSpace(c.Text) == want && strings.Contains(c.Message, "uninstall it first") {
				return
			}
		}
		t.Errorf("no launch condition %q: %+v", want, p.Conditions)
	}
	cond(sys, "Installed OR NOT (BWF_USER_INSTALL OR BWF_USER_PRODUCT)")
	cond(user, "Installed OR NOT BWF_SYSTEM_INSTALL")
	if len(sys.Upgrade) != 1 || sys.Upgrade[0].ID != userUpgradeCode || len(sys.Upgrade[0].Versions) != 1 ||
		sys.Upgrade[0].Versions[0].Detect != "yes" || sys.Upgrade[0].Versions[0].Property != "BWF_USER_PRODUCT" {
		t.Errorf("the system MSI's Upgrade row for the user MSI: %+v", sys.Upgrade)
	}

	// msi-build.sh builds both kinds and checks each; release.sh asks
	// for both.
	mb := read(t, "packaging/build/msi-build.sh")
	for _, want := range []string{"want_ca BwfFirewallAdd 3154", "want_ca BwfFirewallRemove 3154", "ServiceInstall", "ServiceControl",
		"StopServices DeleteServices BwfFirewallRemove RemoveFiles InstallFiles BwfFirewallAdd InstallServices StartServices"} {
		if !strings.Contains(mb, want) {
			t.Errorf("msi-build.sh lacks %q", want)
		}
	}
	rel := read(t, "scripts/release.sh")
	if !strings.Contains(rel, "for kind in user system") || !strings.Contains(rel, `bwf-$VERSION-windows-amd64-$kind.msi`) {
		t.Error("release.sh does not build both MSIs")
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
