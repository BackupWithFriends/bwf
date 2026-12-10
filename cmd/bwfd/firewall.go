package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// bwfd firewall add|remove (contracts §35.6): the system MSI runs these
// to open bwf's UDP port for bwfd.exe in the Windows firewall, and to
// close it again. Windows only.

// firewallRule is the name of bwf's firewall rule.
const firewallRule = "bwf (bwfd)"

// firewall is what firewallMain needs from the system.
type firewall struct {
	// exe is this program's path, links resolved.
	exe func() (string, error)
	// netsh runs netsh with args, written into its command line as they
	// are (the quotes in name="..." included), and returns its output.
	netsh func(args []string) ([]byte, error)
}

// thisFirewall is the real one.
var thisFirewall = firewall{exe: func() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}, netsh: runNetsh}

const firewallUsage = "usage: bwfd firewall add|remove"

// firewallMain is "bwfd firewall ARGS": exit 0 done, 1 failed, 2 usage
// or not Windows.
func firewallMain(goos string, args []string, stderr io.Writer, fw firewall) int {
	if goos != "windows" {
		fmt.Fprintln(stderr, "bwfd: firewall is for Windows: the system installer opens the port with it")
		return 2
	}
	if len(args) != 1 || (args[0] != "add" && args[0] != "remove") {
		fmt.Fprintln(stderr, firewallUsage)
		return 2
	}
	exe, err := fw.exe()
	if err != nil {
		fmt.Fprintln(stderr, "bwfd: firewall: cannot find bwfd's own program file:", err)
		return 1
	}
	return firewallDo(args[0], firewallRule, exe, fw.netsh, stderr)
}

// firewallDo adds or removes the rule name for program exe. Both are
// idempotent: "add" deletes any rule of that name first, so that there
// is exactly one; "remove" succeeds when no rule of that name is left.
func firewallDo(sub, name, exe string, netsh func([]string) ([]byte, error), stderr io.Writer) int {
	switch sub {
	case "add":
		netsh(netshDelete(name)) // none yet: netsh says so and fails; fine
		if out, err := netsh(netshAdd(name, exe)); err != nil {
			fmt.Fprintf(stderr, "bwfd: firewall add: netsh: %v: %s\n", err, strings.TrimSpace(string(out)))
			return 1
		}
		return 0
	case "remove":
		out, err := netsh(netshDelete(name))
		if err == nil {
			return 0
		}
		// netsh fails when there is no such rule; its message depends on
		// the language, so ask whether one is there.
		if _, serr := netsh(netshShow(name)); serr != nil {
			return 0
		}
		fmt.Fprintf(stderr, "bwfd: firewall remove: netsh: %v: %s\n", err, strings.TrimSpace(string(out)))
		return 1
	}
	fmt.Fprintln(stderr, firewallUsage)
	return 2
}

// netshAdd is the command that allows inbound UDP to exe on every
// profile (contracts §35.6). UDP only: the web UI's TCP port stays
// closed unless an administrator opens it.
func netshAdd(name, exe string) []string {
	return []string{"netsh", "advfirewall", "firewall", "add", "rule", `name="` + name + `"`,
		"dir=in", "action=allow", `program="` + exe + `"`, "protocol=UDP", "profile=any"}
}

// netshDelete deletes every rule called name.
func netshDelete(name string) []string {
	return []string{"netsh", "advfirewall", "firewall", "delete", "rule", `name="` + name + `"`}
}

// netshShow shows the rules called name; it fails when there is none.
func netshShow(name string) []string {
	return []string{"netsh", "advfirewall", "firewall", "show", "rule", `name="` + name + `"`}
}
