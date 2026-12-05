package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/daemon"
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
