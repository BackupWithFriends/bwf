// Command bwf-rendezvous runs the rendezvous service (plan §5): the UDP
// address echo on two ports and the HTTP API for pairing mailboxes and
// endpoint blobs.
//
// It serves plain HTTP for use behind a reverse proxy (--http), HTTPS with
// automatic certificates (--acme-domain), or both. Every flag can also be
// given as an environment variable; a flag wins over its variable. See
// docs/self-hosting.md.
//
// Nothing is persisted and nothing identifying is logged: no request paths,
// no IDs, no client addresses.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/version"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "bwf-rendezvous:", err)
		}
		os.Exit(2)
	}
}

// options are the parsed command-line settings.
type options struct {
	httpAddr           string
	acmeDomain         string
	httpsAddr          string
	acmeCache          string
	acmeEmail          string
	echoPorts          string
	advertiseEchoPorts string
	trustedProxies     string
	maxMemory          string
	rate               float64
	burst              int
	showVersion        bool // --version: print the version and exit
}

// envNames maps each flag to its environment variable (contracts §7.4).
var envNames = map[string]string{
	"http":                 "BWF_RV_HTTP",
	"acme-domain":          "BWF_RV_ACME_DOMAIN",
	"https":                "BWF_RV_HTTPS",
	"acme-cache":           "BWF_RV_ACME_CACHE",
	"acme-email":           "BWF_RV_ACME_EMAIL",
	"echo-ports":           "BWF_RV_ECHO_PORTS",
	"advertise-echo-ports": "BWF_RV_ADVERTISE_ECHO_PORTS",
	"trusted-proxies":      "BWF_RV_TRUSTED_PROXIES",
	"max-memory":           "BWF_RV_MAX_MEMORY",
	"rate":                 "BWF_RV_RATE",
	"burst":                "BWF_RV_BURST",
}

// parseOptions parses args, then fills every flag that was not given from
// its environment variable, if set.
func parseOptions(args []string, getenv func(string) string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("bwf-rendezvous", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.httpAddr, "http", "", "plain-HTTP listen address, for use behind a reverse proxy (for example 127.0.0.1:8080)")
	fs.StringVar(&o.acmeDomain, "acme-domain", "", "serve HTTPS on --https with automatic certificates (TLS-ALPN-01) for this domain")
	fs.StringVar(&o.httpsAddr, "https", ":443", "HTTPS listen address when --acme-domain is set")
	fs.StringVar(&o.acmeCache, "acme-cache", "./acme-cache", "certificate cache directory (created with mode 0700)")
	fs.StringVar(&o.acmeEmail, "acme-email", "", "contact address given to the certificate authority")
	fs.StringVar(&o.echoPorts, "echo-ports", "41821,41822", "the two UDP echo ports")
	fs.StringVar(&o.advertiseEchoPorts, "advertise-echo-ports", "", "echo ports to announce in /v1/info, if they differ (port mapping)")
	fs.StringVar(&o.trustedProxies, "trusted-proxies", "", "comma-separated CIDRs whose X-Forwarded-For is trusted for rate limiting")
	fs.StringVar(&o.maxMemory, "max-memory", "256MiB", "memory cap for stored data and waiting requests (for example 256MiB or 1G)")
	fs.Float64Var(&o.rate, "rate", 5, "HTTP requests per second per client (IPv4 address or IPv6 /64); negative disables")
	fs.IntVar(&o.burst, "burst", 60, "HTTP burst per client")
	fs.BoolVar(&o.showVersion, "version", false, "print the version and exit")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: bwf-rendezvous [flags]\n\nEvery flag can also be set with the environment variable shown.\n\n")
		fs.VisitAll(func(f *flag.Flag) {
			if envNames[f.Name] == "" { // --version has no variable
				fmt.Fprintf(stderr, "  --%s\n    \t%s\n", f.Name, f.Usage)
				return
			}
			fmt.Fprintf(stderr, "  --%s (%s, default %q)\n    \t%s\n", f.Name, envNames[f.Name], f.DefValue, f.Usage)
		})
	}
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if o.showVersion {
		return o, nil // nothing else is checked
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for name, env := range envNames {
		if v := getenv(env); v != "" && !given[name] {
			if err := fs.Set(name, v); err != nil {
				return o, fmt.Errorf("%s: %w", env, err)
			}
		}
	}
	if o.httpAddr == "" && o.acmeDomain == "" {
		return o, errors.New("nothing to serve: give --http (behind a reverse proxy) and/or --acme-domain (built-in HTTPS)")
	}
	return o, nil
}

// buildConfig turns options into a rendezvous.Config.
func buildConfig(o options, logger *slog.Logger) (rendezvous.Config, error) {
	cfg := rendezvous.Config{
		Version:       version.Version,
		RatePerSecond: o.rate,
		RateBurst:     o.burst,
		Logger:        logger,
	}
	ports, err := parsePorts(o.echoPorts, true)
	if err != nil {
		return cfg, fmt.Errorf("--echo-ports: %w", err)
	}
	cfg.EchoAddrs = []string{":" + strconv.Itoa(int(ports[0])), ":" + strconv.Itoa(int(ports[1]))}
	if o.advertiseEchoPorts != "" {
		adv, err := parsePorts(o.advertiseEchoPorts, false)
		if err != nil {
			return cfg, fmt.Errorf("--advertise-echo-ports: %w", err)
		}
		cfg.AdvertiseEchoPorts = adv
	}
	if o.trustedProxies != "" {
		for _, s := range strings.Split(o.trustedProxies, ",") {
			p, err := netip.ParsePrefix(strings.TrimSpace(s))
			if err != nil {
				return cfg, fmt.Errorf("--trusted-proxies: %q is not a CIDR prefix", s)
			}
			// Client addresses are compared unmapped, so unmap here too.
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			cfg.TrustedProxies = append(cfg.TrustedProxies, p.Masked())
		}
	}
	mem, err := parseSize(o.maxMemory)
	if err != nil {
		return cfg, fmt.Errorf("--max-memory: %w", err)
	}
	cfg.MaxMemoryBytes = mem
	if o.burst < 1 {
		return cfg, errors.New("--burst must be at least 1")
	}
	return cfg, nil
}

