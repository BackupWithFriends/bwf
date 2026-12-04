// Package tunnel runs one userspace WireGuard device on an in-process
// netstack, with a custom UDP bind that shares its socket with the
// rendezvous address-echo probes (plan §3, §4, §7.1).
package tunnel

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"golang.org/x/crypto/curve25519"
)

// KeySize is the length in bytes of WireGuard private, public and preshared keys.
const KeySize = 32

// PrivateKey is a WireGuard (Curve25519) private key. It is always clamped.
type PrivateKey [KeySize]byte

// PublicKey is a WireGuard (Curve25519) public key. It is a box's identity.
type PublicKey [KeySize]byte

// GeneratePrivateKey returns a new random, clamped Curve25519 private key.
func GeneratePrivateKey() (PrivateKey, error) {
	var k PrivateKey
	if _, err := rand.Read(k[:]); err != nil {
		return PrivateKey{}, fmt.Errorf("tunnel: read random key: %w", err)
	}
	k.clamp()
	return k, nil
}

// clamp applies the standard Curve25519 scalar clamping (RFC 7748 §5), the
// same as wireguard-go and the wg tool do for private keys.
func (k *PrivateKey) clamp() {
	k[0] &= 248
	k[31] = (k[31] & 127) | 64
}

// PublicKey derives the public key for k.
func (k PrivateKey) PublicKey() PublicKey {
	var pub PublicKey
	// curve25519.X25519 only fails for low-order points, which cannot occur
	// with the base point, so the error is impossible here.
	out, err := curve25519.X25519(k[:], curve25519.Basepoint)
	if err != nil {
		panic("tunnel: X25519 with base point failed: " + err.Error())
	}
	copy(pub[:], out)
	return pub
}

// IsZero reports whether k is all zeros (that is, unset).
func (k PrivateKey) IsZero() bool { return k == PrivateKey{} }

// redactedPrivateKey is what every printing and logging path shows instead
// of a private key.
const redactedPrivateKey = "(private key)"

// String returns a fixed placeholder, never the key. Use Base64Secret when
// the encoded secret is really needed (for example to write it to a file).
func (k PrivateKey) String() string { return redactedPrivateKey }

// Format implements fmt.Formatter so that every verb (%v, %+v, %#v, %s, %x,
// %d, ...) prints the placeholder. String alone would not cover %d or %#v,
// which print the raw bytes of an array type. This also covers a PrivateKey
// nested in a struct such as Config.
func (k PrivateKey) Format(f fmt.State, verb rune) { io.WriteString(f, redactedPrivateKey) }

// LogValue implements slog.LogValuer so that loggers, including the JSON
// handler, record the placeholder.
func (k PrivateKey) LogValue() slog.Value { return slog.StringValue(redactedPrivateKey) }

// MarshalText implements encoding.TextMarshaler with the placeholder, so
// that encoding/json and similar never write the secret by accident.
func (k PrivateKey) MarshalText() ([]byte, error) { return []byte(redactedPrivateKey), nil }

// Base64Secret returns the standard base64 encoding of the private key.
//
// WARNING: this is the secret key. Only call it where the secret must be
// stored or handed to another program, never for logging or display.
func (k PrivateKey) Base64Secret() string { return base64.StdEncoding.EncodeToString(k[:]) }

// hex returns the lowercase hex form used by the wireguard-go UAPI.
func (k PrivateKey) hex() string { return hex.EncodeToString(k[:]) }

// ParsePrivateKey parses a base64-encoded private key. The key is clamped,
// so keys produced by other tools are accepted as-is.
func ParsePrivateKey(s string) (PrivateKey, error) {
	var k PrivateKey
	if err := parseKey(s, k[:]); err != nil {
		// Do not include s in the error: it is a secret.
		return PrivateKey{}, fmt.Errorf("tunnel: invalid private key: %w", err)
	}
	k.clamp()
	return k, nil
}

// IsZero reports whether p is all zeros (that is, unset).
func (p PublicKey) IsZero() bool { return p == PublicKey{} }

// String returns the standard base64 encoding of the public key.
func (p PublicKey) String() string { return base64.StdEncoding.EncodeToString(p[:]) }

// hex returns the lowercase hex form used by the wireguard-go UAPI.
func (p PublicKey) hex() string { return hex.EncodeToString(p[:]) }

// ParsePublicKey parses a base64-encoded public key.
func ParsePublicKey(s string) (PublicKey, error) {
	var p PublicKey
	if err := parseKey(s, p[:]); err != nil {
		return PublicKey{}, fmt.Errorf("tunnel: invalid public key %q: %w", s, err)
	}
	return p, nil
}

// parseKey decodes a base64 key into dst, which must be KeySize bytes long.
func parseKey(s string, dst []byte) error {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return errors.New("not valid base64")
	}
	if len(b) != KeySize {
		return fmt.Errorf("decoded length %d, want %d", len(b), KeySize)
	}
	copy(dst, b)
	return nil
}

// parseHexPublicKey decodes the hex form used by the wireguard-go UAPI.
func parseHexPublicKey(s string) (PublicKey, error) {
	var p PublicKey
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != KeySize {
		return PublicKey{}, fmt.Errorf("tunnel: invalid hex public key %q", s)
	}
	copy(p[:], b)
	return p, nil
}

// PresharedKey is a WireGuard preshared key: the pairing's wg_psk (plan §4).
// Like PrivateKey it is a secret, and every printing, logging and text
// marshalling path shows a placeholder instead.
type PresharedKey [KeySize]byte

// redactedPresharedKey is what every printing and logging path shows
// instead of a preshared key.
const redactedPresharedKey = "(preshared key)"

// GeneratePresharedKey returns a new random preshared key.
func GeneratePresharedKey() (PresharedKey, error) {
	var k PresharedKey
	if _, err := rand.Read(k[:]); err != nil {
		return PresharedKey{}, fmt.Errorf("tunnel: read random preshared key: %w", err)
	}
	return k, nil
}

// ParsePresharedKey parses a base64-encoded preshared key.
func ParsePresharedKey(s string) (PresharedKey, error) {
	var k PresharedKey
	if err := parseKey(s, k[:]); err != nil {
		// Do not include s in the error: it is a secret.
		return PresharedKey{}, fmt.Errorf("tunnel: invalid preshared key: %w", err)
	}
	return k, nil
}

// IsZero reports whether k is all zeros (that is, unset).
func (k PresharedKey) IsZero() bool { return k == PresharedKey{} }

// String returns a fixed placeholder, never the key.
func (k PresharedKey) String() string { return redactedPresharedKey }

// Format implements fmt.Formatter; see PrivateKey.Format.
func (k PresharedKey) Format(f fmt.State, verb rune) { io.WriteString(f, redactedPresharedKey) }

// LogValue implements slog.LogValuer; see PrivateKey.LogValue.
func (k PresharedKey) LogValue() slog.Value { return slog.StringValue(redactedPresharedKey) }

// MarshalText implements encoding.TextMarshaler; see PrivateKey.MarshalText.
func (k PresharedKey) MarshalText() ([]byte, error) { return []byte(redactedPresharedKey), nil }

// Base64Secret returns the standard base64 encoding of the preshared key.
//
// WARNING: this is a secret. Only call it where the secret must be stored or
// handed to another program, never for logging or display.
func (k PresharedKey) Base64Secret() string { return base64.StdEncoding.EncodeToString(k[:]) }

// hex returns the lowercase hex form used by the wireguard-go UAPI.
func (k PresharedKey) hex() string { return hex.EncodeToString(k[:]) }
