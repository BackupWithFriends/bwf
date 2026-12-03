//go:build tools

// Package bwf pins dependencies that are not yet imported by code, so that
// `go mod tidy` keeps them. Remove entries as real imports appear.
package bwf

import (
	_ "golang.org/x/crypto/chacha20poly1305"
	_ "golang.org/x/crypto/hkdf"
	_ "golang.zx2c4.com/wireguard/conn"
	_ "golang.zx2c4.com/wireguard/device"
	_ "golang.zx2c4.com/wireguard/tun/netstack"
)
