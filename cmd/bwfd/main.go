// Command bwfd is the Backup With Friends box daemon (plan §3). It runs the
// WireGuard tunnel, pairs with partners through a rendezvous, and serves
// the local API that the bwf command line tool talks to.
//
// Configuration (contracts §11.1). A flag wins over its environment
// variable, which wins over the setting stored in state.json, which wins
// over the built-in default. Flags and variables never change state.json;
// use "bwf settings" for that.
//
// "bwfd firewall add" and "bwfd firewall remove" (Windows only, run
// elevated by the system MSI, contracts §35.6) add and remove the
// inbound UDP firewall rule "bwf (bwfd)" for this bwfd.exe, then exit.
//
//	--service                    the system service of a system install, Windows and macOS only
//	                              (contracts §35.2): the system data directory and socket
//	                              (§35.1) unless --data/BWF_DATA or --socket/BWF_SOCKET is given
//	--data        BWF_DATA        data directory (state.json, socket)
//	--mode        BWF_MODE        server or client (only for a new data directory, or to turn an
//	                              empty box into a device; default box)
//	--udp-port    BWF_UDP_PORT    UDP port for WireGuard and probes (default: setting, 41820)
//	--rendezvous  BWF_RENDEZVOUS  rendezvous: host[:port], https://... or http://...
//	--socket      BWF_SOCKET      local API socket (default <data>/bwfd.sock)
//	--socket-group        BWF_SOCKET_GROUP        make the socket mode 0660 with this group (a name
//	                                              from /etc/group or a numeric id), so that its
//	                                              members may use bwf; the socket must then be
//	                                              outside the data directory (default: none, 0600)
//	--web         BWF_WEB         web UI listen address: host:port or off (default: setting, :8420)
//	--web-acme    BWF_WEB_ACME    Let's Encrypt for the web UI: a public DNS name (accepts the
//	                              CA's subscriber agreement) or off (default: the setting)
//	--web-acme-email      BWF_WEB_ACME_EMAIL      contact address for Let's Encrypt
//	--web-acme-challenge  BWF_WEB_ACME_CHALLENGE  tls-alpn-01 (public 443 forwarded) or http-01 (public 80)
//	--log-level   BWF_LOG_LEVEL   debug, info, warn or error (default info)
//	--restic      BWF_RESTIC      the restic binary for backup sets (default: the copy bundled
//	                              next to bwfd, ../libexec/bwf/restic or ./restic, else restic
//	                              on PATH)
//	--forwarder-port      BWF_FORWARDER_PORT      first restic forwarder port for new friends,
//	                                              1024 to 65535 (default: setting, 8431)
//	--alert-unreachable   BWF_ALERT_UNREACHABLE   alert when a partner is unreachable this long:
//	                                              3d, 36h, 90m; 0 = off (default: setting, 3d)
//	--alert-snapshot-age  BWF_ALERT_SNAPSHOT_AGE  alert when the last backup is this old
//	                                              (as above; default: setting, 7d)
//	--alert-grace-lead    BWF_ALERT_GRACE_LEAD    days before an ended pairing's data is deleted
//	                                              that the grace alerts start, 1 to 365 (default:
//	                                              setting, 7)
//
// These four override the stored setting for this run only (contracts
// §23.6.3): "bwf settings" shows the value in force with "(set by bwfd's
// --flag)". A forwarder port chosen while --forwarder-port is set stays
// with its pairing.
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
// Also for tests only (no flags): BWF_TEST_MIRROR_INTERVAL and
// BWF_TEST_SCRUB_INTERVAL (Go durations such as "5s") shorten the mirror
// round and scrub pass intervals, and BWF_TEST_SCRUB_RATE sets the scrub
// read rate in bytes per second (contracts §19.14). BWF_TEST_HOLD_DAY
// (one "day" of a delete hold setting; it also lowers the shortest hold
// that purges to 7 such days), BWF_TEST_HOLD_PURGE (the purge pass
// interval), BWF_TEST_HOLD_WINDOW (the burst alert window) and
// BWF_TEST_HOLD_WEEK_WINDOW (its week window, contracts §23.14) shorten
// the delete hold (contracts §21.13); the hold day is also the unit of
// an ended pairing's grace period (contracts §22.14).
// BWF_TEST_REPLACE_CONFIRM shortens how long a replace candidate waits
// for confirmation (default 24h).
//
// And (no flags): BWF_TEST_ACME_DIRECTORY replaces the Let's Encrypt
// directory URL and BWF_TEST_ACME_ROOTS names a PEM file of the roots its
// HTTPS is trusted with (a test's fake ACME directory, contracts §21.13).
//
// Logs go to stderr; under the Windows service manager (--service) to
// DATA\logs\bwfd.log, %ProgramData%\bwf\logs\bwfd.log by default
// (contracts §35.2.1); as the macOS LaunchDaemon (--service) to the file
// launchd names, /Library/Logs/bwf/bwfd.log, rotated at each start
// (§35.2.2). bwfd stops cleanly on SIGINT or SIGTERM, and as a
// Windows service on the service manager's Stop or Shutdown.
package main

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/storage"
	"github.com/backupwithfriends/bwf/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stderr))
}

