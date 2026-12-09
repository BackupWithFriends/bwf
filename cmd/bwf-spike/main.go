// Command bwf-spike runs one end of a WireGuard-over-netstack tunnel from
// command-line flags. It is the M0 spike (plan §17): a manual test tool and
// the helper process for the two-process test in internal/tunnel. It is not
// part of the product.
//
// Serve mode (-serve) answers HTTP on [own tunnel address]:8000 with a fixed
// body until it is killed. Get mode (-get URL) fetches one URL through the
// tunnel, prints the body to stdout and exits.
//
// Both modes print one line to stdout once the tunnel is up:
//
//	READY port=<udp port> pub=<public key> addr=<tunnel address>
//
// Secrets are read from environment variables, never from flags, because
// other local users can read a process's command line (ps, /proc/PID/cmdline)
// but not its environment:
//
//	BWF_SPIKE_KEY  own private key, base64 (default: generate one)
//	BWF_SPIKE_PSK  preshared key, base64 (required with -peer-key)
//
// Use throwaway test keys only. bwfd and bwf must not copy this pattern;
// they keep secrets in their state directory (plan §15).
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "bwf-spike:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		port         = flag.Uint("port", 0, "UDP listen port (0 = random)")
		peerKey      = flag.String("peer-key", "", "peer public key, base64")
		peerEndpoint = flag.String("peer-endpoint", "", "peer UDP endpoint host:port (optional)")
		serve        = flag.Bool("serve", false, "serve HTTP on tunnel port 8000")
		body         = flag.String("body", "hello from bwf-spike", "response body used with -serve")
		get          = flag.String("get", "", "URL to fetch through the tunnel")
		timeout      = flag.Duration("timeout", 15*time.Second, "timeout for -get")
	)
	flag.Parse()
	if *serve == (*get != "") {
		return fmt.Errorf("exactly one of -serve and -get is required")
	}
	if *port > 65535 {
		return fmt.Errorf("-port out of range")
	}

	var priv tunnel.PrivateKey
	var err error
	if s := os.Getenv("BWF_SPIKE_KEY"); s == "" {
		priv, err = tunnel.GeneratePrivateKey()
	} else {
		priv, err = tunnel.ParsePrivateKey(s)
	}
	if err != nil {
		return err
	}

	tun, err := tunnel.New(tunnel.Config{PrivateKey: priv, ListenPort: uint16(*port)})
	if err != nil {
		return err
	}
	defer tun.Close()

	if *peerKey != "" {
		peer := tunnel.PeerConfig{}
		if peer.PublicKey, err = tunnel.ParsePublicKey(*peerKey); err != nil {
			return err
		}
		s := os.Getenv("BWF_SPIKE_PSK")
		if s == "" {
			return fmt.Errorf("BWF_SPIKE_PSK must be set when -peer-key is given")
		}
		if peer.PresharedKey, err = tunnel.ParsePresharedKey(s); err != nil {
			return fmt.Errorf("BWF_SPIKE_PSK: %w", err)
		}
		if *peerEndpoint != "" {
			if peer.Endpoint, err = netip.ParseAddrPort(*peerEndpoint); err != nil {
				return fmt.Errorf("-peer-endpoint: %w", err)
			}
		} else {
			// Nothing to dial: stay silent and wait for the peer to
			// contact us, which avoids crossed handshakes.
			peer.PersistentKeepalive = -1
		}
		if err := tun.AddPeer(peer); err != nil {
			return err
		}
	}

	fmt.Printf("READY port=%d pub=%s addr=%s\n", tun.LocalPort(), priv.PublicKey(), tun.Address())

	if *serve {
		return serveHTTP(tun, *body)
	}
	return fetch(tun, *get, *timeout)
}

// serveHTTP answers every request with body until SIGINT or SIGTERM.
func serveHTTP(tun *tunnel.Tunnel, body string) error {
	ln, err := tun.Net().ListenTCP(&net.TCPAddr{IP: tun.Address().AsSlice(), Port: 8000})
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, body)
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go srv.Serve(ln)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	return srv.Close()
}

// fetch GETs url through the tunnel and copies the body to stdout.
func fetch(tun *tunnel.Tunnel, url string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{DialContext: tun.Net().DialContext}}
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s", resp.Status)
	}
	_, err = io.Copy(os.Stdout, resp.Body)
	return err
}
