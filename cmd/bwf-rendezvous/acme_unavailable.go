//go:build !bwf_autocert

package main

import (
	"crypto/tls"
	"errors"
)

// acmeTLSConfig is the stub used when the binary is built without the
// bwf_autocert tag.
//
// golang.org/x/crypto/acme/autocert imports golang.org/x/net/idna, which
// needs golang.org/x/text, and that module is not (yet) in go.mod. Until it
// is, built-in certificates need "-tags bwf_autocert" plus that module;
// otherwise run behind a reverse proxy with --http.
func acmeTLSConfig(domain, cacheDir, email string) (*tls.Config, error) {
	return nil, errors.New("--acme-domain: this binary was built without automatic certificate support " +
		"(build with -tags bwf_autocert); run behind a reverse proxy with --http instead")
}