// run is main without the process exit, for tests.
func run(args []string, getenv func(string) string, stderr io.Writer) int {
	// "bwfd firewall add|remove" (contracts §35.6), for the system MSI.
	if len(args) > 0 && args[0] == "firewall" {
		return firewallMain(runtime.GOOS, args[1:], stderr, thisFirewall)
	}
	cfg, level, err := parseConfig(args, getenv, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "bwfd:", err)
		return 2
	}
	if cfg.SystemInstall && runtime.GOOS == "windows" {
		// Under the service control manager (contracts §35.2.1): its
		// status reports, the recovery actions and the log file.
		return runService(cfg, level, stderr)
	}
	if cfg.SystemInstall && runtime.GOOS == "darwin" {
		// Under launchd (contracts §35.2.2): no service protocol; it runs
		// in the foreground, its output in launchd's log, rotated here at
		// each start. SIGTERM (launchctl kill, bootout) stops it with exit
		// status 0, which KeepAlive does not restart.
		if err := rotateServiceLog(); err != nil {
			fmt.Fprintln(stderr, "bwfd: warning: cannot rotate the log:", err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runDaemon(ctx, cfg, level, stderr)
}

// runDaemon runs bwfd until ctx ends, logging to w, and returns its exit
// status. An error that ends it is written to w in the form
// internal/bwfdlog reads ("bwfd: ...").
func runDaemon(ctx context.Context, cfg daemon.Config, level slog.Level, w io.Writer) int {
	cfg.Logger = slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
	// The storage service's rest-server logs through the standard log
	// package (repository creation, internal errors); send those lines to
	// the same handler, at Info (contracts §17.2).
	slog.SetDefault(cfg.Logger)
	cfg.Software = version.Software()
	if cfg.Timing != nil {
		cfg.Logger.Warn("a BWF_TEST_* schedule variable is set: using a test schedule; do not use this in production")
		storage.MinPurgeHold = minPurgeHold(cfg.Timing, storage.MinPurgeHold)
	}
	if cfg.ACMEDirectoryURL != "" || cfg.ACMERoots != nil {
		cfg.Logger.Warn("BWF_TEST_ACME_DIRECTORY or BWF_TEST_ACME_ROOTS is set: the web UI uses a test certificate authority; do not use this in production")
	}

	for {
		d, err := daemon.New(cfg)
		if err != nil {
			var rm *daemon.RoleMismatchError
			if errors.As(err, &rm) {
				printFatal(w, err)
				return daemon.ExitStatusRoleMismatch
			}
			fmt.Fprintln(w, "bwfd:", err)
			return 1
		}
		err = d.Run(ctx)
		// The role chosen over the local API (contracts §35.7): bwfd
		// starts again at once in this process, so that a service
		// stays running.
		var re *daemon.RestartError
		if errors.As(err, &re) {
			cfg.Mode, cfg.ModeSource = re.Mode, daemon.ModeChoice
			cfg.Logger.Info("starting again in the chosen role", "role", re.Mode)
			continue
		}
		if err != nil {
			fmt.Fprintln(w, "bwfd:", err)
			return 1
		}
		return 0
	}
}

// printFatal prints an error that ends the process: its first line after
// "bwfd: ", every other line indented by two spaces (contracts §28.1.2;
// internal/bwfdlog reads this form).
func printFatal(w io.Writer, err error) {
	lines := strings.Split(err.Error(), "\n")
	fmt.Fprintln(w, "bwfd: "+lines[0])
	for _, l := range lines[1:] {
		fmt.Fprintln(w, "  "+l)
	}
}

// host is what parseConfig needs to know about the system it runs on,
// so that the --service rules can be tested on any system.
type host struct {
	goos string
	// isService reports whether the Windows service control manager
	// started this process (svc.IsWindowsService; false elsewhere).
	isService     func() (bool, error)
	systemDataDir func() (string, error)
	systemSocket  func() string
}

// thisHost is the system bwfd runs on.
var thisHost = host{
	goos:          runtime.GOOS,
	isService:     isWindowsService,
	systemDataDir: localapi.SystemDataDir,
	systemSocket:  localapi.SystemSocket,
}

// checkService applies the --service rules of contracts §35.2.1: Windows
// and macOS only, and on Windows only when the service control manager
// started bwfd.
func checkService(h host) error {
	switch h.goos {
	case "darwin":
		return nil
	case "windows":
		ok, err := h.isService()
		if err != nil {
			return fmt.Errorf("--service: cannot tell whether the service manager started bwfd: %v", err)
		}
		if !ok {
			return errors.New("--service is started by the service manager; use: sc start bwfd")
		}
		return nil
	}
	return errors.New("--service is for Windows and macOS; on Linux use the bwfd.service unit")
}

// parseConfig reads flags and environment variables into a daemon config.
func parseConfig(args []string, getenv func(string) string, stderr io.Writer) (daemon.Config, slog.Level, error) {
	return parseConfigOn(thisHost, args, getenv, stderr)
}

// parseConfigOn is parseConfig on a given host.
func parseConfigOn(h host, args []string, getenv func(string) string, stderr io.Writer) (daemon.Config, slog.Level, error) {
	fs := flag.NewFlagSet("bwfd", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		service    = fs.Bool("service", false, "run as the system service of a system install, Windows and macOS only: the system data directory and socket unless --data or --socket is given (contracts §35.2)")
		dataDir    = fs.String("data", "", "data directory (env BWF_DATA)")
		mode       = fs.String("mode", "", "server or client: the role of a new data directory; a client backs up to its home server (env BWF_MODE; default: the data directory's role, else server)")
		udpPort    = fs.String("udp-port", "", "UDP port for WireGuard and probes; 0 = random (env BWF_UDP_PORT; default: the stored setting, 41820)")
		rendezvous = fs.String("rendezvous", "", "meeting point address: host[:port], https://... or http://... (env BWF_RENDEZVOUS; default: the stored setting)")
		socket     = fs.String("socket", "", "local API socket (env BWF_SOCKET; default <data>/bwfd.sock)")
		sockGroup  = fs.String("socket-group", "", "make the socket mode 0660 with this group, a name from /etc/group or a numeric id, so that its members may use bwf; needs --socket outside the data directory (env BWF_SOCKET_GROUP; default: none, mode 0600)")
		web        = fs.String("web", "", "web UI listen address: host:port or off (env BWF_WEB; default: the stored setting, :8420 on a server, 127.0.0.1:8420 on a client)")
		webRemote  = fs.Bool("web-allow-remote", false, "client only: let --web name an address other than 127.0.0.1 or ::1, reachable from the network (HTTPS; env BWF_WEB_ALLOW_REMOTE=1)")
		webACME    = fs.String("web-acme", "", "Let's Encrypt for the web UI: the server's public DNS name, or off (env BWF_WEB_ACME; default: the stored setting). Giving a name accepts Let's Encrypt's subscriber agreement (https://letsencrypt.org/repository/)")
		acmeEmail  = fs.String("web-acme-email", "", "contact address given to Let's Encrypt (env BWF_WEB_ACME_EMAIL; default: the stored setting)")
		acmeChal   = fs.String("web-acme-challenge", "", "tls-alpn-01 (public port 443 forwarded to the web UI's port) or http-01 (public port 80) (env BWF_WEB_ACME_CHALLENGE; default: the stored setting)")
		logLevel   = fs.String("log-level", "", "debug, info, warn or error (env BWF_LOG_LEVEL; default info)")
		resticBin  = fs.String("restic", "", "the restic binary for backup sets (env BWF_RESTIC; default: the copy bundled with bwf next to bwfd, ../libexec/bwf/restic or ./restic, else restic on PATH)")
		showVer    = fs.Bool("version", false, "print the version and exit")
		fwdPort    = fs.String("forwarder-port", "", "first restic forwarder port for new friends, 1024 to 65535 (env BWF_FORWARDER_PORT; default: the stored setting, 8431)")
		unreach    = fs.String("alert-unreachable", "", "alert when a friend is unreachable this long, e.g. 3d or 36h; 0 = off (env BWF_ALERT_UNREACHABLE; default: the stored setting)")
		snapAge    = fs.String("alert-snapshot-age", "", "alert when your last backup is this old, e.g. 7d; 0 = off (env BWF_ALERT_SNAPSHOT_AGE; default: the stored setting)")
		graceLead  = fs.String("alert-grace-lead", "", "days before an ended pairing's data is deleted that the grace alerts start, 1 to 365 (env BWF_ALERT_GRACE_LEAD; default: the stored setting)")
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
		fmt.Fprintln(os.Stdout, version.Describe())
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
	// --service (contracts §35.2): a system install. The system data
	// directory and socket replace the per-user defaults; a flag or its
	// variable still wins.
	if *service {
		if err := checkService(h); err != nil {
			return cfg, 0, err
		}
		cfg.SystemInstall = true
	}
	cfg.DataDir, _ = pick("data", "BWF_DATA", *dataDir)
	if cfg.DataDir == "" {
		defaultDir := localapi.DefaultDataDir
		if cfg.SystemInstall {
			defaultDir = h.systemDataDir
		}
		d, err := defaultDir()
		if err != nil {
			return cfg, 0, err
		}
		cfg.DataDir = d
	}
	if m, src := pick("mode", "BWF_MODE", *mode); src != "" {
		m = strings.ToLower(strings.TrimSpace(m))
		switch m {
		case "server", "box": // "box" and "device" are older spellings, still accepted
			m = "box"
		case "client", "device":
			m = "device"
		default:
			return cfg, 0, fmt.Errorf("invalid mode %q (%s): use server or client", m, src)
		}
		cfg.Mode, cfg.ModeSource = m, src
	}
	cfg.SocketPath, _ = pick("socket", "BWF_SOCKET", *socket)
	if cfg.SocketPath == "" && cfg.SystemInstall {
		cfg.SocketPath = h.systemSocket()
	}
	// The socket group (contracts §27.4.1): checked here, before the
	// daemon locks the data directory; a bad value is a usage error.
	if g, src := pick("socket-group", "BWF_SOCKET_GROUP", *sockGroup); strings.TrimSpace(g) != "" {
		if cfg.SystemInstall {
			// A system install decides who may do what by the caller's
			// account (contracts §35.4), not by a group on the socket.
			return cfg, 0, errors.New("--socket-group is not used with --service")
		}
		sg, err := parseSocketGroup(runtime.GOOS, strings.TrimSpace(g), src, cfg.DataDir, cfg.SocketPath, osGroups{})
		if err != nil {
			return cfg, 0, err
		}
		cfg.SocketGroup = sg
	}
	// bwfd serves the web UI (contracts §20.3); programs that embed the
	// daemon do not unless they ask.
	cfg.WebUI = true
	cfg.WebAddr, cfg.WebAddrSource = pick("web", "BWF_WEB", *web)
	cfg.WebAddr = strings.TrimSpace(cfg.WebAddr)
	// --web-allow-remote (contracts §25.1.1): the flag, else the variable
	// set to 1; never stored.
	if set["web-allow-remote"] {
		cfg.WebAllowRemote = *webRemote
	} else {
		switch v := strings.TrimSpace(getenv("BWF_WEB_ALLOW_REMOTE")); v {
		case "", "0":
		case "1":
			cfg.WebAllowRemote = true
		default:
			return cfg, 0, fmt.Errorf("invalid BWF_WEB_ALLOW_REMOTE %q (env): use 1, or leave it unset", v)
		}
	}
	if err := parseACME(&cfg, pick, *webACME, *acmeEmail, *acmeChal, getenv); err != nil {
		return cfg, 0, err
	}
	cfg.Rendezvous, cfg.RendezvousSource = pick("rendezvous", "BWF_RENDEZVOUS", *rendezvous)
	if p, src := pick("udp-port", "BWF_UDP_PORT", *udpPort); src != "" {
		n, err := strconv.ParseUint(strings.TrimSpace(p), 10, 16)
		if err != nil {
			return cfg, 0, fmt.Errorf("invalid UDP port %q (%s): use a number from 0 to 65535", p, src)
		}
		port := uint16(n)
		cfg.UDPPort = &port
	}

	if err := parseOverrides(&cfg, pick, *fwdPort, *unreach, *snapAge, *graceLead); err != nil {
		return cfg, 0, err
	}

	// --restic only; the daemon itself reads BWF_RESTIC and PATH, so that
	// it can say where restic came from.
	cfg.ResticPath = strings.TrimSpace(*resticBin)

	switch v := strings.TrimSpace(getenv("BWF_TEST_FAST_TIMERS")); v {
	case "", "0":
	case "1":
		t := daemon.FastTiming()
		cfg.Timing = &t
	default:
		return cfg, 0, fmt.Errorf("invalid BWF_TEST_FAST_TIMERS %q (env): use 1, or leave it unset", v)
	}
	for _, h := range []struct {
		env string
		set func(t *daemon.Timing, d time.Duration)
	}{
		{"BWF_TEST_MIRROR_INTERVAL", func(t *daemon.Timing, d time.Duration) { t.MirrorInterval, t.MirrorRetry = d, d }},
		{"BWF_TEST_SCRUB_INTERVAL", func(t *daemon.Timing, d time.Duration) { t.ScrubInterval = d }},
		// The delete hold (contracts §21.13). A short hold "day" also
		// lowers the floor below which a rule purges nothing (§21.5.1)
		// to 7 such days, the shortest setting.
		{"BWF_TEST_HOLD_DAY", func(t *daemon.Timing, d time.Duration) { t.HoldDay = d }},
		{"BWF_TEST_HOLD_PURGE", func(t *daemon.Timing, d time.Duration) { t.HoldPurge = d }},
		{"BWF_TEST_REPLACE_CONFIRM", func(t *daemon.Timing, d time.Duration) { t.ReplaceConfirm = d }},
		{"BWF_TEST_HOLD_WINDOW", func(t *daemon.Timing, d time.Duration) { t.HoldBurstWindow = d }},
		{"BWF_TEST_HOLD_WEEK_WINDOW", func(t *daemon.Timing, d time.Duration) { t.HoldBurstWeekWindow = d }},
	} {
		v := strings.TrimSpace(getenv(h.env))
		if v == "" {
			continue
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return cfg, 0, fmt.Errorf("invalid %s %q (env): use a duration such as 5s", h.env, v)
		}
		if cfg.Timing == nil {
			t := daemon.DefaultTiming()
			cfg.Timing = &t
		}
		h.set(cfg.Timing, d)
	}
	if v := strings.TrimSpace(getenv("BWF_TEST_SCRUB_RATE")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return cfg, 0, fmt.Errorf("invalid BWF_TEST_SCRUB_RATE %q (env): use bytes per second", v)
		}
		if cfg.Timing == nil {
			t := daemon.DefaultTiming()
			cfg.Timing = &t
		}
		cfg.Timing.ScrubRate = n
	}

	level := slog.LevelInfo
	if l, src := pick("log-level", "BWF_LOG_LEVEL", *logLevel); src != "" {
		if err := level.UnmarshalText([]byte(l)); err != nil {
			return cfg, 0, fmt.Errorf("invalid log level %q (%s): use debug, info, warn or error", l, src)
		}
	}
	return cfg, level, nil
}

// parseOverrides reads the flags and variables that override settings for
// this run (contracts §23.6.3): the forwarder base port and three alert
// thresholds. Each is checked by its daemon helper; an invalid value is a
// usage error naming the flag or variable.
func parseOverrides(cfg *daemon.Config, pick func(name, env, flagVal string) (string, string), port, unreach, snapAge, grace string) error {
	name := func(flagName, env, src string) string {
		if src == daemon.SourceFlag {
			return "--" + flagName
		}
		return env + " (env)"
	}
	if v, src := pick("forwarder-port", "BWF_FORWARDER_PORT", port); src != "" {
		p, err := daemon.ParseForwarderPort(v)
		if err != nil {
			return fmt.Errorf("%s: %v", name("forwarder-port", "BWF_FORWARDER_PORT", src), err)
		}
		cfg.ForwarderFirstPort, cfg.ForwarderFirstPortSource = &p, src
	}
	o := &cfg.AlertOverrides
	if v, src := pick("alert-unreachable", "BWF_ALERT_UNREACHABLE", unreach); src != "" {
		d, err := daemon.ParseAlertDuration(v)
		if err != nil {
			return fmt.Errorf("%s: %v", name("alert-unreachable", "BWF_ALERT_UNREACHABLE", src), err)
		}
		o.UnreachableAfter, o.UnreachableSource = &d, src
	}
	if v, src := pick("alert-snapshot-age", "BWF_ALERT_SNAPSHOT_AGE", snapAge); src != "" {
		d, err := daemon.ParseAlertDuration(v)
		if err != nil {
			return fmt.Errorf("%s: %v", name("alert-snapshot-age", "BWF_ALERT_SNAPSHOT_AGE", src), err)
		}
		o.SnapshotMaxAge, o.SnapshotSource = &d, src
	}
	if v, src := pick("alert-grace-lead", "BWF_ALERT_GRACE_LEAD", grace); src != "" {
		n, err := daemon.ParseGraceLead(v)
		if err != nil {
			return fmt.Errorf("%s: %v", name("alert-grace-lead", "BWF_ALERT_GRACE_LEAD", src), err)
		}
		o.GraceLeadDays, o.GraceLeadSource = &n, src
	}
	return nil
}

// parseACME reads the Let's Encrypt flags and variables (contracts
// §21.12.5) and the test hooks BWF_TEST_ACME_DIRECTORY and
// BWF_TEST_ACME_ROOTS (§21.13) into cfg. A flag or variable that is given
// overrides its field of the stored setting for this run; none writes
// state.json. The daemon checks the values.
func parseACME(cfg *daemon.Config, pick func(name, env, flagVal string) (string, string),
	domainVal, emailVal, chalVal string, getenv func(string) string) error {
	if v, src := pick("web-acme", "BWF_WEB_ACME", domainVal); src != "" {
		cfg.WebACMEOverride.Domain = &v
	}
	if v, src := pick("web-acme-email", "BWF_WEB_ACME_EMAIL", emailVal); src != "" {
		cfg.WebACMEOverride.Email = &v
	}
	if v, src := pick("web-acme-challenge", "BWF_WEB_ACME_CHALLENGE", chalVal); src != "" {
		cfg.WebACMEOverride.Challenge = &v
	}
	if err := cfg.WebACMEOverride.Normalize(); err != nil {
		return fmt.Errorf("%v (--web-acme flags or BWF_WEB_ACME variables)", err)
	}
	if v := strings.TrimSpace(getenv("BWF_TEST_ACME_DIRECTORY")); v != "" {
		if err := daemon.CheckACMEDirectoryURL(v); err != nil {
			return fmt.Errorf("invalid BWF_TEST_ACME_DIRECTORY (env): %v", err)
		}
		cfg.ACMEDirectoryURL = v
	}
	if p := strings.TrimSpace(getenv("BWF_TEST_ACME_ROOTS")); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("BWF_TEST_ACME_ROOTS (env): %v", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(b) {
			return fmt.Errorf("BWF_TEST_ACME_ROOTS (env): %s holds no PEM certificate", p)
		}
		cfg.ACMERoots = pool
	}
	return nil
}

// minPurgeHold is the shortest hold that purges (storage.MinPurgeHold)
// for timing t: a short test "day" (BWF_TEST_HOLD_DAY) lowers it to 7
// such days, the shortest setting (contracts §21.5.1); otherwise cur.
func minPurgeHold(t *daemon.Timing, cur time.Duration) time.Duration {
	if t != nil && t.HoldDay > 0 && 7*t.HoldDay < cur {
		return 7 * t.HoldDay
	}
	return cur
}
