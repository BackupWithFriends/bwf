package state

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

// The three secret types below mirror the types of the same names in
// internal/pairing (contracts §0.2). They follow the tunnel.PrivateKey
// pattern (§0.3): every print, log and text-marshal path shows a fixed
// placeholder, and the real value only comes out of Base64Secret.
// There is deliberately no UnmarshalText.

const (
	redactedInviteSecret = "(invite secret)"
	redactedSecretShare  = "(secret share)"
	redactedPairSecret   = "(pair secret)"
)

// InviteSecret is the 16-byte root secret of an invite.
type InviteSecret [16]byte

// SecretShare is this box's ephemeral X25519 private key for one pending
// invite (pairing.SecretShare, contracts §2.1). Only its public half is sent.
type SecretShare [32]byte

// PairSecret is the 32-byte per-pairing root secret.
type PairSecret [32]byte

// IsZero reports whether s is unset.
func (s InviteSecret) IsZero() bool { return s == InviteSecret{} }

// IsZero reports whether s is unset.
func (s SecretShare) IsZero() bool { return s == SecretShare{} }

// IsZero reports whether s is unset.
func (s PairSecret) IsZero() bool { return s == PairSecret{} }

// String returns a placeholder, never the secret.
func (s InviteSecret) String() string { return redactedInviteSecret }

// String returns a placeholder, never the secret.
func (s SecretShare) String() string { return redactedSecretShare }

// String returns a placeholder, never the secret.
func (s PairSecret) String() string { return redactedPairSecret }

// Format prints the placeholder for every verb (%v, %x, %d, %#v, ...).
func (s InviteSecret) Format(f fmt.State, verb rune) { io.WriteString(f, redactedInviteSecret) }

// Format prints the placeholder for every verb (%v, %x, %d, %#v, ...).
func (s SecretShare) Format(f fmt.State, verb rune) { io.WriteString(f, redactedSecretShare) }

// Format prints the placeholder for every verb (%v, %x, %d, %#v, ...).
func (s PairSecret) Format(f fmt.State, verb rune) { io.WriteString(f, redactedPairSecret) }

// LogValue makes slog record the placeholder.
func (s InviteSecret) LogValue() slog.Value { return slog.StringValue(redactedInviteSecret) }

// LogValue makes slog record the placeholder.
func (s SecretShare) LogValue() slog.Value { return slog.StringValue(redactedSecretShare) }

// LogValue makes slog record the placeholder.
func (s PairSecret) LogValue() slog.Value { return slog.StringValue(redactedPairSecret) }

// MarshalText returns the placeholder so encoding/json never writes the secret.
func (s InviteSecret) MarshalText() ([]byte, error) { return []byte(redactedInviteSecret), nil }

// MarshalText returns the placeholder so encoding/json never writes the secret.
func (s SecretShare) MarshalText() ([]byte, error) { return []byte(redactedSecretShare), nil }

// MarshalText returns the placeholder so encoding/json never writes the secret.
func (s PairSecret) MarshalText() ([]byte, error) { return []byte(redactedPairSecret), nil }

// Base64Secret returns the standard base64 encoding of the secret.
//
// WARNING: this is the secret itself. Only call it where the secret must be
// stored or handed to another component, never for logging or display.
func (s InviteSecret) Base64Secret() string { return base64.StdEncoding.EncodeToString(s[:]) }

// Base64Secret returns the standard base64 encoding of the secret.
//
// WARNING: this is the secret itself. Only call it where the secret must be
// stored or handed to another component, never for logging or display.
func (s SecretShare) Base64Secret() string { return base64.StdEncoding.EncodeToString(s[:]) }

// Base64Secret returns the standard base64 encoding of the secret.
//
// WARNING: this is the secret itself. Only call it where the secret must be
// stored or handed to another component, never for logging or display.
func (s PairSecret) Base64Secret() string { return base64.StdEncoding.EncodeToString(s[:]) }

// decodeSecret decodes base64 into dst, which fixes the expected length. Its
// errors never contain the input, which is a secret.
func decodeSecret(s string, dst []byte) error {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return errors.New("not valid base64")
	}
	if len(b) != len(dst) {
		return fmt.Errorf("decoded length %d, want %d", len(b), len(dst))
	}
	copy(dst, b)
	return nil
}

// ParseInviteSecret parses the Base64Secret form.
func ParseInviteSecret(s string) (InviteSecret, error) {
	var v InviteSecret
	if err := decodeSecret(s, v[:]); err != nil {
		return InviteSecret{}, fmt.Errorf("state: invalid invite secret: %w", err)
	}
	return v, nil
}

// ParseSecretShare parses the Base64Secret form.
func ParseSecretShare(s string) (SecretShare, error) {
	var v SecretShare
	if err := decodeSecret(s, v[:]); err != nil {
		return SecretShare{}, fmt.Errorf("state: invalid secret share: %w", err)
	}
	return v, nil
}

// ParsePairSecret parses the Base64Secret form.
func ParsePairSecret(s string) (PairSecret, error) {
	var v PairSecret
	if err := decodeSecret(s, v[:]); err != nil {
		return PairSecret{}, fmt.Errorf("state: invalid pair secret: %w", err)
	}
	return v, nil
}

// redactedString is what a SecretString prints as.
const redactedString = "(secret)"

// SecretString is a secret held as text: the alert webhook URL (which
// usually carries an access token in its path) and the SMTP password
// (contracts §18.7). It follows the §0.3 pattern: every print, log and
// text-marshal path shows a placeholder; Reveal is the explicit accessor.
type SecretString string

// String returns a placeholder, never the secret.
func (s SecretString) String() string { return redactedString }

// Format prints the placeholder for every verb.
func (s SecretString) Format(f fmt.State, verb rune) { io.WriteString(f, redactedString) }

// LogValue makes slog record the placeholder.
func (s SecretString) LogValue() slog.Value { return slog.StringValue(redactedString) }

// MarshalText returns the placeholder so encoding/json never writes the secret.
func (s SecretString) MarshalText() ([]byte, error) { return []byte(redactedString), nil }

// IsZero reports whether s is empty.
func (s SecretString) IsZero() bool { return s == "" }

// Reveal returns the secret text.
//
// WARNING: this is the secret itself. Only call it where the secret must be
// stored or used (sending an alert), never for logging or display.
func (s SecretString) Reveal() string { return string(s) }
