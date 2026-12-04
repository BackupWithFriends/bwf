// Command bwfd is the Backup With Friends box daemon (plan §3). It runs the
// WireGuard tunnel, pairs with partners through a rendezvous, and serves
// the local API that the bwf command line tool talks to.
//
// Configuration (contracts §11.1). A flag wins over its environment
// variable, which wins over the setting stored in state.json, which wins
// over the built-in default. Flags and variables never change state.json;
// use "bwf settings" for that.
//
//	--data        BWF_DATA        data directory (state.json, socket)
//	--udp-port    BWF_UDP_PORT    UDP port for WireGuard and probes (default: setting, 41820)
//	--rendezvous  BWF_RENDEZVOUS  rendezvous: host[:port], https://... or http://...
//	--socket      BWF_SOCKET      local API socket (default <data>/bwfd.sock)
//	--web         BWF_WEB         web UI listen address (unused until milestone M6)
//	--log-level   BWF_LOG_LEVEL   debug, info, warn or error (default info)
//
// For tests only, BWF_TEST_FAST_TIMERS=1 runs the connection schedule
// about ten times faster (daemon.FastTiming: echo probes every 2.5 s
// while a tunnel is down, partner fetches every 3 s, a 15 s connectivity
// check, republishing every minute; partner status every minute, alert
// checks every 5 s and alert retries from 3 s). The liveness ping keeps its
// production values (25 s, 3 misses), so that the network simulation and
// the VM lab measure the real recovery time. It has no flag, so that it does not
// show up in --help, and bwfd logs a warning when it is on. Production
// boxes must not set it: it multiplies the load on the rendezvous.
//
// Logs go to stderr. bwfd stops cleanly on SIGINT or SIGTERM.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/bwf/bwf/internal/daemon"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stderr))
}

// run is main without the process exit, for tests.
func run(args []string, getenv func(string) string, stderr io.Writer) int {
	cfg, level, err := parseConfig(args, getenv, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "bwfd:", err)
		return 2
	}
	cfg.Logger = slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
	// The storage service's rest-server logs through the standard log
	// package (repository creation, internal errors); send those lines to
	// the same handler, at Info (contracts §17.2).
	slog.SetDefault(cfg.Logger)
	cfg.Software = version.Software()
	if cfg.Timing != nil {
		cfg.Logger.Warn("BWF_TEST_FAST_TIMERS=1: using the fast test schedule; do not use this in production")
	}

	d, err := daemon.New(cfg)
	if err != nil {
		fmt.Fprintln(stderr, "bwfd:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := d.Run(ctx); err != nil {
		fmt.Fprintln(stderr, "bwfd:", err)
		return 1
	}
	return 0
}

// parseConfig reads flags and environment variables into a daemon config.
func parseConfig(args []string, getenv func(string) string, stderr io.Writer) (daemon.Config, slog.Level, error) {
	fs := flag.NewFlagSet("bwfd", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		dataDir    = fs.String("data", "", "data directory (env BWF_DATA)")
		udpPort    = fs.String("udp-port", "", "UDP port for WireGuard and probes; 0 = random (env BWF_UDP_PORT; default: the stored setting, 41820)")
		rendezvous = fs.String("rendezvous", "", "rendezvous address: host[:port], https://... or http://... (env BWF_RENDEZVOUS; default: the stored setting)")
		socket     = fs.String("socket", "", "local API socket (env BWF_SOCKET; default <data>/bwfd.sock)")
		web        = fs.String("web", "", "web UI listen address, unused until milestone M6 (env BWF_WEB)")
		logLevel   = fs.String("log-level", "", "debug, info, warn or error (env BWF_LOG_LEVEL; default info)")
		showVer    = fs.Bool("version", false, "print the version and exit")
	)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: bwfd [flags]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return daemon.Config{}, 0, err
	}
	if fs.NArg() > 0 {
		return daemon.Config{}, 0, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *showVer {
		fmt.Fprintln(os.Stdout, version.Software())
		return daemon.Config{}, 0, flag.ErrHelp
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	// pick returns the flag value if the flag was given, else the
	// environment variable, and which one it was ("" if neither).
	pick := func(name, env string, flagVal string) (string, string) {
		if set[name] {
			return flagVal, "flag"
		}
		if v := getenv(env); v != "" {
			return v, "env"
		}
		return "", ""
	}

	var cfg daemon.Config
	cfg.DataDir, _ = pick("data", "BWF_DATA", *dataDir)
	if cfg.DataDir == "" {
		d, err := localapi.DefaultDataDir()
		if err != nil {
			return cfg, 0, err
		}
		cfg.DataDir = d
	}
	cfg.SocketPath, _ = pick("socket", "BWF_SOCKET", *socket)
	cfg.WebAddr, _ = pick("web", "BWF_WEB", *web)
	cfg.Rendezvous, cfg.RendezvousSource = pick("rendezvous", "BWF_RENDEZVOUS", *rendezvous)
	if p, src := pick("udp-port", "BWF_UDP_PORT", *udpPort); src != "" {
		n, err := strconv.ParseUint(strings.TrimSpace(p), 10, 16)
		if err != nil {
			return cfg, 0, fmt.Errorf("invalid UDP port %q (%s): use a number from 0 to 65535", p, src)
		}
		port := uint16(n)
		cfg.UDPPort = &port
	}

	switch v := strings.TrimSpace(getenv("BWF_TEST_FAST_TIMERS")); v {
	case "", "0":
	case "1":
		t := daemon.FastTiming()
		cfg.Timing = &t
	default:
		return cfg, 0, fmt.Errorf("invalid BWF_TEST_FAST_TIMERS %q (env): use 1, or leave it unset", v)
	}

	level := slog.LevelInfo
	if l, src := pick("log-level", "BWF_LOG_LEVEL", *logLevel); src != "" {
		if err := level.UnmarshalText([]byte(l)); err != nil {
			return cfg, 0, fmt.Errorf("invalid log level %q (%s): use debug, info, warn or error", l, src)
		}
	}
	return cfg, level, nil
}
