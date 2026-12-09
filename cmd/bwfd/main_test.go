package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/state"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseConfigPrecedence(t *testing.T) {
	e := env(map[string]string{
		"BWF_DATA":       "/env/data",
		"BWF_RENDEZVOUS": "http://env.example:8080",
		"BWF_UDP_PORT":   "5000",
		"BWF_LOG_LEVEL":  "warn",
	})

	// Environment only.
	cfg, level, err := parseConfig(nil, e, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != "/env/data" || cfg.Rendezvous != "http://env.example:8080" || cfg.RendezvousSource != "env" ||
		cfg.UDPPort == nil || *cfg.UDPPort != 5000 || level != slog.LevelWarn {
		t.Fatalf("env config = %+v level %v", cfg, level)
	}

	// Flags win.
	cfg, level, err = parseConfig([]string{"--data", "/flag/data", "--rendezvous", "flag.example",
		"--udp-port", "0", "--log-level", "debug", "--socket", "/s"}, e, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != "/flag/data" || cfg.Rendezvous != "flag.example" || cfg.RendezvousSource != "flag" ||
		cfg.UDPPort == nil || *cfg.UDPPort != 0 || level != slog.LevelDebug || cfg.SocketPath != "/s" {
		t.Fatalf("flag config = %+v level %v", cfg, level)
	}

	// Neither: the state setting is used (nil / empty), and a default data
	// directory is chosen.
	cfg, level, err = parseConfig(nil, env(map[string]string{"XDG_DATA_HOME": "/xdg"}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UDPPort != nil || cfg.Rendezvous != "" || cfg.RendezvousSource != "" || cfg.DataDir == "" || level != slog.LevelInfo {
		t.Fatalf("default config = %+v level %v", cfg, level)
	}
}

func TestFastTimers(t *testing.T) {
	cfg, _, err := parseConfig(nil, env(map[string]string{"BWF_TEST_FAST_TIMERS": "1"}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Timing == nil || *cfg.Timing != daemon.FastTiming() {
		t.Fatalf("fast timers not set: %+v", cfg.Timing)
	}
	for _, v := range []string{"", "0"} {
		cfg, _, err := parseConfig(nil, env(map[string]string{"BWF_TEST_FAST_TIMERS": v}), io.Discard)
		if err != nil || cfg.Timing != nil {
			t.Fatalf("BWF_TEST_FAST_TIMERS=%q: %+v, %v", v, cfg.Timing, err)
		}
	}
	if _, _, err := parseConfig(nil, env(map[string]string{"BWF_TEST_FAST_TIMERS": "yes"}), io.Discard); err == nil {
		t.Fatal("bad BWF_TEST_FAST_TIMERS accepted")
	}
}

func TestParseConfigErrors(t *testing.T) {
	for _, args := range [][]string{
		{"--udp-port", "65536"},
		{"--udp-port", "x"},
		{"--log-level", "loud"},
		{"--nope"},
		{"extra"},
	} {
		if _, _, err := parseConfig(args, env(nil), io.Discard); err == nil {
			t.Errorf("parseConfig(%v): no error", args)
		}
	}
	_, _, err := parseConfig(nil, env(map[string]string{"BWF_UDP_PORT": "-1"}), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "(env)") {
		t.Errorf("bad env port: %v", err)
	}
}

func TestRunRefusesBadRendezvous(t *testing.T) {
	var out strings.Builder
	code := run([]string{"--data", t.TempDir(), "--rendezvous", "ftp://x"}, env(nil), &out)
	if code != 1 || !strings.Contains(out.String(), "only https:// and http://") {
		t.Fatalf("code %d, output %q", code, out.String())
	}
}

// TestParseConfigWeb: bwfd always serves the web UI; --web wins over
// BWF_WEB, and the source is reported.
func TestParseConfigWeb(t *testing.T) {
	cfg, _, err := parseConfig(nil, env(nil), io.Discard)
	if err != nil || !cfg.WebUI || cfg.WebAddr != "" || cfg.WebAddrSource != "" {
		t.Fatalf("default: %+v %v", cfg, err)
	}
	cfg, _, err = parseConfig(nil, env(map[string]string{"BWF_WEB": " off "}), io.Discard)
	if err != nil || cfg.WebAddr != "off" || cfg.WebAddrSource != "env" {
		t.Fatalf("env: %q %q %v", cfg.WebAddr, cfg.WebAddrSource, err)
	}
	cfg, _, err = parseConfig([]string{"--web", "127.0.0.1:8421"}, env(map[string]string{"BWF_WEB": "off"}), io.Discard)
	if err != nil || cfg.WebAddr != "127.0.0.1:8421" || cfg.WebAddrSource != "flag" {
		t.Fatalf("flag: %q %q %v", cfg.WebAddr, cfg.WebAddrSource, err)
	}
}

// TestHoldTestVariables: the delete hold's test schedule (contracts
// §21.13).
func TestHoldTestVariables(t *testing.T) {
	cfg, _, err := parseConfig(nil, env(map[string]string{
		"BWF_TEST_HOLD_DAY": "2s", "BWF_TEST_HOLD_PURGE": "1s", "BWF_TEST_HOLD_WINDOW": "30s",
	}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if tm := cfg.Timing; tm == nil || tm.HoldDay != 2*time.Second || tm.HoldPurge != time.Second || tm.HoldBurstWindow != 30*time.Second {
		t.Fatalf("timing = %+v", cfg.Timing)
	}
	if _, _, err := parseConfig(nil, env(map[string]string{"BWF_TEST_HOLD_DAY": "0s"}), io.Discard); err == nil {
		t.Fatal("a zero hold day accepted")
	}
	// A 2 s day lowers the floor to 14 s; no or a long day keeps it.
	if got := minPurgeHold(cfg.Timing, 24*time.Hour); got != 14*time.Second {
		t.Errorf("floor with a 2 s day: %v", got)
	}
	long := daemon.DefaultTiming()
	long.HoldDay = 48 * time.Hour
	for _, tm := range []*daemon.Timing{nil, {}, &long} {
		if got := minPurgeHold(tm, 24*time.Hour); got != 24*time.Hour {
			t.Errorf("floor with %+v: %v", tm, got)
		}
	}
}

// TestParseOverrides: the flags and variables of contracts §23.6.3: a flag
// wins over its variable, the source is recorded, nothing is set when
// neither is given, and an invalid value is a usage error naming the flag
// or the variable and the range.
func TestParseOverrides(t *testing.T) {
	e := env(map[string]string{
		"BWF_DATA":               "/d",
		"BWF_FORWARDER_PORT":     "9000",
		"BWF_ALERT_UNREACHABLE":  "36h",
		"BWF_ALERT_SNAPSHOT_AGE": "0",
		"BWF_ALERT_GRACE_LEAD":   "14",
	})
	cfg, _, err := parseConfig(nil, e, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	o := cfg.AlertOverrides
	if cfg.ForwarderFirstPort == nil || *cfg.ForwarderFirstPort != 9000 || cfg.ForwarderFirstPortSource != "env" ||
		o.UnreachableAfter == nil || *o.UnreachableAfter != 36*time.Hour || o.UnreachableSource != "env" ||
		o.SnapshotMaxAge == nil || *o.SnapshotMaxAge != 0 || o.GraceLeadDays == nil || *o.GraceLeadDays != 14 {
		t.Fatalf("env: %+v %+v", cfg, o)
	}
	cfg, _, err = parseConfig([]string{"--forwarder-port", "10000", "--alert-unreachable", "2d", "--alert-snapshot-age", "1.5d", "--alert-grace-lead", "3"}, e, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	o = cfg.AlertOverrides
	if *cfg.ForwarderFirstPort != 10000 || cfg.ForwarderFirstPortSource != "flag" || *o.UnreachableAfter != 48*time.Hour ||
		o.UnreachableSource != "flag" || *o.SnapshotMaxAge != 36*time.Hour || *o.GraceLeadDays != 3 || o.GraceLeadSource != "flag" {
		t.Fatalf("flags: %+v %+v", cfg, o)
	}
	cfg, _, err = parseConfig(nil, env(map[string]string{"BWF_DATA": "/d"}), io.Discard)
	if err != nil || cfg.ForwarderFirstPort != nil || cfg.AlertOverrides != (daemon.AlertOverrides{}) {
		t.Fatalf("none: %+v %v", cfg, err)
	}
	for _, tc := range []struct {
		args []string
		env  map[string]string
		want string
	}{
		{[]string{"--forwarder-port", "1023"}, nil, "--forwarder-port: invalid port \"1023\": use 1024 to 65535"},
		{[]string{"--forwarder-port", "70000"}, nil, "--forwarder-port"},
		{nil, map[string]string{"BWF_FORWARDER_PORT": "x"}, "BWF_FORWARDER_PORT (env)"},
		{[]string{"--alert-unreachable", "-1h"}, nil, "--alert-unreachable"},
		{[]string{"--alert-snapshot-age", "4000d"}, nil, "up to 3650d"},
		{[]string{"--alert-grace-lead", "0"}, nil, "--alert-grace-lead: invalid number of days \"0\": use 1 to 365"},
		{nil, map[string]string{"BWF_ALERT_GRACE_LEAD": "366"}, "BWF_ALERT_GRACE_LEAD (env)"},
	} {
		m := map[string]string{"BWF_DATA": "/d"}
		for k, v := range tc.env {
			m[k] = v
		}
		_, _, err := parseConfig(tc.args, env(m), io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v %v: %v, want %q", tc.args, tc.env, err, tc.want)
		}
		var b strings.Builder
		if code := run(tc.args, env(m), &b); code != 2 {
			t.Errorf("%v %v: exit %d, want 2", tc.args, tc.env, code)
		}
	}
}

// TestWeekWindowVariable: BWF_TEST_HOLD_WEEK_WINDOW sets the burst week
// window (contracts §23.14).
func TestWeekWindowVariable(t *testing.T) {
	cfg, _, err := parseConfig(nil, env(map[string]string{"BWF_DATA": "/d", "BWF_TEST_HOLD_WEEK_WINDOW": "90s"}), io.Discard)
	if err != nil || cfg.Timing == nil || cfg.Timing.HoldBurstWeekWindow != 90*time.Second {
		t.Fatalf("%+v %v", cfg.Timing, err)
	}
}

// TestParseMode: --mode wins over BWF_MODE; anything but box or device is
// refused (contracts §24.2.1).
func TestParseMode(t *testing.T) {
	cfg, _, err := parseConfig([]string{"--data", "/d"}, env(map[string]string{"BWF_MODE": "device"}), io.Discard)
	if err != nil || cfg.Mode != "device" {
		t.Fatalf("env: %q, %v", cfg.Mode, err)
	}
	cfg, _, err = parseConfig([]string{"--data", "/d", "--mode", "box"}, env(map[string]string{"BWF_MODE": "device"}), io.Discard)
	if err != nil || cfg.Mode != "box" {
		t.Fatalf("flag over env: %q, %v", cfg.Mode, err)
	}
	cfg, _, err = parseConfig([]string{"--data", "/d"}, env(nil), io.Discard)
	if err != nil || cfg.Mode != "" {
		t.Fatalf("none: %q, %v", cfg.Mode, err)
	}
	if _, _, err := parseConfig([]string{"--data", "/d", "--mode", "laptop"}, env(nil), io.Discard); err == nil {
		t.Fatal("--mode client accepted")
	}
}

// TestParseModeNames: --mode and BWF_MODE take server and client; box and
// device, the older names, stay accepted (silently) for existing installs.
func TestParseModeNames(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"server", "box"}, {"client", "device"}, {"box", "box"}, {"device", "device"},
		{" Server ", "box"}, {"CLIENT", "device"},
	} {
		for _, viaEnv := range []bool{false, true} {
			args, e := []string{"--data", "/d", "--mode", c.in}, env(nil)
			if viaEnv {
				args, e = []string{"--data", "/d"}, env(map[string]string{"BWF_MODE": c.in})
			}
			cfg, _, err := parseConfig(args, e, io.Discard)
			if err != nil || cfg.Mode != c.want {
				t.Errorf("%q (env %v): mode %q, %v; want %q", c.in, viaEnv, cfg.Mode, err, c.want)
			}
		}
	}
	_, _, err := parseConfig([]string{"--data", "/d", "--mode", "laptop"}, env(nil), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "use server or client") {
		t.Errorf("--mode laptop: %v", err)
	}
	var help strings.Builder
	parseConfig([]string{"--help"}, env(nil), &help)
	if !strings.Contains(help.String(), "server or client:") || strings.Contains(help.String(), "box or device") {
		t.Errorf("help does not describe --mode server|client: %s", help.String())
	}
}

// TestParseWebAllowRemote: --web-allow-remote and BWF_WEB_ALLOW_REMOTE=1
// (contracts §25.1.1); the daemon checks them against the role.
func TestParseWebAllowRemote(t *testing.T) {
	cfg, _, err := parseConfig(nil, env(nil), io.Discard)
	if err != nil || cfg.WebAllowRemote {
		t.Fatalf("default: %v %v", cfg.WebAllowRemote, err)
	}
	cfg, _, err = parseConfig(nil, env(map[string]string{"BWF_WEB_ALLOW_REMOTE": "1"}), io.Discard)
	if err != nil || !cfg.WebAllowRemote {
		t.Fatalf("env: %v %v", cfg.WebAllowRemote, err)
	}
	cfg, _, err = parseConfig([]string{"--web-allow-remote=false"}, env(map[string]string{"BWF_WEB_ALLOW_REMOTE": "1"}), io.Discard)
	if err != nil || cfg.WebAllowRemote {
		t.Fatalf("the flag wins: %v %v", cfg.WebAllowRemote, err)
	}
	cfg, _, err = parseConfig([]string{"--web-allow-remote"}, env(nil), io.Discard)
	if err != nil || !cfg.WebAllowRemote {
		t.Fatalf("flag: %v %v", cfg.WebAllowRemote, err)
	}
	if _, _, err := parseConfig(nil, env(map[string]string{"BWF_WEB_ALLOW_REMOTE": "yes"}), io.Discard); err == nil {
		t.Fatal("BWF_WEB_ALLOW_REMOTE=yes accepted")
	}
}

// TestResticHelp: --restic's help names the bundled copy before PATH,
// the order restic.Find uses (contracts §27.4.4).
func TestResticHelp(t *testing.T) {
	var out strings.Builder
	_, _, err := parseConfig([]string{"-h"}, env(nil), &out)
	if err == nil {
		t.Fatal("-h: no error")
	}
	i := strings.Index(out.String(), "-restic")
	if i < 0 {
		t.Fatalf("no -restic in the help:\n%s", out.String())
	}
	h := out.String()[i:]
	h = h[:strings.Index(h, "\n  -")]
	if b, p := strings.Index(h, "bundled"), strings.Index(h, "PATH"); b < 0 || p < 0 || b > p {
		t.Errorf("--restic help does not name the bundled copy before PATH: %q", h)
	}
}

// TestRunRoleMismatchExit3: a data directory of the other role ends bwfd
// with status 3, a "bwfd: " line and indented lines (contracts §28.1.2).
func TestRunRoleMismatchExit3(t *testing.T) {
	dir := t.TempDir()
	if _, err := state.Open(dir, state.Options{Role: state.RoleDevice}); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	code := run([]string{"--data", dir, "--mode", "box", "--web", "off"}, env(nil), &out)
	if code != 3 {
		t.Fatalf("status %d, output %q", code, out.String())
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	for len(lines) > 0 && !strings.HasPrefix(lines[0], "bwfd: ") {
		lines = lines[1:] // log lines of the start
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "bwfd: this data directory belongs to a client, not a server:") || len(lines) < 4 {
		t.Fatalf("output %q", out.String())
	}
	for _, l := range lines[1:] {
		if !strings.HasPrefix(l, "  ") || strings.HasPrefix(l, "   ") {
			t.Errorf("line %q is not indented by two spaces", l)
		}
	}
}
