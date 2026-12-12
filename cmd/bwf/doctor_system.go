package main

import (
	"context"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/launchd"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// The checks bwf doctor adds on a system install (contracts §35.8) that
// the client makes itself, whether bwfd answers or not: the service and
// its account, the firewall rule, and (on a server) sleep. bwfd adds the
// data folder's protection and, on macOS, Full Disk Access.

// doctorSystem are those checks for a system install on h.goos.
func (c *cli) doctorSystem(h doctorHooks, role string) []localapi.DoctorCheck {
	cx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sh := c.svc
	if sh == nil {
		sh = thisSvcHost()
	}
	var out []localapi.DoctorCheck
	switch h.goos {
	case "windows":
		out = append(out, windowsServiceCheck(sh.win))
		fw, err := h.run(cx, "netsh", "advfirewall", "firewall", "show", "rule", "name=all", "dir=in")
		out = append(out, windowsFirewallCheck(fw, err))
	case "darwin":
		_, err := h.run(cx, "/bin/launchctl", "print", "system/"+launchd.Label)
		account := ""
		if b, rerr := os.ReadFile(sh.plist); rerr == nil {
			account = launchd.Account(string(b))
		}
		out = append(out, macServiceCheck(err == nil, account))
		const fwTool = "/usr/libexec/ApplicationFirewall/socketfilterfw"
		global, gerr := h.run(cx, fwTool, "--getglobalstate")
		var app string
		var aerr error
		if gerr == nil && !macFirewallOff(global) {
			app, aerr = h.run(cx, fwTool, "--getappblocked", launchd.HelperDir+"/bwfd")
		}
		out = append(out, macFirewallCheck(global, gerr, app, aerr))
	default:
		return nil
	}
	if role == state.RoleBox {
		out = append(out, c.sleepCheck(cx, h))
	}
	return out
}

// windowsServiceCheck: the bwfd service runs, and as which account.
func windowsServiceCheck(w *winOps) localapi.DoctorCheck {
	ck := localapi.DoctorCheck{ID: localapi.DoctorService}
	if w == nil || !w.installed() {
		ck.Status, ck.Message = localapi.DoctorFail, "The bwfd service is not installed"
		ck.Fix = "Install bwf for all users again (the system MSI)"
		return ck
	}
	acct, err := w.account()
	if err != nil {
		acct = "an account bwf could not read"
	}
	st, err := w.state()
	switch {
	case err != nil:
		ck.Status, ck.Message = localapi.DoctorWarn, "Could not read the bwfd service's state: "+err.Error()
	case st != "running":
		ck.Status, ck.Message = localapi.DoctorFail, "The bwfd service is "+st+" (account "+acct+")"
		ck.Fix = "As an administrator: sc start bwfd"
	case winAccountName(acct) != winLocalSystem:
		// Measured with NT SERVICE\bwfd (contracts §35.3).
		ck.Status, ck.Message = localapi.DoctorWarn, "The bwfd service runs as "+acct+": it may not tell administrators from other accounts, so bwf can only show the status, nor read every account's folders"
		ck.Fix = "As an administrator: bwf service account LocalSystem"
	default:
		ck.Status, ck.Message = localapi.DoctorOK, "The bwfd service runs as "+acct
	}
	return ck
}

// macServiceCheck: the LaunchDaemon is loaded, and as which account.
func macServiceCheck(loaded bool, account string) localapi.DoctorCheck {
	ck := localapi.DoctorCheck{ID: localapi.DoctorService}
	if account == "" {
		account = "an account bwf could not read"
	}
	if !loaded {
		ck.Status, ck.Message = localapi.DoctorFail, "The bwfd LaunchDaemon is not loaded (account "+account+")"
		ck.Fix = "sudo launchctl bootstrap system " + launchd.PlistPath
		return ck
	}
	ck.Status, ck.Message = localapi.DoctorOK, "The bwfd LaunchDaemon is loaded, as "+account
	return ck
}

// windowsFirewallCheck: the inbound rule the system MSI adds (contracts
// §35.6) is there. netsh's own words are translated; the rule's name is
// not.
func windowsFirewallCheck(out string, err error) localapi.DoctorCheck {
	ck := localapi.DoctorCheck{ID: localapi.DoctorFirewall}
	switch {
	case err != nil && !strings.Contains(out, firewallRuleName):
		ck.Status, ck.Message = localapi.DoctorWarn, "Could not read the firewall rules: "+err.Error()
	case strings.Contains(out, firewallRuleName):
		ck.Status, ck.Message = localapi.DoctorOK, "The firewall lets friends reach bwfd (rule \""+firewallRuleName+"\")"
	default:
		ck.Status, ck.Message = localapi.DoctorFail, "The firewall rule \""+firewallRuleName+"\" is missing: friends may not reach bwfd"
		ck.Fix = "As an administrator: \"%ProgramFiles%\\bwf\\bwfd.exe\" firewall add"
	}
	return ck
}

// firewallRuleName is the rule bwfd firewall add makes (cmd/bwfd).
const firewallRuleName = "bwf (bwfd)"

// macFirewallOff: socketfilterfw --getglobalstate says the firewall is
// off ("Firewall is disabled. (State = 0)").
func macFirewallOff(global string) bool { return strings.Contains(global, "State = 0") }

// macFirewallCheck: the application firewall is off, or lets bwfd
// receive (the system package's postinstall adds it).
func macFirewallCheck(global string, gerr error, app string, aerr error) localapi.DoctorCheck {
	ck := localapi.DoctorCheck{ID: localapi.DoctorFirewall}
	switch {
	case gerr != nil:
		ck.Status, ck.Message = localapi.DoctorWarn, "Could not read the firewall's state: "+gerr.Error()
	case macFirewallOff(global):
		ck.Status, ck.Message = localapi.DoctorOK, "The firewall is off"
	case aerr != nil:
		ck.Status, ck.Message = localapi.DoctorWarn, "Could not read whether the firewall lets bwfd receive: "+aerr.Error()
	case strings.Contains(app, "permitted"):
		ck.Status, ck.Message = localapi.DoctorOK, "The firewall lets friends reach bwfd"
	default:
		ck.Status, ck.Message = localapi.DoctorFail, "The firewall blocks bwfd: friends cannot reach it"
		ck.Fix = "sudo /usr/libexec/ApplicationFirewall/socketfilterfw --unblockapp " + launchd.HelperDir + "/bwfd"
	}
	return ck
}

// sleepCheck warns when a server sleeps on AC power: while it sleeps,
// friends cannot reach it.
func (c *cli) sleepCheck(cx context.Context, h doctorHooks) localapi.DoctorCheck {
	ck := localapi.DoctorCheck{ID: localapi.DoctorSleep}
	var after time.Duration
	var ok bool
	var fix string
	switch h.goos {
	case "windows":
		out, err := h.run(cx, "powercfg", "/query", "SCHEME_CURRENT", "SUB_SLEEP", "STANDBYIDLE")
		if err == nil {
			after, ok = windowsSleepAC(out)
		}
		fix = "Settings, System, Power: set \"Put my device to sleep\" (plugged in) to Never\nOr as an administrator: powercfg /change standby-timeout-ac 0"
	case "darwin":
		out, err := h.run(cx, "/usr/bin/pmset", "-g")
		if err == nil {
			after, ok = macSleep(out)
		}
		fix = "System Settings, Energy: prevent automatic sleeping\nOr: sudo pmset -c sleep 0"
	}
	switch {
	case !ok:
		ck.Status, ck.Message = localapi.DoctorWarn, "Could not read when this computer sleeps"
	case after == 0:
		ck.Status, ck.Message = localapi.DoctorOK, "This computer does not sleep on its own (on mains power)"
	default:
		ck.Status = localapi.DoctorWarn
		ck.Message = "This computer sleeps after " + after.String() + " without use: while asleep, your friends cannot reach it"
		ck.Fix = fix
	}
	return ck
}

// hexIndex is a line of powercfg /query that ends in a setting index.
var hexIndex = regexp.MustCompile(`(?m)^\s*([^:\r\n]*):\s*0x([0-9a-fA-F]+)\s*$`)

// windowsSleepAC reads powercfg /query SCHEME_CURRENT SUB_SLEEP
// STANDBYIDLE: the "Current AC Power Setting Index" in seconds (0:
// never). Its words are translated: the line that says "AC", else the
// second-last index (powercfg lists AC, then DC, last).
func windowsSleepAC(out string) (time.Duration, bool) {
	m := hexIndex.FindAllStringSubmatch(out, -1)
	var v string
	for _, l := range m {
		if strings.Contains(l[1], " AC ") {
			v = l[2]
		}
	}
	if v == "" {
		if len(m) < 2 {
			return 0, false
		}
		v = m[len(m)-2][2]
	}
	n, err := strconv.ParseUint(v, 16, 32)
	if err != nil {
		return 0, false
	}
	return time.Duration(n) * time.Second, true
}

// pmsetSleep is pmset -g's "sleep" line (minutes; 0: never).
var pmsetSleep = regexp.MustCompile(`(?m)^\s*sleep\s+(\d+)`)

// macSleep reads pmset -g: the system's sleep timer.
func macSleep(out string) (time.Duration, bool) {
	m := pmsetSleep.FindStringSubmatch(out)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return time.Duration(n) * time.Minute, true
}
