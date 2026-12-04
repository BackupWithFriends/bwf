//go:build bwf_autocert

package main

import (
	"crypto/tls"
	"fmt"
	"os"

	"golang.org/x/crypto/acme/autocert"
)

// acmeTLSConfig returns a TLS configuration that obtains and renews
// certificates for domain automatically (golang.org/x/crypto/acme/autocert,
// TLS-ALPN-01 on the HTTPS port, so no port 80 is needed). Certificates and
// the account key are cached in cacheDir, which is created with mode 0700.
func acmeTLSConfig(domain, cacheDir, email string) (*tls.Config, error) {
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("--acme-cache: %w", err)
	}
	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		Cache:      autocert.DirCache(cacheDir),
		HostPolicy: autocert.HostWhitelist(domain),
		Email:      email,
	}
	cfg := m.TLSConfig() // includes the "acme-tls/1" ALPN protocol
	cfg.MinVersion = tls.VersionTLS12
	return cfg, nil
}
