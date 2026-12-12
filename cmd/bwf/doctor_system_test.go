package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

const powercfgOut = `Power Scheme GUID: 381b4222-f694-41f0-9685-ff5bb260df2e  (Balanced)
  Subgroup GUID: 238c9fa8-0aad-41ed-83f4-97be242c8f20  (Sleep)
    GUID Alias: SUB_SLEEP
    Power Setting GUID: 29f6c1db-86da-48c5-9fdb-f2b67b1f44da  (Sleep after)
      GUID Alias: STANDBYIDLE
      Minimum Possible Setting: 0x00000000
      Maximum Possible Setting: 0xffffffff
      Possible Settings increment: 0x00000001
      Possible Settings units: Seconds
    Current AC Power Setting Index: 0x00000708
    Current DC Power Setting Index: 0x00000384
`

const pmsetOut = `System-wide power settings:
Currently in use:
 standby              1
 Sleep On Power Button 1
 hibernatefile        /var/vm/sleepimage
 powernap             1
 sleep                10 (sleep prevented by sharingd)
 displaysleep         10
 disksleep            10
`

// TestSleepParsers: powercfg's AC index (in seconds; translated words
// fall back to the second-last index) and pmset's sleep minutes.
func TestSleepParsers(t *testing.T) {
	if d, ok := windowsSleepAC(powercfgOut); !ok || d != 30*time.Minute {
		t.Errorf("powercfg: %v %v", d, ok)
	}
	translated := strings.NewReplacer("Current AC Power Setting Index", "Aktueller Wechselstrom-Einstellungsindex",
		"Current DC Power Setting Index", "Aktueller Gleichstrom-Einstellungsindex").Replace(powercfgOut)
	if d, ok := windowsSleepAC(translated); !ok || d != 30*time.Minute {
		t.Errorf("translated powercfg: %v %v", d, ok)
	}
	never := strings.Replace(powercfgOut, "Index: 0x00000708", "Index: 0x00000000", 1)
	if d, ok := windowsSleepAC(never); !ok || d != 0 {
		t.Errorf("never: %v %v", d, ok)
	}
	if _, ok := windowsSleepAC("nothing"); ok {
		t.Error("garbage read")
	}
	if d, ok := macSleep(pmsetOut); !ok || d != 10*time.Minute {
		t.Errorf("pmset: %v %v", d, ok)
	}
	if d, ok := macSleep(strings.Replace(pmsetOut, "sleep                10", "sleep                0", 1)); !ok || d != 0 {
		t.Errorf("pmset never: %v %v", d, ok)
	}
}

// TestDoctorSystemChecks: the system install's checks of contracts §35.8
// that bwf makes itself, on Windows and macOS, with sleep on a server
// only.
func TestDoctorSystemChecks(t *testing.T) {
	runs := map[string]string{}
	run := func(_ context.Context, name string, args ...string) (string, error) {
		k := name + " " + strings.Join(args, " ")
		for p, out := range runs {
			if strings.HasPrefix(k, p) {
				if strings.HasPrefix(out, "ERR:") {
					return "", errors.New(out[4:])
				}
				return out, nil
			}
		}
		return "", errors.New("not found: " + k)
	}
	f := &fakeSCM{acct: `NT SERVICE\bwfd`}
	ops := f.ops()
	state := "running"
	ops.state = func() (string, error) { return state, nil }
	c := &cli{svc: &svcHost{goos: "windows", win: ops}}
	runs["netsh"] = "Rule Name:                            bwf (bwfd)\n"
	runs["powercfg"] = powercfgOut
	got := c.doctorSystem(doctorHooks{goos: "windows", run: run}, "box")
	want := []string{"service warn The bwfd service runs as NT SERVICE\\bwfd: it may not tell administrators", "firewall ok", "sleep warn This computer sleeps after 30m0s"}
	checkChecks(t, "windows", got, want)
	f.acct = "LocalSystem"
	got = c.doctorSystem(doctorHooks{goos: "windows", run: run}, "box")
	checkChecks(t, "windows LocalSystem", got, []string{"service ok The bwfd service runs as LocalSystem", "firewall ok", "sleep warn"})
	state = "stopped"
	runs["netsh"] = "No rules match the specified criteria.\n"
	got = c.doctorSystem(doctorHooks{goos: "windows", run: run}, "device")
	checkChecks(t, "windows stopped", got, []string{"service fail The bwfd service is stopped", "firewall fail"})

	dir := t.TempDir()
	h, _ := svcTest(t, "_bwf")
	h.plist = dir + "/missing.plist"
	c = &cli{svc: h}
	runs = map[string]string{
		"/bin/launchctl": "state = running",
		"/usr/libexec/ApplicationFirewall/socketfilterfw --getglobalstate": "Firewall is enabled. (State = 1)",
		"/usr/libexec/ApplicationFirewall/socketfilterfw --getappblocked":  "The application is permitted",
		"/usr/bin/pmset": strings.Replace(pmsetOut, "sleep                10", "sleep                0", 1),
	}
	got = c.doctorSystem(doctorHooks{goos: "darwin", run: run}, "box")
	checkChecks(t, "darwin", got, []string{"service ok The bwfd LaunchDaemon is loaded", "firewall ok The firewall lets", "sleep ok"})
	runs["/usr/libexec/ApplicationFirewall/socketfilterfw --getglobalstate"] = "Firewall is disabled. (State = 0)"
	runs["/bin/launchctl"] = "ERR:Could not find service"
	got = c.doctorSystem(doctorHooks{goos: "darwin", run: run}, "device")
	checkChecks(t, "darwin off", got, []string{"service fail", "firewall ok The firewall is off"})
	if c.doctorSystem(doctorHooks{goos: "linux", run: run}, "box") != nil {
		t.Error("checks on Linux")
	}
}

func checkChecks(t *testing.T, what string, got []localapi.DoctorCheck, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d checks %+v, want %v", what, len(got), got, want)
	}
	for i, ck := range got {
		if s := ck.ID + " " + ck.Status + " " + ck.Message; !strings.HasPrefix(s, want[i]) {
			t.Errorf("%s: check %d is %q, want %q...", what, i, s, want[i])
		}
	}
}