// parsePorts parses exactly two comma-separated UDP ports. Port 0 (pick
// any free port) is allowed only for listening, not for advertising.
func parsePorts(s string, allowZero bool) ([]uint16, error) {
	parts := strings.Split(s, ",")
	if len(parts) != 2 {
		return nil, fmt.Errorf("need exactly two ports, got %q", s)
	}
	var out []uint16
	for _, p := range parts {
		n, err := strconv.ParseUint(strings.TrimSpace(p), 10, 16)
		if err != nil || (n == 0 && !allowZero) {
			return nil, fmt.Errorf("invalid port %q", p)
		}
		out = append(out, uint16(n))
	}
	if out[0] == out[1] && out[0] != 0 {
		return nil, errors.New("the two ports must differ")
	}
	return out, nil
}

// parseSize parses a byte count such as "256MiB", "1G" or "500000000".
// Units follow the project rule: K, M, G (with or without B) are SI
// (powers of 1000); KiB, MiB, GiB are binary (powers of 1024).
func parseSize(s string) (int64, error) {
	units := []struct {
		suffix string
		mult   int64
	}{
		{"kib", 1 << 10}, {"mib", 1 << 20}, {"gib", 1 << 30},
		{"kb", 1e3}, {"mb", 1e6}, {"gb", 1e9},
		{"k", 1e3}, {"m", 1e6}, {"g", 1e9},
		{"b", 1},
	}
	num, mult := strings.ToLower(strings.TrimSpace(s)), int64(1)
	for _, u := range units {
		if strings.HasSuffix(num, u.suffix) {
			num, mult = strings.TrimSpace(strings.TrimSuffix(num, u.suffix)), u.mult
			break
		}
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n <= 0 || n > (1<<62)/mult {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return n * mult, nil
}

// run is main without the process-global parts, so tests can call it.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	o, err := parseOptions(args, getenv, stderr)
	if err != nil {
		return err
	}
	if o.showVersion {
		fmt.Fprintln(stdout, version.Describe())
		return nil
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	cfg, err := buildConfig(o, logger)
	if err != nil {
		return err
	}

	var tlsConfig *tls.Config
	if o.acmeDomain != "" {
		tlsConfig, err = acmeTLSConfig(o.acmeDomain, o.acmeCache, o.acmeEmail)
		if err != nil {
			return err
		}
	}

	srv, err := rendezvous.NewServer(cfg)
	if err != nil {
		return err
	}
	defer srv.Close()

	// Open every listener before serving, so a taken port fails at once.
	type listener struct {
		name string
		ln   net.Listener
		tls  bool
	}
	var lns []listener
	closeAll := func() {
		for _, l := range lns {
			l.ln.Close()
		}
	}
	if o.httpAddr != "" {
		ln, err := net.Listen("tcp", o.httpAddr)
		if err != nil {
			return fmt.Errorf("--http: %w", err)
		}
		lns = append(lns, listener{"http", srv.LimitListener(ln), false})
	}
	if tlsConfig != nil {
		ln, err := net.Listen("tcp", o.httpsAddr)
		if err != nil {
			closeAll()
			return fmt.Errorf("--https: %w", err)
		}
		lns = append(lns, listener{"https", srv.LimitListener(ln), true})
	}

	tlsMode := "none (plain HTTP only; terminate TLS in a reverse proxy)"
	if tlsConfig != nil {
		tlsMode = "automatic certificates for " + o.acmeDomain
	}
	var addrs []string
	for _, l := range lns {
		addrs = append(addrs, l.name+"="+l.ln.Addr().String())
		// The bound addresses on stdout, one per line, for scripts and
		// tests that listen on port 0.
		fmt.Fprintf(stdout, "%s %s\n", l.name, l.ln.Addr())
	}
	logger.Info("bwf-rendezvous starting",
		"version", version.Version,
		"listen", strings.Join(addrs, " "),
		"echo_ports", fmt.Sprint(srv.EchoPorts()),
		"tls", tlsMode,
		"max_memory_bytes", cfg.MaxMemoryBytes,
		"rate_per_second", o.rate,
		"burst", o.burst,
		"trusted_proxies", len(cfg.TrustedProxies),
	)

	errc := make(chan error, len(lns))
	var servers []*http.Server
	for _, l := range lns {
		hs := srv.HTTPServer()
		// Wake parked long polls as soon as shutdown starts, so Shutdown
		// does not wait for them.
		hs.RegisterOnShutdown(func() { srv.Close() })
		servers = append(servers, hs)
		go func() {
			var err error
			if l.tls {
				hs.TLSConfig = tlsConfig
				err = hs.ServeTLS(l.ln, "", "")
			} else {
				err = hs.Serve(l.ln)
			}
			errc <- err
		}()
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errc:
		// One listener failed; shut the rest down.
	}
	logger.Info("bwf-rendezvous shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, hs := range servers {
		_ = hs.Shutdown(shutdownCtx)
	}
	srv.Close()
	if errors.Is(runErr, http.ErrServerClosed) {
		runErr = nil
	}
	return runErr
}
